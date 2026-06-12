package models

import "time"

// TestProject represents a test automation project
type TestProject struct {
	ID            string     `json:"id,omitempty"`
	Name          string     `json:"name"`
	Description   string     `json:"description,omitempty"`
	BaseURL       string     `json:"base_url"`
	Framework     string     `json:"framework,omitempty"`     // playwright, cypress, selenium
	Language      string     `json:"language,omitempty"`      // typescript, javascript, python
	Status        string     `json:"status,omitempty"`        // active, archived
	RepositoryURL string     `json:"repository_url,omitempty"` // original GitHub repo URL
	// AuthConfig optionally describes how to authenticate to the target app
	// before analyze/generate capture. nil or Type=="none" means disabled.
	AuthConfig *ProjectAuthConfig `json:"auth_config,omitempty"`
	CreatedAt  *time.Time         `json:"created_at,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
	SuiteCount    int        `json:"suite_count"`
	PassedRuns    int        `json:"passed_runs"`
	FailedRuns    int        `json:"failed_runs"`
}

// Workspace tracks a per-project on-disk workspace. Two flavors:
//   - origin=imported: cloned from a GitHub repo (existing behavior).
//   - origin=generated: rendered from native test cases by the generator.
//   - origin=detached: user-owned after explicit detach from a generated workspace.
//
// WorkDir is resolved at runtime from config.Server.WorkspaceRoot; it is not
// stored in the database because it is environment-specific.
type Workspace struct {
	ID                string                 `json:"id,omitempty"`
	ProjectID         string                 `json:"project_id"`
	RepoURL           string                 `json:"repo_url"`
	Branch            string                 `json:"branch,omitempty"`
	CommitSHA         string                 `json:"commit_sha,omitempty"`
	WorkDir           string                 `json:"work_dir,omitempty"` // runtime-only, not persisted
	Status            string                 `json:"status"`             // ready | stale | error | generating
	LastSyncedAt      *time.Time             `json:"last_synced_at,omitempty"`
	LastOpenedAt      *time.Time             `json:"last_opened_at,omitempty"`
	DirtyState        bool                   `json:"dirty_state"`
	Origin            string                 `json:"origin"` // imported | generated | detached
	Framework         string                 `json:"framework,omitempty"`
	Language          string                 `json:"language,omitempty"`
	GeneratorID       string                 `json:"generator_id,omitempty"`
	LastGeneratedAt   *time.Time             `json:"last_generated_at,omitempty"`
	GeneratorConfig   map[string]interface{} `json:"generator_config,omitempty"`
	WorkspaceChecksum string                 `json:"workspace_checksum,omitempty"`
	LastError         string                 `json:"last_error,omitempty"`
	CreatedAt         *time.Time             `json:"created_at,omitempty"`
	UpdatedAt         *time.Time             `json:"updated_at,omitempty"`
}

// Workspace origin values.
const (
	WorkspaceOriginImported  = "imported"
	WorkspaceOriginGenerated = "generated"
	WorkspaceOriginDetached  = "detached"
)

// Workspace status values.
const (
	WorkspaceStatusReady      = "ready"
	WorkspaceStatusStale      = "stale"
	WorkspaceStatusError      = "error"
	WorkspaceStatusGenerating = "generating"
)

// TestSuite represents a collection of test cases within a project
type TestSuite struct {
	ID           string       `json:"id,omitempty"`
	ProjectID    string       `json:"project_id"`
	Name         string       `json:"name"`
	Description  string       `json:"description,omitempty"`
	Status       string       `json:"status,omitempty"`        // draft, active, archived
	ImportStatus string       `json:"import_status,omitempty"` // complete, partial, needs_review (computed)
	CreatedAt    *time.Time   `json:"created_at,omitempty"`
	UpdatedAt    *time.Time   `json:"updated_at,omitempty"`
	Project      *TestProject `json:"project,omitempty"`
	TestCases    []TestCase   `json:"test_cases,omitempty"`
	TestCount    int          `json:"test_count"`
}

// TestCase represents an individual test case within a suite
type TestCase struct {
	ID                      string               `json:"id,omitempty"`
	SuiteID                 string               `json:"suite_id"`
	Name                    string               `json:"name"`
	Description             string               `json:"description,omitempty"`
	Status                  string               `json:"status,omitempty"`   // draft, active, archived
	Priority                string               `json:"priority,omitempty"` // low, medium, high, critical
	Tags                    []string             `json:"tags,omitempty"`
	TestType                string               `json:"test_type,omitempty"`   // e2e, auth, crud, negative, critical, smoke
	SourceFile              string               `json:"source_file,omitempty"` // Original source file path
	SourceLine              int                  `json:"source_line,omitempty"` // Line number in source file
	GeneratedCode           string               `json:"generated_code,omitempty"`
	Steps                   []TestStep           `json:"steps,omitempty"`
	SelfHealingEnabled      bool                 `json:"self_healing_enabled"`
	VisualValidationEnabled bool                 `json:"visual_validation_enabled"`
	RobustClickEnabled      bool                 `json:"robust_click_enabled"`
	FeatureToggles          *FeatureToggleConfig `json:"feature_toggles,omitempty"`
	CreatedAt               *time.Time           `json:"created_at,omitempty"`
	UpdatedAt               *time.Time           `json:"updated_at,omitempty"`
	Suite                   *TestSuite           `json:"suite,omitempty"`
}

// TestScenario represents a test scenario with AI-generated steps
type TestScenario struct {
	ID                      string               `json:"id,omitempty"`
	ProjectID               string               `json:"project_id"`
	Name                    string               `json:"name"`
	Description             string               `json:"description,omitempty"`
	Status                  string               `json:"status,omitempty"` // draft, active, archived
	GeneratedSteps          []TestStep           `json:"generated_steps,omitempty"`
	TestSteps               []TestStep           `json:"test_steps,omitempty"` // Alias for GeneratedSteps
	TestData                TestData             `json:"test_data,omitempty"`
	SelfHealingEnabled      bool                 `json:"self_healing_enabled,omitempty"`
	VisualValidationEnabled bool                 `json:"visual_validation_enabled,omitempty"`
	RobustClickEnabled      bool                 `json:"robust_click_enabled,omitempty"`
	FeatureToggles          *FeatureToggleConfig `json:"feature_toggles,omitempty"`
	CreatedAt               *time.Time           `json:"created_at,omitempty"`
	UpdatedAt               *time.Time           `json:"updated_at,omitempty"`
	Project                 *TestProject         `json:"project,omitempty"`
}

// TestStep represents a single step in a test scenario
type TestStep struct {
	ID                   string                 `json:"id,omitempty"`
	StepNumber           int                    `json:"step_number,omitempty"` // Step sequence number
	Type                 string                 `json:"type"`                  // navigate, click, fill, assert, wait, scroll, hover, select, screenshot
	Description          string                 `json:"description,omitempty"`
	Action               string                 `json:"action,omitempty"`                // Detailed action description
	Target               string                 `json:"target,omitempty"`                // Semantic target description
	Selector             string                 `json:"selector,omitempty"`              // CSS/XPath selector
	SelectorType         string                 `json:"selector_type,omitempty"`         // css, xpath, text, role
	Value                string                 `json:"value,omitempty"`                 // Input value or expected value (when ValueSource is "" or "literal")
	ValueSource          string                 `json:"value_source,omitempty"`          // "" | "literal" | "env" — how to resolve the input value at run time
	ValueKey             string                 `json:"value_key,omitempty"`             // key to look up when ValueSource == "env"
	URL                  string                 `json:"url,omitempty"`                   // For navigate steps
	Timeout              int                    `json:"timeout,omitempty"`               // Timeout in ms
	Optional             bool                   `json:"optional,omitempty"`              // If true, step failure won't fail test
	Status               string                 `json:"status,omitempty"`                // pending, passed, failed, healed
	Error                string                 `json:"error,omitempty"`                 // Error message if failed
	Reasoning            string                 `json:"reasoning,omitempty"`             // AI reasoning for this step
	VisualValidation     *VisualValidation      `json:"visual_validation,omitempty"`     // Screenshot comparison config
	Healing              *HealingInfo           `json:"healing,omitempty"`               // Self-healing metadata
	AlternativeSelectors []string               `json:"alternative_selectors,omitempty"` // Backup selectors
	SelectorCandidates   []SelectorCandidate    `json:"selector_candidates,omitempty"`   // Robust selector options
	FeatureToggles       *FeatureToggleConfig   `json:"feature_toggles,omitempty"`       // Feature toggle configuration
	ClickResults         []ClickResult          `json:"click_results,omitempty"`         // Results from robust click attempts
	Coordinate           []int                  `json:"coordinate,omitempty"`            // [x, y] for coordinate-based actions
	Metadata             map[string]interface{} `json:"metadata,omitempty"`
	ExpectedEffect       string                 `json:"expected_effect,omitempty"`       // Layer 2 verification-predicate class (declared or inferred); frozen for replay
	Intent               *ActionIntent          `json:"intent,omitempty"`                // Layer 3 recovery scoping (declared or inferred); frozen for replay
	ResolvedHandle       *ElementHandle         `json:"resolved_handle,omitempty"`       // Layer 4 — the handle that PROVABLY worked at discovery
	PostState            *StepFingerprint       `json:"post_state,omitempty"`            // Layer 4 — deterministic replay oracle
	Screenshot           []byte                 `json:"-"` // Post-action screenshot (not serialized to JSON)
}

// ElementHandle (Layer 4) is the persisted record of the element a successful
// discovery step actually resolved. ResolvedSelector is by construction a
// selector that worked at least once — never an invented string. Lean by
// design: no ranked candidate lists, no bounding box (the existing
// AlternativeSelectors/Coordinate on the step remain the fallback chain).
type ElementHandle struct {
	CometID          string    `json:"comet_id,omitempty"` // snapshot-scoped; informational only (ids do not survive sessions)
	TagName          string    `json:"tag_name,omitempty"`
	Role             string    `json:"role,omitempty"`
	Text             string    `json:"text,omitempty"`
	AriaLabel        string    `json:"aria_label,omitempty"`
	Placeholder      string    `json:"placeholder,omitempty"`
	InputType        string    `json:"input_type,omitempty"`
	ResolvedSelector string    `json:"resolved_selector"`            // the selector that won at execution
	ResolvedStrategy string    `json:"resolved_strategy,omitempty"`  // selector|click-strategy name|coordinate
	Coordinate       []int     `json:"coordinate,omitempty"`         // last-resort fallback
	CapturedAt       time.Time `json:"captured_at"`
}

// StepFingerprint (Layer 4) distills the post-action ObservedState to the
// cheap, stable signals worth asserting on replay. Deliberately lean (design
// review): no whole-tree hashes, no screenshot pHash, no absolute collection
// counts (FC10 — feeds grow between replays; deltas are asserted live by
// VerifyByState instead).
type StepFingerprint struct {
	URL           string `json:"url,omitempty"`   // normalized route; soft-asserted (dynamic ids drift)
	Title         string `json:"title,omitempty"` // informational
	DialogCount   int    `json:"dialog_count"`    // hard-asserted on replay
	EditableFocus bool   `json:"editable_focus"`  // soft-asserted (blur timing varies)
}

// ActionIntent (Layer 3) is the declared/inferred expected surface effect of a
// step. It scopes non-destructive recovery (never close a surface the current
// step opened) and lets the progress guard exclude observe-only steps from the
// stall count. Persisted on TestStep so replay reuses it.
type ActionIntent struct {
	Kind               string `json:"kind"`                          // open_surface|close_surface|navigate|fill_field|submit|inspect
	ExpectSurfaceDelta int    `json:"expect_surface_delta,omitempty"` // +1 opens a modal, -1 closes one, 0 none
	ObserveOnly        bool   `json:"observe_only,omitempty"`        // scroll/wait/hover/inspect — excluded from progress-stall counting
}

// RunFlag (Layer 3) is the proceed-and-flag channel: a non-fatal condition
// recorded on the run instead of hard-aborting (e.g. progress_stalled,
// auth_unconfirmed). The run continues or stops with a precise reason rather
// than burning silently to the step limit.
type RunFlag struct {
	Kind       string `json:"kind"`                   // progress_stalled | auth_unconfirmed | ...
	Reason     string `json:"reason,omitempty"`
	StepNumber int    `json:"step_number,omitempty"`
}

// SelectorCandidate represents a possible selector for an element with confidence score
type SelectorCandidate struct {
	Type       string  `json:"type"`       // testid, role, text, css, xpath
	Value      string  `json:"value"`      // The actual selector string
	Confidence float64 `json:"confidence"` // 0-1 score
}

// VisualValidation contains visual regression testing configuration
type VisualValidation struct {
	Enabled       bool    `json:"enabled"`
	BaselineImage string  `json:"baseline_image,omitempty"`
	Threshold     float64 `json:"threshold,omitempty"` // 0.0 to 1.0
	IgnoreRegions []struct {
		X      int `json:"x"`
		Y      int `json:"y"`
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"ignore_regions,omitempty"`
}

