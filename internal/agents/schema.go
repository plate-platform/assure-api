package agents

import "time"

// ─── Trigger types ─────────────────────────────────────────────

// AgentTrigger identifies what condition caused the Agent Bridge to be called.
type AgentTrigger string

const (
	TriggerUnresolvedHelper  AgentTrigger = "unresolved_helper"
	TriggerUnresolvedLocator AgentTrigger = "unresolved_locator"
	TriggerLowReplayability  AgentTrigger = "low_replayability"
	TriggerPartialImport     AgentTrigger = "partial_import"
	TriggerRuntimeHeal       AgentTrigger = "runtime_heal_needed"
	TriggerUserGenerate      AgentTrigger = "user_requested_generation"
)

// AgentType identifies which Playwright agent handled the request.
type AgentType string

const (
	AgentHealer    AgentType = "healer"
	AgentGenerator AgentType = "generator"
	AgentPlanner   AgentType = "planner"
	AgentMCP       AgentType = "mcp"
)

// SuggestionStatus is the lifecycle state of an AgentSuggestion.
type SuggestionStatus string

const (
	StatusPending     SuggestionStatus = "pending"
	StatusAccepted    SuggestionStatus = "accepted"
	StatusRejected    SuggestionStatus = "rejected"
	StatusAutoApplied SuggestionStatus = "auto_applied"
)

// ─── Input types ───────────────────────────────────────────────

// ImportStepContext carries minimal step context for import-time agent calls.
type ImportStepContext struct {
	NodeType     string `json:"node_type"` // "HELPER_CALL", "unresolved_locator", etc.
	Action       string `json:"action"`    // e.g. "loginPage.login"
	Selector     string `json:"selector"`
	SelectorType string `json:"selector_type"`
	Description  string `json:"description"`
	Value        string `json:"value"`
}

// RuntimeContext carries live browser state for runtime heal calls.
type RuntimeContext struct {
	PageURL          string `json:"page_url"`
	DOMSnapshot      string `json:"dom_snapshot"` // max 32KB, sanitised
	ARIATree         string `json:"aria_tree"`
	ErrorMessage     string `json:"error_message"`
	StepType         string `json:"step_type"`
	OriginalSelector string `json:"original_selector"`
	SelectorType     string `json:"selector_type"`
}

// ProjectAgentCfg is stored per test project to control Agent Bridge behaviour.
type ProjectAgentCfg struct {
	Enabled           bool    `json:"playwright_agents_enabled"`
	AutoHealThreshold float64 `json:"auto_heal_threshold"`    // default 0.80
	ReviewThreshold   float64 `json:"review_threshold"`       // default 0.50
	AgentEndpoint     string  `json:"agent_endpoint"`         // OpenAI-compatible endpoint
	AgentModel        string  `json:"agent_model"`            // e.g. gpt-4o
	MaxDOMBytes       int     `json:"max_dom_snapshot_bytes"` // default 32768
}

// DefaultProjectAgentCfg returns safe defaults (agents disabled).
func DefaultProjectAgentCfg() ProjectAgentCfg {
	return ProjectAgentCfg{
		Enabled:           true,
		AutoHealThreshold: 0.80,
		ReviewThreshold:   0.50,
		MaxDOMBytes:       32768,
	}
}

// AgentBridgeRequest is the unified input passed to the bridge dispatcher.
type AgentBridgeRequest struct {
	Trigger          AgentTrigger        `json:"trigger"`
	ProjectID        string              `json:"project_id"`
	TestCaseID       string              `json:"test_case_id,omitempty"`
	RunID            string              `json:"run_id,omitempty"`
	StepIndex        int                 `json:"step_index"`
	Step             ImportStepContext   `json:"step"`
	SurroundingSteps []ImportStepContext `json:"surrounding_steps,omitempty"`
	TestSource       string              `json:"test_source,omitempty"`
	TestDescription  string              `json:"test_description,omitempty"`
	BaseURL          string              `json:"base_url,omitempty"`
	RuntimeCtx       *RuntimeContext     `json:"runtime_context,omitempty"`
	Config           ProjectAgentCfg     `json:"config"`
	AIAPIKey         string              `json:"-"` // never serialised
}

// ─── Output types ──────────────────────────────────────────────

// Provenance records immutable attribution for every AI-sourced output.
type Provenance struct {
	Source      AgentType `json:"source"`
	Model       string    `json:"model"`
	Timestamp   time.Time `json:"timestamp"`
	InputHash   string    `json:"input_hash"` // SHA-256 of anonymised inputs
	AgentCallID string    `json:"agent_call_id"`
}

