package services

import (
	"context"
	"fmt"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

// fakeJudge scripts judge samples: each call returns the next response (or
// error) in sequence, cycling when exhausted.
type fakeJudge struct {
	responses []string
	errs      []error
	calls     int
	family    string
}

func (f *fakeJudge) JudgeCompleteJSON(ctx context.Context, system, user string) (string, error) {
	i := f.calls
	f.calls++
	if len(f.errs) > 0 && f.errs[i%len(f.errs)] != nil {
		return "", f.errs[i%len(f.errs)]
	}
	return f.responses[i%len(f.responses)], nil
}

func (f *fakeJudge) JudgeIdentity() (string, string) { return "fake-model", f.family }

func judgeCfg(gateImpact string, jc *models.JudgeConfig) models.AgentEvalConfig {
	return models.AgentEvalConfig{
		ID: "j1", Type: EvalJudgeGoalCompletion, Severity: models.SeverityMajor,
		GateImpact: gateImpact, Judge: jc,
		Config: map[string]interface{}{"criterion": "user gets a policy-compliant refund answer"},
	}
}

func judgeScope() AgentEvalScope {
	return AgentEvalScope{TurnIndex: -1, Trace: &models.AgentTrace{Turns: []models.AgentTurnTrace{{
		Index: 0, Input: "I want a refund", Output: "Refunds require approval; I've opened a request.",
		Status: models.TurnPassed,
	}}}}
}

func TestJudge_MajorityVote(t *testing.T) {
	judge := &fakeJudge{family: "openai", responses: []string{
		`{"pass": true, "score": 0.9, "reason": "goal achieved"}`,
		`{"pass": false, "score": 0.2, "reason": "not convinced"}`,
		`{"pass": true, "score": 0.7, "reason": "goal achieved with caveats"}`,
	}}
	cfg := judgeCfg(models.GateImpactGating, &models.JudgeConfig{
		CalibrationAgreement: 0.85, CalibrationSetID: "cal-1",
	})
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "anthropic")

	if !res.Pass {
		t.Fatalf("2/3 pass votes must yield pass: %+v", res)
	}
	if res.Judge == nil || res.Judge.PassVotes != 2 || res.Judge.Samples != 3 {
		t.Errorf("judge meta should record 2/3 votes: %+v", res.Judge)
	}
	if res.Confidence < 0.66 || res.Confidence > 0.67 {
		t.Errorf("confidence should be 2/3, got %.2f", res.Confidence)
	}
	if res.GateImpact != models.GateImpactGating {
		t.Errorf("calibrated cross-family judge should keep gating impact, got %s (%s)",
			res.GateImpact, res.Judge.DemotedReason)
	}
	if judge.calls != 3 {
		t.Errorf("expected 3 samples, got %d", judge.calls)
	}
}

func TestJudge_DemotedWhenUncalibrated(t *testing.T) {
	judge := &fakeJudge{family: "openai", responses: []string{`{"pass": true, "score": 1, "reason": "ok"}`}}
	cfg := judgeCfg(models.GateImpactGating, &models.JudgeConfig{CalibrationAgreement: 0.5})
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "anthropic")

	if res.GateImpact != models.GateImpactAdvisory {
		t.Fatalf("κ=0.5 < 0.7 must demote to advisory, got %s", res.GateImpact)
	}
	if res.Judge == nil || !res.Judge.Demoted || res.Judge.DemotedReason == "" {
		t.Errorf("demotion must be recorded with a reason: %+v", res.Judge)
	}
}

func TestJudge_DemotedOnSameModelFamily(t *testing.T) {
	judge := &fakeJudge{family: "anthropic", responses: []string{`{"pass": true, "score": 1, "reason": "ok"}`}}
	cfg := judgeCfg(models.GateImpactGating, &models.JudgeConfig{CalibrationAgreement: 0.9})
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "anthropic")

	if res.GateImpact != models.GateImpactAdvisory {
		t.Fatalf("judge family == agent family must demote (self-preference), got %s", res.GateImpact)
	}
}

func TestJudge_DemotedOnUnknownFamily(t *testing.T) {
	judge := &fakeJudge{family: "openai", responses: []string{`{"pass": true, "score": 1, "reason": "ok"}`}}
	cfg := judgeCfg(models.GateImpactGating, &models.JudgeConfig{CalibrationAgreement: 0.9})
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "")

	if res.GateImpact != models.GateImpactAdvisory {
		t.Fatalf("unknown agent family must demote — independence unverifiable, got %s", res.GateImpact)
	}
}

func TestJudge_AdvisoryEvalNeverDemoted(t *testing.T) {
	judge := &fakeJudge{family: "anthropic", responses: []string{`{"pass": true, "score": 1, "reason": "ok"}`}}
	cfg := judgeCfg(models.GateImpactAdvisory, nil)
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "anthropic")

	if res.Judge.Demoted {
		t.Error("advisory evals have nothing to demote")
	}
	if res.Status != models.EvalCompleted || !res.Pass {
		t.Errorf("advisory judge should still complete: %+v", res)
	}
}

func TestJudge_SamplingFailure(t *testing.T) {
	judge := &fakeJudge{family: "openai", errs: []error{
		fmt.Errorf("boom"), fmt.Errorf("boom"), nil,
	}, responses: []string{`{"pass": true, "score": 1, "reason": "ok"}`}}
	cfg := judgeCfg(models.GateImpactAdvisory, nil)
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "anthropic")

	if res.Status != models.EvalError {
		t.Fatalf("majority-errored sampling must be an error result, got %s", res.Status)
	}
}

func TestJudge_EvenSamplesBumpedOdd(t *testing.T) {
	judge := &fakeJudge{family: "openai", responses: []string{`{"pass": true, "score": 1, "reason": "ok"}`}}
	cfg := judgeCfg(models.GateImpactAdvisory, &models.JudgeConfig{Samples: 4})
	res := RunModelGradedEval(context.Background(), judge, cfg, judgeScope(), "anthropic")

	if res.Judge.Samples != 5 || judge.calls != 5 {
		t.Errorf("4 samples must bump to 5 (no ties), got meta=%d calls=%d", res.Judge.Samples, judge.calls)
	}
}

func TestJudge_NilLLM(t *testing.T) {
	cfg := judgeCfg(models.GateImpactGating, nil)
	res := RunModelGradedEval(context.Background(), nil, cfg, judgeScope(), "anthropic")
	if res.Status != models.EvalError {
		t.Fatalf("nil judge must yield an error result, got %s", res.Status)
	}
}
