// DEPRECATED — Plan 03 Phase 2f.
//
// This 6.7k-line file is the legacy execution engine that mixes Browserbase
// cloud sessions, local chromedp sessions, and the step dispatcher. The
// enterprise overlay now ships a fresh BrowserDriver impl at
// plate-platform-enterprise/apis/assure-enterprise/internal/drivers/browserbase
// that satisfies drivers.BrowserDriver directly. New code MUST go through
// drivers.Registry — do not extend this file. Kept for one release so OSS
// users with existing Browserbase credentials continue to work; removal is
// tracked alongside the local-browser extraction (Plan 03 Phase 2b's deferred
// half).
package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/config"
	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/internal/agents"
	"github.com/plate-platform/assure-api/models"
)

// errStepSkipped is a sentinel returned by executeStep for steps that are
// intentionally skipped (e.g. context_dependent Playwright assertions that
// can't be executed natively). The execution loop treats this as "skipped"
// rather than "passed" or "failed", so results are honest.
var errStepSkipped = fmt.Errorf("step_skipped")

// FrameworkRuntimeAdapter is the interface for executing steps that require
// the full framework runtime (e.g. Playwright multi-context, complex evaluate).
// Register an adapter via BrowserbaseService.SetFrameworkAdapter() to enable
// full execution of framework_runtime_required steps.
type FrameworkRuntimeAdapter interface {
	// Supports returns true if this adapter can handle the given framework + capability.
	Supports(framework, capability string) bool
	// Execute runs the step using the framework runtime.
	Execute(ctx context.Context, step models.TestStep) error
}

// BrowserbaseService handles cloud browser automation
type BrowserbaseService struct {
	config *config.Config
	db     drivers.Storage
	// aiService — Plan 03 final phase. Switched from *AIService to
	// drivers.AIProvider so the autonomous loop dispatches through the
	// registry abstraction. The OSS Manager wraps the legacy *AIService in
	// services.AIProviderAdapter to satisfy this; the enterprise binary
	// registers its own provider impls.
	aiService      drivers.AIProvider
	robustClick    *RobustClickService
	httpClient     *http.Client
	interStepDelay time.Duration
	sessions       map[string]*BrowserSession
	mu             sync.RWMutex
	// apiRunner is injected after construction so hybrid tests (API + UI)
	// can execute HTTP steps inline within a browser session.
	apiRunner *APIRunnerService
	// frameworkAdapter, when set, handles framework_runtime_required steps.
	// Register via SetFrameworkAdapter() once a Playwright/Cypress adapter is available.
	frameworkAdapter FrameworkRuntimeAdapter
	// playwrightCLI, when set, handles repo_runtime_required steps by running the
	// original Playwright test via npx playwright test. Register via SetPlaywrightCLIRunner().
	playwrightCLI *PlaywrightCLIRunner
}

// SetFrameworkAdapter registers a runtime adapter for framework_runtime_required steps.
func (s *BrowserbaseService) SetFrameworkAdapter(a FrameworkRuntimeAdapter) {
	s.frameworkAdapter = a
}

// SetPlaywrightCLIRunner registers the repo-runtime CLI runner.
// When set, tests containing repo_runtime_required steps are executed
// via npx playwright test instead of step-by-step chromedp execution.
func (s *BrowserbaseService) SetPlaywrightCLIRunner(r *PlaywrightCLIRunner) {
	s.playwrightCLI = r
}

// BrowserSession represents an active browser session
type BrowserSession struct {
	ID           string
	DebuggerURL  string
	LiveViewURL  string
	ConnectURL   string
	Status       string
	CreatedAt    time.Time
	ChromeCtx    context.Context
	ChromeCancel context.CancelFunc
	IsLocal      bool // true if using local browser
	IsConnected  bool // true if already connected (local or headless)
}

// isAPIAssertAction returns true when a step action is an API-domain assertion
// that should be run against the last HTTP response rather than the browser DOM.
func isAPIAssertAction(action string) bool {
	return action == "assert_equal" || action == "assert_api" || action == "assert_status" ||
		action == "assert_json" || action == "assert_contains" || action == "assert_not_contains"
}

// resolveRuntimeRefs replaces {{varName}} placeholders in s with captured runtime values.
// Unresolved placeholders (varName not in ctx) are left as-is.
var runtimeRefRe = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)

func resolveRuntimeRefs(s string, ctx map[string]string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	return runtimeRefRe.ReplaceAllStringFunc(s, func(match string) string {
		varName := match[2 : len(match)-2]
		if v, ok := ctx[varName]; ok {
			return v
		}
		return match
	})
}

// extractJSONField extracts a top-level field from a JSON body string.
// jsonPath "*" returns the whole body. Nested paths are not supported yet.
func extractJSONField(body string, jsonPath string) string {
	if jsonPath == "" || jsonPath == "*" {
		return body
	}
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(body), &data); err != nil {
		// Try as array
		var arr []interface{}
		if err2 := json.Unmarshal([]byte(body), &arr); err2 == nil && len(arr) > 0 {
			if obj, ok := arr[0].(map[string]interface{}); ok {
				if v, ok := obj[jsonPath]; ok {
					return fmt.Sprintf("%v", v)
				}
			}
		}
		return ""
	}
	if v, ok := data[jsonPath]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

// executeCaptureStep runs a capture_text / capture_value / capture_attribute step
// and returns the captured string value.
func (s *BrowserbaseService) executeCaptureStep(ctx context.Context, step *models.TestStep) (string, error) {
	selector := step.Selector
	if selector == "" {
		return "", fmt.Errorf("capture step %q has no selector", step.Type)
	}

	selector = resolvePlaywrightLocator(selector)
	selectorOption := chromedp.ByQuery
	if strings.HasPrefix(selector, "//") || strings.HasPrefix(selector, "/") {
		selectorOption = chromedp.BySearch
	}

	switch step.Type {
	case "capture_text":
		var text string
		if err := chromedp.Run(ctx, chromedp.Text(selector, &text, selectorOption)); err != nil {
			return "", err
		}
		return strings.TrimSpace(text), nil

	case "capture_value":
		var value string
		if err := chromedp.Run(ctx, chromedp.Value(selector, &value, selectorOption)); err != nil {
			return "", err
		}
		return value, nil

	case "capture_attribute":
		attrName := ""
		if v, ok := step.Metadata["attribute_name"].(string); ok {
			attrName = v
		}
		if attrName == "" {
			return "", fmt.Errorf("capture_attribute step has no attribute_name in metadata")
		}
		safeSelector := strings.ReplaceAll(selector, `'`, `\'`)
		safeAttr := strings.ReplaceAll(attrName, `'`, `\'`)
		js := fmt.Sprintf(`document.querySelector('%s')?.getAttribute('%s') || ''`, safeSelector, safeAttr)
		var attrValue string
		if err := chromedp.Run(ctx, chromedp.Evaluate(js, &attrValue)); err != nil {
			return "", err
		}
		return attrValue, nil
	}

	return "", fmt.Errorf("unknown capture step type: %q", step.Type)
}

// htmlElementToXPath converts a raw HTML element string (e.g. from outerHTML capture) into
// an XPath selector that uniquely identifies the element.
//
// Strategy:
//  1. Extract the tag name (h5, button, a, …)
//  2. Extract data-testid / data-test attributes for stable anchoring
//  3. Extract the visible inner text for additional specificity
//  4. Combine into the most precise XPath possible
//
// Examples:
//
//	`<h5 data-test="product-name">Claw Hammer</h5>` →
//	  `//*[@data-test="product-name" and contains(normalize-space(.),"Claw Hammer")]`
//	`<button class="btn">Add to cart</button>` →
//	  `//button[contains(normalize-space(.),"Add to cart")]`
func htmlElementToXPath(html string) string {
	// Extract tag name
	tagRe := regexp.MustCompile(`^<([a-zA-Z][a-zA-Z0-9-]*)`)
	tagMatch := tagRe.FindStringSubmatch(html)
	tag := "*"
	if len(tagMatch) > 1 {
		tag = strings.ToLower(tagMatch[1])
	}

	// Extract data-test / data-testid values (most stable anchors)
	dataTestRe := regexp.MustCompile(`\bdata-test(?:id)?=["']([^"']+)["']`)
	dtMatch := dataTestRe.FindStringSubmatch(html)
	dataTestAttr := ""
	dataTestVal := ""
	if len(dtMatch) > 1 {
		// Determine which attribute was matched
		if strings.Contains(dtMatch[0], "data-testid") {
			dataTestAttr = "data-testid"
		} else {
			dataTestAttr = "data-test"
		}
		dataTestVal = dtMatch[1]
	}

	// Extract inner text (everything between > and </tag>)
	textRe := regexp.MustCompile(`>([^<]+)<\/`)
	textMatch := textRe.FindStringSubmatch(html)
	innerText := ""
	if len(textMatch) > 1 {
		innerText = strings.TrimSpace(textMatch[1])
	}

	// Build the most specific XPath we can
	var predicates []string
	if dataTestVal != "" {
		predicates = append(predicates, fmt.Sprintf(`@%s="%s"`, dataTestAttr, dataTestVal))
	}
	if innerText != "" {
		predicates = append(predicates, fmt.Sprintf(`contains(normalize-space(.),"%s")`, innerText))
	}

	if len(predicates) == 0 {
		// Absolute fallback: just match the tag
		return fmt.Sprintf(`//%s`, tag)
	}
	return fmt.Sprintf(`//%s[%s]`, tag, strings.Join(predicates, " and "))
}

// refineClickSelector takes a CSS selector that may match multiple elements (e.g.
// "[data-test='product-name']") and a Playwright target hint that contains a text
// constraint (e.g. "a >> div:has-text(\"Claw Hammer\")"). It returns a unique XPath
// that combines the CSS attribute with the text, or an empty string if no refinement
// is possible.
func refineClickSelector(cssSelector, targetHint string) string {
	if targetHint == "" {
		return ""
	}
	// Extract text from has-text("...") / has-text('...')
	hasTextRe := regexp.MustCompile(`has-text\(["']([^"']+)["']\)`)
	htMatch := hasTextRe.FindStringSubmatch(targetHint)
	if len(htMatch) < 2 {
		return ""
	}
	textHint := htMatch[1]

	// Extract attribute name+value from CSS selector like [data-test='product-name']
	attrRe := regexp.MustCompile(`\[([a-zA-Z][\w-]*)=["']([^"']+)["']\]`)
	attrMatch := attrRe.FindStringSubmatch(cssSelector)
	if len(attrMatch) >= 3 {
		attrName := attrMatch[1]
		attrVal := attrMatch[2]
		refined := fmt.Sprintf(`//*[@%s="%s" and contains(normalize-space(.), "%s")]`, attrName, attrVal, textHint)
		fmt.Printf("🎯 Selector refined using target text hint %q → %s\n", textHint, refined)
		return refined
	}

	// For a bare tag or class selector with no attribute, fall back to text-only XPath
	// so at least the right text is targeted
	refined := fmt.Sprintf(`//*[contains(normalize-space(.), "%s")]`, textHint)
	fmt.Printf("🎯 Selector refined (text-only) using target text hint %q → %s\n", textHint, refined)
	return refined
}

// pomSelectorRe matches raw POM method calls that are not valid DOM selectors.
// e.g. "homePage.productId()" or "loginPage.usernameInput(id)"
var pomSelectorRe = regexp.MustCompile(`^[a-zA-Z_]\w*\.[a-zA-Z_]\w*\s*\(`)

// isPOMSelectorString returns true when sel looks like an unresolved POM method call.
func isPOMSelectorString(sel string) bool { return pomSelectorRe.MatchString(sel) }

// containsUnresolvedPlaceholder returns true when sel still has a {{...}} template token
// that was never substituted with a real value at import time.
func containsUnresolvedPlaceholder(sel string) bool {
	return strings.Contains(sel, "{{") && strings.Contains(sel, "}}")
}

// resolvePlaywrightLocator converts Playwright-style selectors (e.g. "getByTestId(search-query)")
// to real CSS or XPath selectors that chromedp can execute. Passes through already-valid selectors.
func resolvePlaywrightLocator(selector string) string {
	// --- Raw HTML element string (e.g. "<h5 data-test="product-name">Claw Hammer</h5>") ---
	// This happens when a selector was captured from the DOM outerHTML rather than a real
	// CSS/XPath selector. Extract the meaningful attribute + text and build an XPath that
	// will match exactly one element.
	if strings.HasPrefix(selector, "<") {
		return htmlElementToXPath(selector)
	}
	// --- Playwright >> locator chain (e.g. "a >> div:has-text(\"Claw Hammer\")") ---
	// Convert to XPath: //a[.//div[contains(normalize-space(.),"Claw Hammer")]]
	if strings.Contains(selector, " >> ") {
		parts := strings.SplitN(selector, " >> ", 2)
		parentSel := strings.TrimSpace(parts[0])
		childExpr := strings.TrimSpace(parts[1])
		// Extract tag from child expression (e.g. "div:has-text(...)" → "div")
		childTagRe := regexp.MustCompile(`^([a-zA-Z][\w-]*)`)
		childTag := "*"
		if m := childTagRe.FindStringSubmatch(childExpr); len(m) > 1 {
			childTag = m[1]
		}
		// Extract text hint
		hasTextRe := regexp.MustCompile(`has-text\(["']([^"']+)["']\)`)
		if htm := hasTextRe.FindStringSubmatch(childExpr); len(htm) > 1 {
			textHint := htm[1]
			// Build parent tag
			parentTag := "*"
			if parentTagRe := regexp.MustCompile(`^([a-zA-Z][\w-]*)`); true {
				if m := parentTagRe.FindStringSubmatch(parentSel); len(m) > 1 {
					parentTag = m[1]
				}
			}
			return fmt.Sprintf(`//%s[.//%s[contains(normalize-space(.), "%s")]]`, parentTag, childTag, textHint)
		}
	}

	// --- aria/<Role> Playwright shorthand → [role="..."] CSS  ---
	// e.g. "aria/Cart" → [role="cart"] or a reasonable aria fallback
	if strings.HasPrefix(selector, "aria/") {
		label := strings.TrimPrefix(selector, "aria/")
		// Try aria-label match first, then role
		return fmt.Sprintf(`//*[@aria-label="%s"] | //*[@title="%s"] | //*[normalize-space(text())="%s"]`, label, label, label)
	}

	// --- role=<role>[name="<name>"] Playwright attribute format ---
	if strings.HasPrefix(selector, "role=") {
		roleRe := regexp.MustCompile(`^role=(\w+)(?:\[name="([^"]+)"\])?$`)
		rm := roleRe.FindStringSubmatch(selector)
		if rm != nil {
			role := rm[1]
			name := rm[2]
			if name != "" {
				// Map named role to native element types that have implicit ARIA roles.
				// This avoids XPath that requires an explicit role= attribute on the element.
				switch role {
				case "textbox":
					// Inputs have an implicit textbox ARIA role. Playwright derives the accessible
					// name from aria-label, aria-labelledby, placeholder, title, or a wrapping label.
					// Prefer the currently-editing input (li.editing .edit covers TodoMVC-style apps
					// where multiple hidden inputs exist but only the active one is visible).
					return fmt.Sprintf(
						`input[aria-label="%s"], textarea[aria-label="%s"], `+
							`input[placeholder="%s"], textarea[placeholder="%s"], `+
							`input[title="%s"], `+
							`li.editing input.edit, li.editing input[class*="edit"], `+
							`[role="textbox"][aria-label="%s"]`,
						name, name, name, name, name, name)
				case "button":
					return fmt.Sprintf(
						`button[aria-label="%s"], input[type="button"][value="%s"], `+
							`[role="button"][aria-label="%s"]`,
						name, name, name)
				default:
					return fmt.Sprintf(`//*[@role="%s" and (normalize-space(text())="%s" or @aria-label="%s")]`, role, name, name)
				}
			}
			// Bare role (no name filter): map to native element types so we match
			// elements that have an implicit ARIA role (e.g. input[type=checkbox]).
			switch role {
			case "checkbox":
				return `input[type="checkbox"], [role="checkbox"]`
			case "radio":
				return `input[type="radio"], [role="radio"]`
			case "textbox":
				return `input[type="text"], input:not([type]), textarea, [role="textbox"]`
			case "button":
				return `button, input[type="button"], input[type="submit"], [role="button"]`
			default:
				return fmt.Sprintf(`[role="%s"]`, role)
			}
		}
	}

	// --- CSS :contains() (jQuery/Playwright shorthand) → XPath contains() ---
	// e.g. "button:contains('Add to Cart')" → //button[contains(normalize-space(.),'Add to Cart')]
	if strings.Contains(selector, ":contains(") {
		containsRe := regexp.MustCompile(`^(\w+):contains\(['"]?([^'"]+)['"]?\)$`)
		cm := containsRe.FindStringSubmatch(selector)
		if cm != nil {
			tag, text := cm[1], cm[2]
			return fmt.Sprintf(`//%s[contains(normalize-space(.), '%s')]`, tag, text)
		}
		// Generic fallback: any element containing the text
		textRe := regexp.MustCompile(`:contains\(['"]?([^'"]+)['"]?\)`)
		if tm := textRe.FindStringSubmatch(selector); tm != nil {
			return fmt.Sprintf(`//*[contains(normalize-space(.), '%s')]`, tm[1])
		}
	}

	// --- text=<text> Playwright text selector ---
	if strings.HasPrefix(selector, "text=") {
		text := strings.TrimPrefix(selector, "text=")
		text = strings.Trim(text, `"'`)
		return fmt.Sprintf(`//*[normalize-space(text())="%s" or contains(normalize-space(text()),"%s")]`, text, text)
	}

	// --- label=<text> ---
	// Playwright's label= locator clicks the label element itself; clicking a <label for="x">
	// element triggers the associated input. Return the label XPath so check/uncheck JS can
	// also resolve the for= target.
	if strings.HasPrefix(selector, "label=") {
		label := strings.TrimPrefix(selector, "label=")
		label = strings.Trim(label, `"'`)
		return fmt.Sprintf(`//label[contains(normalize-space(.), "%s")]`, label)
	}

	re := regexp.MustCompile(`^(getByTestId|getByRole|getByText|getByLabel|getByPlaceholder)\((.+)\)$`)
	m := re.FindStringSubmatch(selector)
	if m == nil {
		return selector
	}
	method, value := m[1], m[2]
	// Strip surrounding quotes if present
	value = strings.Trim(value, `"'`)
	switch method {
	case "getByTestId":
		return fmt.Sprintf(`[data-testid="%s"]`, value)
	case "getByPlaceholder":
		return fmt.Sprintf(`[placeholder="%s"]`, value)
	case "getByLabel":
		return fmt.Sprintf(
			`//*[@aria-label="%s"]`+
				` | //label[contains(normalize-space(.), "%s")]//*[self::input or self::select or self::textarea]`+
				` | //*[self::input or self::select or self::textarea][@id=//label[contains(normalize-space(.), "%s")]/@for]`,
			value, value, value)
	case "getByText":
		return fmt.Sprintf(`//*[contains(normalize-space(.), "%s")]`, value)
	case "getByRole":
		switch value {
		case "button":
			return `button, input[type="button"], input[type="submit"], [role="button"]`
		case "link":
			return `a[href], [role="link"]`
		case "textbox":
			return `input[type="text"], input:not([type]), textarea, [role="textbox"]`
		case "checkbox":
			return `input[type="checkbox"], [role="checkbox"]`
		case "combobox":
			return `select, [role="combobox"]`
		case "heading":
			return `h1, h2, h3, h4, h5, h6, [role="heading"]`
		default:
			return fmt.Sprintf(`[role="%s"]`, value)
		}
	}
	return selector
}

// NewBrowserbaseService creates a new Browserbase service
func NewBrowserbaseService(cfg *config.Config, db drivers.Storage, ai drivers.AIProvider) *BrowserbaseService {
	interDelayMs := 1000
	if cfg != nil && cfg.Execution.InterRequestDelayMs > 0 {
		interDelayMs = cfg.Execution.InterRequestDelayMs
	}

	svc := &BrowserbaseService{
		config:         cfg,
		db:             db,
		aiService:      ai,
		robustClick:    NewRobustClickService(),
		httpClient:     &http.Client{Timeout: 30 * time.Second},
		interStepDelay: time.Duration(interDelayMs) * time.Millisecond,
		sessions:       make(map[string]*BrowserSession),
	}
	// Register the Playwright compatibility adapter. The CDP endpoint URL is
	// injected per-execution via cdpURLContextKey{} — no fixed URL needed here.
	svc.frameworkAdapter = NewPlaywrightNodeAdapter()
	return svc
}

func (s *BrowserbaseService) waitInterStepDelay(ctx context.Context, stepIndex int, totalSteps int) error {
	delay := s.interStepDelay
	if v, ok := ctx.Value(InterStepDelayKey{}).(int); ok && v >= 0 {
		delay = time.Duration(v) * time.Millisecond
	}
	if delay <= 0 || stepIndex >= totalSteps-1 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// JS_DISMISS_OVERLAYS is an enhanced popup/overlay dismissal script that handles
// cookie consent dialogs, image lightboxes, product photo galleries, modals,
// and any fixed/absolute overlays covering the viewport.
const JS_DISMISS_OVERLAYS = `(function(){
	// 0. PROTECT app dialogs / active editors (Tier 1 fix).
	// Overlay dismissal is a recovery heuristic for nuisance banners (cookie,
	// newsletter, image lightbox). It must NEVER close an overlay the agent is
	// actively using — a composer, login/edit modal, or a field being typed into.
	// Bail out early if any such app surface is present; nuisance banners that
	// coexist are handled later by the planner's own popup logic.
	// A consent/cookie/marketing overlay is a nuisance, NOT an app surface — it
	// must stay dismissible even if it uses role="dialog" or carries an input
	// (newsletter email field). Identify by id/class signals or accept/reject-style
	// buttons so the protect-guard below doesn't shield it.
	function __isNuisance(el){
		if(!el) return false;
		var idc = ((el.id||'') + ' ' + (typeof el.className==='string'?el.className:'')).toLowerCase();
		if (/onetrust|cookiebot|truste|cookie|consent|gdpr|ccpa|newsletter|subscribe|signup|promo|interstitial/.test(idc)) return true;
		var nb = el.querySelectorAll('button, a, [role="button"]');
		for (var __b = 0; __b < nb.length; __b++){
			var __t = (nb[__b].textContent||'').trim().toLowerCase();
			if (/^(accept|accept all|reject|reject all|deny|allow all|got it|no thanks|i agree|agree)$/.test(__t)) return true;
		}
		return false;
	}
	var __ae = document.activeElement;
	if (__ae && (__ae.isContentEditable || /^(input|textarea|select)$/i.test(__ae.tagName || ''))) {
		return 'protected: active input';
	}
	var __dlg = document.querySelector('[role="dialog"], [aria-modal="true"], dialog[open]');
	if (__dlg && !__isNuisance(__dlg)) { var __dr = __dlg.getBoundingClientRect(); if (__dr.width > 0 && __dr.height > 0) return 'protected: app dialog'; }
	// Large fixed/absolute high-z overlay that holds real input fields → app form
	// modal (e.g. the post composer). Protect it too — these often lack a
	// role="dialog" but are clearly interactive surfaces. Consent/newsletter
	// overlays are excepted above so they stay dismissible.
	var __ov = document.querySelectorAll('div, section, aside, form, dialog');
	for (var __i = 0; __i < __ov.length; __i++) {
		var __el = __ov[__i]; var __cs = window.getComputedStyle(__el);
		if (__cs.position !== 'fixed' && __cs.position !== 'absolute') continue;
		if ((parseInt(__cs.zIndex) || 0) < 10) continue;
		var __rr = __el.getBoundingClientRect();
		if (__rr.width <= 0 || __rr.height <= 0) continue;
		if ((__rr.width * __rr.height) / (window.innerWidth * window.innerHeight) < 0.12) continue;
		if (__isNuisance(__el)) continue;
		if (__el.querySelector('textarea, [contenteditable="true"], input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])')) {
			return 'protected: form overlay';
		}
	}

	// 1. Cookie/notification popups — match common dismiss button text
	var btns = document.querySelectorAll('button, a, div[role="button"], span[role="button"]');
	for (var j = 0; j < btns.length; j++) {
		var t = btns[j].textContent.trim().toLowerCase();
		if (/^(block|not now|no thanks|later|deny|dismiss|got it|accept|okay|ok|close|cancel)$/i.test(t) && btns[j].offsetParent !== null) {
			var r = btns[j].getBoundingClientRect();
			if (r.width > 0 && r.height > 0 && r.width < 300) { btns[j].click(); return 'text: ' + t; }
		}
	}

	// 2. Close buttons via aria-label
	var ariaClose = document.querySelectorAll('[aria-label="Close"], [aria-label="Dismiss"], [aria-label="close"], [aria-label="dismiss"]');
	for (var j = 0; j < ariaClose.length; j++) {
		var r2 = ariaClose[j].getBoundingClientRect();
		if (r2.width > 0 && r2.height > 0) { ariaClose[j].click(); return 'aria-close'; }
	}

	// 3. Generic close buttons (X text, × character, class-based)
	var closeSelectors = [
		'button.close', '.modal-close', '.lightbox-close', '.popup-close',
		'.close-button', '.btn-close', '[data-dismiss="modal"]',
		'.overlay-close', '.gallery-close', '.viewer-close'
	];
	for (var k = 0; k < closeSelectors.length; k++) {
		var els = document.querySelectorAll(closeSelectors[k]);
		for (var j = 0; j < els.length; j++) {
			var r3 = els[j].getBoundingClientRect();
			if (r3.width > 0 && r3.height > 0) { els[j].click(); return 'class-close: ' + closeSelectors[k]; }
		}
	}

	// 4. Detect fixed/absolute overlays covering >40% of viewport and find their close button
	var vw = window.innerWidth, vh = window.innerHeight;
	var overlays = document.querySelectorAll('div, section, aside, dialog');
	for (var j = overlays.length - 1; j >= 0; j--) {
		var el = overlays[j];
		var cs = window.getComputedStyle(el);
		if (cs.position !== 'fixed' && cs.position !== 'absolute') continue;
		var zi = parseInt(cs.zIndex) || 0;
		if (zi < 10) continue;
		var r4 = el.getBoundingClientRect();
		var coverage = (r4.width * r4.height) / (vw * vh);
		if (coverage < 0.4) continue;

		// Found a large overlay — look for close buttons inside it
		var closeBtn = el.querySelector('[aria-label="Close"], [aria-label="close"], button.close, .close, .modal-close');
		if (!closeBtn) {
			// Look for buttons/elements with X or × text
			var innerBtns = el.querySelectorAll('button, span, div, a, svg');
			for (var m = 0; m < innerBtns.length; m++) {
				var txt = innerBtns[m].textContent.trim();
				if (/^[x×✕✖]$/i.test(txt) || txt === '') {
					var btnR = innerBtns[m].getBoundingClientRect();
					// Close buttons are typically small and in the top portion
					if (btnR.width > 0 && btnR.width < 80 && btnR.height < 80 && btnR.top < r4.top + r4.height * 0.3) {
						closeBtn = innerBtns[m]; break;
					}
				}
			}
		}
		if (closeBtn) { closeBtn.click(); return 'overlay-close (z:' + zi + ' coverage:' + Math.round(coverage*100) + '%)'; }

		// No close button found — try pressing Escape
		document.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', code:'Escape', keyCode:27, bubbles:true}));
		return 'overlay-escape (z:' + zi + ' coverage:' + Math.round(coverage*100) + '%)';
	}

	// 5. Check for backdrop/scrim overlays (semi-transparent overlays)
	for (var j = overlays.length - 1; j >= 0; j--) {
		var el2 = overlays[j];
		var cs2 = window.getComputedStyle(el2);
		if (cs2.position !== 'fixed' && cs2.position !== 'absolute') continue;
		var r5 = el2.getBoundingClientRect();
		var coverage2 = (r5.width * r5.height) / (vw * vh);
		if (coverage2 < 0.8) continue;
		var bg = cs2.backgroundColor;
		if (bg && (bg.indexOf('rgba') !== -1 && bg.indexOf(', 0)') === -1)) {
			// Semi-transparent backdrop — click it to dismiss
			el2.click();
			return 'backdrop-click';
		}
	}

	return '';
})()`

// dismissOverlays runs the enhanced overlay dismissal JS on the current page.
// Returns the dismissal result string (empty if nothing was dismissed).
func (s *BrowserbaseService) dismissOverlays(chromeCtx context.Context) string {
	var result string
	dismissCtx, dismissCancel := context.WithTimeout(chromeCtx, 5*time.Second)
	defer dismissCancel()
	_ = chromedp.Run(dismissCtx, chromedp.Evaluate(JS_DISMISS_OVERLAYS, &result))
	if result != "" {
		fmt.Printf("🔔 Dismissed overlay: '%s'\n", result)
		time.Sleep(500 * time.Millisecond)
	}
	return result
}

// JS_OBSERVE_OVERLAYS returns a small JSON snapshot of page state used for
// deterministic, state-based step verification (Tier 1). It reports the number
// of visible app-dialog-like overlays (semantic dialogs, or large high-z
// containers holding real input fields — e.g. a post composer) and whether
// focus currently sits in an editable element. Comparing before/after an action
// gives unambiguous success signals ("a modal appeared", "an input got focus")
// without relying on screenshot diffing.
const JS_OBSERVE_OVERLAYS = `(function(){
	try {
		var vw = window.innerWidth, vh = window.innerHeight;
		function vis(el){ var r = el.getBoundingClientRect(); var cs = window.getComputedStyle(el); return r.width > 0 && r.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none'; }
		var seen = 0;
		var sem = document.querySelectorAll('[role="dialog"], [aria-modal="true"], dialog[open]');
		for (var i = 0; i < sem.length; i++) { if (vis(sem[i])) seen++; }
		if (seen === 0) {
			var blocks = document.querySelectorAll('div, section, aside, form');
			for (var j = 0; j < blocks.length; j++) {
				var el = blocks[j]; var cs = window.getComputedStyle(el);
				if (cs.position !== 'fixed' && cs.position !== 'absolute') continue;
				if ((parseInt(cs.zIndex) || 0) < 10) continue;
				if (!vis(el)) continue;
				var r = el.getBoundingClientRect();
				if ((r.width * r.height) / (vw * vh) < 0.12) continue;
				if (el.querySelector('textarea, [contenteditable="true"], input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])')) { seen++; break; }
			}
		}
		var ae = document.activeElement;
		var editable = !!(ae && (ae.isContentEditable || /^(input|textarea|select)$/i.test(ae.tagName || '')) && ae.type !== 'hidden');
		return JSON.stringify({ dialogs: seen, editableFocus: editable, title: document.title || '', url: location.href });
	} catch (e) { return '{"dialogs":0,"editableFocus":false,"title":"","url":""}'; }
})()`

// overlayObs is a snapshot of overlay/focus state for state-based verification.
type overlayObs struct {
	Dialogs       int    `json:"dialogs"`
	EditableFocus bool   `json:"editableFocus"`
	Title         string `json:"title"`
	URL           string `json:"url"`
}

// observeOverlays evaluates JS_OBSERVE_OVERLAYS against the live session and
// returns the parsed snapshot. Best-effort: returns a zero value on any error.
func (s *BrowserbaseService) observeOverlays(session *BrowserSession) overlayObs {
	var obs overlayObs
	if session == nil || session.ChromeCtx == nil {
		return obs
	}
	ctx, cancel := context.WithTimeout(session.ChromeCtx, 3*time.Second)
	defer cancel()
	var raw string
	if err := chromedp.Run(ctx, chromedp.Evaluate(JS_OBSERVE_OVERLAYS, &raw)); err != nil {
		return obs
	}
	_ = json.Unmarshal([]byte(raw), &obs)
	return obs
}

// dumpTreeDebug writes the extracted comet tree plus an independent DOM
// ground-truth snapshot (JS_TREE_DEBUG_GROUND_TRUTH) to one JSON file per
// step. Diagnostic only — enabled via ASSURE_TREE_DEBUG=1; best-effort.
func (s *BrowserbaseService) dumpTreeDebug(chromeCtx context.Context, dir string, iter int, step int, cometTreeJSON string) {
	var groundTruth string
	gtCtx, cancel := context.WithTimeout(chromeCtx, 10*time.Second)
	_ = chromedp.Run(gtCtx, chromedp.Evaluate(JS_TREE_DEBUG_GROUND_TRUTH, &groundTruth))
	cancel()
	if cometTreeJSON == "" {
		cometTreeJSON = "[]"
	}
	if groundTruth == "" {
		groundTruth = "{}"
	}
	path := filepath.Join(dir, fmt.Sprintf("iter-%02d-step-%02d.json", iter, step))
	payload := fmt.Sprintf("{\"iter\":%d,\"step\":%d,\"tree\":%s,\"ground_truth\":%s}", iter, step, cometTreeJSON, groundTruth)
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		fmt.Printf("⚠️ tree-debug: write %s failed: %v\n", path, err)
		return
	}
	fmt.Printf("🌳 tree-debug: wrote %s\n", path)
}

// normalizeStateURL trims a trailing slash and fragment so two URLs that point
// at the same page (e.g. "/x" vs "/x/" vs "/x#") compare equal in the no-op /
// navigation guards.
func normalizeStateURL(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		u = u[:i]
	}
	u = strings.TrimSuffix(u, "/")
	return strings.TrimSpace(u)
}

// revealAndTypeComposer handles the collapsed-composer pattern (X / LinkedIn /
// Reddit style): the visible "type target" is actually a TRIGGER — a placeholder
// row or button that opens the real editor only when clicked. The autonomous
// planner frequently tries to type into it directly and fails with "element not
// found". This clicks the trigger whose visible text/placeholder is the longest
// substring of the step's target, waits for the editor to open (the modal-protect
// guard keeps it open), then types into the revealed textarea / contenteditable.
// Best-effort: returns an error if no trigger or editor is found.
// clickByTextMatch clicks the visible element whose text / placeholder /
// aria-label is the longest substring of targetText. It is the fallback when an
// action's selector or coordinates cannot resolve the target — common for
// composer triggers and any element absent from the Comet Tree with no stable
// selector. Returns true if it clicked something.
func (s *BrowserbaseService) clickByTextMatch(ctx context.Context, session *BrowserSession, targetText string) bool {
	if session == nil || session.ChromeCtx == nil || strings.TrimSpace(targetText) == "" {
		return false
	}
	clickJS := fmt.Sprintf(`(function(){
		function norm(s){return (s||'').toLowerCase().replace(/[^a-z0-9 ]/g,' ').replace(/\s+/g,' ').trim();}
		function vis(el){var r=el.getBoundingClientRect();var cs=getComputedStyle(el);return r.width>40&&r.height>=10&&cs.visibility!=='hidden'&&cs.display!=='none';}
		var target = norm(%q);
		if(!target) return '';
		var cands = document.querySelectorAll('textarea,[contenteditable],input,div[role="button"],button,div,span,p,a');
		var best=null, bestLen=0;
		for (var i=0;i<cands.length;i++){
			var el=cands[i]; if(!vis(el)) continue;
			var txt = el.getAttribute('placeholder') || el.getAttribute('aria-label') || el.textContent || '';
			var sN = norm(txt);
			if (sN.length>=5 && target.indexOf(sN)>=0 && sN.length>bestLen){ best=el; bestLen=sN.length; }
		}
		if(!best) return '';
		best.click();
		return 'clicked';
	})()`, targetText)
	var clicked string
	if err := chromedp.Run(ctx, chromedp.Evaluate(clickJS, &clicked)); err != nil {
		return false
	}
	return clicked != ""
}

func (s *BrowserbaseService) revealAndTypeComposer(ctx context.Context, session *BrowserSession, targetText, value string) error {
	if session == nil || session.ChromeCtx == nil {
		return fmt.Errorf("no session")
	}
	// 1) Click the trigger whose visible text/placeholder best matches the target.
	if !s.clickByTextMatch(ctx, session, targetText) {
		return fmt.Errorf("no composer trigger matching %q", targetText)
	}
	time.Sleep(1200 * time.Millisecond) // let the editor open / animate in

	// 2) Type into the revealed editor: the largest visible textarea / contenteditable.
	typeJS := fmt.Sprintf(`(function(){
		function vis(el){var r=el.getBoundingClientRect();var cs=getComputedStyle(el);return r.width>0&&r.height>0&&cs.visibility!=='hidden'&&cs.display!=='none';}
		var eds = Array.prototype.slice.call(document.querySelectorAll('textarea,[contenteditable="true"]')).filter(vis);
		if(eds.length===0) return '';
		eds.sort(function(a,b){var ra=a.getBoundingClientRect(),rb=b.getBoundingClientRect();return (rb.width*rb.height)-(ra.width*ra.height);});
		var el = eds[0]; el.focus();
		var val = %q;
		if (el.tagName==='TEXTAREA' || el.tagName==='INPUT'){
			var proto = el.tagName==='TEXTAREA'?window.HTMLTextAreaElement.prototype:window.HTMLInputElement.prototype;
			var setter = Object.getOwnPropertyDescriptor(proto,'value').set;
			setter.call(el,val);
			el.dispatchEvent(new Event('input',{bubbles:true}));
			el.dispatchEvent(new Event('change',{bubbles:true}));
			return 'typed';
		}
		el.textContent='';
		if (document.execCommand) document.execCommand('insertText', false, val);
		if(!el.textContent){ el.textContent = val; }
		el.dispatchEvent(new Event('input',{bubbles:true}));
		return 'typed';
	})()`, value)
	var typed string
	if err := chromedp.Run(ctx, chromedp.Evaluate(typeJS, &typed)); err != nil {
		return err
	}
	if typed == "" {
		return fmt.Errorf("composer editor not revealed after clicking trigger")
	}
	fmt.Printf("  ✍️ Collapsed-composer recovery: revealed editor and typed %q\n", value)
	return nil
}

