package importer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ─── Stage 5: Workflow Builder ─────────────────────────────────
//
// Goal: Construct complete test workflows by merging beforeEach,
// test steps, and afterEach. Resolve URLs, apply testIdAttribute
// rewriting, auto-tag and classify tests.
//
// Input:  SemanticModel + FileIndex (for config)
// Output: []Workflow

// BuildWorkflows converts the semantic model into concrete workflows
// with fully resolved TestSteps ready for execution.
func BuildWorkflows(model *SemanticModel, index *FileIndex) ([]Workflow, []string) {
	var warnings []string
	var workflows []Workflow

	baseURL := index.BaseURL

	for _, suite := range model.Suites {
		wf := Workflow{
			SuiteName:  suite.Name,
			SourceFile: suite.SourceFile,
			BaseURL:    suite.BaseURL,
		}

		for _, test := range suite.Tests {
			tw := TestWorkflow{
				Name:       test.Name,
				SourceFile: test.SourceFile,
				SourceLine: test.SourceLine,
			}

			// Merge: globalBeforeEach → suiteBeforeEach → test steps → suiteAfterEach → globalAfterEach
			var allSteps []SemanticStep
			allSteps = append(allSteps, model.GlobalBeforeEach...)
			allSteps = append(allSteps, suite.BeforeEach...)
			allSteps = append(allSteps, test.Steps...)
			allSteps = append(allSteps, suite.AfterEach...)
			allSteps = append(allSteps, model.GlobalAfterEach...)

			// Collect unresolved helpers and compute confidence
			tw.UnresolvedHelpers = CollectUnresolvedHelpers(allSteps)
			tw.Confidence = ComputeConfidence(allSteps)

			// Collect all unresolved dependencies
			for _, uh := range tw.UnresolvedHelpers {
				tw.UnresolvedDeps = append(tw.UnresolvedDeps, UnresolvedDependency{
					Kind:       "helper",
					Name:       uh.ObjectName + "." + uh.MethodName + "()",
					SourceFile: test.SourceFile,
					Reason:     uh.Reason,
				})
			}

			// Convert semantic steps to concrete TestSteps
			suiteBaseURL := suite.BaseURL
			if suiteBaseURL == "" {
				suiteBaseURL = baseURL
			}

			for i, sem := range allSteps {
				// Unresolved helper calls become skippable placeholder steps.
				// The executor will skip them gracefully and mark them as failed
				// with a clear message instead of crashing.
				if sem.NodeType == NodeHelperCall {
					desc := sem.Description
					if desc == "" {
						desc = fmt.Sprintf("Unresolved helper: %s()", sem.Action)
					}
					// Categorize the unresolved helper so the UI and analysis can
					// explain WHY steps are missing (auth, data setup, etc.).
					helperCategory := categorizeUnresolvedHelper(sem.Action)
					importNote := "Helper method could not be resolved. The underlying page-object steps were not found during import."
					switch helperCategory {
					case "auth":
						importNote = "Authentication helper could not be resolved. Login / session setup steps are absent from this test — it will likely fail on protected routes without credentials."
					case "data_setup":
						importNote = "Data setup / seeding helper could not be resolved. Test preconditions (e.g. cart, order, user data) may be incomplete at run time."
					}
					step := models.TestStep{
						StepNumber:  i + 1,
						Type:        "unresolved_helper",
						Action:      sem.Action,
						Description: desc,
						Target:      sem.Target,
						Value:       sem.Value,
						Selector:    sem.Selector,
						Metadata: map[string]interface{}{
							"unresolved":      true,
							"helper_call":     sem.Action,
							"helper_category": helperCategory,
							"import_note":     importNote,
						},
					}
					tw.Steps = append(tw.Steps, step)
					continue
				}

				step := semanticToTestStep(sem, i+1, suiteBaseURL, model.Config.ExtraHTTPHeaders)

				// Carry provenance metadata for every step
				if step.Metadata == nil {
					step.Metadata = make(map[string]interface{})
				}
				// Flat provenance for easy frontend access
				step.Metadata["source_file"] = sem.Provenance.SourceFile
				step.Metadata["class_name"] = sem.Provenance.ClassName
				step.Metadata["method_name"] = sem.Provenance.MethodName
				step.Metadata["extraction_path"] = strings.Join(sem.Provenance.ExtractionPath, " → ")
				step.Metadata["stage"] = sem.Provenance.Stage
				step.Metadata["confidence"] = sem.Confidence.Score
				step.Metadata["confidence_reason"] = sem.Confidence.Reason

				// Assign execution phase for frontend grouping
				step.Metadata["execution_phase"] = classifyExecutionPhase(sem.NodeType)

				// Carry AI-expansion provenance metadata
				if sem.AIExpanded {
					step.Metadata["ai_expanded"] = true
					step.Metadata["ai_source"] = sem.AISource
					step.Metadata["ai_confidence"] = sem.AIConfidence
				}

				// Rewrite testIdAttribute if custom
				if index.TestIdAttribute != "" && index.TestIdAttribute != "data-testid" {
					step.Selector = strings.ReplaceAll(step.Selector, "data-testid", index.TestIdAttribute)
				}

				tw.Steps = append(tw.Steps, step)
			}

			// Auto-tag and classify
			tw.Tags = autoTag(test.Name, suite.Name)
			tw.TestType = classifyWorkflowType(tw.Steps)
			tw.Priority = detectWorkflowPriority(test.Name, tw.Tags)

			// Classify test and detect unsupported patterns
			tw.Classification, tw.UnsupportedPatterns = classifyTestNature(tw.Steps, allSteps)

			// ── Assertion-only detection ────────────────────────────────────
			// If the test contains no real business actions (only navigate + asserts),
			// override classification and downgrade confidence. This prevents
			// misleading "fully imported" runnable tests that are actually
			// just final-state snapshots without any setup or workflow.
			if isAssertionOnlyWorkflow(tw.Steps) {
				tw.Classification = ClassificationAssertionOnly
				// Check if the missing steps are specifically due to unresolved auth/setup helpers
				// so we can give a more actionable error than generic "assertion_only".
				missingAuthHelpers := collectUnresolvedHelpersByCategory(tw.Steps, "auth")
				missingSetupHelpers := collectUnresolvedHelpersByCategory(tw.Steps, "data_setup")
				if len(missingAuthHelpers) > 0 {
					tw.UnsupportedPatterns = append(tw.UnsupportedPatterns,
						"missing_auth_setup: authentication helper(s) unresolved ("+strings.Join(missingAuthHelpers, ", ")+
							") — login/session steps are absent. The test navigates to protected routes without credentials.")
				} else {
					tw.UnsupportedPatterns = append(tw.UnsupportedPatterns,
						"assertion_only_import: no business actions found — only navigate+assert. Full workflow was not imported.")
				}
				if len(missingSetupHelpers) > 0 {
					tw.UnsupportedPatterns = append(tw.UnsupportedPatterns,
						"missing_data_setup: data/environment setup helper(s) unresolved ("+strings.Join(missingSetupHelpers, ", ")+
							") — test preconditions may be incomplete.")
				}
				// Downgrade confidence — this is not a valid runnable test
				if tw.Confidence > 40 {
					tw.Confidence = 40
				}
			} else {
				// Even for partial imports, surface specifically which auth/setup helpers are missing.
				missingAuthHelpers := collectUnresolvedHelpersByCategory(tw.Steps, "auth")
				missingSetupHelpers := collectUnresolvedHelpersByCategory(tw.Steps, "data_setup")
				if len(missingAuthHelpers) > 0 {
					tw.UnsupportedPatterns = append(tw.UnsupportedPatterns,
						"missing_auth_setup: authentication helper(s) unresolved ("+strings.Join(missingAuthHelpers, ", ")+
							") — login/session steps are absent and the test may fail on protected routes.")
				}
				if len(missingSetupHelpers) > 0 {
					tw.UnsupportedPatterns = append(tw.UnsupportedPatterns,
						"missing_data_setup: data/environment setup helper(s) unresolved ("+strings.Join(missingSetupHelpers, ", ")+
							") — test preconditions may be incomplete.")
				}
			}

			// Extract structured route details from network routing steps
			tw.RouteDetails = extractRouteDetails(tw.Steps, test.SourceFile)

			// Compute import state and handle empty tests
			tw.ImportState = computeWorkflowImportState(tw)
			if tw.ImportState == StateSourceLinkedOnly {
				tw.EmptyReason = classifyEmptyReason(allSteps)
				warnings = append(warnings, fmt.Sprintf("test %q has 0 useful steps: %s", test.Name, tw.EmptyReason))
			}
			if tw.ImportState == StateAssertionOnly {
				warnings = append(warnings, fmt.Sprintf("test %q is assertion-only (navigate+assert): missing setup/workflow steps", test.Name))
			}

			wf.Tests = append(wf.Tests, tw)
		}

		workflows = append(workflows, wf)
	}

	return workflows, warnings
}

