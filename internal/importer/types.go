package importer

import (
	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
)

// ImportConfig holds configuration for the import pipeline.
type ImportConfig struct {
	RepoDir         string
	Owner           string
	RepoName        string
	RepoURL         string
	BaseURLOverride string // User-provided base URL override
	ProjectName     string // Custom project name (defaults to repo name)
	AIAPIKey        string // OpenAI API key for AI helper expansion (optional)
	AIModel         string // Model to use (defaults to gpt-4o)
	// FrameworkHint bypasses automatic detection and forces a specific adapter.
	// Valid values: "playwright", "selenium". Leave empty for auto-detection.
	FrameworkHint string
}

// ─── Stage 1: Repo Scanner ─────────────────────────────────────

// FileCategory distinguishes the role of a discovered file.
type FileCategory string

const (
	CategorySpec    FileCategory = "spec"
	CategoryFixture FileCategory = "fixture"
	CategoryHelper  FileCategory = "helper"
	CategoryConfig  FileCategory = "config"
	CategoryData    FileCategory = "data"
)

// DiscoveredFile represents a single file found during repository scanning.
type DiscoveredFile struct {
	Path     string       // absolute path
	RelPath  string       // relative to repo root
	Content  string       // loaded file content
	Category FileCategory // spec, fixture, helper, config, data
}

// FileIndex is the output of the Repo Scanner stage.
// It contains all discovered files categorised by role.
type FileIndex struct {
	SpecFiles    []DiscoveredFile
	FixtureFiles []DiscoveredFile
	HelperFiles  []DiscoveredFile
	ConfigFiles  []DiscoveredFile
	DataFiles    []DiscoveredFile

	// Discovered configuration from playwright.config / package.json
	Framework       string
	Language        string
	AdapterVersion  string // e.g. "playwright@1.0"; set by adapter.Scan()
	BaseURL         string
	TestDir         string
	TestIdAttribute string
	ConfigFound     bool
	ConfigEnvVars   []string
}

// AllFiles returns every discovered file across all categories.
func (fi *FileIndex) AllFiles() []DiscoveredFile {
	var all []DiscoveredFile
	all = append(all, fi.SpecFiles...)
	all = append(all, fi.FixtureFiles...)
	all = append(all, fi.HelperFiles...)
	all = append(all, fi.ConfigFiles...)
	all = append(all, fi.DataFiles...)
	return all
}

// ─── Stage 2: Dependency Resolver ──────────────────────────────

// DependencyGraph maps each spec file to its transitive dependencies.
type DependencyGraph struct {
	// Edges maps a file's relative path to the relative paths it imports.
	Edges map[string][]string
	// ResolvedFiles are helper/fixture/data files discovered through imports
	// that were NOT already in the FileIndex.
	ResolvedFiles map[string]*DiscoveredFile
}

// ─── Stage 3: AST Cache ────────────────────────────────────────

// ASTCache holds the parsed AST for every file processed by the AST parser.
type ASTCache struct {
	Files    map[string]*parser.ASTParseResult // relPath → parsed AST
	Warnings []string                          // non-fatal parse warnings
	// ClassFields is a cross-file map from ClassName → fieldName → {selector, selectorType}.
	// Used to resolve POM-style selectors like homePage.addToCart during workflow building.
	ClassFields map[string]map[string]parser.ASTClassField
}

// ─── Stage 3b: Standalone Helper Map ──────────────────────────

// StandaloneHelperMap maps top-level function names to their extracted steps.
// Used by Stage 4c to resolve helper_call steps for standalone functions
// (e.g. createDefaultTodos(page)) defined in imported helper files rather
// than as POM class methods.
type StandaloneHelperMap struct {
	// Functions maps funcName → steps extracted from the function body.
	Functions map[string][]parser.ASTStep
	// Params maps funcName → ordered parameter names (for arg substitution).
	Params map[string][]string
	// FoundFunctions tracks every function name whose declaration was located
	// in the scanned files, including those that produced zero extractable steps.
	// Used to distinguish "definition not found" (→ unresolved_helper) from
	// "definition found but not translatable" (→ framework_runtime_required).
	FoundFunctions map[string]bool
}

