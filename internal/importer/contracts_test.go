package importer

import (
	"testing"

	"github.com/plate-platform/assure-api/internal/models"
)

// ─── Contract Invariant Tests ──────────────────────────────────
//
// These invariants must hold for every adapter's output. Call
// RunContractChecks at the end of every adapter integration test.
//
// Invariant 1: no blank "setup" placeholders reach the visible step list
// Invariant 2: no raw POM selectors survive into the visible step list
// Invariant 3: no setup-only artifacts (network_route, new_context) survive
// Invariant 4: framework_runtime steps carry at least one provenance key
// Invariant 5: classified/runtime-dependent steps carry a stable reason_code
// Invariant 6: every visible step has a non-empty Action or Type

// stepTypesRequiringReasonCode is the full set of step types whose execution
// classification depends on a reason_code. This includes unresolved types AND
// any fallback/runtime-classified step that semantic anchors can count.
var stepTypesRequiringReasonCode = map[string]bool{
	"unresolved_helper":          true,
	"unresolved_locator":         true,
	"framework_runtime_required": true,
	"helper_call":                true,
}

// RunContractChecks runs all adapter-output invariants against a slice of workflows.
// Call this at the end of every adapter integration test.
func RunContractChecks(t *testing.T, workflows []Workflow) {
	t.Helper()
	for _, wf := range workflows {
		for _, tw := range wf.Tests {
			for i, step := range tw.Steps {
				checkNoBlankSetupStep(t, tw.Name, i, step)
				checkNoRawPOMSelector(t, tw.Name, i, step)
				checkNoSetupArtifact(t, tw.Name, i, step)
				checkFrameworkRuntimeHasProvenance(t, tw.Name, i, step)
				checkClassifiedStepHasReasonCode(t, tw.Name, i, step)
				checkVisibleStepHasSemanticAction(t, tw.Name, i, step)
			}
		}
	}
}

// Invariant 1: no blank "Create new browser/request context" setup steps.
func checkNoBlankSetupStep(t *testing.T, testName string, idx int, step models.TestStep) {
	t.Helper()
	blankDescriptions := map[string]bool{
		"Create new browser context": true,
		"Create new page":            true,
		"Create new request context": true,
	}
	if blankDescriptions[step.Description] && step.Action == "" && step.Selector == "" {
		t.Errorf("[%s] step %d: blank setup placeholder leaked into visible steps (description=%q)",
			testName, idx, step.Description)
	}
}

// Invariant 2: no raw POM selector strings (e.g. "homePage.someMethod()") survive
// as live Selector values on a step that is not already flagged as unresolved.
func checkNoRawPOMSelector(t *testing.T, testName string, idx int, step models.TestStep) {
	t.Helper()
	if step.Type == "unresolved_locator" || step.Type == "unresolved_helper" {
		return // already flagged — contract 5 covers these
	}
	if step.SelectorType == "pom" && step.Selector != "" {
		t.Errorf("[%s] step %d: raw POM selector %q leaked into live Selector (selectorType=pom but step not marked unresolved)",
			testName, idx, step.Selector)
	}
}

// Invariant 3: setup-only artifact types must not appear in the visible step list.
// isMeaningfulStep in workflow_builder.go is supposed to filter these.
func checkNoSetupArtifact(t *testing.T, testName string, idx int, step models.TestStep) {
	t.Helper()
	artifactTypes := map[string]bool{
		"setup_info":    true,
		"network_route": true,
		"new_context":   true,
	}
	if artifactTypes[step.Type] {
		t.Errorf("[%s] step %d: setup artifact type=%q reached the visible step list — isMeaningfulStep should have filtered it",
			testName, idx, step.Type)
	}
}

// Invariant 4: steps with NodeType==framework_runtime must carry at least one
// provenance key so the CLI runner knows where to execute them.
func checkFrameworkRuntimeHasProvenance(t *testing.T, testName string, idx int, step models.TestStep) {
	t.Helper()
	if step.Type != "framework_runtime_required" {
		return
	}
	if step.Metadata == nil {
		t.Errorf("[%s] step %d (type=framework_runtime_required): nil metadata — missing provenance keys (repo_dir, spec_file)",
			testName, idx)
		return
	}
	hasProvenance := step.Metadata["repo_dir"] != nil || step.Metadata["spec_file"] != nil
	if !hasProvenance {
		t.Errorf("[%s] step %d (type=framework_runtime_required): missing provenance keys repo_dir/spec_file in metadata",
			testName, idx)
	}
}

