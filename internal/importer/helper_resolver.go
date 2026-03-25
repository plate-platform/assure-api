package importer

import (
	"fmt"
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
	return total / len(steps)
}