// SuggestedStep is a single concrete step generated or repaired by an agent.
type SuggestedStep struct {
	Type              string     `json:"type"`
	Selector          string     `json:"selector"`
	Value             string     `json:"value,omitempty"`
	URL               string     `json:"url,omitempty"`
	Description       string     `json:"description"`
	Confidence        float64    `json:"confidence"`
	Provenance        Provenance `json:"provenance"`
	ReplacesStepIndex int        `json:"replaces_step_index"`
}

// HealerResult is the output of the Healer agent for a single broken selector.
type HealerResult struct {
	RepairedSelector string     `json:"repaired_selector"`
	SelectorType     string     `json:"selector_type"`
	OriginalSelector string     `json:"original_selector"`
	Confidence       float64    `json:"confidence"`
	Strategy         string     `json:"strategy"`
	Reasoning        string     `json:"reasoning"`
	Provenance       Provenance `json:"provenance"`
}

// GeneratorResult is the output of the Generator agent for an unresolved helper.
type GeneratorResult struct {
	MethodIntent string          `json:"method_intent"`
	Steps        []SuggestedStep `json:"steps"`
	Confidence   float64         `json:"confidence"`
	Reasoning    string          `json:"reasoning"`
	Provenance   Provenance      `json:"provenance"`
}

// PlannerStepIntent maps a step index to an inferred intent.
type PlannerStepIntent struct {
	StepIndex     int    `json:"step_index"`
	Intent        string `json:"intent"`
	SuggestedType string `json:"suggested_type"`
}

// PlannerResult is the output of the Planner agent for a partial import.
type PlannerResult struct {
	PrimaryFlow string              `json:"primary_flow"`
	Phases      []string            `json:"phases"`
	StepIntents []PlannerStepIntent `json:"step_intents"`
	GapAnalysis string              `json:"gap_analysis"`
	Confidence  float64             `json:"confidence"`
	Provenance  Provenance          `json:"provenance"`
}

// AgentBridgeResult is the unified response from the bridge.
type AgentBridgeResult struct {
	AgentCallID    string          `json:"agent_call_id"`
	AgentType      AgentType       `json:"agent_type"`
	Trigger        AgentTrigger    `json:"trigger"`
	SuggestedSteps []SuggestedStep `json:"suggested_steps,omitempty"`
	HealerResult   *HealerResult   `json:"healer_result,omitempty"`
	PlannerResult  *PlannerResult  `json:"planner_result,omitempty"`
	Confidence     float64         `json:"confidence"`
	RequiresReview bool            `json:"requires_review"`
	AutoApplied    bool            `json:"auto_applied"`
	Reason         string          `json:"reason"`
	DurationMS     int64           `json:"duration_ms"`
}

// ─── Persisted model ───────────────────────────────────────────

// AgentSuggestion is the persistent DB record for every agent output.
type AgentSuggestion struct {
	ID         string            `json:"id,omitempty"`
	ProjectID  string            `json:"project_id"`
	TestCaseID string            `json:"test_case_id,omitempty"`
	RunID      string            `json:"run_id,omitempty"`
	StepIndex  int               `json:"step_index"`
	Trigger    AgentTrigger      `json:"trigger"`
	AgentType  AgentType         `json:"agent_type"`
	Confidence float64           `json:"confidence"`
	Status     SuggestionStatus  `json:"status"`
	Payload    AgentBridgeResult `json:"payload"` // full result, stored as JSONB
	AcceptedBy string            `json:"accepted_by,omitempty"`
	CreatedAt  *time.Time        `json:"created_at,omitempty"`
	ResolvedAt *time.Time        `json:"resolved_at,omitempty"`
}

// AgentEvent is an append-only telemetry record for every agent call.
type AgentEvent struct {
	ID         string       `json:"id,omitempty"`
	ProjectID  string       `json:"project_id"`
	RunID      string       `json:"run_id,omitempty"`
	AgentType  AgentType    `json:"agent_type"`
	Trigger    AgentTrigger `json:"trigger"`
	Confidence float64      `json:"confidence"`
	DurationMS int64        `json:"duration_ms"`
	Outcome    string       `json:"outcome"` // accepted|rejected|pending|auto_applied|error
	InputHash  string       `json:"input_hash"`
	ErrorMsg   string       `json:"error_msg,omitempty"`
	CreatedAt  time.Time    `json:"created_at"`
}