// HealingInfo contains self-healing metadata for a step
type HealingInfo struct {
	OriginalSelector string   `json:"original_selector,omitempty"`
	HealedSelector   string   `json:"healed_selector,omitempty"`
	HealedAt         string   `json:"healed_at,omitempty"`
	Confidence       float64  `json:"confidence,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	Alternatives     []string `json:"alternatives,omitempty"`
}

// TestData is a flexible key-value store for test data
type TestData map[string]interface{}

// TokenUsage tracks token consumption for AI operations
type TokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// TestRun represents a single execution of a test scenario
type TestRun struct {
	ID            string                 `json:"id,omitempty"`
	ScenarioID    string                 `json:"scenario_id,omitempty"`
	SuiteID       string                 `json:"suite_id,omitempty"`
	ProjectID     string                 `json:"project_id,omitempty"`
	TestCaseID    string                 `json:"test_case_id,omitempty"` // Derived from suite/test case relationship
	Status        string                 `json:"status,omitempty"`       // pending, running, passed, failed, cancelled
	ErrorMessage  string                 `json:"error_message,omitempty"`
	DurationMs    int                    `json:"duration_ms,omitempty"`
	Duration      int                    `json:"duration,omitempty"` // in seconds
	TotalTests    int                    `json:"total_tests,omitempty"`
	PassedTests   int                    `json:"passed_tests,omitempty"`
	FailedTests   int                    `json:"failed_tests,omitempty"`
	SessionReplay string                 `json:"session_replay,omitempty"`  // Browserbase replay URL
	ExecutionMode string                 `json:"execution_mode,omitempty"`  // real_browser, simulation
	TestSuiteName string                 `json:"test_suite_name,omitempty"` // Enriched at API layer
	TestCaseName  string                 `json:"test_case_name,omitempty"`  // Enriched at API layer
	Environment   string                 `json:"environment,omitempty"`     // browserbase, local
	SessionID     string                 `json:"session_id,omitempty"`      // Browserbase session ID
	StepsExecuted []TestStep             `json:"steps_executed,omitempty"`
	Results       map[string]interface{} `json:"results,omitempty"`
	Changes       []TestStepChange       `json:"changes,omitempty"` // Auto-fix changes
	Flags         []RunFlag              `json:"flags,omitempty"`   // Layer 3 proceed-and-flag conditions (progress_stalled, auth_unconfirmed, ...)
	StartedAt     *time.Time             `json:"started_at,omitempty"`
	CompletedAt   *time.Time             `json:"completed_at,omitempty"`
	CreatedAt     *time.Time             `json:"created_at,omitempty"`
	UpdatedAt     *time.Time             `json:"updated_at,omitempty"`
	Scenario      *TestScenario          `json:"scenario,omitempty"`
	TokenUsage    *TokenUsage            `json:"token_usage,omitempty"` // AI token consumption
}

// TestStepChange represents a change made during self-healing
type TestStepChange struct {
	StepIndex  int     `json:"step_index"`
	ChangeType string  `json:"change_type"` // selector_healed, step_added, step_removed
	OldValue   string  `json:"old_value,omitempty"`
	NewValue   string  `json:"new_value,omitempty"`
	Reason     string  `json:"reason,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
}

