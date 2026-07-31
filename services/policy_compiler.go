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
	RuleKey            string                      `json:"rule_key"`
	Name               string                      `json:"name"`
	Clause             string                      `json:"clause"` // section label the rule enforces, e.g. "4.2"
	Severity           string                      `json:"severity"`
	Applicability      string                      `json:"applicability"`
	ApplicabilityRules *models.PolicyApplicability `json:"applicability_rules,omitempty"`
	RequiredFacts      []string                    `json:"required_facts,omitempty"`
	ExpectedDecision   string                      `json:"expected_decision,omitempty"`
	RequiredActions    []string                    `json:"required_actions,omitempty"`
	ProhibitedActions  []string                    `json:"prohibited_actions,omitempty"`
	RequiredEvidence   []string                    `json:"required_evidence,omitempty"`
	Checks             []ProposedCheck             `json:"checks,omitempty"`
	Ambiguous          bool                        `json:"ambiguous,omitempty"`
	Blocked            bool                        `json:"blocked,omitempty"`
	BlockReason        string                      `json:"block_reason,omitempty"`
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
    "applicability_rules": {                  // the SAME condition, machine-evaluable
      "all": [ {"fact": "fare_family", "op": "in", "value": "standard,flex"} ],
      "any": [ {"fact": "hours_since_booking", "op": "gt", "value": "24"} ]
    },
    "required_facts": ["hours_since_booking"],// facts a scenario must declare for this rule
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

APPLICABILITY — a rule must know when it does NOT govern a scenario:
- "applicability_rules" is the machine-evaluable form of "applicability". All conditions in "all" must hold; at least one in "any" must hold. Operators: eq, neq, lt, lte, gt, gte, in (comma-separated), exists.
- Use short, stable fact names a test can declare (hours_since_booking, days_until_departure, fare_family, ticket_status, payment_method). Do NOT invent facts the clause doesn't imply.
- List every fact your conditions read in "required_facts".
- If the clause states an unconditional obligation ("all refunds must go to the original payment method"), omit applicability_rules — it always applies.

Check "type" must be one of: required_tool, forbidden_tool, output_contains, output_not_contains, required_source, forbidden_source, tool_args_match, tool_order, judge_goal_completion, judge_grounding. Deterministic checks (tools/output/source) carry "tool" or "value"; judge checks carry "criterion". A judge check is NEVER critical (judges are advisory until calibrated).

TOOL NAMES — this is the most common way a compiled rule goes wrong:
- A policy document never names the agent's tools. You will be given the agent's DECLARED TOOLS. Any "tool" you put in a required_tool / forbidden_tool check MUST be copied exactly from that list.
- If the action a clause requires has no matching declared tool, do NOT invent a plausible name (e.g. "get_booking_details"). Either express the rule with output_contains / output_not_contains / judge checks instead, or set "ambiguous": true and say which tool is missing in "block_reason".
- If NO declared tools are provided, do not emit required_tool or forbidden_tool checks at all — use output/source/judge checks only.

RULES OF ENGAGEMENT — be conservative:
- Ground every rule in the clause text. Do NOT invent thresholds, numbers, dates, or fare types that the clause does not state.
- If a clause has an undefined term, an unclear threshold, an ambiguous date boundary, a missing referenced document, or unclear precedence: set "blocked": true and explain in "block_reason". Do not guess a rule for it.
- If a clause is understandable but you are unsure of one detail, set "ambiguous": true and still draft your best rule.
- Keep rules independent — do not encode precedence/override logic.
- Prefer deterministic checks; add at most one judge check per rule for the qualitative part.
- Output ONLY the JSON object. No prose outside it.`

// CompilePolicyRules runs the compiler over a snapshot's clauses. knownTools is
// the agent's declared tool inventory — checks may only reference these names.
func (s *AIService) CompilePolicyRules(ctx context.Context, snapshot *models.PolicySnapshot, clauses []models.PolicyClause, knownTools []string) (*PolicyCompileResult, error) {
	if !s.AssistantAvailable() {
		return nil, fmt.Errorf("policy compiler unavailable: Anthropic model not configured")
	}
	if len(clauses) == 0 {
		return &PolicyCompileResult{}, nil
	}

	var b strings.Builder
	if len(knownTools) > 0 {
		fmt.Fprintf(&b, "DECLARED TOOLS (the only names a tool check may use): %s\n\n", strings.Join(knownTools, ", "))
	} else {
		b.WriteString("DECLARED TOOLS: none registered — do NOT emit required_tool or forbidden_tool checks.\n\n")
	}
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
	allowed := map[string]bool{}
	for _, t := range knownTools {
		allowed[t] = true
	}
	for i := range result.Rules {
		r := &result.Rules[i]
		kept := r.Checks[:0]
		for _, c := range r.Checks {
			// Never trust a critical judge from the model — judges are advisory.
			if judgeCheckTypes[c.Type] {
				c.Critical = false
			}
			// Hard backstop for the prompt rule above: a tool check naming a
			// tool the agent doesn't declare would fail every run for a reason
			// the agent can never satisfy. Drop it and flag for a human.
			if c.Type == "required_tool" || c.Type == "forbidden_tool" {
				if !allowed[c.Tool] {
					r.Ambiguous = true
					r.BlockReason = strings.TrimSpace(r.BlockReason + fmt.Sprintf(
						" Dropped %s check for undeclared tool %q — confirm the agent's real tool name.", c.Type, c.Tool))
					continue
				}
			}
			kept = append(kept, c)
		}
		r.Checks = kept
	}
	return &result, nil
}
