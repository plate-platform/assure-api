package services

import (
	"context"
	"testing"
	"time"

	"github.com/plate-platform/assure-api/internal/costreporter"
)

// The Phase 7.5/C wrapping strategy assumes Go's context-value chain
// survives `context.WithTimeout` / `WithCancel` / `WithDeadline`. The deep
// AI calls inside BrowserbaseService.ExecuteAutonomously look like:
//
//	aiCtx, aiCancel := context.WithTimeout(ctx, 60*time.Second)
//	defer aiCancel()
//	resp, _, err := s.callAIWithUsage(aiCtx, ...)
//
// If WithTimeout stripped values, our project_id/run_id wraps in the API
// handlers would be wasted — the AIService methods would see an empty
// CostContext. This is a stable Go contract (since context was added in
// 1.7), but worth pinning because the failure mode is silent: events
// would land in cost-api with empty project_id and no obvious error.
func TestCostContext_SurvivesContextWithTimeout(t *testing.T) {
	root := costreporter.NewContext(context.Background(), costreporter.CostContext{
		ProjectID: "proj-from-handler",
		RunID:     "run-from-handler",
	})

	// Simulate the autonomous executor adding a per-AI-call timeout.
	aiCtx, cancel := context.WithTimeout(root, time.Second)
	defer cancel()

	got := costreporter.FromContext(aiCtx)
	if got.ProjectID != "proj-from-handler" {
		t.Errorf("ProjectID lost through WithTimeout: got %q, want proj-from-handler", got.ProjectID)
	}
	if got.RunID != "run-from-handler" {
		t.Errorf("RunID lost through WithTimeout: got %q, want run-from-handler", got.RunID)
	}
}

func TestCostContext_SurvivesContextWithCancel(t *testing.T) {
	// ExecuteAutonomous goroutine uses bgCtx := context.WithCancel(...) for
	// the stop-button hookup. Same propagation contract.
	root := costreporter.NewContext(context.Background(), costreporter.CostContext{
		ProjectID: "proj-1",
		RunID:     "run-1",
	})

	derived, cancel := context.WithCancel(root)
	defer cancel()

	got := costreporter.FromContext(derived)
	if got.ProjectID != "proj-1" || got.RunID != "run-1" {
		t.Errorf("CostContext lost through WithCancel: %+v", got)
	}
}

func TestCostContext_HandlerWrapPlusAIServiceSubmodule(t *testing.T) {
	// End-to-end shape test: handler wraps ctx with project_id + run_id,
	// AIService method overlays its submodule via withSubmodule, and a
	// downstream context.WithTimeout (mimicking the deep AI calls) sees
	// all three fields populated. This is the full propagation chain.
	handlerCtx := costreporter.NewContext(context.Background(), costreporter.CostContext{
		ProjectID: "proj-end-to-end",
		RunID:     "run-end-to-end",
	})

	// AIService method body.
	aiServiceCtx := withSubmodule(handlerCtx, subSelfHealing)

	// Deep call's per-call timeout (e.g. line 2688 in browserbase.go).
	deepCtx, cancel := context.WithTimeout(aiServiceCtx, time.Second)
	defer cancel()

	got := costreporter.FromContext(deepCtx)
	if got.ProjectID != "proj-end-to-end" {
		t.Errorf("ProjectID = %q, want proj-end-to-end", got.ProjectID)
	}
	if got.RunID != "run-end-to-end" {
		t.Errorf("RunID = %q, want run-end-to-end", got.RunID)
	}
	if got.Submodule != subSelfHealing {
		t.Errorf("Submodule = %q, want %q", got.Submodule, subSelfHealing)
	}
}

func TestCostContext_BackgroundContextDoesNotInheritValues(t *testing.T) {
	// Sanity: a fresh context.Background() inside a deep call would WIPE
	// our values. This is what would happen if a method incorrectly used
	// `context.Background()` instead of the passed ctx. The test exists to
	// pin this as a regression check — there used to be three sites in
	// browserbase.go that did exactly this (`context.WithTimeout(context.Background(), ...)`)
	// before the call sites at lines 2864, 3080, and 5497 were converted to
	// derive from the enclosing ctx.
	root := costreporter.NewContext(context.Background(), costreporter.CostContext{
		ProjectID: "proj-1",
		RunID:     "run-1",
	})

	wrongCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	got := costreporter.FromContext(wrongCtx)
	if got.ProjectID != "" || got.RunID != "" {
		t.Errorf("context.Background() leaked values: %+v", got)
	}

	// And confirm the value DID survive on the correct path for comparison.
	rightCtx, cancelR := context.WithTimeout(root, time.Second)
	defer cancelR()
	if costreporter.FromContext(rightCtx).ProjectID != "proj-1" {
		t.Error("control case failed — root chain should have preserved ProjectID")
	}
}