// ─── Stage 4b: Fixture Map ─────────────────────────────────────

// FixtureMap maps fixture parameter names to their class definitions.
// Built from test.extend({}) blocks and import resolution.
type FixtureMap struct {
	// FixtureToClass maps fixture name → class name (e.g. "loginPage" → "LoginPage")
	FixtureToClass map[string]string
	// ClassMethods maps className.methodName → resolved steps
	ClassMethods map[string][]parser.ASTStep
}

// ─── Stage 4: Semantic Model ───────────────────────────────────

// SemanticNodeType categorises a test step by semantic meaning,
// independent of any specific test framework.
type SemanticNodeType string

const (
	NodeAPICall          SemanticNodeType = "API_CALL"
	NodeUIAction         SemanticNodeType = "UI_ACTION"
	NodeAssertion        SemanticNodeType = "ASSERTION"
	NodeNavigation       SemanticNodeType = "NAVIGATION"
	NodeDataSetup        SemanticNodeType = "DATA_SETUP"
	NodeDataExtraction   SemanticNodeType = "DATA_EXTRACTION" // e.g. response.json(), extract body
	NodeWait             SemanticNodeType = "WAIT"
	NodeScreenshot       SemanticNodeType = "SCREENSHOT"
	NodeHelperCall       SemanticNodeType = "HELPER_CALL"
	NodeAIExpanded       SemanticNodeType = "AI_EXPANDED"       // step generated by AI helper expansion
	NodeNetworkRoute     SemanticNodeType = "NETWORK_ROUTE"     // page.route(), route.fulfill(), context.route(), etc.
	NodeFrameworkRuntime SemanticNodeType = "FRAMEWORK_RUNTIME" // requires full framework runtime adapter (e.g. multi-context, complex evaluate)
)

// TestClassification categorizes the overall nature of a test.
type TestClassification string

const (
	ClassificationUIFlow               TestClassification = "ui_flow"
	ClassificationAPITest              TestClassification = "api_test"
	ClassificationNetworkRouting       TestClassification = "network_routing"
	ClassificationFrameworkBehavior    TestClassification = "framework_behavior"
	ClassificationHybrid               TestClassification = "hybrid"
	ClassificationCompatibilityRuntime TestClassification = "compatibility_runtime" // uses patterns requiring the framework compatibility runtime
)

// StepProvenance records exactly where a step came from so users
// can trace every generated action back to the original source code.
type StepProvenance struct {
	SourceFile     string   `json:"source_file"`           // file where step was extracted
	ClassName      string   `json:"class_name,omitempty"`  // POM class if applicable
	MethodName     string   `json:"method_name,omitempty"` // method containing the step
	LineStart      int      `json:"line_start,omitempty"`  // source line range start
	LineEnd        int      `json:"line_end,omitempty"`    // source line range end
	ExtractionPath []string `json:"extraction_path"`       // e.g. ["spec","fixture","POM","login"]
	Stage          string   `json:"stage"`                 // pipeline stage that produced this step
}

// StepConfidence provides per-step confidence with a reason.
type StepConfidence struct {
	Score  int    `json:"score"`  // 0-100
	Reason string `json:"reason"` // human-readable explanation
}

// SemanticStep is a single framework-agnostic operation in a test.
type SemanticStep struct {
	NodeType          SemanticNodeType
	Action            string // specific action (fill, click, get, post …)
	Selector          string
	SelectorType      string
	Value             string
	URL               string
	Method            string // HTTP method (GET, POST …)
	Headers           map[string]string
	Body              interface{}
	Target            string
	Description       string
	ResultVar         string                 // variable holding the response
	MatcherExpression string                 // original Playwright expression for assertions
	Negated           bool                   // true for .not assertions
	SubjectLabel      string                 // human-readable label for assertion subject
	AIExpanded        bool                   // true if this step was generated by AI helper expansion
	AISource          string                 // helper call that was expanded (e.g. "loginPage.login()")
	AIConfidence      int                    // 0-100 confidence from AI expansion
	Provenance        StepProvenance         // origin tracking
	Confidence        StepConfidence         // per-step confidence
	Metadata          map[string]interface{} // extra metadata from AST (route info, etc.)
}

