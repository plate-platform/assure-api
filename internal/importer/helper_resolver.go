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
// standaloneHelpers provides steps for top-level function calls imported
// from helper files (e.g. createDefaultTodos(page)); pass nil to skip.
func ResolveHelpers(model *SemanticModel, fixtures *FixtureMap, standaloneHelpers *StandaloneHelperMap, framework string) (*SemanticModel, []string) {
	var warnings []string

	for si := range model.Suites {
		suite := &model.Suites[si]

		// Resolve helpers in beforeEach
		suite.BeforeEach = resolveStepList(suite.BeforeEach, fixtures, standaloneHelpers, framework, &warnings)

		// Resolve helpers in afterEach
		suite.AfterEach = resolveStepList(suite.AfterEach, fixtures, standaloneHelpers, framework, &warnings)

		// Resolve helpers in each test
		for ti := range suite.Tests {
			test := &suite.Tests[ti]
			test.Steps = resolveStepList(test.Steps, fixtures, standaloneHelpers, framework, &warnings)
		}
	}

	// Also resolve global hooks
	model.GlobalBeforeEach = resolveStepList(model.GlobalBeforeEach, fixtures, standaloneHelpers, framework, &warnings)
	model.GlobalAfterEach = resolveStepList(model.GlobalAfterEach, fixtures, standaloneHelpers, framework, &warnings)

	return model, warnings
}

