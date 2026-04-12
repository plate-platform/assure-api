package agents

import (
	"context"
	"encoding/json"
	"fmt"
)

// ─── Generator Agent ───────────────────────────────────────────
//
// Expands unresolved helper method calls into concrete test steps.
//
// Called when:
//   • step.type == "unresolved_helper" after Stage 4c + 4d both failed
//   • confidence < 50% on a test import
//
// Output goes into ImportResult.AgentSuggestions — NOT directly into steps.
// The user must review and accept each suggestion before it is applied.

const generatorSystemPrompt = `You are a test step generator embedded in Assure, an AI-native test automation platform.
Given a helper method call that could not be resolved from source, generate the concrete browser automation steps that this helper most likely performs.

Rules:
- Use ONLY these step types: click, fill, navigate, assert_text, assert_value, wait, select_option, check, expect_url
- Never guess credentials, passwords, or tokens — use variable placeholders like ${PASSWORD}
- Never invent selectors that are not realistic for a web application
- Be conservative: if unsure, set confidence below 0.50
- Respond ONLY with valid JSON — no markdown, no explanation outside the JSON`

const generatorUserTemplate = `The following helper method was called in a Playwright test but its source is unavailable.

Method called: %s(%s)
Class: %s
Base URL: %s

Steps BEFORE this call (context):
%s

Steps AFTER this call (context):
%s

Generate the most likely concrete steps.

Respond ONLY with this JSON:
{
  "method_intent": "...",
  "steps": [
    {"type": "...", "selector": "...", "value": "...", "description": "..."}
  ],
  "confidence": 0.0,
  "reasoning": "..."
}`

type rawGeneratedStep struct {
	Type        string `json:"type"`
	Selector    string `json:"selector"`
	Value       string `json:"value"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

type rawGeneratorResponse struct {
	MethodIntent string             `json:"method_intent"`
	Steps        []rawGeneratedStep `json:"steps"`
	Confidence   float64            `json:"confidence"`
	Reasoning    string             `json:"reasoning"`
}

// RunGenerator calls the Generator Agent for an unresolved helper method.
func RunGenerator(ctx context.Context, req *AgentBridgeRequest) (*GeneratorResult, error) {
	if req.AIAPIKey == "" {
		return nil, fmt.Errorf("no AI API key configured")
	}

	// Build surrounding step context (prev/next 3 steps)
	prevLines := formatStepContext(req.SurroundingSteps, req.StepIndex, true)
	nextLines := formatStepContext(req.SurroundingSteps, req.StepIndex, false)

	parts := splitAction(req.Step.Action)
	className := parts[0]
	methodName := parts[1]

	userPrompt := fmt.Sprintf(generatorUserTemplate,
		methodName, req.Step.Value,
		className,
		req.BaseURL,
		prevLines,
		nextLines,
	)

	prov := NewProvenance(AgentGenerator, req.Config.AgentModel, map[string]string{
		"trigger":     string(req.Trigger),
		"action":      req.Step.Action,
		"description": req.Step.Description,
	})

	raw, err := callChatCompletion(ctx, req.Config.AgentEndpoint, req.AIAPIKey, req.Config.AgentModel, generatorSystemPrompt, userPrompt)
	if err != nil {
		return nil, fmt.Errorf("generator agent call failed: %w", err)
	}

	jsonStr := extractJSON(raw)
	if jsonStr == "" {
		return nil, fmt.Errorf("generator returned non-JSON response")
	}

	var parsed rawGeneratorResponse
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return nil, fmt.Errorf("generator response parse error: %w", err)
	}

	conf := HealerConfidenceFromRaw(parsed.Confidence)

	steps := make([]SuggestedStep, 0, len(parsed.Steps))
	for _, s := range parsed.Steps {
		if s.Type == "" {
			continue
		}
		steps = append(steps, SuggestedStep{
			Type:              s.Type,
			Selector:          s.Selector,
			Value:             s.Value,
			URL:               s.URL,
			Description:       s.Description,
			Confidence:        conf,
			Provenance:        prov,
			ReplacesStepIndex: req.StepIndex,
		})
	}

	return &GeneratorResult{
		MethodIntent: parsed.MethodIntent,
		Steps:        steps,
		Confidence:   conf,
		Reasoning:    parsed.Reasoning,
		Provenance:   prov,
	}, nil
}

// formatStepContext returns a bulleted list of steps before (isPrev=true)
// or after (isPrev=false) the given stepIndex in the surrounding slice.
func formatStepContext(steps []ImportStepContext, idx int, isPrev bool) string {
	if len(steps) == 0 {
		return "(none)"
	}
	out := ""
	for i, s := range steps {
		if isPrev && i < idx {
			out += fmt.Sprintf("- [%s] %s\n", s.Action, s.Description)
		} else if !isPrev && i > idx {
			out += fmt.Sprintf("- [%s] %s\n", s.Action, s.Description)
		}
	}
	if out == "" {
		return "(none)"
	}
	return out
}

// splitAction splits "objectName.methodName" into two parts.
func splitAction(action string) [2]string {
	for i, c := range action {
		if c == '.' {
			return [2]string{action[:i], action[i+1:]}
		}
	}
	return [2]string{"Unknown", action}
}
