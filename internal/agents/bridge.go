package agents

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ─── Agent Bridge ──────────────────────────────────────────────
//
// Bridge is the single entry point for all agent interactions.
// It dispatches to the appropriate agent (healer, generator, planner),
// enforces confidence thresholds, and returns a unified result.
//
// The bridge NEVER applies changes directly.  It returns suggestions
// with a RequiresReview flag and an AutoApplied flag that callers use
// to decide how to proceed.
//
// Feature flag: if ProjectAgentCfg.Enabled is false, Run() is a no-op
// and returns ErrAgentsDisabled.

// ErrAgentsDisabled is returned when agents are not enabled for a project.
var ErrAgentsDisabled = fmt.Errorf("playwright agents not enabled for this project")

// Run is the main dispatcher.  Call this from the import pipeline or
// the runtime execution loop.
//
//	req.Trigger  determines which agent is selected:
//	  TriggerUnresolvedHelper  → Generator
//	  TriggerUnresolvedLocator → Healer (import-time; no DOM needed)
//	  TriggerRuntimeHeal       → MCP capture → Healer
//	  TriggerPartialImport /
//	  TriggerLowReplayability  → Planner
//
//	mcpCapture is optional.  When provided (non-nil) and trigger is
//	TriggerRuntimeHeal, the bridge calls it to populate RuntimeContext
//	before invoking the Healer.
func Run(ctx context.Context, req *AgentBridgeRequest, mcpCapture MCPCaptureFunc) (*AgentBridgeResult, error) {
	if !req.Config.Enabled {
		return nil, ErrAgentsDisabled
	}
	if req.AIAPIKey == "" {
		return nil, fmt.Errorf("agent bridge: no API key configured")
	}

	start := time.Now()
	callID := uuid.New().String()

	result := &AgentBridgeResult{
		AgentCallID:    callID,
		Trigger:        req.Trigger,
		RequiresReview: true,
	}

	switch req.Trigger {

	// ── Generator: expand an unresolved helper call ───────────
	case TriggerUnresolvedHelper:
		result.AgentType = AgentGenerator
		genResult, err := RunGenerator(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("generator: %w", err)
		}
		result.Confidence = genResult.Confidence
		result.SuggestedSteps = genResult.Steps
		result.Reason = genResult.Reasoning
		logBridgeResult(req, result, start)
		return applyThresholds(result, req.Config), nil

	// ── Healer (import-time): repair an unresolved locator ────
	case TriggerUnresolvedLocator:
		// No DOM snapshot at import time; feed only code context.
		// Use a lightweight RuntimeContext built from the step itself.
		if req.RuntimeCtx == nil {
			req.RuntimeCtx = &RuntimeContext{
				OriginalSelector: req.Step.Selector,
				SelectorType:     req.Step.SelectorType,
				StepType:         req.Step.Action,
				ErrorMessage:     "import-time: locator variable not resolved",
			}
		}
		result.AgentType = AgentHealer
		healResult, err := RunHealer(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("healer (import): %w", err)
		}
		result.Confidence = healResult.Confidence
		result.HealerResult = healResult
		result.Reason = healResult.Reasoning
		logBridgeResult(req, result, start)
		return applyThresholds(result, req.Config), nil

	// ── Healer (runtime): DOM-aware selector repair ────────────
	case TriggerRuntimeHeal:
		result.AgentType = AgentHealer
		// Optionally capture live DOM before calling the healer
		if mcpCapture != nil && req.RuntimeCtx != nil {
			snap, snapErr := mcpCapture(req.RuntimeCtx.PageURL, req.RuntimeCtx.OriginalSelector, req.Config.MaxDOMBytes)
			if snapErr == nil && snap != nil {
				req.RuntimeCtx.DOMSnapshot = snap.DOMSnapshot
				req.RuntimeCtx.ARIATree = snap.ARIATree
				fmt.Printf("[agent-bridge] MCP snapshot captured (%d bytes DOM, %d bytes ARIA)\n",
					len(snap.DOMSnapshot), len(snap.ARIATree))
			} else {
				fmt.Printf("[agent-bridge] MCP capture skipped: %v\n", snapErr)
			}
		}
		healResult, err := RunHealer(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("healer (runtime): %w", err)
		}
		result.Confidence = healResult.Confidence
		result.HealerResult = healResult
		result.Reason = healResult.Reasoning
		logBridgeResult(req, result, start)
		return applyThresholds(result, req.Config), nil

	// ── Planner: analyze a partial or low-replay import ────────
	case TriggerPartialImport, TriggerLowReplayability:
		result.AgentType = AgentPlanner
		planResult, err := RunPlanner(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("planner: %w", err)
		}
		result.Confidence = planResult.Confidence
		result.PlannerResult = planResult
		result.Reason = planResult.GapAnalysis
		logBridgeResult(req, result, start)
		return applyThresholds(result, req.Config), nil

	default:
		return nil, fmt.Errorf("agent bridge: unknown trigger %q", req.Trigger)
	}
}

// applyThresholds sets RequiresReview and AutoApplied based on confidence
// and the project's configured thresholds.  ONLY runtime heals at ≥ auto-heal
// threshold are marked AutoApplied — import-time suggestions always need review.
func applyThresholds(result *AgentBridgeResult, cfg ProjectAgentCfg) *AgentBridgeResult {
	switch {
	case result.Confidence >= cfg.AutoHealThreshold && result.Trigger == TriggerRuntimeHeal:
		result.RequiresReview = false
		result.AutoApplied = true
	case result.Confidence >= cfg.ReviewThreshold:
		result.RequiresReview = true
		result.AutoApplied = false
	default:
		// Low confidence — surface as suggestion only, never auto-apply
		result.RequiresReview = true
		result.AutoApplied = false
	}
	return result
}

func logBridgeResult(req *AgentBridgeRequest, result *AgentBridgeResult, start time.Time) {
	result.DurationMS = time.Since(start).Milliseconds()
	fmt.Printf("[agent-bridge] agent=%s trigger=%s confidence=%.2f duration_ms=%d auto_applied=%v project=%s\n",
		result.AgentType, result.Trigger, result.Confidence, result.DurationMS, result.AutoApplied, req.ProjectID)
}
