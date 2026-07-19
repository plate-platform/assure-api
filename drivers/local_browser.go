package drivers

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/google/uuid"

	"github.com/plate-platform/assure-api/models"
)

// LocalBrowserDriver is the OSS impl of BrowserDriver. It launches a real
// Chromium via chromedp and dispatches the chromedp-portable step types — the
// set that needs no Browserbase SDK, no AI provider, and no framework runtime
// adapter.
//
// Plan 03 Phase 2f-tail expanded the dispatcher from the original 5 step
// types (navigate/click/fill/wait/screenshot) to ~22 covering the common
// e2e-test surface. The full executeStep dispatcher in the legacy
// services/browserbase.go remains the source of truth for exotic cases
// (framework_runtime_required, repo_runtime_required, network_route,
// helper_call, etc.); those return an explicit "not supported" error here so
// callers can fall back rather than silently mis-execute.
type LocalBrowserDriver struct {
	headless bool
}

// NewLocalBrowserDriver constructs a local driver. headless=true runs Chromium
// without a visible window — required in CI / containerized environments.
func NewLocalBrowserDriver(headless bool) *LocalBrowserDriver {
	return &LocalBrowserDriver{headless: headless}
}

// Compile-time check.
var _ BrowserDriver = (*LocalBrowserDriver)(nil)

func (d *LocalBrowserDriver) Name() string { return "local" }

func (d *LocalBrowserDriver) Capabilities() BrowserCapabilities {
	return BrowserCapabilities{
		SupportsRecording:     false,
		SupportsElementPicker: false,
		SupportsLiveStream:    false,
		CostPerMinute:         0,
	}
}

func (d *LocalBrowserDriver) StartSession(ctx context.Context, opts SessionOpts) (BrowserSession, error) {
	headless := d.headless
	width, height := 1280, 900
	if opts.Viewport.Width > 0 {
		width = opts.Viewport.Width
	}
	if opts.Viewport.Height > 0 {
		height = opts.Viewport.Height
	}

	allocOpts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", headless),
		chromedp.Flag("ignore-certificate-errors", true),
		chromedp.Flag("disable-notifications", true),
		chromedp.WindowSize(width, height),
	)
	if opts.UserAgent != "" {
		allocOpts = append(allocOpts, chromedp.UserAgent(opts.UserAgent))
	}

	// chromedp contexts are cancellable via the returned closer; we deliberately
	// detach from the caller's ctx so the session outlives a per-call timeout.
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), allocOpts...)
	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx)

	if err := chromedp.Run(chromeCtx); err != nil {
		chromeCancel()
		allocCancel()
		return nil, fmt.Errorf("local browser: start: %w", err)
	}

	if opts.BaseURL != "" {
		if err := chromedp.Run(chromeCtx, chromedp.Navigate(opts.BaseURL)); err != nil {
			chromeCancel()
			allocCancel()
			return nil, fmt.Errorf("local browser: initial navigate %q: %w", opts.BaseURL, err)
		}
	}

	return &localSession{
		id:           uuid.NewString(),
		ctx:          chromeCtx,
		cancelChrome: chromeCancel,
		cancelAlloc:  allocCancel,
	}, nil
}

// localSession is the chromedp-backed BrowserSession.
type localSession struct {
	id           string
	ctx          context.Context
	cancelChrome context.CancelFunc
	cancelAlloc  context.CancelFunc

	closeOnce sync.Once
}

func (s *localSession) ID() string { return s.id }

// normalizeStepVerb is the local-driver shim over the shared step-verb
// normaliser. This executor's dispatch switch is all lower-case, so the
// shared (case-preserving) result is lower-cased here.
func normalizeStepVerb(step *models.TestStep) string {
	return strings.ToLower(models.NormalizeStepVerb(step))
}

