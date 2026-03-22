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
	Value                string                 `json:"value,omitempty"`                 // Input value or expected value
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