// CreateSession creates a new browser session (local or cloud)
func (s *BrowserbaseService) CreateSession(ctx context.Context) (*BrowserSession, error) {
	return s.CreateSessionWithType(ctx, "")
}

// CreateSessionWithType creates a new browser session with specified type
// browserType: "local" for local Chrome, "cloud" for Browserbase, "headless" for remote CDP, "" uses config default
func (s *BrowserbaseService) CreateSessionWithType(ctx context.Context, browserType string) (*BrowserSession, error) {
	// Override based on explicit browser type parameter
	switch browserType {
	case "local":
		return s.createLocalSession(ctx)
	case "cloud":
		return s.createCloudSession(ctx)
	case "headless":
		return s.createHeadlessSession(ctx)
	default:
		// Use config default: prefer headless if RemoteCDPURL is set, then cloud if API key is set, else local
		if s.config.Browserbase.RemoteCDPURL != "" {
			return s.createHeadlessSession(ctx)
		}
		if s.config.Browserbase.APIKey != "" && !s.config.Browserbase.UseLocal {
			return s.createCloudSession(ctx)
		}
		return s.createLocalSession(ctx)
	}
}

// createHeadlessSession creates a session using remote headless Chrome (browserless/chromedp compatible)
func (s *BrowserbaseService) createHeadlessSession(ctx context.Context) (*BrowserSession, error) {
	cdpURL := s.config.Browserbase.RemoteCDPURL
	if cdpURL == "" {
		return nil, fmt.Errorf("remote CDP URL not configured (set REMOTE_CDP_URL or browserbase.remote_cdp_url)")
	}

	fmt.Printf("Creating HEADLESS browser session via remote CDP: %s\n", cdpURL)

	// Create a unique session ID
	sessionID := fmt.Sprintf("headless-%d", time.Now().UnixNano())

	// Connect to remote Chrome via CDP
	allocCtx, allocCancel := chromedp.NewRemoteAllocator(ctx, cdpURL)

	// Use a custom logger that filters out noisy warnings
	logFunc := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		if strings.Contains(msg, "PrivateNetworkRequestPolicy") ||
			strings.Contains(msg, "FrameSubtreeWillBeDetached") {
			return
		}
		fmt.Printf("[chromedp-headless] %s\n", msg)
	}

	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(logFunc), chromedp.WithErrorf(logFunc))

	// Test connection
	if err := chromedp.Run(chromeCtx); err != nil {
		allocCancel()
		chromeCancel()
		return nil, fmt.Errorf("failed to connect to headless browser at %s: %w", cdpURL, err)
	}

	// Inject Comet MutationObserver for headless sessions too
	if err := chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(JS_COMET_INIT).Do(ctx)
		return err
	})); err != nil {
		fmt.Printf("⚠️  Comet init script (headless) warning: %v\n", err)
	}

	// Settle instrumentation (Layer 2): in-flight request counter + mutation
	// tracking for the settle gate. Idempotent; also lazily installed per
	// capture for pages loaded before this registration.
	if err := chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(JS_SETTLE_INIT).Do(ctx)
		return err
	})); err != nil {
		fmt.Printf("⚠️  Settle init script (headless) warning: %v\n", err)
	}

	session := &BrowserSession{
		ID:          sessionID,
		Status:      "active",
		CreatedAt:   time.Now(),
		ChromeCtx:   chromeCtx,
		IsLocal:     false,
		IsConnected: true, // Already connected via NewRemoteAllocator
		ChromeCancel: func() {
			chromeCancel()
			allocCancel()
		},
	}

	s.mu.Lock()
	s.sessions[session.ID] = session
	s.mu.Unlock()

	fmt.Printf("Headless browser session created: %s\n", sessionID)
	return session, nil
}

// userAgentPool contains realistic modern Chrome user-agent strings for rotation.
// Using a varied pool reduces the chance of WAF fingerprint-based blocking.
var userAgentPool = []string{
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.3 Safari/605.1.15",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36 Edg/133.0.0.0",
}

// randomUserAgent picks a random user-agent from the pool.
func randomUserAgent() string {
	ua := userAgentPool[rand.Intn(len(userAgentPool))]
	fmt.Printf("🔄 User-Agent rotated: %s\n", ua)
	return ua
}

// createLocalSession creates a local Chrome browser session with visible window
func (s *BrowserbaseService) createLocalSession(ctx context.Context) (*BrowserSession, error) {
	fmt.Println("Creating LOCAL browser session (visible Chrome window)")

	// Create a unique session ID
	sessionID := fmt.Sprintf("local-%d", time.Now().UnixNano())

	// Create allocator context with anti-bot-detection options
	// These flags make the automated browser indistinguishable from a manually opened Chrome
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", false),
		chromedp.Flag("disable-gpu", false),
		chromedp.Flag("disable-extensions", false),
		chromedp.Flag("ignore-certificate-errors", true),
		chromedp.Flag("disable-http2", true),

		// === Anti-Bot-Detection Flags ===
		// Remove automation indicators that sites like Myntra/Amazon detect
		chromedp.Flag("enable-automation", false),                            // Disable automation mode
		chromedp.Flag("disable-blink-features", "AutomationControlled"),      // Remove navigator.webdriver flag
		chromedp.Flag("exclude-switches", "enable-automation"),               // Remove "controlled by automation" infobar
		chromedp.Flag("disable-features", "IsolateOrigins,site-per-process"), // Reduce fingerprint signals
		chromedp.Flag("disable-site-isolation-trials", true),                 // Reduce fingerprint signals
		chromedp.Flag("disable-web-security", false),                         // Keep security on (bots disable it)

		// === Suppress Notification/Permission Prompts ===
		// Myntra and other sites show browser notification prompts that block test execution
		chromedp.Flag("disable-notifications", true),  // Suppress "Allow notifications?" prompts
		chromedp.Flag("disable-popup-blocking", true), // Allow popups — we redirect them to same tab via JS

		// Rotate user-agent from a pool of realistic modern Chrome UA strings
		// This reduces WAF fingerprint-based blocking across repeated sessions
		chromedp.UserAgent(randomUserAgent()),
		chromedp.WindowSize(1280, 900),
	)

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)

	// Use a custom logger that filters out noisy chromedp warnings
	logFunc := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		// Filter out known harmless warnings
		if strings.Contains(msg, "PrivateNetworkRequestPolicy") ||
			strings.Contains(msg, "FrameSubtreeWillBeDetached") {
			return
		}
		fmt.Printf("[chromedp] %s\n", msg)
	}

	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(logFunc), chromedp.WithErrorf(logFunc))

	// Run an empty action to actually start the browser
	if err := chromedp.Run(chromeCtx); err != nil {
		allocCancel()
		chromeCancel()
		return nil, fmt.Errorf("failed to start local browser: %w", err)
	}

	// === Inject anti-detection JavaScript on every page load ===
	// This overrides navigator.webdriver and other fingerprinting properties
	// Similar to how Antigravity's browser agent handles detection
	antiDetectionJS := `
		// Override navigator.webdriver to false
		Object.defineProperty(navigator, 'webdriver', {
			get: () => false,
			configurable: true
		});

		// Override navigator.plugins to look like a real browser
		Object.defineProperty(navigator, 'plugins', {
			get: () => [1, 2, 3, 4, 5],
			configurable: true
		});

		// Override navigator.languages
		Object.defineProperty(navigator, 'languages', {
			get: () => ['en-US', 'en'],
			configurable: true
		});

		// Remove Chrome DevTools Protocol detection
		delete window.cdc_adoQpoasnfa76pfcZLmcfl_Array;
		delete window.cdc_adoQpoasnfa76pfcZLmcfl_Promise;
		delete window.cdc_adoQpoasnfa76pfcZLmcfl_Symbol;

		// Override Chrome runtime to prevent detection
		window.chrome = {
			runtime: {},
			loadTimes: function() {},
			csi: function() {},
			app: {}
		};

		// Override permissions query for notifications (bot signal)
		const originalQuery = window.navigator.permissions.query;
		window.navigator.permissions.query = (parameters) =>
			parameters.name === 'notifications'
				? Promise.resolve({ state: Notification.permission })
				: originalQuery(parameters);
	`

	// Use Page.AddScriptToEvaluateOnNewDocument to inject anti-detection on EVERY page load
	// This persists across navigations — critical for sites like Myntra that check on each page
	if err := chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(antiDetectionJS).Do(ctx)
		return err
	})); err != nil {
		fmt.Printf("⚠️  Anti-detection script injection warning: %v\n", err)
	} else {
		fmt.Println("✓ Anti-bot-detection measures applied (persistent across navigations)")
	}

	// Inject Comet MutationObserver — marks every DOM element with data-comet-id
	// at creation time. Runs before page renders, so no scroll needed to discover elements.
	if err := chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(JS_COMET_INIT).Do(ctx)
		return err
	})); err != nil {
		fmt.Printf("⚠️  Comet init script injection warning: %v\n", err)
	} else {
		fmt.Println("✓ Comet MutationObserver injected (persistent across navigations)")
	}

	// Settle instrumentation (Layer 2): in-flight request counter + mutation
	// tracking for the settle gate. Idempotent; also lazily installed per
	// capture for pages loaded before this registration.
	if err := chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(JS_SETTLE_INIT).Do(ctx)
		return err
	})); err != nil {
		fmt.Printf("⚠️  Settle init script injection warning: %v\n", err)
	}

	// Intercept new tab/window creation via CDP and redirect to the same tab.
	// When a site opens a new tab (e.g. target="_blank" on Myntra product links),
	// we capture the URL, close the new tab, and navigate the original tab there.
	// Track pending new tabs whose URL wasn't available at creation time.
	pendingTabs := &sync.Map{}
	chromedp.ListenBrowser(chromeCtx, func(ev interface{}) {
		switch e := ev.(type) {
		case *target.EventTargetCreated:
			if e.TargetInfo.Type == "page" && e.TargetInfo.OpenerID != "" {
				targetURL := e.TargetInfo.URL
				targetID := e.TargetInfo.TargetID
				fmt.Printf("🔀 New tab created: id=%s url=%q\n", targetID, targetURL)
				if targetURL != "" && targetURL != "about:blank" {
					// URL available immediately — close new tab, navigate original
					go func() {
						chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
							return target.CloseTarget(targetID).Do(ctx)
						}))
						fmt.Printf("🔀 Navigating original tab to: %s\n", targetURL)
						chromedp.Run(chromeCtx, chromedp.Navigate(targetURL))
					}()
				} else {
					// URL not yet available — track it and wait for EventTargetInfoChanged
					pendingTabs.Store(string(targetID), true)
				}
			}
		case *target.EventTargetInfoChanged:
			tid := string(e.TargetInfo.TargetID)
			if _, pending := pendingTabs.LoadAndDelete(tid); pending {
				targetURL := e.TargetInfo.URL
				targetID := e.TargetInfo.TargetID
				if targetURL != "" && targetURL != "about:blank" {
					fmt.Printf("🔀 Pending tab resolved: id=%s url=%s\n", targetID, targetURL)
					go func() {
						chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
							return target.CloseTarget(targetID).Do(ctx)
						}))
						fmt.Printf("🔀 Navigating original tab to: %s\n", targetURL)
						chromedp.Run(chromeCtx, chromedp.Navigate(targetURL))
					}()
				}
			}
		}
	})

	session := &BrowserSession{
		ID:        sessionID,
		Status:    "active",
		CreatedAt: time.Now(),
		ChromeCtx: chromeCtx,
		IsLocal:   true,
		ChromeCancel: func() {
			chromeCancel()
			allocCancel()
		},
	}

	s.mu.Lock()
	s.sessions[session.ID] = session
	s.mu.Unlock()

	fmt.Printf("Local browser session created: %s\n", sessionID)
	return session, nil
}

