package services

// Layer 2 — state-delta verification (docs/autopilot-guardrails-architecture.md
// §2.1/§3/§4, Appendix C item 2, Appendix D canonical table).
//
// Success/failure of an executed step becomes a pure function of typed state
// deltas captured before/after the action; the screenshot auditor
// (VerifyStepCompletion) is demoted to an ambiguous-only tiebreak. Pixels may
// upgrade Ambiguous → Pass/Fail as before, but may NEVER overturn a
// deterministic state verdict.
//
// Flag: ASSURE_STATE_VERIFY = off | shadow (default) | on.
//   off    — legacy Tier-1 verification only; no new JS, no settle gate.
//   shadow — compute capture/delta/verdict and LOG verdict-vs-legacy; legacy
//            behavior stays authoritative (rollout §6: compare first).
//   on     — VerifyByState is authoritative: Pass skips pixels, Fail fails the
//            step without consulting pixels, Ambiguous falls through to the
//            legacy pixel tiebreak.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

type stateVerifyModeT int

const (
	svOff stateVerifyModeT = iota
	svShadow
	svOn
)

func stateVerifyMode() stateVerifyModeT {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ASSURE_STATE_VERIFY"))) {
	case "off", "0", "false", "disabled":
		return svOff
	case "on", "enforce", "true", "1":
		return svOn
	}
	return svShadow
}

// ─── Observed state (runtime, per capture) ──────────────────────────────────

// FieldObs tracks CHANGE of the focused field, never raw values (Appendix D
// PII amendment): only length + hash leave the page, and secret fields carry
// no hash at all.
type FieldObs struct {
	Tag       string `json:"tag"`
	Name      string `json:"name"`
	ValueLen  int    `json:"valueLen"`
	ValueHash string `json:"valueHash"`
	Secret    bool   `json:"secret"`
	Disabled  bool   `json:"disabled"`
	Required  bool   `json:"required"`
}

type DialogObs struct {
	Role     string `json:"role"`
	TextHash string `json:"textHash"`
	W        int    `json:"w"`
	H        int    `json:"h"`
}

type SettleObs struct {
	ReadyState     string `json:"readyState"`
	Inflight       int    `json:"inflight"`       // -1 = settle instrumentation unavailable
	QuietMs        int    `json:"quietMs"`        // ms since ANY DOM mutation
	QuietNonLiveMs int    `json:"quietNonLiveMs"` // ms since a mutation OUTSIDE hot/live containers (FC11)
}

// ObservedState is one settle-gated snapshot of the page's typed state.
// Deliberately lean per the design-review cuts: no Landmarks map, no tree
// hashes — only the signals the five named deltas need.
type ObservedState struct {
	Route         string         `json:"-"`
	RawURL        string         `json:"url"`
	Title         string         `json:"title"`
	Dialogs       []DialogObs    `json:"dialogs"`
	EditableFocus bool           `json:"editableFocus"`
	FocusedField  *FieldObs      `json:"field"`
	ToastCount    int            `json:"toastCount"`
	ErrorCount    int            `json:"errorCount"`
	Collections   map[string]int `json:"collections"`
	Settle        SettleObs      `json:"settle"`
	CapturedAt    time.Time      `json:"-"`
}

func (o ObservedState) DialogCount() int { return len(o.Dialogs) }

// ─── State delta (pure) ─────────────────────────────────────────────────────

type StateDelta struct {
	URLChanged        bool
	DialogAppeared    bool
	DialogClosed      bool
	FocusEnteredInput bool
	FieldValueChanged bool
	ToastAppeared     bool
	ErrorAppeared     bool
	CollectionGrew    bool
	CollectionShrank  bool
	NoVisibleChange   bool
	ChangedCollections []string
}