// semanticToTestStep converts a SemanticStep to a concrete models.TestStep,
// resolving URLs and merging headers.
func semanticToTestStep(sem SemanticStep, stepNum int, baseURL string, defaultHeaders map[string]string) models.TestStep {
	step := models.TestStep{
		StepNumber:   stepNum,
		Type:         semanticTypeToStepType(sem.NodeType, sem.Action),
		Action:       sem.Action,
		Description:  sem.Description,
		Target:       sem.Target,
		Selector:     sem.Selector,
		SelectorType: sem.SelectorType,
		Value:        sem.Value,
		URL:          sem.URL,
	}

	// Resolve relative URLs
	switch sem.NodeType {
	case NodeNavigation:
		if step.URL == "" && baseURL != "" {
			// No URL at all — use baseURL (e.g. page.goto() from config)
			step.URL = strings.TrimRight(baseURL, "/")
			step.Description = fmt.Sprintf("Navigate to %s", step.URL)
			step.Target = step.URL
		} else if step.URL != "" && !strings.HasPrefix(step.URL, "http") && baseURL != "" {
			// Relative path — prepend baseURL
			step.URL = strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(step.URL, "/")
			step.Description = fmt.Sprintf("Navigate to %s", step.URL)
			step.Target = step.URL
		}
	case NodeAPICall:
		if step.URL != "" && !strings.HasPrefix(step.URL, "http") && baseURL != "" {
			step.URL = strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(step.URL, "/")
		}
		step.Description = fmt.Sprintf("API %s %s", sem.Method, step.URL)
		step.Target = fmt.Sprintf("%s %s", sem.Method, step.URL)
		step.Action = "api_" + strings.ToLower(sem.Method)

		// Merge default + step-specific headers
		mergedHeaders := make(map[string]interface{})
		for k, v := range defaultHeaders {
			mergedHeaders[k] = v
		}
		for k, v := range sem.Headers {
			mergedHeaders[k] = v
		}
		if len(mergedHeaders) > 0 {
			step.Metadata = mergedHeaders
		}

		// Serialize body
		if sem.Body != nil {
			bodyJSON, err := json.Marshal(sem.Body)
			if err == nil {
				step.Value = string(bodyJSON)
			}
		}
	case NodeAssertion:
		// Store original Playwright expression and assertion metadata
		if sem.MatcherExpression != "" {
			if step.Metadata == nil {
				step.Metadata = make(map[string]interface{})
			}
			step.Metadata["matcher_expression"] = sem.MatcherExpression
			step.Metadata["negated"] = sem.Negated
			if sem.SubjectLabel != "" {
				step.Metadata["subject_label"] = sem.SubjectLabel
			}
		}
	case NodeDataExtraction:
		// Data extraction steps (response.json(), response.text(), etc.)
		if step.Metadata == nil {
			step.Metadata = make(map[string]interface{})
		}
		step.Metadata["extraction_type"] = sem.Action
		if sem.ResultVar != "" {
			step.Metadata["result_var"] = sem.ResultVar
		}
	case NodeNetworkRoute:
		// Network routing / interception steps — carry forward rich metadata from AST
		if step.Metadata == nil {
			step.Metadata = make(map[string]interface{})
		}
		step.Metadata["network_action"] = sem.Action
		step.Metadata["non_executable"] = true
		step.Metadata["import_note"] = "Network routing pattern detected. This step validates network behavior and cannot be converted to a UI step."
		// Propagate structured route metadata from AST parser
		if sem.Metadata != nil {
			for _, key := range []string{
				"route_url", "route_url_resolved", "route_alias", "route_variable",
				"route_behavior", "handler_actions", "http_method", "confidence_level",
				"unresolved_warning", "handler_method", "response_status", "content_type",
				"lifecycle_action", "target_object", "fetch_type",
			} {
				if v, ok := sem.Metadata[key]; ok {
					step.Metadata[key] = v
				}
			}
		}
		// Apply execution ordering hint
		switch sem.Action {
		case "set_route_handler", "route_from_har":
			step.Metadata["execution_order"] = "before_navigation"
		case "wait_for_response", "wait_for_request":
			step.Metadata["execution_order"] = "after_navigation"
		case "context_dispose":
			step.Metadata["execution_order"] = "teardown"
		}
	}

	return step
}

