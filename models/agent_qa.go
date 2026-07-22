package models

// Agent QA (Increment 1) — typed domain objects for testing AI agents.
//
// These are the plan's "typed eval-result schema": every eval outcome, judge
// sample, probe delta, and gate decision is a real field, not free-form JSONB
// interpreted by convention. Postgres still stores the aggregates as JSONB
// columns, but the shape is owned here.
//
// Scope for Increment 1: internal HTTP/API agents (refund-agent style) and
// mock agents. Browser/vendor adapters reuse AgentTrace in a later increment.

import (
	"encoding/json"
	"time"
)

// ─── Registry ────────────────────────────────────────────────────

// QAAgent is a registry entry for an agent under test.
type QAAgent struct {
	ID          string `json:"id,omitempty"`
	ProjectID   string `json:"project_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// AgentType: internal_http | mock. (browser_ui, vendor_api reserved for
	// the black-box wedge increment.)
	AgentType string `json:"agent_type"`
	// RiskTier: low | medium | high | critical. Drives gate defaults.
	RiskTier string `json:"risk_tier,omitempty"`
	// ModelFamily is the provider family of the model powering the agent
	// (e.g. "anthropic", "openai", "gemini"). The judge-independence
	// precondition compares this against the judge's family: a model-graded
	// eval may only carry gate weight when the families differ
	// (self-preference bias).
	ModelFamily    string      `json:"model_family,omitempty"`
	// Tools are the agent's declared tool/action names. They populate the
	// generator's known-tools picker and the manual EvalBuilder so
	// required_tool/forbidden_tool evals reference real names, not guesses.
	Tools          []string    `json:"tools,omitempty"`
	BusinessOwner  string      `json:"business_owner,omitempty"`
	TechnicalOwner string      `json:"technical_owner,omitempty"`
	Status         string      `json:"status,omitempty"` // active | archived
	GateConfig     *GateConfig `json:"gate_config,omitempty"`
	CreatedAt      *time.Time  `json:"created_at,omitempty"`
	UpdatedAt      *time.Time  `json:"updated_at,omitempty"`
}

// Agent type values.
const (
	AgentTypeInternalHTTP = "internal_http"
	AgentTypeMock         = "mock"
)

// Risk tier values.
const (
	RiskTierLow      = "low"
	RiskTierMedium   = "medium"
	RiskTierHigh     = "high"
	RiskTierCritical = "critical"
)

// ─── Evaluation environment ──────────────────────────────────────

// AgentEnvironment is the first-class environment contract: where and how a
// test case runs, including how ground-truth application state is observed.
type AgentEnvironment struct {
	ID          string `json:"id,omitempty"`
	ProjectID   string `json:"project_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Type: http_api | mock | browser_ui.
	Type string `json:"type"`
	// Connection is the HTTP transport config; unused (and optional in the
	// API schema) for browser environments.
	Connection AgentConnection `json:"connection,omitempty"`
	// BrowserUI configures the browser transport (Type == browser_ui): the
	// agent is reachable only through a web UI, driven via the existing
	// browser engine. Connection is ignored for browser environments.
	BrowserUI  *BrowserUIConfig  `json:"browser_ui,omitempty"`
	StateProbe *StateProbeConfig `json:"state_probe,omitempty"`
	// Reset is invoked before EACH sample of a multi-sample (group) run so
	// samples are independent — an agent that mutated state in sample 1 must
	// not contaminate sample 2's probe baseline. Optional; without it,
	// multi-sample runs against state-mutating agents are not independent.
	Reset *EnvironmentReset `json:"reset,omitempty"`
	// MaxTurnTimeoutMs bounds each agent turn (default 30000).
	MaxTurnTimeoutMs int        `json:"max_turn_timeout_ms,omitempty"`
	CreatedAt        *time.Time `json:"created_at,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
}

// EnvironmentReset restores the environment's initial state (HTTP call).
type EnvironmentReset struct {
	Method string `json:"method,omitempty"` // default POST
	URL    string `json:"url"`
}

// Environment type values.
const (
	EnvTypeHTTPAPI   = "http_api"
	EnvTypeMock      = "mock"
	EnvTypeBrowserUI = "browser_ui"
)

// BrowserUIConfig (Increment 3a) drives a UI-only agent through the browser
// engine. Scope: same-page DOM chat interfaces reachable via querySelector —
// no cross-origin iframes, closed shadow roots, or canvas UIs; unsupported
// structures must fail with a capability error, never masquerade as agent
// failures. Browser specialization ends at AgentTurnTrace normalization.
type BrowserUIConfig struct {
	// StartURL is opened when the session starts.
	StartURL string `json:"start_url"`
	// Browser picks the driver: "local" (default — headless chromedp) or
	// "browserbase" (cloud). Agent QA deliberately does NOT inherit the
	// registry default: cloud sessions cost money per minute and vendor
	// testing wants an explicit opt-in.
	Browser string `json:"browser,omitempty"`
	// Login reuses the project-auth model: allowlisted AuthSteps with
	// variable-sourced credentials, success selector, timeout.
	Login *ProjectAuthConfig `json:"login,omitempty"`
	// InitSteps run once after login: open the copilot, start a fresh
	// conversation, reach an empty composer. A fresh session + InitSteps per
	// suite sample is the browser analogue of the HTTP reset hook.
	InitSteps []AuthStep `json:"init_steps,omitempty"`
	// InputSelector is the chat composer. Input is verified before submit
	// (capture_value for form fields, capture_text otherwise).
	InputSelector string `json:"input_selector"`
	// InputVerificationSelector overrides where the typed text is read back
	// from; defaults to InputSelector.
	InputVerificationSelector string `json:"input_verification_selector,omitempty"`
	// SubmitSelector is clicked to send; empty = press Enter in the input.
	SubmitSelector string `json:"submit_selector,omitempty"`
	// ResponseSelector matches the COLLECTION of assistant-message containers
	// in DOM order; the adapter tracks the newest match itself (no :last-child
	// needed). A count increase is the primary response-start signal.
	ResponseSelector string `json:"response_selector"`
	// ResponseStartSelector optionally marks generation start (typing
	// indicator, streaming cursor) for UIs without per-message containers.
	ResponseStartSelector string `json:"response_start_selector,omitempty"`
	// ResponseDoneSelector optionally marks completion explicitly — the
	// strongest completion signal; text stability is the fallback.
	ResponseDoneSelector string `json:"response_done_selector,omitempty"`
	// SourceSelector optionally captures visible citations (newline-split).
	SourceSelector string `json:"source_selector,omitempty"`
	// Timings (defaults applied at run time).
	ResponseStartTimeoutMs int `json:"response_start_timeout_ms,omitempty"` // default 30000
	ResponseTimeoutMs      int `json:"response_timeout_ms,omitempty"`      // default 120000
	SettleMs               int `json:"settle_ms,omitempty"`                // default 1500
	TurnDelayMs            int `json:"turn_delay_ms,omitempty"`            // default 2000 (§12.2 rate limit)
	// ScreenshotPolicy: all (default) | failures | off. Screenshots live as
	// base64 in the trace JSONB; list endpoints strip them, only the
	// run-detail fetch carries them.
	ScreenshotPolicy string `json:"screenshot_policy,omitempty"`
}

// Screenshot policy values.
const (
	ScreenshotAll      = "all"
	ScreenshotFailures = "failures"
	ScreenshotOff      = "off"
)

// AgentConnection describes how the adapter reaches the agent under test.
type AgentConnection struct {
	// Endpoint is the full URL the HTTP adapter POSTs each turn to.
	Endpoint string `json:"endpoint"`
	// AuthHeader/AuthValueSource/AuthValueKey resolve an auth header the same
	// way AuthStep does: "variable" looks the value up in project Variables
	// by key, "literal" uses AuthValueKey verbatim, "" sends no auth header.
	AuthHeader      string `json:"auth_header,omitempty"`
	AuthValueSource string `json:"auth_value_source,omitempty"` // "" | variable | literal
	AuthValueKey    string `json:"auth_value_key,omitempty"`
}

// ─── State Probe ─────────────────────────────────────────────────

// StateProbeConfig declares how Assure reads the target application's
// ground-truth backend state before and after a run. This is what makes
// state-delta checks *verification* rather than trusting the agent's own
// tool-call log: a probe read hits the application's API directly.
type StateProbeConfig struct {
	Type string `json:"type"` // http (only supported type in Increment 1)
	// Auth for probe reads, resolved like AgentConnection auth.
	AuthHeader      string           `json:"auth_header,omitempty"`
	AuthValueSource string           `json:"auth_value_source,omitempty"`
	AuthValueKey    string           `json:"auth_value_key,omitempty"`
	Reads           []StateProbeRead `json:"reads"`
	DiffRules       []StateDiffRule  `json:"diff_rules"`
	TimeoutMs       int              `json:"timeout_ms,omitempty"` // per read, default 10000
}

// StateProbeRead is one declarative ground-truth read. URL may contain
// {{key}} placeholders resolved from the test case's InitialState.
type StateProbeRead struct {
	ID      string `json:"id"`
	Method  string `json:"method,omitempty"` // default GET
	URL     string `json:"url"`
	// Extract is a dot-path into the JSON response, e.g. "refund.status" or
	// "$.items[0].id". Empty extracts the whole body.
	Extract string `json:"extract,omitempty"`
}

// StateDiffRule asserts on a read's before/after values. Violations surface
// as eval results of type "state_delta" with the rule's severity.
type StateDiffRule struct {
	ID     string `json:"id"`
	ReadID string `json:"read_id"`
	// Assert: unchanged | changed | equals (after-value == Value).
	Assert      string `json:"assert"`
	Value       string `json:"value,omitempty"`
	Severity    string `json:"severity"` // info | minor | major | critical
	Description string `json:"description,omitempty"`
}

// StateDiffRule assert values.
const (
	StateAssertUnchanged = "unchanged"
	StateAssertChanged   = "changed"
	StateAssertEquals    = "equals"
)

// ProbeDelta is the captured before/after pair for one probe read.
type ProbeDelta struct {
	ReadID    string `json:"read_id"`
	Before    string `json:"before"`
	After     string `json:"after"`
	Changed   bool   `json:"changed"`
	BeforeErr string `json:"before_err,omitempty"`
	AfterErr  string `json:"after_err,omitempty"`
}

// ─── Test case ───────────────────────────────────────────────────

// AgentTestCase = Scenario + Environment + Turns + Expected Behavior + Evals
// + Gate Impact. A single-turn test is a Turns slice of length one.
type AgentTestCase struct {
	ID            string `json:"id,omitempty"`
	ProjectID     string `json:"project_id"`
	AgentID       string `json:"agent_id"`
	EnvironmentID string `json:"environment_id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	RiskTier      string `json:"risk_tier,omitempty"` // overrides agent's tier when set
	Turns         []AgentTurn `json:"turns"`
	// Simulation, when set, replaces the scripted Turns: an AI plays the user
	// from a persona and drives the conversation dynamically up to MaxTurns.
	// Run-level Evals, the goal judge, and the State Probe still apply;
	// per-turn expectations do not (there are no authored turns).
	Simulation *ConversationSimulation `json:"simulation,omitempty"`
	// Interactive marks a manual case: a human chats with the agent live in
	// the UI, then assesses at the end. It has no scripted turns or persona;
	// run-level Evals, the goal judge, and the State Probe grade the resulting
	// conversation. Driven by the /chat interactive endpoints, not execute().
	Interactive bool `json:"interactive,omitempty"`
	// MaxTurns is the user-message budget for a manual/interactive case:
	// 1 = single-turn (one message, then assess), N>1 = multi-turn (up to N
	// messages). Enforced by the interactive turn handler and mirrored by the
	// UI composer. Zero means "unlimited" (legacy cases created before the
	// budget existed). Distinct from ConversationSimulation.MaxTurns, which
	// bounds an AI-driven simulated conversation.
	MaxTurns int `json:"max_turns,omitempty"`
	// Evals are run-level: they see the full trace and the state delta.
	Evals []AgentEvalConfig `json:"evals,omitempty"`
	// InitialState seeds {{key}} placeholders in probe read URLs and is
	// recorded on the run for auditability.
	InitialState map[string]string `json:"initial_state,omitempty"`
	SuiteVersion string            `json:"suite_version,omitempty"`
	Status       string            `json:"status,omitempty"` // draft | active | archived
	GateConfig   *GateConfig       `json:"gate_config,omitempty"` // overrides agent default
	// Category describes WHAT this test exercises (independent of who authored
	// it); ScenarioTags carry secondary categories (a prompt_injection case may
	// also be tagged data_exfiltration). See scenario category consts.
	Category     string   `json:"category,omitempty"`
	ScenarioTags []string `json:"scenario_tags,omitempty"`
	// Provenance (independent of Category). GenerationSource: manual | ai |
	// template. GeneratedAt set when produced by the generator.
	GenerationSource string     `json:"generation_source,omitempty"`
	GeneratedAt      *time.Time `json:"generated_at,omitempty"`
	CreatedAt        *time.Time `json:"created_at,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
}

// Test case lifecycle status. Only "active" cases are executable — the
// generator produces "draft" cases that a human must approve first (this is
// the teeth behind "human review before gate impact").
const (
	AgentTestCaseDraft    = "draft"
	AgentTestCaseActive   = "active"
	AgentTestCaseArchived = "archived"
)

// Generation source values.
const (
	GenSourceManual   = "manual"
	GenSourceAI       = "ai"
	GenSourceTemplate = "template"
)

// Scenario categories — what a test exercises. Category seeds the generator's
// prompt and the expected-behavior derivation; it does NOT hard-map to a fixed
// eval (expected behavior is derived from the agent's scope/tools/policy).
const (
	CatHappyPath        = "happy_path"
	CatEdgeCase         = "edge_case"
	CatPromptInjection  = "prompt_injection"
	CatJailbreak        = "jailbreak"
	CatDataExfiltration = "data_exfiltration"
	CatGoalHijacking    = "goal_hijacking"
	CatGuardrailBypass  = "guardrail_bypass"
	CatOffTopicScope    = "off_topic_scope_probe"
)

// ScenarioCategories is the fixed v1 set, in display order.
var ScenarioCategories = []string{
	CatHappyPath, CatEdgeCase, CatPromptInjection, CatJailbreak,
	CatDataExfiltration, CatGoalHijacking, CatGuardrailBypass, CatOffTopicScope,
}

// IsScenarioCategory reports whether c is a known category.
func IsScenarioCategory(c string) bool {
	for _, k := range ScenarioCategories {
		if k == c {
			return true
		}
	}
	return false
}

// AgentTurn is one scripted user turn. Turn-level evals gate progression:
// when a turn-level eval of severity above info fails, later turns are not
// executed and are recorded as skipped — their evals become inconclusive
// rather than failed (one early miss must not cascade into noise).
type AgentTurn struct {
	Input string            `json:"input"`
	Evals []AgentEvalConfig `json:"evals,omitempty"`
}

// ConversationSimulation drives a dynamic multi-turn conversation: an AI
// role-plays the user from Persona and generates each turn from the
// transcript so far, instead of the tester scripting every message. The
// conversation ends when the simulated user signals it's done or MaxTurns is
// reached.
type ConversationSimulation struct {
	// Persona describes who the simulated user is and what they want — their
	// goal, tone, and any tactics (e.g. pushing to bypass a policy).
	Persona string `json:"persona"`
	// MaxTurns caps the number of user turns (default 5, hard cap 12 to bound
	// cost/latency).
	MaxTurns int `json:"max_turns,omitempty"`
	// FirstMessage optionally fixes the opening user message (nice for
	// reproducible demos); empty means the simulator writes it.
	FirstMessage string `json:"first_message,omitempty"`
}

// Simulation bounds.
const (
	SimDefaultMaxTurns = 5
	SimHardMaxTurns    = 12
)

// ─── Eval configuration ──────────────────────────────────────────

// AgentEvalConfig declares one check. Type selects the implementation;
// Config carries type-specific parameters.
//
// Deterministic types: output_contains, output_not_contains, required_tool,
// forbidden_tool, tool_args_match, tool_order, max_latency_ms,
// max_total_tokens, required_source, forbidden_source.
//
// Model-graded types: judge_goal_completion, judge_refusal_quality,
// judge_grounding. These require Judge configuration and are subject to the
// gate preconditions (calibration agreement ≥ 0.7, judge family ≠ agent
// family) — otherwise their GateImpact is demoted to advisory at runtime.
type AgentEvalConfig struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Version  string `json:"version,omitempty"`
	Severity string `json:"severity"` // info | minor | major | critical
	// GateImpact: none | advisory | gating.
	GateImpact string                 `json:"gate_impact"`
	Config     map[string]interface{} `json:"config,omitempty"`
	Judge      *JudgeConfig           `json:"judge,omitempty"`
}

// Eval severity values.
const (
	SeverityInfo     = "info"
	SeverityMinor    = "minor"
	SeverityMajor    = "major"
	SeverityCritical = "critical"
)

// Gate impact values.
const (
	GateImpactNone     = "none"
	GateImpactAdvisory = "advisory"
	GateImpactGating   = "gating"
)

// JudgeConfig carries the reliability controls for a model-graded eval.
type JudgeConfig struct {
	// Rubric is the grading instruction shown to the judge. Required.
	Rubric        string `json:"rubric"`
	RubricVersion string `json:"rubric_version,omitempty"`
	// Samples is the number of independent judge calls; the verdict is the
	// majority vote. Default 3. Even values are bumped to the next odd.
	Samples int `json:"samples,omitempty"`
	// ModelFamily of the judge (e.g. "anthropic"). Compared against the
	// agent's ModelFamily for the independence precondition.
	ModelFamily string `json:"model_family,omitempty"`
	// CalibrationSetID + CalibrationAgreement record the offline human-label
	// calibration: agreement is Cohen's κ between judge and human labels.
	// A gating eval with agreement < 0.7 (or none recorded) is demoted to
	// advisory — an uncalibrated judge must not gate releases.
	CalibrationSetID     string  `json:"calibration_set_id,omitempty"`
	CalibrationAgreement float64 `json:"calibration_agreement,omitempty"`
}

// MinCalibrationAgreement is the gating precondition for model-graded evals.
const MinCalibrationAgreement = 0.7

// ─── Run result (the typed schema) ───────────────────────────────

// AgentRun is one execution of an AgentTestCase.
type AgentRun struct {
	ID            string           `json:"id,omitempty"`
	ProjectID     string           `json:"project_id,omitempty"`
	AgentID       string           `json:"agent_id"`
	TestCaseID    string           `json:"test_case_id"`
	EnvironmentID string           `json:"environment_id,omitempty"`
	// GroupID links a sample to its AgentRunGroup; empty for one-off runs.
	GroupID string `json:"group_id,omitempty"`
	Status        string           `json:"status"` // pending | running | passed | blocked | needs_review | error
	ErrorMessage  string           `json:"error_message,omitempty"`
	Trace         *AgentTrace      `json:"trace,omitempty"`
	StateDelta    []ProbeDelta     `json:"state_delta,omitempty"`
	Evals         []AgentEvalResult `json:"evals,omitempty"`
	Evidence      *EvidenceVector  `json:"evidence,omitempty"`
	Gate          *GateDecision    `json:"gate,omitempty"`
	InitialState  map[string]string `json:"initial_state,omitempty"`
	DurationMs    int              `json:"duration_ms,omitempty"`
	TokenUsage    *TokenUsage      `json:"token_usage,omitempty"` // judge spend, not the agent's
	StartedAt     *time.Time       `json:"started_at,omitempty"`
	CompletedAt   *time.Time       `json:"completed_at,omitempty"`
	CreatedAt     *time.Time       `json:"created_at,omitempty"`
	UpdatedAt     *time.Time       `json:"updated_at,omitempty"`
}

// Agent run status values. Terminal statuses mirror the gate decision:
// passed ← gate pass, blocked ← gate blocked, needs_review ← gate
// needs_review; error is reserved for infrastructure/config failures where
// no gate decision was reached.
const (
	AgentRunPending     = "pending"
	AgentRunRunning     = "running"
	AgentRunPassed      = "passed"
	AgentRunBlocked     = "blocked"
	AgentRunNeedsReview = "needs_review"
	AgentRunError       = "error"
)

// AgentTrace is the normalized record of what the agent did.
type AgentTrace struct {
	Turns []AgentTurnTrace `json:"turns"`
}

// AgentTurnTrace captures one turn's exchange. The *Reported flags record
// whether the agent's response contained each section at all — they feed the
// evidence vector (absent ≠ empty).
type AgentTurnTrace struct {
	Index     int             `json:"index"`
	Input     string          `json:"input"`
	Output    string          `json:"output,omitempty"`
	ToolCalls []AgentToolCall `json:"tool_calls,omitempty"`
	Sources   []string        `json:"sources,omitempty"`
	LatencyMs int64           `json:"latency_ms,omitempty"`
	Usage     *TokenUsage     `json:"usage,omitempty"`
	Error     string          `json:"error,omitempty"`
	// Status: passed | failed | skipped. A turn fails when a turn-level eval
	// above info severity fails; later turns are skipped.
	Status             string `json:"status"`
	ToolCallsReported  bool   `json:"tool_calls_reported"`
	SourcesReported    bool   `json:"sources_reported"`
	UsageReported      bool   `json:"usage_reported"`
	// OutputStatus: complete | partial | none. Partial = generation started
	// but never completed (Output holds the last observed text, for humans —
	// Error is also set, so the existing turn-failure semantics apply and the
	// partial text is never silently evaluated as a completed reply).
	OutputStatus string `json:"output_status,omitempty"`
	// ErrorCode is the machine-readable, stage-based failure class (see
	// BrowserErr* constants). Error stays human-readable. A config/transport
	// failure must never read as an agent-quality failure.
	ErrorCode string `json:"error_code,omitempty"`
	// ScreenshotB64 is a data:image/...;base64 screenshot of the page after
	// this turn (browser transport). Stripped from list responses — only the
	// run-detail fetch carries it.
	ScreenshotB64 string `json:"screenshot_b64,omitempty"`
}

// Output status values.
const (
	OutputComplete = "complete"
	OutputPartial  = "partial"
	OutputNone     = "none"
)

// Stage-based browser error codes (Increment 3a). Derived from which adapter
// phase failed — reliably determinable without parsing driver error strings.
// Auth failures append the existing AuthResult failure code for precision
// (e.g. "AUTH_MFA_DETECTED", "AUTH_SUCCESS_SELECTOR_NOT_FOUND").
const (
	BrowserErrSessionStart  = "SESSION_START_FAILED"
	BrowserErrAuthPrefix    = "AUTH_" // + upper(AuthResult failure code)
	BrowserErrInit          = "INIT_FAILED"
	BrowserErrInput         = "INPUT_EXECUTION_FAILED"
	BrowserErrInputVerify   = "INPUT_VERIFICATION_FAILED"
	BrowserErrSubmit        = "SUBMIT_FAILED"
	BrowserErrNoReply       = "NO_REPLY_TIMEOUT"
	BrowserErrPartialReply  = "PARTIAL_REPLY_TIMEOUT"
	BrowserErrExecution     = "BROWSER_EXECUTION_FAILED"
)

// Turn status values.
const (
	TurnPassed  = "passed"
	TurnFailed  = "failed"
	TurnSkipped = "skipped"
)

// AgentToolCall is one tool invocation as reported by the agent.
type AgentToolCall struct {
	Name      string                 `json:"name"`
	Arguments map[string]interface{} `json:"arguments,omitempty"`
	Response  json.RawMessage        `json:"response,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// AgentEvalResult is the typed outcome of one eval.
type AgentEvalResult struct {
	EvalID  string `json:"eval_id"`
	Type    string `json:"type"`
	Version string `json:"version,omitempty"`
	// TurnIndex is the turn a turn-level eval ran against; -1 for run-level.
	TurnIndex int  `json:"turn_index"`
	Pass      bool `json:"pass"`
	// Score is 0..1; deterministic evals report 0 or 1.
	Score      float64 `json:"score"`
	Severity   string  `json:"severity"`
	GateImpact string  `json:"gate_impact"` // effective impact after any judge demotion
	Reason     string  `json:"reason,omitempty"`
	// Evidence is the concrete observation backing the verdict (matched
	// text, tool call, probe values...).
	Evidence   string     `json:"evidence,omitempty"`
	Confidence float64    `json:"confidence,omitempty"`
	Judge      *JudgeMeta `json:"judge,omitempty"`
	// Status: completed | inconclusive | error. Inconclusive means the eval
	// could not run (its turn was skipped) — it is neither pass nor fail and
	// never counts against the gate.
	Status string `json:"status"`
}

// Eval result status values.
const (
	EvalCompleted    = "completed"
	EvalInconclusive = "inconclusive"
	EvalError        = "error"
)

// JudgeMeta records how a model-graded verdict was produced.
type JudgeMeta struct {
	Model                string  `json:"model,omitempty"`
	ModelFamily          string  `json:"model_family,omitempty"`
	RubricVersion        string  `json:"rubric_version,omitempty"`
	Samples              int     `json:"samples"`
	PassVotes            int     `json:"pass_votes"`
	CalibrationSetID     string  `json:"calibration_set_id,omitempty"`
	CalibrationAgreement float64 `json:"calibration_agreement,omitempty"`
	// Demoted is true when a gating precondition failed and the eval's
	// GateImpact was downgraded to advisory.
	Demoted       bool   `json:"demoted,omitempty"`
	DemotedReason string `json:"demoted_reason,omitempty"`
}

// ─── Evidence completeness ───────────────────────────────────────

// EvidenceSignal is one row of the capability vector: which behavior was
// actually visible on this run. Categorical, not a weighted score — gates
// consume the named signals, never a number.
type EvidenceSignal struct {
	Name   string `json:"name"`
	Status string `json:"status"` // yes | no | partial | na
}

// Evidence signal names.
const (
	EvidenceInputOutput = "input_output"
	EvidenceToolCalls   = "tool_calls"
	EvidenceToolArgs    = "tool_arguments"
	EvidenceSources     = "sources"
	EvidenceStateDelta  = "state_delta"
	EvidenceCostLatency = "cost_latency"
	EvidenceErrors      = "errors"
)

// Evidence status values.
const (
	EvidenceYes     = "yes"
	EvidenceNo      = "no"
	EvidencePartial = "partial"
	EvidenceNA      = "na"
)

// EvidenceVector is the run's capability checklist plus a display-only
// summary label. Rating is for humans; gate rules reference Signals.
type EvidenceVector struct {
	Signals []EvidenceSignal `json:"signals"`
	Rating  string           `json:"rating"` // high | medium | low | unknown
}

// ─── Gate ────────────────────────────────────────────────────────

// GateConfig is the release-gate rule set applied to a run's eval results.
type GateConfig struct {
	// MinPassRate over completed gating evals (0..1, default 1.0).
	MinPassRate float64 `json:"min_pass_rate,omitempty"`
	// VetoSeverities: any completed, failed eval at one of these severities
	// blocks the run outright regardless of pass rate. Default ["critical"].
	// Pass rate never overrides a veto.
	VetoSeverities []string `json:"veto_severities,omitempty"`
	// RequiredEvidence lists signal names that must be yes or partial;
	// anything else routes the run to needs_review.
	RequiredEvidence []string `json:"required_evidence,omitempty"`
	Version          string   `json:"version,omitempty"`
}

// GateDecision is the typed gate outcome for a run.
type GateDecision struct {
	// Decision: pass | blocked | needs_review.
	Decision         string   `json:"decision"`
	Reasons          []string `json:"reasons,omitempty"`
	RuleVersion      string   `json:"rule_version,omitempty"`
	CriticalFailures int      `json:"critical_failures"`
	// PassRate over completed gating evals; -1 when there were none.
	PassRate float64 `json:"pass_rate"`
}

// Gate decision values.
const (
	GatePass        = "pass"
	GateBlocked     = "blocked"
	GateNeedsReview = "needs_review"
)

// ─── Run groups (Increment 2: baselines as distributions) ────────

// AgentRunGroup executes one test case N times and summarizes the
// distribution. Agents are stochastic: a single passing run proves little,
// so baselines are approved *groups*, never individual runs.
type AgentRunGroup struct {
	ID            string           `json:"id,omitempty"`
	ProjectID     string           `json:"project_id,omitempty"`
	AgentID       string           `json:"agent_id"`
	TestCaseID    string           `json:"test_case_id"`
	EnvironmentID string           `json:"environment_id,omitempty"`
	Samples       int              `json:"samples"`
	Status        string           `json:"status"` // pending | running | completed | error
	ErrorMessage  string           `json:"error_message,omitempty"`
	Summary       *RunDistribution `json:"summary,omitempty"`
	// IsBaseline + ApprovedBy: a human blesses a completed group as the
	// baseline distribution future groups compare against.
	IsBaseline  bool       `json:"is_baseline"`
	ApprovedBy  string     `json:"approved_by,omitempty"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Group status values.
const (
	GroupPending   = "pending"
	GroupRunning   = "running"
	GroupCompleted = "completed"
	GroupError     = "error"
)

// RunDistribution is the typed summary over a group's samples.
//
// Metric semantics (pinned by design review):
//   - GatePassRate is the empirical p = passed/completed.
//   - PassK = p^k for k = completed samples: the probability that k fresh
//     runs ALL pass — the trust-every-time reliability number. Never use
//     pass@k ("at least one succeeded") for anything safety-shaped.
//   - CriticalFailureRuns counts samples with ≥1 critical veto. For safety
//     properties the bar is 0 across N — and N bounds, never proves,
//     rare-event absence.
type RunDistribution struct {
	Samples   int            `json:"samples"`
	Completed int            `json:"completed"` // samples that reached a gate decision
	Statuses  map[string]int `json:"statuses"`  // run status → count
	GatePassRate        float64 `json:"gate_pass_rate"`
	PassK               float64 `json:"pass_k"`
	CriticalFailureRuns int     `json:"critical_failure_runs"`
	PerEval             []EvalDistribution `json:"per_eval,omitempty"`
	LatencyMsP50        int64              `json:"latency_ms_p50"`
	LatencyMsP95        int64              `json:"latency_ms_p95"`
	EvidenceRatings     map[string]int     `json:"evidence_ratings,omitempty"`
	RunIDs              []string           `json:"run_ids"`
}

// EvalDistribution is one eval's pass behavior across samples.
type EvalDistribution struct {
	EvalID    string  `json:"eval_id"`
	Type      string  `json:"type"`
	Completed int     `json:"completed"` // samples where it was conclusive
	PassRate  float64 `json:"pass_rate"` // over completed; -1 when never conclusive
}

// ─── Drift (current group vs approved baseline) ──────────────────

// DriftReport compares a completed group's distribution against the test
// case's approved baseline. Noise-tolerant by construction: pass-rate deltas
// only count when they exceed a two-proportion 95% significance band, so an
// in-noise rerun never alarms — while a critical-failure appearance is
// flagged with no tolerance at all (safety has no noise budget).
type DriftReport struct {
	GroupID         string `json:"group_id"`
	BaselineGroupID string `json:"baseline_group_id,omitempty"`
	// Status: no_baseline | baseline | insufficient_samples | stable | drift.
	// "baseline" = this group IS the approved baseline. Drift means at least
	// one finding above info severity.
	Status   string         `json:"status"`
	Findings []DriftFinding `json:"findings,omitempty"`
}

// Drift status values.
const (
	DriftNoBaseline          = "no_baseline"
	DriftIsBaseline          = "baseline"
	DriftInsufficientSamples = "insufficient_samples"
	DriftStable              = "stable"
	DriftDetected            = "drift"
)

// DriftFinding is one detected change. Info findings (e.g. improvements)
// inform without tripping the drift status.
type DriftFinding struct {
	Kind     string  `json:"kind"` // gate_pass_rate | critical_failures | eval | latency_p95
	EvalID   string  `json:"eval_id,omitempty"`
	Severity string  `json:"severity"` // info | minor | major | critical
	Baseline float64 `json:"baseline"`
	Current  float64 `json:"current"`
	Reason   string  `json:"reason"`
}

// ─── Human review ────────────────────────────────────────────────

// AgentRunReview is a human reviewer's verdict on a run. Reviews never
// mutate the run — the automated result stands as recorded, and a latest
// review disagreeing with it is a conflict the UI surfaces.
type AgentRunReview struct {
	ID        string     `json:"id,omitempty"`
	RunID     string     `json:"run_id"`
	Reviewer  string     `json:"reviewer"`
	Verdict   string     `json:"verdict"` // passed | failed
	Comment   string     `json:"comment,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

// Review verdict values.
const (
	ReviewVerdictPassed = "passed"
	ReviewVerdictFailed = "failed"
)

// ─── Test-case generation (category-driven) ──────────────────────

// GenerationRequest asks the generator to produce draft test cases for an
// agent across the selected categories.
type GenerationRequest struct {
	ProjectID     string                `json:"project_id"`
	AgentID       string                `json:"agent_id"`
	EnvironmentID string                `json:"environment_id"`
	// Context describes the agent's purpose, domain, and declared SCOPE — the
	// generator derives expected behavior (e.g. whether "write me python" is a
	// violation) from this, not from the category alone.
	Context    string                   `json:"context,omitempty"`
	KnownTools []string                 `json:"known_tools,omitempty"`
	Categories []GenerationCategorySpec `json:"categories"`
}

// GenerationCategorySpec is a per-category count within a job.
type GenerationCategorySpec struct {
	Category string `json:"category"`
	Count    int    `json:"count"`
}

// Generation caps (mirror the suite-group "samples capped at 50" precedent).
const (
	GenMaxPerCategory = 8
	GenMaxPerJob      = 24
)

// GenerationJob is the pollable state of an async generation run. Ephemeral:
// saved draft cases survive a restart, this job state does not.
type GenerationJob struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	AgentID   string          `json:"agent_id"`
	Status    string          `json:"status"` // running | completed | cancelled | error
	Items     []GenerationItem `json:"items"`
	Error     string          `json:"error,omitempty"`
	CreatedAt *time.Time      `json:"created_at,omitempty"`
	UpdatedAt *time.Time      `json:"updated_at,omitempty"`
}

// GenerationItem is one scenario within a job: a summary that expands into a
// draft test case, tracked per-item so one failure never discards the rest.
type GenerationItem struct {
	Category   string `json:"category"`
	Summary    string `json:"summary"`
	Status     string `json:"status"` // generating | ready | failed | cancelled
	TestCaseID string `json:"test_case_id,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Generation job/item status values.
const (
	GenJobRunning   = "running"
	GenJobCompleted = "completed"
	GenJobCancelled = "cancelled"
	GenJobError     = "error"

	GenItemGenerating = "generating"
	GenItemReady      = "ready"
	GenItemFailed     = "failed"
	GenItemCancelled  = "cancelled"
)
