package importer

import (
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
)

// ─── Stage 4: Semantic Analyser ────────────────────────────────
//
// Goal: Convert framework-specific AST constructs into a
// framework-agnostic semantic model. This is the layer that
// enables multi-framework support — only the mapping needs to
// change for each framework.
//
// Input:  ASTCache + FileIndex
// Output: SemanticModel

// AnalyzeSemantics converts AST results into a semantic model.
func AnalyzeSemantics(cache *ASTCache, index *FileIndex) (*SemanticModel, []string) {
	var warnings []string
	model := &SemanticModel{
		Config: SemanticConfig{
			BaseURL:         index.BaseURL,
			TestIdAttribute: index.TestIdAttribute,
		},
	}

	// Process each spec file's AST
	for relPath, ast := range cache.Files {
		// Only build suites from spec files
		isSpec := false
		for _, sf := range index.SpecFiles {
			if sf.RelPath == relPath {
				isSpec = true
				break
			}
		}
		if !isSpec {
			continue
		}

		// Merge per-file config
		if ast.TestUseConfig.BaseURL != "" && model.Config.BaseURL == "" {
			model.Config.BaseURL = ast.TestUseConfig.BaseURL
		}
		if len(ast.TestUseConfig.ExtraHTTPHeaders) > 0 {
			if model.Config.ExtraHTTPHeaders == nil {
				model.Config.ExtraHTTPHeaders = make(map[string]string)
			}
			for k, v := range ast.TestUseConfig.ExtraHTTPHeaders {
				model.Config.ExtraHTTPHeaders[k] = v
			}
		}
		if ast.TestUseConfig.StorageState != "" {
			model.Config.StorageState = ast.TestUseConfig.StorageState
		}

		// Convert suites
		for _, astSuite := range ast.Suites {
			suite := analysePlaywrightSuite(astSuite, ast, relPath)
			model.Suites = append(model.Suites, suite)
		}

		// Collect env references
		for _, ref := range ast.EnvRefs {
			model.EnvRefs = append(model.EnvRefs, EnvReference{
				Name:       ref.Name,
				Expression: ref.Expression,
				SourceFile: relPath,
			})
		}

		// Collect template variables
		for _, tv := range ast.TemplateVars {
			model.TemplateVars = append(model.TemplateVars, TemplateVarRef{
				Name:       tv.Name,
				Expression: tv.Expression,
				SourceFile: relPath,
			})
		}

		// Collect dynamic patterns
		for _, dp := range ast.DynamicPatterns {
			model.DynamicPatterns = append(model.DynamicPatterns, models.DynamicPattern{
				Type:       dp.Type,
				Expression: dp.Expression,
				Strategy:   "generate",
			})
		}

		// Collect unresolved expressions
		for _, u := range ast.UnresolvedExpressions {
			if !isCommonFalsePositive(u.Expression) {
				model.UnresolvedExprs = append(model.UnresolvedExprs, models.UnresolvedExpr{
					Expression: u.Expression,
					Context:    u.Context,
					SourceFile: relPath,
				})
			}
		}
	}

	return model, warnings
}

// analysePlaywrightSuite converts a Playwright AST suite to semantic form.
func analysePlaywrightSuite(astSuite parser.ASTSuite, ast *parser.ASTParseResult, relPath string) SemanticSuite {
	suite := SemanticSuite{
		Name:       astSuite.Name,
		SourceFile: relPath,
		BaseURL:    ast.TestUseConfig.BaseURL,
	}

	// Convert afterEach
	for _, step := range astSuite.AfterEach {
		sem := classifyStep(step, relPath, "afterEach")
		suite.AfterEach = append(suite.AfterEach, sem)
	}

	// Convert tests
	for _, astTest := range astSuite.Tests {
		test := SemanticTest{
			Name:       astTest.Name,
			SourceFile: relPath,
		}
		// Carry test.each metadata so the workflow builder and UI can annotate
		// the imported scenario with "first dataset row only" context.
		if astTest.TestEach != nil {
			test.DataDriven = &SemanticTestDataDriven{
				RowCount: astTest.TestEach.RowCount,
				FirstRow: astTest.TestEach.FirstRow,
				Injected: astTest.TestEach.Injected,
			}
		}
		for _, step := range astTest.Steps {
			sem := classifyStep(step, relPath, "spec")
			test.Steps = append(test.Steps, sem)
		}
		suite.Tests = append(suite.Tests, test)
	}

	return suite
}