func semanticTypeToStepType(nodeType SemanticNodeType, action string) string {
	switch nodeType {
	case NodeNavigation:
		return "navigate"
	case NodeAPICall:
		return "api"
	case NodeAssertion:
		return "assert"
	case NodeDataExtraction:
		return "extract"
	case NodeWait:
		return "wait"
	case NodeScreenshot:
		return "screenshot"
	case NodeHelperCall:
		return "helper_call"
	case NodeNetworkRoute:
		return "network_route"
	case NodeUIAction:
		if action != "" {
			return action
		}
		return "click"
	default:
		return "click"
	}
}

// classifyExecutionPhase returns a human-friendly phase label for
// step grouping in the UI runner (e.g. "api_setup", "browser").
func classifyExecutionPhase(nodeType SemanticNodeType) string {
	switch nodeType {
	case NodeAPICall, NodeDataExtraction:
		return "api_setup"
	case NodeNavigation, NodeUIAction, NodeWait, NodeScreenshot:
		return "browser"
	case NodeAssertion:
		return "verification"
	case NodeNetworkRoute:
		return "network_setup"
	default:
		return "browser"
	}
}

// ─── Auto-Tagging ──────────────────────────────────────────────

var tagPatterns = []struct {
	re  *regexp.Regexp
	tag string
}{
	{regexp.MustCompile(`(?i)\b(login|sign.?in|auth|session)\b`), "auth"},
	{regexp.MustCompile(`(?i)\b(crud|create|update|delete|edit|remove)\b`), "crud"},
	{regexp.MustCompile(`(?i)\b(search|filter|sort|pagination)\b`), "search"},
	{regexp.MustCompile(`(?i)\b(checkout|cart|payment|order)\b`), "checkout"},
	{regexp.MustCompile(`(?i)\b(smoke|sanity|health)\b`), "smoke"},
	{regexp.MustCompile(`(?i)\b(critical|important|core)\b`), "critical"},
	{regexp.MustCompile(`(?i)\b(negative|error|invalid|fail|reject)\b`), "negative"},
	{regexp.MustCompile(`(?i)\b(api|endpoint|request|graphql)\b`), "api"},
	{regexp.MustCompile(`(?i)\b(navigation|route|redirect|page)\b`), "navigation"},
	{regexp.MustCompile(`(?i)\b(form|input|validation|field)\b`), "form"},
}

