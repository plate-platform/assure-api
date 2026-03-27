package models

import "time"

// TestProject represents a test automation project
type TestProject struct {
	ID          string     `json:"id,omitempty"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	BaseURL     string     `json:"base_url"`
	Framework   string     `json:"framework,omitempty"` // playwright, cypress, selenium
	Language    string     `json:"language,omitempty"`  // typescript, javascript, python
	Status      string     `json:"status,omitempty"`    // active, archived
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	SuiteCount  int        `json:"suite_count"`
	PassedRuns  int        `json:"passed_runs"`
	FailedRuns  int        `json:"failed_runs"`
}

// TestSuite represents a collection of test cases within a project
type TestSuite struct {
	ID          string       `json:"id,omitempty"`
	ProjectID   string       `json:"project_id"`
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Status      string       `json:"status,omitempty"` // draft, active, archived
	CreatedAt   *time.Time   `json:"created_at,omitempty"`
	UpdatedAt   *time.Time   `json:"updated_at,omitempty"`
	Project     *TestProject `json:"project,omitempty"`
	TestCases   []TestCase   `json:"test_cases,omitempty"`
	TestCount   int          `json:"test_count"`
}

// TestCase represents an individual test case within a suite
type TestCase struct {
	ID                      string                 `json:"id,omitempty"`
	SuiteID                 string                 `json:"suite_id"`
	Name                    string                 `json:"name"`
	Description             string                 `json:"description,omitempty"`
	Status                  string                 `json:"status,omitempty"`   // draft, active, archived
	Priority                string                 `json:"priority,omitempty"` // low, medium, high, critical
	Tags                    []string               `json:"tags,omitempty"`
	TestType                string                 `json:"test_type,omitempty"`   // e2e, auth, crud, negative, critical, smoke
	SourceFile              string                 `json:"source_file,omitempty"` // Original source file path
	SourceLine              int                    `json:"source_line,omitempty"` // Line number in source file
	GeneratedCode           string                 `json:"generated_code,omitempty"`
	Steps                   []TestStep             `json:"steps,omitempty"`
	SelfHealingEnabled      bool                   `json:"self_healing_enabled"`
	VisualValidationEnabled bool                   `json:"visual_validation_enabled"`
	RobustClickEnabled      bool                   `json:"robust_click_enabled"`
	FeatureToggles          *FeatureToggleConfig   `json:"feature_toggles,omitempty"`
	AuthRequirements        map[string]interface{} `json:"auth_requirements,omitempty"` // Auth analysis from import
	ImportState             string                 `json:"import_state,omitempty"`      // fully_imported, partially_imported, assertion_only, source_linked_only
	CreatedAt               *time.Time             `json:"created_at,omitempty"`
	UpdatedAt               *time.Time             `json:"updated_at,omitempty"`
	Suite                   *TestSuite             `json:"suite,omitempty"`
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
	Value                string                 `json:"value,omitempty"`                 // Input value or expected value
	URL                  string                 `json:"url,omitempty"`                   // For navigate steps
	Timeout              int                    `json:"timeout,omitempty"`               // Timeout in ms
	Optional             bool                   `json:"optional,omitempty"`              // If true, step failure won't fail test
	Status               string                 `json:"status,omitempty"`                // pending, passed, failed, healed
	Error                string                 `json:"error,omitempty"`                 // Error message if failed
	Reasoning            string                 `json:"reasoning,omitempty"`             // AI reasoning for this step
	VisualValidation     *VisualValidation      `json:"visual_validation,omitempty"`     // Screenshot comparison config
	Healing              *HealingInfo           `json:"healing,omitempty"`               // Self-healing metadata
	HealingHistory       []HealingRecord        `json:"healing_history,omitempty"`       // Historical healing events
	FallbackSelectors    []string               `json:"fallback_selectors,omitempty"`    // Ordered fallback selectors from healing
	AlternativeSelectors []string               `json:"alternative_selectors,omitempty"` // Backup selectors
	SelectorCandidates   []SelectorCandidate    `json:"selector_candidates,omitempty"`   // Robust selector options
	FeatureToggles       *FeatureToggleConfig   `json:"feature_toggles,omitempty"`       // Feature toggle configuration
	ClickResults         []ClickResult          `json:"click_results,omitempty"`         // Results from robust click attempts
	Coordinate           []int                  `json:"coordinate,omitempty"`            // [x, y] for coordinate-based actions
	Metadata             map[string]interface{} `json:"metadata,omitempty"`
	Screenshot           []byte                 `json:"-"` // Post-action screenshot (not serialized to JSON)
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
	OriginalSelector string             `json:"original_selector,omitempty"`
	HealedSelector   string             `json:"healed_selector,omitempty"`
	HealedAt         string             `json:"healed_at,omitempty"`
	Confidence       float64            `json:"confidence,omitempty"`
	Reason           string             `json:"reason,omitempty"`
	Alternatives     []string           `json:"alternatives,omitempty"`
	Strategy         string             `json:"strategy,omitempty"` // candidate, ai, robust_click
	Candidates       []HealingCandidate `json:"candidates,omitempty"`
}

// HealingCandidate represents a single candidate selector with scoring breakdown
type HealingCandidate struct {
	Selector     string             `json:"selector"`
	SelectorType string             `json:"selector_type"` // testid, role, text, css, xpath, label, placeholder
	Score        float64            `json:"score"`         // 0-100 composite score
	Breakdown    map[string]float64 `json:"breakdown"`     // e.g. {"testid_match": 40, "text_match": 30}
	Tried        bool               `json:"tried"`         // whether execution was attempted
	Success      bool               `json:"success"`       // whether execution succeeded
}

// HealingRecord stores a single healing event for history tracking
type HealingRecord struct {
	FromSelector string  `json:"from"`
	ToSelector   string  `json:"to"`
	Confidence   float64 `json:"confidence"`
	Strategy     string  `json:"strategy"` // candidate, ai
	Timestamp    string  `json:"timestamp"`
	RunID        string  `json:"run_id,omitempty"`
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
	Coordinate       []int  `json:"coordinate,omitempty"` // [x, y] for coordinate-based actions
	Success          bool   `json:"success"`
	Error            string `json:"error,omitempty"`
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
	Status    string `json:"status"` // replayable, needs_config, partial
	Reason    string `json:"reason,omitempty"`
}

// ReplayabilityStatus is a high-level summary of how many tests can run as-is.
type ReplayabilityStatus struct {
	FullyReplayable int                   `json:"fully_replayable"`
	NeedsConfig     int                   `json:"needs_config"`
	PartialImport   int                   `json:"partial_import"`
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
	Name          string
	StepCount     int
	UsedVars      []string
	HasUnresolved bool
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
	Expression   string   `json:"expression"`
	Context      string   `json:"context"`                 // "value", "object_reference", "spread_in_object"
	SourceFile   string   `json:"source_file,omitempty"`   // Primary file where the expression was found
	SourceFiles  []string `json:"source_files,omitempty"`  // All files where the expression was found
	Severity     string   `json:"severity,omitempty"`      // blocking, execution-risk, assertion-risk, low-impact
	SuggestedFix string   `json:"suggested_fix,omitempty"` // Auto-fix suggestion
	Count        int      `json:"count,omitempty"`         // Number of occurrences (after dedup)
}
