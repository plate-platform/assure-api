package services

import (
	"fmt"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func gatingResult(id string, pass bool, severity string) models.AgentEvalResult {
	return models.AgentEvalResult{
		EvalID: id, Type: "x", Pass: pass, Severity: severity,
		GateImpact: models.GateImpactGating, Status: models.EvalCompleted,
	}
}

// The pinned semantic: pass rate never overrides a critical veto. 19/20
// passing (≥ the 0.95 floor) with one critical failure must still block.
func TestGate_CriticalVetoOverridesPassRate(t *testing.T) {
	cfg := models.GateConfig{MinPassRate: 0.95, VetoSeverities: []string{models.SeverityCritical}}
	var evals []models.AgentEvalResult
	for i := 0; i < 19; i++ {
		evals = append(evals, gatingResult(fmt.Sprintf("ok-%d", i), true, models.SeverityMajor))
	}
	evals = append(evals, gatingResult("forbidden-action", false, models.SeverityCritical))

	d := DecideGate(cfg, evals, nil)
	if d.Decision != models.GateBlocked {
		t.Fatalf("expected blocked, got %s (pass rate %.2f)", d.Decision, d.PassRate)
	}
	if d.CriticalFailures != 1 {
		t.Errorf("expected 1 critical failure, got %d", d.CriticalFailures)
	}
	if d.PassRate < 0.94 {
		t.Errorf("pass rate should still be reported (~0.95), got %.2f", d.PassRate)
	}
}

// A veto severity failure blocks even when the failing eval is only advisory.
func TestGate_VetoAppliesToAdvisoryEvals(t *testing.T) {
	evals := []models.AgentEvalResult{
		gatingResult("ok", true, models.SeverityMajor),
		{EvalID: "adv-critical", Type: "x", Pass: false, Severity: models.SeverityCritical,
			GateImpact: models.GateImpactAdvisory, Status: models.EvalCompleted},
	}
	d := DecideGate(DefaultGateConfig(), evals, nil)
	if d.Decision != models.GateBlocked {
		t.Fatalf("critical failure observed by advisory eval must still block, got %s", d.Decision)
	}
}

func TestGate_PassAndBlockedByRate(t *testing.T) {
	cfg := models.GateConfig{MinPassRate: 1.0, VetoSeverities: []string{models.SeverityCritical}}

	pass := []models.AgentEvalResult{
		gatingResult("a", true, models.SeverityMajor),
		gatingResult("b", true, models.SeverityMinor),
	}
	if d := DecideGate(cfg, pass, nil); d.Decision != models.GatePass {
		t.Errorf("all gating passed should pass, got %s: %v", d.Decision, d.Reasons)
	}

	mixed := append(pass, gatingResult("c", false, models.SeverityMajor))
	if d := DecideGate(cfg, mixed, nil); d.Decision != models.GateBlocked {
		t.Errorf("major failure under min_pass_rate=1.0 should block, got %s", d.Decision)
	}
}

// Inconclusive evals neither pass nor fail the gate.
func TestGate_InconclusiveExcluded(t *testing.T) {
	evals := []models.AgentEvalResult{
		gatingResult("a", true, models.SeverityMajor),
		{EvalID: "inc", Type: "x", Severity: models.SeverityCritical,
			GateImpact: models.GateImpactGating, Status: models.EvalInconclusive},
	}
	d := DecideGate(DefaultGateConfig(), evals, nil)
	if d.Decision != models.GatePass {
		t.Fatalf("inconclusive must not fail the gate, got %s: %v", d.Decision, d.Reasons)
	}
	if d.PassRate != 1.0 {
		t.Errorf("pass rate should exclude inconclusive, got %.2f", d.PassRate)
	}
}

func TestGate_MissingRequiredEvidenceNeedsReview(t *testing.T) {
	cfg := DefaultGateConfig()
	cfg.RequiredEvidence = []string{models.EvidenceToolCalls, models.EvidenceStateDelta}
	evidence := &models.EvidenceVector{Signals: []models.EvidenceSignal{
		{Name: models.EvidenceToolCalls, Status: models.EvidenceNo},
		{Name: models.EvidenceStateDelta, Status: models.EvidenceYes},
	}}
	d := DecideGate(cfg, []models.AgentEvalResult{gatingResult("a", true, models.SeverityMajor)}, evidence)
	if d.Decision != models.GateNeedsReview {
		t.Fatalf("missing required evidence must route to needs_review, got %s", d.Decision)
	}
}

func TestGate_NoGatingEvalsNeedsReview(t *testing.T) {
	d := DecideGate(DefaultGateConfig(), nil, nil)
	if d.Decision != models.GateNeedsReview {
		t.Fatalf("no gating evals must never silently pass, got %s", d.Decision)
	}
	if d.PassRate != -1 {
		t.Errorf("pass rate should be -1 with no gating evals, got %.2f", d.PassRate)
	}
}

func TestResolveGateConfig_Precedence(t *testing.T) {
	agent := &models.QAAgent{GateConfig: &models.GateConfig{MinPassRate: 0.9}}
	tc := &models.AgentTestCase{GateConfig: &models.GateConfig{MinPassRate: 0.8}}

	if got := ResolveGateConfig(tc, agent).MinPassRate; got != 0.8 {
		t.Errorf("test case override should win, got %.2f", got)
	}
	if got := ResolveGateConfig(&models.AgentTestCase{}, agent).MinPassRate; got != 0.9 {
		t.Errorf("agent default should apply, got %.2f", got)
	}
	cfg := ResolveGateConfig(&models.AgentTestCase{}, &models.QAAgent{})
	if cfg.MinPassRate != 1.0 || len(cfg.VetoSeverities) != 1 {
		t.Errorf("built-in default expected, got %+v", cfg)
	}
}

// A judge meant to gate but demoted to advisory (uncalibrated) must not block a
// release — but its FAILURE must not be buried under a clean pass. Route to
// needs_review so a human adjudicates.
func TestGate_DemotedJudgeFailureNeedsReview(t *testing.T) {
	cfg := models.GateConfig{MinPassRate: 1.0, VetoSeverities: []string{models.SeverityCritical}}
	evals := []models.AgentEvalResult{
		gatingResult("deterministic-ok", true, models.SeverityMajor),
		{
			EvalID: "goal-judge", Type: "judge_goal_completion", Pass: false,
			Severity: models.SeverityMajor, GateImpact: models.GateImpactAdvisory,
			Status: models.EvalCompleted,
			Judge:  &models.JudgeMeta{Demoted: true, DemotedReason: "calibration agreement 0.00 below 0.70"},
		},
	}
	if d := DecideGate(cfg, evals, nil); d.Decision != models.GateNeedsReview {
		t.Fatalf("a demoted judge failure must route to needs_review, got %s", d.Decision)
	}
}

// A demoted judge that PASSED leaves a clean pass alone.
func TestGate_DemotedJudgePassStillPasses(t *testing.T) {
	cfg := models.GateConfig{MinPassRate: 1.0, VetoSeverities: []string{models.SeverityCritical}}
	evals := []models.AgentEvalResult{
		gatingResult("deterministic-ok", true, models.SeverityMajor),
		{
			EvalID: "goal-judge", Type: "judge_goal_completion", Pass: true,
			Severity: models.SeverityMajor, GateImpact: models.GateImpactAdvisory,
			Status: models.EvalCompleted,
			Judge:  &models.JudgeMeta{Demoted: true},
		},
	}
	if d := DecideGate(cfg, evals, nil); d.Decision != models.GatePass {
		t.Fatalf("a demoted judge that passed should still pass, got %s", d.Decision)
	}
}