func autoTag(testName, suiteName string) []string {
	combined := testName + " " + suiteName
	seen := make(map[string]bool)
	var tags []string
	for _, tp := range tagPatterns {
		if tp.re.MatchString(combined) && !seen[tp.tag] {
			seen[tp.tag] = true
			tags = append(tags, tp.tag)
		}
	}
	return tags
}

// ─── Test Type Classification ──────────────────────────────────

func classifyWorkflowType(steps []models.TestStep) string {
	hasUI := false
	hasAPI := false
	hasNetwork := false
	for _, s := range steps {
		switch s.Type {
		case "api":
			hasAPI = true
		case "network_route":
			hasNetwork = true
		case "navigate", "click", "fill", "check", "hover", "selectOption",
			"dblclick", "press", "type", "focus", "clear", "screenshot":
			hasUI = true
		case "assert":
			// Assertions don't determine type
		}
	}
	if hasNetwork {
		return "e2e" // network routing tests are still e2e, classification handles the rest
	}
	if hasAPI && !hasUI {
		return "api"
	}
	if hasUI && !hasAPI {
		return "e2e"
	}
	if hasAPI && hasUI {
		return "e2e" // hybrid is tracked separately in execution model
	}
	return "e2e"
}

// ─── Priority Detection ────────────────────────────────────────

func detectWorkflowPriority(name string, tags []string) string {
	lower := strings.ToLower(name)
	// High priority indicators
	for _, tag := range tags {
		if tag == "critical" || tag == "smoke" || tag == "auth" {
			return "high"
		}
	}
	if strings.Contains(lower, "critical") || strings.Contains(lower, "login") ||
		strings.Contains(lower, "checkout") || strings.Contains(lower, "payment") {
		return "high"
	}
	// Low priority indicators
	if strings.Contains(lower, "optional") || strings.Contains(lower, "cosmetic") ||
		strings.Contains(lower, "tooltip") {
		return "low"
	}
	return "medium"
}

