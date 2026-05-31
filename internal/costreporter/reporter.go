// Package costreporter posts Assure AI-call usage events to cost-api per plan §5.
//
// Non-blocking, bounded in-process queue. AI requests must never fail because
// telemetry failed. Loss profile (§5.3): events queued at crash time are lost;
// reconciliation catches the variance.
//
// Helper validation (§5.5): provider hard-rejected if unknown or ollama; model
// accepted as-is and may produce pricing_status='missing_pricing' downstream.
package costreporter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// CanonicalProvider is the canonical name used on the wire and in pricing rows.
type CanonicalProvider string

const (
	ProviderAnthropic CanonicalProvider = "anthropic"
	ProviderOpenAI    CanonicalProvider = "openai"
	ProviderGoogle    CanonicalProvider = "google"
)

// Drop reasons reported in the validation_drops metric.
const (
	DropUnknownProvider = "unknown_provider"
	DropOllama          = "ollama"
	DropInvalidStatus   = "invalid_status"
	DropNoPayerState    = "no_payer_state"
)

// ProviderPayerState resolves which key pays for a given provider's calls.
type ProviderPayerState struct {
	Payer            string // "plate_managed" | "customer_byok"
	CredentialSource string // "plate_env_key" | "customer_key"
}

// CostContext is carried via context.Context to attribute events to a
// specific Assure submodule, project, and run. Set with NewContext().
type CostContext struct {
	Submodule string // test_generation | self_healing | failure_analysis | import_analysis
	ProjectID string
	RunID     string
	// EventID is optional. When set, the reporter uses it instead of
	// generating one — enables telemetry-retry idempotency per plan §5.2.
	EventID string
}

type ctxKey struct{}

// NewContext returns a child context carrying the CostContext.
// callAIWithUsage callers set this so the reporter can attribute the event.
func NewContext(parent context.Context, cc CostContext) context.Context {
	return context.WithValue(parent, ctxKey{}, cc)
}

// FromContext extracts the CostContext, or returns a zero value if absent.
func FromContext(ctx context.Context) CostContext {
	if v, ok := ctx.Value(ctxKey{}).(CostContext); ok {
		return v
	}
	return CostContext{}
}

// ----- Provider canonicalization (plan §5.5, §7.4) -----

// CanonicalProviderName maps an env-var-style provider hint to the canonical
// name, or returns ("", false) for unknown / ollama / empty (which the reporter
// drops at the helper).
func CanonicalProviderName(hint string) (CanonicalProvider, bool) {
	switch normalize(hint) {
	case "anthropic":
		return ProviderAnthropic, true
	case "openai":
		return ProviderOpenAI, true
	case "google", "gemini":
		return ProviderGoogle, true
	}
	return "", false
}

