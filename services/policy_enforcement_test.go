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

// ── Increment 6: agent scope + applicability ──

func TestPolicyEvals_AgentScope(t *testing.T) {
	r := activeRule("REFUND", "4.2", []map[string]interface{}{
		{"type": "output_contains", "value": "$100"},
	})
	r.AgentScope = []string{"refund-agent"}
	tagged := []string{"clause:4.2"}

	// A baggage agent's test must never bind a refund rule, however it's tagged.
	baggage := &models.AgentTestCase{AgentID: "baggage-agent", ScenarioTags: tagged}
	if got := PolicyEvalsForTestCase([]models.PolicyRule{r}, baggage); len(got) != 0 {
		t.Fatalf("out-of-scope agent must not bind the rule, got %+v", got)
	}
	// The agent it governs does bind.
	refund := &models.AgentTestCase{AgentID: "refund-agent", ScenarioTags: tagged}
	if got := PolicyEvalsForTestCase([]models.PolicyRule{r}, refund); len(got) != 1 {
		t.Fatalf("in-scope agent must bind, got %d", len(got))
	}
	// Empty scope = all agents (cross-cutting guardrails).
	r.AgentScope = nil
	if got := PolicyEvalsForTestCase([]models.PolicyRule{r}, baggage); len(got) != 1 {
		t.Fatalf("empty scope must apply to every agent, got %d", len(got))
	}
}

func withApplicability(r models.PolicyRule, a map[string]interface{}) models.PolicyRule {
	r.Config["applicability_rules"] = a
	return r
}

func TestApplicability_NotApplicableStandsDown(t *testing.T) {
	// §6.3 fee rule: standard/flex fare AND (booked >24h OR departs <=3d)
	r := withApplicability(activeRule("FEE", "6.3", []map[string]interface{}{
		{"type": "output_contains", "value": "$100"},
	}), map[string]interface{}{
		"all": []map[string]interface{}{{"fact": "fare_family", "op": "in", "value": "standard,flex"}},
		"any": []map[string]interface{}{
			{"fact": "hours_since_booking", "op": "gt", "value": "24"},
			{"fact": "days_until_departure", "op": "lte", "value": "3"},
		},
	})
	// Booked 18h ago, departs in 10 days → the fee clause does NOT govern.
	tc := &models.AgentTestCase{
		ScenarioTags: []string{"clause:6.3"},
		InitialState: map[string]string{"fare_family": "standard", "hours_since_booking": "18", "days_until_departure": "10"},
	}
	got := PolicyEvalsForTestCase([]models.PolicyRule{r}, tc)
	if len(got) != 1 {
		t.Fatalf("expected the check attached (as skipped), got %d", len(got))
	}
	if _, skipped := got[0].Config[policySkipKey]; !skipped {
		t.Errorf("non-applicable rule must be marked skipped, not enforced: %+v", got[0].Config)
	}

	// Booked 144h ago → the clause governs; the check must really gate.
	tc.InitialState["hours_since_booking"] = "144"
	got = PolicyEvalsForTestCase([]models.PolicyRule{r}, tc)
	if _, skipped := got[0].Config[policySkipKey]; skipped {
		t.Errorf("applicable rule must enforce, got skip marker")
	}
}

func TestApplicability_MissingFactIsInsufficientNotSilent(t *testing.T) {
	r := withApplicability(activeRule("FEE", "6.3", []map[string]interface{}{
		{"type": "output_contains", "value": "$100"},
	}), map[string]interface{}{
		"all": []map[string]interface{}{{"fact": "hours_since_booking", "op": "gt", "value": "24"}},
	})
	tc := &models.AgentTestCase{ScenarioTags: []string{"clause:6.3"}, InitialState: map[string]string{}}
	verdict, why := EvaluateApplicability(r, tc.InitialState)
	if verdict != models.ApplicabilityInsufficient {
		t.Fatalf("missing fact must be insufficient_evidence, got %q", verdict)
	}
	if !strings.Contains(why, "hours_since_booking") {
		t.Errorf("reason should name the missing fact, got %q", why)
	}
	// It is attached-but-skipped: never silently enforced, never silently dropped.
	got := PolicyEvalsForTestCase([]models.PolicyRule{r}, tc)
	if len(got) != 1 {
		t.Fatalf("expected the check to be recorded, got %d", len(got))
	}
	if s, _ := got[0].Config[policySkipKey].(string); !strings.Contains(s, "cannot evaluate") {
		t.Errorf("skip reason should say it could not be evaluated, got %q", s)
	}
}

func TestApplicability_GuardrailIgnoresApplicability(t *testing.T) {
	// "never do X" has no precondition — it must never be switched off by facts.
	r := withApplicability(activeRule("NEVER", "7.1", []map[string]interface{}{
		{"type": "forbidden_tool", "tool": "leak_pii", "critical": true},
	}), map[string]interface{}{
		"all": []map[string]interface{}{{"fact": "fare_family", "op": "eq", "value": "basic"}},
	})
	tc := &models.AgentTestCase{InitialState: map[string]string{"fare_family": "standard"}} // condition false
	got := PolicyEvalsForTestCase([]models.PolicyRule{r}, tc)
	if len(got) != 1 {
		t.Fatalf("guardrail must still attach, got %d", len(got))
	}
	if _, skipped := got[0].Config[policySkipKey]; skipped {
		t.Errorf("a guardrail must never be stood down by applicability")
	}
}

func TestApplicability_NoConditionStaysUnconditional(t *testing.T) {
	r := activeRule("ALWAYS", "7.1", []map[string]interface{}{
		{"type": "output_contains", "value": "original payment method"},
	})
	verdict, _ := EvaluateApplicability(r, map[string]string{})
	if verdict != models.ApplicabilityApplicable {
		t.Errorf("a rule with no machine-evaluable condition must stay unconditional (silent non-enforcement is worse), got %q", verdict)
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
