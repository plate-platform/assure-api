package aichatclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/plate-platform/assure-api/internal/costreporter"
)

func TestEnabled(t *testing.T) {
	if (*Client)(nil).Enabled() {
		t.Errorf("nil client should not be Enabled")
	}
	if NewClient("http://x", "").Enabled() {
		t.Errorf("client with empty token should not be Enabled")
	}
	if !NewClient("http://x", "tok").Enabled() {
		t.Errorf("client with non-empty token should be Enabled")
	}
}

func TestFlattenMessages_StringContent(t *testing.T) {
	got, err := flattenMessages([]map[string]interface{}{
		{"role": "system", "content": "you are helpful"},
		{"role": "user", "content": "hello"},
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d, want 2", len(got))
	}
	if got[0].Role != "system" || got[0].Content != "you are helpful" {
		t.Errorf("first message: %+v", got[0])
	}
	if got[1].Role != "user" || got[1].Content != "hello" {
		t.Errorf("second message: %+v", got[1])
	}
}

func TestFlattenMessages_MultipartContent(t *testing.T) {
	// Assure builds multi-part content for screenshot-bearing requests.
	// Text parts concat; image parts are dropped silently.
	got, err := flattenMessages([]map[string]interface{}{
		{"role": "user", "content": []interface{}{
			map[string]interface{}{"type": "text", "text": "what is in this image?"},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "..."}},
			map[string]interface{}{"type": "text", "text": " be brief."},
		}},
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	want := "what is in this image? be brief."
	if got[0].Content != want {
		t.Errorf("multipart content = %q, want %q", got[0].Content, want)
	}
}

func TestFlattenMessages_MissingRole(t *testing.T) {
	_, err := flattenMessages([]map[string]interface{}{
		{"content": "no role"},
	})
	if err == nil {
		t.Error("expected error for missing role")
	}
}

func TestAttributionFromContext(t *testing.T) {
	ctx := costreporter.NewContext(context.Background(), costreporter.CostContext{
		Submodule: "test_generation",
		ProjectID: "proj-1",
		RunID:     "run-1",
		EventID:   "evt-1",
	})
	attr := attributionFromContext(ctx)
	if attr.Component != "assure" {
		t.Errorf("Component = %q, want assure", attr.Component)
	}
	if attr.Submodule != "test_generation" {
		t.Errorf("Submodule = %q, want test_generation", attr.Submodule)
	}
	if attr.ProjectID != "proj-1" || attr.RunID != "run-1" || attr.EventID != "evt-1" {
		t.Errorf("attribution = %+v", attr)
	}
}

func TestGenerate_HappyPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Auth header check.
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		// Body check.
		var body requestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if body.Attribution.Component != "assure" {
			t.Errorf("attribution.Component = %q, want assure", body.Attribution.Component)
		}
		if body.Attribution.Submodule != "self_healing" {
			t.Errorf("attribution.Submodule = %q, want self_healing", body.Attribution.Submodule)
		}
		if body.Model != "claude-sonnet-4-6" {
			t.Errorf("Model = %q, want claude-sonnet-4-6", body.Model)
		}
		// Return canned response.
		resp := responseBody{
			Content:  "Hello from the gateway.",
			Provider: "anthropic",
			Model:    "claude-sonnet-4-6",
			Usage: responseUsage{
				InputTokens:  123,
				OutputTokens: 45,
				TotalTokens:  168,
			},
			LatencyMs:    789,
			FinishReason: "stop",
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "test-token")
	ctx := costreporter.NewContext(context.Background(), costreporter.CostContext{
		Submodule: "self_healing",
		ProjectID: "proj",
		RunID:     "run",
	})

	text, usage, err := cli.Generate(ctx, []map[string]interface{}{
		{"role": "user", "content": "hi"},
	}, CompletionOptions{Model: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if text != "Hello from the gateway." {
		t.Errorf("text = %q", text)
	}
	if usage == nil {
		t.Fatal("usage should not be nil")
	}
	if usage.PromptTokens != 123 || usage.CompletionTokens != 45 || usage.TotalTokens != 168 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestGenerate_NoConfig_ReturnsError(t *testing.T) {
	cli := NewClient("http://example.com", "") // empty token = disabled
	_, _, err := cli.Generate(context.Background(), []map[string]interface{}{
		{"role": "user", "content": "hi"},
	}, CompletionOptions{})
	if err == nil {
		t.Error("expected error when client has no token")
	}
}

func TestGenerate_GatewayError_PropagatesStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"rate limited"}`, http.StatusTooManyRequests)
	}))
	defer srv.Close()
	cli := NewClient(srv.URL, "tok")
	_, _, err := cli.Generate(context.Background(), []map[string]interface{}{
		{"role": "user", "content": "hi"},
	}, CompletionOptions{})
	if err == nil {
		t.Fatal("expected error on 429")
	}
	if !strings.Contains(err.Error(), "HTTP 429") {
		t.Errorf("error should mention HTTP 429, got: %v", err)
	}
}