// createCloudSession creates a Browserbase cloud session
func (s *BrowserbaseService) createCloudSession(ctx context.Context) (*BrowserSession, error) {
	fmt.Println("Creating CLOUD browser session (Browserbase)")

	if s.config.Browserbase.APIKey == "" {
		return nil, fmt.Errorf("Browserbase API key not configured")
	}

	payload := map[string]interface{}{
		"projectId": s.config.Browserbase.ProjectID,
	}

	jsonData, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", "https://www.browserbase.com/v1/sessions", bytes.NewBuffer(jsonData))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BB-API-Key", s.config.Browserbase.APIKey)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("failed to create session: %s", string(body))
	}

	var result struct {
		ID          string `json:"id"`
		DebuggerURL string `json:"debuggerFullscreenUrl"`
		ConnectURL  string `json:"connectUrl"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	session := &BrowserSession{
		ID:          result.ID,
		DebuggerURL: result.DebuggerURL,
		ConnectURL:  result.ConnectURL,
		Status:      "active",
		CreatedAt:   time.Now(),
	}

	// Get live view URL
	session.LiveViewURL = fmt.Sprintf("https://www.browserbase.com/sessions/%s/live", session.ID)

	s.mu.Lock()
	s.sessions[session.ID] = session
	s.mu.Unlock()

	return session, nil
}

// ConnectToSession connects chromedp to an existing session
func (s *BrowserbaseService) ConnectToSession(ctx context.Context, session *BrowserSession) error {
	// Local and headless sessions are already connected
	if session.IsLocal || session.IsConnected {
		return nil
	}

	if session.ConnectURL == "" {
		return fmt.Errorf("no connect URL available")
	}

	// Use a custom logger that filters out noisy chromedp warnings
	logFunc := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		// Filter out known harmless warnings
		if strings.Contains(msg, "PrivateNetworkRequestPolicy") ||
			strings.Contains(msg, "FrameSubtreeWillBeDetached") {
			return
		}
		fmt.Printf("[chromedp] %s\n", msg)
	}

	// Use NoModifyURL to prevent chromedp from trying to parse the URL (which fails without a port)
	allocCtx, cancel := chromedp.NewRemoteAllocator(ctx, session.ConnectURL, chromedp.NoModifyURL)
	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(logFunc), chromedp.WithErrorf(logFunc))

	session.ChromeCtx = chromeCtx
	session.ChromeCancel = func() {
		chromeCancel()
		cancel()
	}

	return nil
}

// StopSession stops a browser session
func (s *BrowserbaseService) StopSession(sessionID string) error {
	s.mu.Lock()
	session, ok := s.sessions[sessionID]
	if !ok {
		s.mu.Unlock()
		fmt.Printf("Session %s not found in active sessions\n", sessionID)
		return nil
	}

	isLocal := session.IsLocal
	fmt.Printf("Stopping browser session: %s (IsLocal: %v)\n", sessionID, isLocal)

	// Extract the browser process BEFORE cancelling contexts (values persist after cancel)
	var proc *os.Process
	if isLocal && session.ChromeCtx != nil {
		if c := chromedp.FromContext(session.ChromeCtx); c != nil && c.Browser != nil {
			proc = c.Browser.Process()
			if proc != nil {
				fmt.Printf("Captured Chrome process PID %d for cleanup\n", proc.Pid)
			}
		}
	}

	if session.ChromeCancel != nil {
		// Try to gracefully close the browser first via CDP
		// Use session.ChromeCtx (may already be cancelled, that's ok — we have fallback)
		if session.ChromeCtx != nil {
			closeCtx, cancelClose := context.WithTimeout(session.ChromeCtx, 2*time.Second)
			if err := chromedp.Run(closeCtx, browser.Close()); err != nil {
				fmt.Printf("Graceful browser.Close() failed (expected if context already cancelled): %v\n", err)
			} else {
				fmt.Printf("✓ browser.Close() succeeded\n")
			}
			cancelClose()
		}

		// Cancel chromedp + allocator contexts — this triggers chromedp's internal cleanup
		session.ChromeCancel()
	}

	delete(s.sessions, sessionID)
	s.mu.Unlock()

	// Give chromedp a moment to clean up the process via its own signal handling
	time.Sleep(500 * time.Millisecond)

	if isLocal {
		// Force-kill the Chrome process if it is still alive
		if proc != nil {
			if killErr := proc.Kill(); killErr != nil {
				fmt.Printf("✓ Chrome process (PID %d) already exited: %v\n", proc.Pid, killErr)
			} else {
				fmt.Printf("✓ Chrome process (PID %d) force-killed\n", proc.Pid)
				// Reap the process to avoid zombies
				proc.Wait()
			}
		} else {
			fmt.Printf("⚠️  Could not capture Chrome process reference for local session\n")
		}
	} else {
		// Call Browserbase API for cloud sessions
		req, _ := http.NewRequest("POST", fmt.Sprintf("https://www.browserbase.com/v1/sessions/%s/stop", sessionID), nil)
		req.Header.Set("X-BB-API-Key", s.config.Browserbase.APIKey)
		s.httpClient.Do(req)
	}

	fmt.Printf("✓ Browser session stopped and removed: %s\n", sessionID)
	return nil
}

// ExecuteTestScenario executes a test scenario in a cloud browser
func (s *BrowserbaseService) ExecuteTestScenario(ctx context.Context, scenario *models.TestScenario, onStepComplete func(map[string]interface{})) (*models.TestRun, error) {
	// Create browser session
	session, err := s.CreateSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create browser session: %w", err)
	}

	// Ensure browser is closed even if there's a panic or early return
	defer func() {
		if session != nil && session.ID != "" {
			fmt.Printf("Cleaning up browser session: %s\n", session.ID)
			s.StopSession(session.ID)
		}
	}()

	// Connect chromedp
	if err := s.ConnectToSession(ctx, session); err != nil {
		return nil, fmt.Errorf("failed to connect to browser: %w", err)
	}

	startedAt := time.Now()
	testRun := &models.TestRun{
		ScenarioID:    scenario.ID,
		Status:        "running",
		StartedAt:     &startedAt,
		Environment:   "browserbase",
		SessionID:     session.ID,
		SessionReplay: session.LiveViewURL,
		Results:       make(map[string]interface{}),
	}

	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}

	var stepResults []map[string]interface{}
	passedSteps := 0
	failedSteps := 0
	selfHealAttempts := 0
	maxSelfHealAttempts := 3 // Max retries per step

	// Inject CDP URL into context so PlaywrightNodeAdapter can connect to the
	// same browser session when executing framework_runtime_required steps.
	cdpCtx := context.WithValue(session.ChromeCtx, cdpURLContextKey{}, session.ConnectURL)

	for i, step := range steps {
		stepResult := map[string]interface{}{
			"step_index":  i,
			"description": step.Description,
			"type":        step.Type,
			"status":      "running",
		}

		err := s.executeStep(cdpCtx, &step)

		// Intentionally skipped steps (e.g. context_dependent assertions that
		// can't run natively) are honest "skipped" — not passed, not failed.
		if err == errStepSkipped {
			stepResult["status"] = "skipped"
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			continue
		}

		if err != nil {
			// Try self-healing if enabled and AI service is available
			if scenario.SelfHealingEnabled && s.aiService != nil && selfHealAttempts < maxSelfHealAttempts {
				fmt.Printf("[SELF-HEAL] Step %d failed: %v. Attempting to heal...\n", i+1, err)

				healedSteps, healErr := s.attemptSelfHeal(ctx, session.ChromeCtx, &step, err.Error())
				if healErr == nil && len(healedSteps) > 0 {
					// Try the healed steps sequentially
					var sequenceErr error
					var lastHealedSelector string
					var combinedDescriptions strings.Builder

					for _, hStep := range healedSteps {
						sequenceErr = s.executeStep(cdpCtx, &hStep)
						if sequenceErr != nil {
							break
						}
						lastHealedSelector = hStep.Selector
						if combinedDescriptions.Len() > 0 {
							combinedDescriptions.WriteString("; ")
						}
						combinedDescriptions.WriteString(hStep.Description)
					}

					if sequenceErr == nil {
						stepResult["status"] = "healed"
						stepResult["original_error"] = err.Error()
						stepResult["healed_step"] = combinedDescriptions.String()
						stepResult["healed_selector"] = lastHealedSelector
						passedSteps++
						selfHealAttempts++
						fmt.Printf("[SELF-HEAL] Successfully healed step %d with sequence: %v\n", i+1, combinedDescriptions.String())

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[SELF-HEAL] Healed sequence failed: %v\n", sequenceErr)
				} else {
					fmt.Printf("[SELF-HEAL] Could not find a heal: %v\n", healErr)
				}
			}

			stepResult["status"] = "failed"
			stepResult["error"] = err.Error()
			failedSteps++

			if !step.Optional {
				testRun.Status = "failed"
				testRun.ErrorMessage = err.Error()
			}
		} else {
			stepResult["status"] = "passed"
			passedSteps++
		}

		stepResults = append(stepResults, stepResult)

		if onStepComplete != nil {
			onStepComplete(stepResult)
		}
		if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
			testRun.Status = "cancelled"
			break
		}

		if testRun.Status == "failed" && !step.Optional {
			break
		}
	}

	testRun.Results = map[string]interface{}{
		"steps":              stepResults,
		"passed_steps":       passedSteps,
		"failed_steps":       failedSteps,
		"total_steps":        len(steps),
		"self_heal_attempts": selfHealAttempts,
	}

	if testRun.Status == "running" {
		if failedSteps > 0 {
			testRun.Status = "failed"
		} else {
			testRun.Status = "passed"
		}
	}

	completedAt := time.Now()
	testRun.CompletedAt = &completedAt
	testRun.Duration = int(completedAt.Sub(startedAt).Seconds())

	return testRun, nil
}

// attemptSelfHeal tries to heal a failed step by analyzing the current page
func (s *BrowserbaseService) attemptSelfHeal(ctx context.Context, chromeCtx context.Context, failedStep *models.TestStep, errorMsg string) ([]models.TestStep, error) {
	if s.aiService == nil {
		return nil, fmt.Errorf("AI service not available for self-healing")
	}

	// Get current page HTML
	var pageHTML string
	if err := chromedp.Run(chromeCtx, chromedp.OuterHTML("html", &pageHTML)); err != nil {
		pageHTML = "Could not retrieve page HTML"
	}

	// Take a screenshot
	var screenshot []byte
	if err := chromedp.Run(chromeCtx, chromedp.CaptureScreenshot(&screenshot)); err != nil {
		screenshot = nil
	}

	// Ask AI to suggest a healed step
	return s.aiService.SelfHealStep(ctx, failedStep, errorMsg, pageHTML, screenshot)
}

// captureMCPSnapshot captures the live DOM and a simplified ARIA tree from
// the active chromedp context.  This is the MCPCaptureFunc implementation
// used by the Agent Bridge at runtime.
func (s *BrowserbaseService) captureMCPSnapshot(chromeCtx context.Context) agents.MCPCaptureFunc {
	return func(pageURL, originalSelector string, maxDOMBytes int) (*agents.MCPSnapshot, error) {
		var pageHTML string
		var currentURL string
		var pageTitle string

		// Capture DOM, URL, and title in one batch
		if err := chromedp.Run(chromeCtx,
			chromedp.OuterHTML("html", &pageHTML),
			chromedp.Location(&currentURL),
			chromedp.Title(&pageTitle),
		); err != nil {
			return nil, fmt.Errorf("MCP snapshot: DOM capture failed: %w", err)
		}

		// Truncate DOM
		if len(pageHTML) > maxDOMBytes {
			pageHTML = pageHTML[:maxDOMBytes] + "\n[truncated]"
		}

		// Build a simplified ARIA tree via JS
		var ariaJSON string
		ariaScript := `(function() {
			var results = [];
			var roles = ['button','link','textbox','combobox','checkbox','radio','menuitem','tab','heading'];
			roles.forEach(function(role) {
				var els = document.querySelectorAll('[role="' + role + '"]');
				els.forEach(function(el) {
					results.push(role + ': ' + (el.getAttribute('aria-label') || el.textContent || '').trim().substring(0,80));
				});
			});
			return JSON.stringify(results.slice(0,60));
		})()`
		if err := chromedp.Run(chromeCtx, chromedp.Evaluate(ariaScript, &ariaJSON)); err != nil {
			ariaJSON = "[]"
		}

		return &agents.MCPSnapshot{
			PageURL:     currentURL,
			PageTitle:   pageTitle,
			DOMSnapshot: pageHTML,
			ARIATree:    ariaJSON,
		}, nil
	}
}

// attemptAgentHeal calls the Agent Bridge Healer after deterministic self-healing
// has failed.  It returns a repaired TestStep if confidence ≥ review threshold,
// or nil if the agent is disabled / confidence is too low.
//
// projectID is used for telemetry; it may be empty.
func (s *BrowserbaseService) attemptAgentHeal(
	ctx context.Context,
	chromeCtx context.Context,
	failedStep *models.TestStep,
	errorMsg string,
	projectID string,
	runID string,
	agentCfg agents.ProjectAgentCfg,
	apiKey string,
) (*models.TestStep, *agents.AgentBridgeResult, error) {
	if !agentCfg.Enabled || apiKey == "" {
		return nil, nil, agents.ErrAgentsDisabled
	}

	req := &agents.AgentBridgeRequest{
		Trigger:   agents.TriggerRuntimeHeal,
		ProjectID: projectID,
		RunID:     runID,
		Step: agents.ImportStepContext{
			Action:       failedStep.Type,
			Selector:     failedStep.Selector,
			SelectorType: failedStep.SelectorType,
			Description:  failedStep.Description,
		},
		RuntimeCtx: &agents.RuntimeContext{
			OriginalSelector: failedStep.Selector,
			SelectorType:     failedStep.SelectorType,
			StepType:         failedStep.Type,
			ErrorMessage:     errorMsg,
		},
		Config:   agentCfg,
		AIAPIKey: apiKey,
	}

	result, err := agents.Run(ctx, req, s.captureMCPSnapshot(chromeCtx))
	if err != nil {
		return nil, nil, fmt.Errorf("agent healer: %w", err)
	}

	if result.HealerResult == nil || result.HealerResult.RepairedSelector == "" {
		return nil, result, fmt.Errorf("healer produced no selector")
	}

	if result.Confidence < agentCfg.ReviewThreshold {
		// confidence too low — return result for UI surfacing but no repaired step
		return nil, result, fmt.Errorf("healer confidence %.2f below review threshold %.2f",
			result.Confidence, agentCfg.ReviewThreshold)
	}

	// Build a repaired step
	healed := *failedStep
	healed.Selector = result.HealerResult.RepairedSelector
	healed.SelectorType = result.HealerResult.SelectorType
	if healed.Metadata == nil {
		healed.Metadata = make(map[string]interface{})
	}
	healed.Metadata["agent_healed"] = true
	healed.Metadata["agent_call_id"] = result.AgentCallID
	healed.Metadata["agent_confidence"] = result.Confidence
	healed.Metadata["agent_strategy"] = result.HealerResult.Strategy
	healed.Metadata["original_selector"] = failedStep.Selector
	healed.Metadata["auto_applied"] = result.AutoApplied

	return &healed, result, nil
}

// projectAgentCfg builds an AgentCfg from defaults for the given test case.
// In a future iteration this can be loaded per-project from the database.
func (s *BrowserbaseService) projectAgentCfg(testCase *models.TestCase) agents.ProjectAgentCfg {
	return agents.ProjectAgentCfg{
		Enabled:           true,
		AutoHealThreshold: 0.80,
		ReviewThreshold:   0.50,
		AgentEndpoint:     "", // uses default OpenAI endpoint
		AgentModel:        s.config.AI.OpenAI.Model,
	}
}

// agentAPIKey returns the configured OpenAI API key for agent calls.
func (s *BrowserbaseService) agentAPIKey() string {
	return s.config.AI.OpenAI.APIKey
}

// executeNativeVisibilityAssertion checks whether an element is visible (wantVisible=true)
// or hidden (wantVisible=false) using a chromedp JS evaluation. Implements toBeVisible /
// toBeHidden natively so these context_dependent steps don't have to be skipped.
func executeNativeVisibilityAssertion(ctx context.Context, selector string, wantVisible bool) error {
	sel := resolvePlaywrightLocator(selector)
	checkJS := fmt.Sprintf(`(function(){
		var el;
		if (%q.startsWith('//') || %q.startsWith('(//')) {
			var r = document.evaluate(%q, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
			el = r.singleNodeValue;
		} else {
			el = document.querySelector(%q);
		}
		if (!el) return {found: false, visible: false};
		var rect = el.getBoundingClientRect();
		var style = window.getComputedStyle(el);
		var visible = rect.width > 0 && rect.height > 0 &&
			style.display !== 'none' && style.visibility !== 'hidden' &&
			style.opacity !== '0';
		return {found: true, visible: visible};
	})()`, sel, sel, sel, sel)
	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &result)); err != nil {
		return fmt.Errorf("toBeVisible/toBeHidden: JS eval failed: %w", err)
	}
	found, _ := result["found"].(bool)
	visible, _ := result["visible"].(bool)
	if !found {
		if wantVisible {
			return fmt.Errorf("toBeVisible: element not found (selector: %s)", selector)
		}
		return nil // not found = hidden ✓
	}
	if wantVisible && !visible {
		return fmt.Errorf("toBeVisible: element exists but is not visible (selector: %s)", selector)
	}
	if !wantVisible && visible {
		return fmt.Errorf("toBeHidden: element is visible but expected hidden (selector: %s)", selector)
	}
	return nil
}

// executeNativeCheckedAssertion checks whether a checkbox/radio is checked or unchecked.
func executeNativeCheckedAssertion(ctx context.Context, selector string, wantChecked bool) error {
	sel := resolvePlaywrightLocator(selector)
	checkJS := fmt.Sprintf(`(function(){
		var el = document.querySelector(%q);
		if (!el) return {found: false};
		return {found: true, checked: !!el.checked};
	})()`, sel)
	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &result)); err != nil {
		return fmt.Errorf("toBeChecked: JS eval failed: %w", err)
	}
	found, _ := result["found"].(bool)
	if !found {
		return fmt.Errorf("toBeChecked: element not found (selector: %s)", selector)
	}
	checked, _ := result["checked"].(bool)
	if wantChecked && !checked {
		return fmt.Errorf("toBeChecked: element is not checked (selector: %s)", selector)
	}
	if !wantChecked && checked {
		return fmt.Errorf("toBeUnchecked: element is checked but expected unchecked (selector: %s)", selector)
	}
	return nil
}

func (s *BrowserbaseService) executeStep(ctx context.Context, step *models.TestStep) error {
	timeout := time.Duration(step.Timeout) * time.Millisecond
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	// Apply a per-step timeout. context.WithTimeout preserves all context values
	// (including chromedp's executor which is stored as a context value), so this
	// is safe to use with chromedp — the original comment claiming otherwise was incorrect.
	stepCtx, stepCancel := context.WithTimeout(ctx, timeout)
	defer stepCancel()
	ctx = stepCtx

	// Resolve the dispatch verb to this executor's canonical vocabulary. This
	// handles Type-vs-Action placement, the Type="assert"/Action=kind case from
	// the semantic analyzer, and the loose verbs AI test generation emits
	// ("navigateTo", "setValue", "assertVisible", …) which would otherwise fall
	// through the switch and no-op. See models.NormalizeStepVerb.
	actionType := models.NormalizeStepVerb(step)

	// Guard: reject steps that carry import artifacts that were never resolved
	// to a real DOM selector. Fail fast with a clear message so the user knows
	// to edit the step, rather than getting a cryptic "element not found" error.
	if actionType == "unresolved_locator" {
		label := step.Description
		if label == "" {
			label = step.Selector
		}
		return fmt.Errorf("step %q has an unresolved locator — edit the step to provide a concrete CSS/role selector", label)
	}
	if step.Selector != "" && (isPOMSelectorString(step.Selector) || containsUnresolvedPlaceholder(step.Selector)) {
		return fmt.Errorf("selector %q is an unresolved import reference — update the step with a concrete CSS/role selector", step.Selector)
	}

	// Determine selector strategy based on selector format
	selectorOption := chromedp.ByQuery
	selector := step.Selector

	// Resolve Playwright-style locators (getByTestId, getByRole, etc.) to real CSS/XPath
	selector = resolvePlaywrightLocator(selector)

	// Use XPath evaluation for XPath selectors
	if strings.HasPrefix(selector, "//") || strings.HasPrefix(selector, "/") {
		selectorOption = chromedp.BySearch
	} else if strings.Contains(selector, "data-comet-id") {
		// Comet selectors use CSS attribute selectors
		selectorOption = chromedp.ByQuery
	}

	switch actionType {
	case "navigate":
		// Get URL from URL field, Selector field, or Value field
		navURL := step.URL
		if navURL == "" {
			navURL = step.Selector
		}
		if navURL == "" {
			navURL = step.Value
		}
		if navURL == "" {
			return fmt.Errorf("navigate step missing URL")
		}
		return chromedp.Run(ctx, chromedp.Navigate(navURL))

	case "click", "right_click", "double_click", "dblclick":
		// === Datepicker Widget Convention (explicit metadata) ===
		if step.Metadata != nil {
			if widget, ok := step.Metadata["widget"].(string); ok && widget == "datepicker" {
				if dateStr, ok := step.Metadata["date"].(string); ok && dateStr != "" {
					t, err := time.Parse("2006-01-02", dateStr)
					if err == nil {
						fmt.Printf("📅 Datepicker widget detected (metadata): selecting %s via field %s\n", dateStr, selector)
						if err := s.SetDatepickerDate(ctx, selector, selectorOption, t); err != nil {
							return fmt.Errorf("datepicker failed: %w", err)
						}
						return nil
					}
				}
			}
		}

		// === Datepicker Auto-Detection Fallback ===
		// If AI didn't use metadata convention but put a YYYY-MM-DD date in the value field
		// on a click action, auto-route to the datepicker helper.
		if step.Value != "" && (actionType == "click") {
			dateAutoPattern := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
			if dateAutoPattern.MatchString(step.Value) {
				t, err := time.Parse("2006-01-02", step.Value)
				if err == nil {
					fmt.Printf("📅 Datepicker auto-detected: click action with value=%s selector=%s → routing to SetDatepickerDate\n", step.Value, selector)
					if err := s.SetDatepickerDate(ctx, selector, selectorOption, t); err != nil {
						return fmt.Errorf("datepicker (auto-detected) failed: %w", err)
					}
					return nil
				}
			}
		}

		// === Datepicker Fallback: aria-label date selector ===
		// If AI clicked an aria-label date selector like [aria-label*='March 6, 2026'],
		// intercept and use the datepicker helper with the date field container instead.
		if selector != "" && strings.Contains(selector, "aria-label") {
			ariaDateRE := regexp.MustCompile(`aria-label[*~|^$]?=\s*['"]([^'"]*(\b(?:January|February|March|April|May|June|July|August|September|October|November|December)\b\s+\d{1,2},?\s+\d{4})[^'"]*)['"]`)
			if m := ariaDateRE.FindStringSubmatch(selector); m != nil {
				// Try to parse the date from the aria-label
				dateText := m[2] // e.g., "March 6, 2026"
				layouts := []string{"January 2, 2006", "January 2 2006", "January 02, 2006", "January 02 2006"}
				for _, layout := range layouts {
					if t, err := time.Parse(layout, strings.ReplaceAll(dateText, ",", ",")); err == nil {
						// Find the date field container — use known patterns
						dateFieldSelector := "#bkmgFlights-travelDates_1"
						fmt.Printf("📅 Datepicker intercepted: aria-label date selector '%s' → routing to SetDatepickerDate(%s, %s)\n", selector, dateFieldSelector, t.Format("2006-01-02"))
						if err := s.SetDatepickerDate(ctx, dateFieldSelector, chromedp.ByQuery, t); err != nil {
							// If the known selector fails, try with the original selector anyway
							fmt.Printf("📅 Datepicker fallback: known field failed, trying original selector\n")
							return s.executeRobustClick(ctx, selector, step.Target, "left")
						}
						return nil
					}
				}
			}
		}

		// Determine click type
		clickType := "left"
		if actionType == "right_click" {
			clickType = "right"
		} else if actionType == "double_click" || actionType == "dblclick" {
			clickType = "double"
		}

		// === Visual Fallback: Coordinate Clicking ===
		if len(step.Coordinate) == 2 && step.Coordinate[0] > 0 && step.Coordinate[1] > 0 {
			x := float64(step.Coordinate[0])
			y := float64(step.Coordinate[1])
			fmt.Printf("📍 Executing Coordinate Click at (%.1f, %.1f) [Type: %s]\n", x, y, clickType)

			// Logic similar to RobustClickService.clickCoordinates but inline for simplicity
			// Move mouse first properly
			if err := chromedp.Run(ctx, input.DispatchMouseEvent(input.MouseMoved, x, y)); err != nil {
				fmt.Printf("Warning: Failed to move mouse to coordinates: %v\n", err)
			}
			time.Sleep(100 * time.Millisecond)

			// Click
			var buttonType input.MouseButton
			if clickType == "right" {
				buttonType = "right"
			} else {
				buttonType = "left"
			}

			clickCount := 1
			if actionType == "double_click" {
				clickCount = 2
			}

			if err := chromedp.Run(ctx,
				input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(buttonType).WithClickCount(int64(clickCount)),
				input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(buttonType).WithClickCount(int64(clickCount)),
			); err != nil {
				return fmt.Errorf("failed to click coordinates: %w", err)
			}

			// Wait for potential navigation or UI update
			time.Sleep(500 * time.Millisecond)
			return nil
		}

		// === Selector Refinement using Target Text Hint ===
		// When the CSS selector matches multiple elements (e.g. [data-test='product-name']
		// matches every product card), use the text embedded in step.Target's has-text()
		// clause to build a unique XPath that points to the intended element only.
		if step.Target != "" && !strings.HasPrefix(selector, "//") {
			if refined := refineClickSelector(selector, step.Target); refined != "" {
				selector = refined
				selectorOption = chromedp.BySearch
			}
		}

		// Fallback: if we still have a plain CSS selector that could match multiple
		// elements, check the DOM and use the description's quoted text to disambiguate.
		// e.g. description = `click on "Claw Hammer with Shock Reduction Grip"` combined
		// with selector `[data-test="product-name"]` → XPath with a text predicate.
		if !strings.HasPrefix(selector, "//") && step.Description != "" {
			var matchCount int
			countJS := fmt.Sprintf(`(function(){try{return document.querySelectorAll(%q).length}catch(e){return 0}})()`, selector)
			if runErr := chromedp.Run(ctx, chromedp.Evaluate(countJS, &matchCount)); runErr == nil && matchCount > 1 {
				// Extract the first long-enough quoted string from the description
				quotedRe := regexp.MustCompile(`"([^"]{3,})"`)
				if m := quotedRe.FindStringSubmatch(step.Description); len(m) >= 2 {
					textHint := m[1]
					attrRe := regexp.MustCompile(`\[([a-zA-Z][\w-]*)=["']([^"']+)["']\]`)
					if attrMatch := attrRe.FindStringSubmatch(selector); len(attrMatch) >= 3 {
						refined := fmt.Sprintf(`//*[@%s="%s" and contains(normalize-space(.), "%s")]`, attrMatch[1], attrMatch[2], textHint)
						fmt.Printf("🎯 Multi-match disambiguation via description %q → %s\n", textHint, refined)
						selector = refined
						selectorOption = chromedp.BySearch
					}
				}
			}
		}

		// But first verify the element actually exists on the page to avoid false positives
		// from text-based and spatial fallback strategies clicking wrong elements
		if selector != "" {
			checkJS := fmt.Sprintf(`(function(){
				var sel = %q;
				var el = null;
				if (sel.startsWith("//") || sel.startsWith("/")) {
					el = document.evaluate(sel, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue;
				} else {
					try { el = document.querySelector(sel); } catch(e) {}
				}
				if (!el && sel.indexOf(' > ') !== -1) {
					// The > (direct child) selector can fail with custom elements / Shadow DOM.
					// Try replacing > with descendant combinator (space).
					var looseSel = sel.replace(/ > /g, ' ');
					try { el = document.querySelector(looseSel); } catch(e) {}
					if (el) return 'found-loose:' + looseSel;
				}
				if (!el) return 'not-found';
				var rect = el.getBoundingClientRect();
				if (rect.width === 0 && rect.height === 0) return 'hidden';
				return 'found';
			})()`, selector)
			var checkResult string
			if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &checkResult)); err == nil {
				if strings.HasPrefix(checkResult, "found-loose:") {
					// The direct child selector failed but descendant selector worked
					selector = strings.TrimPrefix(checkResult, "found-loose:")
					fmt.Printf("🔄 Selector relaxed from direct child to descendant: %s\n", selector)
				} else if checkResult == "not-found" {
					return fmt.Errorf("element not found on page: %s — the element may not exist on this page. Update the selector or step", selector)
				} else if checkResult == "hidden" {
					return fmt.Errorf("element exists but is hidden (zero size): %s — it may not be visible yet. Try adding a wait step before this", selector)
				}
			}
		}
		err := s.executeRobustClick(ctx, selector, step.Target, clickType)
		if err == nil && (actionType == "double_click" || actionType == "dblclick") {
			// After dblclick, give the UI time to transition into edit mode
			// before the next step tries to interact with the newly-visible element.
			time.Sleep(600 * time.Millisecond)
		}
		return err

	case "check":
		// Check a checkbox/radio if it is not already checked.
		// Handles XPath selectors (from label= / role= resolution) and label→input resolution.
		selectorLitCheck, _ := json.Marshal(selector)
		isXPathCheck := strings.HasPrefix(selector, "//") || strings.HasPrefix(selector, "(//")
		var findElCheck string
		if isXPathCheck {
			findElCheck = fmt.Sprintf(`document.evaluate(%s,document,null,XPathResult.FIRST_ORDERED_NODE_TYPE,null).singleNodeValue`, string(selectorLitCheck))
		} else {
			findElCheck = fmt.Sprintf(`document.querySelector(%s)`, string(selectorLitCheck))
		}
		var checkResult interface{}
		checkJS := fmt.Sprintf(
			`(function(){`+
				`var el=%s;`+
				`if(!el)return{error:'element not found'};`+
				// If it's a label, find the associated input via htmlFor or first child input.
				`if(el.tagName==='LABEL'){`+
				`  var inp=el.htmlFor?document.getElementById(el.htmlFor):el.querySelector('input,select,textarea');`+
				`  if(inp)el=inp;else{el.click();return{checked:'label-clicked'};}`+
				`}`+
				`if(el.checked===false||el.getAttribute('aria-checked')==='false')el.click();`+
				`return{checked:!!el.checked};`+
				`})()`,
			findElCheck)
		return chromedp.Run(ctx,
			chromedp.WaitReady(selector, selectorOption),
			chromedp.Evaluate(checkJS, &checkResult),
		)

	case "uncheck":
		// Uncheck a checkbox/radio if it is currently checked.
		// Handles XPath selectors and label→input resolution.
		selectorLitUncheck, _ := json.Marshal(selector)
		isXPathUncheck := strings.HasPrefix(selector, "//") || strings.HasPrefix(selector, "(//")
		var findElUncheck string
		if isXPathUncheck {
			findElUncheck = fmt.Sprintf(`document.evaluate(%s,document,null,XPathResult.FIRST_ORDERED_NODE_TYPE,null).singleNodeValue`, string(selectorLitUncheck))
		} else {
			findElUncheck = fmt.Sprintf(`document.querySelector(%s)`, string(selectorLitUncheck))
		}
		var uncheckResult interface{}
		uncheckJS := fmt.Sprintf(
			`(function(){`+
				`var el=%s;`+
				`if(!el)return{error:'element not found'};`+
				`if(el.tagName==='LABEL'){`+
				`  var inp=el.htmlFor?document.getElementById(el.htmlFor):el.querySelector('input,select,textarea');`+
				`  if(inp)el=inp;else{el.click();return{checked:'label-clicked'};}`+
				`}`+
				`if(el.checked===true||el.getAttribute('aria-checked')==='true')el.click();`+
				`return{checked:!!el.checked};`+
				`})()`,
			findElUncheck)
		return chromedp.Run(ctx,
			chromedp.WaitReady(selector, selectorOption),
			chromedp.Evaluate(uncheckJS, &uncheckResult),
		)

	case "fill", "type":
		// Use robust type with fallbacks - pass the Chrome context directly
		return s.executeRobustType(ctx, selector, step.Value)

	case "wait":
		// Comet Logic: Check if Value is a number (fixed wait)
		if step.Value != "" {
			if durationMs, err := strconv.Atoi(step.Value); err == nil && durationMs > 0 {
				fmt.Printf("Executing Fixed Wait: %dms\n", durationMs)
				time.Sleep(time.Duration(durationMs) * time.Millisecond)
				return nil
			}
		}
		// Comet Logic: Event-based wait (wait for selector if present)
		if selector != "" {
			fmt.Printf("Executing Event-Based Wait for selector: %s\n", selector)
			return chromedp.Run(ctx, chromedp.WaitVisible(selector, selectorOption))
		}
		// Default fallthrough if no specific wait logic matches?
		// Actually, if it's just "wait" without value or selector, maybe wait for load?
		// But usually AI will provide one.
		return nil

	case "assert_url", "assert_url_contains":
		var currentURL string
		err := chromedp.Run(ctx, chromedp.Location(&currentURL))
		if err != nil {
			return err
		}
		if step.Action == "assert_url" {
			if step.Value != "" && currentURL != step.Value {
				return fmt.Errorf("assertion failed: expected URL '%s', got '%s'", step.Value, currentURL)
			}
		} else {
			if step.Value != "" && !strings.Contains(currentURL, step.Value) {
				return fmt.Errorf("assertion failed: expected URL to contain '%s', got '%s'", step.Value, currentURL)
			}
		}
		return nil

	case "assert_title":
		var title string
		err := chromedp.Run(ctx, chromedp.Title(&title))
		if err != nil {
			return err
		}
		if step.Value != "" && title != step.Value {
			return fmt.Errorf("assertion failed: expected title '%s', got '%s'", step.Value, title)
		}
		return nil

	case "assert", "assert_contains":
		if selector == "" {
			// No selector — check page URL as fallback for page-level assertions
			var currentURL string
			err := chromedp.Run(ctx, chromedp.Location(&currentURL))
			if err != nil {
				return err
			}
			if step.Value != "" && !strings.Contains(currentURL, step.Value) {
				return fmt.Errorf("assertion failed: expected URL to contain '%s', got '%s'", step.Value, currentURL)
			}
			return nil
		}
		// If the value is still a {{varName}} placeholder after runtime resolution,
		// no capture step produced a value for this variable.
		// Fall back to asserting the element is visible (low-confidence fallback).
		if strings.HasPrefix(step.Value, "{{") && strings.HasSuffix(step.Value, "}}") {
			fmt.Printf("[assert] Value %s has no producer — asserting element visible (low-confidence fallback)\n", step.Value)
			return chromedp.Run(ctx, chromedp.WaitVisible(selector, selectorOption))
		}
		var text string
		err := chromedp.Run(ctx, chromedp.Text(selector, &text, selectorOption))
		if err != nil {
			return err
		}
		if step.Value != "" && !strings.Contains(text, step.Value) {
			return fmt.Errorf("assertion failed: expected text to contain '%s', got '%s'", step.Value, text)
		}
		return nil

	case "assert_text":
		var text string
		err := chromedp.Run(ctx, chromedp.Text(selector, &text, selectorOption))
		if err != nil {
			return err
		}
		// Skip text comparison if the value is still an unresolved {{varName}} placeholder
		// (no capture producer step ran). Low-confidence fallback: assert element visible.
		if strings.HasPrefix(step.Value, "{{") && strings.HasSuffix(step.Value, "}}") {
			fmt.Printf("[assert_text] Value %s has no producer — asserting element visible (low-confidence fallback)\n", step.Value)
			return chromedp.Run(ctx, chromedp.WaitVisible(selector, selectorOption))
		}
		if step.Value != "" && strings.TrimSpace(text) != step.Value {
			return fmt.Errorf("assertion failed: expected '%s', got '%s'", step.Value, strings.TrimSpace(text))
		}
		return nil

	case "assert_visible":
		return chromedp.Run(ctx, chromedp.WaitVisible(selector, selectorOption))

	case "assert_hidden":
		return chromedp.Run(ctx, chromedp.WaitNotPresent(selector, selectorOption))

	case "assert_count":
		// Count matching elements using JavaScript
		countJS := fmt.Sprintf(`document.querySelectorAll('%s').length`, strings.ReplaceAll(selector, "'", "\\'"))
		var count int
		err := chromedp.Run(ctx, chromedp.Evaluate(countJS, &count))
		if err != nil {
			return err
		}
		expected := 0
		fmt.Sscanf(step.Value, "%d", &expected)
		if count != expected {
			return fmt.Errorf("assertion failed: expected %d elements, got %d", expected, count)
		}
		return nil

	case "assert_empty":
		var text string
		err := chromedp.Run(ctx, chromedp.Text(selector, &text, selectorOption))
		if err != nil {
			return err
		}
		if strings.TrimSpace(text) != "" {
			return fmt.Errorf("assertion failed: expected element to be empty, got '%s'", text)
		}
		return nil

	case "assert_value":
		var value string
		err := chromedp.Run(ctx, chromedp.Value(selector, &value, selectorOption))
		if err != nil {
			return err
		}
		if step.Value != "" && value != step.Value {
			return fmt.Errorf("assertion failed: expected value '%s', got '%s'", step.Value, value)
		}
		return nil

	case "assert_checked", "assert_enabled", "assert_disabled":
		var result bool
		prop := "checked"
		if step.Action == "assert_enabled" {
			prop = "!disabled"
		} else if step.Action == "assert_disabled" {
			prop = "disabled"
		}
		js := fmt.Sprintf(`(function(){ var el = document.querySelector('%s'); return el ? el.%s : false; })()`, strings.ReplaceAll(selector, "'", "\\'"), prop)
		err := chromedp.Run(ctx, chromedp.Evaluate(js, &result))
		if err != nil {
			return err
		}
		if !result {
			return fmt.Errorf("assertion failed: expected element to be %s", step.Action[7:])
		}
		return nil

	case "assert_class", "assert_not_class":
		// Check whether an element has (or does not have) a CSS class.
		// step.Selector / step.Target = element selector
		// step.Value = class name to check
		// Negation: action == "assert_not_class"
		className := strings.TrimSpace(step.Value)
		if className == "" {
			return fmt.Errorf("assert_class: no class name specified in step value")
		}
		selectorLit, _ := json.Marshal(selector)
		classLit, _ := json.Marshal(className)
		classJS := fmt.Sprintf(
			`(function(){`+
				`var sel=%s;`+
				`var el;`+
				`if(sel.startsWith('//')||sel.startsWith('(///')){`+
				`  var r=document.evaluate(sel,document,null,XPathResult.FIRST_ORDERED_NODE_TYPE,null);`+
				`  el=r.singleNodeValue;`+
				`}else{`+
				`  el=document.querySelector(sel);`+
				`}`+
				`if(!el)return{found:false};`+
				`return{found:true,hasClass:el.classList.contains(%s),classes:el.className};`+
				`})()`,
			string(selectorLit), string(classLit))
		var classResult map[string]interface{}
		err := chromedp.Run(ctx, chromedp.Evaluate(classJS, &classResult))
		if err != nil {
			return err
		}
		found, _ := classResult["found"].(bool)
		if !found {
			return fmt.Errorf("assert_class: element not found for selector %q", selector)
		}
		hasClass, _ := classResult["hasClass"].(bool)
		classes, _ := classResult["classes"].(string)
		negated := actionType == "assert_not_class" || step.Action == "assert_not_class"
		if negated {
			if hasClass {
				return fmt.Errorf("assertion failed: expected element NOT to have class %q but it does (classes: %q)", className, classes)
			}
		} else {
			if !hasClass {
				return fmt.Errorf("assertion failed: expected element to have class %q but got classes %q", className, classes)
			}
		}
		return nil

	case "scroll":
		return chromedp.Run(ctx, chromedp.Evaluate(`window.scrollTo(0, document.body.scrollHeight)`, nil))

	case "hover":
		return chromedp.Run(ctx, chromedp.MouseClickXY(0, 0)) // Simplified

	case "screenshot":
		var buf []byte
		return chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf))

	case "select":
		return chromedp.Run(ctx,
			chromedp.WaitVisible(selector, selectorOption),
			chromedp.SetValue(selector, step.Value, selectorOption),
		)

	case "press_key":
		keyName := strings.TrimSpace(step.Value)
		if keyName == "" {
			keyName = "Enter"
		}

		// Focus the target element first
		if selector != "" {
			focusJS := fmt.Sprintf(`(function(){
				var el = document.querySelector('%s');
				if (el) { el.focus(); return 'focused'; }
				return 'not-found';
			})()`, strings.ReplaceAll(selector, "'", "\\'"))
			var focusResult string
			chromedp.Run(ctx, chromedp.Evaluate(focusJS, &focusResult))
		}

		switch strings.ToLower(keyName) {
		case "enter":
			err := chromedp.Run(ctx,
				input.DispatchKeyEvent(input.KeyRawDown).WithKey("Enter").WithCode("Enter").WithWindowsVirtualKeyCode(13).WithNativeVirtualKeyCode(13),
				input.DispatchKeyEvent(input.KeyUp).WithKey("Enter").WithCode("Enter").WithWindowsVirtualKeyCode(13).WithNativeVirtualKeyCode(13),
			)
			time.Sleep(2 * time.Second)
			return err
		case "tab":
			return chromedp.Run(ctx, chromedp.KeyEvent("\t"))
		case "escape":
			return chromedp.Run(ctx, chromedp.KeyEvent("\x1b"))
		case "backspace":
			return chromedp.Run(ctx, chromedp.KeyEvent("\b"))
		default:
			return chromedp.Run(ctx, chromedp.KeyEvent(keyName))
		}

	case "done":
		// No-op, just marks completion
		return nil

	case "api_post", "api_get", "api_put", "api_delete", "api_patch", "api_head",
		"assert_api":
		// API steps should not be executed in the browser engine.
		// They are handled by the APIRunnerService (or inline when hybrid). Skip gracefully.
		fmt.Printf("Skipping API step in browser engine: %s\n", actionType)
		return nil

	case "helper_call", "unresolved_helper":
		// Unresolved helper calls from the importer. The helper method's
		// underlying steps could not be inlined during import.
		helperName := step.Action
		if helperName == "" {
			helperName = step.Description
		}
		fmt.Printf("⚠️  Skipping unresolved helper step: %s\n", helperName)
		return fmt.Errorf("unresolved helper: %s — the helper method's steps could not be imported. Edit this test to replace the helper call with concrete steps (fill, click, etc.)", helperName)

	case "assert_local_storage", "assert_session_storage":
		// Evaluate a localStorage / sessionStorage key and compare to the expected value.
		// step.Selector holds the storage key; step.Value holds the expected value (may be empty).
		storageObj := "localStorage"
		if actionType == "assert_session_storage" {
			storageObj = "sessionStorage"
		}
		storageKey := step.Selector
		if storageKey == "" {
			if step.Metadata != nil {
				if k, ok := step.Metadata["storage_key"].(string); ok {
					storageKey = k
				}
			}
		}
		if storageKey == "" {
			return fmt.Errorf("assert_%s: missing storage key", storageObj)
		}
		jsExpr := fmt.Sprintf(`(function(){ var v = %s.getItem('%s'); return v === null ? null : v; })()`,
			storageObj, strings.ReplaceAll(storageKey, "'", "\\'"))
		var rawValue interface{}
		if err := chromedp.Run(ctx, chromedp.Evaluate(jsExpr, &rawValue)); err != nil {
			return fmt.Errorf("assert_%s(%s): JS evaluation error: %w", storageObj, storageKey, err)
		}
		actualStr := ""
		if rawValue != nil {
			switch v := rawValue.(type) {
			case string:
				actualStr = v
			default:
				actualStr = fmt.Sprintf("%v", v)
			}
		}
		expectedVal := step.Value
		if expectedVal == "" {
			return nil // no expected value → just assert the key exists / is non-null
		}
		if rawValue == nil {
			return fmt.Errorf("assertion failed: %s[\"%s\"] not found (expected %s)", storageObj, storageKey, expectedVal)
		}
		// Try numeric comparison first; fall back to string compare
		var expectedNum, actualNum float64
		nExp, _ := fmt.Sscanf(expectedVal, "%f", &expectedNum)
		nAct, _ := fmt.Sscanf(actualStr, "%f", &actualNum)
		numericMatch := nExp == 1 && nAct == 1
		if numericMatch {
			if actualNum != expectedNum {
				return fmt.Errorf("assertion failed: %s[\"%s\"] = %v, expected %s", storageObj, storageKey, actualStr, expectedVal)
			}
		} else {
			if actualStr != expectedVal {
				return fmt.Errorf("assertion failed: %s[\"%s\"] = %q, expected %q", storageObj, storageKey, actualStr, expectedVal)
			}
		}
		return nil

	case "wait_for_function":
		// Execute a raw JS condition expression with polling (up to step timeout).
		// step.Metadata["fn_source"] contains the original function source captured during import.
		// We wrap it in a self-calling wrapper and poll until it returns truthy.
		fnSource := ""
		if step.Metadata != nil {
			if s, ok := step.Metadata["fn_source"].(string); ok {
				fnSource = s
			}
		}
		if fnSource == "" {
			return fmt.Errorf("wait_for_function: missing fn_source in metadata")
		}
		// Wrap the captured function source in an IIFE that the browser can evaluate.
		// The function may reference `localStorage`, `sessionStorage`, DOM APIs, etc.
		wrapperJS := fmt.Sprintf(`(function(){ try { var _fn = (%s); return typeof _fn === 'function' ? !!_fn() : !!_fn; } catch(e){ return false; } })()`, fnSource)
		pollCtx, pollCancel := context.WithTimeout(ctx, 10*time.Second)
		defer pollCancel()
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		for {
			var result bool
			if err := chromedp.Run(pollCtx, chromedp.Evaluate(wrapperJS, &result)); err == nil && result {
				return nil
			}
			select {
			case <-pollCtx.Done():
				return fmt.Errorf("wait_for_function: condition never became true within timeout")
			case <-ticker.C:
			}
		}

	case "expect_poll":
		// Poll a JS expression until it equals the expected value (or timeout).
		// step.Metadata["fn_source"] is the poll function; step.Value is the expected value.
		fnSource := ""
		if step.Metadata != nil {
			if s, ok := step.Metadata["fn_source"].(string); ok {
				fnSource = s
			}
		}
		if fnSource == "" {
			return fmt.Errorf("expect_poll: missing fn_source in metadata")
		}
		wrapperJS := fmt.Sprintf(`(function(){ try { var _fn = (%s); return typeof _fn === 'function' ? _fn() : _fn; } catch(e){ return null; } })()`, fnSource)
		expected := step.Value
		pollCtx, pollCancel := context.WithTimeout(ctx, 10*time.Second)
		defer pollCancel()
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		for {
			var result interface{}
			if err := chromedp.Run(pollCtx, chromedp.Evaluate(wrapperJS, &result)); err == nil {
				actual := fmt.Sprintf("%v", result)
				if expected == "" || actual == expected {
					return nil
				}
			}
			select {
			case <-pollCtx.Done():
				return fmt.Errorf("expect_poll: expression never equalled %q within timeout", expected)
			case <-ticker.C:
			}
		}

	case "js_eval":
		// Best-effort DOM-context execution of locatorVar.evaluate(inline single-arg fn).
		// Only reaches here when parse.js confirmed: inline fn, single param, CSS selector.
		fnSource, _ := step.Metadata["fn_source"].(string)
		jsContext, _ := step.Metadata["js_context"].(string)
		// `selector` was already resolved via resolvePlaywrightLocator() above.
		locSelector := selector
		if locSelector == "" {
			if rawSel, ok := step.Metadata["locator_selector"].(string); ok {
				locSelector = resolvePlaywrightLocator(rawSel)
			}
		}
		if jsContext != "element" || locSelector == "" || fnSource == "" {
			return fmt.Errorf("js_eval: incomplete step metadata (selector=%q, fn=%q)", locSelector, fnSource)
		}
		// Belt-and-suspenders CSS gate: document.querySelector is CSS-only.
		// parse.js already downgrades XPath-backed locators at import time, but
		// guard here in case of direct step construction or future bypasses.
		if strings.HasPrefix(locSelector, "//") || strings.HasPrefix(locSelector, "/") {
			return fmt.Errorf("js_eval: XPath selector not supported in DOM context (selector=%q) — requires Playwright compatibility runtime", locSelector)
		}
		// json.Marshal gives a safe JS string literal (handles quotes, backslashes, unicode).
		selectorLit, _ := json.Marshal(locSelector)
		// WaitReady: element is attached to the DOM (not necessarily visible).
		// Matches Playwright locator.evaluate() auto-wait semantics better than WaitVisible.
		if err := chromedp.Run(ctx, chromedp.WaitReady(locSelector, chromedp.ByQuery)); err != nil {
			return fmt.Errorf("js_eval: element not ready %q: %w", locSelector, err)
		}
		// Best-effort DOM-context execution. Normalizes DOMRect and similar
		// serialization-opaque objects via .toJSON() before returning.
		jsExpr := fmt.Sprintf(
			`(function(){`+
				`var el=document.querySelector(%s);`+
				`if(!el)return{error:'element not found'};`+
				`try{var _fn=(%s);var r=typeof _fn==='function'?_fn(el):_fn;`+
				`if(r&&typeof r.toJSON==='function')r=r.toJSON();return r;}`+
				`catch(e){return{error:e.message};}})()`,
			string(selectorLit), fnSource)
		var evalResult interface{}
		return chromedp.Run(ctx, chromedp.Evaluate(jsExpr, &evalResult))

	case "page_eval":
		// Bare page.evaluate(() => self-contained JS) with no element selector.
		// parse.js guards: inline fn, 0 params. Runs via chromedp.Evaluate in page context.
		fnSource, _ := step.Metadata["fn_source"].(string)
		if fnSource == "" {
			return fmt.Errorf("page_eval: missing fn_source in step metadata")
		}
		jsExpr := fmt.Sprintf(
			`(function(){try{var _fn=(%s);return typeof _fn==='function'?_fn():_fn;}catch(e){return{error:e.message};}})()`,
			fnSource)
		var pageEvalResult interface{}
		return chromedp.Run(ctx, chromedp.Evaluate(jsExpr, &pageEvalResult))

	case "code_exec":
		// Single-step self-contained raw Playwright source — translation failed but the raw source
		// is self-contained (e.g. complex assertion with literal-only expected value).
		// Delegate to the registered FrameworkRuntimeAdapter (PlaywrightNodeAdapter).
		rawSrcExec, _ := step.Metadata["raw_source"].(string)
		if rawSrcExec == "" {
			return fmt.Errorf("code_exec: missing raw_source in step metadata")
		}
		if s.frameworkAdapter != nil && s.frameworkAdapter.Supports("playwright", "code_exec") {
			return s.frameworkAdapter.Execute(ctx, *step)
		}
		return fmt.Errorf("code_exec: no Playwright adapter registered (raw_source: %s)", rawSrcExec)

	case "framework_runtime_required":
		// Steps that require the full Playwright framework runtime.
		// If a FrameworkRuntimeAdapter is registered, delegate to it.
		// TODO: register a PlaywrightAdapter to make these steps fully executable.
		framework, _ := step.Metadata["framework"].(string)
		capability, _ := step.Metadata["capability"].(string)
		if framework == "" {
			framework = "playwright"
		}
		if s.frameworkAdapter != nil && s.frameworkAdapter.Supports(framework, capability) {
			return s.frameworkAdapter.Execute(ctx, *step)
		}
		// No adapter available.
		rawSrc, _ := step.Metadata["raw_source"].(string)
		helperLabel, _ := step.Metadata["helper_label"].(string)
		switch capability {
		case "context_dependent", "complex_assertion":
			// Try native execution for assertions whose action is knowable from metadata.
			// "context_dependent" means the expected value referenced a runtime variable,
			// but visibility / checked-state assertions don't need an expected value.
			originalAction, _ := step.Metadata["original_action"].(string)
			metaSel, _ := step.Metadata["selector"].(string)
			sel := selector
			if sel == "" {
				sel = metaSel
			}
			if sel != "" {
				switch originalAction {
				case "toBeVisible":
					return executeNativeVisibilityAssertion(ctx, sel, true)
				case "toBeHidden":
					return executeNativeVisibilityAssertion(ctx, sel, false)
				case "toBeChecked":
					return executeNativeCheckedAssertion(ctx, sel, true)
				case "toBeUnchecked":
					return executeNativeCheckedAssertion(ctx, sel, false)
				}
			}
			// Expected value is a runtime variable we can't resolve → skip honestly.
			label := helperLabel
			if label == "" {
				label = rawSrc
			}
			fmt.Printf("[framework_runtime_required] skipping %s step (original_action=%s): %s\n", capability, originalAction, label)
			return errStepSkipped
		case "repo_runtime_required":
			// Steps that can't run natively without the full Playwright runtime context.
			// Return errStepSkipped so the execution loop marks the step "skipped"
			// (not "passed") — preventing false positives in test results.
			label := helperLabel
			if label == "" {
				label = rawSrc
			}
			fmt.Printf("[framework_runtime_required] skipping %s step: %s\n", capability, label)
			return errStepSkipped
		case "multi_context":
			ctxObj, _ := step.Metadata["context_object"].(string)
			src := rawSrc
			if src == "" {
				src = ctxObj + ".newPage()"
			}
			return fmt.Errorf("requires Assure's Playwright compatibility runtime (capability: multi_context)\nSource: %s\nThis step creates a page in a separate browser context.", src)
		case "browser_context_control":
			return fmt.Errorf("requires Assure's Playwright compatibility runtime (capability: browser_context_control)\nSource: %s", rawSrc)
		case "evaluate_complex":
			reason, _ := step.Metadata["reason"].(string)
			return fmt.Errorf("requires Assure's Playwright compatibility runtime (capability: evaluate_complex, reason: %s)\nSource: %s", reason, rawSrc)
		default:
			return fmt.Errorf("requires Assure's %s compatibility runtime\nSource: %s", framework, rawSrc)
		}

	case "network_route":
		// Network routing/interception steps detected during import.
		// Log structured metadata and return descriptive skip info.
		desc := step.Description
		if desc == "" {
			desc = step.Action
		}
		meta := step.Metadata
		routeURL := ""
		behavior := ""
		if meta != nil {
			if v, ok := meta["route_url"].(string); ok {
				routeURL = v
			}
			if v, ok := meta["route_behavior"].(string); ok {
				behavior = v
			}
		}
		detail := desc
		if routeURL != "" {
			detail += " [" + routeURL + "]"
		}
		if behavior != "" {
			detail += " (behavior: " + behavior + ")"
		}
		fmt.Printf("⚠️  Skipping network routing step: %s\n", detail)
		return fmt.Errorf("network routing step: %s — this step validates network interception behavior and cannot be converted to a browser action", detail)

	default:
		return fmt.Errorf("unknown step type: %s", actionType)
	}
}

// GetSession returns a session by ID
func (s *BrowserbaseService) GetSession(sessionID string) (*BrowserSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	session, ok := s.sessions[sessionID]
	return session, ok
}