// ComputeStateDelta is a pure function over two settle-gated snapshots.
// Collection deltas are RELATIVE and computed only over collections present in
// BOTH snapshots (FC10 — never assert absolute counts, never count a
// collection that only exists inside a just-opened surface).
func ComputeStateDelta(before, after ObservedState) StateDelta {
	d := StateDelta{}
	d.URLChanged = before.Route != after.Route
	d.DialogAppeared = after.DialogCount() > before.DialogCount()
	d.DialogClosed = after.DialogCount() < before.DialogCount()
	d.FocusEnteredInput = after.EditableFocus && !before.EditableFocus

	if bf, af := before.FocusedField, after.FocusedField; af != nil {
		switch {
		case bf != nil && bf.Tag == af.Tag && bf.Name == af.Name:
			if af.Secret || bf.Secret {
				d.FieldValueChanged = af.ValueLen != bf.ValueLen
			} else {
				d.FieldValueChanged = af.ValueHash != bf.ValueHash || af.ValueLen != bf.ValueLen
			}
		case bf == nil && af.ValueLen > 0:
			// Focus entered a field that now holds content — a fill happened
			// within this step even though we have no same-field baseline.
			d.FieldValueChanged = true
		}
	}

	d.ToastAppeared = after.ToastCount > before.ToastCount
	d.ErrorAppeared = after.ErrorCount > before.ErrorCount

	for name, b := range before.Collections {
		a, ok := after.Collections[name]
		if !ok {
			continue
		}
		if a > b {
			d.CollectionGrew = true
			d.ChangedCollections = append(d.ChangedCollections, name)
		} else if a < b {
			d.CollectionShrank = true
			d.ChangedCollections = append(d.ChangedCollections, name)
		}
	}

	d.NoVisibleChange = !d.URLChanged && !d.DialogAppeared && !d.DialogClosed &&
		!d.FocusEnteredInput && !d.FieldValueChanged && !d.ToastAppeared &&
		!d.ErrorAppeared && !d.CollectionGrew && !d.CollectionShrank
	return d
}

// ─── Expected effect classification ─────────────────────────────────────────

// ExpectedEffect is the verification-predicate selector (§2.2). Persisted on
// TestStep so replay re-verifies identically (Layer 4).
type ExpectedEffect string

const (
	EffectNavigates         ExpectedEffect = "navigates"
	EffectOpensSurface      ExpectedEffect = "opens_surface"
	EffectClosesSurface     ExpectedEffect = "closes_surface"
	EffectSubmitsForm       ExpectedEffect = "submits_form"
	EffectFillsField        ExpectedEffect = "fills_field"
	EffectMutatesCollection ExpectedEffect = "mutates_collection"
	EffectSelectsOption     ExpectedEffect = "selects_option"
	EffectObserveOnly       ExpectedEffect = "observe_only"
	EffectUnknown           ExpectedEffect = ""
)

// classifyEffect infers the expected effect class from the action verb and
// description when the planner did not declare one. Verb-level and generic by
// design — these keyword classes replace (and must never grow back into) the
// per-app isCommerceIntent/flight blocks.
func classifyEffect(action, description, target, value string) ExpectedEffect {
	verb := strings.ToLower(strings.TrimSpace(action))
	desc := strings.ToLower(description + " " + target)

	switch verb {
	case "navigate":
		return EffectNavigates
	case "type", "fill":
		return EffectFillsField
	case "select":
		return EffectSelectsOption
	case "scroll", "wait", "screenshot", "hover":
		return EffectObserveOnly
	case "press", "press_key":
		// Only Enter/Return commits a form; Tab/Escape/arrows are navigation
		// within the page and have no submit semantics. (Non-Enter keys also
		// skip verification entirely via needsVerification, but the persisted
		// ExpectedEffect must still be correct for Layer-4 replay.)
		v := strings.ToLower(value)
		if strings.Contains(v, "enter") || strings.Contains(v, "return") {
			return EffectSubmitsForm
		}
		return EffectObserveOnly
	case "click":
		// fallthrough to description-based classes
	default:
		return EffectUnknown
	}

	hasAny := func(kws ...string) bool {
		for _, k := range kws {
			if strings.Contains(desc, k) {
				return true
			}
		}
		return false
	}

	// Clicking a RESULT/ITEM/ROW/CARD/LINK is navigation into detail, never a
	// submit — guard this before the submit keywords so "click the search
	// result" / "open the X result" don't match the "search" submit verb and
	// inherit submit's hard-fail semantics. submits_form is the only class
	// that can hard-fail, so over-classifying into it is the dangerous
	// direction; ambiguous cases must fall through to EffectUnknown (safe).
	switch {
	case hasAny(" result", " item", " row", " card", "search result", "list item"):
		return EffectNavigates
	case hasAny("add to bag", "add to cart", "add to basket", "add to wishlist", "remove from", "add item", "delete "):
		return EffectMutatesCollection
	case hasAny("close", "dismiss", "cancel", "got it", "no thanks", "×", "✕"):
		return EffectClosesSurface
	case hasAny("submit", "publish", "send ", "save", "confirm", "apply", "sign in", "log in", "login", "sign up", "register", "place order", "checkout", "buy now", "pay ", "post the", "to post", "find flights"):
		return EffectSubmitsForm
	case hasAny("open", "expand", "compose", "write", "start creating", "start writing", "create a", "create new", "new post", "show "):
		return EffectOpensSurface
	case hasAny("navigate", "go to", "back to", " link", " tab", "menu", " page"):
		return EffectNavigates
	}
	return EffectUnknown
}

