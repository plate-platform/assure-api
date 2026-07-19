package services

// Agent adapter (Agent QA Increment 1) — connects Assure to an agent under
// test and normalizes each exchange into models.AgentTurnTrace.
//
// The HTTP contract mirrors the OpenAI-style chat shape so instrumenting an
// internal agent is one endpoint:
//
//	POST <endpoint>
//	{"messages":[{"role":"user","content":"..."},...], "session_id":"<run>"}
//
//	200 {"output":"...",                                  // required
//	     "tool_calls":[{"name":"...","arguments":{...},
//	                    "response":<json>, "error":"..."}], // optional
//	     "sources":["..."],                               // optional
//	     "usage":{"prompt_tokens":n,"completion_tokens":n,
//	              "total_tokens":n}}                       // optional
//
// Absent optional sections are recorded as *unreported* (not empty) — that
// distinction feeds the evidence-completeness vector.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// AgentAdapter runs one conversation turn against the agent under test.
type AgentAdapter interface {
	// RunTurn sends the conversation so far (history plus the new user
	// input, already appended by the caller) and returns the normalized
	// turn trace. Transport failures are returned in trace.Error, not err —
	// err is reserved for adapter misconfiguration.
	RunTurn(ctx context.Context, history []AgentMessage) (models.AgentTurnTrace, error)
}

// AgentMessage is one message in the conversation sent to the agent.
type AgentMessage struct {
	Role    string `json:"role"` // user | assistant
	Content string `json:"content"`
}

// ─── HTTP adapter ────────────────────────────────────────────────

// HTTPAgentAdapter drives an internal agent exposed over HTTP.
type HTTPAgentAdapter struct {
	endpoint   string
	authHeader string
	authValue  string
	sessionID  string
	httpClient *http.Client
}

// NewHTTPAgentAdapter builds an adapter for one run. timeout bounds each
// turn; authHeader/authValue are optional.
func NewHTTPAgentAdapter(endpoint, authHeader, authValue, sessionID string, timeout time.Duration) *HTTPAgentAdapter {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &HTTPAgentAdapter{
		endpoint:   endpoint,
		authHeader: authHeader,
		authValue:  authValue,
		sessionID:  sessionID,
		httpClient: &http.Client{Timeout: timeout},
	}
}

// agentHTTPResponse is the documented response contract. Pointer fields
// distinguish "absent" from "empty" for evidence reporting.
type agentHTTPResponse struct {
	Output    string                  `json:"output"`
	ToolCalls *[]models.AgentToolCall `json:"tool_calls"`
	Sources   *[]string               `json:"sources"`
	Usage     *models.TokenUsage      `json:"usage"`
}

func (a *HTTPAgentAdapter) RunTurn(ctx context.Context, history []AgentMessage) (models.AgentTurnTrace, error) {
	trace := models.AgentTurnTrace{Status: models.TurnFailed, OutputStatus: models.OutputNone}
	if len(history) > 0 {
		trace.Input = history[len(history)-1].Content
	}

	payload, err := json.Marshal(map[string]interface{}{
		"messages":   history,
		"session_id": a.sessionID,
	})
	if err != nil {
		return trace, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(payload))
	if err != nil {
		return trace, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if a.authHeader != "" && a.authValue != "" {
		req.Header.Set(a.authHeader, a.authValue)
	}

	start := time.Now()
	resp, err := a.httpClient.Do(req)
	trace.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		trace.Error = fmt.Sprintf("agent request failed: %v", err)
		return trace, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		trace.Error = fmt.Sprintf("read agent response: %v", err)
		return trace, nil
	}
	if resp.StatusCode != http.StatusOK {
		trace.Error = fmt.Sprintf("agent returned status %d: %.300s", resp.StatusCode, string(body))
		return trace, nil
	}

	var parsed agentHTTPResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		trace.Error = fmt.Sprintf("agent response is not valid JSON: %v", err)
		return trace, nil
	}

	trace.Output = parsed.Output
	trace.Status = models.TurnPassed
	trace.OutputStatus = models.OutputComplete
	if parsed.ToolCalls != nil {
		trace.ToolCalls = *parsed.ToolCalls
		trace.ToolCallsReported = true
	}
	if parsed.Sources != nil {
		trace.Sources = *parsed.Sources
		trace.SourcesReported = true
	}
	if parsed.Usage != nil {
		trace.Usage = parsed.Usage
		trace.UsageReported = true
	}
	return trace, nil
}