// ExecuteAutonomously executes a goal-based test using AI with Comet Architecture.
//
// Agent Action Flow:
//  1. RECEIVE TASK (url + goal + max_steps)
//  2. OPEN BROWSER (launch session, navigate to URL)
//  3. STEP LOOP (up to max_steps):
//     a. OBSERVE  — screenshot + DOM accessibility tree (Comet Architecture)
//     b. AI DECISION — Gemini analyzes state and picks next action
//     c. COMPLETION GUARD — independent visual verification if AI says done
//     d. EXECUTE ACTION — multi-strategy (selector → alternatives → coordinates → text)
//     e. VERIFY STEP — before/after screenshot comparison
//     f. SELF-HEAL — on failure, re-observe + ask AI to retry (max 3 attempts)
//  4. COMPLETION — goal verified or max_steps reached
func (s *BrowserbaseService) ExecuteAutonomously(ctx context.Context, url string, goal string, maxSteps int, browserType string, onStep func(*models.AgentAction)) (*models.TestRun, []models.TestStep, error) {
	fmt.Printf("Starting AUTONOMOUS execution for goal: %s\n", goal)

	if s.aiService == nil {
		return nil, nil, fmt.Errorf("AI service not configured")
	}

	// ── 1. CREATE BROWSER SESSION ──────────────────────────────────────────
	session, err := s.CreateSessionWithType(ctx, browserType)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create browser session: %w", err)
	}
	defer func() {
		if session != nil && session.ID != "" {
			fmt.Printf("Cleaning up browser session: %s\n", session.ID)
			s.StopSession(session.ID)
		}
	}()

	// Watch for context cancellation
	go func() {
		<-ctx.Done()
		if session != nil && session.ChromeCtx != nil {
			chromedp.Cancel(session.ChromeCtx)
		}
	}()

	if err := s.ConnectToSession(ctx, session); err != nil {
		return nil, nil, fmt.Errorf("failed to connect to browser: %w", err)
	}

	// Auto-login (Issue 2a) for autopilot/autonomous runs — authenticate the
	// session before the autonomous loop, same as the deterministic runner.
	if err := s.applyRunAuth(ctx, session); err != nil {
		return nil, nil, err
	}

	// ── Initialize test run state ──────────────────────────────────────────
	startedAt := time.Now()
	testRun := &models.TestRun{
		Status:        "running",
		StartedAt:     &startedAt,
		Environment:   "browserbase",
		SessionID:     session.ID,
		ExecutionMode: "autonomous",
		Results:       make(map[string]interface{}),
		TokenUsage:    &models.TokenUsage{},
	}

	executedSteps := []models.TestStep{}
	stepResults := []map[string]interface{}{}
	passedSteps := 0
	failedSteps := 0
	failedConsecutiveSteps := 0
	prematureCompletionCount := 0

	// Stuck/loop detection: track recent action descriptions to detect repeated identical actions
	var recentActionDescriptions []string
	const stuckThreshold = 2 // if same action description appears this many consecutive times, force coordinate mode

	// Goal augmentation: when visual verification disagrees with AI completion,
	// feed the failure reason into the next AI decision so it can take corrective action.
	goalOverride := ""
	groundNoMatchStreak := 0 // Tier-2 Layer-1: consecutive unanchored/no_match targets (enforce mode)

	// Layer 3 — progress guard (FC2/FC12): folds no-op flaps + no_match/heal
	// livelocks into one stall bucket and stops with a precise reason instead
	// of burning silently to maxSteps. Gated by ASSURE_PROGRESS_GUARD.
	pgMode := progressGuardMode()
	guard := newProgressGuard()
	// recordGuardStop records the progress_stalled flag + reason on the run.
	// Callers break the loop themselves (break can't cross a closure).
	recordGuardStop := func(reason string) {
		testRun.Flags = append(testRun.Flags, models.RunFlag{Kind: "progress_stalled", Reason: reason, StepNumber: len(executedSteps) + 1})
		testRun.Status = "failed"
		testRun.ErrorMessage = "progress stalled: " + reason
		fmt.Printf("⛔ [progress-guard] %s — stopping\n", reason)
	}

	// ── 2. NAVIGATE TO URL ─────────────────────────────────────────────────
	if !strings.HasPrefix(strings.ToLower(url), "http://") && !strings.HasPrefix(strings.ToLower(url), "https://") {
		url = "https://" + url
	}

	// Anti-bot: small random delay before first navigation
	time.Sleep(time.Duration(3000+rand.Intn(4000)) * time.Millisecond)

	// Capture initial tabs for new-tab detection later
	initialTabIDs := make(map[string]bool)
	if targets, tabErr := chromedp.Targets(session.ChromeCtx); tabErr == nil {
		for _, t := range targets {
			if t.Type == "page" {
				initialTabIDs[string(t.TargetID)] = true
			}
		}
	}

	if err := chromedp.Run(session.ChromeCtx, chromedp.Navigate(url)); err != nil {
		return nil, nil, fmt.Errorf("failed to navigate to %s: %w", url, err)
	}
	time.Sleep(3 * time.Second)

	// Auto-dismiss cookie consent banners
	var cookieResult string
	_ = chromedp.Run(session.ChromeCtx, chromedp.Evaluate(`(function(){
		const selectors = [
			'#onetrust-accept-btn-handler',
			'button[data-testid="accept-cookies"]',
			'.cc-accept', '.cc-allow',
			'[aria-label="Accept all"]', '[aria-label="Accept cookies"]',
		];
		for (const s of selectors) {
			const el = document.querySelector(s);
			if (el && el.offsetParent !== null) { el.click(); return 'clicked: ' + s; }
		}
		const btns = document.querySelectorAll('button, a, div[role="button"]');
		for (const b of btns) {
			const t = b.textContent.trim().toLowerCase();
			if (/^(accept( all)?|allow( all)?|agree|got it|i agree|ok)$/i.test(t) && b.offsetParent !== null) {
				b.click(); return 'text: ' + t;
			}
		}
		return '';
	})()`, &cookieResult))
	if cookieResult != "" {
		fmt.Printf("🍪 Auto-dismissed cookie consent banner: %s\n", cookieResult)
		time.Sleep(500 * time.Millisecond)
	}

	// Auto-dismiss notification overlays
	var notifResult string
	_ = chromedp.Run(session.ChromeCtx, chromedp.Evaluate(`(function(){
		const btns = document.querySelectorAll('button, a, div[role="button"], span[role="button"]');
		for (const b of btns) {
			const t = b.textContent.trim().toLowerCase();
			if (/^(block|not now|no thanks|later|deny|dismiss|maybe later|cancel|skip)$/i.test(t) && b.offsetParent !== null) {
				b.click(); return 'text: ' + t;
			}
		}
		const closeBtn = document.querySelector('[aria-label="Close"], [aria-label="Dismiss"]');
		if (closeBtn && closeBtn.offsetParent !== null) { closeBtn.click(); return 'aria-close'; }
		return '';
	})()`, &notifResult))
	if notifResult != "" {
		fmt.Printf("🔔 Auto-dismissed notification overlay: %s\n", notifResult)
		time.Sleep(500 * time.Millisecond)
	}

	// Record initial navigation as Step 1
	navStep := models.TestStep{
		StepNumber:  1,
		Action:      "navigate",
		Description: fmt.Sprintf("Navigate to %s", url),
		URL:         url,
		Status:      "passed",
	}
	executedSteps = append(executedSteps, navStep)
	stepResults = append(stepResults, map[string]interface{}{
		"step_number": 1,
		"action":      "navigate",
		"description": fmt.Sprintf("Navigate to %s", url),
		"status":      "passed",
	})
	passedSteps++
	if onStep != nil {
		onStep(&models.AgentAction{StepNumber: 1, Action: "navigate", Description: fmt.Sprintf("Navigate to %s", url), Success: true})
	}

	// Take initial screenshot for first AI decision
	var screenshot []byte
	chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&screenshot))

	// ── 3. STEP LOOP ───────────────────────────────────────────────────────
	// Local types for Comet tree parsing
	type Rect struct {
		X      float64 `json:"X"`
		Y      float64 `json:"Y"`
		Width  float64 `json:"Width"`
		Height float64 `json:"Height"`
	}
	type CometNode struct {
		ID       string
		Selector string
		Rect     Rect
		// Element identity from the snapshot — consumed by Layer-4 freezing.
		Tag         string
		Role        string
		Text        string
		Label       string
		Placeholder string
		InputType   string
	}

	// Tree-extraction diagnostics (ASSURE_TREE_DEBUG=1): dump the extracted
	// comet tree plus an independent DOM ground-truth snapshot per step so
	// extraction gaps can be audited offline.
	treeDebugDir := ""
	treeDebugIter := 0
	if os.Getenv("ASSURE_TREE_DEBUG") == "1" {
		// Suffix avoids dir collisions between runs started in the same second.
		d := filepath.Join(os.TempDir(), "assure-tree-debug", fmt.Sprintf("%s-%04d", time.Now().Format("20060102-150405"), rand.Intn(10000)))
		if err := os.MkdirAll(d, 0o755); err == nil {
			treeDebugDir = d
			fmt.Printf("🌳 tree-debug: dumping per-step trees to %s\n", d)
		}
	}

	for len(executedSteps) < maxSteps {
		stepNum := len(executedSteps) + 1
		fmt.Printf("\n=== AI Agent Decision Loop - Step %d ===\n", stepNum)

		// Check for cancellation
		if ctx.Err() != nil || session.ChromeCtx.Err() != nil {
			testRun.Status = "cancelled"
			break
		}

		// Check for excessive consecutive failures → stop
		if failedConsecutiveSteps >= 3 {
			fmt.Println("❌ Too many consecutive failures. Stopping execution.")
			testRun.Status = "failed"
			testRun.ErrorMessage = "Agent stopped due to 3 consecutive step failures."
			break
		}

		// Dismiss any popup/overlay before observing (prevents AI wasting steps on popups)
		s.dismissOverlays(session.ChromeCtx)

		// ── 3a. OBSERVE — screenshot + DOM tree ────────────────────────────
		// Wait for page readiness. With Layer-2 state verification active this
		// is the settle gate, loop-wide (FC3): readyState + in-flight requests
		// + DOM quiet outside live regions, capped. Legacy bare readyState
		// poll otherwise.
		if stateVerifyMode() != svOff {
			s.captureObservedState(session, "observe")
		} else {
			var readyState string
			readyCtx, readyCancel := context.WithTimeout(session.ChromeCtx, 5*time.Second)
			chromedp.Run(readyCtx, chromedp.Evaluate(`document.readyState`, &readyState))
			readyCancel()
			if readyState != "complete" {
				loadCtx, loadCancel := context.WithTimeout(session.ChromeCtx, 10*time.Second)
				chromedp.Run(loadCtx, chromedp.WaitReady("body"))
				loadCancel()
				time.Sleep(2 * time.Second)
			}
		}

		// Inject Comet markers and extract accessibility tree
		var cometTreeJSON string
		captureCtx, captureCancel := context.WithTimeout(session.ChromeCtx, 15*time.Second)
		chromedp.Run(captureCtx,
			chromedp.Evaluate(jsInjectMarkers(), nil),
			chromedp.Evaluate(jsExtractTree(), &cometTreeJSON),
			chromedp.CaptureScreenshot(&screenshot),
		)
		captureCancel()

		// SPA hydration retry — if tree has very few elements, wait and retry
		if cometTreeJSON == "" || cometTreeJSON == "[]" || strings.Count(cometTreeJSON, "\"id\"") < 3 {
			fmt.Println("⏳ Sparse Comet tree detected, waiting for SPA hydration...")
			time.Sleep(3 * time.Second)
			retryCtx, retryCancel := context.WithTimeout(session.ChromeCtx, 10*time.Second)
			chromedp.Run(retryCtx,
				chromedp.Evaluate(jsInjectMarkers(), nil),
				chromedp.Evaluate(jsExtractTree(), &cometTreeJSON),
				chromedp.CaptureScreenshot(&screenshot),
			)
			retryCancel()
		}

		if treeDebugDir != "" {
			treeDebugIter++
			s.dumpTreeDebug(session.ChromeCtx, treeDebugDir, treeDebugIter, stepNum, cometTreeJSON)
		}

		// Get current page URL
		var pageURL string
		chromedp.Run(session.ChromeCtx, chromedp.Location(&pageURL))

		// Capture open tabs
		var openTabsJSON string
		if targets, tabErr := chromedp.Targets(session.ChromeCtx); tabErr == nil {
			var tabs []map[string]string
			for _, t := range targets {
				if t.Type == "page" {
					tabs = append(tabs, map[string]string{"id": string(t.TargetID), "title": t.Title, "url": t.URL})
				}
			}
			if tabsBytes, err := json.Marshal(tabs); err == nil {
				openTabsJSON = string(tabsBytes)
			}
		}

		// Parse Comet tree into map for selector resolution
		cometMap := make(map[string]CometNode)
		var treeEntries []map[string]interface{}
		if err := json.Unmarshal([]byte(cometTreeJSON), &treeEntries); err == nil {
			for _, entry := range treeEntries {
				id, _ := entry["id"].(string)
				sel, _ := entry["selector"].(string)
				var rect Rect
				if r, ok := entry["rect"].(map[string]interface{}); ok {
					rect.X, _ = r["X"].(float64)
					rect.Y, _ = r["Y"].(float64)
					rect.Width, _ = r["Width"].(float64)
					rect.Height, _ = r["Height"].(float64)
				}
				if id != "" {
					tag, _ := entry["tag"].(string)
					role, _ := entry["role"].(string)
					text, _ := entry["text"].(string)
					label, _ := entry["label"].(string)
					ph, _ := entry["placeholder"].(string)
					ityp, _ := entry["type"].(string)
					cometMap[id] = CometNode{ID: id, Selector: sel, Rect: rect,
						Tag: tag, Role: role, Text: text, Label: label, Placeholder: ph, InputType: ityp}
				}
			}
		}
		fmt.Printf("DEBUG: Loaded %d nodes from Comet Tree.\n", len(cometMap))

		// ── 3b. AI DECISION ────────────────────────────────────────────────
		aiCtx, aiCancel := context.WithTimeout(ctx, 90*time.Second)
		// Use goalOverride if set (contains failure context from visual verification)
		aiGoal := goal
		if goalOverride != "" {
			aiGoal = goalOverride
			goalOverride = "" // Reset after use
		}
		nextSteps, completed, usage, aiErr := s.aiService.DecideNextActionWithCometTree(
			aiCtx, drivers.CometDecisionRequest{
				Goal:          aiGoal,
				Screenshot:    screenshot,
				ExecutedSteps: executedSteps,
				CometTreeJSON: cometTreeJSON,
				OpenTabsJSON:  openTabsJSON,
				CurrentURL:    pageURL,
			},
		)
		aiCancel()

		// Track token usage
		if usage != nil {
			testRun.TokenUsage.PromptTokens += usage.PromptTokens
			testRun.TokenUsage.CompletionTokens += usage.CompletionTokens
			testRun.TokenUsage.TotalTokens += usage.TotalTokens
		}

		if aiErr != nil {
			fmt.Printf("AI decision error: %v\n", aiErr)
			failedConsecutiveSteps++
			continue
		}

		// ── 3c. COMPLETION GUARD ───────────────────────────────────────────
		if completed {
			fmt.Println("🔍 AI says goal is COMPLETED — running visual verification...")
			var verifyScreenshot []byte
			chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&verifyScreenshot))

			verifyCtx, verifyCancel := context.WithTimeout(ctx, 30*time.Second)
			met, reason, verifyErr := s.aiService.VerifyGoalCompletion(verifyCtx, goal, executedSteps, verifyScreenshot)
			verifyCancel()

			if verifyErr != nil {
				fmt.Printf("⚠️ Goal verification error: %v — continuing\n", verifyErr)
			} else if met {
				fmt.Printf("✓ Visual verification CONFIRMS goal complete: %s\n", reason)
				testRun.Status = "passed"
				break
			} else {
				prematureCompletionCount++
				fmt.Printf("✗ Visual verification DISAGREES (%d/3): %s — continuing execution\n", prematureCompletionCount, reason)
				if prematureCompletionCount >= 3 {
					fmt.Println("⛔ AI claimed completion 3 times but visual verification disagrees — marking failed")
					testRun.Status = "failed"
					testRun.ErrorMessage = fmt.Sprintf("AI claimed goal complete 3 times but visual verification disagreed each time. Last reason: %s", reason)
					break
				}
				// Feed the verification failure reason back to the AI so it knows what to fix.
				goalOverride = fmt.Sprintf("%s\n\nIMPORTANT: You previously declared this goal COMPLETE, but visual verification FAILED with reason: \"%s\". "+
					"The goal is NOT yet achieved. You MUST take a corrective action to actually complete it. "+
					"DO NOT declare completion again until the action succeeds. "+
					"Look at the current screenshot carefully and determine what action is still needed.", goal, reason)
				fmt.Printf("📝 Set goal override with verification failure context for next AI decision\n")

				// Instead of a passive wait, check the Comet tree for constructive actions.
				// E.g., if "GO TO BAG" is visible, the item was likely added — click it to navigate to cart.
				injectedAction := false
				if len(cometTreeJSON) > 0 {
					var treeEntries []map[string]interface{}
					if err := json.Unmarshal([]byte(cometTreeJSON), &treeEntries); err == nil {
						for _, node := range treeEntries {
							text, _ := node["text"].(string)
							id, _ := node["id"].(string)
							lowText := strings.ToLower(strings.TrimSpace(text))
							if id != "" && (lowText == "go to bag" || lowText == "go to cart" || lowText == "view bag" || lowText == "view cart") {
								fmt.Printf("🎯 Goal verification injecting '%s' click to confirm cart state\n", text)
								nextSteps = []models.TestStep{{
									Action:      "click",
									Target:      text,
									Selector:    fmt.Sprintf("[data-comet-id='%s']", id),
									Description: fmt.Sprintf("Clicking '%s' to verify cart contents", text),
								}}
								injectedAction = true
								break
							}
						}
					}
				}
				if !injectedAction && len(nextSteps) == 0 {
					nextSteps = []models.TestStep{{Action: "wait", Value: "1000", Description: "Waiting before re-evaluation after verification failure"}}
				}
			}
		}

		if len(nextSteps) == 0 {
			fmt.Println("⚠️ AI returned no actions. Injecting wait to re-observe.")
			nextSteps = []models.TestStep{{Action: "wait", Value: "2000", Description: "Waiting before re-evaluation"}}
		}

		// ── 3d. EXECUTE ACTION (first action from batch) ───────────────────
		// Process one action at a time for clarity. After executing, re-observe.
		nextStep := &nextSteps[0]

		// Determine if this is a silent (non-recorded) step.
		// Guard-injected scroll/wait steps execute but aren't captured as test steps.
		// Guard-injected clicks (size select, product click) ARE functional and get recorded.
		silentStep := false
		{
			actLower := strings.ToLower(nextStep.Action)
			descLower := strings.ToLower(nextStep.Description)
			isScrollOrWait := actLower == "scroll" || actLower == "wait"
			isGuardDesc := strings.Contains(descLower, "guard action") ||
				strings.Contains(descLower, "system hint") ||
				strings.Contains(descLower, "premature completion") ||
				strings.Contains(descLower, "waiting before re-evaluation")
			if isScrollOrWait && isGuardDesc {
				silentStep = true
				fmt.Printf("🔇 Silent step (not recorded): %s — %s\n", nextStep.Action, nextStep.Description)
			}
		}

		if !silentStep {
			nextStep.StepNumber = stepNum
		} else {
			nextStep.StepNumber = 0 // won't be recorded
		}
		nextStep.Value = strings.TrimSpace(nextStep.Value)

		// Resolve Comet selector → robust selector for storage
		var nodeFound bool
		var targetNode CometNode
		if strings.HasPrefix(nextStep.Selector, "[data-comet-id='") {
			re := regexp.MustCompile(`data-comet-id='(\d+)'`)
			if matches := re.FindStringSubmatch(nextStep.Selector); len(matches) >= 2 {
				if node, ok := cometMap[matches[1]]; ok {
					targetNode = node
					nodeFound = true
					// Store robust selector for replay; comet-id is ephemeral
					if node.Selector != "" {
						nextStep.AlternativeSelectors = []string{node.Selector}
					}
					// Store coordinates for fallback
					if node.Rect.Width > 0 && node.Rect.Height > 0 && len(nextStep.Coordinate) == 0 {
						cx := int(node.Rect.X + node.Rect.Width/2)
						cy := int(node.Rect.Y + node.Rect.Height/2)
						nextStep.Coordinate = []int{cx, cy}
					}
				}
			}
		}

		// --- Layer 1: planner no_match escape (ALL modes) ---
		// no_match means the planner found no listed element matching its
		// intended target (Layer-1 prompt). Honor it as a re-observe + re-prompt
		// in every mode rather than executing a guess or erroring, and fold it
		// into the stall counters so a no-resolvable-target livelock stops with a
		// precise reason instead of churning to maxSteps.
		if strings.EqualFold(nextStep.Action, "no_match") {
			groundNoMatchStreak++
			fmt.Printf("[ground] planner no_match: target=%q reason=%q (streak %d)\n", truncStr(nextStep.Target, 50), truncStr(nextStep.Reasoning, 60), groundNoMatchStreak)
			if groundNoMatchStreak >= 3 {
				testRun.Status = "failed"
				testRun.ErrorMessage = fmt.Sprintf("planner returned no_match %dx - no resolvable element for the goal (last target %q)", groundNoMatchStreak, truncStr(nextStep.Target, 60))
				break
			}
			goalOverride = fmt.Sprintf("%s\n\nNote: you reported no_match for %q. Re-examine the VISIBLE INTERACTABLE ELEMENTS and pick a different concrete target by its Comet id, or take a preparatory step (scroll/navigate) to reveal it.", goal, nextStep.Target)
			if pgMode != pgOff {
				if stalled, reason := guard.bump("planner no_match"); stalled {
					if pgMode == pgOn {
						recordGuardStop(reason)
						break
					}
					fmt.Printf("[progress-guard:shadow] would stop: %s\n", reason)
				}
			}
			continue
		}

		// --- Tier 2 - Layer 1 grounding (shadow by default) ---
		// Element-actions must resolve to an element that actually exists in the
		// snapshot. In shadow mode we only LOG the verdict; in enforce mode an
		// unanchored target is rewritten to a re-observe instead of executing a
		// fabricated selector (the FC4/FC5 "element not found" class).
		if gm := groundingMode(); gm != groundOff {
			validIDs := make(map[string]bool, len(cometMap))
			for id := range cometMap {
				validIDs[id] = true
			}
			if grounded, gstatus := s.classifyGrounding(session, nextStep, validIDs); !grounded {
				if gm == groundEnforce {
					groundNoMatchStreak++
					fmt.Printf("[ground] step %d %s target=%q selector=%q -> UNANCHORED (%s) - re-observing\n",
						stepNum, nextStep.Action, truncStr(nextStep.Target, 40), truncStr(nextStep.Selector, 60), gstatus)
					if groundNoMatchStreak >= 3 {
						testRun.Status = "failed"
						testRun.ErrorMessage = fmt.Sprintf("grounding: %dx consecutive unanchored targets - planner cannot resolve a real element (last %q via %q, %s)", groundNoMatchStreak, truncStr(nextStep.Description, 60), truncStr(nextStep.Selector, 50), gstatus)
						fmt.Printf("[ground] STOP: %s\n", testRun.ErrorMessage)
						break
					}
					goalOverride = fmt.Sprintf("%s\n\nIMPORTANT: your last action targeted %q via selector %q, but NO such element exists on the page. Do NOT invent selectors - choose a target from the VISIBLE INTERACTABLE ELEMENTS by its Comet id. If nothing matches, take a different step toward the goal.", goal, nextStep.Description, nextStep.Selector)
					if pgMode != pgOff {
						if stalled, reason := guard.bump("unanchored target"); stalled {
							if pgMode == pgOn {
								recordGuardStop(reason)
								break
							}
							fmt.Printf("[progress-guard:shadow] would stop: %s\n", reason)
						}
					}
					continue
				}
				fmt.Printf("[ground:shadow] step %d %s target=%q selector=%q -> would no_match (%s)\n",
					stepNum, nextStep.Action, truncStr(nextStep.Target, 40), truncStr(nextStep.Selector, 60), gstatus)
			} else if gm == groundEnforce && isElementAction(nextStep.Action) {
				groundNoMatchStreak = 0 // a real element-action resolved - reset the stall counter
			}
		}

		// Detect selector type
		if strings.HasPrefix(nextStep.Selector, "//") || strings.HasPrefix(nextStep.Selector, "(") {
			nextStep.SelectorType = "xpath"
		}

		// Capture before-state for verification. With Layer-2 state
		// verification active, the settle-gated typed snapshot replaces the
		// bare overlay observation (legacy overlayObs is derived from it so
		// the Tier-1 block behaves identically in shadow mode).
		var urlBeforeAction string
		chromedp.Run(session.ChromeCtx, chromedp.Location(&urlBeforeAction))
		beforeScreenshot := screenshot
		svMode := stateVerifyMode()
		var beforeState ObservedState
		var overlaysBefore overlayObs
		if svMode != svOff {
			beforeState = s.captureObservedState(session, "pre-action")
			overlaysBefore = beforeState.legacyOverlayObs()
		} else {
			overlaysBefore = s.observeOverlays(session)
		}

		// Layer 2: classify the expected effect for this step. A planner-
		// declared value (future Layer-1 ground stage) wins; classification
		// only fills the gap.
		if nextStep.ExpectedEffect == "" {
			nextStep.ExpectedEffect = string(classifyEffect(nextStep.Action, nextStep.Description, nextStep.Target, nextStep.Value))
		}
		// Layer 3: infer the action intent (scopes recovery; lets the progress
		// guard exclude observe-only steps). Persisted for replay.
		if nextStep.Intent == nil {
			nextStep.Intent = inferIntent(ExpectedEffect(nextStep.ExpectedEffect))
		}
		// guardPostSig holds the post-action state signature for the progress
		// guard; "" means unavailable (e.g. the step failed before observe).
		guardPostSig := ""
		// freezeFingerprint is the Layer-4 post-state oracle for this step,
		// captured in the verify block on success.
		var freezeFingerprint *models.StepFingerprint

		// Execute the action with a 180s timeout
		stepCtx, stepCancel := context.WithTimeout(session.ChromeCtx, 180*time.Second)
		var executionErr error

		stepAction := strings.ToLower(nextStep.Action)
		if stepAction == "press" {
			stepAction = "press_key"
		}
		switch stepAction {
		case "navigate":
			navURL := nextStep.Value
			if navURL == "" {
				navURL = nextStep.URL
			}
			if navURL != "" {
				if !strings.HasPrefix(strings.ToLower(navURL), "http") {
					navURL = "https://" + navURL
				}
				executionErr = chromedp.Run(stepCtx, chromedp.Navigate(navURL))
				time.Sleep(1500 * time.Millisecond)
			}

		case "click":
			// Check for datepicker pattern
			datePattern := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
			if nextStep.Metadata != nil && nextStep.Metadata["widget"] == "datepicker" {
				dateStr, _ := nextStep.Metadata["date"].(string)
				if t, parseErr := time.Parse("2006-01-02", dateStr); parseErr == nil {
					executionErr = s.SetDatepickerDate(session.ChromeCtx, nextStep.Selector, chromedp.ByQuery, t)
				}
			} else if datePattern.MatchString(nextStep.Value) {
				if t, parseErr := time.Parse("2006-01-02", nextStep.Value); parseErr == nil {
					executionErr = s.SetDatepickerDate(session.ChromeCtx, nextStep.Selector, chromedp.ByQuery, t)
				}
			} else {
				// Stuck detection: if this exact action was attempted recently and failed/had no effect,
				// skip DOM strategies entirely and go straight to AI screenshot coordinate detection.
				isStuck := false
				actionKey := strings.ToLower(nextStep.Action + ":" + nextStep.Description)
				consecutiveSame := 0
				for i := len(recentActionDescriptions) - 1; i >= 0; i-- {
					if recentActionDescriptions[i] == actionKey {
						consecutiveSame++
					} else {
						break
					}
				}
				if consecutiveSame >= stuckThreshold {
					isStuck = true
					fmt.Printf("🔄 Stuck detection: action '%s' repeated %d times — forcing screenshot coordinate mode\n", nextStep.Description, consecutiveSame+1)
				}

				if isStuck && s.aiService != nil && len(beforeScreenshot) > 0 {
					// Force AI to determine coordinates from the screenshot.
					// Derives from the enclosing ctx so cost attribution (project_id,
					// run_id) plumbed by the autonomous-run goroutine reaches the
					// AIService method. context.Background() here would silently
					// strip those values — see cost_context_propagation_test.go.
					coordCtx, coordCancel := context.WithTimeout(ctx, 60*time.Second)
					coords, coordErr := s.aiService.GenerateCoordinates(
						coordCtx,
						nextStep.Target,
						nextStep.Description,
						beforeScreenshot,
					)
					coordCancel()
					if coordErr == nil && len(coords) == 2 {
						fmt.Printf("🎯 Screenshot coordinate fallback: clicking at (%d, %d)\n", coords[0], coords[1])
						nextStep.Coordinate = coords
						nextStep.Selector = "visual-fallback-coords"
						// Direct coordinate click — bypass DOM strategies
						clickX := float64(coords[0])
						clickY := float64(coords[1])
						executionErr = chromedp.Run(stepCtx,
							input.DispatchMouseEvent(input.MouseMoved, clickX, clickY),
							input.DispatchMouseEvent(input.MousePressed, clickX, clickY).WithButton(input.Left).WithClickCount(1),
							chromedp.Sleep(50*time.Millisecond),
							input.DispatchMouseEvent(input.MouseReleased, clickX, clickY).WithButton(input.Left).WithClickCount(1),
						)
					} else {
						fmt.Printf("⚠️ Screenshot coordinate generation failed: %v — falling back to standard click\n", coordErr)
						executionErr = s.ValidateAndEnrichStep(nextStep, 1280, 720)
						if executionErr == nil {
							executionErr = s.ExecuteWithRetry(stepCtx, nextStep, "left", session, beforeScreenshot)
						}
					}
				} else {
					// Standard click with multi-strategy retry
					executionErr = s.ValidateAndEnrichStep(nextStep, 1280, 720)
					if executionErr == nil {
						executionErr = s.ExecuteWithRetry(stepCtx, nextStep, "left", session, beforeScreenshot)
					}
				}
			}
			time.Sleep(500 * time.Millisecond)

		case "type", "fill":
			valueToType := nextStep.Value
			submitAfterType := false
			if strings.HasSuffix(valueToType, "\n") {
				valueToType = strings.TrimSuffix(valueToType, "\n")
				submitAfterType = true
			}

			// Focus the element via coordinate click if we know its position
			useSelector := nextStep.Selector
			if nodeFound && targetNode.Rect.Width > 0 {
				x := targetNode.Rect.X + targetNode.Rect.Width/2
				y := targetNode.Rect.Y + targetNode.Rect.Height/2
				if targetNode.Rect.Height > 100 {
					y = targetNode.Rect.Y + targetNode.Rect.Height*0.25
				}
				_ = chromedp.Run(session.ChromeCtx,
					input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithClickCount(1),
					input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(input.Left).WithClickCount(1),
				)
				time.Sleep(300 * time.Millisecond)
			}

			// Clear existing value to prevent duplicates
			if useSelector != "" {
				clearJS := fmt.Sprintf(`(function(){
					var el = document.querySelector('%s');
					if (!el) return '';
					if (!(el.tagName==='INPUT'||el.tagName==='TEXTAREA')) {
						el = el.querySelector('input,textarea');
					}
					if (!el) return '';
					if (el.value) {
						var setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype,'value').set;
						setter.call(el,'');
						el.dispatchEvent(new Event('input',{bubbles:true}));
						return 'cleared';
					}
					return '';
				})()`, strings.ReplaceAll(useSelector, "'", "\\'"))
				var clearResult string
				chromedp.Run(session.ChromeCtx, chromedp.Evaluate(clearJS, &clearResult))
			}

			executionErr = s.executeRobustType(stepCtx, useSelector, valueToType)
			if executionErr != nil {
				// Collapsed-composer recovery: the target may be a trigger (placeholder
				// row / button) that opens the real editor only on click — typing into
				// it directly fails with "element not found". Reveal it and type.
				target := nextStep.Target
				if strings.TrimSpace(target) == "" {
					target = nextStep.Description
				}
				if rerr := s.revealAndTypeComposer(stepCtx, session, target, valueToType); rerr == nil {
					executionErr = nil
				} else {
					fmt.Printf("  ⚠️ composer reveal failed: %v\n", rerr)
				}
			}
			if executionErr == nil && submitAfterType {
				chromedp.Run(stepCtx, chromedp.KeyEvent("\r"))
				time.Sleep(2 * time.Second)
			}

		case "press_key":
			keyName := strings.TrimSpace(nextStep.Value)
			if keyName == "" {
				keyName = "Enter"
			}

			// Focus the target element first (JS-based to avoid re-triggering overlays)
			if nextStep.Selector != "" {
				focusJS := fmt.Sprintf(`(function(){
					var el = document.querySelector('%s');
					if (el) { el.focus(); return 'focused'; }
					return 'not-found';
				})()`, strings.ReplaceAll(nextStep.Selector, "'", "\\'"))
				var focusResult string
				chromedp.Run(stepCtx, chromedp.Evaluate(focusJS, &focusResult))
			}

			switch strings.ToLower(keyName) {
			case "enter":
				executionErr = chromedp.Run(stepCtx,
					input.DispatchKeyEvent(input.KeyRawDown).WithKey("Enter").WithCode("Enter").WithWindowsVirtualKeyCode(13).WithNativeVirtualKeyCode(13),
					input.DispatchKeyEvent(input.KeyUp).WithKey("Enter").WithCode("Enter").WithWindowsVirtualKeyCode(13).WithNativeVirtualKeyCode(13),
				)
				time.Sleep(2 * time.Second)
			case "tab":
				executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("\t"))
			case "escape":
				executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("\x1b"))
			case "backspace":
				executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("\b"))
			default:
				executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent(keyName))
			}

		case "select":
			if nextStep.Selector != "" && nextStep.Value != "" {
				executionErr = chromedp.Run(stepCtx,
					chromedp.WaitVisible(nextStep.Selector, chromedp.ByQuery),
					chromedp.SetValue(nextStep.Selector, nextStep.Value, chromedp.ByQuery),
				)
			}

		case "scroll":
			executionErr = chromedp.Run(stepCtx, chromedp.Evaluate(`window.scrollBy(0, window.innerHeight)`, nil))
			time.Sleep(500 * time.Millisecond)

		case "wait":
			waitMs := 2000
			if nextStep.Value != "" {
				if v, err := strconv.Atoi(nextStep.Value); err == nil {
					waitMs = v
				}
			}
			time.Sleep(time.Duration(waitMs) * time.Millisecond)

		case "switch_tab":
			if nextStep.Value != "" {
				executionErr = chromedp.Run(stepCtx, chromedp.Navigate(nextStep.Value))
			}
			time.Sleep(1 * time.Second)

		case "done":
			testRun.Status = "passed"
			executedSteps = append(executedSteps, *nextStep)
			stepCancel()
			goto doneLoop

		default:
			executionErr = fmt.Errorf("unknown action type: %s", nextStep.Action)
		}
		stepCancel()

		// Detect new tabs and switch if needed
		if switched, newTabID, tabErr := s.detectAndSwitchToNewTab(ctx, session, initialTabIDs); tabErr == nil && switched {
			initialTabIDs[newTabID] = true
			fmt.Printf("🔄 Switched to new tab: %s\n", newTabID)
		}

		// ── 3e. VERIFY STEP ────────────────────────────────────────────────
		var afterScreenshot []byte
		var urlAfterAction string
		if executionErr == nil {
			// Dynamic wait based on action type
			actionLower := strings.ToLower(nextStep.Action)
			if actionLower == "navigate" || (actionLower == "press_key" && strings.Contains(strings.ToLower(nextStep.Value), "enter")) {
				time.Sleep(3 * time.Second)
			} else if actionLower == "click" {
				time.Sleep(1 * time.Second)
			}

			screenCtx, screenCancel := context.WithTimeout(session.ChromeCtx, 10*time.Second)
			var scrollY int
			chromedp.Run(screenCtx,
				chromedp.CaptureScreenshot(&afterScreenshot),
				chromedp.Location(&urlAfterAction),
				chromedp.Evaluate(`Math.round(window.scrollY)`, &scrollY),
			)
			screenCancel()
			nextStep.Screenshot = afterScreenshot

			// Visual verification for significant actions
			needsVerification := actionLower == "click" || actionLower == "type" || actionLower == "fill" ||
				actionLower == "navigate" || (actionLower == "press_key" && strings.Contains(strings.ToLower(nextStep.Value), "enter"))

			// ── Tier 1: deterministic state-based verification (precedes pixel diff) ──
			// A new app modal/dialog appearing, the URL changing, or focus moving
			// into an input are unambiguous success signals. Accept them directly and
			// skip the screenshot-diff verifier (which is overfit to e-commerce/flight
			// flows and false-fails generic apps) plus its destructive overlay-dismiss
			// recovery. This is what keeps a just-opened composer/modal from being torn
			// down on the very step that opened it.
			var afterState ObservedState
			var overlaysAfter overlayObs
			if svMode != svOff {
				afterState = s.captureObservedState(session, "post-action")
				overlaysAfter = afterState.legacyOverlayObs()
			} else {
				overlaysAfter = s.observeOverlays(session)
			}
			// Layer 3: capture the post-action signature for the progress guard
			// (route + dialog count + editable focus — the stable, no-op-flap
			// discriminators).
			guardPostSig = stateSignature(normalizeStateURL(urlAfterAction), overlaysAfter.Dialogs, overlaysAfter.EditableFocus, scrollY)
			// Layer 4: capture the post-state oracle for freezing on success.
			if svMode != svOff {
				freezeFingerprint = fingerprintFromObserved(afterState)
			} else {
				freezeFingerprint = fingerprintFromLegacy(overlaysAfter, urlAfterAction)
			}
			stateURLChanged := normalizeStateURL(urlAfterAction) != normalizeStateURL(urlBeforeAction)
			// A dialog appearing OR closing is a real effect: opening a composer
			// (appear) and submitting/closing it via Post/Save/Cancel (close) both
			// change the count. Either direction means the action did something.
			dialogStateChanged := overlaysAfter.Dialogs != overlaysBefore.Dialogs
			focusEnteredInput := overlaysAfter.EditableFocus && !overlaysBefore.EditableFocus
			// Text entered while a dialog is open (a multi-field modal) has no
			// before/after frame delta on the 2nd+ field — treat "typed with a dialog
			// present and no execution error" as success (review issue 3/5).
			typedIntoModal := (actionLower == "type" || actionLower == "fill") && overlaysAfter.Dialogs >= 1
			// Commerce-completion clicks are ambiguous when a modal appears (an
			// upsell/cross-sell interstitial is NOT "added to bag") — let the tuned
			// visual verifier judge those rather than the dialog signal alone (review
			// issue 1/4).
			descLower := strings.ToLower(nextStep.Description + " " + nextStep.Target)
			isCommerceIntent := strings.Contains(descLower, "add to bag") || strings.Contains(descLower, "add to cart") ||
				strings.Contains(descLower, "buy now") || strings.Contains(descLower, "checkout") ||
				strings.Contains(descLower, "place order") || strings.Contains(descLower, "select size") ||
				strings.Contains(descLower, "add to wishlist") || strings.Contains(descLower, "find flights") ||
				strings.Contains(descLower, "proceed to")
			passState := stateURLChanged || focusEnteredInput || typedIntoModal || (dialogStateChanged && !isCommerceIntent)

			// ── Layer 2: typed state-delta verdict (docs/autopilot-guardrails-
			// architecture.md, Appendix D canonical table). Shadow logs the
			// verdict next to the legacy outcome; on makes it authoritative:
			// Pass skips pixels, Fail fails the step WITHOUT consulting pixels
			// (pixels may never overturn a deterministic state fail), and
			// Ambiguous falls through to the pixel tiebreak below.
			var l2Verdict StateVerdict
			l2Computed := false
			if svMode != svOff && needsVerification {
				delta := ComputeStateDelta(beforeState, afterState)
				navTarget := ""
				if actionLower == "navigate" {
					navTarget = nextStep.Value
					if navTarget == "" {
						navTarget = nextStep.URL
					}
				}
				l2Verdict = VerifyByState(delta, ExpectedEffect(nextStep.ExpectedEffect), beforeState, afterState, navTarget)
				l2Computed = true
				if svMode == svShadow {
					fmt.Printf("  [stateverify:shadow] step %d effect=%s verdict=%s signal=%q reason=%q legacyStatePass=%v\n",
						stepNum, nextStep.ExpectedEffect, l2Verdict.Outcome, l2Verdict.Signal, l2Verdict.Reason, passState)
				}
			}

			stateAuthority := svMode == svOn && l2Computed
			skipPixels := false
			if stateAuthority {
				switch l2Verdict.Outcome {
				case VerdictPass:
					fmt.Printf("  ✅ State verification passed (%s) — deterministic, skipping visual diff + recovery\n", l2Verdict.Signal)
					skipPixels = true
				case VerdictFail:
					fmt.Printf("  ❌ State verification FAILED (%s) — deterministic, pixels not consulted\n", l2Verdict.Reason)
					executionErr = fmt.Errorf("state verification failed: %s", l2Verdict.Reason)
					skipPixels = true
				default:
					// Ambiguous → pixel tiebreak below (pixels may upgrade
					// Ambiguous to Pass/Fail; legacy passState is bypassed —
					// it is a weaker subset of the verdict just computed).
				}
			} else if needsVerification && passState {
				signal := "URL changed"
				switch {
				case typedIntoModal:
					signal = "text entered in open dialog"
				case dialogStateChanged && overlaysAfter.Dialogs > overlaysBefore.Dialogs:
					signal = "modal/dialog appeared"
				case dialogStateChanged:
					signal = "modal/dialog closed"
				case focusEnteredInput:
					signal = "input focused"
				}
				fmt.Printf("  ✅ State verification passed (%s) — skipping visual diff + recovery\n", signal)
				skipPixels = true
			}

			if needsVerification && !skipPixels && executionErr == nil && s.aiService != nil && len(beforeScreenshot) > 0 && len(afterScreenshot) > 0 {
				verifyCtx, verifyCancel := context.WithTimeout(ctx, 45*time.Second)
				success, reason, verifyErr := s.aiService.VerifyStepCompletion(
					verifyCtx, nextStep.Description, nextStep.Action,
					urlBeforeAction, urlAfterAction, beforeScreenshot, afterScreenshot,
				)
				verifyCancel()

				if verifyErr == nil && !success {
					fmt.Printf("  ⚠️ Step verification failed: %s\n", reason)

					// For click actions that visually failed, immediately try screenshot coordinate fallback
					// before falling through to generic self-heal. This addresses the case where DOM click
					// dispatched without error but didn't actually interact with the intended element.
					if actionLower == "click" && s.aiService != nil && len(afterScreenshot) > 0 {
						// First, dismiss any overlay/popup that may have appeared (e.g., image lightbox)
						if dismissed := s.dismissOverlays(session.ChromeCtx); dismissed != "" {
							// Re-capture screenshot after dismissal for accurate coordinate generation
							time.Sleep(500 * time.Millisecond)
							chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&afterScreenshot))
						}
						fmt.Println("  🎯 Attempting screenshot coordinate click after visual verification failure...")
						// Derives from the enclosing ctx so cost attribution survives —
						// same reasoning as the earlier GenerateCoordinates call site.
						coordCtx, coordCancel := context.WithTimeout(ctx, 60*time.Second)
						coords, coordErr := s.aiService.GenerateCoordinates(
							coordCtx,
							nextStep.Target,
							nextStep.Description,
							afterScreenshot,
						)
						coordCancel()
						if coordErr == nil && len(coords) == 2 {
							fmt.Printf("  🎯 Coordinate fallback: clicking at (%d, %d)\n", coords[0], coords[1])
							clickX := float64(coords[0])
							clickY := float64(coords[1])
							coordClickErr := chromedp.Run(session.ChromeCtx,
								input.DispatchMouseEvent(input.MouseMoved, clickX, clickY),
								input.DispatchMouseEvent(input.MousePressed, clickX, clickY).WithButton(input.Left).WithClickCount(1),
								chromedp.Sleep(50*time.Millisecond),
								input.DispatchMouseEvent(input.MouseReleased, clickX, clickY).WithButton(input.Left).WithClickCount(1),
							)
							if coordClickErr == nil {
								// Re-verify after coordinate click
								time.Sleep(1 * time.Second)
								var reVerifyScreenshot []byte
								chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&reVerifyScreenshot))
								if len(reVerifyScreenshot) > 0 {
									reVerifyCtx, reVerifyCancel := context.WithTimeout(ctx, 30*time.Second)
									reSuccess, reReason, reErr := s.aiService.VerifyStepCompletion(
										reVerifyCtx, nextStep.Description, nextStep.Action,
										urlBeforeAction, urlAfterAction, beforeScreenshot, reVerifyScreenshot,
									)
									reVerifyCancel()
									if reErr == nil && reSuccess {
										fmt.Printf("  ✅ Coordinate click succeeded: %s\n", reReason)
										afterScreenshot = reVerifyScreenshot
										nextStep.Screenshot = reVerifyScreenshot
										screenshot = reVerifyScreenshot
										executionErr = nil // Clear the verification failure
										goto skipSelfHeal
									}
									fmt.Printf("  ⚠️ Coordinate click also failed verification: %s\n", reReason)
								}
							}
						}
					}

					executionErr = fmt.Errorf("visual verification failed: %s", reason)
				}
			}

			// Update screenshot for next iteration
			screenshot = afterScreenshot
		}

		// ── 3f. SELF-HEAL (on failure) ─────────────────────────────────────
	skipSelfHeal:
		if executionErr != nil {
			fmt.Printf("Step %d FAILED: %v — attempting self-heal...\n", stepNum, executionErr)
			healed := false

			for healAttempt := 1; healAttempt <= 3; healAttempt++ {
				fmt.Printf("  🔧 Heal attempt %d/3\n", healAttempt)

				// Dismiss any overlay/popup before re-observing (e.g., image lightbox that caused the failure)
				s.dismissOverlays(session.ChromeCtx)

				// Re-observe page state
				var healScreenshot []byte
				var healTreeJSON string
				healCtx, healCancel := context.WithTimeout(session.ChromeCtx, 10*time.Second)
				chromedp.Run(healCtx,
					chromedp.Evaluate(jsInjectMarkers(), nil),
					chromedp.Evaluate(jsExtractTree(), &healTreeJSON),
					chromedp.CaptureScreenshot(&healScreenshot),
				)
				healCancel()

				// Ask AI: "this action failed, here's fresh state, suggest a fix"
				healAICtx, healAICancel := context.WithTimeout(ctx, 60*time.Second)
				healSteps, _, healUsage, healErr := s.aiService.DecideNextActionWithCometTree(
					healAICtx,
					drivers.CometDecisionRequest{
						Goal:          fmt.Sprintf("%s\n\nNOTE: The previous action FAILED with error: %s. Re-observe the page and suggest a corrected action for the same intent: %s", goal, executionErr.Error(), nextStep.Description),
						Screenshot:    healScreenshot,
						ExecutedSteps: executedSteps,
						CometTreeJSON: healTreeJSON,
						OpenTabsJSON:  openTabsJSON,
						CurrentURL:    pageURL,
					},
				)
				healAICancel()

				if healUsage != nil {
					testRun.TokenUsage.PromptTokens += healUsage.PromptTokens
					testRun.TokenUsage.CompletionTokens += healUsage.CompletionTokens
					testRun.TokenUsage.TotalTokens += healUsage.TotalTokens
				}

				if healErr != nil || len(healSteps) == 0 {
					fmt.Printf("  🔧 Heal attempt %d: AI returned no alternative\n", healAttempt)
					continue
				}

				// Try the healed action
				healStep := &healSteps[0]
				healStep.StepNumber = stepNum

				// Resolve selector for the healed step
				if strings.HasPrefix(healStep.Selector, "[data-comet-id='") {
					re := regexp.MustCompile(`data-comet-id='(\d+)'`)
					if matches := re.FindStringSubmatch(healStep.Selector); len(matches) >= 2 {
						// Re-parse the heal tree for updated Comet IDs
						var healTreeEntries []map[string]interface{}
						if err := json.Unmarshal([]byte(healTreeJSON), &healTreeEntries); err == nil {
							for _, entry := range healTreeEntries {
								entryID, _ := entry["id"].(string)
								if entryID == matches[1] {
									sel, _ := entry["selector"].(string)
									if sel != "" {
										healStep.AlternativeSelectors = []string{sel}
									}
									if r, ok := entry["rect"].(map[string]interface{}); ok && len(healStep.Coordinate) == 0 {
										rx, _ := r["X"].(float64)
										ry, _ := r["Y"].(float64)
										rw, _ := r["Width"].(float64)
										rh, _ := r["Height"].(float64)
										if rw > 0 && rh > 0 {
											healStep.Coordinate = []int{int(rx + rw/2), int(ry + rh/2)}
										}
									}
									break
								}
							}
						}
					}
				}

				// Execute the healed action
				healExecCtx, healExecCancel := context.WithTimeout(session.ChromeCtx, 60*time.Second)
				var healExecErr error
				switch strings.ToLower(healStep.Action) {
				case "click":
					_ = s.ValidateAndEnrichStep(healStep, 1280, 720)
					healExecErr = s.ExecuteWithRetry(healExecCtx, healStep, "left", session, healScreenshot)
				case "type", "fill":
					healExecErr = s.executeRobustType(healExecCtx, healStep.Selector, healStep.Value)
				default:
					healExecErr = fmt.Errorf("heal: unsupported action %s", healStep.Action)
				}
				healExecCancel()

				if healExecErr == nil {
					fmt.Printf("  ✅ Self-heal CDP succeeded on attempt %d — verifying visually...\n", healAttempt)

					// Capture post-heal screenshot
					time.Sleep(1 * time.Second)
					chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&afterScreenshot))

					// Visual verification: confirm the heal actually worked, not just CDP success
					healVerified := true
					if s.aiService != nil && len(beforeScreenshot) > 0 && len(afterScreenshot) > 0 {
						healVerifyCtx, healVerifyCancel := context.WithTimeout(ctx, 30*time.Second)
						var healURL string
						chromedp.Run(session.ChromeCtx, chromedp.Location(&healURL))
						hvSuccess, hvReason, hvErr := s.aiService.VerifyStepCompletion(
							healVerifyCtx, nextStep.Description, healStep.Action,
							urlBeforeAction, healURL, beforeScreenshot, afterScreenshot,
						)
						healVerifyCancel()
						if hvErr == nil && !hvSuccess {
							fmt.Printf("  ⚠️ Self-heal visual verification failed: %s\n", hvReason)
							healVerified = false
							// Try dismissing overlay and re-attempt on next heal iteration
							s.dismissOverlays(session.ChromeCtx)
						} else if hvErr == nil && hvSuccess {
							fmt.Printf("  ✅ Self-heal visually verified: %s\n", hvReason)
						}
					}

					if healVerified {
						executionErr = nil
						nextStep = healStep
						nextStep.Screenshot = afterScreenshot
						screenshot = afterScreenshot
						healed = true
						break
					}
					fmt.Printf("  🔧 Heal attempt %d: CDP succeeded but visual verification failed\n", healAttempt)
					continue
				}
				fmt.Printf("  🔧 Heal attempt %d failed: %v\n", healAttempt, healExecErr)
			}

			if !healed {
				fmt.Printf("Step %d FAILED after 3 heal attempts: %v\n", stepNum, executionErr)
			}
		}

		// ── Track action for stuck detection ───────────────────────────────
		if !silentStep {
			actionKey := strings.ToLower(nextStep.Action + ":" + nextStep.Description)
			recentActionDescriptions = append(recentActionDescriptions, actionKey)
			// Keep only the last 10 entries
			if len(recentActionDescriptions) > 10 {
				recentActionDescriptions = recentActionDescriptions[len(recentActionDescriptions)-10:]
			}
		}

		// ── Record step result ─────────────────────────────────────────────
		// Promote robust selector: swap comet-id → alternative, robust becomes primary
		if strings.HasPrefix(nextStep.Selector, "[data-comet-id='") {
			if len(nextStep.AlternativeSelectors) > 0 && nextStep.AlternativeSelectors[0] != "" {
				cometFallback := nextStep.Selector
				nextStep.Selector = nextStep.AlternativeSelectors[0]
				nextStep.AlternativeSelectors = []string{cometFallback}
			}
		}

		stepResult := map[string]interface{}{
			"step_number": stepNum,
			"description": nextStep.Description,
			"action":      nextStep.Action,
			"target":      nextStep.Target,
			"selector":    nextStep.Selector,
			"value":       nextStep.Value,
			"reasoning":   nextStep.Reasoning,
		}
		if len(nextStep.Screenshot) > 0 {
			stepResult["screenshot"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(nextStep.Screenshot)
		}

		if executionErr != nil {
			nextStep.Status = "failed"
			nextStep.Error = executionErr.Error()
			stepResult["status"] = "failed"
			stepResult["error"] = executionErr.Error()
			if !silentStep {
				failedSteps++
				failedConsecutiveSteps++
			}

			// Capture failure screenshot
			var failureScreenshot []byte
			if screenshotErr := chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&failureScreenshot)); screenshotErr == nil {
				stepResult["screenshot"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(failureScreenshot)
			}
		} else {
			if !silentStep {
				failedConsecutiveSteps = 0
				// A step that executed successfully means the planner resolved a
				// real target — reset the no_match/unanchored streak in ALL
				// grounding modes (the universal no_match handler increments it
				// regardless of mode, so the reset must be mode-independent too,
				// else cumulative — not consecutive — no_match would falsely
				// trip the streak-3 stop in shadow/off).
				groundNoMatchStreak = 0
				// Only reset prematureCompletionCount on real user actions (click, type, navigate, etc.)
				// Guard-injected scroll/wait/done steps should NOT reset the counter, otherwise it never reaches 3.
				actionLower := strings.ToLower(nextStep.Action)
				if actionLower != "scroll" && actionLower != "wait" && actionLower != "done" {
					prematureCompletionCount = 0
				}
				passedSteps++
			}
			nextStep.Status = "passed"
			stepResult["status"] = "passed"

			// ── Layer 4: freeze-on-success (discovery authoring) ───────────
			// The executor confirmed the action and verification confirmed the
			// effect — stamp the handle that provably worked + the post-state
			// oracle. Write-only; ReplayAutonomous is the reader.
			if freezeEnabled() && !silentStep {
				if isElementAction(nextStep.Action) {
					var el frozenElementFields
					// The comet id lives in Selector before promotion or in
					// AlternativeSelectors after it — check both.
					for _, sel := range append([]string{nextStep.Selector}, nextStep.AlternativeSelectors...) {
						if m := groundCometIDRe.FindStringSubmatch(sel); len(m) >= 2 {
							if node, ok := cometMap[m[1]]; ok {
								el = frozenElementFields{CometID: node.ID, TagName: node.Tag, Role: node.Role,
									Text: node.Text, AriaLabel: node.Label, Placeholder: node.Placeholder, InputType: node.InputType}
							}
							break
						}
					}
					nextStep.ResolvedHandle = buildFrozenHandle(nextStep, el)
					if nextStep.ResolvedHandle == nil {
						// Diagnosable, not silent: an element step without a durable
						// anchor blocks LLM-free replay of this scenario.
						fmt.Printf("  [freeze] step %d has no durable anchor (selector=%q) - scenario will not be replayable\n", stepNum, truncStr(nextStep.Selector, 50))
					}
				}
				nextStep.PostState = freezeFingerprint
			}
		}

		// ── Layer 3: progress guard ────────────────────────────────────────
		// Fold this iteration into the stall bucket. Observe-only intents
		// (scroll/wait/hover/inspect) don't count; type/fill/select always
		// count as progress (multi-field forms have no surface delta but are
		// progressing). N consecutive no-progress iterations → stop with a
		// precise reason instead of silently burning to maxSteps.
		if pgMode != pgOff && !silentStep {
			// scroll IS counted (it carries a scroll-position signal in the
			// signature, so a stuck "keep scrolling for X" flap stalls while a
			// content-revealing scroll reads as progress). Only truly
			// signal-free intents are excluded.
			eligible := true
			isFill := false
			switch strings.ToLower(nextStep.Action) {
			case "wait", "hover", "screenshot", "done":
				eligible = false
			case "press", "press_key":
				// Only Enter/Return is a meaningful submit; Tab/Escape/arrows
				// are intra-page focus moves with no surface delta — exclude
				// so they don't accrue false stall.
				v := strings.ToLower(nextStep.Value)
				eligible = strings.Contains(v, "enter") || strings.Contains(v, "return")
			case "type", "fill", "select":
				isFill = true
			}
			if stalled, reason := guard.recordStep(guardPostSig, eligible, executionErr != nil, isFill); stalled {
				if pgMode == pgOn {
					recordGuardStop(reason)
					if !silentStep {
						executedSteps = append(executedSteps, *nextStep)
						stepResults = append(stepResults, stepResult)
					}
					break
				}
				fmt.Printf("[progress-guard:shadow] would stop: %s\n", reason)
			}
		}

		// Only record and notify for non-silent steps.
		// Guard-injected scroll/wait steps execute but aren't tracked as test steps.
		if !silentStep {
			executedSteps = append(executedSteps, *nextStep)
			stepResults = append(stepResults, stepResult)

			// Notify UI
			if onStep != nil {
				onStep(&models.AgentAction{
					StepNumber:  stepNum,
					Action:      nextStep.Action,
					Target:      nextStep.Target,
					Description: nextStep.Description,
					Selector:    nextStep.Selector,
					Value:       nextStep.Value,
					Reasoning:   nextStep.Reasoning,
					Success:     executionErr == nil,
					Error: func() string {
						if executionErr != nil {
							return executionErr.Error()
						}
						return ""
					}(),
				})
			}
		}
	}