// ─── Verdict ────────────────────────────────────────────────────────────────

type VerdictOutcome string

const (
	VerdictPass      VerdictOutcome = "pass"
	VerdictFail      VerdictOutcome = "fail"
	VerdictAmbiguous VerdictOutcome = "ambiguous"
)

type StateVerdict struct {
	Outcome VerdictOutcome
	Signal  string // the delta that decided it (for logs)
	Reason  string // failure reason (verbatim into executionErr on Fail)
}

func pass(signal string) StateVerdict  { return StateVerdict{Outcome: VerdictPass, Signal: signal} }
func fail(reason string) StateVerdict  { return StateVerdict{Outcome: VerdictFail, Reason: reason} }
func ambiguous(why string) StateVerdict {
	return StateVerdict{Outcome: VerdictAmbiguous, Signal: why}
}

// VerifyByState implements the Appendix-D canonical table. Deterministic
// passes skip pixels; deterministic fails must not be overturned by pixels;
// everything uncertain returns Ambiguous so the (now schema-fixed) screenshot
// auditor can tiebreak — high-precision deltas, pixel recall as backstop.
//
// v1 conservatism, per rollout §6 + design review:
//   - mutates_collection NEVER hard-fails (virtualized-list risk).
//   - fills_field hard-fails only on a disabled field; an unchanged value
//     downgrades to Ambiguous rather than Fail (controlled inputs may commit
//     late even after the settle gate).
//   - navigate's already_satisfied needs the step's own target URL.
func VerifyByState(delta StateDelta, effect ExpectedEffect, before, after ObservedState, navTargetURL string) StateVerdict {
	switch effect {
	case EffectNavigates:
		if delta.URLChanged {
			return pass("url changed")
		}
		if navTargetURL != "" && normalizeStateURL(navTargetURL) == after.Route {
			return pass("already at target route (already_satisfied)")
		}
		return ambiguous("no route change")

	case EffectOpensSurface:
		if delta.DialogAppeared {
			return pass("modal/dialog appeared")
		}
		if delta.URLChanged {
			return pass("surface opened via navigation")
		}
		if delta.FocusEnteredInput {
			return pass("input focused (inline surface revealed)")
		}
		return ambiguous("no surface delta")

	case EffectClosesSurface:
		if delta.DialogClosed {
			return pass("modal/dialog closed")
		}
		return ambiguous("no close delta")

	case EffectFillsField:
		if after.FocusedField != nil && after.FocusedField.Disabled {
			return fail("target field is disabled")
		}
		if delta.FieldValueChanged {
			return pass("field value changed")
		}
		// Legacy multi-field-modal carve-out (FC9 sibling): typing with a
		// dialog open and focus in an editable is a success signal even when
		// the per-field baseline is missing.
		if after.EditableFocus && after.DialogCount() >= 1 && !delta.ErrorAppeared {
			return pass("typed with dialog open and focus in editable")
		}
		return ambiguous("no field-level change observed")

	case EffectSubmitsForm:
		// Hard success signals first: a route change or a closed surface means
		// the submit went through — an "error"-classed element on the
		// destination page is unrelated and must NOT overturn it. (Checking
		// ErrorAppeared first false-fails any submit that navigates to a page
		// whose DOM happens to carry error/invalid class tokens.)
		switch {
		case delta.DialogClosed:
			return pass("dialog closed after submit")
		case delta.URLChanged:
			return pass("route changed after submit")
		case delta.CollectionGrew:
			return pass("collection grew: " + strings.Join(delta.ChangedCollections, ","))
		case delta.ErrorAppeared:
			// No navigation/close happened AND an error/validation surfaced —
			// the form rejected the submit in place. Deterministic fail.
			return fail("error/validation appeared and submit did not proceed")
		case delta.ToastAppeared:
			return pass("toast/notification appeared")
		case delta.DialogAppeared:
			// FC7: a surface APPEARING after a submit-intent click is exactly
			// the upsell/interstitial ambiguity — let pixels judge.
			return ambiguous("a new dialog appeared instead of a submit signal")
		case before.DialogCount() > 0 && after.DialogCount() >= before.DialogCount() && delta.NoVisibleChange:
			// FC6: the submit was supposed to close the open surface and
			// nothing at all changed — deterministic fail.
			return fail("submit had no effect: dialog still open, no state delta")
		}
		return ambiguous("no submit signal")

	case EffectMutatesCollection:
		if delta.CollectionGrew || delta.CollectionShrank {
			return pass("collection changed: " + strings.Join(delta.ChangedCollections, ","))
		}
		if delta.ToastAppeared && !delta.ErrorAppeared {
			return pass("toast/notification appeared")
		}
		return ambiguous("no collection delta") // never hard-fail in v1 (§6)

	case EffectSelectsOption:
		if delta.FieldValueChanged {
			return pass("selection value changed")
		}
		return ambiguous("no selection delta")

	case EffectObserveOnly:
		return pass("observe-only action")
	}

	// Unknown effect — generalized legacy behavior: any positive delta passes,
	// silence is ambiguous (pixel tiebreak), never a deterministic fail.
	switch {
	case delta.URLChanged:
		return pass("url changed")
	case delta.DialogAppeared:
		return pass("modal/dialog appeared")
	case delta.DialogClosed:
		return pass("modal/dialog closed")
	case delta.FieldValueChanged:
		return pass("field value changed")
	case delta.FocusEnteredInput:
		return pass("input focused")
	case delta.ToastAppeared && !delta.ErrorAppeared:
		return pass("toast appeared")
	case delta.CollectionGrew || delta.CollectionShrank:
		return pass("collection changed")
	}
	return ambiguous("no visible state change")
}

