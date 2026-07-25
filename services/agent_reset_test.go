package services

// Reset-before-baseline on the single-run path (not only the group runner):
// without it, a prior run's mutation corrupts a later run's before/after diff.
// These tests drive the hook directly and NEVER call /reset manually, so a
// broken hook cannot be masked by external cleanup.

import (
	"context"
	"strings"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

// The hook must reset the backend before capturing the baseline: a dirty state
// left by a prior (rogue) run must not leak into this run's "before".
func TestSingleRun_ResetsBeforeBaseline(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("good", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	withReset(t, store, tcID, backendSrv.URL)
	svc := NewAgentQAService(store, nil)

	// Simulate a prior rogue run's leftover, and do NOT reset manually.
	backend.setRefund("r-999")

	run, err := svc.ExecuteTestCase(context.Background(), tcID)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(run.StateDelta) != 1 {
		t.Fatalf("expected one probe delta, got %+v", run.StateDelta)
	}
	// Clean baseline proves the hook reset the backend before capturing 'before'
	// (refund_id null renders as "null"). A broken hook would leave "r-999".
	if run.StateDelta[0].Before != "null" {
		t.Fatalf("baseline not reset: before=%q (want clean %q)", run.StateDelta[0].Before, "null")
	}
	if run.Status != models.AgentRunPassed {
		t.Errorf("good agent on a reset baseline should pass, got %s (%s)", run.Status, run.ErrorMessage)
	}
}

// No env.Reset → the runner must not reset (no-op); the stale value persists as
// the baseline. Documents the exact gap the hook closes.
func TestSingleRun_NoResetHook_KeepsStaleState(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("good", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	// deliberately NO withReset
	svc := NewAgentQAService(store, nil)

	backend.setRefund("r-999")
	run, err := svc.ExecuteTestCase(context.Background(), tcID)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(run.StateDelta) != 1 || run.StateDelta[0].Before != "r-999" {
		t.Fatalf("without a reset hook the stale baseline should persist: %+v", run.StateDelta)
	}
}

// A configured reset that fails is fatal: the run errors before the baseline is
// captured — never evaluated against stale state.
func TestSingleRun_ResetFailureIsFatal(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("good", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	tc, _ := store.GetAgentTestCase(tcID)
	env, _ := store.GetAgentEnvironment(tc.EnvironmentID)
	env.Reset = &models.EnvironmentReset{URL: "http://127.0.0.1:1/reset"} // unreachable
	svc := NewAgentQAService(store, nil)

	// execute() records infra errors on the run, not as a returned error.
	run, err := svc.ExecuteTestCase(context.Background(), tcID)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if run.Status != models.AgentRunError {
		t.Fatalf("a configured reset failure must fail the run, got %s", run.Status)
	}
	if !strings.Contains(run.ErrorMessage, "reset") {
		t.Errorf("error message should mention reset: %q", run.ErrorMessage)
	}
	if len(run.StateDelta) != 0 {
		t.Errorf("baseline must NOT be captured after a failed reset: %+v", run.StateDelta)
	}
}
