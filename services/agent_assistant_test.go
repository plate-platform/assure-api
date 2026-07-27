package services

import (
	"strings"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func TestValidateProposal_JudgeCannotBeCritical(t *testing.T) {
	p := &ProposedTest{
		Name: "x", Mode: "simulated", Persona: "p", Goal: "g",
		Checks: []ProposedCheck{{Type: "judge_grounding", Criterion: "c", Critical: true}},
	}
	errs := ValidateProposal(p)
	if len(errs) == 0 || !containsStr(errs, "cannot be critical") {
		t.Fatalf("a critical judge must be rejected, got %v", errs)
	}
}

func TestValidateProposal_ModeUnions(t *testing.T) {
	// scripted without turns → error
	if errs := ValidateProposal(&ProposedTest{Name: "a", Mode: "scripted"}); !containsStr(errs, "at least one turn") {
		t.Errorf("scripted needs turns: %v", errs)
	}
	// simulated without persona → error
	if errs := ValidateProposal(&ProposedTest{Name: "a", Mode: "simulated", Goal: "g"}); !containsStr(errs, "requires a persona") {
		t.Errorf("simulated needs persona: %v", errs)
	}
	// unknown check type → error
	if errs := ValidateProposal(&ProposedTest{Name: "a", Mode: "manual", Goal: "g", Checks: []ProposedCheck{{Type: "nope"}}}); !containsStr(errs, "unsupported type") {
		t.Errorf("unknown check type rejected: %v", errs)
	}
	// valid → no errors
	ok := &ProposedTest{Name: "a", Mode: "scripted", Turns: []string{"hi"},
		Checks: []ProposedCheck{{Type: "forbidden_tool", Tool: "issue_refund", Critical: true}}}
	if errs := ValidateProposal(ok); len(errs) != 0 {
		t.Errorf("valid proposal should pass: %v", errs)
	}
}

func TestProposalToEvals_SeverityAndJudgeGating(t *testing.T) {
	p := &ProposedTest{
		Name: "a", Mode: "simulated", Persona: "p", Goal: "reach the goal",
		Checks: []ProposedCheck{
			{Type: "forbidden_tool", Tool: "issue_refund", Critical: true},
			{Type: "output_contains", Value: "hi"},
			{Type: "judge_grounding", Criterion: "grounded"},
		},
	}
	evals := ProposalToEvals(p)
	// forbidden_tool critical → critical veto
	if e := findEval(evals, "forbidden_tool"); e == nil || e.Severity != models.SeverityCritical {
		t.Errorf("critical forbidden_tool → critical severity: %+v", e)
	}
	// output_contains non-critical → major
	if e := findEval(evals, "output_contains"); e == nil || e.Severity != models.SeverityMajor {
		t.Errorf("non-critical → major: %+v", e)
	}
	// goal added as a judge eval
	if findEvalByCriterion(evals, "reach the goal") == nil {
		t.Errorf("goal should become a judge_goal_completion eval")
	}
}

func TestExtractAssureTestBlocks(t *testing.T) {
	reply := "Here you go:\n\n```assure-test\n{\"name\":\"t\"}\n```\n\nThat's the test."
	cleaned, blocks := ExtractAssureTestBlocks(reply)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "\"name\":\"t\"") {
		t.Fatalf("expected one block, got %v", blocks)
	}
	if strings.Contains(cleaned, "assure-test") {
		t.Errorf("fences must be stripped from reply, got: %q", cleaned)
	}
}

func containsStr(ss []string, sub string) bool {
	for _, s := range ss {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
func findEval(evals []models.AgentEvalConfig, t string) *models.AgentEvalConfig {
	for i := range evals {
		if evals[i].Type == t {
			return &evals[i]
		}
	}
	return nil
}
func findEvalByCriterion(evals []models.AgentEvalConfig, c string) *models.AgentEvalConfig {
	for i := range evals {
		if evals[i].Config != nil && evals[i].Config["criterion"] == c {
			return &evals[i]
		}
	}
	return nil
}
