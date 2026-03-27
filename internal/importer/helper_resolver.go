package importer

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/parser"
)

// ─── Stage 4c: Helper Resolver ─────────────────────────────────
//
// Goal: Walk every test's semantic steps. When a HELPER_CALL step
// is found (e.g. loginPage.login()), attempt to resolve the
// method body via the FixtureMap and inline its concrete steps.
//
// If resolution fails, mark the test as partial and record
// the unresolved helper for UI display.
//
// Input:  SemanticModel + FixtureMap
// Output: Modified SemanticModel (helper calls replaced with concrete steps)

// ResolveHelpers processes the semantic model, inlining helper
// method calls where possible and recording unresolved helpers.
func ResolveHelpers(model *SemanticModel, fixtures *FixtureMap) (*SemanticModel, []string) {
	var warnings []string

	for si := range model.Suites {
		suite := &model.Suites[si]

		// Resolve helpers in beforeEach
		suite.BeforeEach = resolveStepList(suite.BeforeEach, fixtures, &warnings)

		// Resolve helpers in afterEach
		suite.AfterEach = resolveStepList(suite.AfterEach, fixtures, &warnings)

		// Resolve helpers in each test
		for ti := range suite.Tests {
			test := &suite.Tests[ti]
			test.Steps = resolveStepList(test.Steps, fixtures, &warnings)
		}
	}

	// Also resolve global hooks
	model.GlobalBeforeEach = resolveStepList(model.GlobalBeforeEach, fixtures, &warnings)
	model.GlobalAfterEach = resolveStepList(model.GlobalAfterEach, fixtures, &warnings)

	return model, warnings
}

// resolveStepList processes a list of semantic steps, expanding helper
// calls into inline steps where possible.
func resolveStepList(steps []SemanticStep, fixtures *FixtureMap, warnings *[]string) []SemanticStep {
	var resolved []SemanticStep

	for _, step := range steps {
		// ── Resolve POM field access steps: homePage.addToCart.click() ──
		// These are emitted by parse.js when it detects instanceName.fieldName.action()
		if step.SelectorType == "pom_field" || step.SelectorType == "pom_method" {
			if resolvedStep, ok := resolvePOMStep(step, fixtures, warnings); ok {
				resolved = append(resolved, resolvedStep)
				continue
			}
			// fallthrough: keep the step with pom_field/pom_method selectorType
			// so users at least see what was attempted
			resolved = append(resolved, step)
			continue
		}

		if step.NodeType != NodeHelperCall {
			resolved = append(resolved, step)
			continue
		}

		// Parse the helper call: Action is "objectName.methodName"
		parts := strings.SplitN(step.Action, ".", 2)
		if len(parts) != 2 {
			resolved = append(resolved, step)
			continue
		}
		objectName := parts[0]
		methodName := parts[1]

		// ── API request fixture detection ──
		// Patterns like apiRequest.post(url, body), request.get(url), etc.
		if isAPIRequestObject(objectName) {
			if apiStep, ok := resolveAPIRequestStep(step, objectName, methodName); ok {
				resolved = append(resolved, apiStep)
				continue
			}
		}

		// ── Response operation detection ──
		// Patterns like response.json(), response.status(), res.text(), etc.
		if isResponseObject(objectName) {
			if respStep, ok := resolveResponseStep(step, objectName, methodName); ok {
				resolved = append(resolved, respStep)
				continue
			}
		}

		// Try to resolve via fixture map: objectName → ClassName
		className, fixtured := fixtures.FixtureToClass[objectName]
		if !fixtured {
			// Try PascalCase heuristic
			className = toPascalCase(objectName)
		}

		key := className + "." + methodName
		astSteps, found := fixtures.ClassMethods[key]

		if found && len(astSteps) > 0 {
			// Inline the resolved steps
			inlined := inlineASTSteps(astSteps, objectName, methodName)
			resolved = append(resolved, inlined...)
			continue
		}

		// Resolution failed — keep as a marker step with helper_call type
		if !found {
			*warnings = append(*warnings, fmt.Sprintf("helper %s.%s(): class %q method not found", objectName, methodName, className))
		} else {
			*warnings = append(*warnings, fmt.Sprintf("helper %s.%s(): method body has 0 extractable steps", objectName, methodName))
		}
		resolved = append(resolved, step)
	}

	return resolved
}

