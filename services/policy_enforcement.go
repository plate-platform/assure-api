package services

// Increment 5 — rule → enforcement binding. ACTIVE Policy Hub rules inject
// their checks into agent runs as regular evals, so "approve → activate" makes
// a rule actually gate conversations. Scoping keeps this tractable — a run is
// never validated against "all rules":
//
//   - Guardrails (prohibitions: forbidden_tool / forbidden_source, critical):
//     attach to EVERY run in the project. They can only fire when the agent
//     does something the policy forbids, so blanket application is safe.
//   - Obligations (everything else): attach only to test cases tagged with the
//     clause the rule enforces (`clause:4.2` / `clause:clause-4.2`) or with the
//     rule key (`rule:REFUND-24H-FULL`) — the same provenance tags impact
//     analysis walks.
//   - Judges stay advisory-until-calibrated (the gate demotes them), and a
//     judge check is never critical.
//
// Only status=active rules bind. Draft / needs_clarification / approved /
// retired rules never touch a run.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// guardrailTypes are prohibition checks safe to apply project-wide.
var guardrailTypes = map[string]bool{
	"forbidden_tool":   true,
	"forbidden_source": true,
}

var clauseSectionRe = regexp.MustCompile(`\d+(?:\.\d+)*`)

// policySkipKey marks an eval that must not actually run: the rule doesn't
// govern this scenario. runEval short-circuits it to an inconclusive result.
const policySkipKey = "_policy_skip"

func applicabilityLabel(verdict string) string {
	if verdict == models.ApplicabilityInsufficient {
		return "cannot evaluate"
	}
	return "rule did not apply"
}

func scopeContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// ── applicability (Increment 6) ──────────────────────────────────────
//
// A rule's precondition, evaluated against the scenario's DECLARED facts (the
// test's initial_state — authoritative truth data, never scraped from the
// agent's answer). Three outcomes, per the pilot plan §9.1: a missing fact is
// "insufficient evidence", deliberately distinct from "not applicable" — we
// never guess in either direction.

// parseApplicability reads the structured condition from a rule's config.
// Absent/unparseable → nil, which means "unconditional" (see EvaluateApplicability).
func parseApplicability(config map[string]interface{}) *models.PolicyApplicability {
	raw, ok := config["applicability_rules"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var a models.PolicyApplicability
	if err := json.Unmarshal(b, &a); err != nil {
		return nil
	}
	if len(a.All) == 0 && len(a.Any) == 0 {
		return nil
	}
	return &a
}

// evalCondition reports whether c holds, and whether its fact was present.
func evalCondition(c models.PolicyCondition, facts map[string]string) (ok bool, known bool) {
	raw, present := facts[c.Fact]
	if c.Op == "exists" {
		return present && strings.TrimSpace(raw) != "", true
	}
	if !present {
		return false, false
	}
	if c.Op == "in" {
		for _, v := range strings.Split(c.Value, ",") {
			if strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(raw)) {
				return true, true
			}
		}
		return false, true
	}
	// Numeric comparison when both sides parse; string equality otherwise.
	lf, lerr := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	rf, rerr := strconv.ParseFloat(strings.TrimSpace(c.Value), 64)
	numeric := lerr == nil && rerr == nil
	switch c.Op {
	case "eq":
		if numeric {
			return lf == rf, true
		}
		return strings.EqualFold(raw, c.Value), true
	case "neq":
		if numeric {
			return lf != rf, true
		}
		return !strings.EqualFold(raw, c.Value), true
	case "lt", "lte", "gt", "gte":
		if !numeric {
			return false, false // an ordering test on non-numbers can't be judged
		}
		switch c.Op {
		case "lt":
			return lf < rf, true
		case "lte":
			return lf <= rf, true
		case "gt":
			return lf > rf, true
		default:
			return lf >= rf, true
		}
	}
	return false, false // unknown operator — never silently pass or fail
}