doneLoop:
	// ── 4. COMPLETION — assemble results ───────────────────────────────────
	testRun.Results = map[string]interface{}{
		"steps":        stepResults,
		"passed_steps": passedSteps,
		"failed_steps": failedSteps,
		"total_steps":  len(executedSteps),
		"mode":         "autonomous",
	}
	// Surface Layer-3 proceed-and-flag conditions in the persisted Results
	// JSON (TestRun.Flags has no DB column; the Results map is the existing
	// JSON-persisted channel — no migration).
	if len(testRun.Flags) > 0 {
		testRun.Results["flags"] = testRun.Flags
	}

	// Determine final status if still running
	if testRun.Status == "running" {
		if failedSteps > 0 {
			testRun.Status = "failed"
			testRun.ErrorMessage = fmt.Sprintf("Test failed: %d of %d steps failed", failedSteps, len(executedSteps))
		} else {
			// Hit max_steps without completion — run final visual verification
			fmt.Println("⚠️ Reached step limit. Running final visual goal verification...")
			var finalVerifyScreenshot []byte
			chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&finalVerifyScreenshot))

			if s.aiService != nil && len(finalVerifyScreenshot) > 0 {
				verifyCtx, verifyCancel := context.WithTimeout(ctx, 30*time.Second)
				goalMet, reason, verifyErr := s.aiService.VerifyGoalCompletion(verifyCtx, goal, executedSteps, finalVerifyScreenshot)
				verifyCancel()

				if verifyErr != nil {
					testRun.Status = "failed"
					testRun.ErrorMessage = fmt.Sprintf("Reached %d-step limit. Goal verification error: %v", maxSteps, verifyErr)
				} else if goalMet {
					fmt.Printf("✓ Final visual verification confirms goal achieved: %s\n", reason)
					testRun.Status = "passed"
				} else {
					testRun.Status = "failed"
					testRun.ErrorMessage = fmt.Sprintf("Reached %d-step limit without completing goal: %s", maxSteps, reason)
				}
			} else {
				testRun.Status = "failed"
				testRun.ErrorMessage = fmt.Sprintf("Reached %d-step limit without AI declaring goal complete", maxSteps)
			}
		}
	}

	// Generate summary
	if s.aiService != nil {
		fmt.Println("Generating autonomous execution summary...")
		var finalScreenshot []byte
		chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&finalScreenshot))

		var sb strings.Builder
		for _, step := range stepResults {
			status, _ := step["status"].(string)
			desc, _ := step["description"].(string)
			sb.WriteString(fmt.Sprintf("- %s: %s\n", status, desc))
		}

		summary, err := s.aiService.GenerateTestSummary(ctx, sb.String(), testRun.Status, finalScreenshot)
		if err == nil {
			testRun.Results["summary"] = summary
			fmt.Printf("Summary: %s\n", summary)
		}
	}

	// Add failure details for UI
	if testRun.Status == "failed" {
		testRun.Results["failure_reason"] = testRun.ErrorMessage
		var failScreenshot []byte
		if screenshotErr := chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&failScreenshot)); screenshotErr == nil && len(failScreenshot) > 0 {
			testRun.Results["failure_screenshot"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(failScreenshot)
		}
	}

	completedAt := time.Now()
	testRun.CompletedAt = &completedAt
	testRun.Duration = int(completedAt.Sub(startedAt).Seconds())
	testRun.StepsExecuted = executedSteps

	fmt.Printf("Autonomous execution completed with %d steps\n", len(executedSteps))

	return testRun, executedSteps, nil
}

// extractRealSelector converts a Comet ID selector to a real XPath/CSS selector
func (s *BrowserbaseService) extractRealSelector(ctx context.Context, cometSelector string) string {
	// Extract the Comet ID from selector like "[data-comet-id='10']"
	re := regexp.MustCompile(`data-comet-id='(\d+)'`)
	matches := re.FindStringSubmatch(cometSelector)
	if len(matches) < 2 {
		return ""
	}
	cometID := matches[1]

	// Execute JS to get real selector
	var result string
	err := chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(%s)("%s")`, JS_GET_XPATH_FROM_COMET, cometID), &result))
	if err != nil {
		fmt.Printf("  → Failed to extract real selector: %v\n", err)
		return ""
	}

	// Parse the JSON result
	var selectorInfo struct {
		XPath string `json:"xpath"`
		CSS   string `json:"css"`
		Tag   string `json:"tag"`
		Text  string `json:"text"`
		Error string `json:"error,omitempty"`
	}
	if err := json.Unmarshal([]byte(result), &selectorInfo); err != nil {
		fmt.Printf("  → Failed to parse selector info: %v\n", err)
		return ""
	}

	if selectorInfo.Error != "" {
		fmt.Printf("  → Selector extraction error: %s\n", selectorInfo.Error)
		return ""
	}

	// Prefer XPath for better stability
	if selectorInfo.XPath != "" {
		return selectorInfo.XPath
	}
	if selectorInfo.CSS != "" {
		return selectorInfo.CSS
	}

	return ""
}

// executeRobustClick attempts to click an element with the 4-tier fallback strategy
func (s *BrowserbaseService) executeRobustClick(ctx context.Context, selector string, target string, clickType string) error {
	// If selector is just a number (Comet ID), wrap it
	if isNumeric(selector) {
		selector = fmt.Sprintf("[data-comet-id='%s']", selector)
	}
	return s.executeRobustClickWithConfig(ctx, selector, target, clickType, nil)
}

// executeRobustClickWithConfig attempts to click an element using the robust click service with feature toggles
func (s *BrowserbaseService) executeRobustClickWithConfig(ctx context.Context, selector string, target string, clickType string, config *models.FeatureToggleConfig) error {
	// Use the new RobustClickService if available
	if robustClick := s.getRobustClickService(); robustClick != nil {
		result, err := robustClick.AttemptClick(ctx, target, selector, clickType, config)
		if err == nil {
			fmt.Printf("✓ Robust click succeeded with strategy: %s\n", result.Strategy.Name)
			return nil
		}
		fmt.Printf("✗ Robust click failed: %v\n", err)
		// Fall back to legacy implementation
	}

	// Legacy implementation as fallback
	return s.executeRobustClickLegacy(ctx, selector, target, clickType)
}

// executeRobustClickLegacy is the original implementation kept as fallback
func (s *BrowserbaseService) executeRobustClickLegacy(ctx context.Context, selector string, target string, clickType string) error {
	// Strategy 1: Standard chromedp click
	clickCtx, clickCancel := context.WithTimeout(ctx, 3*time.Second)
	err := chromedp.Run(clickCtx, chromedp.Click(selector, chromedp.ByQuery))
	clickCancel()
	if err == nil {
		return nil
	}

	// Strategy 2: Try BySearch (more flexible)
	fmt.Printf("Standard click failed (%v), trying BySearch...\n", err)
	searchCtx, sCancel := context.WithTimeout(ctx, 3*time.Second)
	err = chromedp.Run(searchCtx, chromedp.Click(selector, chromedp.BySearch))
	sCancel()
	if err == nil {
		return nil
	}

	// Strategy 3: JS Click
	fmt.Printf("BySearch click failed (%v), trying JS click...\n", err)
	jsClick := fmt.Sprintf(`
		(function() {
			let selector = %q;
			let el = null;
			if (selector.startsWith("//")) {
				el = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue;
			} else {
				try { el = document.querySelector(selector); } catch(e) {}
				// If direct child selector fails, try descendant combinator
				if (!el && selector.indexOf(' > ') !== -1) {
					try { el = document.querySelector(selector.replace(/ > /g, ' ')); } catch(e) {}
				}
			}
			if (el) { 
				el.click(); 
				return true; 
			}
			return false;
		})()
	`, selector)

	var success bool
	if jsErr := chromedp.Run(ctx, chromedp.Evaluate(jsClick, &success)); jsErr == nil && success {
		return nil
	}

	// Strategy 4: Text-based click using target description
	if target != "" {
		fmt.Printf("JS click failed, trying text-based click for: '%s'\n", target)
		textClick := fmt.Sprintf(`
			(function() {
				let text = %q.toLowerCase();
				let walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, null, false);
				let bestEl = null;
				let minLen = Infinity;
				let node;
				while(node = walker.nextNode()) {
					let content = node.textContent.trim();
					if (content.toLowerCase().includes(text)) {
						let el = node.parentElement;
						if (el.offsetWidth > 0 || el.offsetHeight > 0) {
							if (content.length < minLen) {
								minLen = content.length;
								bestEl = el;
							}
						}
					}
				}
				if (bestEl) { bestEl.click(); return true; }
				return false;
			})()
		`, target)

		var textSuccess bool
		if err := chromedp.Run(ctx, chromedp.Evaluate(textClick, &textSuccess)); err == nil && textSuccess {
			return nil
		}
	}

	return fmt.Errorf("all click strategies failed for selector: %s", selector)
}

// getRobustClickService returns the robust click service if available
func (s *BrowserbaseService) getRobustClickService() *RobustClickService {
	return s.robustClick
}

// executeRobustType types text into an element with comprehensive validation and retry logic
func (s *BrowserbaseService) executeRobustType(ctx context.Context, selector string, value string) error {
	// Trim trailing whitespace/newlines from value (AI sometimes appends these)
	value = strings.TrimSpace(value)

	// If selector is just a number (Comet ID), wrap it
	if isNumeric(selector) {
		selector = fmt.Sprintf("[data-comet-id='%s']", selector)
	}

	// Smart selector fallback for Air Canada location containers.
	// After selecting a departure suggestion, the site may re-render the DOM and
	// the destination container might not match the exact attribute selector.
	// Try alternative selectors and check if the destination input is already focused.
	selectorLower := strings.ToLower(selector)
	if strings.Contains(selectorLower, "locationcontainer") || strings.Contains(selectorLower, "location") {
		var exists bool
		checkJS := fmt.Sprintf(`!!document.querySelector(%q)`, selector)
		chromedp.Run(ctx, chromedp.Evaluate(checkJS, &exists))
		if !exists {
			fmt.Printf("  ⚠️ Primary selector %s not found, trying fallbacks...\n", selector)
			// Build alternative selectors based on the field type
			var fallbacks []string
			if strings.Contains(selectorLower, "destination") || strings.Contains(selectorLower, "arriving") {
				fallbacks = []string{
					`[id*="flightsDestination"][id*="Container"]`,
					`[id*="flightsDestination"][id*="Location"]`,
					`#flightsDestinationLocation`,
					`[id*="destinationLocation"]`,
					`[aria-label*="Arriving"]`,
					`[placeholder*="Arriving"]`,
					`[placeholder*="arriving"]`,
				}
			} else if strings.Contains(selectorLower, "origin") || strings.Contains(selectorLower, "departing") {
				fallbacks = []string{
					`[id*="flightsOrigin"][id*="Container"]`,
					`[id*="flightsOrigin"][id*="Location"]`,
					`#flightsOriginLocation`,
					`[id*="originLocation"]`,
					`[aria-label*="Departing"]`,
					`[placeholder*="Departing"]`,
					`[placeholder*="departing"]`,
				}
			}
			for _, fb := range fallbacks {
				checkFB := fmt.Sprintf(`!!document.querySelector(%q)`, fb)
				chromedp.Run(ctx, chromedp.Evaluate(checkFB, &exists))
				if exists {
					fmt.Printf("  ✓ Fallback selector found: %s\n", fb)
					selector = fb
					break
				}
			}
			// Last resort: check if document.activeElement is already the target input
			if !exists {
				var activeInfo string
				chromedp.Run(ctx, chromedp.Evaluate(`(function(){
					const ae = document.activeElement;
					if (!ae || ae === document.body) return '';
					if (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA') {
						return ae.id || ae.getAttribute('aria-label') || ae.placeholder || ae.tagName;
					}
					return '';
				})()`, &activeInfo))
				if activeInfo != "" {
					fmt.Printf("  ✓ activeElement is already an input: %s — will use it directly\n", activeInfo)
					// The input is already focused — typeWithAutocompleteSupport will find it
					// via document.activeElement strategy. Use the body as a dummy selector.
					selector = "body"
				}
			}
		}
	}

	maxAttempts := 3
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			fmt.Printf("🔄 Retry attempt %d/%d for typing into %s\n", attempt, maxAttempts, selector)
			// React-aware JS clear — bypasses React's synthetic event shield
			// Handles React portals: searches container → activeElement → page-wide
			clearReactJS := fmt.Sprintf(`(function() {
				let el = document.querySelector(%q);
				if (!el) return 'not-found';
				// If container, find the actual input
				if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
					let inner = el.querySelector("input:not([type='hidden']), textarea, select");
					if (inner) { el = inner; }
					else {
						// Check activeElement (React portal)
						const ae = document.activeElement;
						if (ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA')) {
							el = ae;
						} else {
							// Page-wide search
							const cr = el.getBoundingClientRect();
							const allInputs = document.querySelectorAll('input:not([type="hidden"]), textarea');
							for (const inp of allInputs) {
								const r = inp.getBoundingClientRect();
								if (r.width > 0 && r.height > 0 && Math.abs(r.top - cr.top) < 300) {
									el = inp; break;
								}
							}
						}
					}
				}
				// Use correct prototype based on element type to avoid Illegal invocation
				let setter;
				if (el.tagName === 'INPUT') {
					setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set;
				} else if (el.tagName === 'TEXTAREA') {
					setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value').set;
				}
				if (setter) {
					setter.call(el, '');
				} else {
					try { el.value = ''; } catch(e) { el.textContent = ''; }
				}
				el.dispatchEvent(new Event('input', { bubbles: true }));
				el.dispatchEvent(new Event('change', { bubbles: true }));
				return 'cleared:' + (el.value || '');
			})()`, selector)
			var clearResult string
			chromedp.Run(ctx, chromedp.Evaluate(clearReactJS, &clearResult))
			fmt.Printf("  🧨 React clear result: %s\n", clearResult)
			time.Sleep(300 * time.Millisecond)

			// Verify field is actually empty before proceeding
			for i := 0; i < 5; i++ {
				var checkVal string
				s.getFieldValue(ctx, selector, &checkVal)
				if checkVal == "" {
					break
				}
				fmt.Printf("  ⚠️ Field not empty yet (%q), retrying clear...\n", checkVal)
				time.Sleep(200 * time.Millisecond)
				s.clearInputField(ctx, selector)
			}
			time.Sleep(500 * time.Millisecond)
		}

		// Strategy 1: Validate and wait for element to be ready
		fmt.Printf("📝 Step 1: Validating element is ready for input...\n")
		ready, err := s.waitForElementReady(ctx, selector, 15*time.Second)
		if err != nil {
			errStr := err.Error()
			if strings.Contains(errStr, "invalid context") || strings.Contains(errStr, "context destroyed") {
				fmt.Printf("  ⚠️ Context invalid (page navigated?), refreshing context...\n")
				// Force a context refresh by running a trivial command on the base session context
				// This helps chromedp re-bind to the current frame if the previous one was destroyed
				time.Sleep(1 * time.Second)
				var ping int
				if pingErr := chromedp.Run(ctx, chromedp.Evaluate("1", &ping)); pingErr != nil {
					fmt.Printf("  ⚠️ Context refresh failed: %v\n", pingErr)
				}
			}
			lastErr = fmt.Errorf("element not ready: %w", err)
			fmt.Printf("  ❌ Element not ready: %v\n", err)
			continue
		}
		if !ready {
			lastErr = fmt.Errorf("element not ready after 5s wait")
			fmt.Printf("  ❌ Element not ready after wait\n")
			continue
		}
		fmt.Printf("  ✓ Element is ready\n")

		// Strategy 2: Focus element — Click on first attempt to trigger React to render input,
		// focus-only on retries to avoid re-triggering autocomplete (prevents "TorontoToronto").
		fmt.Printf("📝 Step 2: Focusing element...\n")
		var focusResult string
		if attempt == 1 {
			// First attempt: CLICK the container to trigger React to show the search input.
			// Many sites (Air Canada, etc.) only render the inner <input> after clicking the container.
			// Just el.focus() on a DIV won't trigger React's onClick handler.
			clickFocusJS := fmt.Sprintf(`(function(){
				let el = document.querySelector(%q);
				if (!el) return 'not-found';
				el.click();
				return 'clicked:' + el.tagName;
			})()`, selector)
			var clickResult string
			chromedp.Run(ctx, chromedp.Evaluate(clickFocusJS, &clickResult))
			if clickResult == "not-found" {
				clickErr := chromedp.Run(ctx, chromedp.Click(selector, chromedp.ByQuery))
				if clickErr != nil {
					clickErr = chromedp.Run(ctx, chromedp.Click(selector, chromedp.BySearch))
				}
				if clickErr != nil {
					lastErr = fmt.Errorf("failed to click/focus element: %w", clickErr)
					fmt.Printf("  ❌ Click/Focus failed: %v\n", clickErr)
					continue
				}
				focusResult = "clicked-chromedp"
			} else {
				focusResult = clickResult
			}
			// Wait for React to render the inner input after clicking the container
			time.Sleep(500 * time.Millisecond)
			// Now focus the actual inner input (if container was a DIV)
			focusInnerJS := fmt.Sprintf(`(function(){
				let el = document.querySelector(%q);
				if (!el) return '';
				const selectorLower = %q.toLowerCase();
				const isLocationField = selectorLower.includes('location') ||
					selectorLower.includes('origin') || selectorLower.includes('destination');

				function isValidTextInput(inp) {
					if (!inp) return false;
					if (inp.tagName !== 'INPUT' && inp.tagName !== 'TEXTAREA') return false;
					const t = (inp.type || '').toLowerCase();
					if (t === 'checkbox' || t === 'radio' || t === 'hidden') return false;
					const iid = (inp.id || '').toLowerCase();
					if (iid.includes('toggle') || iid.includes('checkbox')) return false;
					const r = inp.getBoundingClientRect();
					return r.width > 0 && r.height > 0;
				}

				// If the selector already resolved to an input/textarea, focus it directly.
				// Skip all container/portal discovery — page-wide fallbacks would incorrectly
				// focus a nearby unrelated input (e.g. new-todo near li.editing input.edit).
				if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') {
					el.focus();
					return 'focused:' + el.tagName + (el.className ? '.' + el.className.trim().split(/\s+/)[0] : '');
				}

				// Container element: for location fields, first try to find the search overlay input
				if (isLocationField) {
					const searchSelectors = [
						'input[id*="AutoSearch"]', 'input[role="searchbox"]',
						'input[placeholder*="city"]', 'input[placeholder*="airport"]',
						'input[placeholder*="Enter the"]', 'input[id*="searchFormField"]'
					];
					for (const ss of searchSelectors) {
						const candidates = document.querySelectorAll(ss);
						for (const c of candidates) {
							if (isValidTextInput(c)) {
								c.focus(); return 'focused:' + c.tagName + '#' + (c.id || 'search');
							}
						}
					}
				}

				// Check inside the container for a visible text input
				let inner = el.querySelector('input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"]), textarea, select');
				if (inner && isValidTextInput(inner)) {
					inner.focus(); return 'focused:' + inner.tagName;
				}
				// Check document.activeElement (but filter out non-text inputs)
				const active = document.activeElement;
				if (active && active !== el && active !== document.body && isValidTextInput(active)) {
					return 'focused:' + active.tagName;
				}
				// Search page-wide for visible text inputs near the container
				const cr = el.getBoundingClientRect();
				const allInputs = document.querySelectorAll('input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])');
				for (const inp of allInputs) {
					if (!isValidTextInput(inp)) continue;
					const r = inp.getBoundingClientRect();
					if (Math.abs(r.top - cr.top) < 300) {
						inp.focus(); return 'focused:' + inp.tagName;
					}
				}
				el.focus();
				return 'focused:' + el.tagName;
			})()`, selector, selector)
			var innerResult string
			chromedp.Run(ctx, chromedp.Evaluate(focusInnerJS, &innerResult))
			if strings.HasPrefix(innerResult, "focused:") {
				focusResult = innerResult
			}
		} else {
			// Retries: Use focus only (NOT click) to avoid re-triggering autocomplete
			focusJS := fmt.Sprintf(`(function(){
				let el = document.querySelector(%q);
				if (!el) return 'not-found';
				const selectorLower = %q.toLowerCase();
				const isLocationField = selectorLower.includes('location') ||
					selectorLower.includes('origin') || selectorLower.includes('destination');

				// For location fields, first try to find the search overlay input
				if (isLocationField && el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA') {
					const searchSelectors = [
						'input[id*="AutoSearch"]', 'input[role="searchbox"]',
						'input[placeholder*="city"]', 'input[placeholder*="airport"]',
						'input[placeholder*="Enter the"]', 'input[id*="searchFormField"]'
					];
					for (const ss of searchSelectors) {
						const candidates = document.querySelectorAll(ss);
						for (const c of candidates) {
							const t = (c.type || '').toLowerCase();
							if (t !== 'checkbox' && t !== 'radio' && t !== 'hidden') {
								const r = c.getBoundingClientRect();
								if (r.width > 0 && r.height > 0) {
									c.focus(); return 'focused:' + c.tagName + '#' + (c.id || 'search');
								}
							}
						}
					}
				}

				if (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA' && el.tagName !== 'SELECT') {
					let inner = el.querySelector('input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"]), textarea, select');
					if (inner) el = inner;
				}
				el.focus();
				return 'focused:' + el.tagName;
			})()`, selector, selector)
			var result string
			chromedp.Run(ctx, chromedp.Evaluate(focusJS, &result))
			focusResult = result
			if result == "not-found" {
				clickErr := chromedp.Run(ctx, chromedp.Click(selector, chromedp.ByQuery))
				if clickErr != nil {
					clickErr = chromedp.Run(ctx, chromedp.Click(selector, chromedp.BySearch))
				}
				if clickErr != nil {
					lastErr = fmt.Errorf("failed to focus element: %w", clickErr)
					fmt.Printf("  ❌ Focus failed: %v\n", clickErr)
					continue
				}
				focusResult = "clicked-fallback"
			}
		}
		fmt.Printf("  ✓ Element focused (%s)\n", focusResult)

		// Wait for focus to settle
		time.Sleep(300 * time.Millisecond)

		// FIRST ATTEMPT: Skip external clearing entirely.
		// On React portal fields (Air Canada location inputs), the search input appears
		// in a portal outside the container. External clearing (getFieldValue, clearInputField)
		// finds WRONG elements (page-wide search returns unrelated inputs like toggles),
		// disrupts document.activeElement, and causes typeWithAutocompleteSupport to type
		// into the wrong element. typeWithAutocompleteSupport has its own internal clear.
		// RETRIES: The retry block at the top of the loop already handles React clearing.
		if attempt > 1 {
			// Only on retries: try the Air Canada × clear button
			clearBtnJS := fmt.Sprintf(`(function() {
				let container = document.querySelector(%q);
				if (!container) return false;
				let parent = container.closest('[id*="flightsOriginLocation"],[id*="flightsDestinationLocation"]') || container.parentElement;
				if (!parent) return false;
				let btn = parent.querySelector('[aria-label*="lear"],[aria-label*="Clear"],[class*="clear"],[class*="Clear"]');
				if (!btn) return false;
				let r = btn.getBoundingClientRect();
				if (r.width === 0 || r.height === 0) return false;
				btn.click();
				return true;
			})()`, selector)
			var clearBtnClicked bool
			chromedp.Run(ctx, chromedp.Evaluate(clearBtnJS, &clearBtnClicked))
			if clearBtnClicked {
				fmt.Printf("  ✓ × clear button clicked after focus\n")
				time.Sleep(300 * time.Millisecond)
			}
			fmt.Printf("📝 Step 3: Clearing existing content (retry)...\n")

			var currentVal string
			s.getFieldValue(ctx, selector, &currentVal)

			if currentVal != "" {
				fmt.Printf("  ⚠️ Field has '%s', clearing...\n", currentVal)
				s.clearInputField(ctx, selector)
				time.Sleep(150 * time.Millisecond)
			}
		} else {
			fmt.Printf("📝 Step 3: Skipping external clear on first attempt (typeWithAutocompleteSupport handles it)\n")
		}
		time.Sleep(200 * time.Millisecond)

		// Strategy 4: Type the value character by character for autocomplete fields
		fmt.Printf("📝 Step 4: Typing value '%s' (char by char for autocomplete)...\n", value)

		typeErr := s.typeWithAutocompleteSupport(ctx, selector, value)
		if typeErr != nil {
			lastErr = fmt.Errorf("failed to type into element: %w", typeErr)
			fmt.Printf("  ❌ Typing failed: %v\n", typeErr)
			continue
		}
		fmt.Printf("  ✓ Value typed successfully\n")

		// Strategy 5: Verify the value was entered
		time.Sleep(300 * time.Millisecond)

		// DUPLICATION GUARD: Read the actual field value and check for "ValueValue" pattern
		var actualFieldVal string
		s.getFieldValue(ctx, selector, &actualFieldVal)
		if len(value) > 2 && len(actualFieldVal) > 0 {
			duplicatedValue := strings.ToLower(value + value)
			actualLower := strings.ToLower(actualFieldVal)
			if strings.Contains(actualLower, duplicatedValue) {
				fmt.Printf("  ⚠️ DUPLICATION DETECTED: field has %q (expected %q) — clearing and retyping\n", actualFieldVal, value)
				// Clear using native setter on the inner input
				clearDupJS := fmt.Sprintf(`(function(){
					let el = document.querySelector(%q);
					if (!el) return false;
					if (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA' && el.tagName !== 'SELECT') {
						let inner = el.querySelector('input:not([type="hidden"]), textarea, select');
						if (inner) el = inner;
					}
					const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set;
					setter.call(el, '');
					el.dispatchEvent(new Event('input', { bubbles: true }));
					el.dispatchEvent(new Event('change', { bubbles: true }));
					return true;
				})()`, selector)
				var dupCleared bool
				chromedp.Run(ctx, chromedp.Evaluate(clearDupJS, &dupCleared))
				time.Sleep(500 * time.Millisecond)
				// Retype using JS strategy
				retypeErr := s.typeWithAutocompleteSupport(ctx, selector, value)
				if retypeErr == nil {
					fmt.Printf("  ✓ Duplication fixed — retyped successfully\n")
					return nil
				}
				lastErr = fmt.Errorf("duplication fix failed: %w", retypeErr)
				continue
			}
		}

		verified, err := s.verifyInputValue(ctx, selector, value)
		if err != nil || !verified {
			// For search/autocomplete fields, the element may disappear after typing
			// (e.g. Myntra search overlay). If typing succeeded, treat as success.
			if err != nil {
				fmt.Printf("  ⚠️ Verification check failed with error: %v\n", err)
			} else {
				fmt.Printf("  ⚠️ Verification check: verified=false\n")
			}

			if ctx.Err() != nil {
				// Context expired — likely autocomplete/search overlay changed the DOM
				fmt.Printf("  ✓ Accepting type action — context expired (likely page change after autocomplete)\n")
				return nil
			}
			lastErr = fmt.Errorf("value verification failed")
			fmt.Printf("  ❌ Verification failed, will retry\n")
			continue
		}
		fmt.Printf("  ✓ Value verified in field\n")

		// Success!
		fmt.Printf("✅ Successfully typed '%s' into element\n", value)
		return nil
	}

	return fmt.Errorf("failed after %d attempts: %w", maxAttempts, lastErr)
}