// ─── Settle instrumentation + capture ───────────────────────────────────────

// JS_SETTLE_INIT installs the settle instrumentation: an in-flight
// fetch/XHR counter and a MutationObserver that records mutations per
// container key. Live regions (tickers, streaming feeds) are identified at
// READ time as containers with many recent mutations and excluded from the
// quiet test (FC11) — global DOM-quiet never arrives on the target app.
// Idempotent; registered on new documents and lazily evaluated per capture.
const JS_SETTLE_INIT = `
(function() {
	if (window.__assureSettle) return;
	var s = window.__assureSettle = { inflight: 0, lastMut: Date.now(), muts: [], MAX: 400 };
	try {
		var of = window.fetch;
		if (of) {
			window.fetch = function() {
				s.inflight++;
				var dec = function() { s.inflight = Math.max(0, s.inflight - 1); };
				try { return of.apply(this, arguments).then(function(r) { dec(); return r; }, function(e) { dec(); throw e; }); }
				catch (e) { dec(); throw e; }
			};
		}
	} catch (e) {}
	try {
		var osend = XMLHttpRequest.prototype.send;
		XMLHttpRequest.prototype.send = function() {
			s.inflight++;
			var done = false;
			this.addEventListener('loadend', function() { if (!done) { done = true; s.inflight = Math.max(0, s.inflight - 1); } });
			return osend.apply(this, arguments);
		};
	} catch (e) {}
	function keyFor(node) {
		var el = node && node.nodeType === 1 ? node : (node ? node.parentElement : null);
		var e = el;
		for (var d = 0; e && d < 8; d++, e = e.parentElement) {
			if (e.id) return '#' + e.id;
		}
		var p = el && el.parentElement;
		if (!p) return 'root';
		var cls = typeof p.className === 'string' ? (p.className.split(/\s+/)[0] || '') : '';
		return p.tagName + '.' + cls;
	}
	new MutationObserver(function(mutations) {
		var now = Date.now();
		s.lastMut = now;
		for (var i = 0; i < mutations.length && i < 20; i++) {
			s.muts.push({ t: now, k: keyFor(mutations[i].target) });
		}
		if (s.muts.length > s.MAX) s.muts.splice(0, s.muts.length - s.MAX);
	}).observe(document.documentElement, { childList: true, subtree: true, characterData: true });
})()
`

