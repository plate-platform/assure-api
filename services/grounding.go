package services

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/models"
)

// ── Tier 2 · Layer 1: grounded action space ─────────────────────────────────
//
// The planner reasons freely, but an element-touching action must resolve to an
// element that ACTUALLY EXISTS in the page snapshot — not an invented selector
// that resolves to nothing. Invented-selector targets are the root of the
// "element not found" run-ending aborts (FC4/FC5) and a major source of the
// run-to-run nondeterminism (the model picks a different fabricated selector each
// run). This file classifies each action as grounded or unanchored; the
// autonomous loop consults it.
//
// Mode comes from env ASSURE_GROUNDING:
//   off              — disabled.
//   shadow (default) — compute + LOG the verdict, keep legacy behavior authoritative
//                      (gathers no_match-frequency data with zero behavior change).
//   on / enforce     — rewrite an unanchored element-action into a re-observe
//                      ("no_match") instead of executing a guess.

type groundMode int

const (
	groundOff groundMode = iota
	groundShadow
	groundEnforce
)

func groundingMode() groundMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ASSURE_GROUNDING"))) {
	case "off", "disabled":
		return groundOff
	case "on", "enforce", "true", "1":
		return groundEnforce
	default:
		return groundShadow
	}
}

func (m groundMode) String() string {
	switch m {
	case groundOff:
		return "off"
	case groundEnforce:
		return "enforce"
	default:
		return "shadow"
	}
}

var groundCometIDRe = regexp.MustCompile(`data-comet-id='(\d+)'`)

// isElementAction reports whether an action must resolve to a concrete element.
func isElementAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "click", "type", "fill", "select":
		return true
	}
	return false
}

// classifyGrounding decides whether an element-action targets an element present
// in THIS snapshot. validIDs is the snapshot's set of live Comet ids. Returns
// (grounded, status) where status explains the verdict for logging.
//
// KNOWN ENFORCE LIMITATION (why enforce stays opt-in): this runs BEFORE the
// executor, so in enforce mode an "unanchored" verdict short-circuits the step
// before the Tier-1 executor recoveries (collapsed-composer reveal-then-type,
// datepicker, coordinate fallback) get a chance — some of which would have
// succeeded on a selector that looks invented (e.g. the composer trigger absent
// from the tree). Shadow mode (default) is unaffected: it only logs. Making
// enforce recovery-aware (post-execution grounding) is future work.
func (s *BrowserbaseService) classifyGrounding(session *BrowserSession, step *models.TestStep, validIDs map[string]bool) (bool, string) {
	if !isElementAction(step.Action) {
		return true, "non-element-action"
	}
	// A coordinate is a concrete anchor to a screenshot-visible target — the
	// sanctioned visual-fallback path. Grounded regardless of selector.
	if len(step.Coordinate) >= 2 || strings.TrimSpace(step.Selector) == "visual-fallback-coords" {
		return true, "coordinate"
	}
	sel := strings.TrimSpace(step.Selector)
	if sel == "" {
		return false, "empty-selector"
	}
	if strings.HasPrefix(sel, "[data-comet-id='") {
		if m := groundCometIDRe.FindStringSubmatch(sel); len(m) >= 2 {
			if validIDs[m[1]] {
				return true, "comet-id"
			}
			return false, "stale-comet-id"
		}
		return false, "malformed-comet-id"
	}
	// Invented selector → grounded only if it resolves to a visible element live.
	switch n := s.selectorMatchCount(session, sel); {
	case n >= 1:
		return true, "invented-resolves"
	case n == 0:
		return false, "invented-no-match"
	case n == -1:
		return false, "invented-invalid" // selector threw in-page (genuinely bad)
	default: // -2: eval could not run (timeout/session) — don't penalize; let it execute
		return true, "eval-unavailable"
	}
}

// selectorMatchCount returns the number of VISIBLE elements matching a CSS or
// XPath selector. Returns -1 when the selector throws in-page (genuinely invalid)
// and -2 when evaluation could not run at all (nil session / timeout / transport
// error) — the caller must NOT treat -2 as "element missing".
func (s *BrowserbaseService) selectorMatchCount(session *BrowserSession, selector string) int {
	if session == nil || session.ChromeCtx == nil {
		return -2
	}
	ctx, cancel := context.WithTimeout(session.ChromeCtx, 3*time.Second)
	defer cancel()
	js := fmt.Sprintf(`(function(){
		try {
			function visible(e){
				var r = e.getBoundingClientRect ? e.getBoundingClientRect() : null;
				if (!r || r.width <= 0 || r.height <= 0) return false;
				var cs = getComputedStyle(e);
				return cs.visibility !== 'hidden' && cs.display !== 'none' && cs.opacity !== '0';
			}
			var sel = '%s';
			var n = 0;
			if (sel.charAt(0) === '/' || sel.charAt(0) === '(') {
				var r = document.evaluate(sel, document, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
				for (var i = 0; i < r.snapshotLength; i++) { if (visible(r.snapshotItem(i))) n++; }
			} else {
				var q = document.querySelectorAll(sel);
				for (var j = 0; j < q.length; j++) { if (visible(q[j])) n++; }
			}
			return n;
		} catch (e) { return -1; }
	})()`, escapeString(selector))
	var n int
	if err := chromedp.Run(ctx, chromedp.Evaluate(js, &n)); err != nil {
		return -2
	}
	return n
}

func truncStr(str string, n int) string {
	str = strings.TrimSpace(str)
	if len(str) <= n {
		return str
	}
	return str[:n] + "…"
}
