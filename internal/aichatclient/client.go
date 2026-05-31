// Package aichatclient is the Phase 7 gateway client (plan §8.3).
//
// When Execution.UseAIChatGateway is on, Assure's AI calls route through
// apis/ai-chat-api's POST /api/completion endpoint instead of hitting
// providers directly. That moves credentials, model routing, and cost
// reporting to one chokepoint — and is the prerequisite for any future
// budget enforcement or model-downgrade policy.
//
// The signature mirrors AIService.callAIWithUsage so substitution is
// effectively one-line at the call site:
//
//	resp, usage, err := s.cr.gateway.Generate(ctx, messages, opts)
//
// Cost reporting from this code path is NOT done in Assure — ai-chat-api's
// own CostReporter handles it (and would otherwise double-count). The
// CostContext carried via context.Context is mapped into the request body's
// `attribution` field so cost-api still receives the right component /
// submodule / project_id / run_id.
package aichatclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/plate-platform/assure-api/internal/costreporter"
	"github.com/plate-platform/assure-api/models"
)

// Client holds the resolved gateway URL + S2S token. Construct once at
// startup and reuse for every call.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// NewClient constructs a Client. If url is empty, defaults to
// http://localhost:3010 (the ai-chat-api dev port). token must be non-empty
// — without it the gateway returns 401.
func NewClient(url, token string) *Client {
	if url == "" {
		url = "http://localhost:3010"
	}
	return &Client{
		baseURL: url,
		token:   token,
		http:    &http.Client{Timeout: 60 * time.Second},
	}
}

// Enabled reports whether the client has the bare minimum to call the
// gateway. Used by the AIService router to fall back to direct provider
// calls when the operator hasn't finished the cutover yet.
func (c *Client) Enabled() bool {
	return c != nil && c.token != ""
}

// CompletionOptions threads the same knobs as callOpenAI/callGemini take.
type CompletionOptions struct {
	Model       string  // optional model override; "" = let gateway choose
	Temperature float32 // 0.0 → deterministic
	MaxTokens   int     // 0 → gateway default
}

type requestBody struct {
	Messages    []requestMessage   `json:"messages"`
	Model       string             `json:"model,omitempty"`
	Temperature *float32           `json:"temperature,omitempty"`
	MaxTokens   *int               `json:"maxTokens,omitempty"`
	Attribution requestAttribution `json:"attribution"`
}

type requestMessage struct {
	Role    string `json:"role"`    // "system" | "user" | "assistant"
	Content string `json:"content"`
}

type requestAttribution struct {
	Component string `json:"component,omitempty"`
	Submodule string `json:"submodule,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
	RunID     string `json:"runId,omitempty"`
	EventID   string `json:"eventId,omitempty"`
}

type responseBody struct {
	Content      string             `json:"content"`
	Provider     string             `json:"provider"`
	Model        string             `json:"model"`
	Usage        responseUsage      `json:"usage"`
	LatencyMs    int64              `json:"latency_ms"`
	FinishReason string             `json:"finish_reason"`
}

type responseUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// Generate calls POST /api/completion and returns (text, *TokenUsage, error).
//
// The signature deliberately mirrors AIService.callAIWithUsage so the
// router in ai.go can substitute one for the other based on the feature
// flag without touching downstream callers.
//
// `messages` is the OpenAI-shape array Assure already builds for its
// existing provider calls. The function flattens it into the gateway's
// {role, content} shape.
func (c *Client) Generate(ctx context.Context, messages []map[string]interface{}, opts CompletionOptions) (string, *models.TokenUsage, error) {
	if c == nil || c.token == "" {
		return "", nil, fmt.Errorf("aichatclient: not configured (set AI_CHAT_API_URL and AI_CHAT_API_S2S_TOKEN)")
	}

	flat, err := flattenMessages(messages)
	if err != nil {
		return "", nil, fmt.Errorf("aichatclient: flatten messages: %w", err)
	}

	body := requestBody{
		Messages:    flat,
		Model:       opts.Model,
		Attribution: attributionFromContext(ctx),
	}
	if opts.Temperature != 0 {
		t := opts.Temperature
		body.Temperature = &t
	}
	if opts.MaxTokens > 0 {
		v := opts.MaxTokens
		body.MaxTokens = &v
	}

	buf, err := json.Marshal(body)
	if err != nil {
		return "", nil, fmt.Errorf("aichatclient: marshal: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/completion", bytes.NewReader(buf))
	if err != nil {
		return "", nil, fmt.Errorf("aichatclient: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	res, err := c.http.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("aichatclient: do: %w", err)
	}
	defer res.Body.Close() //nolint:errcheck

	respBody, err := io.ReadAll(res.Body)
	if err != nil {
		return "", nil, fmt.Errorf("aichatclient: read response: %w", err)
	}

	if res.StatusCode >= 400 {
		return "", nil, fmt.Errorf("aichatclient: HTTP %d: %s", res.StatusCode, truncate(string(respBody), 256))
	}

	var parsed responseBody
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", nil, fmt.Errorf("aichatclient: decode response: %w", err)
	}

	usage := &models.TokenUsage{
		PromptTokens:     int(parsed.Usage.InputTokens),
		CompletionTokens: int(parsed.Usage.OutputTokens),
		TotalTokens:      int(parsed.Usage.TotalTokens),
	}
	return parsed.Content, usage, nil
}

// flattenMessages converts Assure's `[]map[string]interface{}` messages —
// which already use OpenAI's shape with role/content fields — into the
// gateway's {role, content} struct. Non-string content (e.g. content arrays
// with image parts) is best-effort serialized as the text portion only.
func flattenMessages(messages []map[string]interface{}) ([]requestMessage, error) {
	out := make([]requestMessage, 0, len(messages))
	for i, m := range messages {
		roleRaw, ok := m["role"]
		if !ok {
			return nil, fmt.Errorf("message %d: missing role", i)
		}
		role, ok := roleRaw.(string)
		if !ok || role == "" {
			return nil, fmt.Errorf("message %d: role is not a non-empty string", i)
		}
		content := extractContent(m["content"])
		out = append(out, requestMessage{Role: role, Content: content})
	}
	return out, nil
}

// extractContent flattens content into a string. Handles plain strings AND
// the OpenAI multi-part content arrays Assure uses for screenshot-bearing
// requests. For multi-part, returns the concatenated text parts; image
// parts are silently dropped (the gateway doesn't yet expose image input).
func extractContent(v interface{}) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	case []interface{}:
		var sb bytes.Buffer
		for _, part := range t {
			m, ok := part.(map[string]interface{})
			if !ok {
				continue
			}
			if typ, _ := m["type"].(string); typ == "text" {
				if s, ok := m["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
		return sb.String()
	default:
		// JSON-encode anything else so the caller at least sees something.
		b, _ := json.Marshal(t)
		return string(b)
	}
}

// attributionFromContext lifts the costreporter.CostContext that callers set
// before invoking AIService.callAIWithUsage into the gateway's attribution
// fields. Empty values are omitted so cost-api applies its own defaults.
func attributionFromContext(ctx context.Context) requestAttribution {
	cc := costreporter.FromContext(ctx)
	return requestAttribution{
		Component: "assure",
		Submodule: cc.Submodule,
		ProjectID: cc.ProjectID,
		RunID:     cc.RunID,
		EventID:   cc.EventID,
	}
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..." + "(truncated " + strconv.Itoa(len(s)-max) + " bytes)"
}
