package agents

import (
	"fmt"
	"time"
)

// ─── Telemetry ─────────────────────────────────────────────────
//
// All agent calls emit a structured AgentEvent.  No PII, no raw DOM snapshots,
// no credential values are ever included.  Only the input_hash is stored.

// LogAgentEvent prints a structured telemetry line and returns an AgentEvent
// suitable for persistence in the agent_events table.
//
// outcome must be one of: accepted | rejected | pending | auto_applied | error
func LogAgentEvent(req *AgentBridgeRequest, result *AgentBridgeResult, outcome string, errMsg string) AgentEvent {
	now := time.Now().UTC()

	ev := AgentEvent{
		ProjectID:  req.ProjectID,
		RunID:      req.RunID,
		AgentType:  result.AgentType,
		Trigger:    req.Trigger,
		Confidence: result.Confidence,
		DurationMS: result.DurationMS,
		Outcome:    outcome,
		InputHash:  result.HealerResult.Provenance.InputHash,
		ErrorMsg:   errMsg,
		CreatedAt:  now,
	}
	if result.HealerResult == nil {
		// Use bridge-level call ID for non-healer agents
		ev.InputHash = result.AgentCallID
	}

	fmt.Printf("[agent-telemetry] agent=%s trigger=%s confidence=%.2f duration_ms=%d outcome=%s project=%s\n",
		ev.AgentType, ev.Trigger, ev.Confidence, ev.DurationMS, ev.Outcome, ev.ProjectID)

	return ev
}
