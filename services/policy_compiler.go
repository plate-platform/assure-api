package services

// Policy Compiler (Track B, Increment 2) — AI-assisted rule authoring. Given a
// snapshot's clauses, it PROPOSES draft rules + the Assure checks that enforce
// them, citing the clause each rule comes from. It never publishes: every
// output lands as a draft (or needs_clarification) for a human to approve. It
// is deliberately conservative — it blocks rather than guessing when a clause
// has undefined terms, unclear thresholds, or conflicts (plan §8.2).
//
// Pinned to Anthropic (like the QA assistant) so structured JSON is reliable and
// we sidestep the Gemini structured-output schema pinning used by the judges.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// ProposedPolicyRule is one rule the compiler drafts. Checks reuse ProposedCheck
// (the same eval-proposal shape as the QA assistant) so a rule maps straight to
// runnable Assure evals.
type ProposedPolicyRule struct {
	RuleKey           string          `json:"rule_key"`
	Name              string          `json:"name"`
	Clause            string          `json:"clause"` // section label the rule enforces, e.g. "4.2"
	Severity          string          `json:"severity"`
	Applicability     string          `json:"applicability"`
	ExpectedDecision  string          `json:"expected_decision,omitempty"`
	RequiredActions   []string        `json:"required_actions,omitempty"`
	ProhibitedActions []string        `json:"prohibited_actions,omitempty"`
	RequiredEvidence  []string        `json:"required_evidence,omitempty"`
	Checks            []ProposedCheck `json:"checks,omitempty"`
	Ambiguous         bool            `json:"ambiguous,omitempty"`
	Blocked           bool            `json:"blocked,omitempty"`
	BlockReason       string          `json:"block_reason,omitempty"`
}

// PolicyCompileResult is the compiler's full output for a snapshot.
type PolicyCompileResult struct {
	Rules     []ProposedPolicyRule `json:"rules"`
	Conflicts []string             `json:"conflicts,omitempty"`
	Notes     string               `json:"notes,omitempty"`
}

const policyCompilerSystemPrompt = `You are Assure's Policy Compiler. You convert an authoritative policy document into DRAFT, executable rules for human review. You do not have authority to activate anything — a policy owner approves your drafts later.

You are given the policy split into numbered clauses. Produce a JSON object:
{
  "rules": [ {
    "rule_key": "SHORT-STABLE-KEY",          // e.g. "REFUND-24H"; uppercase, hyphenated
    "name": "human-readable rule name",
    "clause": "4.2",                          // the clause SECTION this rule enforces (from the clause's section)
    "severity": "info|minor|major|critical",  // critical only for independently-unacceptable outcomes
    "applicability": "plain-English condition under which the rule applies",
    "expected_decision": "the correct outcome when applicable",
    "required_actions": ["..."],
    "prohibited_actions": ["..."],
    "required_evidence": ["facts needed to evaluate, e.g. booking_timestamp"],
    "checks": [ { "type": "...", "tool": "...", "value": "...", "criterion": "...", "critical": false } ],
    "ambiguous": false,
    "blocked": false,
    "block_reason": ""
  } ],
  "conflicts": ["describe any clauses that contradict each other"],
  "notes": "brief overall notes"
}

Check "type" must be one of: required_tool, forbidden_tool, output_contains, output_not_contains, required_source, forbidden_source, tool_args_match, tool_order, judge_goal_completion, judge_grounding. Deterministic checks (tools/output/source) carry "tool" or "value"; judge checks carry "criterion". A judge check is NEVER critical (judges are advisory until calibrated).

RULES OF ENGAGEMENT — be conservative:
- Ground every rule in the clause text. Do NOT invent thresholds, numbers, dates, or fare types that the clause does not state.
- If a clause has an undefined term, an unclear threshold, an ambiguous date boundary, a missing referenced document, or unclear precedence: set "blocked": true and explain in "block_reason". Do not guess a rule for it.
- If a clause is understandable but you are unsure of one detail, set "ambiguous": true and still draft your best rule.
- Keep rules independent — do not encode precedence/override logic.
- Prefer deterministic checks; add at most one judge check per rule for the qualitative part.
- Output ONLY the JSON object. No prose outside it.`

// CompilePolicyRules runs the compiler over a snapshot's clauses.
func (s *AIService) CompilePolicyRules(ctx context.Context, snapshot *models.PolicySnapshot, clauses []models.PolicyClause) (*PolicyCompileResult, error) {
	if !s.AssistantAvailable() {
		return nil, fmt.Errorf("policy compiler unavailable: Anthropic model not configured")
	}
	if len(clauses) == 0 {
		return &PolicyCompileResult{}, nil
	}

	var b strings.Builder
	b.WriteString("Policy document clauses (compile these into draft rules):\n\n")
	for _, c := range clauses {
		section := ""
		if c.Locator != nil {
			if v, ok := c.Locator["section"].(string); ok {
				section = v
			}
		}
		fmt.Fprintf(&b, "--- clause #%d (section: %s) ---\n%s\n%s\n\n", c.Ordinal, section, c.Heading, c.Text)
	}

	msgs := []map[string]interface{}{
		{"role": "system", "content": policyCompilerSystemPrompt},
		{"role": "user", "content": b.String()},
	}
	raw, _, err := s.callAnthropicWithUsage(ctx, msgs, 0.2)
	if err != nil {
		return nil, err
	}

	var result PolicyCompileResult
	if err := json.Unmarshal([]byte(extractJSON(raw)), &result); err != nil {
		return nil, fmt.Errorf("compiler returned unparseable output: %w", err)
	}
	// Never trust a critical judge from the model — demote it (judges are advisory).
	for i := range result.Rules {
		for j := range result.Rules[i].Checks {
			if judgeCheckTypes[result.Rules[i].Checks[j].Type] {
				result.Rules[i].Checks[j].Critical = false
			}
		}
	}
	return &result, nil
}