func normalize(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c == ' ' || c == '\t' {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// ----- Wire types (mirror cost-api/models.UsageEventInput) -----

type NormalizedProviderUsage struct {
	Source           string            `json:"_source"`            // "raw" for Assure (server-side raw HTTP)
	Provider         CanonicalProvider `json:"_provider"`
	InputTokens      int64             `json:"input_tokens"`
	OutputTokens     int64             `json:"output_tokens"`
	TotalTokens      int64             `json:"total_tokens"`
	CacheReadTokens  *int64            `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64            `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  *int64            `json:"reasoning_tokens,omitempty"`
	RawUsage         json.RawMessage   `json:"raw_usage,omitempty"`
}

type UsageEventInput struct {
	EventID          string                  `json:"event_id"`
	SchemaVersion    string                  `json:"schema_version"`
	SourceSystem     string                  `json:"source_system,omitempty"`
	Environment      string                  `json:"environment"`
	ProjectID        *string                 `json:"project_id,omitempty"`
	Component        string                  `json:"component"`
	Submodule        *string                 `json:"submodule,omitempty"`
	RunID            *string                 `json:"run_id,omitempty"`
	Provider         CanonicalProvider       `json:"provider"`
	Model            string                  `json:"model"`
	Payer            string                  `json:"payer"`
	CustomerID       *string                 `json:"customer_id,omitempty"`
	CredentialSource string                  `json:"credential_source"`
	InputTokens      int64                   `json:"input_tokens"`
	OutputTokens     int64                   `json:"output_tokens"`
	ProviderUsage    *NormalizedProviderUsage `json:"provider_usage,omitempty"`
	UsageSource      string                  `json:"usage_source"`
	Status           string                  `json:"status"`
	ErrorType        *string                 `json:"error_type,omitempty"`
	LatencyMs        *int64                  `json:"latency_ms,omitempty"`
}

// ReportInput is what callers (the AI service) pass to Report().
type ReportInput struct {
	Provider     string // env-var-style hint; canonicalized inside
	Model        string
	InputTokens  int64
	OutputTokens int64
	Status       string // "success" | "failed" | "timeout" | "aborted" | "partial"
	ErrorType    string
	LatencyMs    int64
	// Raw provider response usage block, JSON-encoded. Stored verbatim in
	// provider_usage.raw_usage per plan §9.2.
	RawProviderUsage json.RawMessage
}

// ----- Metrics -----

type Metrics struct {
	QueueSize        int            `json:"queue_size"`
	EventsFlushed    int64          `json:"events_flushed"`
	EventsDropped    int64          `json:"events_dropped"`
	ValidationDrops  map[string]int64 `json:"validation_drops"`
	LastError        string         `json:"last_error,omitempty"`
	LastErrorAt      string         `json:"last_error_at,omitempty"`
	LastFlushedAt    string         `json:"last_flushed_at,omitempty"`
}

// ----- Reporter -----

type Config struct {
	CostAPIURL    string                                   // e.g. http://localhost:8090
	S2SToken      string
	Environment   string                                   // PLATE_ENV
	CustomerID    string                                   // PLATE_CUSTOMER_ID; empty for internal
	ProviderPayer map[CanonicalProvider]ProviderPayerState // resolved at boot
	MaxQueueSize  int                                      // default 1000
	FlushInterval time.Duration                            // default 2s
	HTTPClient    *http.Client                             // optional; defaults to 5s timeout
}

type Reporter struct {
	cfg     Config
	queue   chan UsageEventInput
	wg      sync.WaitGroup
	stopCh  chan struct{}
	once    sync.Once

	mu      sync.Mutex
	metrics Metrics
}

func New(cfg Config) *Reporter {
	if cfg.MaxQueueSize <= 0 {
		cfg.MaxQueueSize = 1000
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 2 * time.Second
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}
	r := &Reporter{
		cfg:    cfg,
		queue:  make(chan UsageEventInput, cfg.MaxQueueSize),
		stopCh: make(chan struct{}),
		metrics: Metrics{
			ValidationDrops: map[string]int64{},
		},
	}
	r.wg.Add(1)
	go r.flushLoop()
	return r
}

// Shutdown stops the flush loop and tries one final drain. Blocks until done.
func (r *Reporter) Shutdown(ctx context.Context) {
	r.once.Do(func() {
		close(r.stopCh)
	})
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// MetricsSnapshot returns a copy of the current metrics — safe for /admin/stats.
func (r *Reporter) MetricsSnapshot() Metrics {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.metrics
	out.QueueSize = len(r.queue)
	out.ValidationDrops = make(map[string]int64, len(r.metrics.ValidationDrops))
	for k, v := range r.metrics.ValidationDrops {
		out.ValidationDrops[k] = v
	}
	return out
}

// Report queues an event. Never blocks the caller. Per §5.3, if the queue is
// full, the OLDEST event is dropped to make room (drop-oldest).
func (r *Reporter) Report(ctx context.Context, in ReportInput) {
	event, ok := r.buildEvent(ctx, in)
	if !ok {
		return
	}
	select {
	case r.queue <- event:
		// queued
	default:
		// Queue full — drop oldest by draining one item, then enqueue.
		select {
		case <-r.queue:
			r.mu.Lock()
			r.metrics.EventsDropped++
			r.mu.Unlock()
		default:
		}
		select {
		case r.queue <- event:
		default:
			r.mu.Lock()
			r.metrics.EventsDropped++
			r.mu.Unlock()
		}
	}
}

func (r *Reporter) buildEvent(ctx context.Context, in ReportInput) (UsageEventInput, bool) {
	canonical, ok := CanonicalProviderName(in.Provider)
	if !ok {
		r.mu.Lock()
		reason := DropUnknownProvider
		if normalize(in.Provider) == "ollama" {
			reason = DropOllama
		}
		r.metrics.ValidationDrops[reason]++
		r.mu.Unlock()
		return UsageEventInput{}, false
	}

	if !isValidStatus(in.Status) {
		r.mu.Lock()
		r.metrics.ValidationDrops[DropInvalidStatus]++
		r.mu.Unlock()
		return UsageEventInput{}, false
	}

	payerState, ok := r.cfg.ProviderPayer[canonical]
	if !ok {
		r.mu.Lock()
		r.metrics.ValidationDrops[DropNoPayerState]++
		r.mu.Unlock()
		return UsageEventInput{}, false
	}

	cc := FromContext(ctx)

	eventID := cc.EventID
	if eventID == "" {
		eventID = uuid.NewString()
	}

	usage := &NormalizedProviderUsage{
		Source:       "raw",
		Provider:     canonical,
		InputTokens:  clampNonNeg(in.InputTokens),
		OutputTokens: clampNonNeg(in.OutputTokens),
		TotalTokens:  clampNonNeg(in.InputTokens) + clampNonNeg(in.OutputTokens),
		RawUsage:     in.RawProviderUsage,
	}

	event := UsageEventInput{
		EventID:          eventID,
		SchemaVersion:    "1.0",
		SourceSystem:     "assure_api",
		Environment:      r.cfg.Environment,
		Component:        "assure",
		Provider:         canonical,
		Model:            in.Model,
		Payer:            payerState.Payer,
		CredentialSource: payerState.CredentialSource,
		InputTokens:      clampNonNeg(in.InputTokens),
		OutputTokens:     clampNonNeg(in.OutputTokens),
		ProviderUsage:    usage,
		UsageSource:      "provider_usage",
		Status:           in.Status,
	}
	if cc.Submodule != "" {
		s := cc.Submodule
		event.Submodule = &s
	}
	if cc.ProjectID != "" {
		s := cc.ProjectID
		event.ProjectID = &s
	}
	if cc.RunID != "" {
		s := cc.RunID
		event.RunID = &s
	}
	if r.cfg.CustomerID != "" {
		s := r.cfg.CustomerID
		event.CustomerID = &s
	}
	if in.ErrorType != "" {
		s := in.ErrorType
		event.ErrorType = &s
	}
	if in.LatencyMs > 0 {
		v := in.LatencyMs
		event.LatencyMs = &v
	}
	return event, true
}

func (r *Reporter) flushLoop() {
	defer r.wg.Done()
	ticker := time.NewTicker(r.cfg.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopCh:
			r.drain()
			return
		case <-ticker.C:
			r.drain()
		}
	}
}

func (r *Reporter) drain() {
	for {
		select {
		case ev := <-r.queue:
			if !r.post(ev) {
				// Re-queue at the back if there's room; otherwise drop.
				select {
				case r.queue <- ev:
				default:
					r.mu.Lock()
					r.metrics.EventsDropped++
					r.mu.Unlock()
				}
				return // back off; try again on next tick
			}
			r.mu.Lock()
			r.metrics.EventsFlushed++
			r.metrics.LastFlushedAt = time.Now().UTC().Format(time.RFC3339)
			r.mu.Unlock()
		default:
			return
		}
	}
}

func (r *Reporter) post(event UsageEventInput) bool {
	body, err := json.Marshal(event)
	if err != nil {
		r.recordError(err.Error())
		return false
	}
	url := r.cfg.CostAPIURL + "/api/v1/usage/events"
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		r.recordError(err.Error())
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.cfg.S2SToken)

	resp, err := r.cfg.HTTPClient.Do(req)
	if err != nil {
		r.recordError(err.Error())
		return false
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode >= 400 {
		r.recordError(fmt.Sprintf("HTTP %d", resp.StatusCode))
		return false
	}
	return true
}

func (r *Reporter) recordError(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.metrics.LastError = msg
	r.metrics.LastErrorAt = time.Now().UTC().Format(time.RFC3339)
}

func clampNonNeg(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}

func isValidStatus(s string) bool {
	switch s {
	case "success", "failed", "timeout", "aborted", "partial":
		return true
	}
	return false
}