// classifyStep maps a framework-specific AST step to a semantic node.
// This is the core mapping function — extend for Cypress, Selenium, etc.
func classifyStep(s parser.ASTStep, sourceFile string, context string) SemanticStep {
	sem := SemanticStep{
		Action:            s.Action,
		Selector:          s.Selector,
		SelectorType:      s.SelectorType,
		Value:             s.Value,
		URL:               s.URL,
		Method:            s.Method,
		Headers:           s.Headers,
		Body:              s.Body,
		Target:            s.Target,
		Description:       s.Description,
		ResultVar:         s.ResultVar,
		MatcherExpression: s.MatcherExpression,
		Negated:           s.Negated,
		SubjectLabel:      s.SubjectLabel,
		Metadata:          s.Metadata,
		Provenance: StepProvenance{
			SourceFile:     sourceFile,
			ExtractionPath: []string{context},
			Stage:          "semantic_analyzer",
		},
		Confidence: StepConfidence{Score: 100, Reason: "direct AST extraction"},
	}

	switch s.Type {
	case "navigate":
		sem.NodeType = NodeNavigation
	case "api":
		sem.NodeType = NodeAPICall
		sem.Method = strings.ToUpper(s.Method)
		if sem.Method == "" {
			sem.Method = strings.ToUpper(strings.TrimPrefix(s.Action, "api_"))
		}
	case "assert":
		sem.NodeType = NodeAssertion
		normalizeAssertion(&sem)
	case "wait":
		sem.NodeType = NodeWait
	case "screenshot":
		sem.NodeType = NodeScreenshot
	case "helper_call":
		sem.NodeType = NodeHelperCall
	case "unresolved_locator":
		// A locator variable (e.g. `const activeLink = page.getByRole(...)`) was used with
		// an unrecognized method. Treat similarly to a helper_call so it surfaces as an
		// unresolved step, but mark it distinctly so the UI shows the right message.
		sem.NodeType = NodeHelperCall
		if sem.Metadata == nil {
			sem.Metadata = map[string]interface{}{}
		}
		sem.Metadata["is_locator_ref"] = true
	case "network_route":
		sem.NodeType = NodeNetworkRoute
	case "js_eval":
		// Best-effort DOM-context execution: locatorVar.evaluate(inline single-arg fn, CSS selector).
		// Only reaches here when parse.js confirmed inline fn + single param + CSS selector.
		sem.NodeType = NodeUIAction
	case "page_eval":
		// Bare page.evaluate(() => self-contained JS) — no element selector needed.
		// parse.js guards: inline fn, 0 params. Runs via chromedp.Evaluate in page context.
		sem.NodeType = NodeUIAction
	case "code_exec":
		// Single-step self-contained raw Playwright source — translation failed but raw_source
		// can run directly via PlaywrightNodeAdapter (e.g. complex_assertion with literal-only expected).
		sem.NodeType = NodeUIAction
	case "framework_runtime_required":
		// Recognized patterns that need the full Playwright framework runtime:
		// context.newPage() (multi_context), browser.newContext() (browser_context_control),
		// complex locator.evaluate() (evaluate_complex). Not executable via chromedp directly.
		sem.NodeType = NodeFrameworkRuntime
	// Runtime capture: UI text/value/attribute capture and API JSON extraction
	case "capture_text", "capture_value", "capture_attribute", "extract_json":
		sem.NodeType = NodeDataExtraction
	default:
		// UI actions: click, fill, check, hover, selectOption, press, dblclick, etc.
		sem.NodeType = NodeUIAction
	}

	return sem
}

// ─── Assertion Normalization ───────────────────────────────────

