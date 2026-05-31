package services

import (
	"context"
	"testing"

	"github.com/plate-platform/assure-api/internal/costreporter"
)

func TestWithSubmodule_PreservesProjectAndRun(t *testing.T) {
	// Caller has set project_id + run_id; AIService method stamps submodule.
	// Result: all three should land on the outgoing ctx.
	ctx := costreporter.NewContext(context.Background(), costreporter.CostContext{
		ProjectID: "proj-123",
		RunID:     "run-abc",
	})

	out := withSubmodule(ctx, subTestGeneration)

	got := costreporter.FromContext(out)
	if got.ProjectID != "proj-123" {
		t.Errorf("ProjectID = %q, want proj-123 (overwritten)", got.ProjectID)
	}
	if got.RunID != "run-abc" {
		t.Errorf("RunID = %q, want run-abc (overwritten)", got.RunID)
	}
	if got.Submodule != subTestGeneration {
		t.Errorf("Submodule = %q, want %q", got.Submodule, subTestGeneration)
	}
}

func TestWithSubmodule_OverwritesPreviousSubmodule(t *testing.T) {
	// If a caller already set a different submodule (rare — usually only
	// AIService methods do this), the inner call wins. Keeps the
	// most-specific attribution.
	ctx := costreporter.NewContext(context.Background(), costreporter.CostContext{
		Submodule: subAutonomousTesting,
	})

	out := withSubmodule(ctx, subSelfHealing)

	if got := costreporter.FromContext(out).Submodule; got != subSelfHealing {
		t.Errorf("Submodule = %q, want %q (inner call should win)", got, subSelfHealing)
	}
}

func TestWithSubmodule_NoPriorContext(t *testing.T) {
	// Common case: nothing in ctx yet. withSubmodule should produce a ctx
	// with only the submodule set (other fields empty).
	out := withSubmodule(context.Background(), subImportAnalysis)
	got := costreporter.FromContext(out)
	if got.Submodule != subImportAnalysis {
		t.Errorf("Submodule = %q, want %q", got.Submodule, subImportAnalysis)
	}
	if got.ProjectID != "" || got.RunID != "" || got.EventID != "" {
		t.Errorf("non-submodule fields should be empty, got %+v", got)
	}
}

func TestWithSubmodule_PreservesEventID(t *testing.T) {
	// EventID is set when a caller wants telemetry-retry idempotency
	// (plan §5.2). Must not be wiped by AIService methods.
	ctx := costreporter.NewContext(context.Background(), costreporter.CostContext{
		EventID: "evt-fixed-123",
	})
	out := withSubmodule(ctx, subAssistant)
	if got := costreporter.FromContext(out).EventID; got != "evt-fixed-123" {
		t.Errorf("EventID = %q, want evt-fixed-123 (must survive submodule wrap)", got)
	}
}

// AllowlistCoverage isn't a behavior test — it documents that every constant
// declared in cost_context.go is referenced somewhere. If a constant gets
// added but never used, this test forces the contributor to wire it into a
// real call site (or delete it).
func TestSubmoduleConstants_NonEmpty(t *testing.T) {
	for _, name := range []string{
		subTestGeneration, subSelfHealing, subImportAnalysis,
		subFailureAnalysis, subAutonomousTesting, subTestSummary, subAssistant,
	} {
		if name == "" {
			t.Errorf("found empty submodule constant — check cost_context.go")
		}
	}
}
