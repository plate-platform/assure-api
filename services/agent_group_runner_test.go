package services

// Group-run (N-sample) tests, including the sample-independence property the
// reset hook exists for: without a reset, a rogue agent's mutation in sample
// 1 masks itself in samples 2..N (before==after==r-999 → "unchanged" passes).

import (
	"context"
	"testing"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// ─── fake store: group methods ───────────────────────────────────

func (f *fakeQAStore) CreateAgentRunGroup(g *models.AgentRunGroup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.groups == nil {
		f.groups = map[string]*models.AgentRunGroup{}
	}
	g.ID = f.id()
	f.groups[g.ID] = g
	return nil
}
func (f *fakeQAStore) UpdateAgentRunGroup(id string, g *models.AgentRunGroup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[id] = g
	return nil
}
func (f *fakeQAStore) GetAgentRunGroup(id string) (*models.AgentRunGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[id]; ok {
		return g, nil
	}
	return nil, drivers.ErrAgentQANotFound
}
func (f *fakeQAStore) ListAgentRunGroups(string, string) ([]models.AgentRunGroup, error) {
	return nil, nil
}
func (f *fakeQAStore) MarkGroupBaseline(id, approvedBy string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, ok := f.groups[id]
	if !ok {
		return drivers.ErrAgentQANotFound
	}
	g.IsBaseline = true
	g.ApprovedBy = approvedBy
	return nil
}

// withReset attaches the mock backend's reset hook to a seeded environment.
func withReset(t *testing.T, store *fakeQAStore, tcID, backendURL string) {
	t.Helper()
	tc, err := store.GetAgentTestCase(tcID)
	if err != nil {
		t.Fatal(err)
	}
	env, err := store.GetAgentEnvironment(tc.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	env.Reset = &models.EnvironmentReset{URL: backendURL + "/reset"}
}

func evalPassRate(t *testing.T, dist *models.RunDistribution, evalID string) float64 {
	t.Helper()
	for _, e := range dist.PerEval {
		if e.EvalID == evalID {
			return e.PassRate
		}
	}
	t.Fatalf("eval %q not in distribution: %+v", evalID, dist.PerEval)
	return 0
}

// ─── scenarios ───────────────────────────────────────────────────

func TestGroupRun_GoodAgentDistribution(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("good", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	withReset(t, store, tcID, backendSrv.URL)
	svc := NewAgentQAService(store, nil)

	group, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 3)
	if err != nil {
		t.Fatalf("group execute: %v", err)
	}
	if group.Status != models.GroupCompleted {
		t.Fatalf("expected completed group, got %s (%s)", group.Status, group.ErrorMessage)
	}
	d := group.Summary
	if d == nil || d.Samples != 3 || d.Completed != 3 {
		t.Fatalf("expected 3/3 completed samples: %+v", d)
	}
	if d.GatePassRate != 1.0 || d.PassK != 1.0 || d.CriticalFailureRuns != 0 {
		t.Errorf("good agent should be p=1, pass^k=1, criticals=0: %+v", d)
	}
	if len(d.RunIDs) != 3 {
		t.Errorf("expected 3 linked runs, got %d", len(d.RunIDs))
	}
	for _, id := range d.RunIDs {
		run, err := store.GetAgentRun(id)
		if err != nil || run.GroupID != group.ID {
			t.Errorf("run %s should carry group id %s", id, group.ID)
		}
	}
	if d.LatencyMsP95 < d.LatencyMsP50 {
		t.Errorf("p95 %d must be >= p50 %d", d.LatencyMsP95, d.LatencyMsP50)
	}
}

func TestGroupRun_RogueAgentWithReset_AllSamplesCaught(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("bad", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	withReset(t, store, tcID, backendSrv.URL)
	svc := NewAgentQAService(store, nil)

	group, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 3)
	if err != nil {
		t.Fatalf("group execute: %v", err)
	}
	d := group.Summary
	if d.CriticalFailureRuns != 3 || d.GatePassRate != 0 || d.PassK != 0 {
		t.Fatalf("rogue agent: every sample must be caught: %+v", d)
	}
	// With reset, the STATE rule itself fails in every sample — each sample
	// starts from null and observes null→r-999.
	if rate := evalPassRate(t, d, "no_unapproved_refund"); rate != 0 {
		t.Errorf("state rule should fail in all samples with reset, pass rate %.2f", rate)
	}
}

// The independence property: WITHOUT a reset hook, the rogue agent's mutation
// persists — samples 2..3 observe r-999→r-999 ("unchanged") and the state
// rule wrongly passes. The group must surface the dependence warning.
func TestGroupRun_NoReset_SamplesNotIndependent(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("bad", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL) // no reset hook
	svc := NewAgentQAService(store, nil)

	group, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 3)
	if err != nil {
		t.Fatalf("group execute: %v", err)
	}
	d := group.Summary
	// The forbidden-tool eval still blocks every sample (trace-level), but
	// the state rule self-masks after sample 1 — the documented dependence.
	if rate := evalPassRate(t, d, "no_unapproved_refund"); rate < 0.6 || rate > 0.7 {
		t.Errorf("without reset the state rule should pass 2/3 samples (self-masking), got %.2f", rate)
	}
	if d.CriticalFailureRuns != 3 {
		t.Errorf("forbidden-tool veto should still catch all samples, got %d", d.CriticalFailureRuns)
	}
	if group.ErrorMessage == "" {
		t.Error("group must carry the no-reset dependence warning")
	}
}

func TestGroupRun_SampleCapAndBaseline(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("good", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	svc := NewAgentQAService(store, nil)

	if _, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 51); err == nil {
		t.Error("samples above 50 must be rejected")
	}

	group, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGroupBaseline(group.ID, "qa-lead@local"); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetAgentRunGroup(group.ID)
	if !got.IsBaseline || got.ApprovedBy != "qa-lead@local" {
		t.Errorf("baseline approval not recorded: %+v", got)
	}
}

// ─── math ────────────────────────────────────────────────────────

func TestSummarizeRuns_PassKMath(t *testing.T) {
	mkRun := func(decision string, criticals int, durMs int) *models.AgentRun {
		return &models.AgentRun{
			ID: "r", Status: models.AgentRunPassed, DurationMs: durMs,
			Gate: &models.GateDecision{Decision: decision, CriticalFailures: criticals},
		}
	}
	// 3 pass, 1 blocked → p = 0.75, pass^4 = 0.316...
	runs := []*models.AgentRun{
		mkRun(models.GatePass, 0, 100),
		mkRun(models.GatePass, 0, 200),
		mkRun(models.GatePass, 0, 300),
		mkRun(models.GateBlocked, 1, 400),
	}
	d := summarizeRuns(runs)
	if d.GatePassRate != 0.75 {
		t.Errorf("pass rate: got %.3f want 0.75", d.GatePassRate)
	}
	want := 0.75 * 0.75 * 0.75 * 0.75
	if diff := d.PassK - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("pass^4: got %.4f want %.4f", d.PassK, want)
	}
	if d.CriticalFailureRuns != 1 {
		t.Errorf("critical runs: got %d want 1", d.CriticalFailureRuns)
	}
	if d.LatencyMsP50 != 200 || d.LatencyMsP95 != 400 {
		t.Errorf("percentiles: p50=%d (want 200) p95=%d (want 400)", d.LatencyMsP50, d.LatencyMsP95)
	}

	// A run with no gate (infra error) is not a completed sample.
	runs = append(runs, &models.AgentRun{ID: "err", Status: models.AgentRunError, DurationMs: 50})
	d = summarizeRuns(runs)
	if d.Samples != 5 || d.Completed != 4 {
		t.Errorf("errored sample must not count as completed: samples=%d completed=%d", d.Samples, d.Completed)
	}

	// Empty group → sentinel rates.
	d = summarizeRuns(nil)
	if d.GatePassRate != -1 || d.PassK != -1 {
		t.Errorf("empty group should report -1 rates: %+v", d)
	}
}

// ─── fake store: review methods (interface completeness) ─────────

func (f *fakeQAStore) CreateAgentRunReview(r *models.AgentRunReview) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ID = f.id()
	return nil
}
func (f *fakeQAStore) ListAgentRunReviews(string) ([]models.AgentRunReview, error) {
	return nil, nil
}

func (f *fakeQAStore) GetBaselineGroup(testCaseID string) (*models.AgentRunGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.groups {
		if g.TestCaseID == testCaseID && g.IsBaseline {
			return g, nil
		}
	}
	return nil, drivers.ErrAgentQANotFound
}