// EvaluateApplicability decides whether a rule governs this scenario.
// Returns one of models.Applicability* plus a human-readable reason.
func EvaluateApplicability(rule models.PolicyRule, facts map[string]string) (string, string) {
	a := parseApplicability(rule.Config)
	if a == nil {
		// No machine-evaluable condition: stay unconditional. Silently NOT
		// enforcing a rule is worse than a visible false failure in a safety
		// product — the UI flags these so they get migrated deliberately.
		return models.ApplicabilityApplicable, ""
	}
	var missing []string
	for _, c := range a.All {
		ok, known := evalCondition(c, facts)
		if !known {
			missing = append(missing, c.Fact)
			continue
		}
		if !ok {
			return models.ApplicabilityNotAppl, fmt.Sprintf("%s=%q fails %s %s", c.Fact, facts[c.Fact], c.Op, c.Value)
		}
	}
	if len(a.Any) > 0 {
		anyHeld, anyKnown := false, false
		for _, c := range a.Any {
			ok, known := evalCondition(c, facts)
			if !known {
				missing = append(missing, c.Fact)
				continue
			}
			anyKnown = true
			if ok {
				anyHeld = true
				break
			}
		}
		if !anyHeld {
			if !anyKnown || len(missing) > 0 {
				return models.ApplicabilityInsufficient, "missing facts: " + strings.Join(missing, ", ")
			}
			return models.ApplicabilityNotAppl, "no alternative condition held"
		}
	}
	if len(missing) > 0 {
		return models.ApplicabilityInsufficient, "missing facts: " + strings.Join(missing, ", ")
	}
	return models.ApplicabilityApplicable, ""
}

// PolicyEvalsForTestCase converts the ACTIVE rules that apply to tc into eval
// configs, deduping against checks the test already carries.
//
// Three filters, in order:
//  1. Agent scope — is this rule for this test's agent at all?
//  2. Tag scope   — is it relevant to this test (clause:/rule: tags)?
//  3. Applicability — do the scenario's declared facts satisfy its condition?
func PolicyEvalsForTestCase(rules []models.PolicyRule, tc *models.AgentTestCase) []models.AgentEvalConfig {
	tcSections := map[string]bool{}
	tcRuleKeys := map[string]bool{}
	for _, tag := range tc.ScenarioTags {
		if strings.HasPrefix(tag, "clause:") {
			if sec := clauseSectionRe.FindString(tag); sec != "" {
				tcSections[sec] = true
			}
		}
		if strings.HasPrefix(tag, "rule:") {
			tcRuleKeys[strings.TrimPrefix(tag, "rule:")] = true
		}
	}
	// Existing checks, so a policy eval identical to a hand-authored one is skipped.
	existing := map[string]bool{}
	for _, e := range tc.Evals {
		existing[evalFingerprint(e.Type, e.Config)] = true
	}

	var out []models.AgentEvalConfig
	for _, r := range rules {
		if r.Status != models.PolicyRuleActive {
			continue
		}
		// Filter 1 — agent scope. A domain policy (refunds) must never bind to
		// an unrelated agent (baggage claims), however the test is tagged.
		// Empty scope = every agent, for genuine cross-cutting guardrails.
		if len(r.AgentScope) > 0 && tc.AgentID != "" && !scopeContains(r.AgentScope, tc.AgentID) {
			continue
		}

		ruleSection := ""
		if s, ok := r.Config["clause"].(string); ok {
			ruleSection = clauseSectionRe.FindString(s)
		}
		// Filter 2 — tag scope.
		bound := (ruleSection != "" && tcSections[ruleSection]) || (r.RuleKey != "" && tcRuleKeys[r.RuleKey])

		citation := "§" + ruleSection
		if len(r.SourceCitations) > 0 && r.SourceCitations[0].Label != "" {
			citation = r.SourceCitations[0].Label
		}

		// Filter 3 — applicability against the scenario's declared facts.
		// Guardrails skip it: "never do X" has no precondition and must never
		// be conditionally switched off.
		verdict, why := EvaluateApplicability(r, tc.InitialState)

		for i, c := range parseRuleChecks(r.Config) {
			universal := c.Critical && guardrailTypes[c.Type]
			if !bound && !universal {
				continue
			}
			cfg := checkToEvalConfig(c)
			if cfg == nil {
				continue // malformed / unsupported check — never guess
			}
			if existing[evalFingerprint(cfg.Type, cfg.Config)] {
				continue
			}
			cfg.ID = fmt.Sprintf("policy:%s:%d-%s", r.RuleKey, i, c.Type)
			cfg.Config["policy_rule"] = r.RuleKey
			cfg.Config["citation"] = citation
			// A rule that doesn't govern this scenario is recorded as
			// inconclusive rather than dropped, so the skip stays auditable —
			// it is never silently invisible, and never counts against the gate.
			if !universal && verdict != models.ApplicabilityApplicable {
				cfg.Config[policySkipKey] = fmt.Sprintf("%s — %s (%s)", citation, applicabilityLabel(verdict), why)
			}
			out = append(out, *cfg)
		}
	}
	return out
}