func (s *localSession) Execute(ctx context.Context, step *models.TestStep) (*StepResult, error) {
	start := time.Now()
	res := &StepResult{Status: "passed"}

	// Combine the caller's ctx (for timeouts) with our chromedp ctx so step
	// timeouts are honored without killing the browser session.
	stepCtx := s.ctx
	if step.Timeout > 0 {
		var cancel context.CancelFunc
		stepCtx, cancel = context.WithTimeout(s.ctx, time.Duration(step.Timeout)*time.Millisecond)
		defer cancel()
	}

	// captured accumulates capture_* step values into the StepResult.
	captured := map[string]string{}
	captureName := func() string {
		if step.Description != "" {
			return step.Description
		}
		return step.Selector
	}

	action := normalizeStepVerb(step)

	var err error
	switch action {

	// ── Navigation ────────────────────────────────────────────────
	case "navigate":
		target := step.URL
		if target == "" {
			target = step.Value
		}
		err = chromedp.Run(stepCtx, chromedp.Navigate(target))

	// ── Pointer actions ───────────────────────────────────────────
	case "click":
		err = chromedp.Run(stepCtx, chromedp.Click(step.Selector, chromedp.ByQuery))
	case "double_click", "dblclick":
		err = chromedp.Run(stepCtx, chromedp.DoubleClick(step.Selector, chromedp.ByQuery))
	case "right_click":
		// chromedp has no built-in right-click — dispatch a contextmenu event.
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return false;el.dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,button:2}));return true;})()`,
			step.Selector)
		var ok bool
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &ok))
		if err == nil && !ok {
			err = fmt.Errorf("right_click: element %q not found", step.Selector)
		}
	case "hover":
		// MouseEvent('mouseover') on the target — chromedp has no Hover helper
		// that doesn't move the OS cursor, which is fragile in headless.
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return false;['mouseover','mouseenter'].forEach(t=>el.dispatchEvent(new MouseEvent(t,{bubbles:true})));return true;})()`,
			step.Selector)
		var ok bool
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &ok))
		if err == nil && !ok {
			err = fmt.Errorf("hover: element %q not found", step.Selector)
		}
	case "focus":
		err = chromedp.Run(stepCtx, chromedp.Focus(step.Selector, chromedp.ByQuery))
	case "blur":
		js := fmt.Sprintf(`document.querySelector(%q)?.blur()`, step.Selector)
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, nil))

	// ── Input ─────────────────────────────────────────────────────
	case "fill", "type":
		// Clear before send so re-runs don't append to existing text. JS
		// clear, not chromedp.Clear — Clear errors on an EMPTY textarea
		// ("does not have child #text node"), which is exactly the state of
		// a chat composer before its first message.
		clearJS := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return;if('value' in el)el.value='';else el.textContent='';})()`,
			step.Selector)
		err = chromedp.Run(stepCtx,
			chromedp.WaitVisible(step.Selector, chromedp.ByQuery),
			chromedp.Evaluate(clearJS, nil),
			chromedp.SendKeys(step.Selector, step.Value, chromedp.ByQuery),
		)
	case "select":
		// chromedp has no SelectByValue helper; drive via JS for portability.
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return false;el.value=%q;el.dispatchEvent(new Event('change',{bubbles:true}));return true;})()`,
			step.Selector, step.Value)
		var ok bool
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &ok))
		if err == nil && !ok {
			err = fmt.Errorf("select: element %q not found", step.Selector)
		}
	case "check":
		err = setChecked(stepCtx, step.Selector, true)
	case "uncheck":
		err = setChecked(stepCtx, step.Selector, false)
	case "press_key":
		key := keyChord(step.Value)
		// Focus first if a selector is provided.
		acts := []chromedp.Action{}
		if step.Selector != "" {
			acts = append(acts, chromedp.Focus(step.Selector, chromedp.ByQuery))
		}
		acts = append(acts, chromedp.KeyEvent(key))
		err = chromedp.Run(stepCtx, acts...)

	// ── Scrolling ─────────────────────────────────────────────────
	case "scroll":
		js := fmt.Sprintf(`document.querySelector(%q)?.scrollIntoView({block:'center',inline:'center'})`, step.Selector)
		if step.Selector == "" {
			// Page scroll by Value (pixels) when no selector is given.
			delta, _ := strconv.Atoi(strings.TrimSpace(step.Value))
			if delta == 0 {
				delta = 600
			}
			js = fmt.Sprintf(`window.scrollBy(0, %d)`, delta)
		}
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, nil))

	// ── Capture ───────────────────────────────────────────────────
	case "capture_text":
		var text string
		err = chromedp.Run(stepCtx, chromedp.Text(step.Selector, &text, chromedp.ByQuery))
		if err == nil {
			captured[captureName()] = strings.TrimSpace(text)
		}
	case "capture_value":
		var v string
		err = chromedp.Run(stepCtx, chromedp.Value(step.Selector, &v, chromedp.ByQuery))
		if err == nil {
			captured[captureName()] = v
		}
	case "capture_attribute":
		attrName, _ := step.Metadata["attribute_name"].(string)
		if attrName == "" {
			err = fmt.Errorf("capture_attribute: metadata.attribute_name is required")
			break
		}
		js := fmt.Sprintf(
			`document.querySelector(%q)?.getAttribute(%q) ?? ''`,
			step.Selector, attrName)
		var v string
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &v))
		if err == nil {
			captured[captureName()] = v
		}
	case "capture_count":
		// Number of elements matching the selector — the agent-QA browser
		// adapter's response-start signal (a new assistant message appended).
		js := fmt.Sprintf(`document.querySelectorAll(%q).length`, step.Selector)
		var n int
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &n))
		if err == nil {
			captured[captureName()] = strconv.Itoa(n)
		}
	case "capture_text_last":
		// innerText of the LAST element matching the selector (capture_text
		// reads the first). Lets collection-style chat selectors track the
		// newest assistant message without :last-child gymnastics.
		js := fmt.Sprintf(
			`(()=>{const els=document.querySelectorAll(%q);if(!els.length)return '';const el=els[els.length-1];return el.innerText??el.textContent??'';})()`,
			step.Selector)
		var text string
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &text))
		if err == nil {
			captured[captureName()] = strings.TrimSpace(text)
		}

	// ── Waits ─────────────────────────────────────────────────────
	case "wait":
		if step.Selector != "" {
			err = chromedp.Run(stepCtx, chromedp.WaitVisible(step.Selector, chromedp.ByQuery))
		} else if d, _ := strconv.Atoi(strings.TrimSpace(step.Value)); d > 0 {
			time.Sleep(time.Duration(d) * time.Millisecond)
		} else {
			// A bare wait (no selector, no duration) — e.g. an AI-generated
			// "waitForNavigation" — is a brief settle pause, not an error.
			time.Sleep(500 * time.Millisecond)
		}

	// ── Screenshot ────────────────────────────────────────────────
	case "screenshot":
		var buf []byte
		err = chromedp.Run(stepCtx, chromedp.FullScreenshot(&buf, 80))
		if err == nil {
			res.Screenshot = buf
		}

	// ── Assertions ────────────────────────────────────────────────
	case "assert_text", "assert", "assert_contains":
		var text string
		err = chromedp.Run(stepCtx, chromedp.Text(step.Selector, &text, chromedp.ByQuery))
		if err == nil && !strings.Contains(text, step.Value) {
			err = fmt.Errorf("assert_text: expected %q, got %q", step.Value, strings.TrimSpace(text))
		}
	case "assert_value":
		var v string
		err = chromedp.Run(stepCtx, chromedp.Value(step.Selector, &v, chromedp.ByQuery))
		if err == nil && v != step.Value {
			err = fmt.Errorf("assert_value: expected %q, got %q", step.Value, v)
		}
	case "assert_visible":
		var visible bool
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return false;const r=el.getBoundingClientRect();return r.width>0&&r.height>0;})()`,
			step.Selector)
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &visible))
		if err == nil && !visible {
			err = fmt.Errorf("assert_visible: %q is not visible", step.Selector)
		}
	case "assert_hidden":
		var visible bool
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return false;const r=el.getBoundingClientRect();return r.width>0&&r.height>0;})()`,
			step.Selector)
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &visible))
		if err == nil && visible {
			err = fmt.Errorf("assert_hidden: %q is visible", step.Selector)
		}
	case "assert_count":
		want, parseErr := strconv.Atoi(strings.TrimSpace(step.Value))
		if parseErr != nil {
			err = fmt.Errorf("assert_count: Value %q is not an integer", step.Value)
			break
		}
		var nodes []*cdp.Node
		err = chromedp.Run(stepCtx, chromedp.Nodes(step.Selector, &nodes, chromedp.ByQueryAll))
		if err == nil && len(nodes) != want {
			err = fmt.Errorf("assert_count: expected %d %q, got %d", want, step.Selector, len(nodes))
		}
	case "assert_url", "assert_url_contains":
		var current string
		err = chromedp.Run(stepCtx, chromedp.Evaluate(`location.href`, &current))
		if err == nil && !strings.Contains(current, step.Value) {
			err = fmt.Errorf("assert_url: %q not in %q", step.Value, current)
		}
	case "assert_title":
		var title string
		err = chromedp.Run(stepCtx, chromedp.Title(&title))
		if err == nil && !strings.Contains(title, step.Value) {
			err = fmt.Errorf("assert_title: expected %q, got %q", step.Value, title)
		}

	case "assert_class", "assert_not_class":
		className := strings.TrimSpace(step.Value)
		if className == "" {
			err = fmt.Errorf("assert_class: empty class name in step.Value")
			break
		}
		negate := action == "assert_not_class"
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return null;return el.classList.contains(%q);})()`,
			step.Selector, className)
		var has interface{}
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &has))
		if err == nil {
			if has == nil {
				err = fmt.Errorf("assert_class: element %q not found", step.Selector)
			} else if got, _ := has.(bool); got == negate {
				if negate {
					err = fmt.Errorf("assert_not_class: %q unexpectedly has class %q", step.Selector, className)
				} else {
					err = fmt.Errorf("assert_class: %q does not have class %q", step.Selector, className)
				}
			}
		}
	case "assert_local_storage", "assert_session_storage":
		storageObj := "localStorage"
		if action == "assert_session_storage" {
			storageObj = "sessionStorage"
		}
		key := step.Selector
		if key == "" {
			err = fmt.Errorf("%s: step.Selector must hold the storage key", action)
			break
		}
		js := fmt.Sprintf(`%s.getItem(%q)`, storageObj, key)
		var v string
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &v))
		if err == nil && v != step.Value {
			err = fmt.Errorf("%s[%s]: expected %q, got %q", storageObj, key, step.Value, v)
		}

	// ── JS evaluation ─────────────────────────────────────────────
	case "js_eval":
		fnSource, _ := step.Metadata["fn_source"].(string)
		jsContext, _ := step.Metadata["js_context"].(string)
		locSelector := step.Selector
		if locSelector == "" {
			if raw, ok := step.Metadata["locator_selector"].(string); ok {
				locSelector = raw
			}
		}
		if jsContext != "element" || locSelector == "" || fnSource == "" {
			err = fmt.Errorf("js_eval: incomplete metadata (jsContext=%q, selector=%q, fn=%q)", jsContext, locSelector, fnSource)
			break
		}
		if strings.HasPrefix(locSelector, "//") || strings.HasPrefix(locSelector, "/") {
			err = fmt.Errorf("js_eval: XPath selector not supported (selector=%q)", locSelector)
			break
		}
		js := fmt.Sprintf(
			`(()=>{const el=document.querySelector(%q);if(!el)return null;try{const _fn=(%s);return typeof _fn==='function'?_fn(el):_fn;}catch(e){return {error:e.message};}})()`,
			locSelector, fnSource)
		var out interface{}
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &out))
		if err == nil {
			if out == nil {
				err = fmt.Errorf("js_eval: element %q not found", locSelector)
			} else if m, ok := out.(map[string]interface{}); ok {
				if e, found := m["error"].(string); found {
					err = fmt.Errorf("js_eval: %s", e)
				}
			}
		}
	case "page_eval":
		fnSource, _ := step.Metadata["fn_source"].(string)
		if fnSource == "" {
			err = fmt.Errorf("page_eval: missing fn_source in metadata")
			break
		}
		js := fmt.Sprintf(
			`(()=>{try{const _fn=(%s);return typeof _fn==='function'?_fn():_fn;}catch(e){return {error:e.message};}})()`,
			fnSource)
		var out interface{}
		err = chromedp.Run(stepCtx, chromedp.Evaluate(js, &out))
		if err == nil {
			if m, ok := out.(map[string]interface{}); ok {
				if e, found := m["error"].(string); found {
					err = fmt.Errorf("page_eval: %s", e)
				}
			}
		}
	case "wait_for_function":
		fnSource, _ := step.Metadata["fn_source"].(string)
		if fnSource == "" {
			err = fmt.Errorf("wait_for_function: missing fn_source in metadata")
			break
		}
		wrapper := fmt.Sprintf(`(()=>{try{const _fn=(%s);return typeof _fn==='function'?!!_fn():!!_fn;}catch(e){return false;}})()`, fnSource)
		err = pollJS(stepCtx, wrapper, nil, 10*time.Second)
	case "expect_poll":
		fnSource, _ := step.Metadata["fn_source"].(string)
		if fnSource == "" {
			err = fmt.Errorf("expect_poll: missing fn_source in metadata")
			break
		}
		wrapper := fmt.Sprintf(`(()=>{try{const _fn=(%s);return typeof _fn==='function'?_fn():_fn;}catch(e){return null;}})()`, fnSource)
		expected := step.Value
		err = pollJS(stepCtx, wrapper, &expected, 10*time.Second)

	// ── Import artifacts that must not reach runtime ──────────────
	case "helper_call", "unresolved_helper":
		// These are import-time markers that should have been resolved before
		// execution. Fail loudly so users edit the test instead of silently
		// skipping behaviour.
		err = fmt.Errorf("%s: step %q is an unresolved import artifact — edit the test to provide a concrete action", action, step.Description)

	// ── Sentinel ──────────────────────────────────────────────────
	case "done":
		// Sentinel "test complete" — no-op success, mirrors the legacy engine.

	default:
		err = fmt.Errorf("local browser: step type %q not supported by this driver (legacy services/browserbase.go executeStep covers the long tail)", step.Type)
	}

	if len(captured) > 0 {
		res.Captured = captured
	}
	res.Duration = time.Since(start)
	if err != nil {
		res.Status = "failed"
		res.Error = err.Error()
		return res, err
	}
	return res, nil
}

// setChecked drives a checkbox/radio to the desired state via JS so events
// fire consistently across React/Vue-style controlled inputs.
func setChecked(ctx context.Context, selector string, checked bool) error {
	js := fmt.Sprintf(
		`(()=>{const el=document.querySelector(%q);if(!el)return false;if(el.checked!==%v){el.click();}return el.checked===%v;})()`,
		selector, checked, checked)
	var ok bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("setChecked: %q did not reach checked=%v", selector, checked)
	}
	return nil
}

// keyChord maps the legacy step.Value shorthand ("enter","tab","escape",
// "backspace", "ArrowDown", …) to a chromedp KeyEvent argument. Defaults to
// the input value (so multi-char chords like \r still work).
func keyChord(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "enter", "return":
		return kb.Enter
	case "tab":
		return kb.Tab
	case "escape", "esc":
		return kb.Escape
	case "backspace":
		return kb.Backspace
	case "space":
		return " "
	case "arrowup":
		return kb.ArrowUp
	case "arrowdown":
		return kb.ArrowDown
	case "arrowleft":
		return kb.ArrowLeft
	case "arrowright":
		return kb.ArrowRight
	default:
		return v
	}
}

// pollJS evaluates jsExpr every 300ms until it returns truthy (when expected
// is nil) or matches *expected (string comparison), or until ctx times out
// after deadline.
func pollJS(ctx context.Context, jsExpr string, expected *string, deadline time.Duration) error {
	pollCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		var result interface{}
		if err := chromedp.Run(pollCtx, chromedp.Evaluate(jsExpr, &result)); err == nil {
			if expected == nil {
				if b, _ := result.(bool); b {
					return nil
				}
			} else {
				got := fmt.Sprintf("%v", result)
				if got == *expected {
					return nil
				}
			}
		}
		select {
		case <-pollCtx.Done():
			if expected != nil {
				return fmt.Errorf("poll: condition %q not satisfied within %s", *expected, deadline)
			}
			return fmt.Errorf("poll: condition not truthy within %s", deadline)
		case <-ticker.C:
		}
	}
}

func (s *localSession) Screenshot(ctx context.Context) ([]byte, error) {
	var buf []byte
	if err := chromedp.Run(s.ctx, chromedp.FullScreenshot(&buf, 80)); err != nil {
		return nil, err
	}
	return buf, nil
}

func (s *localSession) DOM(ctx context.Context) (string, error) {
	var html string
	if err := chromedp.Run(s.ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery)); err != nil {
		return "", err
	}
	return html, nil
}

func (s *localSession) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		s.cancelChrome()
		s.cancelAlloc()
	})
	return nil
}