// HelperCallStep is recorded when a test calls a helper/page-object method.
type HelperCallStep struct {
	ObjectName string // e.g. "loginPage"
	MethodName string // e.g. "login"
	Args       string // serialised argument values
}

// UnresolvedHelper tracks a helper call that couldn't be inlined.
type UnresolvedHelper struct {
	ObjectName string
	MethodName string
	Reason     string // "class_not_found", "method_not_found", "no_steps"
}

// SemanticTestDataDriven carries test.each metadata when a test was imported
// from a parameterized test.each() call. Steps reflect only the first data row.
type SemanticTestDataDriven struct {
	RowCount int               // total number of data rows in test.each
	FirstRow interface{}       // first row value used for step substitution
	Injected map[string]string // param name → first-row value that was substituted
}

// SemanticTest groups the semantic steps for one test case.
type SemanticTest struct {
	Name       string
	SourceFile string
	SourceLine int
	Steps      []SemanticStep
	// DataDriven is non-nil when imported from test.each(). Steps use first-row values only.
	DataDriven *SemanticTestDataDriven
}

// SemanticSuite groups tests with shared before/after hooks.
type SemanticSuite struct {
	Name       string
	SourceFile string
	BaseURL    string
	BeforeEach []SemanticStep
	AfterEach  []SemanticStep
	Tests      []SemanticTest
}

// SemanticConfig holds framework configuration extracted by the semantic analyser.
type SemanticConfig struct {
	BaseURL          string
	ExtraHTTPHeaders map[string]string
	StorageState     string
	TestIdAttribute  string
}

// EnvReference records a process.env.* reference found in the code.
type EnvReference struct {
	Name       string
	Expression string
	SourceFile string
}

// TemplateVarRef records a ${VAR} template reference found in the code.
type TemplateVarRef struct {
	Name       string
	Expression string
	SourceFile string
}

// SemanticModel is the complete output of the Semantic Analyser stage.
type SemanticModel struct {
	Suites           []SemanticSuite
	GlobalBeforeEach []SemanticStep
	GlobalAfterEach  []SemanticStep
	Config           SemanticConfig
	EnvRefs          []EnvReference
	TemplateVars     []TemplateVarRef
	DynamicPatterns  []models.DynamicPattern
	UnresolvedExprs  []models.UnresolvedExpr
}

// ─── Replayability States ──────────────────────────────────────

// ImportState represents how ready an imported test is for execution.
type ImportState string

const (
	StateFullyImported    ImportState = "fully_imported"      // all steps resolved, no deps missing
	StateNeedsConfig      ImportState = "needs_configuration" // steps ok but env vars/secrets missing
	StatePartialImport    ImportState = "partially_imported"  // some helpers unresolved
	StateSourceLinkedOnly ImportState = "source_linked_only"  // test identified but 0 extractable steps
	StateRepoRuntime      ImportState = "repo_runtime"        // runnable via Playwright CLI fallback; native translation incomplete
)

// EmptyTestReason explains why a test produced zero steps.
type EmptyTestReason string

const (
	EmptyNoSteps      EmptyTestReason = "no_extractable_steps"  // AST found no Playwright actions
	EmptyAllHelpers   EmptyTestReason = "all_steps_are_helpers" // every step was an unresolved helper
	EmptyParseFailure EmptyTestReason = "parse_failure"         // AST parser could not parse the file
	EmptyDynamicOnly  EmptyTestReason = "dynamic_only"          // test uses only dynamic/generated code
	EmptyConditional  EmptyTestReason = "conditional_flow"      // steps are behind conditionals we can't resolve
)