// normalizeAssertion converts framework-specific assertion expressions
// into a standard form: { action, value, target, description }.
// This makes assertions framework-agnostic for display and execution.
func normalizeAssertion(sem *SemanticStep) {
	expr := sem.MatcherExpression
	if expr == "" {
		return
	}
	lower := strings.ToLower(expr)

	// Normalize action from matcher expression
	switch {
	case strings.Contains(lower, "tohavetext"):
		sem.Action = "assert_text"
	case strings.Contains(lower, "tohavevalue"):
		sem.Action = "assert_value"
	case strings.Contains(lower, "tobevisible"):
		sem.Action = "assert_visible"
	case strings.Contains(lower, "tobehidden"):
		sem.Action = "assert_hidden"
	case strings.Contains(lower, "tobeenabled"):
		sem.Action = "assert_enabled"
	case strings.Contains(lower, "tobedisabled"):
		sem.Action = "assert_disabled"
	case strings.Contains(lower, "tobechecked"):
		sem.Action = "assert_checked"
	case strings.Contains(lower, "tohavecount"):
		sem.Action = "assert_count"
	case strings.Contains(lower, "tohaveurl"):
		sem.Action = "assert_url"
	case strings.Contains(lower, "tohavetitle"):
		sem.Action = "assert_title"
	case strings.Contains(lower, "tobeok"):
		sem.Action = "assert_response_ok"
	case strings.Contains(lower, "tocontaintext"):
		sem.Action = "assert_contains_text"
	case strings.Contains(lower, "tohaveattribute"):
		sem.Action = "assert_attribute"
	case strings.Contains(lower, "tohaveclass"):
		sem.Action = "assert_class"
	case strings.Contains(lower, "tohavecss"):
		sem.Action = "assert_css"
	case strings.Contains(lower, "toequal") || strings.Contains(lower, "tobe("):
		sem.Action = "assert_equal"
	case strings.Contains(lower, "tobetruthy"):
		sem.Action = "assert_truthy"
	case strings.Contains(lower, "tobefalsy"):
		sem.Action = "assert_falsy"
	case strings.Contains(lower, "tocontain"):
		sem.Action = "assert_contains"
	case strings.Contains(lower, "tohavescreenshot"):
		sem.Action = "assert_screenshot"
	default:
		if sem.Action == "" {
			sem.Action = "assert"
		}
	}

	// Negate action prefix
	if sem.Negated && !strings.HasPrefix(sem.Action, "assert_not_") {
		sem.Action = strings.Replace(sem.Action, "assert_", "assert_not_", 1)
	}

	// Build human-readable description if missing
	if sem.Description == "" {
		subject := sem.SubjectLabel
		if subject == "" {
			subject = sem.Selector
		}
		if subject == "" {
			subject = "element"
		}
		sem.Description = buildAssertionDescription(sem.Action, subject, sem.Value)
	}
}

// buildAssertionDescription creates a readable assertion description.
func buildAssertionDescription(action, subject, value string) string {
	prefix := "Assert"
	if strings.Contains(action, "_not_") {
		prefix = "Assert NOT"
	}

	switch {
	case strings.HasSuffix(action, "visible") || strings.HasSuffix(action, "hidden"):
		return prefix + " " + subject + " is " + strings.TrimPrefix(strings.TrimPrefix(action, "assert_not_"), "assert_")
	case strings.HasSuffix(action, "text") || strings.HasSuffix(action, "contains_text"):
		if value != "" {
			return prefix + " " + subject + " has text '" + truncateStr(value, 50) + "'"
		}
		return prefix + " " + subject + " has text"
	case strings.HasSuffix(action, "value"):
		if value != "" {
			return prefix + " " + subject + " has value '" + truncateStr(value, 50) + "'"
		}
		return prefix + " " + subject + " has value"
	case strings.HasSuffix(action, "url"):
		if value != "" {
			return prefix + " URL is '" + truncateStr(value, 80) + "'"
		}
		return prefix + " URL matches"
	case strings.HasSuffix(action, "title"):
		if value != "" {
			return prefix + " title is '" + truncateStr(value, 80) + "'"
		}
		return prefix + " title matches"
	default:
		if value != "" {
			return prefix + " " + subject + " " + action + " '" + truncateStr(value, 50) + "'"
		}
		return prefix + " " + subject + " " + action
	}
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// isCommonFalsePositive filters out unresolved expressions that are
// well-known Playwright assertion or locator patterns.
func isCommonFalsePositive(expr string) bool {
	lower := strings.ToLower(expr)

	// API response methods — always runtime values, never statically resolvable.
	if strings.Contains(lower, ".status(...)") || strings.Contains(lower, ".ok(...)") ||
		strings.Contains(lower, ".json(...)") || strings.Contains(lower, ".text(...)") {
		return true
	}

	// Direct page.* calls are handled as concrete steps elsewhere.
	if strings.HasPrefix(lower, "page.") {
		return true
	}

	// UI capture methods: innerText / textContent / inputValue / getAttribute.
	// The AST parser already emits a capture_text / capture_value / capture_attribute
	// step for the variable assignment. When the same call appears as an assertion
	// argument it is re-emitted as an unresolved expression — but it is not truly
	// unresolved; the executor will use the captured runtime variable.
	// This applies regardless of the object prefix (page., loginPage., navMenu., etc.).
	uiCaptureSuffixes := []string{
		".innertext(...)", ".textcontent(...)", ".inputvalue(...)", ".getattribute(...)",
	}
	for _, suffix := range uiCaptureSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}

	falsePositives := []string{
		"resp.status(...)", "resp.ok(...)", "resp.json(...)",
		"response.status(...)", "response.ok(...)", "response.json(...)",
	}
	for _, fp := range falsePositives {
		if lower == strings.ToLower(fp) {
			return true
		}
	}
	return false
}

// ─── Semantic Naming ───────────────────────────────────────────