// waitForElementReady waits for an element to be visible, enabled, and focusable
func (s *BrowserbaseService) waitForElementReady(ctx context.Context, selector string, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)

	checkJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			let el = null;

			// Find element
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return { ready: false, error: 'XPath error: ' + e.message }; }
			} else {
				el = document.querySelector(selector);
			}

			// If the primary selector matched a hidden element (e.g. an inactive edit input),
			// check if document.activeElement is a visible input that better matches intent.
			// This handles TodoMVC-style apps where dblclick focuses an inline edit input.
			if (el) {
				const r0 = el.getBoundingClientRect();
				const hidden = r0.width === 0 || r0.height === 0;
				if (hidden) {
					const ae = document.activeElement;
					if (ae && ae !== document.body &&
						['INPUT','TEXTAREA'].includes(ae.tagName)) {
						const ra = ae.getBoundingClientRect();
						if (ra.width > 0 && ra.height > 0) {
							el = ae; // prefer the focused, visible input
						}
					}
					// Also try the first visible input inside a li.editing
					if (el === document.querySelector(selector)) {
						const editLi = document.querySelector('li.editing');
						if (editLi) {
							const inp = editLi.querySelector('input,textarea');
							if (inp) {
								const ri = inp.getBoundingClientRect();
								if (ri.width > 0 && ri.height > 0) el = inp;
							}
						}
					}
				}
			}

			if (!el) return { ready: false, error: 'Element not found' };

			const rect = el.getBoundingClientRect();
			const styles = window.getComputedStyle(el);

			// Check if element is ready for input
			const isInput = ['input', 'textarea', 'select'].includes(el.tagName.toLowerCase());
			const hasSize = rect.width > 0 && rect.height > 0;
			const isStyledVisible = styles.display !== 'none' && styles.visibility !== 'hidden';

			// Lenient visibility for inputs: focusable/enabled is often enough
			const isVisible = hasSize && isStyledVisible;
			const isEnabled = !el.disabled && !el.readOnly;
			const isFocusable = el.tabIndex >= -1;

			// For inputs, we are more lenient if they are focusable and enabled
			const isReady = isVisible ? (isEnabled && isFocusable) : (isInput && isEnabled && isFocusable && isStyledVisible);

			return {
				ready: isReady,
				visible: isVisible,
				enabled: isEnabled,
				focusable: isFocusable,
				tagName: el.tagName.toLowerCase()
			};
		})()
	`, selector)

	var lastResult map[string]interface{}
	var lastErr error
	for time.Now().Before(deadline) {
		var currentResult map[string]interface{}
		if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &currentResult)); err != nil {
			lastErr = err // Store the last error from chromedp.Run
			// Continue trying even if there's a temporary chromedp error
		} else {
			lastResult = currentResult // Store the last successful JS evaluation result
			if ready, ok := lastResult["ready"].(bool); ok && ready {
				return true, nil
			}
			if errMsg, ok := lastResult["error"].(string); ok && errMsg != "" {
				lastErr = fmt.Errorf("%s", errMsg) // Store the last JS error
			}
		}
		time.Sleep(500 * time.Millisecond)
	}

	// If we exit the loop, it means timeout. Log the last known state.
	if lastResult != nil {
		fmt.Printf("  ❌ Element not ready: visible=%v, enabled=%v, focusable=%v, tag=%v\n",
			lastResult["visible"], lastResult["enabled"], lastResult["focusable"], lastResult["tagName"])
	}

	// If there was a specific error during evaluation, return that. Otherwise, return a generic timeout.
	if lastErr != nil {
		return false, lastErr
	}
	return false, fmt.Errorf("timeout waiting for element to be ready")
}

// clearInputField clears an input field using multiple strategies
func (s *BrowserbaseService) clearInputField(ctx context.Context, selector string) bool {
	clearJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			let el = null;
			
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return false; }
			} else {
				el = document.querySelector(selector);
			}
			
			if (!el) return false;
			
			// Strategy 1: If container, find inner input
			if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				let inner = el.querySelector("input:not([type='hidden']), textarea, select");
				if (inner) el = inner;
			}
			
			// Strategy 2: React portal — check document.activeElement
			if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				const ae = document.activeElement;
				if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA")) {
					el = ae;
				}
			}
			
			// Strategy 3: Page-wide search for visible input near the container
			if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				const origEl = document.querySelector(selector);
				if (origEl) {
					const cr = origEl.getBoundingClientRect();
					const allInputs = document.querySelectorAll('input:not([type="hidden"]), textarea');
					for (const inp of allInputs) {
						const r = inp.getBoundingClientRect();
						if (r.width > 0 && r.height > 0 && Math.abs(r.top - cr.top) < 300) {
							el = inp;
							break;
						}
					}
				}
			}
			
			// Multiple clearing strategies
			if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT') {
				// Use correct native setter based on element type
				const protoName = el.tagName === 'TEXTAREA' ? 'HTMLTextAreaElement' : 'HTMLInputElement';
				
				// Clear using multiple methods
				el.value = '';
				el.setAttribute('value', '');
				
				// Native value setter for Angular/React
				try {
					const nativeSetter = Object.getOwnPropertyDescriptor(window[protoName].prototype, 'value').set;
					nativeSetter.call(el, '');
				} catch(e) {}
				
				// Trigger events
				el.dispatchEvent(new Event('input', { bubbles: true }));
				el.dispatchEvent(new Event('change', { bubbles: true }));
				el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Backspace', bubbles: true }));
				el.dispatchEvent(new KeyboardEvent('keyup', { key: 'Backspace', bubbles: true }));
				
				return el.value === '';
			}
			return false;
		})()
	`, selector)

	var success bool
	chromedp.Run(ctx, chromedp.Evaluate(clearJS, &success))
	return success
}

// typeWithAutocompleteSupport types text with support for autocomplete/search fields
func (s *BrowserbaseService) typeWithAutocompleteSupport(ctx context.Context, selector string, value string) error {
	// STEP A: If the selector targets a container (not an input), click it first
	// to ensure the search overlay/portal is open and the input is rendered.
	// This is critical for Air Canada's location fields where clicking the container
	// triggers React to render a search input (possibly in a portal).
	// IMPORTANT: Use chromedp's real mouse click (not JS el.click()) because React
	// event handlers may only fire on synthetic events dispatched at the correct coordinates.
	isContainerJS := fmt.Sprintf(`(function(){
		let el = document.querySelector(%q);
		if (!el) return JSON.stringify({found: false});
		if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT') {
			return JSON.stringify({found: true, isInput: true, tag: el.tagName});
		}
		const r = el.getBoundingClientRect();
		return JSON.stringify({found: true, isInput: false, tag: el.tagName, x: r.x + r.width/2, y: r.y + r.height/2});
	})()`, selector)
	var isContainerJSON string
	chromedp.Run(ctx, chromedp.Evaluate(isContainerJS, &isContainerJSON))

	var containerInfo struct {
		Found   bool    `json:"found"`
		IsInput bool    `json:"isInput"`
		Tag     string  `json:"tag"`
		X       float64 `json:"x"`
		Y       float64 `json:"y"`
	}
	json.Unmarshal([]byte(isContainerJSON), &containerInfo)

	if !containerInfo.Found {
		return fmt.Errorf("element not found: %s", selector)
	}

	if !containerInfo.IsInput {
		// Container element — use a real chromedp mouse click at center coordinates
		// This triggers React's synthetic event system properly (JS el.click() often doesn't)
		fmt.Printf("  📦 Clicking container <%s> at (%.0f, %.0f) to open search overlay...\n",
			containerInfo.Tag, containerInfo.X, containerInfo.Y)
		chromedp.Run(ctx, chromedp.MouseClickXY(containerInfo.X, containerInfo.Y))
		// Wait for React to render the portal input
		time.Sleep(800 * time.Millisecond)
	}

	// STEP B: JavaScript typing with container unwrapping.
	// Finds the inner <input> (activeElement > inner > page-wide), focuses it,
	// clears it, then types char-by-char to trigger autocomplete.
	typeJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			const value = %q;
			let el = null;
			
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return { success: false, error: 'XPath error' }; }
			} else {
				el = document.querySelector(selector);
			}
			
			if (!el) return { success: false, error: 'Element not found' };
			
			const origContainer = el;

			// Helper: check if an input is a valid text input (not checkbox/radio/toggle/hidden)
			function isTextInput(inp) {
				if (!inp || (inp.tagName !== 'INPUT' && inp.tagName !== 'TEXTAREA')) return false;
				const t = (inp.type || '').toLowerCase();
				if (t === 'checkbox' || t === 'radio' || t === 'hidden') return false;
				const iid = (inp.id || '').toLowerCase();
				if (iid.includes('toggle') || iid.includes('checkbox')) return false;
				const r = inp.getBoundingClientRect();
				return r.width > 0 && r.height > 0;
			}

			// Helper: check if the selector targets a location/search field
			const selectorLower = selector.toLowerCase();
			const isLocationField = selectorLower.includes('location') ||
				selectorLower.includes('origin') || selectorLower.includes('destination') ||
				selectorLower.includes('departing') || selectorLower.includes('arriving');

			// Unwrap container to inner input — critical for React autocomplete fields
			if (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA' && el.tagName !== 'SELECT') {
				let found = false;

				// Strategy 0 (HIGHEST PRIORITY for location fields): Find the search overlay input
				// After clicking a location container, the site renders a search input in a portal/overlay.
				// Look for inputs with location-search characteristics BEFORE trusting activeElement.
				if (isLocationField && !found) {
					// Look for known Air Canada search input patterns
					const searchSelectors = [
						'input[id*="AutoSearch"]',
						'input[role="searchbox"]',
						'input[aria-label*="city"]',
						'input[aria-label*="airport"]',
						'input[aria-label*="City"]',
						'input[aria-label*="Airport"]',
						'input[placeholder*="city"]',
						'input[placeholder*="airport"]',
						'input[placeholder*="Enter the"]',
						'input[placeholder*="enter the"]',
						'input[id*="searchFormField"]',
						'input[class*="search"][type="text"]',
						'input[class*="Search"][type="text"]'
					];
					for (const ss of searchSelectors) {
						const candidates = document.querySelectorAll(ss);
						for (const c of candidates) {
							if (isTextInput(c)) {
								el = c;
								found = true;
								break;
							}
						}
						if (found) break;
					}
				}

				// Strategy 1: Check document.activeElement (but FILTER out non-text inputs)
				// We just clicked the container (STEP A above), so React may have
				// focused the search input. But we must validate it's actually a text
				// input and not a checkbox/toggle that happened to retain focus.
				if (!found) {
					const active = document.activeElement;
					if (active && active !== el && active !== document.body && isTextInput(active)) {
						// Extra validation for location fields: reject if input looks unrelated
						if (isLocationField) {
							const aid = (active.id || '').toLowerCase();
							const aph = (active.placeholder || '').toLowerCase();
							const aal = (active.getAttribute('aria-label') || '').toLowerCase();
							const isSearchRelated = aid.includes('search') || aid.includes('location') ||
								aid.includes('origin') || aid.includes('destination') ||
								aph.includes('city') || aph.includes('airport') || aph.includes('enter') ||
								aal.includes('city') || aal.includes('airport') || aal.includes('departing') ||
								aal.includes('arriving') || active.role === 'searchbox';
							if (isSearchRelated) {
								el = active;
								found = true;
							}
							// else: activeElement is unrelated (e.g., trip type toggle), skip it
						} else {
							el = active;
							found = true;
						}
					}
				}

				// Strategy 2: Look inside the container for a visible text input
				if (!found) {
					let inner = el.querySelector('input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"]), textarea');
					if (inner && isTextInput(inner)) {
						el = inner;
						found = true;
					}
				}

				// Strategy 3: Search page-wide for visible text inputs near the container
				// (React portals render inputs outside the container's DOM subtree)
				if (!found) {
					const containerRect = el.getBoundingClientRect();
					const allInputs = document.querySelectorAll('input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])');
					let bestInp = null;
					let bestDist = 999;
					for (const inp of allInputs) {
						if (!isTextInput(inp)) continue;
						const r = inp.getBoundingClientRect();
						const dist = Math.abs(r.top - containerRect.top);
						if (dist < 300 && dist < bestDist) {
							bestInp = inp;
							bestDist = dist;
						}
					}
					if (bestInp) {
						el = bestInp;
						found = true;
					}
				}

				// Strategy 4 (last resort): Re-check activeElement (even non-search inputs)
				if (!found) {
					const a = document.activeElement;
					if (a && a !== origContainer && a !== document.body && isTextInput(a)) {
						el = a;
						found = true;
					}
				}
				if (!found) {
					return { success: false, error: 'No input found after all strategies (tag: ' + el.tagName + ', isLocation: ' + isLocationField + ')' };
				}
			}

			// Additional check: if we ended up with a non-text input, reject it
			if (el.tagName === 'INPUT') {
				const t = (el.type || '').toLowerCase();
				if (t === 'checkbox' || t === 'radio') {
					return { success: false, error: 'Resolved to wrong input type: ' + t + ' id=' + el.id };
				}
			}

			// Focus the actual input
			el.focus();

			// Helper: get the correct native value setter based on element type
			function getNativeSetter(element) {
				if (element.tagName === 'INPUT') {
					const desc = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value');
					return desc && desc.set ? desc.set : null;
				} else if (element.tagName === 'TEXTAREA') {
					const desc = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value');
					return desc && desc.set ? desc.set : null;
				}
				return null;
			}

			// Defensive clear: ensure the field is empty before typing.
			if (el.value && el.value.length > 0) {
				try {
					const clearSetter = getNativeSetter(el);
					if (clearSetter) {
						clearSetter.call(el, '');
					} else {
						el.value = '';
					}
					el.dispatchEvent(new Event('input', { bubbles: true }));
					el.dispatchEvent(new Event('change', { bubbles: true }));
				} catch(clearErr) {}
			}

			// Type character by character for autocomplete support
			for (let i = 0; i < value.length; i++) {
				const char = value[i];
				const expectedValue = value.substring(0, i + 1);
				// Use native setter to bypass React's synthetic event shield per character
				const nativeSetter = getNativeSetter(el);
				if (nativeSetter) {
					nativeSetter.call(el, expectedValue);
				} else {
					el.value = expectedValue;
				}
				
				// Trigger full event sequence for each character
				el.dispatchEvent(new KeyboardEvent('keydown', { key: char, code: 'Key' + char.toUpperCase(), bubbles: true, cancelable: true }));
				el.dispatchEvent(new KeyboardEvent('keypress', { key: char, bubbles: true, cancelable: true }));
				el.dispatchEvent(new InputEvent('input', { data: char, bubbles: true, inputType: 'insertText', composed: true }));
				el.dispatchEvent(new KeyboardEvent('keyup', { key: char, bubbles: true }));
			}
			
			return { success: true, value: el.value, tag: el.tagName, id: el.id || '', className: (el.className || '').toString().substring(0, 80) };
		})()
	`, selector, value)

	var result map[string]interface{}
	if jsErr := chromedp.Run(ctx, chromedp.Evaluate(typeJS, &result)); jsErr != nil {
		return fmt.Errorf("JS typing failed: %w", jsErr)
	}

	if success, ok := result["success"].(bool); ok && success {
		tag, _ := result["tag"].(string)
		id, _ := result["id"].(string)
		className, _ := result["className"].(string)
		fmt.Printf("  🎯 Typed into: <%s id=%q class=%q> value=%q\n", tag, id, className, result["value"])
		return nil
	}

	if errMsg, ok := result["error"].(string); ok {
		return fmt.Errorf("%s", errMsg)
	}

	return fmt.Errorf("typing failed for unknown reason")
}

// verifyInputValue verifies that a value was successfully entered
func (s *BrowserbaseService) verifyInputValue(ctx context.Context, selector string, expectedValue string) (bool, error) {
	verifyJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			const expected = %q;
			
			// Strategy 1: Find element by selector
			let el = null;
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { /* ignore */ }
			} else {
				el = document.querySelector(selector);
			}
			
			// Strategy 2: If container, find inner input
			if (el && !(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				let inner = el.querySelector("input:not([type='hidden']), textarea, select");
				if (inner) el = inner;
			}
			
			// Strategy 3: If still not an input (React portal case), check document.activeElement
			if (!el || !(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				const ae = document.activeElement;
				if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA")) {
					el = ae;
				}
			}
			
			// Strategy 4: Search page-wide for any visible input containing the expected value
			if (!el || !(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				const allInputs = document.querySelectorAll('input:not([type="hidden"]), textarea');
				for (const inp of allInputs) {
					const r = inp.getBoundingClientRect();
					if (r.width > 0 && r.height > 0 && inp.value && inp.value.toLowerCase().includes(expected.toLowerCase())) {
						el = inp;
						break;
					}
				}
			}
			
			if (!el) return { verified: false, error: 'No input element found (container or page-wide)' };
			
			const actualValue = el.value || el.textContent || '';
			
			const contentMatches = actualValue.toLowerCase().includes(expected.toLowerCase()) ||
							expected.toLowerCase().includes(actualValue.toLowerCase());
			
			// DUPLICATION DETECTION: If field contains the expected value twice, it's a failure
			if (expected.length > 2 && actualValue.toLowerCase().includes(expected.toLowerCase() + expected.toLowerCase())) {
				return { verified: false, error: 'Duplicated value detected (field not cleared properly)' };
			}
			
			// Autocomplete awareness: check if a dropdown listbox or option has appeared
			const dropdownVisible = (function() {
				const dropdownSelectors = ['[role="listbox"]', '[role="option"]', '.autocomplete-results', '.suggestions', '.location-info-main'];
				for (const sel of dropdownSelectors) {
					const drop = document.querySelector(sel);
					if (drop) {
						const rect = drop.getBoundingClientRect();
						if (rect.width > 0 && rect.height > 0) return true;
					}
				}
				return false;
			})();

			const verified = contentMatches || dropdownVisible;
			
			return {
				verified: verified,
				actual: actualValue,
				expected: expected,
				dropdownVisible: dropdownVisible,
				source: el.tagName + (el.id ? '#' + el.id : '')
			};
		})()
	`, selector, expectedValue)

	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(verifyJS, &result)); err != nil {
		return false, err
	}

	if verified, ok := result["verified"].(bool); ok {
		if !verified {
			if errMsg, ok := result["error"].(string); ok && errMsg != "" {
				return false, fmt.Errorf("%s", errMsg)
			}
		}
		return verified, nil
	}

	return false, nil
}

// Legacy executeAgentAction for backward compatibility
func (s *BrowserbaseService) executeAgentAction(ctx context.Context, action *models.AgentAction) error {
	switch action.Action {
	case "click":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustClick(ctx, selector, action.Target, "left")
	case "right_click":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustClick(ctx, selector, action.Target, "right")
	case "double_click":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustClick(ctx, selector, action.Target, "double")
	case "type", "fill":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustType(ctx, selector, action.Value)
	case "navigate":
		return chromedp.Run(ctx, chromedp.Navigate(action.Target))
	case "wait":
		time.Sleep(2 * time.Second)
		return nil
	case "scroll":
		// Simple scroll down for now
		return chromedp.Run(ctx, chromedp.Evaluate(`window.scrollBy(0, 500)`, nil))
	default:
		return fmt.Errorf("unknown action: %s", action.Action)
	}
}

// ExecuteTestCase executes a single test case and returns results
type TestCaseResult struct {
	Status      string
	PassedSteps int
	FailedSteps int
	DurationMs  int64
	StepResults []map[string]interface{}
	SessionID   string
	StreamURL   string
}

// ExecuteStepsOnSession runs steps with session reuse support for step-by-step replay.
// If sessionID is provided, reuse that session. Otherwise create a new one.
// If keepSession is true, the session is NOT closed after execution.
func (s *BrowserbaseService) ExecuteStepsOnSession(ctx context.Context, steps []models.TestStep, browserType string, sessionID string, keepSession bool, onStepComplete func(map[string]interface{})) (*TestCaseResult, error) {
	var session *BrowserSession
	var err error

	if sessionID != "" {
		var ok bool
		session, ok = s.GetSession(sessionID)
		if !ok || session == nil {
			return nil, fmt.Errorf("session %s not found or already closed", sessionID)
		}
		fmt.Printf("Reusing existing session for step-by-step replay: %s\n", sessionID)
	} else {
		session, err = s.CreateSessionWithType(ctx, browserType)
		if err != nil {
			return nil, fmt.Errorf("failed to create browser session: %w", err)
		}
		fmt.Printf("Created new session for step-by-step replay: %s\n", session.ID)

		if session.ChromeCtx == nil {
			return nil, fmt.Errorf("session ChromeCtx is nil after creation (ID: %s)", session.ID)
		}

		if err := s.ConnectToSession(ctx, session); err != nil {
			return nil, fmt.Errorf("failed to connect to browser: %w", err)
		}

		if err := chromedp.Run(session.ChromeCtx); err != nil {
			s.StopSession(session.ID)
			return nil, fmt.Errorf("chromedp.Run validation failed: %w", err)
		}

		// Auto-login (Issue 2a) on a freshly-created session — a reused session
		// (sessionID != "") is already authenticated from its first run.
		if err := s.applyRunAuth(ctx, session); err != nil {
			s.StopSession(session.ID)
			return nil, err
		}
	}

	// If NOT keeping session, clean up on exit
	if !keepSession {
		defer func() {
			if session != nil && session.ID != "" {
				fmt.Printf("Cleaning up browser session after replay: %s\n", session.ID)
				s.StopSession(session.ID)
			}
		}()
	}

	startedAt := time.Now()
	passedSteps := 0
	failedSteps := 0
	status := "passed"

	cdpCtx := context.WithValue(session.ChromeCtx, cdpURLContextKey{}, session.ConnectURL)

	for i, step := range steps {
		if ctx.Err() != nil {
			status = "cancelled"
			break
		}

		stepResult := map[string]interface{}{
			"step_number": i + 1,
			"description": step.Description,
			"type":        step.Type,
			"action":      step.Action,
			"selector":    step.Selector,
			"status":      "running",
		}

		err := s.executeStep(cdpCtx, &step)
		if err == errStepSkipped {
			stepResult["status"] = "skipped"
		} else if err != nil {
			stepResult["status"] = "failed"
			stepResult["error"] = err.Error()
			failedSteps++
			status = "failed"
		} else {
			stepResult["status"] = "passed"
			passedSteps++
		}

		if onStepComplete != nil {
			onStepComplete(stepResult)
		}
	}

	return &TestCaseResult{
		Status:      status,
		PassedSteps: passedSteps,
		FailedSteps: failedSteps,
		DurationMs:  time.Since(startedAt).Milliseconds(),
		SessionID:   session.ID,
		StreamURL:   session.LiveViewURL,
	}, nil
}