// resolveStepList processes a list of semantic steps, expanding helper
// calls into inline steps where possible.
func resolveStepList(steps []SemanticStep, fixtures *FixtureMap, standaloneHelpers *StandaloneHelperMap, framework string, warnings *[]string) []SemanticStep {
	var resolved []SemanticStep

	for _, step := range steps {
		if step.NodeType != NodeHelperCall {
			resolved = append(resolved, step)
			continue
		}

		// unresolved_locator steps are already marked with a locator-specific message;
		// they are NOT helper method calls so skip all resolution attempts for them.
		if isLocatorRef, _ := step.Metadata["is_locator_ref"].(bool); isLocatorRef {
			resolved = append(resolved, step)
			continue
		}

		// Parse the helper call: Action is either "funcName" (standalone) or "obj.method" (POM).
		parts := strings.SplitN(step.Action, ".", 2)

		// Standalone function call (no dot): e.g. createDefaultTodos(page).
		// Try to resolve from cross-file helper map before giving up.
		if len(parts) == 1 && standaloneHelpers != nil {
			if astSteps, ok := standaloneHelpers.Functions[parts[0]]; ok && len(astSteps) > 0 {
				params := standaloneHelpers.Params[parts[0]]
				// step.Value contains the comma-separated resolved call arguments.
				inlined := inlineStandaloneSteps(astSteps, parts[0], params, step.Value)
				resolved = append(resolved, inlined...)
				continue
			}
			// Definition was found by the AST parser but produced 0 translatable steps.
			// Preserve as framework_runtime_required — the helper exists, it just can't
			// be decomposed into native Assure actions.
			if standaloneHelpers.FoundFunctions[parts[0]] {
				*warnings = append(*warnings, fmt.Sprintf("helper %s(): found but 0 translatable steps — preserved as framework_runtime_required", parts[0]))
				resolved = append(resolved, makePreservedHelperStep(step, parts[0], "", framework))
				continue
			}
		}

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

		if !found {
			// Method definition genuinely not found — keep as unresolved helper_call.
			reason := "method_not_found"
			if !fixtured {
				reason = "fixture_not_found"
			}
			*warnings = append(*warnings, fmt.Sprintf("helper %s.%s(): class %q method not found", objectName, methodName, className))
			if step.Metadata == nil {
				step.Metadata = map[string]interface{}{}
			}
			step.Metadata["unresolved_reason"] = reason
			resolved = append(resolved, step)
		} else {
			// Method definition was found but has 0 extractable steps.
			// Preserve as framework_runtime_required — the helper exists, it just can't
			// be decomposed into native Assure actions.
			*warnings = append(*warnings, fmt.Sprintf("helper %s.%s(): method body has 0 extractable steps — preserved as framework_runtime_required", objectName, methodName))
			resolved = append(resolved, makePreservedHelperStep(step, objectName+"."+methodName, "", framework))
		}
	}

	return resolved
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

// inlineStandaloneSteps converts AST steps from a top-level standalone helper
// function (e.g. createDefaultTodos) into SemanticSteps with appropriate provenance.
func inlineStandaloneSteps(astSteps []parser.ASTStep, funcName string, params []string, callArgs string) []SemanticStep {
	// Build param→arg substitution map from the comma-separated callArgs string.
	// callArgs is produced by the AST parser as resolveValue() of each argument,
	// e.g. "{{page}}, 3" for checkNumberOfTodosInLocalStorage(page, 3).
	argList := splitArgs(callArgs)
	argMap := make(map[string]string, len(params))
	for i, p := range params {
		if i < len(argList) {
			argMap[p] = argList[i]
		}
	}

	var result []SemanticStep
	for _, s := range astSteps {
		// Substitute {{paramName}} placeholders with actual call argument values.
		if len(argMap) > 0 {
			s = substituteParams(s, argMap)
		}
		sem := classifyInlinedStep(s)
		sem.Provenance = StepProvenance{
			MethodName:     funcName,
			ExtractionPath: []string{"spec", "standalone_helper", funcName},
			Stage:          "helper_resolver",
		}
		sem.Confidence = StepConfidence{Score: 90, Reason: fmt.Sprintf("resolved from standalone helper %s()", funcName)}
		if sem.Description == "" {
			sem.Description = fmt.Sprintf("%s() → %s", funcName, sem.Action)
		}
		result = append(result, sem)
	}
	return result
}

// substituteParams replaces {{paramName}} placeholders in an ASTStep's
// string fields with the resolved call argument values.
func substituteParams(s parser.ASTStep, argMap map[string]string) parser.ASTStep {
	repl := func(v string) string {
		for param, arg := range argMap {
			v = strings.ReplaceAll(v, "{{"+param+"}}", arg)
		}
		return v
	}
	s.Value = repl(s.Value)
	s.Selector = repl(s.Selector)
	s.URL = repl(s.URL)
	s.Target = repl(s.Target)
	s.Description = repl(s.Description)
	if s.Metadata != nil {
		newMeta := make(map[string]interface{}, len(s.Metadata))
		for k, v := range s.Metadata {
			if sv, ok := v.(string); ok {
				newMeta[k] = repl(sv)
			} else {
				newMeta[k] = v
			}
		}
		s.Metadata = newMeta
	}
	return s
}

// splitArgs splits a comma-separated argument string, trimming whitespace.
func splitArgs(args string) []string {
	if args == "" {
		return nil
	}
	parts := strings.Split(args, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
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

// makePreservedHelperStep creates a framework_runtime_required SemanticStep for
// a helper that was found (definition exists) but could not be translated into
// native Assure steps. callerLabel is the call expression string shown in the UI.
func makePreservedHelperStep(original SemanticStep, callerLabel, rawSource, framework string) SemanticStep {
	if framework == "" {
		framework = "playwright"
	}
	meta := make(map[string]interface{})
	// Carry over existing metadata (e.g. raw_source from the AST parser).
	for k, v := range original.Metadata {
		meta[k] = v
	}
	meta["runtime_framework"] = framework
	meta["framework"] = framework // backwards compat
	meta["capability"] = "repo_runtime_required"
	if rawSource != "" {
		meta["raw_source"] = rawSource
	} else if original.Description != "" {
		meta["raw_source"] = original.Description
	}
	meta["helper_label"] = callerLabel
	return SemanticStep{
		NodeType:    NodeFrameworkRuntime,
		Action:      "repo_runtime_required",
		Target:      callerLabel,
		Description: fmt.Sprintf("Helper %s — will run via %s runtime from the original repo. Native translation not available.", callerLabel, framework),
		Metadata:    meta,
		Provenance:  original.Provenance,
		Confidence: StepConfidence{
			Score:  70,
			Reason: fmt.Sprintf("helper %s found but not natively translatable — runs via %s runtime", callerLabel, framework),
		},
	}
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
	case "js_eval":
		sem.NodeType = NodeUIAction
	case "page_eval":
		sem.NodeType = NodeUIAction
	case "code_exec":
		sem.NodeType = NodeUIAction
	case "framework_runtime_required":
		sem.NodeType = NodeFrameworkRuntime
		if sem.Metadata == nil {
			sem.Metadata = map[string]interface{}{}
		}
		for k, v := range s.Metadata {
			sem.Metadata[k] = v
		}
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
		reason := "method_not_resolved"
		if s.Metadata != nil {
			if v, ok := s.Metadata["unresolved_reason"].(string); ok && v != "" {
				reason = v
			}
		}
		parts := strings.SplitN(s.Action, ".", 2)
		if len(parts) == 2 {
			unresolved = append(unresolved, UnresolvedHelper{
				ObjectName: parts[0],
				MethodName: parts[1],
				Reason:     reason,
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
