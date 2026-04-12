package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// ─── Healer Agent ──────────────────────────────────────────────
//
// Repairs broken selectors.
//
// Called:
//   • import-time: unresolved_locator steps
//   • runtime:     step fails + deterministic healing score < 50
//
// Input:  original selector, selector type, DOM/ARIA snapshot, error, page URL
// Output: HealerResult with repaired selector + confidence

const healerSystemPrompt = `You are a selector repair agent embedded in Assure, an AI-native test automation platform.
A browser automation step has failed because its selector no longer matches any element in the DOM.
Using the current DOM snapshot and ARIA tree provided, suggest the best alternative selector.

Rules:
- NEVER suggest index-based selectors such as nth-child or position().
- Prefer [data-test] or [data-testid] attributes when visible in the DOM.
- Fall back to aria role-based selectors, then text-based, then CSS class.
- Do NOT invent selectors that are not present in the DOM snapshot.
- Respond ONLY with valid JSON — no markdown, no explanation outside the JSON.`

const healerUserTemplate = `Step that failed:
  Action: %s
  Original selector: %s
  Selector type: %s
  Error: %s
  Page URL: %s

ARIA Tree (truncated):
%s

DOM Snapshot (truncated):
%s

Suggest a replacement selector. Respond ONLY with this JSON:
{
  "repaired_selector": "...",
  "selector_type": "css|xpath|role|text|data-test",
  "confidence": 0.0,
  "strategy": "...",
  "reasoning": "..."
}`

type rawHealerResponse struct {
	RepairedSelector string  `json:"repaired_selector"`
	SelectorType     string  `json:"selector_type"`
	Confidence       float64 `json:"confidence"`
	Strategy         string  `json:"strategy"`
	Reasoning        string  `json:"reasoning"`
}

// RunHealer calls the Healer Agent for a broken selector.
func RunHealer(ctx context.Context, req *AgentBridgeRequest) (*HealerResult, error) {
	if req.RuntimeCtx == nil {
		return nil, fmt.Errorf("healer requires runtime context (DOM snapshot)")
	}
	if req.AIAPIKey == "" {
		return nil, fmt.Errorf("no AI API key configured")
	}

	domSnap := req.RuntimeCtx.DOMSnapshot
	if len(domSnap) > req.Config.MaxDOMBytes {
		domSnap = domSnap[:req.Config.MaxDOMBytes] + "\n[truncated]"
	}
	ariaTree := req.RuntimeCtx.ARIATree
	if len(ariaTree) > 8192 {
		ariaTree = ariaTree[:8192] + "\n[truncated]"
	}

	userPrompt := fmt.Sprintf(healerUserTemplate,
		req.RuntimeCtx.StepType,
		req.RuntimeCtx.OriginalSelector,
		req.RuntimeCtx.SelectorType,
		sanitiseError(req.RuntimeCtx.ErrorMessage),
		req.RuntimeCtx.PageURL,
		ariaTree,
		domSnap,
	)

	prov := NewProvenance(AgentHealer, req.Config.AgentModel, map[string]string{
		"trigger":           string(req.Trigger),
		"original_selector": req.RuntimeCtx.OriginalSelector,
		"page_url":          req.RuntimeCtx.PageURL,
	})

	raw, err := callChatCompletion(ctx, req.Config.AgentEndpoint, req.AIAPIKey, req.Config.AgentModel, healerSystemPrompt, userPrompt)
	if err != nil {
		return nil, fmt.Errorf("healer agent call failed: %w", err)
	}

	var parsed rawHealerResponse
	if jsonStr := extractJSON(raw); jsonStr != "" {
		if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
			return nil, fmt.Errorf("healer response parse error: %w", err)
		}
	} else {
		return nil, fmt.Errorf("healer returned non-JSON response")
	}

	conf := HealerConfidenceFromRaw(parsed.Confidence)

	return &HealerResult{
		RepairedSelector: parsed.RepairedSelector,
		OriginalSelector: req.RuntimeCtx.OriginalSelector,
		SelectorType:     parsed.SelectorType,
		Confidence:       conf,
		Strategy:         parsed.Strategy,
		Reasoning:        parsed.Reasoning,
		Provenance:       prov,
	}, nil
}

// sanitiseError strips any credential-like tokens from error messages
// before sending to the agent.
func sanitiseError(errMsg string) string {
	// Remove anything that looks like a bearer token
	bearerRe := regexp.MustCompile(`(?i)bearer\s+\S+`)
	errMsg = bearerRe.ReplaceAllString(errMsg, "Bearer [redacted]")
	// Truncate
	if len(errMsg) > 400 {
		errMsg = errMsg[:400] + "..."
	}
	return errMsg
}

// extractJSON extracts the first JSON object from a string that may contain
// markdown code fences or surrounding prose.
func extractJSON(s string) string {
	// Strip ```json ... ``` fences
	s = strings.TrimSpace(s)
	if idx := strings.Index(s, "```json"); idx != -1 {
		s = s[idx+7:]
		if end := strings.Index(s, "```"); end != -1 {
			s = s[:end]
		}
	} else if idx := strings.Index(s, "```"); idx != -1 {
		s = s[idx+3:]
		if end := strings.Index(s, "```"); end != -1 {
			s = s[:end]
		}
	}
	s = strings.TrimSpace(s)
	// Find first { ... }
	start := strings.Index(s, "{")
	if start == -1 {
		return ""
	}
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return ""
}
