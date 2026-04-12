package agents

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ─── Provenance tagging ────────────────────────────────────────
//
// Every AI-sourced step or selector carries an immutable Provenance block
// that records who generated it, when, and from what inputs.  The block is
// written at suggestion creation and never mutated.

// NewProvenance creates a Provenance record for an agent call.
// inputPayload is the request that was sent to the agent (must not contain
// secrets — callers must sanitise before passing here).
func NewProvenance(agentType AgentType, model string, inputPayload interface{}) Provenance {
	callID := uuid.New().String()

	// SHA-256 of the JSON-encoded, anonymised input for traceability without PII.
	inputHash := "unknown"
	if b, err := json.Marshal(inputPayload); err == nil {
		sum := sha256.Sum256(b)
		inputHash = fmt.Sprintf("%x", sum[:8]) // first 8 bytes is enough for tracing
	}

	return Provenance{
		Source:      agentType,
		Model:       model,
		Timestamp:   time.Now().UTC(),
		InputHash:   inputHash,
		AgentCallID: callID,
	}
}

// TagStepsWithProvenance stamps every SuggestedStep in a slice with the
// given Provenance (used so steps produced in bulk all share one call ID).
func TagStepsWithProvenance(steps []SuggestedStep, p Provenance) []SuggestedStep {
	for i := range steps {
		steps[i].Provenance = p
	}
	return steps
}