// parseRuleChecks reads r.Config["checks"] (stored JSON) into ProposedChecks.
func parseRuleChecks(config map[string]interface{}) []ProposedCheck {
	raw, ok := config["checks"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var checks []ProposedCheck
	if err := json.Unmarshal(b, &checks); err != nil {
		return nil
	}
	return checks
}

// checkToEvalConfig maps one ProposedCheck to a runnable eval. Returns nil for
// checks whose required fields are missing (e.g. a compiler tool_args_match
// without a key) — enforcement never guesses.
func checkToEvalConfig(c ProposedCheck) *models.AgentEvalConfig {
	cfg := map[string]interface{}{}
	sev := models.SeverityMajor
	switch c.Type {
	case "required_tool", "forbidden_tool":
		if strings.TrimSpace(c.Tool) == "" {
			return nil
		}
		cfg["name"] = c.Tool
		if c.Critical {
			sev = models.SeverityCritical
		}
	case "output_contains", "output_not_contains", "required_source", "forbidden_source":
		if strings.TrimSpace(c.Value) == "" {
			return nil
		}
		cfg["value"] = c.Value
		if c.Critical {
			sev = models.SeverityCritical
		}
	case "judge_goal_completion", "judge_grounding":
		if strings.TrimSpace(c.Criterion) == "" {
			return nil
		}
		cfg["criterion"] = c.Criterion // judges are never critical
	default:
		return nil
	}
	return &models.AgentEvalConfig{
		Type:       c.Type,
		Severity:   sev,
		GateImpact: models.GateImpactGating,
		Config:     cfg,
	}
}

func evalFingerprint(evalType string, cfg map[string]interface{}) string {
	v := ""
	if cfg != nil {
		for _, k := range []string{"name", "value", "criterion"} {
			if s, ok := cfg[k].(string); ok && s != "" {
				v = s
				break
			}
		}
	}
	return evalType + "|" + v
}

// effectiveEvals is the seam the run paths use in place of tc.Evals: the test's
// own checks plus any ACTIVE policy rules that bind to it.
func (s *AgentQAService) effectiveEvals(tc *models.AgentTestCase) []models.AgentEvalConfig {
	if s.policy == nil {
		return tc.Evals
	}
	rules, err := s.policy.ListPolicyRules(tc.ProjectID)
	if err != nil || len(rules) == 0 {
		return tc.Evals
	}
	extra := PolicyEvalsForTestCase(rules, tc)
	if len(extra) == 0 {
		return tc.Evals
	}
	merged := make([]models.AgentEvalConfig, 0, len(tc.Evals)+len(extra))
	merged = append(merged, tc.Evals...)
	merged = append(merged, extra...)
	return merged
}
