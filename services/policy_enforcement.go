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
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// guardrailTypes are prohibition checks safe to apply project-wide.
var guardrailTypes = map[string]bool{
	"forbidden_tool":   true,
	"forbidden_source": true,
}

var clauseSectionRe = regexp.MustCompile(`\d+(?:\.\d+)*`)

// PolicyEvalsForTestCase converts the ACTIVE rules that apply to tc into eval
// configs, deduping against checks the test already carries.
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
		ruleSection := ""
		if s, ok := r.Config["clause"].(string); ok {
			ruleSection = clauseSectionRe.FindString(s)
		}
		bound := (ruleSection != "" && tcSections[ruleSection]) || (r.RuleKey != "" && tcRuleKeys[r.RuleKey])

		citation := "§" + ruleSection
		if len(r.SourceCitations) > 0 && r.SourceCitations[0].Label != "" {
			citation = r.SourceCitations[0].Label
		}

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