// ── POM Field / Method Resolution ──────────────────────────────

// resolvePOMStep resolves a step with selectorType="pom_field" or "pom_method"
// into a concrete UIAction step by looking up the class field's selector via
// the FixtureMap's ClassFields index.
//
// For pom_field: selector="homePage.addToCart", action="click"
//
//	→ resolve homePage → HomePage, look up ClassFields["HomePage"]["addToCart"]
//
// For pom_method: selector="homePage.productId(someId)", action="click"
//
//	→ keep as a best-effort action with placeholder selector
func resolvePOMStep(step SemanticStep, fixtures *FixtureMap, warnings *[]string) (SemanticStep, bool) {
	isPOMField := step.SelectorType == "pom_field"

	// Extract instance name from metadata (most reliable) or parse from selector
	instanceName := ""
	fieldName := ""

	if isPOMField {
		if v, ok := step.Metadata["pom_instance"].(string); ok {
			instanceName = v
		}
		if v, ok := step.Metadata["pom_field"].(string); ok {
			fieldName = v
		}
		if instanceName == "" || fieldName == "" {
			// Fallback: parse "instanceName.fieldName" from selector
			parts := strings.SplitN(step.Selector, ".", 2)
			if len(parts) == 2 {
				instanceName, fieldName = parts[0], parts[1]
			}
		}
	} else {
		// pom_method: homePage.productId(someId).click()
		if v, ok := step.Metadata["pom_instance"].(string); ok {
			instanceName = v
		}
		if v, ok := step.Metadata["pom_method"].(string); ok {
			fieldName = v
		}
	}

	if instanceName == "" {
		return SemanticStep{}, false
	}

	// Resolve instance name → class name
	className, fixtured := fixtures.FixtureToClass[instanceName]
	if !fixtured {
		className = toPascalCase(instanceName)
	}

	if isPOMField {
		// Look up the field in ClassFields
		classFields, hasClass := fixtures.ClassFields[className]
		if hasClass {
			if field, hasField := classFields[fieldName]; hasField && field.Selector != "" {
				// Build a fully resolved UIAction step
				resolved := SemanticStep{
					NodeType:     step.NodeType,
					Action:       step.Action,
					Selector:     field.Selector,
					SelectorType: field.SelectorType,
					Value:        step.Value,
					Target:       fmt.Sprintf("%s.%s", instanceName, fieldName),
					Description:  buildResolvedPOMDesc(step.Action, instanceName, fieldName, field.Selector, step.Value),
					Provenance: StepProvenance{
						ClassName:      className,
						MethodName:     fieldName,
						ExtractionPath: []string{"spec", "pom_field", instanceName, fieldName},
						Stage:          "helper_resolver",
					},
					Confidence: StepConfidence{Score: 90, Reason: fmt.Sprintf("resolved POM field %s.%s → %s", className, fieldName, field.Selector)},
					Metadata:   step.Metadata,
				}
				return resolved, true
			}
		}
		// Class or field not found — emit warning and keep as-is
		*warnings = append(*warnings, fmt.Sprintf("POM field not resolved: %s.%s (class %q not in index or field missing)", instanceName, fieldName, className))
		return SemanticStep{}, false
	}

	// pom_method: we can't fully resolve without calling the factory, but we can
	// emit a best-effort step with a descriptive selector
	resolved := SemanticStep{
		NodeType:     step.NodeType,
		Action:       step.Action,
		Selector:     step.Selector, // keep original expression e.g. "homePage.productId(someId)"
		SelectorType: "pom_method",
		Value:        step.Value,
		Target:       fmt.Sprintf("%s.%s", instanceName, fieldName),
		Description:  step.Description,
		Provenance: StepProvenance{
			ClassName:      className,
			MethodName:     fieldName,
			ExtractionPath: []string{"spec", "pom_method", instanceName, fieldName},
			Stage:          "helper_resolver",
		},
		Confidence: StepConfidence{Score: 70, Reason: fmt.Sprintf("POM locator-factory %s.%s() — selector requires runtime args", className, fieldName)},
		Metadata:   step.Metadata,
	}
	return resolved, true
}

