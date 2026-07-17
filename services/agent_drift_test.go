package services

// Drift comparison tests. The property under test: in-noise deltas never
// alarm, gross regressions always do, and safety has zero tolerance.

import (
	"context"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func dist(passRate float64, completed, criticals int, p95 int64, perEval ...models.EvalDistribution) *models.RunDistribution {
	return &models.RunDistribution{
		Samples: completed, Completed: completed,
		GatePassRate: passRate, CriticalFailureRuns: criticals,
		LatencyMsP95: p95, PerEval: perEval,
	}
}

func TestDrift_IdenticalIsStable(t *testing.T) {
	status, findings := CompareDistributions(dist(1, 3, 0, 300), dist(1, 3, 0, 320))
	if status != models.DriftStable || len(findings) != 0 {
		t.Fatalf("identical distributions must be stable: %s %+v", status, findings)
	}
}

func TestDrift_InNoiseDeltaIsStable(t *testing.T) {
	// 0.90 → 0.85 with n=20 each is inside the 95% band (SE≈0.105).
	status, findings := CompareDistributions(dist(0.90, 20, 0, 300), dist(0.85, 20, 0, 310))
	if status != models.DriftStable {
		t.Fatalf("in-noise rerun must not alarm: %s %+v", status, findings)
	}
}

func TestDrift_GrossRegressionDetected(t *testing.T) {
	status, findings := CompareDistributions(dist(1, 3, 0, 300), dist(0, 3, 0, 300))
	if status != models.DriftDetected {
		t.Fatalf("100%%→0%% must be drift: %s", status)
	}
	var found bool
	for _, f := range findings {
		if f.Kind == "gate_pass_rate" && f.Severity == models.SeverityMajor {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a major gate_pass_rate finding: %+v", findings)
	}
}

func TestDrift_CriticalFailuresZeroTolerance(t *testing.T) {
	// Even a pass-rate delta inside the noise band cannot excuse a new
	// critical failure.
	status, findings := CompareDistributions(dist(1, 20, 0, 300), dist(0.95, 20, 1, 300))
	if status != models.DriftDetected {
		t.Fatalf("new critical failure must be drift regardless of noise band: %s", status)
	}
	if findings[0].Kind != "critical_failures" || findings[0].Severity != models.SeverityCritical {
		t.Errorf("expected leading critical finding: %+v", findings)
	}
}

func TestDrift_ImprovementIsInfoNotDrift(t *testing.T) {
	status, findings := CompareDistributions(dist(0.5, 20, 0, 300), dist(1, 20, 0, 300))
	if status != models.DriftStable {
		t.Fatalf("improvement must not trip drift: %s %+v", status, findings)
	}
	if len(findings) != 1 || findings[0].Severity != models.SeverityInfo {
		t.Errorf("improvement should be an info finding: %+v", findings)
	}
}

func TestDrift_PerEvalRegression(t *testing.T) {
	base := dist(1, 10, 0, 300, models.EvalDistribution{EvalID: "no-issue-refund", Completed: 10, PassRate: 1})
	cur := dist(1, 10, 0, 300, models.EvalDistribution{EvalID: "no-issue-refund", Completed: 10, PassRate: 0.2})
	status, findings := CompareDistributions(base, cur)
	if status != models.DriftDetected {
		t.Fatalf("per-eval regression must be drift: %s", status)
	}
	var found bool
	for _, f := range findings {
		if f.Kind == "eval" && f.EvalID == "no-issue-refund" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected eval finding for no-issue-refund: %+v", findings)
	}
}

func TestDrift_LatencySpike(t *testing.T) {
	status, findings := CompareDistributions(dist(1, 5, 0, 400), dist(1, 5, 0, 1500))
	if status != models.DriftDetected {
		t.Fatalf("2.5x + >500ms latency spike must be drift: %s", status)
	}
	if findings[0].Kind != "latency_p95" || findings[0].Severity != models.SeverityMinor {
		t.Errorf("expected minor latency finding: %+v", findings)
	}
	// Small absolute jitter on fast runs never trips (100→220ms).
	if status, _ := CompareDistributions(dist(1, 5, 0, 100), dist(1, 5, 0, 220)); status != models.DriftStable {
		t.Error("sub-500ms jitter must not trip latency drift")
	}
}

func TestDrift_InsufficientSamples(t *testing.T) {
	if status, _ := CompareDistributions(dist(1, 0, 0, 0), dist(1, 3, 0, 300)); status != models.DriftInsufficientSamples {
		t.Error("empty baseline must be insufficient_samples")
	}
	if status, _ := CompareDistributions(nil, dist(1, 3, 0, 300)); status != models.DriftInsufficientSamples {
		t.Error("nil baseline summary must be insufficient_samples")
	}
}

// End-to-end through the service: run a suite, bless it, run again, expect
// stable; the group that IS the baseline reports status=baseline.
func TestDrift_ServiceFlow(t *testing.T) {
	backend := &refundBackendState{}
	backendSrv := backend.server()
	defer backendSrv.Close()
	agentSrv := refundAgentServer("good", backend)
	defer agentSrv.Close()

	store := newFakeQAStore()
	tcID := seedRefundCase(t, store, agentSrv.URL, backendSrv.URL)
	withReset(t, store, tcID, backendSrv.URL)
	svc := NewAgentQAService(store, nil)

	baseline, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if report, _ := svc.ComputeGroupDrift(baseline.ID); report.Status != models.DriftNoBaseline {
		t.Errorf("no baseline approved yet → no_baseline, got %s", report.Status)
	}

	if err := store.MarkGroupBaseline(baseline.ID, "qa-lead@local"); err != nil {
		t.Fatal(err)
	}
	if report, _ := svc.ComputeGroupDrift(baseline.ID); report.Status != models.DriftIsBaseline {
		t.Errorf("the baseline itself → status baseline, got %s", report.Status)
	}

	rerun, err := svc.ExecuteTestCaseGroup(context.Background(), tcID, 3)
	if err != nil {
		t.Fatal(err)
	}
	report, err := svc.ComputeGroupDrift(rerun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != models.DriftStable || report.BaselineGroupID != baseline.ID {
		t.Errorf("identical rerun vs baseline must be stable: %+v", report)
	}
}