// ─── Import State Computation ──────────────────────────────────

// authHelperPatterns are substrings matched case-insensitively against a helper
// call action (e.g. "loginPage.login", "authHelper.signIn") to determine
// whether the helper is an authentication / session-setup helper.
var authHelperPatterns = []string{
	"login", "signin", "sign_in", "logon", "log_on",
	"authenticate", "auth", "gettoken", "get_token",
	"setupauth", "setup_auth", "createsession", "create_session",
	"setupsession", "setup_session", "usercredential",
}

// dataSetupHelperPatterns are substrings matched against a helper call action
// to determine whether the helper is a data-seeding / environment-setup helper.
var dataSetupHelperPatterns = []string{
	"seed", "seeddata", "seed_data", "setupdata", "setup_data",
	"createorder", "create_order", "setupcart", "setup_cart",
	"createuser", "create_user", "setupuser", "setup_user",
	"preparedata", "prepare_data", "initdata", "init_data",
	"buildtestdata", "build_test_data",
}

// categorizeUnresolvedHelper returns the semantic category of an unresolved
// helper call based on its action string (e.g. "loginPage.login").
// Returns "auth", "data_setup", or "unknown".
func categorizeUnresolvedHelper(action string) string {
	lower := strings.ToLower(action)
	for _, p := range authHelperPatterns {
		if strings.Contains(lower, p) {
			return "auth"
		}
	}
	for _, p := range dataSetupHelperPatterns {
		if strings.Contains(lower, p) {
			return "data_setup"
		}
	}
	return "unknown"
}

// collectUnresolvedHelpersByCategory returns the action names of all
// unresolved_helper steps in the step list that belong to the given category.
func collectUnresolvedHelpersByCategory(steps []models.TestStep, category string) []string {
	var names []string
	for _, s := range steps {
		if s.Type != "unresolved_helper" {
			continue
		}
		if cat, ok := s.Metadata["helper_category"].(string); ok && cat == category {
			names = append(names, s.Action+"()")
		}
	}
	return names
}

// isAssertionOnlyWorkflow returns true when a test contains no real business
// actions — only navigate + assertion steps (and possibly waits/screenshots).
// Such tests are not properly imported: they capture only the final state without
// the workflow that leads to it (login, add to cart, etc.).
func isAssertionOnlyWorkflow(steps []models.TestStep) bool {
	if len(steps) == 0 {
		return false
	}
	hasNavigation := false
	hasAssertion := false
	hasBusinessAction := false

	for _, s := range steps {
		switch s.Type {
		case "navigate":
			hasNavigation = true
		case "assert":
			hasAssertion = true
		case "wait", "screenshot", "unresolved_helper", "network_route":
			// neutral — don't count as business actions
		default:
			// click, fill, check, hover, selectOption, press, dblclick, type, etc.
			// These are real user interactions — the test has actual business logic.
			hasBusinessAction = true
		}
	}

	// Assertion-only: has at least one navigation and assertion, but zero business actions
	return hasNavigation && hasAssertion && !hasBusinessAction
}

// computeWorkflowImportState determines the replayability state of a test.
func computeWorkflowImportState(tw TestWorkflow) ImportState {
	usefulSteps := 0
	for _, s := range tw.Steps {
		if s.Type != "unresolved_helper" {
			usefulSteps++
		}
	}

	if usefulSteps == 0 {
		return StateSourceLinkedOnly
	}
	// Assertion-only tests are explicitly flagged — they have steps but are misleading
	if tw.Classification == ClassificationAssertionOnly {
		return StateAssertionOnly
	}
	if len(tw.UnsupportedPatterns) > 0 {
		return StatePartialImport
	}
	if len(tw.UnresolvedHelpers) > 0 {
		return StatePartialImport
	}
	if tw.Confidence >= 80 || tw.Confidence == 0 {
		return StateFullyImported
	}
	return StatePartialImport
}

