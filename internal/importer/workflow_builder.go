package importer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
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
// repoDir is the absolute path to the project root — stored in
// repo_runtime_required step metadata so the CLI runner knows where to run.
// adapter and caps are used to obtain framework-specific action maps and
// the fallback CLI command; they must not be nil.
func BuildWorkflows(model *SemanticModel, index *FileIndex, cache *ASTCache, repoDir string, adapter FrameworkAdapter, caps AdapterCapabilities) ([]Workflow, []string) {
	var warnings []string
	var workflows []Workflow

	// Obtain framework-specific action maps from the adapter rather than
	// relying on hardcoded package-level vars, so Selenium and future adapters
	// get the correct classifications without any Playwright logic leaking in.
	networkRouteActionsMap := adapter.NetworkRouteActions()
	frameworkRuntimeActionsMap := adapter.FrameworkRuntimeActions()

	baseURL := index.BaseURL

	for _, suite := range model.Suites {
		suiteURL := suite.BaseURL
		if suiteURL == "" {
			suiteURL = baseURL // fall back to the project-level base URL
		}
		wf := Workflow{
			SuiteName:  suite.Name,
			SourceFile: suite.SourceFile,
			BaseURL:    suiteURL,
		}

		for _, test := range suite.Tests {
			tw := TestWorkflow{
				Name:           test.Name,
				SourceFile:     test.SourceFile,
				SourceLine:     test.SourceLine,
				DataDriven:     test.DataDriven,
				RepoDir:        repoDir,
				Framework:      index.Framework,
				AdapterVersion: index.AdapterVersion,
			}

			// Merge: globalBeforeEach → suiteBeforeEach → test steps → suiteAfterEach → globalAfterEach
			var allSteps []SemanticStep
			allSteps = append(allSteps, model.GlobalBeforeEach...)
			allSteps = append(allSteps, suite.BeforeEach...)
			allSteps = append(allSteps, test.Steps...)
			allSteps = append(allSteps, suite.AfterEach...)
			allSteps = append(allSteps, model.GlobalAfterEach...)

			// Collect unresolved helpers and base confidence
			tw.UnresolvedHelpers = CollectUnresolvedHelpers(allSteps)
			baseConfidence := ComputeConfidence(allSteps)

			// Collect all unresolved dependencies
			for _, uh := range tw.UnresolvedHelpers {
				depKind := "helper"
				switch uh.Reason {
				case "fixture_not_found":
					depKind = "fixture"
				case "no_steps":
					lowerMethod := strings.ToLower(uh.MethodName)
					if strings.Contains(lowerMethod, "retry") || strings.Contains(lowerMethod, "wrapper") || strings.Contains(lowerMethod, "assert") {
						depKind = "wrapper_pattern"
					}
				}
				lowerName := strings.ToLower(uh.ObjectName + "." + uh.MethodName)
				if strings.Contains(lowerName, "auth") || strings.Contains(lowerName, "login") || strings.Contains(lowerName, "setup") {
					depKind = "auth_setup"
				}
				tw.UnresolvedDeps = append(tw.UnresolvedDeps, UnresolvedDependency{
					Kind:       depKind,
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

			// Pre-scan allSteps to determine execution mode before building steps.
			// "framework_runtime" if any step requires the Playwright framework runtime;
			// "native" otherwise. This controls how unresolved POM selectors are handled.
			executionMode := "native"
			for _, s := range allSteps {
				if s.NodeType == NodeFrameworkRuntime {
					executionMode = "framework_runtime"
					break
				}
			}

			for i, sem := range allSteps {
				// Unresolved helper calls become skippable placeholder steps.
				// The executor will skip them gracefully and mark them as failed
				// with a clear message instead of crashing.
				if sem.NodeType == NodeHelperCall {
					desc := sem.Description
					isLocatorRef := false
					if sem.Metadata != nil {
						if v, ok := sem.Metadata["is_locator_ref"].(bool); ok {
							isLocatorRef = v
						}
					}
					stepType := "unresolved_helper"
					importNote := "Helper method could not be resolved. The underlying page-object steps were not found during import."
					if isLocatorRef {
						stepType = "unresolved_locator"
						importNote = "Locator variable reference could not be fully resolved. The locator may be defined via a class getter, constructor assignment, or a complex expression that the importer cannot statically trace."
						if desc == "" {
							desc = fmt.Sprintf("Unresolved locator: %s", sem.Action)
						}
					} else if desc == "" {
						desc = fmt.Sprintf("Unresolved helper: %s()", sem.Action)
					}
					reasonCode := string(ReasonHelperNotInlined)
					if isLocatorRef {
						reasonCode = string(ReasonPOMSelectorUnresolved)
					}
					step := models.TestStep{
						StepNumber:  i + 1,
						Type:        stepType,
						Action:      sem.Action,
						Description: desc,
						Target:      sem.Target,
						Value:       sem.Value,
						Selector:    sem.Selector,
						Metadata: map[string]interface{}{
							"unresolved":  true,
							"helper_call": sem.Action,
							"import_note": importNote,
							"reason_code": reasonCode,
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

				// Annotate framework_runtime_required steps with the provenance needed
				// by the CLI runner: repo root, spec file, and the fallback CLI command
				// derived from the adapter (e.g. "npx playwright test", "mvn test").
				if sem.NodeType == NodeFrameworkRuntime {
					if repoDir != "" {
						step.Metadata["repo_dir"] = repoDir
					}
					specFile := sem.Provenance.SourceFile
					if specFile == "" {
						specFile = test.SourceFile
					}
					step.Metadata["spec_file"] = specFile
					if caps.FallbackRuntimeCmd != "" {
						step.Metadata["fallback_cmd"] = caps.FallbackRuntimeCmd
					}
					if index.Framework != "" {
						step.Metadata["runtime_framework"] = index.Framework
					}
					if wf.SuiteName != "" {
						step.Metadata["test_class"] = wf.SuiteName
					}
					if tw.Name != "" {
						step.Metadata["test_method"] = tw.Name
					}
				}

				// Rewrite testIdAttribute if custom
				if index.TestIdAttribute != "" && index.TestIdAttribute != "data-testid" {
					step.Selector = strings.ReplaceAll(step.Selector, "data-testid", index.TestIdAttribute)
				}

				// Resolve POM-style selectors (selectorType=="pom") using cross-file ClassFields.
				// e.g. homePage.addToCart → the actual CSS/role selector from HomePage class.
				if step.SelectorType == "pom" && cache != nil && len(cache.ClassFields) > 0 {
					if resolved := resolvePOMSelector(step.Selector, cache.ClassFields); resolved != "" && resolved != step.Selector {
						if step.Metadata == nil {
							step.Metadata = make(map[string]interface{})
						}
						step.Metadata["pom_original_selector"] = step.Selector
						step.Selector = resolved
						step.SelectorType = "css"
						step.Target = resolved
					} else {
						// POM selector could not be statically resolved (parameterized method
						// or class field not found). Branch by execution mode.
						if step.Metadata == nil {
							step.Metadata = make(map[string]interface{})
						}
						// Always preserve provenance for debugging/export.
						step.Metadata["pom_original_selector"] = step.Selector

						if executionMode == "native" {
							// Native path: mark as unresolved_locator so the UI shows the
							// red banner and the executor refuses the raw string as a DOM selector.
							step.Type = "unresolved_locator"
							step.Metadata["unresolved"] = true
							step.Metadata["reason_code"] = string(ReasonPOMSelectorUnresolved)
							step.Metadata["import_note"] = "POM selector could not be statically resolved. Edit this step to replace it with a concrete CSS/role selector."
							if step.Description == "" {
								step.Description = fmt.Sprintf("Unresolved locator: %s", step.Selector)
							}
						} else {
							// Framework-runtime path: the raw POM call is valid when run via
							// npx playwright test. Show a human-readable label in the UI; all
							// provenance stays in metadata so the step remains inspectable and
							// exportable. Clear the live selector so native chromedp can never
							// accidentally receive it as a DOM selector.
							step.Metadata["pom_unresolved"] = true
							step.Metadata["reason_code"] = string(ReasonFrameworkRuntimeRequired)
							step.Metadata["import_note"] = "Selector is a POM method call; executed by the framework runtime."
							if step.Description == "" {
								step.Description = buildPOMLabel(step.Action, step.Selector)
							}
							step.Selector = ""
							step.SelectorType = ""
						}
					}
				}

				if !isMeaningfulStep(step) {
					continue
				}
				tw.Steps = append(tw.Steps, step)
			}

			// Selenium: @BeforeMethod setUp() calls driver.get(url) but is excluded from
			// step extraction. If BaseURL was resolved from those setup methods, inject a
			// synthetic navigate step as step 1 so the runner doesn't open about:blank.
			if index.Framework == "selenium" && suiteBaseURL != "" && !hasNavigateStep(tw.Steps) {
				navStep := models.TestStep{
					StepNumber:  1,
					Type:        "navigate",
					Action:      "navigate",
					URL:         suiteBaseURL,
					Description: fmt.Sprintf("Navigate to %s", suiteBaseURL),
					Target:      suiteBaseURL,
					Metadata: map[string]interface{}{
						"source":      "selenium_setup_inferred",
						"import_note": "Inferred from @BeforeMethod driver.get() — setup lifecycle excluded from step extraction.",
					},
				}
				// Prepend and renumber
				tw.Steps = append([]models.TestStep{navStep}, tw.Steps...)
				for i := range tw.Steps {
					tw.Steps[i].StepNumber = i + 1
				}
			}

			// For data-driven tests: substitute any remaining {{varName}} placeholders in
			// step values/descriptions that parse.js couldn't resolve at import time
			// (e.g. when ctx.constants injection didn't propagate for a specific AST shape).
			// Also store the injected values in step[0].Metadata["data_driven_vars"] so
			// the runtime executor can pre-populate runtimeCtx and resolve them at execution.
			if test.DataDriven != nil && len(test.DataDriven.Injected) > 0 {
				for i := range tw.Steps {
					for varName, varVal := range test.DataDriven.Injected {
						placeholder := "{{" + varName + "}}"
						if strings.Contains(tw.Steps[i].Value, placeholder) {
							tw.Steps[i].Value = strings.ReplaceAll(tw.Steps[i].Value, placeholder, varVal)
						}
						if strings.Contains(tw.Steps[i].Description, placeholder) {
							tw.Steps[i].Description = strings.ReplaceAll(tw.Steps[i].Description, placeholder, varVal)
						}
					}
				}
				// Annotate step[0] so the runtime can also resolve {{varName}} in any step
				// that comes from an older import (DB already has {{item}} in Value).
				if len(tw.Steps) > 0 {
					if tw.Steps[0].Metadata == nil {
						tw.Steps[0].Metadata = make(map[string]interface{})
					}
					ddv := make(map[string]interface{}, len(test.DataDriven.Injected))
					for k, v := range test.DataDriven.Injected {
						ddv[k] = v
					}
					tw.Steps[0].Metadata["data_driven_vars"] = ddv
				}
			}

			// Validate runtime variable producer-consumer relationships.
			// {{varName}} in assertion values must have a preceding capture/extract step.
			tw.UnresolvedDeps = append(tw.UnresolvedDeps, validateRuntimeVarProducers(tw.Steps, test.SourceFile)...)

			// Bridge: parser-level for...of warnings → per-test UnresolvedDeps.
			// ctx.unresolvedExpressions in parse.js only reaches ClassifiedVariables (reporting);
			// without this a test whose loop body was skipped could appear fully imported.
			if astResult, ok := cache.Files[test.SourceFile]; ok {
				for _, u := range astResult.UnresolvedExpressions {
					if u.Context == "for-of-unresolved" {
						tw.UnresolvedDeps = append(tw.UnresolvedDeps, UnresolvedDependency{
							Kind:       "unresolved_loop_var",
							Name:       u.Expression,
							SourceFile: test.SourceFile,
							Reason:     u.Reason,
						})
					}
				}
			}

			// Safety net: neuter any fill/type step whose value is still an unresolved
			// {{placeholder}} (e.g. from regex-fallback import or stale DB row).
			var extraDeps []UnresolvedDependency
			tw.Steps, extraDeps = neutralizeUnresolvedLoopSteps(tw.Steps, test)
			tw.UnresolvedDeps = append(tw.UnresolvedDeps, extraDeps...)

			// Auto-tag and classify
			tw.Tags = autoTag(test.Name, suite.Name)
			tw.TestType = classifyWorkflowType(tw.Steps)
			tw.Priority = detectWorkflowPriority(test.Name, tw.Tags)

			// Classify test and detect unsupported patterns
			tw.Classification, tw.UnsupportedPatterns = classifyTestNature(tw.Steps, allSteps, networkRouteActionsMap, frameworkRuntimeActionsMap)

			// Extract structured route details from network routing steps
			tw.RouteDetails = extractRouteDetails(tw.Steps, test.SourceFile)

			// Capture unresolved env/config references from concrete steps.
			tw.UnresolvedDeps = append(tw.UnresolvedDeps, detectStepVariableDeps(tw.Steps, test.SourceFile)...)

			if len(tw.UnsupportedPatterns) > 0 {
				for _, pat := range tw.UnsupportedPatterns {
					tw.UnresolvedDeps = append(tw.UnresolvedDeps, UnresolvedDependency{
						// framework_runtime_pattern: a Playwright API that cannot be
						// translated to native step replay but is fully executable via
						// npx playwright test (Playwright CLI). Not a broken import.
						Kind:       "framework_runtime_pattern",
						Name:       pat,
						SourceFile: test.SourceFile,
						Reason:     "Playwright framework API — runs via CLI, not native step replay",
					})
				}
			}

			// Replayability-focused confidence adjustment.
			tw.Confidence = adjustConfidenceForReplayability(baseConfidence, tw)

			// Compute import state and handle empty tests
			tw.ImportState = computeWorkflowImportState(tw)
			if tw.ImportState == StateSourceLinkedOnly {
				tw.EmptyReason = classifyEmptyReason(allSteps)
				warnings = append(warnings, fmt.Sprintf("test %q has 0 useful steps: %s", test.Name, tw.EmptyReason))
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
		// Data extraction / runtime capture steps.
		if step.Metadata == nil {
			step.Metadata = make(map[string]interface{})
		}
		step.Metadata["extraction_type"] = sem.Action
		if sem.ResultVar != "" {
			step.Metadata["result_var"] = sem.ResultVar
			// Also carry in Target so the executor can look up varName easily.
			if step.Target == "" {
				step.Target = sem.ResultVar
			}
		}
		// Propagate capture-specific metadata from AST.
		if sem.Metadata != nil {
			for _, key := range []string{
				"runtime_var", "capture_source", "capture_method",
				"has_producer", "attribute_name", "json_path", "response_var",
			} {
				if v, ok := sem.Metadata[key]; ok {
					step.Metadata[key] = v
				}
			}
		}
	case NodeNetworkRoute:
		// Network routing / interception steps — carry forward rich metadata from AST
		if step.Metadata == nil {
			step.Metadata = make(map[string]interface{})
		}
		step.Metadata["network_action"] = sem.Action
		step.Metadata["non_executable"] = true
		step.Metadata["reason_code"] = string(ReasonFrameworkRuntimeRequired)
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
	case NodeFrameworkRuntime:
		// Framework runtime steps (multi_context, repo_runtime_required, etc.) — carry all
		// metadata set by makePreservedHelperStep / the AST parser so the executor can
		// dispatch on capability and find raw_source / helper_label / repo_dir.
		if step.Metadata == nil {
			step.Metadata = make(map[string]interface{})
		}
		for k, v := range sem.Metadata {
			step.Metadata[k] = v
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
		// Runtime capture steps keep their specific type so the executor can
		// dispatch to the right captur/extract handler.
		switch action {
		case "textContent", "innerText":
			return "capture_text"
		case "inputValue":
			return "capture_value"
		case "getAttribute":
			return "capture_attribute"
		case "extract_json":
			return "extract_json"
		}
		return "extract"
	case NodeWait:
		return "wait"
	case NodeScreenshot:
		return "screenshot"
	case NodeHelperCall:
		return "helper_call"
	case NodeNetworkRoute:
		return "network_route"
	case NodeFrameworkRuntime:
		return "framework_runtime_required"
	case NodeUIAction:
		// Normalise press → press_key so the stored type matches the executor's handler.
		if action == "press" {
			return "press_key"
		}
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
	case NodeFrameworkRuntime:
		return "framework_runtime"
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

// computeWorkflowImportState determines the replayability state of a test.
func computeWorkflowImportState(tw TestWorkflow) ImportState {
	usefulSteps := 0
	hasConfigOrAuthGap := false
	hasRuntimeVarNoProducer := false
	hasRepoRuntime := false
	for _, s := range tw.Steps {
		if s.Type == "unresolved_helper" {
			continue // truly unresolvable — doesn't count as useful
		}
		usefulSteps++
		if s.Type == "framework_runtime_required" {
			if cap, _ := s.Metadata["capability"].(string); cap == "repo_runtime_required" {
				hasRepoRuntime = true
			}
		}
	}
	for _, dep := range tw.UnresolvedDeps {
		if dep.Kind == "env_var" || dep.Kind == "auth_setup" {
			hasConfigOrAuthGap = true
		}
		if dep.Kind == "runtime_var" || dep.Kind == "unresolved_loop_var" {
			hasRuntimeVarNoProducer = true
		}
	}

	if usefulSteps == 0 {
		return StateSourceLinkedOnly
	}
	if hasConfigOrAuthGap {
		return StateNeedsConfig
	}
	if hasRuntimeVarNoProducer {
		return StatePartialImport
	}
	if len(tw.UnresolvedHelpers) > 0 {
		return StatePartialImport
	}
	// Tests with Playwright framework-runtime patterns (page.route(), browser.newContext(),
	// context.newPage(), page.waitForResponse(), etc.) or repo_runtime_required steps
	// can still run — just not as native step-by-step replay.
	// Return StateRepoRuntime so they are not shown as broken imports.
	// If no repo is available (RepoDir==""), fall back to StatePartialImport since
	// there is no CLI fallback path.
	if len(tw.UnsupportedPatterns) > 0 || hasRepoRuntime {
		if tw.RepoDir != "" {
			return StateRepoRuntime
		}
		return StatePartialImport
	}
	if tw.Confidence >= 80 || tw.Confidence == 0 {
		return StateFullyImported
	}
	return StatePartialImport
}

// validateRuntimeVarProducers scans assertion step values for {{varName}} placeholders
// and checks that each has a producer step (capture_text, capture_value, capture_attribute,
// extract_json) earlier in the steps list. Missing producers are returned as UnresolvedDependency
// entries so the test can be flagged as partial rather than fully runnable.
func validateRuntimeVarProducers(steps []models.TestStep, sourceFile string) []UnresolvedDependency {
	availableVars := map[string]bool{}
	seen := map[string]bool{}
	var deps []UnresolvedDependency
	rtVarRe := regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)

	for _, step := range steps {
		// Register any runtime variable produced by this step.
		if rv, ok := step.Metadata["runtime_var"].(string); ok && rv != "" {
			availableVars[rv] = true
		}
		if rv, ok := step.Metadata["result_var"].(string); ok && rv != "" {
			availableVars[rv] = true
		}
		// Also treat the step Target as a produced var for capture steps.
		if isCaptureStep(step.Type) && step.Target != "" {
			availableVars[step.Target] = true
		}

		// Check assertion values for unresolved {{varName}} references.
		if step.Value == "" {
			continue
		}
		for _, m := range rtVarRe.FindAllStringSubmatch(step.Value, -1) {
			varName := m[1]
			key := "runtime_var:" + varName
			if seen[key] || availableVars[varName] {
				continue
			}
			seen[key] = true
			deps = append(deps, UnresolvedDependency{
				Kind:       "runtime_var",
				Name:       varName,
				SourceFile: sourceFile,
				Reason:     "assertion references {{" + varName + "}} but no capture/extract producer step was found",
			})
		}
	}
	return deps
}

// neutralizeUnresolvedLoopSteps finds fill/type steps whose Value contains a
// {{varName}} placeholder with no runtime producer and no DataDriven.Injected entry.
// Narrows to value-bearing text-input actions only — the step types that would
// literally type the placeholder string into the page.
// Matching steps are changed to "unresolved_helper" so the executor skips them.
func neutralizeUnresolvedLoopSteps(steps []models.TestStep, test SemanticTest) ([]models.TestStep, []UnresolvedDependency) {
	rtVarRe := regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)

	available := map[string]bool{}
	for _, s := range steps {
		if rv, ok := s.Metadata["runtime_var"].(string); ok && rv != "" {
			available[rv] = true
		}
		if rv, ok := s.Metadata["result_var"].(string); ok && rv != "" {
			available[rv] = true
		}
	}
	injectedVars := map[string]bool{}
	if test.DataDriven != nil {
		for k := range test.DataDriven.Injected {
			injectedVars[k] = true
		}
	}

	textInputTypes := map[string]bool{"fill": true, "type": true}

	var deps []UnresolvedDependency
	for i, step := range steps {
		if !textInputTypes[step.Type] || step.Value == "" {
			continue
		}
		for _, m := range rtVarRe.FindAllStringSubmatch(step.Value, -1) {
			varName := m[1]
			if available[varName] || injectedVars[varName] {
				continue
			}
			steps[i].Type = "unresolved_helper"
			steps[i].Description = fmt.Sprintf(
				"Skipped: loop variable {{%s}} has no resolved data source (re-import after fixing test-data export)", varName)
			deps = append(deps, UnresolvedDependency{
				Kind:       "unresolved_loop_var",
				Name:       varName,
				SourceFile: test.SourceFile,
				Reason:     fmt.Sprintf("step value contains {{%s}} but no data source exists", varName),
			})
			break
		}
	}
	return steps, deps
}

// isCaptureStep returns true for step types that produce a runtime variable.
func isCaptureStep(stepType string) bool {
	switch stepType {
	case "capture_text", "capture_value", "capture_attribute", "extract_json":
		return true
	}
	return false
}

// detectStepVariableDeps flags env/template references that still require
// configuration before replay can succeed.
func detectStepVariableDeps(steps []models.TestStep, sourceFile string) []UnresolvedDependency {
	seen := map[string]bool{}
	var deps []UnresolvedDependency
	tplRe := regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	envRe := regexp.MustCompile(`process\.env\.([A-Za-z_][A-Za-z0-9_]*)`)

	for _, step := range steps {
		text := strings.Join([]string{step.URL, step.Value, step.Target, step.Description}, " ")
		for _, m := range tplRe.FindAllStringSubmatch(text, -1) {
			name := m[1]
			key := "env:" + name
			if seen[key] {
				continue
			}
			seen[key] = true
			deps = append(deps, UnresolvedDependency{
				Kind:       "env_var",
				Name:       name,
				SourceFile: sourceFile,
				Reason:     "template variable requires runtime value",
			})
		}
		for _, m := range envRe.FindAllStringSubmatch(text, -1) {
			name := m[1]
			key := "env:" + name
			if seen[key] {
				continue
			}
			seen[key] = true
			deps = append(deps, UnresolvedDependency{
				Kind:       "env_var",
				Name:       name,
				SourceFile: sourceFile,
				Reason:     "process.env reference requires configuration",
			})
		}
	}

	return deps
}

// adjustConfidenceForReplayability lowers confidence when import artifacts
// suggest a test cannot be replayed as-is.
func adjustConfidenceForReplayability(base int, tw TestWorkflow) int {
	score := base

	if len(tw.Steps) == 0 {
		score -= 60
	}

	for _, dep := range tw.UnresolvedDeps {
		switch dep.Kind {
		case "fixture":
			score -= 20
		case "helper":
			score -= 12
		case "wrapper_pattern":
			score -= 10
		case "framework_runtime_pattern":
			// Can still run via Playwright CLI — minor penalty only
			score -= 3
		case "env_var":
			score -= 8
		case "auth_setup":
			score -= 15
		case "runtime_var":
			// Missing producer for a runtime variable — assertion can't be fully verified.
			score -= 10
		default:
			score -= 5
		}
	}

	if len(tw.UnsupportedPatterns) > 0 {
		// Framework-runtime patterns: test runs via CLI, small penalty
		score -= 3
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	return score
}

// classifyEmptyReason determines why a test ended up with no useful steps.
func classifyEmptyReason(allSteps []SemanticStep) EmptyTestReason {
	if len(allSteps) == 0 {
		return EmptyNoSteps
	}

	allHelpers := true
	for _, s := range allSteps {
		if s.NodeType != NodeHelperCall {
			allHelpers = false
			break
		}
	}
	if allHelpers {
		return EmptyAllHelpers
	}

	return EmptyNoSteps
}

// ─── Test Classification ───────────────────────────────────────

// classifyTestNature determines the classification and unsupported patterns of a test.
// networkRouteActions and frameworkRuntimeActions come from the active adapter so
// Playwright-specific API names never appear in Selenium import output.
func classifyTestNature(steps []models.TestStep, semanticSteps []SemanticStep, networkRouteActions, frameworkRuntimeActions map[string]string) (TestClassification, []string) {
	hasUI := false
	hasAPI := false
	hasNetwork := false
	hasFrameworkRuntime := false
	var unsupported []string
	seen := make(map[string]bool)

	for _, s := range steps {
		switch s.Type {
		case "navigate", "click", "fill", "check", "uncheck", "hover", "selectOption",
			"dblclick", "press", "type", "focus", "clear", "screenshot", "js_eval", "page_eval":
			hasUI = true
		case "api":
			hasAPI = true
		case "network_route":
			hasNetwork = true
			if label, ok := networkRouteActions[s.Action]; ok && !seen[label] {
				unsupported = append(unsupported, label)
				seen[label] = true
			}
		case "framework_runtime_required":
			hasFrameworkRuntime = true
			if label, ok := frameworkRuntimeActions[s.Action]; ok && !seen[label] {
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
		if sem.NodeType == NodeFrameworkRuntime {
			hasFrameworkRuntime = true
			if label, ok := frameworkRuntimeActions[sem.Action]; ok && !seen[label] {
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
	if hasFrameworkRuntime {
		return ClassificationCompatibilityRuntime, unsupported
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

// isMeaningfulStep returns false for setup artifacts that should not appear
// in the visible step list.
//
// Suppressed:
//   - network_route/new_context — browser/request context creation from beforeEach
//     or fixtures; this is Playwright setup machinery, not a user action.
//   - assert steps with no selector, target, or value — blank assertions where the
//     subject could not be resolved during import (e.g. "Assert to be").
func hasNavigateStep(steps []models.TestStep) bool {
	for _, s := range steps {
		if s.Type == "navigate" {
			return true
		}
	}
	return false
}

func isMeaningfulStep(step models.TestStep) bool {
	if step.Type == "network_route" && step.Action == "new_context" {
		return false
	}
	if (step.Type == "assert" || strings.HasPrefix(step.Type, "assert")) &&
		step.Selector == "" && step.Target == "" && step.Value == "" {
		return false
	}
	return true
}

// buildPOMLabel derives a human-readable step label from a POM method call string.
// e.g. action="click", selector="homePage.productId(productId)" → "Click product id (from setup data)"
func buildPOMLabel(action, selector string) string {
	// Strip argument list: "homePage.productId(productId)" → "homePage.productId"
	clean := selector
	if idx := strings.Index(clean, "("); idx != -1 {
		clean = clean[:idx]
	}
	// Extract method name after last dot
	method := clean
	if dot := strings.LastIndex(clean, "."); dot >= 0 {
		method = clean[dot+1:]
	}
	// Convert camelCase to words: "productId" → "product id"
	re := regexp.MustCompile(`([a-z])([A-Z])`)
	label := strings.ToLower(re.ReplaceAllString(method, "${1} ${2}"))
	if action != "" {
		return strings.ToUpper(action[:1]) + action[1:] + " " + label + " (from setup data)"
	}
	return strings.ToUpper(label[:1]) + label[1:] + " (from setup data)"
}

// resolvePOMSelector takes a POM-style selector string (e.g. "homePage.addToCart"
// or "homePage.productId(productId)") and looks it up in the cross-file classFields
// map. Returns the resolved CSS/role selector, or "" if not found.
func resolvePOMSelector(selector string, classFields map[string]map[string]parser.ASTClassField) string {
	// Strip a trailing factory call suffix: homePage.productId(productId) → homePage.productId
	clean := selector
	if idx := strings.Index(clean, "("); idx != -1 {
		clean = clean[:idx]
	}

	parts := strings.SplitN(clean, ".", 2)
	if len(parts) != 2 {
		return ""
	}
	// parts[0] = instance variable name (e.g. "homePage"), parts[1] = field name (e.g. "addToCart")
	fieldName := parts[1]

	// Try to match any class whose fields include fieldName.
	// We don't know which class "homePage" corresponds to at this stage
	// so we search all classes for the field name.
	for _, fields := range classFields {
		if f, ok := fields[fieldName]; ok && f.Selector != "" {
			return f.Selector
		}
	}
	return ""
}