// UnresolvedDependency captures anything the import couldn't resolve.
type UnresolvedDependency struct {
	Kind       string `json:"kind"`        // "helper", "fixture", "env_var", "import", "data_file"
	Name       string `json:"name"`        // e.g. "loginPage.login()", "API_TOKEN"
	SourceFile string `json:"source_file"` // where the dependency was referenced
	Reason     string `json:"reason"`      // human-readable explanation
}

// ImportValidation captures pre-run validation results.
type ImportValidation struct {
	MissingSecrets  []string `json:"missing_secrets,omitempty"`
	MissingEnvVars  []string `json:"missing_env_vars,omitempty"`
	MissingFixtures []string `json:"missing_fixtures,omitempty"`
	AuthRequired    bool     `json:"auth_required"`
	StorageState    string   `json:"storage_state,omitempty"`
	IsRunnable      bool     `json:"is_runnable"`
	BlockingReasons []string `json:"blocking_reasons,omitempty"`
}

// ─── Stage 5: Workflows ────────────────────────────────────────

// Workflow is a fully resolved test suite ready for execution.
type Workflow struct {
	SuiteName  string
	SourceFile string
	BaseURL    string
	Tests      []TestWorkflow
}

// TestWorkflow is a single test with merged hooks and concrete steps.
type TestWorkflow struct {
	Name                string
	SourceFile          string
	SourceLine          int
	RepoDir             string // absolute path to the Playwright project root (for CLI fallback)
	Framework           string // framework that produced this workflow (e.g. "playwright")
	AdapterVersion      string // adapter version stamp (e.g. "playwright@1.0")
	TestType            string // e2e, api, component
	Tags                []string
	Priority            string
	Steps               []models.TestStep
	UnresolvedHelpers   []UnresolvedHelper     // helpers that couldn't be inlined
	Confidence          int                    // 0-100, import confidence score
	ImportState         ImportState            // replayability state
	EmptyReason         EmptyTestReason        // why test has 0 useful steps (if applicable)
	UnresolvedDeps      []UnresolvedDependency // all unresolved dependencies
	Classification      TestClassification     // ui_flow, api_test, network_routing, etc.
	UnsupportedPatterns []string               // detected but non-executable patterns
	RouteDetails        []RouteDetail          // structured metadata per route step
	// DataDriven is non-nil when the test was imported from a test.each() call.
	// Steps were extracted using the first data row only; run-time expansion is not yet supported.
	DataDriven *SemanticTestDataDriven
}

// RouteDetail describes a single network route interception found in the test.
type RouteDetail struct {
	URLPattern string   `json:"url_pattern"`           // resolved URL or glob pattern
	Alias      string   `json:"alias,omitempty"`       // human-readable route alias
	Variable   string   `json:"variable,omitempty"`    // original variable name if unresolved
	Behavior   string   `json:"behavior,omitempty"`    // fulfill, abort, fetch_and_continue, continue
	HTTPMethod string   `json:"http_method,omitempty"` // GET, POST, etc. if known
	Actions    []string `json:"actions,omitempty"`     // handler actions: ["fetch","continue"]
	IsResolved bool     `json:"is_resolved"`           // whether URL was fully resolved
	Confidence string   `json:"confidence"`            // high, medium, low
	SourceFile string   `json:"source_file,omitempty"` // file where route was defined
}

// ─── Stage 7: Execution Plan ───────────────────────────────────

// ExecutionType categorises how a test should be run.
type ExecutionType string

const (
	ExecUI     ExecutionType = "ui"
	ExecAPI    ExecutionType = "api"
	ExecHybrid ExecutionType = "hybrid"
)

// TestExecRef links a test to its execution configuration.
type TestExecRef struct {
	SuiteName string
	TestName  string
	ExecType  ExecutionType
	Runner    string // "browser", "http_client", "hybrid"
}