// classifyEmptyReason determines why a test ended up with no useful steps.
func classifyEmptyReason(allSteps []SemanticStep) EmptyTestReason {
	if len(allSteps) == 0 {
		return EmptyNoSteps
	}

	allHelpers := true
	hasAuthHelper := false
	for _, s := range allSteps {
		if s.NodeType != NodeHelperCall {
			allHelpers = false
		} else if categorizeUnresolvedHelper(s.Action) == "auth" {
			hasAuthHelper = true
		}
	}
	if allHelpers {
		if hasAuthHelper {
			return EmptyMissingAuth
		}
		return EmptyAllHelpers
	}

	return EmptyNoSteps
}

// ─── Test Classification ───────────────────────────────────────

// networkRouteActions are step actions that indicate network routing/interception.
var networkRouteActions = map[string]string{
	"set_route_handler":    "page.route()",
	"route_from_har":       "page.routeFromHAR()",
	"remove_route_handler": "page.unroute()",
	"wait_for_response":    "page.waitForResponse()",
	"wait_for_request":     "page.waitForRequest()",
	"new_context":          "browser.newContext()",
	"context_dispose":      "context.dispose()",
	"route_fulfill":        "route.fulfill()",
	"route_abort":          "route.abort()",
	"route_continue":       "route.continue()",
	"route_fetch":          "route.fetch()",
	"request_fetch":        "page.request.fetch()",
}

// classifyTestNature determines the classification and unsupported patterns of a test.
func classifyTestNature(steps []models.TestStep, semanticSteps []SemanticStep) (TestClassification, []string) {
	hasUI := false
	hasAPI := false
	hasNetwork := false
	var unsupported []string
	seen := make(map[string]bool)

	for _, s := range steps {
		switch s.Type {
		case "navigate", "click", "fill", "check", "hover", "selectOption",
			"dblclick", "press", "type", "focus", "clear", "screenshot":
			hasUI = true
		case "api":
			hasAPI = true
		case "network_route":
			hasNetwork = true
			if label, ok := networkRouteActions[s.Action]; ok && !seen[label] {
				unsupported = append(unsupported, label)
				seen[label] = true
			}
		}
	}

	// Also check semantic steps for patterns that may have been filtered
	for _, sem := range semanticSteps {
		if sem.NodeType == NodeNetworkRoute {
			hasNetwork = true
			if label, ok := networkRouteActions[sem.Action]; ok && !seen[label] {
				unsupported = append(unsupported, label)
				seen[label] = true
			}
		}
	}

	if hasNetwork {
		if hasUI || hasAPI {
			return ClassificationNetworkRouting, unsupported
		}
		return ClassificationFrameworkBehavior, unsupported
	}
	if hasAPI && !hasUI {
		return ClassificationAPITest, nil
	}
	if hasAPI && hasUI {
		return ClassificationHybrid, nil
	}
	return ClassificationUIFlow, nil
}

// extractRouteDetails builds structured RouteDetail records from network routing steps.
func extractRouteDetails(steps []models.TestStep, sourceFile string) []RouteDetail {
	var details []RouteDetail
	for _, s := range steps {
		if s.Type != "network_route" {
			continue
		}
		// Only produce RouteDetail for primary route actions, not handler internals
		if s.Action != "set_route_handler" && s.Action != "wait_for_response" && s.Action != "wait_for_request" && s.Action != "route_from_har" {
			continue
		}
		rd := RouteDetail{
			SourceFile: sourceFile,
			Confidence: "high",
			IsResolved: true,
		}
		meta := s.Metadata
		if meta != nil {
			if v, ok := meta["route_url"].(string); ok && v != "" {
				rd.URLPattern = v
			}
			if v, ok := meta["route_alias"].(string); ok && v != "" {
				rd.Alias = v
			}
			if v, ok := meta["route_variable"].(string); ok && v != "" {
				rd.Variable = v
			}
			if v, ok := meta["route_behavior"].(string); ok && v != "" {
				rd.Behavior = v
			}
			if v, ok := meta["http_method"].(string); ok && v != "" {
				rd.HTTPMethod = v
			}
			if v, ok := meta["confidence_level"].(string); ok && v != "" {
				rd.Confidence = v
			}
			if v, ok := meta["route_url_resolved"].(bool); ok {
				rd.IsResolved = v
			}
			if v, ok := meta["handler_actions"].([]interface{}); ok {
				for _, a := range v {
					if str, ok := a.(string); ok {
						rd.Actions = append(rd.Actions, str)
					}
				}
			}
		}
		if rd.URLPattern == "" {
			rd.URLPattern = s.URL
		}
		details = append(details, rd)
	}
	return details
}