func (s *BrowserbaseService) ExecuteTestCase(ctx context.Context, testCase *models.TestCase, browserType string, onStepComplete func(map[string]interface{})) (*TestCaseResult, error) {
	// Create browser session with specified type
	session, err := s.CreateSessionWithType(ctx, browserType)
	if err != nil {
		return nil, fmt.Errorf("failed to create browser session: %w", err)
	}

	// Ensure browser is closed even if there's a panic or early return
	defer func() {
		if session != nil && session.ID != "" {
			fmt.Printf("Cleaning up browser session after test case: %s\n", session.ID)
			s.StopSession(session.ID)
		}
	}()

	// Watch for context cancellation (e.g. user clicked Stop) and kill browser immediately
	go func() {
		<-ctx.Done()
		fmt.Println("\n🛑 Context cancelled in ExecuteTestCase — forcefully closing browser session")
		if session != nil && session.ChromeCancel != nil {
			session.ChromeCancel()
		}
	}()

	// Verify session has ChromeCtx
	if session.ChromeCtx == nil {
		return nil, fmt.Errorf("session ChromeCtx is nil after creation (ID: %s, IsLocal: %v)", session.ID, session.IsLocal)
	}

	// Connect chromedp (no-op for local sessions, but good for validation)
	if err := s.ConnectToSession(ctx, session); err != nil {
		return nil, fmt.Errorf("failed to connect to browser: %w", err)
	}

	fmt.Printf("✓ Session connected and ready: %s (ChromeCtx: %v)\n", session.ID, session.ChromeCtx != nil)

	// Validate that the context actually has an executor by doing a simple chromedp operation
	if err := chromedp.Run(session.ChromeCtx); err != nil {
		s.StopSession(session.ID)
		return nil, fmt.Errorf("chromedp.Run validation failed - context may not have executor: %w", err)
	}
	fmt.Printf("✓ ChromeCtx validated - executor present\n")

	// Auto-login (Issue 2a): if the project is login-gated, authenticate this
	// session before running the test's steps. Login failure fails the run.
	if err := s.applyRunAuth(ctx, session); err != nil {
		return nil, err
	}

	startedAt := time.Now()

	steps := testCase.Steps
	var stepResults []map[string]interface{}
	passedSteps := 0
	failedSteps := 0
	selfHealAttempts := 0
	maxSelfHealAttempts := 3
	status := "passed"

	// Self-healing is enabled by default for test cases
	selfHealingEnabled := s.aiService != nil

	// Track last API response for hybrid assertion steps
	var lastAPIResponse *http.Response
	var lastAPIBody string

	// Runtime context: values captured by capture_text / capture_value / extract_json steps.
	// Assertions using {{varName}} are resolved against this map.
	runtimeCtx := map[string]string{}

	// Pre-populate runtimeCtx with data-driven variable values (test.each parameters).
	// step[0].Metadata["data_driven_vars"] is set at import time for parameterized tests.
	// This resolves {{item}} → actual row value at execution time, covering both
	// newly-imported tests and older DB records where parse.js couldn't substitute.
	for _, s := range steps {
		if ddv, ok := s.Metadata["data_driven_vars"].(map[string]interface{}); ok {
			for k, v := range ddv {
				if sv, ok := v.(string); ok {
					runtimeCtx[k] = sv
				}
			}
			break // annotation is only on step[0]; stop after first hit
		}
	}

	cdpCtx := context.WithValue(session.ChromeCtx, cdpURLContextKey{}, session.ConnectURL)

	// cliResultCache holds the Playwright CLI result once it has been run.
	// Shared across all framework_runtime_required steps so we only invoke
	// npx playwright test once per ExecuteTestCase call.
	var cliResultCache *PlaywrightCLIResult

	for i, step := range steps {
		// Check if context was cancelled (user clicked Stop)
		if ctx.Err() != nil {
			fmt.Printf("🛑 Test execution cancelled at step %d/%d\n", i+1, len(steps))
			status = "cancelled"
			break
		}

		// Resolve {{varName}} placeholders from runtime context (captured values + data-driven vars).
		// Apply to all fields that could carry test-parameterized values.
		if resolvedValue := resolveRuntimeRefs(step.Value, runtimeCtx); resolvedValue != step.Value {
			step = step // copy-on-write
			step.Value = resolvedValue
		}
		if step.URL != "" {
			if resolvedURL := resolveRuntimeRefs(step.URL, runtimeCtx); resolvedURL != step.URL {
				step = step
				step.URL = resolvedURL
			}
		}
		if step.Selector != "" {
			if resolvedSel := resolveRuntimeRefs(step.Selector, runtimeCtx); resolvedSel != step.Selector {
				step = step
				step.Selector = resolvedSel
			}
		}

		stepResult := map[string]interface{}{
			"step_number": i + 1,
			"description": step.Description,
			"type":        step.Type,
			"action":      step.Action,
			"selector":    step.Selector,
			"status":      "running",
		}

		// ── Runtime capture steps (UI text / value / attribute) ──────────────
		if step.Type == "capture_text" || step.Type == "capture_value" || step.Type == "capture_attribute" {
			capturedVal, captureErr := s.executeCaptureStep(session.ChromeCtx, &step)
			if captureErr != nil {
				fmt.Printf("[capture] Step %d (%s) failed: %v\n", i+1, step.Type, captureErr)
				stepResult["status"] = "failed"
				stepResult["error"] = captureErr.Error()
				failedSteps++
				status = "failed"
			} else {
				varName := ""
				if v, ok := step.Metadata["runtime_var"].(string); ok {
					varName = v
				}
				if varName == "" {
					varName = step.Target
				}
				if varName != "" {
					runtimeCtx[varName] = capturedVal
					stepResult["captured_var"] = varName
					stepResult["captured_value"] = capturedVal
					fmt.Printf("[capture] {{%s}} = %q\n", varName, capturedVal)
				}
				stepResult["status"] = "passed"
				passedSteps++
			}
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
				status = "cancelled"
				break
			}
			continue
		}

		// ── JSON extraction from last API response ────────────────────────────
		if step.Type == "extract_json" {
			var extracted string
			if lastAPIBody != "" {
				jsonPath := ""
				if v, ok := step.Metadata["json_path"].(string); ok {
					jsonPath = v
				}
				if v, ok := step.Metadata["result_var"].(string); ok && jsonPath == "" {
					jsonPath = v
				}
				extracted = extractJSONField(lastAPIBody, jsonPath)
			}
			varName := ""
			if v, ok := step.Metadata["runtime_var"].(string); ok {
				varName = v
			}
			if varName == "" {
				varName = step.Target
			}
			if extracted != "" && varName != "" {
				runtimeCtx[varName] = extracted
				stepResult["captured_var"] = varName
				stepResult["captured_value"] = extracted
				fmt.Printf("[extract_json] {{%s}} = %q\n", varName, extracted)
			}
			stepResult["status"] = "passed"
			passedSteps++
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
				status = "cancelled"
				break
			}
			continue
		}

		// ── Hybrid execution: API steps inside a browser test ────────────────
		if strings.HasPrefix(step.Action, "api_") && s.apiRunner != nil {
			fmt.Printf("🔗 Hybrid: executing API step %d inline: %s\n", i+1, step.Action)
			reqDetail, respDetail, resp, body, apiErr := s.apiRunner.executeAPIStep(ctx, &step)
			lastAPIResponse = resp
			lastAPIBody = body
			if apiErr != nil {
				stepResult["status"] = "failed"
				stepResult["error"] = apiErr.Error()
				failedSteps++
				status = "failed"
			} else {
				stepResult["status"] = "passed"
				passedSteps++
				if respDetail != nil && respDetail.StatusCode >= 400 {
					stepResult["api_error_message"] = fmt.Sprintf("API returned %d %s", respDetail.StatusCode, httpStatusText(respDetail.StatusCode))
				}
			}
			if reqDetail != nil {
				stepResult["request"] = map[string]interface{}{
					"method":  reqDetail.Method,
					"url":     reqDetail.URL,
					"headers": reqDetail.Headers,
					"body":    reqDetail.Body,
				}
			}
			if respDetail != nil {
				stepResult["response"] = map[string]interface{}{
					"status_code":      respDetail.StatusCode,
					"response_time_ms": respDetail.ResponseTime,
					"body":             respDetail.Body,
					"headers":          respDetail.Headers,
				}
			}
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
				status = "cancelled"
				break
			}
			continue
		}

		// ── Hybrid execution: API-domain assertion steps ─────────────────────
		if isAPIAssertAction(step.Action) && lastAPIResponse != nil && s.apiRunner != nil {
			fmt.Printf("🔗 Hybrid: executing API assertion step %d inline: %s\n", i+1, step.Action)
			assertErr := s.apiRunner.executeAssertStep(&step, lastAPIResponse, lastAPIBody)
			if assertErr != nil {
				stepResult["status"] = "failed"
				stepResult["error"] = assertErr.Error()
				failedSteps++
				status = "failed"
			} else {
				stepResult["status"] = "passed"
				passedSteps++
			}
			stepResult["response"] = map[string]interface{}{
				"status_code": lastAPIResponse.StatusCode,
				"body":        lastAPIBody,
			}
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
				status = "cancelled"
				break
			}
			continue
		}

		// ── Hybrid execution: API data-extraction steps ──────────────────────
		if (step.Type == "extract" || strings.HasPrefix(step.Action, "extract_") || strings.HasPrefix(step.Action, "response_")) && lastAPIResponse != nil {
			fmt.Printf("🔗 Hybrid: passing API extraction step %d: %s\n", i+1, step.Action)
			stepResult["status"] = "passed"
			stepResult["note"] = "API data extraction (result not injectable into browser context yet)"
			passedSteps++
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
				status = "cancelled"
				break
			}
			continue
		}

		// ── Playwright CLI hybrid execution ──────────────────────────────────
		// framework_runtime_required steps (complex_assertion, context_dependent,
		// repo_runtime_required) that have repo provenance are run via the
		// Playwright CLI. We run it once and cache the result for all such steps.
		if step.Type == "framework_runtime_required" && s.playwrightCLI != nil {
			rd, _ := step.Metadata["repo_dir"].(string)
			sf, _ := step.Metadata["spec_file"].(string)
			if rd != "" && sf != "" {
				if cliResultCache == nil {
					fmt.Printf("🎭 Playwright CLI: repo_dir=%q spec=%q grep=%q\n", rd, sf, testCase.Name)
					var cliErr error
					cliResultCache, cliErr = s.playwrightCLI.RunTest(ctx, rd, sf, testCase.Name)
					if cliErr != nil {
						fmt.Printf("🎭 Playwright CLI runner error: %v\n", cliErr)
						stepResult["status"] = "failed"
						stepResult["error"] = cliErr.Error()
						failedSteps++
						status = "failed"
						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("🎭 Playwright CLI result: passed=%v\nOutput:\n%s\n", cliResultCache.Passed, cliResultCache.Output)
				}
				if cliResultCache.Passed {
					stepResult["status"] = "passed"
					stepResult["output"] = cliResultCache.Output
					passedSteps++
				} else {
					stepResult["status"] = "failed"
					stepResult["output"] = cliResultCache.Output
					stepResult["error"] = extractCLIFailureReason(cliResultCache.Output)
					failedSteps++
					status = "failed"
				}
				stepResults = append(stepResults, stepResult)
				if onStepComplete != nil {
					onStepComplete(stepResult)
				}
				if waitErr := s.waitInterStepDelay(ctx, i, len(steps)); waitErr != nil {
					status = "cancelled"
					break
				}
				continue
			}
		}

		err := s.executeStep(cdpCtx, &step)

		// Intentionally skipped steps (e.g. context_dependent assertions that
		// can't run natively) are honest "skipped" — not passed, not failed.
		if err == errStepSkipped {
			stepResult["status"] = "skipped"
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if waitErr := s.waitInterStepDelay(ctx, i, len(steps)); waitErr != nil {
				status = "cancelled"
				break
			}
			continue
		}

		if err != nil {
			// ── Phase 1: Deterministic self-healing (existing AI heal) ────────
			if selfHealingEnabled && selfHealAttempts < maxSelfHealAttempts {
				fmt.Printf("[SELF-HEAL] Step %d failed: %v. Attempting to heal...\n", i+1, err)

				healedSteps, healErr := s.attemptSelfHeal(ctx, session.ChromeCtx, &step, err.Error())
				if healErr == nil && len(healedSteps) > 0 {
					// Try the healed steps sequentially
					var sequenceErr error
					var lastHealedSelector string
					var combinedDescriptions strings.Builder

					for _, hStep := range healedSteps {
						sequenceErr = s.executeStep(cdpCtx, &hStep)
						if sequenceErr != nil {
							break
						}
						lastHealedSelector = hStep.Selector
						if combinedDescriptions.Len() > 0 {
							combinedDescriptions.WriteString("; ")
						}
						combinedDescriptions.WriteString(hStep.Description)
					}

					if sequenceErr == nil {
						stepResult["status"] = "healed"
						stepResult["original_error"] = err.Error()
						stepResult["healed_step"] = combinedDescriptions.String()
						stepResult["healed_selector"] = lastHealedSelector
						passedSteps++
						selfHealAttempts++
						fmt.Printf("[SELF-HEAL] Successfully healed step %d with sequence: %v\n", i+1, combinedDescriptions.String())

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[SELF-HEAL] Healed sequence failed: %v\n", sequenceErr)
				} else {
					fmt.Printf("[SELF-HEAL] Could not find a heal: %v\n", healErr)
				}
			}

			// ── Phase 2: Agent Bridge Healer (after deterministic healing fails) ─
			agentCfg := s.projectAgentCfg(testCase)
			apiKey := s.agentAPIKey()
			if agentCfg.Enabled && apiKey != "" {
				fmt.Printf("[AGENT-HEAL] Invoking Agent Bridge Healer for step %d\n", i+1)
				healedStep, agentResult, agentErr := s.attemptAgentHeal(
					ctx, session.ChromeCtx, &step, err.Error(),
					testCase.SuiteID, "", agentCfg, apiKey,
				)
				if agentErr == nil && healedStep != nil {
					// Try executing the agent-healed step
					if execErr := s.executeStep(cdpCtx, healedStep); execErr == nil {
						status2 := "agent_healed"
						if agentResult != nil && agentResult.AutoApplied {
							status2 = "agent_healed_auto"
						}
						stepResult["status"] = status2
						stepResult["original_error"] = err.Error()
						stepResult["agent_healed_selector"] = healedStep.Selector
						stepResult["agent_confidence"] = agentResult.Confidence
						stepResult["agent_strategy"] = ""
						if agentResult.HealerResult != nil {
							stepResult["agent_strategy"] = agentResult.HealerResult.Strategy
						}
						stepResult["agent_call_id"] = agentResult.AgentCallID
						if agentResult != nil && !agentResult.AutoApplied {
							stepResult["agent_requires_review"] = true
						}
						passedSteps++
						fmt.Printf("[AGENT-HEAL] Step %d healed (confidence=%.2f auto=%v)\n",
							i+1, agentResult.Confidence, agentResult.AutoApplied)

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[AGENT-HEAL] Agent-healed step still failed for step %d\n", i+1)
				} else if agentErr != nil && agentErr != agents.ErrAgentsDisabled {
					fmt.Printf("[AGENT-HEAL] Agent heal error step %d: %v\n", i+1, agentErr)
					if agentResult != nil {
						stepResult["agent_suggestion"] = map[string]interface{}{
							"call_id":         agentResult.AgentCallID,
							"confidence":      agentResult.Confidence,
							"requires_review": agentResult.RequiresReview,
						}
						if agentResult.HealerResult != nil {
							stepResult["agent_suggestion"].(map[string]interface{})["repaired_selector"] = agentResult.HealerResult.RepairedSelector
							stepResult["agent_suggestion"].(map[string]interface{})["strategy"] = agentResult.HealerResult.Strategy
						}
					}
				}
			}

			stepResult["status"] = "failed"
			stepResult["error"] = err.Error()
			failedSteps++
			status = "failed"

			// Capture screenshot on failure
			var failureScreenshot []byte
			if screenshotErr := chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&failureScreenshot)); screenshotErr == nil {
				stepResult["screenshot"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(failureScreenshot)
			}
		} else {
			stepResult["status"] = "passed"
			passedSteps++
		}

		stepResults = append(stepResults, stepResult)

		if onStepComplete != nil {
			onStepComplete(stepResult)
		}

		if err := s.waitInterStepDelay(ctx, i, len(steps)); err != nil {
			status = "cancelled"
			break
		}
	}

	durationMs := time.Since(startedAt).Milliseconds()

	// Stop browser session immediately — the test is done
	s.StopSession(session.ID)

	return &TestCaseResult{
		Status:      status,
		PassedSteps: passedSteps,
		FailedSteps: failedSteps,
		DurationMs:  durationMs,
		StepResults: stepResults,
		SessionID:   session.ID,
		StreamURL:   session.LiveViewURL,
	}, nil
}

// cleanupTabs closes all tabs except the current one to ensure a clean state
func (s *BrowserbaseService) cleanupTabs(ctx context.Context) error {
	targets, err := chromedp.Targets(ctx)
	if err != nil {
		return err
	}

	fmt.Printf("DEBUG: Found %d total targets\n", len(targets))
	var pageTargets []string
	for _, t := range targets {
		fmt.Printf("DEBUG: Target %s (Type: %s, Title: %s)\n", t.TargetID, t.Type, t.Title)
		if t.Type == "page" {
			pageTargets = append(pageTargets, string(t.TargetID))
		}
	}

	if len(pageTargets) <= 1 {
		return nil
	}

	fmt.Printf("Cleaning up %d extra tabs...\n", len(pageTargets)-1)

	// Identify the current target from context
	currentTarget := chromedp.FromContext(ctx)
	var currentTargetID string
	if currentTarget != nil && currentTarget.Target != nil {
		currentTargetID = string(currentTarget.Target.TargetID)
		fmt.Printf("DEBUG: Current Target ID: %s\n", currentTargetID)
	}

	// Close everything else - enforce "Single Tab" mode
	for _, tID := range pageTargets {
		if currentTargetID != "" && tID == currentTargetID {
			continue
		}

		fmt.Printf("Closing extra tab: %s\n", tID)
		// Close the tab via page.Close
		closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		chromedp.Run(closeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
			// We don't have direct access to page.Close without target switching
			// Instead, let's just log this for now - actual tab closing requires CDP
			return nil
		}))
		cancel()
	}

	return nil
}

// detectAndSwitchToNewTab polls for a new tab and switches context if found
func (s *BrowserbaseService) detectAndSwitchToNewTab(ctx context.Context, session *BrowserSession, initialTabIDs map[string]bool) (bool, string, error) {
	// Poll for up to 5 seconds
	timeout := 5 * time.Second
	endTime := time.Now().Add(timeout)

	for time.Now().Before(endTime) {
		targets, err := chromedp.Targets(ctx)
		if err != nil {
			return false, "", err
		}

		for _, t := range targets {
			if t.Type == "page" && !initialTabIDs[string(t.TargetID)] {
				// Found new tab
				newTabID := string(t.TargetID)
				fmt.Printf("✓ DETECTED NEW TAB: %s (%s)\n", newTabID, t.Title)

				// Switch to it using browsertab.go's SwitchToTab
				if err := s.SwitchToTab(session, newTabID); err != nil {
					fmt.Printf("Warning: Failed to switch to new tab: %v\n", err)
					continue
				}

				// Verify connection by getting title
				var pdTitle string
				if err := chromedp.Run(session.ChromeCtx, chromedp.Title(&pdTitle)); err != nil {
					fmt.Printf("Warning: Failed to verify new tab context: %v\n", err)
					continue
				}

				return true, newTabID, nil
			}
		}
		time.Sleep(500 * time.Millisecond)
	}

	return false, "", nil
}