// ExecutionPlan splits tests by execution type so the correct runner is used.
type ExecutionPlan struct {
	UITests     []TestExecRef
	APITests    []TestExecRef
	HybridTests []TestExecRef
}

// ─── Stage 8: Import Result ────────────────────────────────────

// ImportStats holds aggregate counts for the import.
type ImportStats struct {
	Files       int
	Suites      int
	TestCases   int
	Steps       int
	APITests    int
	UITests     int
	HybridTests int
}

// ConfidenceFactor is a single factor contributing to a confidence score.
type ConfidenceFactor struct {
	Label  string `json:"label"`  // human-readable description
	Status string `json:"status"` // "pass", "warn", "fail"
	Impact int    `json:"impact"` // points added or deducted
}

// ConfidenceExplanation breaks down a confidence score into factors.
type ConfidenceExplanation struct {
	Score   int                `json:"score"`   // final 0-100
	Level   string             `json:"level"`   // "high", "medium", "low"
	Factors []ConfidenceFactor `json:"factors"` // ordered list of contributing factors
}

// SuiteDetail provides per-suite summary information.
type SuiteDetail struct {
	Name        string       `json:"name"`
	SourceFile  string       `json:"source_file"`
	TestCount   int          `json:"test_count"`
	StepCount   int          `json:"step_count"`
	SuiteHealth SuiteHealth  `json:"suite_health,omitempty"`
	Tests       []TestDetail `json:"tests"`
}

// SuiteHealth describes suite-level import health for UI badges.
type SuiteHealth string

const (
	SuiteHealthFullyImported SuiteHealth = "fully_imported"
	SuiteHealthPartial       SuiteHealth = "partial"
	SuiteHealthNeedsReview   SuiteHealth = "needs_review"
)

// TestDetail provides per-test summary information.
type TestDetail struct {
	Name                  string                  `json:"name"`
	TestType              string                  `json:"test_type"`
	Tags                  []string                `json:"tags"`
	StepCount             int                     `json:"step_count"`
	SourceFile            string                  `json:"source_file"`
	SourceLine            int                     `json:"source_line"`
	Priority              string                  `json:"priority"`
	Confidence            int                     `json:"confidence,omitempty"`
	UnresolvedHelpers     []string                `json:"unresolved_helpers,omitempty"`
	ImportStatus          string                  `json:"import_status,omitempty"`
	ImportState           ImportState             `json:"import_state"`
	EmptyReason           EmptyTestReason         `json:"empty_reason,omitempty"`
	UnresolvedDeps        []UnresolvedDependency  `json:"unresolved_deps,omitempty"`
	ConfidenceExplanation *ConfidenceExplanation  `json:"confidence_explanation,omitempty"`
	Classification        TestClassification      `json:"classification,omitempty"`
	UnsupportedPatterns   []string                `json:"unsupported_patterns,omitempty"`
	RouteDetails          []RouteDetail           `json:"route_details,omitempty"`
	// DataDriven is non-nil when imported from test.each(). Steps use first-row values only.
	DataDriven            *SemanticTestDataDriven `json:"data_driven,omitempty"`
}

// UnresolvedReasonCode is a stable, machine-readable code explaining why a step
// could not be fully resolved. Used in CI contract checks and metrics dashboards.
// The import_note field carries the human-readable version; reason_code is the
// stable key that contracts and CI check.
type UnresolvedReasonCode string

const (
	ReasonPOMSelectorUnresolved    UnresolvedReasonCode = "unresolved_pom_selector"
	ReasonHelperNotInlined         UnresolvedReasonCode = "helper_not_inlined"
	ReasonFixtureMissing           UnresolvedReasonCode = "fixture_missing"
	ReasonEnvVarMissing            UnresolvedReasonCode = "env_var_missing"
	ReasonFrameworkRuntimeRequired UnresolvedReasonCode = "framework_runtime_required"
	ReasonEvaluateComplex          UnresolvedReasonCode = "evaluate_complex"
	ReasonUnknown                  UnresolvedReasonCode = "unknown"
)