// buildResolvedPOMDesc creates a human-readable description for a resolved POM field step.
func buildResolvedPOMDesc(action, instanceName, fieldName, selector, value string) string {
	target := fmt.Sprintf("%s.%s (%s)", instanceName, fieldName, selector)
	switch action {
	case "click", "dblclick":
		return fmt.Sprintf("Click %s", target)
	case "fill", "type", "pressSequentially":
		return fmt.Sprintf("Fill %s with %q", target, value)
	case "selectOption":
		return fmt.Sprintf("Select %q in %s", value, target)
	case "check":
		return fmt.Sprintf("Check %s", target)
	case "uncheck":
		return fmt.Sprintf("Uncheck %s", target)
	case "hover":
		return fmt.Sprintf("Hover over %s", target)
	default:
		return fmt.Sprintf("%s on %s", action, target)
	}
}

// ── API Request Fixture Detection ──────────────────────────────

// isAPIRequestObject returns true if the object name is a known API
// request fixture (apiRequest, request, api, apiContext, etc.).
func isAPIRequestObject(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "apirequest", "request", "api", "apicontext", "apirequestcontext":
		return true
	}
	return false
}

// httpMethods maps method names to canonical HTTP verbs.
var httpMethods = map[string]string{
	"post":    "POST",
	"get":     "GET",
	"put":     "PUT",
	"patch":   "PATCH",
	"delete":  "DELETE",
	"head":    "HEAD",
	"options": "OPTIONS",
	"fetch":   "GET",
}

// resolveAPIRequestStep converts e.g. apiRequest.post(/users/login, body)
// into a proper NodeAPICall semantic step.
func resolveAPIRequestStep(step SemanticStep, objectName, methodName string) (SemanticStep, bool) {
	method, isHTTP := httpMethods[strings.ToLower(methodName)]
	if !isHTTP {
		return SemanticStep{}, false
	}

	// Extract URL and body from the step's existing fields or description.
	url := step.URL
	if url == "" {
		url = step.Value
	}
	if url == "" {
		url = extractURLFromDescription(step.Description)
	}

	apiStep := SemanticStep{
		NodeType:    NodeAPICall,
		Action:      "api_" + strings.ToLower(method),
		Method:      method,
		URL:         url,
		Body:        step.Body,
		Headers:     step.Headers,
		Value:       step.Value,
		Target:      fmt.Sprintf("%s %s", method, url),
		Description: fmt.Sprintf("API %s %s", method, url),
		Provenance: StepProvenance{
			SourceFile:     step.Provenance.SourceFile,
			ClassName:      "",
			MethodName:     "",
			ExtractionPath: []string{"spec", "fixture_api", objectName, methodName},
			Stage:          "helper_resolver",
		},
		Confidence: StepConfidence{
			Score:  85,
			Reason: fmt.Sprintf("resolved API fixture %s.%s() → %s", objectName, methodName, method),
		},
	}
	return apiStep, true
}

// extractURLFromDescription extracts a URL or path from a description string
// like "Call apiRequest.post(/users/login, {email: ...})".
func extractURLFromDescription(desc string) string {
	// Look for a path starting with /
	re := regexp.MustCompile(`\((/[^,)]+)`)
	if m := re.FindStringSubmatch(desc); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// ── Response Operation Detection ───────────────────────────────

// isResponseObject returns true if the object name refers to an API response.
func isResponseObject(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "response", "resp", "res", "apiresponse":
		return true
	}
	return false
}

// responseExtractionMethods maps response method calls to step types.
var responseExtractionMethods = map[string]string{
	"json":    "response_body",
	"text":    "response_body",
	"body":    "response_body",
	"status":  "response_status",
	"ok":      "response_status",
	"headers": "response_headers",
}

