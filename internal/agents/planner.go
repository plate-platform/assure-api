package agents

import (
	"context"
	"encoding/json"
	"fmt"
)

// ─── Planner Agent ─────────────────────────────────────────────
//
// Understands test intent for partial imports with low replayability.
// Maps unresolved steps to intent blocks and identifies coverage gaps.
//
// Called when:
//   • ImportResult.ProjectConfidence < 60
//   • More than 20% of steps are unresolved_helper
//   • User explicitly requests "Analyze import"

const plannerSystemPrompt = `You are a software test planning assistant embedded in Assure, an AI-native test automation platform.
Your role is to analyze partially imported Playwright tests and identify the intent behind each test and group of steps.
You do NOT run code. You output structured JSON only.

Rules:
- Only map steps that already exist — do not invent new steps
- If uncertain about intent, set confidence below 0.60
- suggested_type must be one of: click, fill, navigate, assert_text, assert_value, wait, select_option
- Respond ONLY with valid JSON — no markdown, no prose outside the JSON`

const plannerUserTemplate = `The following test was imported from a Playwright suite. Some steps could not be resolved.
Analyze the full test and the resolved steps to infer the intent.

Test description: %s
Base URL: %s
Framework: Playwright / TypeScript

RESOLVED STEPS:
%s

UNRESOLVED STEPS:
%s

Respond ONLY with this JSON:
{
  "primary_flow": "...",
  "phases": ["phase1", "phase2"],
  "step_intents": [
    {"step_index": 0, "intent": "...", "suggested_type": "click"}
  ],
  "gap_analysis": "...",
  "confidence": 0.0
}`

type rawPlannerStepIntent struct {
	StepIndex     int    `json:"step_index"`
	Intent        string `json:"intent"`
	SuggestedType string `json:"suggested_type"`
}

type rawPlannerResponse struct {
	PrimaryFlow string                 `json:"primary_flow"`
	Phases      []string               `json:"phases"`
	StepIntents []rawPlannerStepIntent `json:"step_intents"`
	GapAnalysis string                 `json:"gap_analysis"`
	Confidence  float64                `json:"confidence"`
}

// RunPlanner calls the Planner Agent for a partial import.
func RunPlanner(ctx context.Context, req *AgentBridgeRequest) (*PlannerResult, error) {
	if req.AIAPIKey == "" {
		return nil, fmt.Errorf("no AI API key configured")
	}

	resolvedLines := ""
	unresolvedLines := ""
	for i, s := range req.SurroundingSteps {
		line := fmt.Sprintf("- [%s] %s", s.Action, s.Description)
		if s.NodeType == "HELPER_CALL" || s.NodeType == "unresolved_locator" {
			unresolvedLines += fmt.Sprintf("- step %d: method=%s\n", i, s.Action)
		} else {
			resolvedLines += line + "\n"
		}
	}
	if resolvedLines == "" {
		resolvedLines = "(none)"
	}
	if unresolvedLines == "" {
		unresolvedLines = "(none)"
	}

	userPrompt := fmt.Sprintf(plannerUserTemplate,
		req.TestDescription,
		req.BaseURL,
		resolvedLines,
		unresolvedLines,
	)

	prov := NewProvenance(AgentPlanner, req.Config.AgentModel, map[string]string{
		"trigger":     string(req.Trigger),
		"description": req.TestDescription,
		"base_url":    req.BaseURL,
	})

	raw, err := callChatCompletion(ctx, req.Config.AgentEndpoint, req.AIAPIKey, req.Config.AgentModel, plannerSystemPrompt, userPrompt)
	if err != nil {
		return nil, fmt.Errorf("planner agent call failed: %w", err)
	}

	jsonStr := extractJSON(raw)
	if jsonStr == "" {
		return nil, fmt.Errorf("planner returned non-JSON response")
	}

	var parsed rawPlannerResponse
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return nil, fmt.Errorf("planner response parse error: %w", err)
	}

	conf := HealerConfidenceFromRaw(parsed.Confidence)
	intents := make([]PlannerStepIntent, 0, len(parsed.StepIntents))
	for _, si := range parsed.StepIntents {
		intents = append(intents, PlannerStepIntent{
			StepIndex:     si.StepIndex,
			Intent:        si.Intent,
			SuggestedType: si.SuggestedType,
		})
	}

	return &PlannerResult{
		PrimaryFlow: parsed.PrimaryFlow,
		Phases:      parsed.Phases,
		StepIntents: intents,
		GapAnalysis: parsed.GapAnalysis,
		Confidence:  conf,
		Provenance:  prov,
	}, nil
}