// ImportResult is the final output of the entire import pipeline.
// The API handler maps this to HTTP response and database records.
type ImportResult struct {
	// Framework provenance
	Framework          string `json:"framework,omitempty"`
	AdapterVersion     string `json:"adapter_version,omitempty"`
	FallbackRuntimeCmd string `json:"fallback_runtime_cmd,omitempty"` // e.g. "mvn test", "npx playwright test"

	// Discovered metadata
	FileIndex       *FileIndex
	DependencyGraph *DependencyGraph

	// Concrete workflows (suites → tests → steps)
	Workflows []Workflow

	// Variable and data classification
	ClassifiedData   *models.ClassifiedVariables
	DetectedTestData *models.TestDataDetectionResult

	// Execution model
	ExecutionPlan *ExecutionPlan

	// Aggregate counts
	Stats      ImportStats
	TagSummary map[string]int

	// Per-suite detail for the UI
	SuiteDetails []SuiteDetail

	// Pre-run validation
	Validation *ImportValidation `json:"validation,omitempty"`

	// Project-level confidence (0-100)
	ProjectConfidence int         `json:"project_confidence"`
	ProjectState      ImportState `json:"project_state"`

	// Pipeline observability
	Trace *PipelineTrace `json:"trace,omitempty"`

	// Auth flow detection
	AuthFlows *AuthFlowResult `json:"auth_flows,omitempty"`

	// Run readiness summary
	RunReadiness *RunReadiness `json:"run_readiness,omitempty"`

	// User-facing import report metadata
	OverallStatus       string                `json:"overall_status,omitempty"`
	DetectedBaseURL     string                `json:"detected_base_url,omitempty"`
	BaseURLAutoDetected bool                  `json:"base_url_auto_detected,omitempty"`
	PartialDetails      *PartialImportDetails `json:"partial_import_details,omitempty"`

	// Agent Bridge output — suggestions generated during import (Stage 4e).
	// These are NOT applied automatically; the user reviews each one.
	AgentSuggestions []models.AgentSuggestion `json:"agent_suggestions,omitempty"`

	// Non-fatal issues
	Warnings []string
	Errors   []string
}

// RunReadiness summarizes how many tests are ready to execute.
type RunReadiness struct {
	PercentReady          int    `json:"percent_ready"`           // native-only coverage %
	PercentRunnable       int    `json:"percent_runnable"`        // native + framework-runtime coverage %
	TestsReady            int    `json:"tests_ready"`             // fully translated, native step replay
	TestsFrameworkRuntime int    `json:"tests_framework_runtime"` // runnable via Playwright CLI
	TestsNeedConfig       int    `json:"tests_need_config"`
	TestsPartial          int    `json:"tests_partial"`
	TestsRequireReview    int    `json:"tests_require_review"`
	Total                 int    `json:"total"`
	ReplayabilityLabel    string `json:"replayability_label,omitempty"`
}

// PartialImportDetails summarizes unresolved items that prevent
// full replayability and should be reviewed by the user.
type PartialImportDetails struct {
	UnresolvedHelpers        []string `json:"unresolved_helpers,omitempty"`
	MissingFixtures          []string `json:"missing_fixtures,omitempty"`
	MissingEnvVars           []string `json:"missing_env_vars,omitempty"`
	RetryWrappers            []string `json:"retry_wrappers,omitempty"`
	UnsupportedPatterns      []string `json:"unsupported_patterns,omitempty"`
	FrameworkRuntimePatterns []string `json:"framework_runtime_patterns,omitempty"` // runnable via Playwright CLI
	AuthSetupDependencies    []string `json:"auth_setup_dependencies,omitempty"`
	UnresolvedAssertions     []string `json:"unresolved_assertions,omitempty"`
}
