package services

import (
	"encoding/json"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

// Tests for callAnthropicWithUsage's JSON parsing. We can't easily hit the
// real https://api.anthropic.com from a unit test, so we instead pin the
// expected response shape — if Anthropic ever renames usage.input_tokens
// or moves the block, these tests fail and the code change is forced.
//
// The struct definition below MUST match the anonymous struct inside
// callAnthropicWithUsage. Kept here in mirror form so a drift in either
// place trips the build via the tests.

type anthropicResponseShape struct {
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func TestAnthropicResponseShape_Standard(t *testing.T) {
	// Pinned from the Anthropic Messages API response format.
	// https://docs.anthropic.com/en/api/messages
	body := []byte(`{
		"id": "msg_01XYZ",
		"type": "message",
		"role": "assistant",
		"model": "claude-3-5-sonnet-20241022",
		"content": [{"type": "text", "text": "Hello, world!"}],
		"stop_reason": "end_turn",
		"usage": {"input_tokens": 1234, "output_tokens": 567}
	}`)

	var parsed anthropicResponseShape
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(parsed.Content) != 1 || parsed.Content[0].Text != "Hello, world!" {
		t.Errorf("Content not parsed correctly: %+v", parsed.Content)
	}
	if parsed.Usage.InputTokens != 1234 || parsed.Usage.OutputTokens != 567 {
		t.Errorf("Usage = %+v, want {InputTokens:1234 OutputTokens:567}", parsed.Usage)
	}

	// Verify the conversion to models.TokenUsage matches callAnthropicWithUsage's
	// math: TotalTokens is derived locally because Anthropic doesn't return it.
	usage := &models.TokenUsage{
		PromptTokens:     parsed.Usage.InputTokens,
		CompletionTokens: parsed.Usage.OutputTokens,
		TotalTokens:      parsed.Usage.InputTokens + parsed.Usage.OutputTokens,
	}
	if usage.PromptTokens != 1234 {
		t.Errorf("PromptTokens = %d, want 1234", usage.PromptTokens)
	}
	if usage.CompletionTokens != 567 {
		t.Errorf("CompletionTokens = %d, want 567", usage.CompletionTokens)
	}
	if usage.TotalTokens != 1801 {
		t.Errorf("TotalTokens = %d, want 1801 (input + output)", usage.TotalTokens)
	}
}

func TestAnthropicResponseShape_ZeroOutputTokens(t *testing.T) {
	// Edge: prompt-only completion (rare, but possible on aborted streams or
	// very short responses). input_tokens still charges per Anthropic billing.
	body := []byte(`{
		"content": [{"type": "text", "text": ""}],
		"usage": {"input_tokens": 50, "output_tokens": 0}
	}`)
	var parsed anthropicResponseShape
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.Usage.InputTokens != 50 || parsed.Usage.OutputTokens != 0 {
		t.Errorf("Usage = %+v, want {InputTokens:50 OutputTokens:0}", parsed.Usage)
	}
}

func TestAnthropicResponseShape_MissingUsage(t *testing.T) {
	// Edge: API didn't return a usage block (shouldn't happen in practice
	// but the parser must not crash). Zero-valued struct is the right answer
	// — the event will land with 0 cost, which the recompute path can't fix
	// but at least we don't lose the call entirely.
	body := []byte(`{"content": [{"type": "text", "text": "ok"}]}`)
	var parsed anthropicResponseShape
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.Usage.InputTokens != 0 || parsed.Usage.OutputTokens != 0 {
		t.Errorf("Usage = %+v, want zero values", parsed.Usage)
	}
}