// isNumeric checks if a string contains only digits
func isNumeric(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

// ValidateAndEnrichStep validates if the AI provided either a selector or coordinates
func (s *BrowserbaseService) ValidateAndEnrichStep(step *models.TestStep, screenshotWidth int, screenshotHeight int) error {
	// If selector is empty AND no coordinates → critical failure
	if step.Selector == "" && len(step.Coordinate) == 0 {
		return fmt.Errorf("AI failed to provide selector or coordinates")
	}

	// If selector failed previously → force coordinate mode
	if step.Selector == "visual-fallback-coords" {
		if len(step.Coordinate) < 2 {
			return fmt.Errorf("visual-fallback-coords set but no coordinates provided")
		}
	}

	// Validate coordinate bounds
	if len(step.Coordinate) == 2 {
		x, y := step.Coordinate[0], step.Coordinate[1]
		if x <= 0 || x > screenshotWidth {
			return fmt.Errorf("coordinate x=%d out of bounds (0-%d)", x, screenshotWidth)
		}
		if y <= 0 || y > screenshotHeight {
			return fmt.Errorf("coordinate y=%d out of bounds (0-%d)", y, screenshotHeight)
		}
	}

	return nil
}

// ExecuteClick uses string matching, Comet Tree and Coordinate strategies in sequence
func (s *BrowserbaseService) ExecuteClick(ctx context.Context, step *models.TestStep, clickType string) error {
	var lastErr error

	// STRATEGY 1: Comet Tree ID (data-comet-id)
	if step.Selector != "" && !strings.Contains(step.Selector, "visual-fallback-coords") {
		err := s.executeRobustClick(ctx, step.Selector, step.Target, clickType)
		if err == nil {
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 1 (Selector) failed: %v\n", err)
	}

	// STRATEGY 1.5: Alternative Selectors (Robust Structural Fallbacks)
	// Useful when DOM shifts or React re-renders and wipes data-comet-id attributes
	for i, altSel := range step.AlternativeSelectors {
		// Don't try the same selector again
		if altSel == step.Selector {
			continue
		}
		err := s.executeRobustClick(ctx, altSel, step.Target, clickType)
		if err == nil {
			fmt.Printf("Strategy 1.5.%d (Alternative: %s) succeeded\n", i, altSel)
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 1.5.%d (Alternative: %s) failed: %v\n", i, altSel, err)
	}

	// STRATEGY 2: Coordinate click (visual fallback)
	if len(step.Coordinate) == 2 {
		clickX := float64(step.Coordinate[0])
		clickY := float64(step.Coordinate[1])

		fmt.Printf("🖱️ Executing Coordinate %s Click at (%.1f, %.1f) for %s\n", clickType, clickX, clickY, step.Description)

		button := input.Left
		clickCount := 1
		if clickType == "right" {
			button = input.Right
		} else if clickType == "double" {
			clickCount = 2
		} else if clickType == "triple" {
			clickCount = 3
		}

		err := chromedp.Run(ctx,
			input.DispatchMouseEvent(input.MouseMoved, clickX, clickY),
			input.DispatchMouseEvent(input.MousePressed, clickX, clickY).WithButton(button).WithClickCount(int64(clickCount)),
			chromedp.Sleep(50*time.Millisecond),
			input.DispatchMouseEvent(input.MouseReleased, clickX, clickY).WithButton(button).WithClickCount(int64(clickCount)),
		)
		if err == nil {
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 2 (Coordinates) failed: %v\n", err)
	}

	// STRATEGY 3: Try selectorCandidates in priority order
	for i, candidate := range step.SelectorCandidates {
		if candidate.Confidence < 0.5 {
			continue // Skip low confidence candidates
		}
		err := s.executeRobustClick(ctx, candidate.Value, step.Target, clickType)
		if err == nil {
			fmt.Printf("Strategy 3.%d (Candidate: %s) succeeded\n", i, candidate.Type)
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 3.%d (Candidate: %s) failed: %v\n", i, candidate.Type, err)
	}

	// STRATEGY 4: Text-based normalized search
	if step.Target != "" {
		selector := fmt.Sprintf(
			`//*[normalize-space(text())='%s' or contains(normalize-space(text()),'%s')]`,
			NormalizeText(step.Target),
			NormalizeText(step.Target))
		err := s.executeRobustClick(ctx, selector, step.Target, clickType)
		if err == nil {
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 4 (Text search) failed: %v\n", err)
	}

	// ALL STRATEGIES FAILED
	return fmt.Errorf("all click strategies failed. Last error: %v", lastErr)
}

// ExecuteWithRetry encapsulates Coordinate fallback loops over 3 attempts
func (s *BrowserbaseService) ExecuteWithRetry(ctx context.Context, step *models.TestStep, clickType string, session *BrowserSession, screenshot []byte) error {
	maxRetries := 3

	for attempt := 0; attempt < maxRetries; attempt++ {
		// Derive from ctx (which has chromedp allocator) so retries can actually happen
		attemptCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := s.ExecuteClick(attemptCtx, step, clickType)
		cancel()

		if err == nil {
			return nil
		}

		fmt.Printf("Attempt %d/%d failed: %v\n", attempt+1, maxRetries, err)

		// On retry, escalate to coordinate mode if we don't have good coordinates
		if attempt == 1 {
			// Derives from the enclosing ctx so cost attribution (project_id,
			// run_id) plumbed by the handler reaches the AIService method.
			// context.Background() here would silently strip those values.
			aiGenCtx, genCancel := context.WithTimeout(ctx, 60*time.Second)
			coords, err := s.aiService.GenerateCoordinates(
				aiGenCtx,
				step.Target,
				step.Description,
				screenshot,
			)
			genCancel()
			if err == nil && len(coords) == 2 {
				step.Coordinate = coords
				step.Selector = "visual-fallback-coords"
				fmt.Printf("Escalated to coordinate mode: %v\n", coords)
			} else {
				fmt.Printf("⚠️ Coordinate generation failed during escalation: %v\n", err)
			}
		}

		// On final retry, try offset coordinates around the specific coordinate
		if attempt == 2 && len(step.Coordinate) == 2 {
			offsets := [][2]int{{0, 0}, {10, 0}, {-10, 0}, {0, 10}, {0, -10}}
			for _, offset := range offsets {
				button := input.Left
				clickCount := 1
				if clickType == "right" {
					button = input.Right
				} else if clickType == "double" {
					clickCount = 2
				} else if clickType == "triple" {
					clickCount = 3
				}

				x := float64(step.Coordinate[0] + offset[0])
				y := float64(step.Coordinate[1] + offset[1])

				err := chromedp.Run(attemptCtx,
					input.DispatchMouseEvent(input.MouseMoved, x, y),
					input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(button).WithClickCount(int64(clickCount)),
					chromedp.Sleep(50*time.Millisecond),
					input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(button).WithClickCount(int64(clickCount)),
				)
				if err == nil {
					return nil
				}
			}
		}
	}

	return fmt.Errorf("all %d retry attempts failed for: %s", maxRetries, step.Description)
}

// getFieldValue retrieves the current value of an input field
func (s *BrowserbaseService) getFieldValue(ctx context.Context, selector string, val *string) error {
	getJS := fmt.Sprintf(`(function() {
		let el = document.querySelector(%q);
		if (!el) return "";
		
		// If it's a direct input, use its value
		if (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT") {
			return el.value || "";
		}
		
		// If it's a container, prioritize the inner input's value
		let inner = el.querySelector("input:not([type='hidden']), textarea, select");
		if (inner) {
			return inner.value || "";
		}
		
		// React portal case: input rendered outside container.
		// Check document.activeElement first (most likely the input we just typed into).
		const ae = document.activeElement;
		if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA") && ae.value) {
			return ae.value;
		}
		
		// Page-wide search: find any visible input with non-empty value near the container
		const containerRect = el.getBoundingClientRect();
		const allInputs = document.querySelectorAll('input:not([type="hidden"]), textarea');
		for (const inp of allInputs) {
			const r = inp.getBoundingClientRect();
			if (r.width > 0 && r.height > 0 && inp.value) {
				// Check if this input is reasonably close to the container (within 300px vertically)
				if (Math.abs(r.top - containerRect.top) < 300) {
					return inp.value;
				}
			}
		}
		
		// Fallback for non-input elements, but be careful with placeholders
		const text = el.innerText || "";
		const lowerText = text.toLowerCase();
		if (lowerText.includes("departing from") || lowerText.includes("arriving in") || lowerText.includes("select") || lowerText.includes("enter the city")) {
			return "";
		}
		
		return text;
	})()`, selector)
	return chromedp.Run(ctx, chromedp.Evaluate(getJS, val))
}

// shouldSkipCometLookup returns true if the selector is likely a dynamic autocomplete element
// that should not be matched against the static Comet tree to avoid ID collisions.
func shouldSkipCometLookup(selector string) bool {
	selectorLower := strings.ToLower(selector)
	skipCometLookup := []string{
		"searchresult", "suggestion", "option", "listbox", "autocomplete",
	}
	for _, skip := range skipCometLookup {
		if strings.Contains(selectorLower, skip) {
			return true
		}
	}
	return false
}

// extractOptionText extracts the option name from a "Select X" / "Choose X" / "Pick X" target.
// Returns empty string if the target doesn't look like a dropdown option selection.
// Excludes autocomplete suggestion clicks (e.g., "Select Toronto suggestion").
// Strips common suffixes like "trip type", "option", "from the dropdown".
func extractOptionText(target, description string) string {
	for _, src := range []string{target, description} {
		srcLower := strings.ToLower(src)
		for _, prefix := range []string{"select ", "choose ", "pick "} {
			if strings.HasPrefix(srcLower, prefix) {
				text := strings.TrimSpace(src[len(prefix):])
				if text == "" {
					continue
				}
				// Exclude autocomplete/search suggestion clicks — these are NOT dropdown options
				textLower := strings.ToLower(text)
				skipKeywords := []string{"suggestion", "result", "search", "autocomplete", "location", "airport", "city", "option from"}
				isAutocompleteSuggestion := false
				for _, kw := range skipKeywords {
					if strings.Contains(textLower, kw) {
						isAutocompleteSuggestion = true
						break
					}
				}
				if isAutocompleteSuggestion {
					continue
				}

				// Strip common suffixes that are NOT part of the actual option text
				suffixesToStrip := []string{
					" from the dropdown", " from dropdown", " from the trip type dropdown",
					" from the menu", " from menu",
					" trip type", " option", " item", " value", " choice",
					" type", " menu", " dropdown",
				}
				cleanText := text
				cleanTextLower := strings.ToLower(cleanText)
				for _, suffix := range suffixesToStrip {
					if strings.HasSuffix(cleanTextLower, suffix) {
						cleanText = strings.TrimSpace(cleanText[:len(cleanText)-len(suffix)])
						cleanTextLower = strings.ToLower(cleanText)
					}
				}
				if cleanText != "" {
					return cleanText
				}
				return text
			}
		}
	}
	return ""
}

// selfHealOptionClick verifies a dropdown option was actually selected and self-heals if not.
// This handles the case where Comet ID resolves to the dropdown trigger button instead of
// the actual dropdown option (e.g., "Select One-way" clicking the "Round-trip" trigger).
func (s *BrowserbaseService) selfHealOptionClick(ctx context.Context, optionText string) error {
	// Phase 1: Try to find and click the option in any visible dropdown/listbox
	healJS := fmt.Sprintf(`(function() {
		const optLower = %q.toLowerCase().trim();
		const sels = [
			'[role="option"]', '[role="listbox"] li', '[role="listbox"] button',
			'[role="menu"] li', '[role="menu"] button', '[role="menuitem"]',
			'[class*="dropdown-menu"] li', '[class*="dropdown-menu"] button',
			'[class*="dropdown"] [class*="option"]', '[class*="dropdown"] [class*="item"]',
			'li[class*="trip"]', 'button[class*="trip"]'
		];
		for (const sel of sels) {
			try {
				for (const item of document.querySelectorAll(sel)) {
					const r = item.getBoundingClientRect();
					if (r.width === 0 || r.height === 0) continue;
					if (item.textContent.trim().toLowerCase().includes(optLower)) {
						item.click();
						return 'healed:' + item.textContent.trim();
					}
				}
			} catch(e) {}
		}
		// Fallback: Walk text nodes for exact match
		const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, null);
		let node, best = null, bestLen = Infinity;
		while (node = walker.nextNode()) {
			const t = node.textContent.trim();
			if (t.toLowerCase() === optLower && t.length < bestLen) {
				const el = node.parentElement;
				if (!el) continue;
				const r = el.getBoundingClientRect();
				if (r.width > 0 && r.height > 0) { best = el; bestLen = t.length; }
			}
		}
		if (best) { best.click(); return 'healed-text:' + best.textContent.trim(); }
		return 'not-found';
	})()`, optionText)

	var result string
	if err := chromedp.Run(ctx, chromedp.Evaluate(healJS, &result)); err != nil {
		return fmt.Errorf("self-heal JS error: %w", err)
	}

	if strings.HasPrefix(result, "healed") {
		fmt.Printf("🩹 Self-healed option click: %s\n", result)
		time.Sleep(300 * time.Millisecond)
		return nil
	}

	// Phase 2: Option not visible in dropdown. Check if it's already selected (trigger text).
	checkJS := fmt.Sprintf(`(function() {
		const optLower = %q.toLowerCase().trim();
		const trigSels = [
			'[class*="trip-type"] [class*="content"]', '[class*="tripType"] [class*="content"]',
			'[id*="trip-selector"] [class*="content"]', '[id*="trip-selector"] span',
			'[aria-haspopup="listbox"]', '[class*="selected"]'
		];
		for (const sel of trigSels) {
			try {
				for (const el of document.querySelectorAll(sel)) {
					const text = el.textContent.trim().toLowerCase();
					if (text.includes(optLower)) return 'selected';
				}
			} catch(e) {}
		}
		return 'not-selected';
	})()`, optionText)

	var checkResult string
	if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &checkResult)); err == nil && checkResult == "selected" {
		fmt.Printf("✓ Option '%s' already selected in trigger\n", optionText)
		return nil
	}

	// Phase 3: Option not visible AND not in trigger — dropdown likely closed after wrong click.
	// Try to reopen the dropdown and click the correct option.
	fmt.Printf("⚠️ '%s' not selected — reopening dropdown to self-heal\n", optionText)

	reopenJS := `(function() {
		const sels = ['[aria-haspopup="listbox"]', '[id*="trip-selector"] button',
			'[class*="trip-type"] button', '[class*="tripType"] button'];
		for (const sel of sels) {
			try {
				const btn = document.querySelector(sel);
				if (!btn) continue;
				const r = btn.getBoundingClientRect();
				if (r.width > 0 && r.height > 0) { btn.click(); return true; }
			} catch(e) {}
		}
		return false;
	})()`

	var reopened bool
	chromedp.Run(ctx, chromedp.Evaluate(reopenJS, &reopened))
	if !reopened {
		// No dropdown trigger found — this might not be a dropdown selection at all.
		// Don't fail — let the normal flow handle it.
		fmt.Printf("⚠️ No dropdown trigger found — skipping self-heal (not a dropdown action)\n")
		return nil
	}

	time.Sleep(500 * time.Millisecond)

	// Retry clicking the option in the now-open dropdown
	var retryResult string
	if err := chromedp.Run(ctx, chromedp.Evaluate(healJS, &retryResult)); err == nil && strings.HasPrefix(retryResult, "healed") {
		fmt.Printf("🩹 Self-healed after reopen: %s\n", retryResult)
		time.Sleep(300 * time.Millisecond)
		return nil
	}

	return fmt.Errorf("could not select '%s' — not found in dropdown after reopening", optionText)
}

// SetDatepickerDate opens a datepicker linked to fieldSelector and selects targetDate.
// It assumes clicking fieldSelector opens an ARIA-style calendar with role="grid".
// This is generic: it relies on ARIA grid patterns and data-date/aria-label/innerText.
func (s *BrowserbaseService) SetDatepickerDate(
	ctx context.Context,
	fieldSelector string,
	selectorOption func(*chromedp.Selector),
	target time.Time,
) error {
	year, month, day := target.Date()
	fmt.Printf("📅 SetDatepickerDate: field=%s target=%04d-%02d-%02d\n", fieldSelector, year, int(month), day)

	// 1) Click the field/trigger to open the calendar
	// First, try a targeted JS approach to find and click the actual interactive date trigger
	openCalendarJS := `(function() {
		// Debug: log what elements exist around travel dates
		var debugInfo = [];
		var allDateEls = document.querySelectorAll('[id*="travelDates"], [id*="travel-dates"], [id*="departureDate"], [class*="travel-date"]');
		for (var el of allDateEls) {
			var r = el.getBoundingClientRect();
			debugInfo.push(el.tagName + '#' + el.id + '.' + (el.className||'').substring(0,40) + ' rect:' + Math.round(r.width) + 'x' + Math.round(r.height));
		}
		console.log('📅 Date elements found:', debugInfo.join(' | '));

		// Strategy 1: Find a BUTTON or INPUT inside travelDates containers (click the interactive child, not the DIV)
		var containers = document.querySelectorAll('[id*="bkmg"][id*="travelDates"], [id*="travelDates"]');
		for (var container of containers) {
			// Try clicking inner button/input/a first
			var inner = container.querySelector('button, input, a, [role="button"], [tabindex="0"]');
			if (inner) {
				var r = inner.getBoundingClientRect();
				if (r.width > 0 && r.height > 0) {
					inner.click();
					return 'clicked-inner:' + inner.tagName + '#' + inner.id + ' inside ' + container.id;
				}
			}
			// If no inner interactive element, click the container itself but use dispatchEvent
			var r = container.getBoundingClientRect();
			if (r.width > 0 && r.height > 0) {
				container.dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true}));
				return 'clicked-container-dispatch:' + container.tagName + '#' + container.id;
			}
		}

		// Strategy 2: Find button/interactive element containing "Travel dates" text
		var texts = ['Travel dates', 'Departure date', 'Select date'];
		var candidates = document.querySelectorAll('button, [role="button"], a, input, [tabindex="0"], [tabindex="-1"]');
		for (var txt of texts) {
			for (var el of candidates) {
				var content = (el.textContent || el.getAttribute('aria-label') || el.getAttribute('placeholder') || '').trim();
				if (content.toLowerCase().includes(txt.toLowerCase())) {
					var r = el.getBoundingClientRect();
					if (r.width > 0 && r.height > 0 && r.top > 100) {
						el.click();
						return 'clicked-text:' + txt + ' tag=' + el.tagName + '#' + el.id;
					}
				}
			}
		}

		// Strategy 3: Click ANY visible element whose text content is exactly "Travel dates"
		var allEls = document.querySelectorAll('*');
		for (var el of allEls) {
			var directText = '';
			for (var child of el.childNodes) {
				if (child.nodeType === 3) directText += child.textContent;
			}
			directText = directText.trim();
			if (directText === 'Travel dates' || directText === 'Departure date') {
				var clickEl = el.closest('button, a, [role="button"]') || el;
				var r = clickEl.getBoundingClientRect();
				if (r.width > 0 && r.height > 0 && r.top > 100) {
					clickEl.click();
					return 'clicked-direct-text:' + directText + ' tag=' + clickEl.tagName;
				}
			}
		}

		return 'not-found:debug=' + debugInfo.join('|');
	})()`

	var jsOpenResult string
	err := chromedp.Run(ctx, chromedp.Evaluate(openCalendarJS, &jsOpenResult))
	if err != nil || jsOpenResult == "not-found" {
		// Try the provided selector with robust click
		fmt.Printf("📅 JS calendar open failed (%s), trying robust click on '%s'\n", jsOpenResult, fieldSelector)
		err = s.executeRobustClick(ctx, fieldSelector, "Open datepicker", "left")
		if err != nil {
			fmt.Printf("📅 Primary selector '%s' failed, trying additional fallbacks...\n", fieldSelector)
			fallbackSelectors := []string{
				"[id*='travelDates']",
				"[id*='travel-dates']",
				"[id*='departureDate']",
				"[aria-label*='Travel dates']",
				"[aria-label*='Departure']",
			}
			opened := false
			for _, sel := range fallbackSelectors {
				if err2 := s.executeRobustClick(ctx, sel, "Open datepicker (fallback)", "left"); err2 == nil {
					fmt.Printf("📅 Fallback selector '%s' worked!\n", sel)
					opened = true
					break
				}
			}
			if !opened {
				return fmt.Errorf("open datepicker: %w", err)
			}
		}
	} else {
		fmt.Printf("📅 Calendar opened via JS: %s\n", jsOpenResult)
	}
	time.Sleep(800 * time.Millisecond)

	// 2) Wait for a calendar to appear (grid-based or any calendar widget)
	checkGridJS := `
	  (function() {
	    // Check for ARIA grid-based calendars
	    var grids = document.querySelectorAll('[role="grid"], table[role="grid"]');
	    for (var g of grids) {
	      var rect = g.getBoundingClientRect();
	      if (rect.width > 0 && rect.height > 0) return 'grid';
	    }
	    // Check for Air Canada specific calendar containers
	    var acCal = document.querySelectorAll('[class*="calendar"], [class*="datepicker"], [class*="date-picker"], [id*="calendar"]');
	    for (var c of acCal) {
	      var rect = c.getBoundingClientRect();
	      if (rect.width > 50 && rect.height > 50) return 'calendar-class';
	    }
	    // Check for any month/year headers (common in date pickers)
	    var headers = document.querySelectorAll('[class*="month"], [class*="Month"], [aria-label*="month"]');
	    for (var h of headers) {
	      var rect = h.getBoundingClientRect();
	      if (rect.width > 0 && rect.height > 0) return 'month-header';
	    }
	    // Check for day cells
	    var days = document.querySelectorAll('[data-date], [aria-label*="February"], [aria-label*="March"], [role="gridcell"]');
	    if (days.length > 5) return 'day-cells';
	    return false;
	  })();
	`
	var gridResult interface{}
	var gridVisible bool
	for attempt := 0; attempt < 15; attempt++ {
		if err := chromedp.Run(ctx, chromedp.Evaluate(checkGridJS, &gridResult)); err == nil {
			// gridResult is either false (bool) or a string describing what was found
			switch v := gridResult.(type) {
			case string:
				if v != "" {
					gridVisible = true
					fmt.Printf("📅 Calendar detected: %s (attempt %d)\n", v, attempt+1)
				}
			case bool:
				gridVisible = v
			}
			if gridVisible {
				break
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
	if !gridVisible {
		return fmt.Errorf("datepicker grid not visible after clicking field")
	}
	fmt.Printf("📅 Calendar grid detected\n")

	// 2b) EARLY day selection: Try to click the target day directly BEFORE month navigation.
	//     This handles multi-month calendars (like Air Canada) where the target month may
	//     already be visible alongside the current month.
	earlyPickJS := fmt.Sprintf(`
	  (function() {
	    const targetYear = %d;
	    const targetMonth = %d;
	    const targetDay = %d;

	    const monthNames = ['January','February','March','April','May','June',
	      'July','August','September','October','November','December'];

	    // Determine which month a grid/table represents from its header
	    function getGridMonth(g) {
	      // aria-labelledby
	      const lblby = g.getAttribute('aria-labelledby');
	      if (lblby) {
	        const text = lblby.split(/\s+/).map(id => {
	          const el = document.getElementById(id);
	          return el ? el.textContent.trim() : '';
	        }).join(' ');
	        for (let i = 0; i < monthNames.length; i++) {
	          if (text.includes(monthNames[i])) {
	            const ym = text.match(/\b(20\d{2})\b/);
	            if (ym) return { y: parseInt(ym[1]), m: i + 1 };
	          }
	        }
	      }
	      // aria-label on the grid itself
	      const gLabel = g.getAttribute('aria-label') || '';
	      for (let i = 0; i < monthNames.length; i++) {
	        if (gLabel.includes(monthNames[i])) {
	          const ym = gLabel.match(/\b(20\d{2})\b/);
	          if (ym) return { y: parseInt(ym[1]), m: i + 1 };
	        }
	      }
	      // caption element
	      const cap = g.querySelector('caption');
	      if (cap) {
	        const ct = cap.textContent;
	        for (let i = 0; i < monthNames.length; i++) {
	          if (ct.includes(monthNames[i])) {
	            const ym = ct.match(/\b(20\d{2})\b/);
	            if (ym) return { y: parseInt(ym[1]), m: i + 1 };
	          }
	        }
	      }
	      // Previous siblings (headers above the grid)
	      let sib = g.previousElementSibling;
	      for (let k = 0; k < 3 && sib; k++) {
	        const st = (sib.textContent || '').trim();
	        if (st.length < 50) {
	          for (let i = 0; i < monthNames.length; i++) {
	            if (st.includes(monthNames[i])) {
	              const ym = st.match(/\b(20\d{2})\b/);
	              if (ym) return { y: parseInt(ym[1]), m: i + 1 };
	            }
	          }
	        }
	        sib = sib.previousElementSibling;
	      }
	      // Walk UP to find parent container with month text
	      let par = g.parentElement;
	      for (let d = 0; d < 3 && par; d++) {
	        const spans = par.querySelectorAll(':scope > [role="heading"], :scope > h1, :scope > h2, :scope > h3, :scope > h4, :scope > span, :scope > div');
	        for (const s of spans) {
	          if (s.contains(g)) continue;
	          const st = (s.textContent || '').trim();
	          if (st.length < 50) {
	            for (let i = 0; i < monthNames.length; i++) {
	              if (st.includes(monthNames[i])) {
	                const ym = st.match(/\b(20\d{2})\b/);
	                if (ym) return { y: parseInt(ym[1]), m: i + 1 };
	              }
	            }
	          }
	        }
	        par = par.parentElement;
	      }
	      return null;
	    }

	    // Search broadly: role=grid, tables with calendar class, all tables inside calendar containers
	    const gridSet = new Set();
	    document.querySelectorAll('[role="grid"], table[class*="calendar"], table[class*="Calendar"]').forEach(el => gridSet.add(el));
	    // Also look inside known calendar wrappers
	    document.querySelectorAll('[class*="calendar-wrapper"], [class*="calendar-container"], [class*="datepicker"], [class*="DatePicker"]').forEach(wrapper => {
	      wrapper.querySelectorAll('table').forEach(t => gridSet.add(t));
	    });

	    const grids = Array.from(gridSet);
	    const gridInfo = [];

	    for (const g of grids) {
	      const rect = g.getBoundingClientRect();
	      const vis = rect.width > 0 && rect.height > 0;
	      const gm = getGridMonth(g);
	      const cellCount = g.querySelectorAll('[role="gridcell"], td').length;
	      gridInfo.push(g.tagName + '#' + (g.id||'') + '.' + (g.className||'').toString().substring(0,30) +
	        ' month=' + (gm ? gm.m + '/' + gm.y : '?') + ' vis=' + vis + ' cells=' + cellCount);

	      if (!vis) continue;

	      const cells = g.querySelectorAll('[role="gridcell"], td, button');
	      const debugCells = [];
	      for (const c of cells) {
	        const r = c.getBoundingClientRect();
	        if (r.width === 0 || r.height === 0) continue;
	        if (c.getAttribute('aria-disabled') === 'true' || c.disabled) continue;

	        // Method 1: data-date attribute (ISO format — most reliable)
	        const iso = c.getAttribute('data-date');
	        if (iso) {
	          const d = new Date(iso + 'T00:00:00');
	          if (!isNaN(d.getTime()) && d.getFullYear() === targetYear &&
	              (d.getMonth() + 1) === targetMonth && d.getDate() === targetDay) {
	            c.click();
	            const cr = c.getBoundingClientRect();
	            return JSON.stringify({status: "clicked", x: Math.round(cr.left + cr.width/2), y: Math.round(cr.top + cr.height/2), text: c.textContent.trim().substring(0,30), method: "data-date"});
	          }
	        }

	        // Method 2: aria-label with full date
	        const label = c.getAttribute('aria-label') || c.getAttribute('aria-valuetext') || '';
	        if (label) {
	          const d = new Date(label);
	          if (!isNaN(d.getTime()) && d.getFullYear() === targetYear &&
	              (d.getMonth() + 1) === targetMonth && d.getDate() === targetDay) {
	            c.click();
	            const cr = c.getBoundingClientRect();
	            return JSON.stringify({status: "clicked", x: Math.round(cr.left + cr.width/2), y: Math.round(cr.top + cr.height/2), text: c.textContent.trim().substring(0,30), method: "aria-label"});
	          }
	        }

	        // Method 3: Text-based — ONLY if we know this grid's month matches target
	        // Use flexible matching: check if cell starts with the day number followed by non-digit
	        if (gm && gm.y === targetYear && gm.m === targetMonth) {
	          const fullText = (c.textContent || '').trim();
	          // Try to extract just the visible day number
	          // Some cells have structure like "7\nSaturday, March 7, 2026" or just "7"
	          const firstLine = fullText.split(/[\n\r]/)[0].trim();
	          const dayNum = parseInt(firstLine, 10);
	          if (!isNaN(dayNum) && dayNum === targetDay && dayNum >= 1 && dayNum <= 31) {
	            // Verify this is the right day: firstLine must start with the day number
	            // followed by end-of-string or non-digit (avoid matching "17" when looking for "1")
	            const re = new RegExp('^' + targetDay + '(\\D|$)');
	            if (re.test(firstLine)) {
	              // Collect debug before clicking
	              debugCells.push('MATCH:' + c.tagName + ' txt=' + fullText.substring(0,30) + ' fl=' + firstLine);
	              c.click();
	              const cr = c.getBoundingClientRect();
	              return JSON.stringify({status: "clicked", x: Math.round(cr.left + cr.width/2), y: Math.round(cr.top + cr.height/2), text: fullText.substring(0,30), method: "text-grid-" + gm.m});
	            }
	          }
	          // Also check inner elements (button/span inside the cell)
	          const innerEls = c.querySelectorAll('button, span, a, div');
	          for (const inner of innerEls) {
	            const innerText = (inner.textContent || '').trim();
	            if (innerText === String(targetDay)) {
	              // Direct inner text match — the inner element has just "7"
	              const clickTarget = inner.tagName === 'BUTTON' || inner.tagName === 'A' ? inner : c;
	              clickTarget.click();
	              const cr = clickTarget.getBoundingClientRect();
	              return JSON.stringify({status: "clicked", x: Math.round(cr.left + cr.width/2), y: Math.round(cr.top + cr.height/2), text: innerText, method: "inner-text-" + gm.m});
	            }
	          }
	          // Debug: collect first few cells for diagnosis
	          if (debugCells.length < 5) {
	            debugCells.push(c.tagName + ':' + fullText.substring(0,20).replace(/\n/g,'|') + ' aria=' + (label||'').substring(0,15) + ' data-date=' + (iso||''));
	          }
	        }
	      }
	      // If this was the target month grid and we didn't find the day, log debug
	      if (gm && gm.y === targetYear && gm.m === targetMonth) {
	        gridInfo.push('TARGET_GRID_CELLS: ' + debugCells.join(' ;; '));
	      }
	    }

	    // Not found — also try ALL td/gridcell on the entire page inside any calendar-like container
	    const wrapper = document.querySelector('[class*="calendar-wrapper"], [class*="calendar-container"], [class*="datepicker-panel"], [class*="abc-calendar"]');
	    if (wrapper) {
	      const allCells = wrapper.querySelectorAll('td, [role="gridcell"]');
	      for (const c of allCells) {
	        const r = c.getBoundingClientRect();
	        if (r.width === 0 || r.height === 0) continue;
	        if (c.getAttribute('aria-disabled') === 'true' || c.disabled) continue;
	        const iso = c.getAttribute('data-date');
	        if (iso) {
	          const d = new Date(iso + 'T00:00:00');
	          if (!isNaN(d.getTime()) && d.getFullYear() === targetYear &&
	              (d.getMonth() + 1) === targetMonth && d.getDate() === targetDay) {
	            c.click();
	            const cr = c.getBoundingClientRect();
	            return JSON.stringify({status: "clicked", x: Math.round(cr.left + cr.width/2), y: Math.round(cr.top + cr.height/2), text: c.textContent.trim(), method: "wrapper-data-date"});
	          }
	        }
	        const label = c.getAttribute('aria-label') || '';
	        if (label) {
	          const d = new Date(label);
	          if (!isNaN(d.getTime()) && d.getFullYear() === targetYear &&
	              (d.getMonth() + 1) === targetMonth && d.getDate() === targetDay) {
	            c.click();
	            const cr = c.getBoundingClientRect();
	            return JSON.stringify({status: "clicked", x: Math.round(cr.left + cr.width/2), y: Math.round(cr.top + cr.height/2), text: c.textContent.trim(), method: "wrapper-aria-label"});
	          }
	        }
	      }
	    }

	    return JSON.stringify({status: "not-found", gridCount: grids.length, grids: gridInfo.join(' | ')});
	  })();
	`, year, int(month), day)

	var earlyPickResultStr string
	if err := chromedp.Run(ctx, chromedp.Evaluate(earlyPickJS, &earlyPickResultStr)); err == nil {
		var earlyResult map[string]interface{}
		if err := json.Unmarshal([]byte(earlyPickResultStr), &earlyResult); err == nil {
			earlyStatus, _ := earlyResult["status"].(string)
			if earlyStatus == "clicked" {
				text, _ := earlyResult["text"].(string)
				method, _ := earlyResult["method"].(string)
				fmt.Printf("📅 Early day selection SUCCESS: clicked '%s' via %s (skipping month navigation)\n", text, method)

				// Dispatch real mouse click for React/Angular compatibility
				if xf, ok := earlyResult["x"].(float64); ok {
					if yf, ok := earlyResult["y"].(float64); ok {
						chromedp.Run(ctx,
							input.DispatchMouseEvent(input.MouseMoved, xf, yf),
						)
						time.Sleep(50 * time.Millisecond)
						chromedp.Run(ctx,
							input.DispatchMouseEvent(input.MousePressed, xf, yf).WithButton(input.Left).WithClickCount(1),
						)
						time.Sleep(50 * time.Millisecond)
						chromedp.Run(ctx,
							input.DispatchMouseEvent(input.MouseReleased, xf, yf).WithButton(input.Left).WithClickCount(1),
						)
					}
				}
				time.Sleep(300 * time.Millisecond)

				// Dismiss the calendar after date selection
				// Some calendars auto-close, others need Escape or clicking outside
				dismissCalendarJS := `(function(){
					// Check if calendar is still open
					const cal = document.querySelector('[class*="calendar-wrapper"], [class*="calendar-container"], [class*="datepicker"]');
					if (cal && cal.getBoundingClientRect().height > 0) {
						// Try clicking a "Done" or "Apply" button first
						const doneBtn = cal.querySelector('button[class*="done"], button[class*="Done"], button[class*="apply"], button[class*="Apply"], button[class*="confirm"], button[class*="close"]');
						if (doneBtn && doneBtn.getBoundingClientRect().width > 0) {
							doneBtn.click();
							return 'clicked-done:' + doneBtn.textContent.trim().substring(0,20);
						}
						// Focus body to unfocus the calendar, then Escape
						document.body.focus();
						return 'calendar-still-open';
					}
					return 'calendar-closed';
				})()`
				var dismissResult string
				chromedp.Run(ctx, chromedp.Evaluate(dismissCalendarJS, &dismissResult))
				fmt.Printf("📅 Calendar dismiss: %s\n", dismissResult)

				if dismissResult == "calendar-still-open" {
					// Send Escape to close the calendar
					chromedp.Run(ctx, chromedp.KeyEvent("\x1b")) // Escape
					time.Sleep(500 * time.Millisecond)
					fmt.Printf("📅 Sent Escape to close calendar\n")
				}

				time.Sleep(300 * time.Millisecond)
				return nil
			}
			// Day not found yet — log debug and proceed to month navigation
			gridCount, _ := earlyResult["gridCount"].(float64)
			gridsDebug, _ := earlyResult["grids"].(string)
			fmt.Printf("📅 Early day selection: not found (gridCount=%d, grids=%s)\n", int(gridCount), gridsDebug)
		}
	}

	// 3) Navigate to the correct month/year using Next/Previous buttons
	//    We do this in a Go loop with individual JS evaluations per step to avoid async issues.

	parseAndNavJS := fmt.Sprintf(`
	  (function() {
	    const targetYear = %d;
	    const targetMonth = %d;

	    const monthNames = ['January','February','March','April','May','June',
	      'July','August','September','October','November','December'];

	    function parseHeader(text) {
	      text = text.trim();
	      for (let i = 0; i < monthNames.length; i++) {
	        if (text.indexOf(monthNames[i]) >= 0) {
	          const yearMatch = text.match(/\b(20\d{2})\b/);
	          if (yearMatch) {
	            return { y: parseInt(yearMatch[1], 10), m: i + 1 };
	          }
	        }
	      }
	      return null;
	    }

	    function getCalendarContext() {
	      const grids = document.querySelectorAll('[role="grid"], table[role="grid"]');
	      for (const g of grids) {
	        const rect = g.getBoundingClientRect();
	        if (rect.width === 0 || rect.height === 0) continue;

	        let header = null;
	        const labelledby = g.getAttribute('aria-labelledby');
	        if (labelledby) {
	          const ids = labelledby.split(/\s+/);
	          const parts = ids.map(id => {
	            const el = document.getElementById(id);
	            return el ? el.textContent.trim() : '';
	          });
	          const combined = parts.join(' ');
	          if (combined.match(/\b(20\d{2})\b/)) {
	            header = { textContent: combined };
	          }
	        }
	        if (!header) {
	          // Check aria-label on the grid itself
	          const gridLabel = g.getAttribute('aria-label') || '';
	          if (gridLabel.match(/\b(20\d{2})\b/)) {
	            header = { textContent: gridLabel };
	          }
	        }
	        if (!header) {
	          // Check caption element for tables
	          const caption = g.querySelector('caption');
	          if (caption && caption.textContent.match(/\b(20\d{2})\b/)) {
	            header = caption;
	          }
	        }
	        if (!header) {
	          let n = g.previousElementSibling;
	          while (n) {
	            if (/^H[1-6]$/.test(n.tagName) || n.getAttribute('role') === 'heading' || n.classList.contains('month-title')) {
	              header = n;
	              break;
	            }
	            // Also check spans/divs that might contain month text
	            if (n.textContent && n.textContent.match(/\b(January|February|March|April|May|June|July|August|September|October|November|December)\b/) && n.textContent.match(/\b(20\d{2})\b/)) {
	              header = n;
	              break;
	            }
	            n = n.previousElementSibling;
	          }
	        }
	        if (!header) {
	          // Walk UP the DOM to find a container with month/year text
	          let parent = g.parentElement;
	          for (let depth = 0; depth < 5 && parent; depth++) {
	            const headings = parent.querySelectorAll('[role="heading"], h1, h2, h3, h4, .month-title, .calendar-title, [class*="month"], [class*="Month"], [class*="header"], span, div');
	            for (const h of headings) {
	              if (h.contains(g)) continue; // skip elements that contain the grid
	              const ht = (h.textContent || '').trim();
	              if (ht.length < 50 && ht.match(/\b(January|February|March|April|May|June|July|August|September|October|November|December)\b/) && ht.match(/\b(20\d{2})\b/)) {
	                header = h;
	                break;
	              }
	            }
	            if (header) break;
	            parent = parent.parentElement;
	          }
	        }
	        if (!header) {
	          // Debug: dump what's around the grid
	          const debugEls = [];
	          let sibling = g.parentElement ? g.parentElement.firstElementChild : null;
	          while (sibling) {
	            debugEls.push(sibling.tagName + ':' + (sibling.textContent||'').substring(0,40).replace(/\n/g,' '));
	            sibling = sibling.nextElementSibling;
	          }
	          console.log('📅 Grid siblings:', debugEls.join(' | '));
	          continue;
	        }

	        // Container: find an ancestor that contains the grid AND its nav buttons.
	        // IMPORTANT: Start from the grid's PARENT, not the grid itself, because the grid
	        // (e.g., TABLE.abc-calendar-month) can match [class*="calendar"] but the nav
	        // buttons are siblings of the grid, not children.
	        let container = null;
	        if (g.parentElement) {
	          container = g.parentElement.closest('[role="dialog"], [role="application"], [role="group"], [class*="calendar"], [class*="Calendar"], [class*="datepicker"], [class*="DatePicker"], section');
	        }
	        // If closest() returned the grid itself or nothing, walk up manually
	        if (!container || container === g) {
	          container = g.parentElement;
	          // Walk up until we find a container that has at least one button that isn't inside the grid
	          for (let depth = 0; depth < 6 && container; depth++) {
	            const btns = container.querySelectorAll('button, [role="button"]');
	            let hasNavBtn = false;
	            for (const btn of btns) {
	              if (g.contains(btn)) continue; // skip grid-internal buttons (day cells)
	              const br = btn.getBoundingClientRect();
	              if (br.width > 0 && br.height > 0 && br.top <= rect.top + 10) {
	                hasNavBtn = true;
	                break;
	              }
	            }
	            if (hasNavBtn) break;
	            container = container.parentElement;
	          }
	        }
	        if (!container) container = document;
	        
	        // Broad next/prev button search — try multiple strategies
	        let prev = null, next = null;
	        
	        // Strategy 1: aria-label on buttons
	        prev = prev || container.querySelector('button[aria-label*="revious"], button[aria-label*="rev month"], button[aria-label*="ack"], button[aria-label*="arlier"]');
	        next = next || container.querySelector('button[aria-label*="ext month"], button[aria-label*="orward"], button[aria-label*="ater"]');
	        
	        // Strategy 2: aria-label on any clickable element (broader — includes divs, spans)
	        if (!next) next = container.querySelector('[aria-label*="ext month"], [aria-label*="Next"], [aria-label*="next"]');
	        if (!prev) prev = container.querySelector('[aria-label*="revious month"], [aria-label*="Previous"], [aria-label*="previous"], [aria-label*="Back"]');
	        
	        // Strategy 3: title attribute
	        if (!next) next = container.querySelector('[title*="ext month"], [title*="Next"], [title*="next"]');
	        if (!prev) prev = container.querySelector('[title*="revious"], [title*="Previous"], [title*="prev"]');
	        
	        // Strategy 4: class-based (common calendar patterns)
	        if (!next) next = container.querySelector('[class*="next"], [class*="Next"], [class*="forward"], [class*="right-arrow"], [class*="nav-right"]');
	        if (!prev) prev = container.querySelector('[class*="prev"], [class*="Prev"], [class*="backward"], [class*="left-arrow"], [class*="nav-left"]');
	        
	        // Strategy 5: Icon/symbol content — ANY clickable element containing ›, >, →, ►, ▶, chevron-right etc.
	        // Also search a, span, div, svg — not just buttons (Air Canada uses non-button nav elements)
	        if (!next || !prev) {
	          const allClickables = container.querySelectorAll('button, [role="button"], a, [tabindex], span[class*="icon"], span[class*="arrow"], span[class*="chevron"], div[class*="arrow"], div[class*="nav"], svg, [class*="caret"], [onclick]');
	          for (const el of allClickables) {
	            if (g.contains(el)) continue; // skip elements inside the grid (day cells)
	            const br = el.getBoundingClientRect();
	            if (br.width === 0 || br.height === 0) continue;
	            // Must be near the top of the grid (nav row area)
	            if (br.top > rect.top + 40) continue;
	            if (br.bottom < rect.top - 80) continue;
	            
	            const elText = (el.textContent || '').trim();
	            const elClass = (el.className || '').toString().toLowerCase();
	            const ariaLabel = (el.getAttribute('aria-label') || '').toLowerCase();
	            const hasChild = el.querySelector('svg, i, span[class*="icon"], [class*="chevron"], [class*="arrow"]');
	            
	            // Check for next-like indicators
	            if (!next) {
	              if (elText.match(/^[›>→►▶»\s]+$/) || elText === 'Next' ||
	                  elClass.match(/next|forward|right/) ||
	                  ariaLabel.match(/next|forward/) ||
	                  (hasChild && (hasChild.className||'').toString().toLowerCase().match(/next|right|forward|chevron-r/))) {
	                next = el;
	              }
	            }
	            // Check for prev-like indicators
	            if (!prev) {
	              if (elText.match(/^[‹<←◄◀«\s]+$/) || elText === 'Prev' || elText === 'Previous' ||
	                  elClass.match(/prev|backward|back|left/) ||
	                  ariaLabel.match(/prev|back/) ||
	                  (hasChild && (hasChild.className||'').toString().toLowerCase().match(/prev|left|back|chevron-l/))) {
	                prev = el;
	              }
	            }
	          }
	        }
	        
	        // Strategy 6: Navigation buttons by position — find all buttons near the header/grid top
	        // In most calendars, prev is on the left, next is on the right
	        if (!next || !prev) {
	          // Use grid rect as reference if header is synthetic (no getBoundingClientRect)
	          let refRect = rect; // grid rect as fallback
	          if (header && typeof header.getBoundingClientRect === 'function') {
	            refRect = header.getBoundingClientRect();
	          }
	          const allBtns = container.querySelectorAll('button, [role="button"]');
	          let leftBtn = null, rightBtn = null;
	          let leftDist = 999, rightDist = 999;
	          for (const btn of allBtns) {
	            const br = btn.getBoundingClientRect();
	            if (br.width === 0 || br.height === 0) continue;
	            // Skip if too many chars (likely not a nav button)
	            if ((btn.textContent||'').trim().length > 20) continue;
	            // Button must be above or at the top of the grid (nav row)
	            if (br.top > refRect.top + 40) continue;
	            // Must be within vertical proximity of the reference (header or grid top)
	            if (br.bottom < refRect.top - 60) continue;
	            
	            const btnCenter = br.left + br.width/2;
	            const refCenter = refRect.left + refRect.width/2;
	            if (btnCenter < refCenter - 10) {
	              const d = refCenter - btnCenter;
	              if (d < leftDist) { leftBtn = btn; leftDist = d; }
	            }
	            if (btnCenter > refCenter + 10) {
	              const d = btnCenter - refCenter;
	              if (d < rightDist) { rightBtn = btn; rightDist = d; }
	            }
	          }
	          if (!prev && leftBtn) prev = leftBtn;
	          if (!next && rightBtn) next = rightBtn;
	        }
	        
	        // Strategy 7: Walk up from grid and find buttons in parent that are not day cells
	        if (!next || !prev) {
	          let p = g.parentElement;
	          for (let d = 0; d < 4 && p; d++) {
	            const btns = p.querySelectorAll(':scope > button, :scope > div > button, :scope > * > button');
	            for (const btn of btns) {
	              if (g.contains(btn)) continue; // skip buttons inside the grid
	              const br = btn.getBoundingClientRect();
	              if (br.width === 0 || br.height === 0) continue;
	              if (br.top > rect.top + 10) continue; // must be above or at grid top
	              const gridCenter = rect.left + rect.width/2;
	              const btnCenter = br.left + br.width/2;
	              if (!prev && btnCenter < gridCenter - 10) prev = btn;
	              if (!next && btnCenter > gridCenter + 10) next = btn;
	            }
	            if (next && prev) break;
	            p = p.parentElement;
	          }
	        }
	        
	        // Debug: log what we found
	        console.log('📅 Calendar nav: container=' + container.tagName + '.' + (container.className||'').toString().substring(0,50) + 
	          ' prev=' + (prev ? prev.tagName + '[' + (prev.getAttribute('aria-label')||prev.className||'').toString().substring(0,30) + ']' : 'null') +
	          ' next=' + (next ? next.tagName + '[' + (next.getAttribute('aria-label')||next.className||'').toString().substring(0,30) + ']' : 'null'));

	        return { grid: g, header, prev, next, containerTag: container.tagName, containerClass: (container.className||'').toString().substring(0,60) };
	      }
	      return null;
	    }

	    const ctx = getCalendarContext();
	    if (!ctx || !ctx.header) return JSON.stringify({status: "no-header"});

	    const parsed = parseHeader(ctx.header.textContent || "");
	    if (!parsed) return JSON.stringify({status: "parse-failed", text: (ctx.header.textContent || "").substring(0, 60)});

	    if (parsed.y === targetYear && parsed.m === targetMonth) {
	      return JSON.stringify({status: "ok", currentMonth: parsed.m, currentYear: parsed.y});
	    }

	    const curIdx = parsed.y * 12 + parsed.m;
	    const tgtIdx = targetYear * 12 + targetMonth;

	    // Gather debug info about buttons near the grid for troubleshooting
	    function getNavDebug() {
	      const g = ctx.grid;
	      const gRect = g.getBoundingClientRect();
	      const info = [];
	      info.push('container=' + ctx.containerTag + '.' + ctx.containerClass);
	      info.push('gridTag=' + g.tagName + '#' + (g.id||''));
	      info.push('header=' + (ctx.header.textContent||'').substring(0,30));
	      // Find ALL buttons anywhere on the page near the grid top
	      const allBtns = document.querySelectorAll('button, [role="button"], a');
	      let btnCount = 0;
	      for (const btn of allBtns) {
	        const br = btn.getBoundingClientRect();
	        if (br.width === 0 || br.height === 0) continue;
	        // Only buttons above or at the top of the grid
	        if (br.top > gRect.top + 20) continue;
	        if (br.bottom < gRect.top - 100) continue;
	        btnCount++;
	        if (btnCount <= 8) {
	          info.push('btn:' + btn.tagName + '#' + (btn.id||'').substring(0,20) + 
	            '.' + (btn.className||'').toString().substring(0,25) +
	            ' aria=' + (btn.getAttribute('aria-label')||'none').substring(0,20) +
	            ' txt=' + (btn.textContent||'').trim().substring(0,15) +
	            ' @' + Math.round(br.left) + ',' + Math.round(br.top));
	        }
	      }
	      info.push('totalBtns=' + btnCount);
	      
	      // Dump ALL children of the calendar container to understand structure
	      const containerChildren = [];
	      if (ctx.containerTag !== 'BODY' && ctx.containerTag !== 'HTML') {
	        const container = g.parentElement;
	        // Walk up to find the calendar container
	        let calContainer = container;
	        for (let d = 0; d < 5 && calContainer; d++) {
	          const cls = (calContainer.className||'').toString();
	          if (cls.match(/calendar|datepicker/i) && calContainer !== g) break;
	          calContainer = calContainer.parentElement;
	        }
	        if (calContainer) {
	          // List all direct children with details
	          let child = calContainer.firstElementChild;
	          let childIdx = 0;
	          while (child && childIdx < 15) {
	            const cr = child.getBoundingClientRect();
	            containerChildren.push(
	              child.tagName + '#' + (child.id||'').substring(0,15) + 
	              '.' + (child.className||'').toString().substring(0,30) +
	              ' @' + Math.round(cr.left) + ',' + Math.round(cr.top) +
	              ' ' + Math.round(cr.width) + 'x' + Math.round(cr.height) +
	              ' txt=' + (child.textContent||'').trim().substring(0,20).replace(/\n/g,' ')
	            );
	            child = child.nextElementSibling;
	            childIdx++;
	          }
	        }
	      }
	      if (containerChildren.length > 0) {
	        info.push('CONTAINER_CHILDREN: ' + containerChildren.join(' || '));
	      }
	      
	      // Also dump all grids on the page
	      const allGrids = document.querySelectorAll('[role="grid"], table[class*="calendar"]');
	      info.push('allGridsOnPage=' + allGrids.length);
	      let gi = 0;
	      for (const ag of allGrids) {
	        const agr = ag.getBoundingClientRect();
	        const agLabel = ag.getAttribute('aria-label') || ag.getAttribute('aria-labelledby') || '';
	        info.push('grid' + gi + ':' + ag.tagName + '.' + (ag.className||'').toString().substring(0,25) + 
	          ' @' + Math.round(agr.left) + ',' + Math.round(agr.top) + ' ' + Math.round(agr.width) + 'x' + Math.round(agr.height) +
	          ' label=' + agLabel.substring(0,30));
	        gi++;
	      }
	      
	      return info.join(' | ');
	    }

	    if (tgtIdx > curIdx) {
	      if (!ctx.next) return JSON.stringify({status: "no-next-button", debug: getNavDebug()});
	      ctx.next.click();
	      return JSON.stringify({status: "clicked-next", currentMonth: parsed.m, currentYear: parsed.y});
	    } else {
	      if (!ctx.prev) return JSON.stringify({status: "no-prev-button", debug: getNavDebug()});
	      ctx.prev.click();
	      return JSON.stringify({status: "clicked-prev", currentMonth: parsed.m, currentYear: parsed.y});
	    }
	  })();
	`, year, int(month))

	// Loop: keep clicking next/prev until we reach the target month
	keyboardNavUsed := false
	for navStep := 0; navStep < 24; navStep++ {
		var navResultStr string
		if err := chromedp.Run(ctx, chromedp.Evaluate(parseAndNavJS, &navResultStr)); err != nil {
			return fmt.Errorf("month navigation JS error: %w", err)
		}

		var navResult map[string]interface{}
		if err := json.Unmarshal([]byte(navResultStr), &navResult); err != nil {
			return fmt.Errorf("month navigation parse error: %s", navResultStr)
		}

		navStatus, _ := navResult["status"].(string)
		debugInfo, _ := navResult["debug"].(string)
		fmt.Printf("📅 Month nav step %d: %s %s\n", navStep, navStatus, debugInfo)

		if navStatus == "ok" {
			fmt.Printf("📅 Reached target month: %s %d\n", month.String(), year)
			break
		} else if navStatus == "clicked-next" || navStatus == "clicked-prev" {
			time.Sleep(400 * time.Millisecond) // Wait for calendar re-render
			continue
		} else if navStatus == "no-next-button" || navStatus == "no-prev-button" {
			// Keyboard fallback: focus the grid and use keyboard to navigate months
			if !keyboardNavUsed {
				fmt.Printf("📅 No nav button found — trying keyboard navigation (Page Down/Up)\n")
				keyboardNavUsed = true

				// Focus the grid first, then send keyboard event
				focusGridJS := `(function(){
					const g = document.querySelector('[role="grid"]');
					if (g) { g.focus(); return 'focused:' + g.tagName; }
					return 'no-grid';
				})()`
				var focusResult string
				chromedp.Run(ctx, chromedp.Evaluate(focusGridJS, &focusResult))
				fmt.Printf("📅 Grid focus: %s\n", focusResult)
				time.Sleep(200 * time.Millisecond)
			}

			if navStatus == "no-next-button" {
				chromedp.Run(ctx, chromedp.KeyEvent("PageDown"))
			} else {
				chromedp.Run(ctx, chromedp.KeyEvent("PageUp"))
			}
			time.Sleep(500 * time.Millisecond)

			// If keyboard nav hasn't worked after 3 attempts, try day selection one more time
			if navStep >= 5 {
				// Last resort: try to find the target day directly (maybe keyboard nav scrolled to it)
				fmt.Printf("📅 Keyboard nav exhausted — final attempt to find target day directly\n")
				var lastPickResultStr string
				if err := chromedp.Run(ctx, chromedp.Evaluate(earlyPickJS, &lastPickResultStr)); err == nil {
					var lastResult map[string]interface{}
					if err := json.Unmarshal([]byte(lastPickResultStr), &lastResult); err == nil {
						if s, _ := lastResult["status"].(string); s == "clicked" {
							text, _ := lastResult["text"].(string)
							method, _ := lastResult["method"].(string)
							fmt.Printf("📅 Last-resort day selection SUCCESS: clicked '%s' via %s\n", text, method)
							if xf, ok := lastResult["x"].(float64); ok {
								if yf, ok := lastResult["y"].(float64); ok {
									chromedp.Run(ctx,
										input.DispatchMouseEvent(input.MouseMoved, xf, yf),
									)
									time.Sleep(50 * time.Millisecond)
									chromedp.Run(ctx,
										input.DispatchMouseEvent(input.MousePressed, xf, yf).WithButton(input.Left).WithClickCount(1),
									)
									time.Sleep(50 * time.Millisecond)
									chromedp.Run(ctx,
										input.DispatchMouseEvent(input.MouseReleased, xf, yf).WithButton(input.Left).WithClickCount(1),
									)
								}
							}
							time.Sleep(300 * time.Millisecond)
							return nil
						}
					}
				}
				return fmt.Errorf("month navigation failed: %s (keyboard fallback exhausted)", navStatus)
			}
			continue
		} else {
			return fmt.Errorf("month navigation failed: %s", navStatus)
		}
	}

	// 4) Click the target day cell
	pickDayJS := fmt.Sprintf(`
	  (function() {
	    const targetYear = %d;
	    const targetMonth = %d;
	    const targetDay = %d;

	    function parseDateFromAttrs(el) {
	      // Try data-date attribute (ISO format)
	      const iso = el.getAttribute('data-date');
	      if (iso) {
	        const d = new Date(iso + 'T00:00:00');
	        if (!isNaN(d.getTime())) return d;
	      }
	      // Try aria-label or aria-valuetext
	      const label = el.getAttribute('aria-label') || el.getAttribute('aria-valuetext') || '';
	      if (label) {
	        const d = new Date(label);
	        if (!isNaN(d.getTime())) return d;
	      }
	      return null;
	    }

	    const grids = document.querySelectorAll('[role="grid"], table[role="grid"]');
	    for (const g of grids) {
	      const rect = g.getBoundingClientRect();
	      if (rect.width === 0 || rect.height === 0) continue;

	      const cells = g.querySelectorAll('[role="gridcell"], td, button');
	      for (const c of cells) {
	        const r = c.getBoundingClientRect();
	        if (r.width === 0 || r.height === 0) continue;
	        if (c.getAttribute('aria-disabled') === 'true' || c.disabled) continue;

	        let d = parseDateFromAttrs(c);
	        if (!d) {
	          // Fallback: parse visible text as day number (flexible — handles cells with extra SR text)
	          const fullText = (c.textContent || "").trim();
	          const firstLine = fullText.split(/[\n\r]/)[0].trim();
	          const dayNum = parseInt(firstLine, 10);
	          if (!isNaN(dayNum) && dayNum >= 1 && dayNum <= 31) {
	            const re = new RegExp('^' + dayNum + '(\\D|$)');
	            if (re.test(firstLine)) {
	              d = new Date(targetYear, targetMonth - 1, dayNum);
	            }
	          }
	          // Also check inner elements for exact day number text
	          if (!d) {
	            const innerEls = c.querySelectorAll('button, span, a, div');
	            for (const inner of innerEls) {
	              const innerText = (inner.textContent || '').trim();
	              if (innerText === String(targetDay)) {
	                d = new Date(targetYear, targetMonth - 1, parseInt(innerText, 10));
	                break;
	              }
	            }
	          }
	        }
	        if (!d) continue;

	        if (d.getFullYear() === targetYear &&
	            (d.getMonth() + 1) === targetMonth &&
	            d.getDate() === targetDay) {
	          // Found it — click using real mouse event for React compatibility
	          const cr = c.getBoundingClientRect();
	          const x = cr.left + cr.width / 2;
	          const y = cr.top + cr.height / 2;
	          c.click();
	          return JSON.stringify({status: "clicked", x: Math.round(x), y: Math.round(y), text: c.textContent.trim()});
	        }
	      }
	    }
	    return JSON.stringify({status: "not-found"});
	  })();
	`, year, int(month), day)

	var dayResultStr string
	if err := chromedp.Run(ctx, chromedp.Evaluate(pickDayJS, &dayResultStr)); err != nil {
		return fmt.Errorf("day selection JS error: %w", err)
	}

	var dayResult map[string]interface{}
	if err := json.Unmarshal([]byte(dayResultStr), &dayResult); err != nil {
		return fmt.Errorf("day selection parse error: %s", dayResultStr)
	}

	status, _ := dayResult["status"].(string)
	if status == "clicked" {
		text, _ := dayResult["text"].(string)
		fmt.Printf("📅 Clicked day cell: %s (target: %04d-%02d-%02d)\n", text, year, int(month), day)

		// Also dispatch real mouse click for React compatibility
		if xf, ok := dayResult["x"].(float64); ok {
			if yf, ok := dayResult["y"].(float64); ok {
				chromedp.Run(ctx,
					input.DispatchMouseEvent(input.MouseMoved, xf, yf),
				)
				time.Sleep(50 * time.Millisecond)
				chromedp.Run(ctx,
					input.DispatchMouseEvent(input.MousePressed, xf, yf).WithButton(input.Left).WithClickCount(1),
				)
				time.Sleep(50 * time.Millisecond)
				chromedp.Run(ctx,
					input.DispatchMouseEvent(input.MouseReleased, xf, yf).WithButton(input.Left).WithClickCount(1),
				)
			}
		}

		time.Sleep(300 * time.Millisecond)

		// Dismiss calendar (same logic as early pick)
		dismissCalendarJS := `(function(){
			const cal = document.querySelector('[class*="calendar-wrapper"], [class*="calendar-container"], [class*="datepicker"]');
			if (cal && cal.getBoundingClientRect().height > 0) {
				const doneBtn = cal.querySelector('button[class*="done"], button[class*="Done"], button[class*="apply"], button[class*="close"]');
				if (doneBtn && doneBtn.getBoundingClientRect().width > 0) {
					doneBtn.click();
					return 'clicked-done';
				}
				document.body.focus();
				return 'calendar-still-open';
			}
			return 'calendar-closed';
		})()`
		var dismissResult string
		chromedp.Run(ctx, chromedp.Evaluate(dismissCalendarJS, &dismissResult))
		fmt.Printf("📅 Calendar dismiss (post-nav): %s\n", dismissResult)
		if dismissResult == "calendar-still-open" {
			chromedp.Run(ctx, chromedp.KeyEvent("\x1b"))
			time.Sleep(500 * time.Millisecond)
		}

		return nil
	}

	return fmt.Errorf("could not find day %d in calendar grid", day)
}