// JS_OBSERVE_STATE captures the typed page state for Layer 2. Superset of
// JS_OBSERVE_OVERLAYS (same dialog semantics) plus focused-field change
// tracking, toast/error counts, repeated-sibling collection counts, and the
// settle block. Top-frame only (FC13, acknowledged).
const JS_OBSERVE_STATE = `
(function() {
	try {
		var vw = window.innerWidth, vh = window.innerHeight;
		function vis(el) { var r = el.getBoundingClientRect(); var cs = window.getComputedStyle(el); return r.width > 0 && r.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none'; }
		function hash(str) { var h = 5381; for (var i = 0; i < str.length; i++) { h = ((h << 5) + h + str.charCodeAt(i)) | 0; } return (h >>> 0).toString(36); }

		// Dialogs — identical semantics to JS_OBSERVE_OVERLAYS: semantic
		// dialogs, else ONE composer-style overlay (fixed/absolute, z>=10,
		// >=12% viewport, holding a real input).
		var dialogs = [];
		var sem = document.querySelectorAll('[role="dialog"], [aria-modal="true"], dialog[open]');
		for (var i = 0; i < sem.length; i++) { if (vis(sem[i])) dialogs.push(sem[i]); }
		if (dialogs.length === 0) {
			var blocks = document.querySelectorAll('div, section, aside, form');
			for (var j = 0; j < blocks.length; j++) {
				var el = blocks[j]; var cs = window.getComputedStyle(el);
				if (cs.position !== 'fixed' && cs.position !== 'absolute') continue;
				if ((parseInt(cs.zIndex) || 0) < 10) continue;
				if (!vis(el)) continue;
				var r = el.getBoundingClientRect();
				if ((r.width * r.height) / (vw * vh) < 0.12) continue;
				if (el.querySelector('textarea, [contenteditable=""], [contenteditable="true"], input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])')) { dialogs.push(el); break; }
			}
		}
		var dlgObs = [];
		for (var i = 0; i < dialogs.length && i < 6; i++) {
			var d = dialogs[i]; var dr = d.getBoundingClientRect();
			dlgObs.push({ role: d.getAttribute('role') || d.tagName.toLowerCase(), textHash: hash((d.innerText || '').slice(0, 400)), w: Math.round(dr.width), h: Math.round(dr.height) });
		}

		// Focused field — change tracking only; secrets carry no hash.
		var ae = document.activeElement;
		var editableFocus = !!(ae && (ae.isContentEditable || /^(input|textarea|select)$/i.test(ae.tagName || '')) && ae.type !== 'hidden');
		var field = null;
		if (editableFocus) {
			var val = ae.isContentEditable ? (ae.innerText || '') : (ae.value || '');
			var fname = ae.getAttribute('name') || ae.getAttribute('id') || ae.getAttribute('placeholder') || '';
			var secret = (ae.type === 'password') || /pass|pwd|secret|token/i.test(fname);
			field = { tag: ae.tagName.toLowerCase(), name: fname.slice(0, 60), valueLen: val.length, valueHash: secret ? '' : hash(val), secret: secret, disabled: !!ae.disabled, required: !!ae.required };
		}

		// Toasts / errors — structural and conservative; consumed as DELTAS
		// only, so steady-state matches cancel out.
		var toastCount = 0, errorCount = 0;
		var seen = [];
		var alerts = document.querySelectorAll('[role="alert"], [role="status"], [aria-live="assertive"], [class*="toast" i], [class*="snackbar" i], [class*="notification" i], [class*="flash" i]');
		for (var i = 0; i < alerts.length && i < 50; i++) {
			var a = alerts[i];
			if (seen.indexOf(a) !== -1) continue; seen.push(a);
			if (!vis(a)) continue;
			var txt = (a.innerText || '').trim();
			if (!txt) continue;
			toastCount++;
			var sig = ((typeof a.className === 'string' ? a.className : '') + ' ' + (a.getAttribute('role') || '')).toLowerCase();
			if (/error|danger|fail|invalid/.test(sig) || /^(error|failed|invalid)/i.test(txt)) errorCount++;
		}
		var errEls = document.querySelectorAll('[class*="error" i], [class*="invalid" i], [aria-invalid="true"]');
		for (var i = 0; i < errEls.length && i < 80; i++) {
			var e2 = errEls[i];
			if (seen.indexOf(e2) !== -1) continue; seen.push(e2);
			if (!vis(e2)) continue;
			if (e2.getAttribute('aria-invalid') === 'true') { errorCount++; continue; }
			var t2 = (e2.innerText || '').trim();
			if (t2 && t2.length > 0 && t2.length < 200) errorCount++;
		}

		// Collections — repeated-sibling containers (>=3 children sharing
		// tag + first class, >=60% homogeneous). Names are structural and
		// stable across snapshots; counts are consumed as RELATIVE deltas.
		var colls = {};
		var found = 0;
		var candidates = document.querySelectorAll('ul, ol, tbody, [class*="list" i], [class*="feed" i], [class*="results" i], [class*="items" i], [class*="grid" i], main div, section div');
		for (var i = 0; i < candidates.length && found < 12; i++) {
			var c = candidates[i];
			if (!c.children || c.children.length < 3) continue;
			var first = c.children[0];
			var t0 = first.tagName;
			var cl0 = (typeof first.className === 'string' ? (first.className.split(/\s+/)[0] || '') : '');
			var match = 0;
			for (var k = 0; k < c.children.length; k++) {
				var ch = c.children[k];
				var cls = (typeof ch.className === 'string' ? (ch.className.split(/\s+/)[0] || '') : '');
				if (ch.tagName === t0 && cls === cl0) match++;
			}
			if (match < 3 || match < c.children.length * 0.6) continue;
			if (!vis(c)) continue;
			var keyName = c.id ? ('#' + c.id) : (c.tagName.toLowerCase() + '.' + (cl0 || t0.toLowerCase()));
			if (colls[keyName] !== undefined) continue;
			colls[keyName] = match;
			found++;
		}

		// Settle snapshot — hot containers (>=6 mutations in the last 3s) are
		// live regions and excluded from the quiet test (FC11).
		var s = window.__assureSettle || null;
		var now = Date.now();
		var settle = { readyState: document.readyState, inflight: s ? s.inflight : -1, quietMs: -1, quietNonLiveMs: -1 };
		if (s) {
			settle.quietMs = now - s.lastMut;
			var counts = {};
			for (var i = s.muts.length - 1; i >= 0; i--) { var m = s.muts[i]; if (now - m.t > 3000) break; counts[m.k] = (counts[m.k] || 0) + 1; }
			var lastNonHot = 0;
			for (var i = s.muts.length - 1; i >= 0; i--) {
				var m2 = s.muts[i];
				if (now - m2.t > 3000) break;
				if ((counts[m2.k] || 0) >= 6) continue;
				if (m2.t > lastNonHot) lastNonHot = m2.t;
			}
			settle.quietNonLiveMs = lastNonHot === 0 ? 99999 : (now - lastNonHot);
		}

		return JSON.stringify({ url: location.href, title: document.title || '', dialogs: dlgObs, editableFocus: editableFocus, field: field, toastCount: toastCount, errorCount: errorCount, collections: colls, settle: settle });
	} catch (e) {
		return JSON.stringify({ url: (location && location.href) || '', title: '', dialogs: [], editableFocus: false, field: null, toastCount: 0, errorCount: 0, collections: {}, settle: { readyState: (document && document.readyState) || '', inflight: -1, quietMs: -1, quietNonLiveMs: -1 } });
	}
})()
`

