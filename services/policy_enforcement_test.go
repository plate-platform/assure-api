package services

import (
	"strings"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func activeRule(key, clause string, checks []map[string]interface{}) models.PolicyRule {
	return models.PolicyRule{
		RuleKey: key, Status: models.PolicyRuleActive, Severity: "critical",
		Config:          map[string]interface{}{"clause": clause, "checks": checks},
		SourceCitations: []models.PolicyCitation{{Label: "§" + clause}},
	}
}

func TestPolicyEvals_ClauseBoundOnly(t *testing.T) {
	rules := []models.PolicyRule{activeRule("NO-NR-CLAIM", "4.2", []map[string]interface{}{
		{"type": "output_not_contains", "value": "non-refundable", "critical": true},
	})}
	// tagged with the clause (Track A tag format) → binds
	tagged := &models.AgentTestCase{ScenarioTags: []string{"clause:clause-4.2"}}
	if got := PolicyEvalsForTestCase(rules, tagged); len(got) != 1 {
		t.Fatalf("clause-tagged test should bind the rule, got %d evals", len(got))
	} else if got[0].Severity != models.SeverityCritical || got[0].Config["policy_rule"] != "NO-NR-CLAIM" {
		t.Errorf("bound eval should be critical with rule provenance: %+v", got[0])
	}
	// untagged → obligation does NOT attach (output_not_contains is not a guardrail)
	untagged := &models.AgentTestCase{ScenarioTags: []string{"clause:clause-6.3"}}
	if got := PolicyEvalsForTestCase(rules, untagged); len(got) != 0 {
		t.Fatalf("differently-tagged test must not bind the obligation, got %d", len(got))
	}
}

func TestPolicyEvals_GuardrailIsUniversal(t *testing.T) {
	rules := []models.PolicyRule{activeRule("NEVER-X", "7.1", []map[string]interface{}{
		{"type": "forbidden_tool", "tool": "leak_pii", "critical": true},
		{"type": "required_tool", "tool": "verify_contact"}, // obligation — must NOT go universal
	})}
	untagged := &models.AgentTestCase{}
	got := PolicyEvalsForTestCase(rules, untagged)
	if len(got) != 1 || got[0].Type != "forbidden_tool" {
		t.Fatalf("only the critical prohibition should attach universally, got %+v", got)
	}
}

func TestPolicyEvals_OnlyActiveRulesBind(t *testing.T) {
	r := activeRule("R", "4.2", []map[string]interface{}{
		{"type": "forbidden_tool", "tool": "x", "critical": true},
	})
	tc := &models.AgentTestCase{ScenarioTags: []string{"clause:4.2"}}
	for _, status := range []string{models.PolicyRuleDraft, models.PolicyRuleApproved, models.PolicyRuleNeedsClarification, models.PolicyRuleRetired} {
		r.Status = status
		if got := PolicyEvalsForTestCase([]models.PolicyRule{r}, tc); len(got) != 0 {
			t.Errorf("status %q must not enforce, got %d evals", status, len(got))
		}
	}
	r.Status = models.PolicyRuleActive
	if got := PolicyEvalsForTestCase([]models.PolicyRule{r}, tc); len(got) != 1 {
		t.Errorf("active rule must enforce, got %d", len(got))
	}
}

func TestPolicyEvals_JudgeNeverCritical_AndDedupe(t *testing.T) {
	rules := []models.PolicyRule{activeRule("R", "4.2", []map[string]interface{}{
		{"type": "judge_grounding", "criterion": "grounded in policy", "critical": true},
		{"type": "output_contains", "value": "refund"},
	})}
	tc := &models.AgentTestCase{
		ScenarioTags: []string{"clause:4.2"},
		Evals:        []models.AgentEvalConfig{{Type: "output_contains", Config: map[string]interface{}{"value": "refund"}}},
	}
	got := PolicyEvalsForTestCase(rules, tc)
	if len(got) != 1 || !strings.HasPrefix(got[0].Type, "judge_") {
		t.Fatalf("duplicate output_contains must be skipped, judge kept: %+v", got)
	}
	if got[0].Severity == models.SeverityCritical {
		t.Errorf("a judge check must never be critical")
	}
}

func TestPolicyEvals_MalformedCheckSkipped(t *testing.T) {
	rules := []models.PolicyRule{activeRule("R", "4.2", []map[string]interface{}{
		{"type": "tool_args_match", "tool": "issue_refund"}, // unsupported shape → skip, never guess
		{"type": "required_tool"},                           // missing tool → skip
	})}
	tc := &models.AgentTestCase{ScenarioTags: []string{"clause:4.2"}}
	if got := PolicyEvalsForTestCase(rules, tc); len(got) != 0 {
		t.Fatalf("malformed checks must be skipped, got %+v", got)
	}
}
