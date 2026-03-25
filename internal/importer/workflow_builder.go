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
					step := models.TestStep{
						StepNumber:  i + 1,
						Type:        "unresolved_helper",
						Action:      sem.Action,
						Description: desc,
						Target:      sem.Target,
						Value:       sem.Value,
						Selector:    sem.Selector,
						Metadata: map[string]interface{}{
							"unresolved":  true,
							"helper_call": sem.Action,
							"import_note": "Helper method could not be resolved. The underlying page-object steps were not found during import.",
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
				step.Metadata["provenance"] = map[string]interface{}{
					"source_file":     sem.Provenance.SourceFile,
					"class_name":      sem.Provenance.ClassName,
					"method_name":     sem.Provenance.MethodName,
					"extraction_path": sem.Provenance.ExtractionPath,
					"stage":           sem.Provenance.Stage,
				}
				step.Metadata["confidence"] = sem.Confidence.Score
				step.Metadata["confidence_reason"] = sem.Confidence.Reason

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
		if step.URL != "" && strings.HasPrefix(step.URL, "/") && baseURL != "" {
			step.URL = strings.TrimRight(baseURL, "/") + step.URL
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
	case NodeWait:
		return "wait"
	case NodeScreenshot:
		return "screenshot"
	case NodeHelperCall:
		return "helper_call"
	case NodeUIAction:
		if action != "" {
			return action
		}
		return "click"
	default:
		return "click"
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
	for _, s := range steps {
		switch s.Type {
		case "api":
			hasAPI = true
		case "navigate", "click", "fill", "check", "hover", "selectOption",
			"dblclick", "press", "type", "focus", "clear", "screenshot":
			hasUI = true
		case "assert":
			// Assertions don't determine type
		}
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
	for _, s := range tw.Steps {
		if s.Type != "unresolved_helper" {
			usefulSteps++
		}
	}

	if usefulSteps == 0 {
		return StateSourceLinkedOnly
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