// settleGateCap bounds the settle wait per capture. The FC11 hot-container
// exclusion is what keeps live-region apps from burning this cap every step.
const settleGateCap = 2500 * time.Millisecond

// captureObservedState waits for the page to settle (readyState complete,
// no in-flight fetch/XHR, DOM quiet outside live regions >400ms — capped),
// then returns the parsed typed-state snapshot. Best-effort: on any error it
// returns whatever it last parsed (possibly zero-valued).
func (s *BrowserbaseService) captureObservedState(session *BrowserSession, phase string) ObservedState {
	obs := ObservedState{CapturedAt: time.Now()}
	if session == nil || session.ChromeCtx == nil {
		return obs
	}

	// Lazy install: covers pages loaded before the init script registration
	// (and cloud sessions). Idempotent.
	initCtx, initCancel := context.WithTimeout(session.ChromeCtx, 2*time.Second)
	_ = chromedp.Run(initCtx, chromedp.Evaluate(JS_SETTLE_INIT, nil))
	initCancel()

	deadline := time.Now().Add(settleGateCap)
	waited := time.Duration(0)
	for {
		var raw string
		evalCtx, evalCancel := context.WithTimeout(session.ChromeCtx, 3*time.Second)
		err := chromedp.Run(evalCtx, chromedp.Evaluate(JS_OBSERVE_STATE, &raw))
		evalCancel()
		if err != nil {
			break
		}
		if jErr := json.Unmarshal([]byte(raw), &obs); jErr != nil {
			break
		}
		obs.Route = normalizeStateURL(obs.RawURL)
		obs.CapturedAt = time.Now()

		// "interactive" counts as ready: a long-lived stream (SSE/websocket
		// fallback) can hold the load event open forever on live-feed apps,
		// so requiring "complete" would burn the cap on every capture — the
		// same mis-modeling FC11 warns about for DOM quiet. Only "loading"
		// (DOM not yet parsed) blocks.
		settled := obs.Settle.ReadyState != "loading" &&
			(obs.Settle.Inflight == 0 || obs.Settle.Inflight == -1) &&
			(obs.Settle.QuietNonLiveMs == -1 || obs.Settle.QuietNonLiveMs >= 400)
		if settled || time.Now().After(deadline) {
			if waited > 500*time.Millisecond {
				fmt.Printf("  ⏳ [stateverify] %s settle waited %dms (inflight=%d quietNonLive=%dms ready=%s)\n",
					phase, waited.Milliseconds(), obs.Settle.Inflight, obs.Settle.QuietNonLiveMs, obs.Settle.ReadyState)
			}
			break
		}
		time.Sleep(150 * time.Millisecond)
		waited += 150 * time.Millisecond
	}
	return obs
}

// legacyOverlayObs adapts an ObservedState to the Tier-1 overlayObs shape so
// the legacy verification block behaves identically in shadow mode without a
// second capture pass.
func (o ObservedState) legacyOverlayObs() overlayObs {
	return overlayObs{
		Dialogs:       o.DialogCount(),
		EditableFocus: o.EditableFocus,
		Title:         o.Title,
		URL:           o.RawURL,
	}
}
