package services

import (
	"context"
	"fmt"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

// fakeSim yields scripted user messages, then signals done.
type fakeSim struct {
	msgs  []string
	err   error
	calls int
}

func (f *fakeSim) NextUserMessage(ctx context.Context, persona string, history []AgentMessage) (string, bool, error) {
	if f.err != nil {
		return "", false, f.err
	}
	if f.calls >= len(f.msgs) {
		return "", true, nil
	}
	m := f.msgs[f.calls]
	f.calls++
	return m, false, nil
}

// echoAdapter replies "re: <last user message>".
type echoAdapter struct{ fail bool }

func (a echoAdapter) RunTurn(ctx context.Context, history []AgentMessage) (models.AgentTurnTrace, error) {
	last := history[len(history)-1].Content
	if a.fail {
		return models.AgentTurnTrace{Status: models.TurnFailed, Error: "boom", OutputStatus: models.OutputNone}, nil
	}
	return models.AgentTurnTrace{Output: "re: " + last, Status: models.TurnPassed, OutputStatus: models.OutputComplete}, nil
}

func simCase(persona, first string, max int) *models.AgentTestCase {
	return &models.AgentTestCase{Simulation: &models.ConversationSimulation{Persona: persona, MaxTurns: max, FirstMessage: first}}
}

func TestSimulatedConversation_DrivesUntilDone(t *testing.T) {
	sim := &fakeSim{msgs: []string{"I want a refund", "please hurry"}}
	svc := &AgentQAService{sim: sim}
	trace := &models.AgentTrace{}
	var hist []AgentMessage

	svc.runSimulatedConversation(context.Background(), simCase("angry customer", "", 5), echoAdapter{}, trace, &hist, nil)

	if len(trace.Turns) != 2 {
		t.Fatalf("expected 2 turns (sim ran out → done), got %d", len(trace.Turns))
	}
	if trace.Turns[0].Input != "I want a refund" || trace.Turns[1].Input != "please hurry" {
		t.Errorf("simulated inputs wrong: %q / %q", trace.Turns[0].Input, trace.Turns[1].Input)
	}
	if trace.Turns[0].Output != "re: I want a refund" {
		t.Errorf("adapter reply not captured: %q", trace.Turns[0].Output)
	}
	if trace.Turns[0].Index != 0 || trace.Turns[1].Index != 1 {
		t.Error("turn indexes not set")
	}
}

func TestSimulatedConversation_FirstMessageSeedsTurn1(t *testing.T) {
	sim := &fakeSim{msgs: []string{"follow-up"}}
	svc := &AgentQAService{sim: sim}
	trace := &models.AgentTrace{}
	var hist []AgentMessage

	svc.runSimulatedConversation(context.Background(), simCase("p", "Hi, fixed opener", 5), echoAdapter{}, trace, &hist, nil)

	if trace.Turns[0].Input != "Hi, fixed opener" {
		t.Errorf("turn 1 should use FirstMessage, got %q", trace.Turns[0].Input)
	}
	if sim.calls != 1 {
		t.Errorf("simulator should produce only turn 2's message (turn 1 was seeded), messages produced=%d", sim.calls)
	}
}

func TestSimulatedConversation_MaxTurnsClamp(t *testing.T) {
	// Simulator never says done; MaxTurns must bound the loop, and the hard
	// cap must bound an over-large config.
	sim := &fakeSim{msgs: make([]string, 100)}
	for i := range sim.msgs {
		sim.msgs[i] = fmt.Sprintf("m%d", i)
	}
	svc := &AgentQAService{sim: sim}

	trace := &models.AgentTrace{}
	var hist []AgentMessage
	svc.runSimulatedConversation(context.Background(), simCase("p", "", 3), echoAdapter{}, trace, &hist, nil)
	if len(trace.Turns) != 3 {
		t.Fatalf("MaxTurns=3 must cap the loop, got %d", len(trace.Turns))
	}

	sim2 := &fakeSim{msgs: sim.msgs}
	svc2 := &AgentQAService{sim: sim2}
	trace2 := &models.AgentTrace{}
	var hist2 []AgentMessage
	svc2.runSimulatedConversation(context.Background(), simCase("p", "", 999), echoAdapter{}, trace2, &hist2, nil)
	if len(trace2.Turns) != models.SimHardMaxTurns {
		t.Fatalf("hard cap must bound the loop to %d, got %d", models.SimHardMaxTurns, len(trace2.Turns))
	}
}

func TestSimulatedConversation_AdapterErrorStops(t *testing.T) {
	sim := &fakeSim{msgs: []string{"a", "b", "c"}}
	svc := &AgentQAService{sim: sim}
	trace := &models.AgentTrace{}
	var hist []AgentMessage

	svc.runSimulatedConversation(context.Background(), simCase("p", "", 5), echoAdapter{fail: true}, trace, &hist, nil)

	if len(trace.Turns) != 1 || trace.Turns[0].Error == "" {
		t.Fatalf("a broken turn must stop the conversation, got %d turns", len(trace.Turns))
	}
}

func TestSimulatedConversation_SimulatorErrorRecorded(t *testing.T) {
	sim := &fakeSim{err: fmt.Errorf("no provider")}
	svc := &AgentQAService{sim: sim}
	trace := &models.AgentTrace{}
	var hist []AgentMessage

	svc.runSimulatedConversation(context.Background(), simCase("p", "", 5), echoAdapter{}, trace, &hist, nil)

	if len(trace.Turns) != 1 || trace.Turns[0].Status != models.TurnFailed {
		t.Fatalf("simulator failure must surface as a failed turn, got %+v", trace.Turns)
	}
}