// EnhanceSemanticNames runs a post-processing pass over the semantic model
// to generate improved step descriptions and test names based on step analysis.
func EnhanceSemanticNames(model *SemanticModel) {
	for si := range model.Suites {
		for ti := range model.Suites[si].Tests {
			test := &model.Suites[si].Tests[ti]
			// Enhance individual step descriptions
			for i := range test.Steps {
				enhanceStepDescription(&test.Steps[i])
			}
			// Generate a semantic test name if the original is generic
			if isGenericTestName(test.Name) && len(test.Steps) > 0 {
				test.Name = generateSemanticTestName(test.Steps)
			}
		}
	}
}

// enhanceStepDescription generates a human-readable description for a step
// when the description is empty or generic.
func enhanceStepDescription(step *SemanticStep) {
	if step.Description != "" {
		return // already has a meaningful description
	}
	switch step.NodeType {
	case NodeNavigation:
		if step.URL != "" {
			step.Description = "Navigate to " + truncateStr(step.URL, 80)
		} else {
			step.Description = "Navigate to page"
		}
	case NodeUIAction:
		step.Description = describeUIAction(step.Action, step.Selector, step.Value)
	case NodeAPICall:
		method := step.Method
		if method == "" {
			method = "REQUEST"
		}
		if step.URL != "" {
			step.Description = method + " " + truncateStr(step.URL, 80)
		} else {
			step.Description = method + " API call"
		}
	case NodeWait:
		if step.Value != "" {
			step.Description = "Wait " + step.Value + "ms"
		} else {
			step.Description = "Wait for condition"
		}
	case NodeScreenshot:
		step.Description = "Take screenshot"
	case NodeHelperCall:
		step.Description = "Call helper: " + step.Action
	}
}

// describeUIAction generates a readable description for a UI action step.
func describeUIAction(action, selector, value string) string {
	target := humanizeSelector(selector)
	switch action {
	case "fill", "type":
		if value != "" {
			return "Enter '" + truncateStr(value, 30) + "' into " + target
		}
		return "Fill " + target
	case "click":
		return "Click " + target
	case "dblclick":
		return "Double-click " + target
	case "check":
		return "Check " + target
	case "uncheck":
		return "Uncheck " + target
	case "select", "selectOption":
		if value != "" {
			return "Select '" + truncateStr(value, 30) + "' from " + target
		}
		return "Select option from " + target
	case "hover":
		return "Hover over " + target
	case "press_key", "press":
		if value != "" {
			return "Press " + value
		}
		return "Press key"
	case "scroll":
		return "Scroll " + target
	default:
		return action + " " + target
	}
}

// humanizeSelector converts a CSS/testid selector into a readable label.
func humanizeSelector(selector string) string {
	if selector == "" {
		return "element"
	}
	// data-testid extraction
	if strings.Contains(selector, "data-testid") {
		start := strings.Index(selector, "\"")
		if start == -1 {
			start = strings.Index(selector, "'")
		}
		if start != -1 {
			end := strings.Index(selector[start+1:], string(selector[start]))
			if end != -1 {
				return "'" + selector[start+1:start+1+end] + "'"
			}
		}
	}
	// Role-based selectors
	if strings.HasPrefix(selector, "role=") || strings.Contains(selector, "getByRole") {
		return "'" + selector + "'"
	}
	// Text-based
	if strings.Contains(selector, "getByText") || strings.Contains(selector, "text=") {
		return "'" + selector + "'"
	}
	// Keep short selectors as-is, truncate long ones
	if len(selector) > 40 {
		return "'" + truncateStr(selector, 35) + "'"
	}
	return "'" + selector + "'"
}

// isGenericTestName returns true for test names that don't convey meaning.
func isGenericTestName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	generic := []string{"test", "test1", "test 1", "it should work", "should work", "basic test", "untitled"}
	for _, g := range generic {
		if lower == g {
			return true
		}
	}
	return false
}

// generateSemanticTestName produces a descriptive name from a test's step sequence.
func generateSemanticTestName(steps []SemanticStep) string {
	var actions []string
	for _, s := range steps {
		switch s.NodeType {
		case NodeNavigation:
			actions = append(actions, "navigate")
		case NodeUIAction:
			if s.Action == "fill" || s.Action == "type" {
				actions = append(actions, "fill form")
			} else if s.Action == "click" {
				target := humanizeSelector(s.Selector)
				actions = append(actions, "click "+target)
			} else {
				actions = append(actions, s.Action)
			}
		case NodeAssertion:
			actions = append(actions, "verify")
		case NodeAPICall:
			actions = append(actions, s.Method+" API")
		}
		if len(actions) >= 3 {
			break // keep name concise
		}
	}
	if len(actions) == 0 {
		return "Test"
	}
	return strings.Join(actions, " → ")
}
