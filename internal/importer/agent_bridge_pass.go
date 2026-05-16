// DEPRECATED — Plan 03 Phase 2f.
//
// Agent-bridge importer pass; depends on agents/. In the enterprise overlay
// this should run against drivers.AIProvider. Kept here for one release.
package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/plate-platform/assure-api/internal/agents"
	"github.com/plate-platform/assure-api/models"
)

// ─── Stage 4e: Agent Bridge Pass ──────────────────────────────
//
// Walk the semantic model after all deterministic resolution stages.
// For each step that is still unresolved (NodeHelperCall with
// is_locator_ref=true, or remaining unresolved_helper), call the
// Agent Bridge to generate a suggestion.
//
// Results go into ImportResult.AgentSuggestions — they are NEVER
// applied automatically during import.  The user reviews each one.
//
// This stage is a complete no-op when:
//   • no AI API key is configured
//   • playwright_agents_enabled is false for the project

// RunAgentBridgePass runs the Agent Bridge over the semantic model and
// returns suggestions for any unresolved steps.
func RunAgentBridgePass(ctx context.Context, model *SemanticModel, index *FileIndex, config *ImportConfig) ([]models.AgentSuggestion, []string) {
	var warnings []string
	var suggestions []models.AgentSuggestion

	if config.AIAPIKey == "" {
		return suggestions, warnings
	}

	agentCfg := agents.ProjectAgentCfg{
		Enabled:           true, // we already checked AIAPIKey above
		AutoHealThreshold: 0.80,
		ReviewThreshold:   0.50,
		AgentEndpoint:     "",   // use default (OpenAI)
		AgentModel:        config.AIModel,
		MaxDOMBytes:       32768,
	}
	if agentCfg.AgentModel == "" {
		agentCfg.AgentModel = "gpt-4o"
	}

	// Collect all steps across suites
	type indexedStep struct {
		step        SemanticStep
		globalIndex int
		localIndex  int            // position of this step within allSteps
		suiteName   string
		testName    string
		allSteps    []SemanticStep // the full test's steps for context
	}

	var candidates []indexedStep
	globalIdx := 0

	collect := func(steps []SemanticStep, suiteName, testName string) {
		for localIdx, s := range steps {
			if shouldTriggerAgent(s) {
				candidates = append(candidates, indexedStep{
					step:        s,
					globalIndex: globalIdx,
					localIndex:  localIdx,
					suiteName:   suiteName,
					testName:    testName,
					allSteps:    steps,
				})
			}
			globalIdx++
		}
	}

	for _, suite := range model.Suites {
		for _, test := range suite.Tests {
			collect(test.Steps, suite.Name, test.Name)
		}
	}

	if len(candidates) == 0 {
		return suggestions, warnings
	}

	// Cap the number of agent calls per import to avoid excessive latency.
	// Candidates are already ordered by global step index so we keep the first N.
	const maxAgentCalls = 20
	if len(candidates) > maxAgentCalls {
		fmt.Printf("[agent-bridge-pass] capping %d candidates to %d\n", len(candidates), maxAgentCalls)
		candidates = candidates[:maxAgentCalls]
	}

	fmt.Printf("[agent-bridge-pass] %d steps need agent assistance\n", len(candidates))

	// Run agent calls concurrently with a semaphore to bound parallelism.
	const concurrency = 5
	type result struct {
		sug models.AgentSuggestion
		err error
		idx int // candidate index for ordering
	}

	sem := make(chan struct{}, concurrency)
	results := make([]result, len(candidates))
	var wg sync.WaitGroup

	for i, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(i int, c indexedStep) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			trigger := triggerForStep(c.step)
			surrounding := buildSurroundingContext(c.allSteps, c.localIndex, 3)

			req := &agents.AgentBridgeRequest{
				Trigger:          trigger,
				ProjectID:        "",
				StepIndex:        c.globalIndex,
				Step:             stepToImportCtx(c.step),
				SurroundingSteps: surrounding,
				TestDescription:  c.testName,
				BaseURL:          index.BaseURL,
				Config:           agentCfg,
				AIAPIKey:         config.AIAPIKey,
			}

			r, err := agents.Run(ctx, req, nil)
			if err != nil {
				results[i] = result{idx: i, err: err}
				return
			}

			payloadMap := resultToMap(r)
			results[i] = result{
				idx: i,
				sug: models.AgentSuggestion{
					StepIndex:  c.globalIndex,
					Trigger:    string(trigger),
					AgentType:  string(r.AgentType),
					Confidence: r.Confidence,
					Status:     models.AgentSuggestionPending,
					Payload:    payloadMap,
				},
			}
			fmt.Printf("[agent-bridge-pass] step %d: agent=%s confidence=%.2f\n",
				c.globalIndex, r.AgentType, r.Confidence)
		}(i, c)
	}
	wg.Wait()

	// Collect in order, accumulate warnings
	for _, r := range results {
		if r.err != nil {
			if r.err != agents.ErrAgentsDisabled {
				warnings = append(warnings, fmt.Sprintf("agent bridge step %d: %v", candidates[r.idx].globalIndex, r.err))
			}
			continue
		}
		if r.sug.AgentType != "" {
			suggestions = append(suggestions, r.sug)
		}
	}

	return suggestions, warnings
}

// shouldTriggerAgent returns true for steps that qualify for agent assistance.
func shouldTriggerAgent(s SemanticStep) bool {
	if s.NodeType != NodeHelperCall {
		return false
	}
	// unresolved_locator steps
	if isLocator, _ := s.Metadata["is_locator_ref"].(bool); isLocator {
		return true
	}
	// unresolved_helper steps (ai_expander also failed)
	if s.AIExpanded {
		return false // already handled
	}
	return true
}

// triggerForStep maps a step's properties to the correct AgentTrigger.
func triggerForStep(s SemanticStep) agents.AgentTrigger {
	if isLocator, _ := s.Metadata["is_locator_ref"].(bool); isLocator {
		return agents.TriggerUnresolvedLocator
	}
	return agents.TriggerUnresolvedHelper
}

// stepToImportCtx converts a SemanticStep to an agents.ImportStepContext.
func stepToImportCtx(s SemanticStep) agents.ImportStepContext {
	return agents.ImportStepContext{
		NodeType:     string(s.NodeType),
		Action:       s.Action,
		Selector:     s.Selector,
		SelectorType: s.SelectorType,
		Value:        s.Value,
		Description:  s.Description,
	}
}

// buildSurroundingContext returns up to n steps before and after idx.
func buildSurroundingContext(steps []SemanticStep, idx, n int) []agents.ImportStepContext {
	var ctx []agents.ImportStepContext
	start := idx - n
	if start < 0 {
		start = 0
	}
	end := idx + n + 1
	if end > len(steps) {
		end = len(steps)
	}
	for _, s := range steps[start:end] {
		ctx = append(ctx, stepToImportCtx(s))
	}
	return ctx
}

// resultToMap serialises an AgentBridgeResult into a map[string]interface{}
// for storage as JSONB.
func resultToMap(r *agents.AgentBridgeResult) map[string]interface{} {
	b, err := json.Marshal(r)
	if err != nil {
		return map[string]interface{}{"error": err.Error()}
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		return map[string]interface{}{"raw": string(b)}
	}
	return m
}
