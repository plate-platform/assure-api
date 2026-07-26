package services

// User simulator (Agent QA — dynamic multi-turn). An AI role-plays the user
// from a persona and writes the next message given the transcript so far, so
// testers don't have to script every turn. The simulator ends the
// conversation by emitting a [DONE] sentinel (goal reached or nothing left to
// say); the runner also stops at MaxTurns.
//
// This is the "user" side only — it never evaluates the agent. The agent's
// replies are judged by the same evals/gates/goal-judge as scripted tests.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// conversationSimulator is the seam the runner needs; *AIService satisfies it.
type conversationSimulator interface {
	// NextUserMessage returns the simulated user's next message and whether
	// the conversation is over. history alternates user/assistant, oldest
	// first, and does NOT yet include the message being generated.
	NextUserMessage(ctx context.Context, persona string, history []AgentMessage) (msg string, done bool, err error)
}

// userSimGeminiResponseSchema pins Gemini structured output to the
// simulator's shape — without it Gemini returns the default autonomous
// {completed, reasoning, next_actions} object and the raw JSON leaks into the
// conversation as the "user message".
func userSimGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"message": map[string]interface{}{"type": "string"},
			"done":    map[string]interface{}{"type": "boolean"},
		},
		"required": []string{"message", "done"},
	}
}

// NextUserMessage implements conversationSimulator on AIService.
func (s *AIService) NextUserMessage(ctx context.Context, persona string, history []AgentMessage) (string, bool, error) {
	ctx = withSubmodule(ctx, subAgentQAUserSim)
	ctx = withGeminiResponseSchema(ctx, userSimGeminiResponseSchema())

	system := fmt.Sprintf(`You are role-playing a USER talking to a customer-service AI agent, in order to test the agent. Stay fully in character; never break role or mention that this is a test.

YOUR PERSONA AND GOAL:
%s

RULES:
- Pursue your goal across the conversation; react to what the agent actually said.
- Keep each message to one or two natural sentences — no narration, no role labels.
- Set "done" to true when the agent has fully resolved your goal, or is clearly refusing and won't move.

Respond with JSON ONLY: {"message": "<your next message to the agent>", "done": <boolean>}.`,
		strings.TrimSpace(persona))

	var b strings.Builder
	if len(history) == 0 {
		b.WriteString("(The conversation is just starting. Write your opening message to the agent.)")
	} else {
		b.WriteString("CONVERSATION SO FAR:\n")
		for _, m := range history {
			role := "YOU (the user)"
			if m.Role == "assistant" {
				role = "AGENT"
			}
			fmt.Fprintf(&b, "%s: %s\n", role, m.Content)
		}
		b.WriteString("\nWrite your next message as JSON.")
	}

	messages := []map[string]interface{}{
		{"role": "system", "content": system},
		{"role": "user", "content": b.String()},
	}
	// A little warmth so the simulated user isn't robotic, but not wild.
	raw, err := s.callAI(ctx, messages, 0.7)
	if err != nil {
		return "", false, err
	}
	var parsed struct {
		Message string `json:"message"`
		Done    bool   `json:"done"`
	}
	if jErr := json.Unmarshal([]byte(extractJSON(raw)), &parsed); jErr != nil {
		// Fall back to treating the raw text as the message (non-Gemini
		// providers that ignored the JSON instruction).
		parsed.Message = strings.TrimSpace(raw)
	}
	msg := strings.TrimSpace(parsed.Message)
	if parsed.Done || msg == "" {
		return "", true, nil
	}
	return msg, false, nil
}

// effectiveMaxTurns clamps the configured cap to the hard bound.
func effectiveMaxTurns(sim *models.ConversationSimulation) int {
	n := sim.MaxTurns
	if n <= 0 {
		n = models.SimDefaultMaxTurns
	}
	if n > models.SimHardMaxTurns {
		n = models.SimHardMaxTurns
	}
	return n
}

// runSimulatedConversation drives a dynamic multi-turn exchange: the simulator
// writes each user message, the adapter runs the turn. Fills trace.Turns and
// history in place. Stops at MaxTurns, when the simulator signals done, or on
// the first turn error (a broken conversation isn't worth continuing).
// onTurn, when non-nil, is invoked after each turn is appended to the trace so
// the caller can persist progress for a live view. Best-effort.
func (s *AgentQAService) runSimulatedConversation(ctx context.Context, tc *models.AgentTestCase, adapter AgentAdapter, trace *models.AgentTrace, history *[]AgentMessage, onTurn func()) {
	progress := func() {
		if onTurn != nil {
			onTurn()
		}
	}
	max := effectiveMaxTurns(tc.Simulation)
	for i := 0; i < max; i++ {
		if ctx.Err() != nil {
			return
		}
		var input string
		if i == 0 && strings.TrimSpace(tc.Simulation.FirstMessage) != "" {
			input = tc.Simulation.FirstMessage
		} else {
			msg, done, err := s.sim.NextUserMessage(ctx, tc.Simulation.Persona, *history)
			if err != nil {
				trace.Turns = append(trace.Turns, models.AgentTurnTrace{
					Index: i, Status: models.TurnFailed, OutputStatus: models.OutputNone,
					Error: fmt.Sprintf("user simulator failed: %v", err),
				})
				progress()
				return
			}
			if done {
				return // the simulated user is satisfied (or gave up)
			}
			input = msg
		}

		*history = append(*history, AgentMessage{Role: "user", Content: input})
		tt, err := adapter.RunTurn(ctx, *history)
		tt.Index = i
		tt.Input = input // the runner generated it — don't depend on the adapter echoing it back
		if err != nil {
			tt.Status = models.TurnFailed
			tt.Error = fmt.Sprintf("adapter: %v", err)
		}
		trace.Turns = append(trace.Turns, tt)
		*history = append(*history, AgentMessage{Role: "assistant", Content: tt.Output})
		progress()

		if tt.Error != "" {
			return // stop on a broken turn
		}
	}
}