// RAGSource represents a knowledge source for AI context
type RAGSource struct {
	ID           string     `json:"id,omitempty"`
	ProjectID    string     `json:"project_id"`
	Type         string     `json:"type"` // url, file, text
	Name         string     `json:"name"`
	URL          string     `json:"url,omitempty"`
	FilePath     string     `json:"file_path,omitempty"`
	Content      string     `json:"content,omitempty"`
	Status       string     `json:"status,omitempty"` // pending, processed, error
	ErrorMessage string     `json:"error_message,omitempty"`
	CreatedAt    *time.Time `json:"created_at,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
}

// AgentAction represents a single action taken by the autonomous agent
type AgentAction struct {
	StepNumber       int    `json:"step_number"`
	Action           string `json:"action"` // click, type, navigate, wait, assert
	Target           string `json:"target"` // Element description or URL
	Value            string `json:"value,omitempty"`
	Reasoning        string `json:"reasoning"` // Why the agent chose this action
	AnalysisTask     string `json:"analysis_task,omitempty"`
	AnalysisVisual   string `json:"analysis_visual,omitempty"`
	AnalysisPriority string `json:"analysis_priority,omitempty"`
	Description      string `json:"description,omitempty"` // User-friendly description
	Selector         string `json:"selector,omitempty"`    // Technical selector (e.g., data-comet-id)
	Screenshot       []byte `json:"screenshot,omitempty"`
	Coordinate       []int    `json:"coordinate,omitempty"` // [x, y] for coordinate-based actions
	Success          bool     `json:"success"`
	Error            string   `json:"error,omitempty"`
	Flag             *RunFlag `json:"flag,omitempty"` // Layer 3 proceed-and-flag condition raised on this step
}

// ClickStrategy represents the 4-tier fallback strategy for click actions
type ClickStrategy struct {
	Type        string `json:"type"`     // standard, search, javascript, text_spatial
	Priority    int    `json:"priority"` // 1 (highest) to 4 (lowest)
	Enabled     bool   `json:"enabled"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ClickResult represents the result of a click attempt
type ClickResult struct {
	Success      bool          `json:"success"`
	Strategy     ClickStrategy `json:"strategy"`
	Selector     string        `json:"selector,omitempty"`
	Error        string        `json:"error,omitempty"`
	AttemptTime  time.Time     `json:"attempt_time"`
	FallbackUsed bool          `json:"fallback_used"`
	Element      ElementInfo   `json:"element,omitempty"`
}

// ElementInfo provides details about an element found during click strategy
type ElementInfo struct {
	TagName     string                 `json:"tag_name"`
	Text        string                 `json:"text,omitempty"`
	Attributes  map[string]string      `json:"attributes,omitempty"`
	BoundingBox BoundingBox            `json:"bounding_box,omitempty"`
	Visible     bool                   `json:"visible"`
	Clickable   bool                   `json:"clickable"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
}

// BoundingBox represents element position and size
type BoundingBox struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// FeatureToggleConfig represents the state of feature toggles for a test
type FeatureToggleConfig struct {
	SelfHealingEnabled      bool `json:"self_healing_enabled"`
	VisualValidationEnabled bool `json:"visual_validation_enabled"`
	RobustClickEnabled      bool `json:"robust_click_enabled"`
	DebugMode               bool `json:"debug_mode,omitempty"`
}

// === Variables & Environments ===

// Environment represents a named execution environment (e.g., "dev", "staging", "prod")
type Environment struct {
	ID        string     `json:"id,omitempty"`
	ProjectID string     `json:"project_id"`
	Name      string     `json:"name"`
	IsDefault bool       `json:"is_default"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Variable represents a configurable variable for test execution
type Variable struct {
	ID            string     `json:"id,omitempty"`
	ProjectID     string     `json:"project_id"`
	EnvironmentID string     `json:"environment_id,omitempty"` // empty = global
	Name          string     `json:"name"`
	Value         string     `json:"value,omitempty"`  // empty for secrets on read
	VarType       string     `json:"var_type"`         // string, secret, url
	Source        string     `json:"source,omitempty"` // manual, dotenv, import, github
	Required      bool       `json:"required"`
	Description   string     `json:"description,omitempty"`
	CreatedAt     *time.Time `json:"created_at,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

// VariableDetection captures variables found during import
type VariableDetection struct {
	Name     string   `json:"name"`
	Required bool     `json:"required"`
	VarType  string   `json:"var_type"`         // string, secret, url
	Source   string   `json:"source,omitempty"` // where it was found: template_literal, env_var, header
	Default  string   `json:"default,omitempty"`
	Example  string   `json:"example,omitempty"`
	UsedBy   []string `json:"used_by,omitempty"` // test case names that reference this variable
}

// VariableValidationResult shows whether required variables are configured
type VariableValidationResult struct {
	Valid          bool                `json:"valid"`
	MissingVars    []string            `json:"missing_vars,omitempty"`
	ResolvedVars   map[string]string   `json:"resolved_vars,omitempty"`   // name -> value (secrets masked)
	UnresolvedVars []VariableDetection `json:"unresolved_vars,omitempty"` // detailed info
}

// === Test Data Detection ===

// DetectedTestData represents a piece of test data found during Playwright import.
// The parser analyzes usage context to classify values as config, inputs, or assertions.
type DetectedTestData struct {
	Name       string   `json:"name"`            // Variable/field name (e.g., "email", "BASE_URL")
	Value      string   `json:"value,omitempty"` // Detected value (e.g., "test@example.com")
	Category   string   `json:"category"`        // runtime_config, test_input, ui_input, expected_output, constant
	Usage      string   `json:"usage"`           // request_body, page_fill, assertion, env_var, header, base_url, constant_decl
	Confidence string   `json:"confidence"`      // high, medium, low
	Source     string   `json:"source"`          // inline_literal, const_declaration, env_reference, payload_field, helper_call
	SourceFile string   `json:"source_file,omitempty"`
	Resolved   bool     `json:"resolved"`             // Whether the value was fully resolved
	Expression string   `json:"expression,omitempty"` // Original expression if unresolved (e.g., "process.env.API_KEY")
	UsedIn     []string `json:"used_in,omitempty"`    // Test case names using this data
}

// TestDataSummary provides aggregate counts of detected test data.
type TestDataSummary struct {
	TotalItems     int `json:"total_items"`
	RuntimeConfig  int `json:"runtime_config"`
	TestInputs     int `json:"test_inputs"`
	UIInputs       int `json:"ui_inputs"`
	ExpectedValues int `json:"expected_values"`
	Constants      int `json:"constants"`
	Unresolved     int `json:"unresolved"`
	HighConfidence int `json:"high_confidence"`
	MedConfidence  int `json:"medium_confidence"`
	LowConfidence  int `json:"low_confidence"`
}

// TestDataDetectionResult is the aggregate result from test data detection across all suites.
type TestDataDetectionResult struct {
	Items   []DetectedTestData `json:"items"`
	Summary TestDataSummary    `json:"summary"`
}

// === Classified Variable Pipeline ===

// DerivedHeader represents an auto-generated header that depends on a secret variable.
// These are NOT exposed to the user as variables — they are resolved at runtime.
type DerivedHeader struct {
	Name      string `json:"name"`             // e.g. "Authorization"
	Value     string `json:"value"`            // e.g. "Bearer ${API_TOKEN}"
	Scheme    string `json:"scheme,omitempty"` // e.g. "Bearer", "Basic", "Token"
	DependsOn string `json:"depends_on"`       // e.g. "API_TOKEN"
}

// ClassifiedTestData represents a test-data value detected in request bodies / page.fill / assertions.
type ClassifiedTestData struct {
	Name    string   `json:"name"`
	Default string   `json:"default,omitempty"`
	UsedIn  []string `json:"used_in,omitempty"`
}

// SecretAlias detects when two secrets likely refer to the same credential.
type SecretAlias struct {
	Name    string `json:"name"`     // The alias variable name (e.g. "API_TOKEN")
	AliasOf string `json:"alias_of"` // The primary secret (e.g. "GITHUB_TOKEN")
	Reason  string `json:"reason"`   // Why they are aliases (e.g. "both used in Authorization header")
}

// FrameworkConstruct represents a Playwright/test-framework expression
// that is NOT user data but part of the framework API.
type FrameworkConstruct struct {
	Expression string `json:"expression"`
	Kind       string `json:"kind"`            // matcher, locator, assertion
	Context    string `json:"context"`         // value, selector, assertion
	Count      int    `json:"count,omitempty"` // Occurrence count (after dedup)
}

// ReplayabilityDetail provides per-test status for the replayability summary.
type ReplayabilityDetail struct {
	TestName  string `json:"test_name"`
	SuiteName string `json:"suite_name"`
	// Status is one of: replayable, skipped_advanced, needs_config, unsupported
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// ReplayabilityStatus is a high-level summary of how many tests can run as-is.
type ReplayabilityStatus struct {
	FullyReplayable int                   `json:"fully_replayable"`
	SkippedAdvanced int                   `json:"skipped_advanced"` // replayable but some advanced checks are skipped
	NeedsConfig     int                   `json:"needs_config"`
	Unsupported     int                   `json:"unsupported"` // formerly partial_import
	Total           int                   `json:"total"`
	Details         []ReplayabilityDetail `json:"details,omitempty"`
}

// ReplayabilitySuiteRef carries minimal suite info for replayability analysis.
type ReplayabilitySuiteRef struct {
	SuiteName string
	Tests     []ReplayabilityTestRef
}

// ReplayabilityTestRef carries minimal test info for replayability analysis.
type ReplayabilityTestRef struct {
	Name            string
	StepCount       int
	UsedVars        []string
	HasUnresolved   bool
	HasNetworkSteps bool // has network_route steps (skipped at runtime but test still runs)
	Classification  string
}

// AuthGuidance provides context-aware instructions for configuring a secret.
type AuthGuidance struct {
	VarName     string   `json:"var_name"`
	Purpose     string   `json:"purpose"`      // e.g. "GitHub API requires authentication to create issues."
	CreateURL   string   `json:"create_url"`   // e.g. "https://github.com/settings/tokens"
	CreateSteps string   `json:"create_steps"` // e.g. "GitHub → Settings → Developer settings → Personal access tokens"
	Scopes      []string `json:"scopes"`       // e.g. ["repo", "issues"]
}

// ClassifiedVariables is the output of the import variable classification pipeline.
// It cleanly separates secrets, runtime variables, test data, and derived headers.
type ClassifiedVariables struct {
	Secrets             []VariableDetection  `json:"secrets"`
	RuntimeVariables    []VariableDetection  `json:"runtime_variables"`
	TestData            []ClassifiedTestData `json:"test_data"`
	DerivedHeaders      []DerivedHeader      `json:"derived_headers"`
	DynamicPatterns     []DynamicPattern     `json:"dynamic_patterns,omitempty"`
	Unresolved          []UnresolvedExpr     `json:"unresolved,omitempty"`
	SecretAliases       []SecretAlias        `json:"secret_aliases,omitempty"`
	FrameworkConstructs []FrameworkConstruct `json:"framework_constructs,omitempty"`
	AuthGuidance        []AuthGuidance       `json:"auth_guidance,omitempty"`
}

// DynamicPattern represents a detected runtime data generation pattern
// (e.g., Date.now(), faker.internet.email(), uuid()) that should NOT be frozen at import time.
type DynamicPattern struct {
	Type         string `json:"type"`                    // timestamp, uuid, faker, random, nanoid
	Expression   string `json:"expression"`              // The original call expression
	Strategy     string `json:"strategy"`                // How to handle at runtime: "generate", "parameterize", "freeze"
	ExampleValue string `json:"example_value,omitempty"` // Runtime example: faker.person.firstName() → "Emily"
}

// UnresolvedExpr represents an expression the parser could not fully resolve.
type UnresolvedExpr struct {
	Expression   string `json:"expression"`
	Context      string `json:"context"`                 // "value", "object_reference", "spread_in_object"
	SourceFile   string `json:"source_file,omitempty"`   // File where the expression was found
	Severity     string `json:"severity,omitempty"`      // blocking, execution-risk, assertion-risk, low-impact
	SuggestedFix string `json:"suggested_fix,omitempty"` // Auto-fix suggestion
}

// ─── Agent Bridge Models ───────────────────────────────────────

// AgentSuggestionStatus is the lifecycle state of an agent suggestion.
type AgentSuggestionStatus string

const (
	AgentSuggestionPending     AgentSuggestionStatus = "pending"
	AgentSuggestionAccepted    AgentSuggestionStatus = "accepted"
	AgentSuggestionRejected    AgentSuggestionStatus = "rejected"
	AgentSuggestionAutoApplied AgentSuggestionStatus = "auto_applied"
)

// AgentSuggestion is the persistent record for every agent output.
// Stored in the agent_suggestions table.
type AgentSuggestion struct {
	ID         string                 `json:"id,omitempty"`
	ProjectID  string                 `json:"project_id"`
	TestCaseID string                 `json:"test_case_id,omitempty"`
	RunID      string                 `json:"run_id,omitempty"`
	StepIndex  int                    `json:"step_index"`
	Trigger    string                 `json:"trigger"`
	AgentType  string                 `json:"agent_type"`
	Confidence float64                `json:"confidence"`
	Status     AgentSuggestionStatus  `json:"status"`
	Payload    map[string]interface{} `json:"payload"` // full AgentBridgeResult as JSONB
	AcceptedBy string                 `json:"accepted_by,omitempty"`
	CreatedAt  *time.Time             `json:"created_at,omitempty"`
	ResolvedAt *time.Time             `json:"resolved_at,omitempty"`
}

// ProjectAgentConfig holds per-project Playwright agent settings.
// Stored as JSONB in the projects table under the agent_config column.
type ProjectAgentConfig struct {
	Enabled           bool    `json:"playwright_agents_enabled"`
	AutoHealThreshold float64 `json:"auto_heal_threshold"`
	ReviewThreshold   float64 `json:"review_threshold"`
	AgentEndpoint     string  `json:"agent_endpoint,omitempty"`
	AgentModel        string  `json:"agent_model,omitempty"`
}