// Invariant 5: every step whose classification depends on fallback/runtime behavior
// must carry a stable reason_code. Covers all types counted in semantic anchors.
func checkClassifiedStepHasReasonCode(t *testing.T, testName string, idx int, step models.TestStep) {
	t.Helper()
	if !stepTypesRequiringReasonCode[step.Type] {
		return
	}
	if step.Metadata == nil {
		t.Errorf("[%s] step %d (type=%s): classified step has nil metadata (no reason_code)",
			testName, idx, step.Type)
		return
	}
	code, ok := step.Metadata["reason_code"].(string)
	if !ok || code == "" {
		t.Errorf("[%s] step %d (type=%s): missing or empty reason_code in metadata",
			testName, idx, step.Type)
	}
}

// Invariant 6: every visible step must have a non-empty Action or a non-empty Type.
// A step with both empty cannot be rendered or counted meaningfully.
func checkVisibleStepHasSemanticAction(t *testing.T, testName string, idx int, step models.TestStep) {
	t.Helper()
	if step.Action == "" && step.Type == "" {
		t.Errorf("[%s] step %d: visible step has both empty Action and empty Type — cannot be rendered or compared",
			testName, idx)
	}
}

// ─── Self-tests for the contract helpers ───────────────────────

func TestContractChecks_PassOnCleanSteps(t *testing.T) {
	workflows := []Workflow{
		{
			SuiteName: "clean suite",
			Tests: []TestWorkflow{
				{
					Name: "clean test",
					Steps: []models.TestStep{
						{StepNumber: 1, Action: "click", Selector: "#btn", Type: ""},
						{StepNumber: 2, Action: "fill", Selector: "#input", Value: "hello"},
						{StepNumber: 3, Action: "assert_visible", Selector: "#result"},
					},
				},
			},
		},
	}
	RunContractChecks(t, workflows)
}

func TestContractChecks_DetectsMissingReasonCode(t *testing.T) {
	// unresolved_locator without reason_code must be caught by invariant 5
	step := models.TestStep{
		StepNumber: 1,
		Type:       "unresolved_locator",
		Action:     "click",
		Metadata: map[string]interface{}{
			"unresolved":  true,
			"import_note": "POM could not be resolved",
			// reason_code intentionally absent
		},
	}
	fakeT := &testing.T{}
	checkClassifiedStepHasReasonCode(fakeT, "test", 0, step)
	if !fakeT.Failed() {
		t.Error("expected invariant 5 to fail when reason_code is missing, but it passed")
	}
}

func TestContractChecks_PassWithReasonCode(t *testing.T) {
	step := models.TestStep{
		StepNumber: 1,
		Type:       "unresolved_locator",
		Action:     "click",
		Metadata: map[string]interface{}{
			"unresolved":  true,
			"import_note": "POM could not be resolved",
			"reason_code": string(ReasonPOMSelectorUnresolved),
		},
	}
	fakeT := &testing.T{}
	checkClassifiedStepHasReasonCode(fakeT, "test", 0, step)
	if fakeT.Failed() {
		t.Error("expected invariant 5 to pass when reason_code is present, but it failed")
	}
}

func TestContractChecks_DetectsRawPOMSelector(t *testing.T) {
	step := models.TestStep{
		StepNumber:   1,
		Action:       "click",
		Selector:     "homePage.addToCart",
		SelectorType: "pom",
		// Type is empty (not marked unresolved) — this is a leak
	}
	fakeT := &testing.T{}
	checkNoRawPOMSelector(fakeT, "test", 0, step)
	if !fakeT.Failed() {
		t.Error("expected invariant 2 to fail for raw POM selector, but it passed")
	}
}

func TestContractChecks_DetectsEmptyStep(t *testing.T) {
	step := models.TestStep{StepNumber: 1} // both Action and Type are empty
	fakeT := &testing.T{}
	checkVisibleStepHasSemanticAction(fakeT, "test", 0, step)
	if !fakeT.Failed() {
		t.Error("expected invariant 6 to fail for step with empty Action+Type, but it passed")
	}
}