// resolveResponseStep converts e.g. response.json() into a data
// extraction step (EXTRACT_JSON, STORE response.body, etc.).
func resolveResponseStep(step SemanticStep, objectName, methodName string) (SemanticStep, bool) {
	stepType, known := responseExtractionMethods[strings.ToLower(methodName)]
	if !known {
		return SemanticStep{}, false
	}

	var nodeType SemanticNodeType
	var desc, action string

	switch stepType {
	case "response_status":
		// status() / ok() → assertion on the response status
		nodeType = NodeAssertion
		action = "assert_response_status"
		desc = "Assert API response status"
		if step.Value != "" {
			desc = fmt.Sprintf("Assert response status is %s", step.Value)
		}
	case "response_headers":
		nodeType = NodeDataExtraction
		action = "extract_headers"
		desc = "Extract response headers"
	default:
		// json() / text() / body() → data extraction, not a separate assertion
		nodeType = NodeDataExtraction
		action = "extract_json"
		if strings.ToLower(methodName) == "text" {
			action = "extract_text"
		}
		resultName := objectName
		if step.ResultVar != "" {
			resultName = step.ResultVar
		}
		desc = fmt.Sprintf("Store %s.body as JSON", resultName)
	}

	respStep := SemanticStep{
		NodeType:    nodeType,
		Action:      action,
		Value:       step.Value,
		Target:      objectName + "." + methodName + "()",
		Description: desc,
		ResultVar:   step.ResultVar,
		Provenance: StepProvenance{
			SourceFile:     step.Provenance.SourceFile,
			ExtractionPath: []string{"spec", "response_op", objectName, methodName},
			Stage:          "helper_resolver",
		},
		Confidence: StepConfidence{
			Score:  95,
			Reason: fmt.Sprintf("resolved response extraction %s.%s()", objectName, methodName),
		},
	}
	return respStep, true
}

// inlineASTSteps converts AST steps from a helper method body
// into SemanticSteps.
func inlineASTSteps(astSteps []parser.ASTStep, objectName, methodName string) []SemanticStep {
	var result []SemanticStep

	for _, s := range astSteps {
		sem := classifyInlinedStep(s)
		// Set provenance to show this came from a POM/helper class
		sem.Provenance = StepProvenance{
			ClassName:      toPascalCase(objectName),
			MethodName:     methodName,
			ExtractionPath: []string{"spec", "fixture", "POM", methodName},
			Stage:          "helper_resolver",
		}
		sem.Confidence = StepConfidence{Score: 90, Reason: "resolved from POM class method"}
		// Prefix description to show provenance
		if sem.Description == "" {
			sem.Description = fmt.Sprintf("%s.%s() → %s", objectName, methodName, sem.Action)
		}
		result = append(result, sem)
	}

	return result
}

// classifyInlinedStep maps an AST step from a helper method to a
// SemanticStep, handling the "this.page" → "page" rewrite.
func classifyInlinedStep(s parser.ASTStep) SemanticStep {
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
	}

	switch s.Type {
	case "navigate":
		sem.NodeType = NodeNavigation
	case "api":
		sem.NodeType = NodeAPICall
		sem.Method = strings.ToUpper(s.Method)
	case "assert":
		sem.NodeType = NodeAssertion
	case "wait":
		sem.NodeType = NodeWait
	case "screenshot":
		sem.NodeType = NodeScreenshot
	case "helper_call":
		sem.NodeType = NodeHelperCall
	default:
		sem.NodeType = NodeUIAction
	}

	return sem
}

// CollectUnresolvedHelpers examines a test's steps after resolution
// and returns any remaining helper_call steps that weren't inlined.
func CollectUnresolvedHelpers(steps []SemanticStep) []UnresolvedHelper {
	var unresolved []UnresolvedHelper
	for _, s := range steps {
		if s.NodeType != NodeHelperCall {
			continue
		}
		parts := strings.SplitN(s.Action, ".", 2)
		if len(parts) == 2 {
			unresolved = append(unresolved, UnresolvedHelper{
				ObjectName: parts[0],
				MethodName: parts[1],
				Reason:     "method_not_resolved",
			})
		}
	}
	return unresolved
}

// ComputeConfidence calculates an import confidence score (0-100)
// using per-step confidence scores when available, falling back to
// resolved-vs-unresolved ratio.
// If the first step is an unresolved helper (blocking setup position),
// confidence is capped at 40 since the test cannot execute.
func ComputeConfidence(steps []SemanticStep) int {
	if len(steps) == 0 {
		return 0
	}
	total := 0
	hasPerStep := false
	for _, s := range steps {
		if s.Confidence.Score > 0 {
			hasPerStep = true
			total += s.Confidence.Score
		} else if s.NodeType == NodeHelperCall {
			total += 0 // unresolved = 0 confidence
		} else {
			total += 100 // concrete step with no explicit score = 100
		}
	}
	_ = hasPerStep
	score := total / len(steps)

	// Cap confidence when first step is an unresolved helper — the test
	// cannot start execution, so it should never show as "high".
	if steps[0].NodeType == NodeHelperCall && score > 40 {
		score = 40
	}

	return score
}
