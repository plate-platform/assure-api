package services

import (
	"fmt"
	"os"

	"github.com/plate-platform/assure-api/config"
	"github.com/plate-platform/assure-api/internal/aichatclient"
	"github.com/plate-platform/assure-api/internal/costreporter"
	"github.com/plate-platform/assure-api/internal/database"
	"github.com/plate-platform/assure-api/drivers"
)

// Manager holds all service instances. Drivers is the Plan 03 Phase 2b
// composition point — call sites should prefer it over the concrete service
// fields once they've been migrated to the BrowserDriver / AIProvider
// interfaces.
//
// DB is the drivers.Storage seam (Plan 03 Phase 2c): either the plain-Postgres
// backend or the legacy Supabase client, chosen at startup from config.
type Manager struct {
	Config      *config.Config
	DB          drivers.Storage
	AI          *AIService
	Browserbase *BrowserbaseService
	APIRunner   *APIRunnerService
	Recorder    *RecorderService
	Exporter    *ExporterService
	RobustClick *RobustClickService
	TestRunner  *TestRunnerService
	Drivers     *drivers.Registry
	// ScenarioRunner is the Plan 03 Carry-over 1 replacement for
	// BrowserbaseService.ExecuteTestScenario. Live handlers route through it
	// when cfg.Execution.UseRegistryRunner=true AND the scenario only uses
	// driver-supported step types — otherwise they fall back to the legacy
	// engine.
	ScenarioRunner *drivers.ScenarioRunner
	// CostReporter posts AI usage events to cost-api (plan §5/§6). Optional —
	// nil when COST_API_S2S_TOKEN isn't set. Attached via SetCostReporter so
	// the constructor signature stays backward-compatible.
	CostReporter *costreporter.Reporter
	// AIChatGateway is the Phase 7 client (plan §8.3). When set AND
	// cfg.Execution.UseAIChatGateway=true, callAIWithUsage routes through
	// it instead of hitting providers directly. Constructed by NewManager
	// from AI_CHAT_API_URL + AI_CHAT_API_S2S_TOKEN env vars.
	AIChatGateway *aichatclient.Client
	// AgentQA runs QA test cases against AI agents (Agent QA Increment 1).
	// Requires the Postgres storage backend; AgentQA.Enabled() is false on
	// Supabase or when DB is nil, and the API layer returns 503.
	AgentQA *AgentQAService
}

// SetCostReporter attaches the reporter to Manager and propagates it into
// services that emit AI cost events (currently AIService).
func (m *Manager) SetCostReporter(cr *costreporter.Reporter) {
	m.CostReporter = cr
	if m.AI != nil {
		m.AI.SetCostReporter(cr)
	}
}

// initAIChatGateway constructs the Phase 7 client from env vars and wires
// it into AIService. Safe to call when AI is nil (no-op). Safe to call when
// the env vars are unset — the client stays nil and Enabled() returns false
// so callAIWithUsage falls back to direct provider calls.
func (m *Manager) initAIChatGateway() {
	url := os.Getenv("AI_CHAT_API_URL")
	token := os.Getenv("AI_CHAT_API_S2S_TOKEN")
	if token == "" {
		return
	}
	m.AIChatGateway = aichatclient.NewClient(url, token)
	if m.AI != nil {
		m.AI.SetAIChatGatewayClient(m.AIChatGateway)
	}
}

// NewManager creates a new service manager with all services initialized
func NewManager(cfg *config.Config) *Manager {
	m := &Manager{
		Config: cfg,
	}

	// Initialize the storage backend — Plan 03 Phase 2c.
	//
	// A configured PostgresDSN selects the OSS plain-Postgres backend and takes
	// precedence: the embedded migrations are applied first so an empty
	// database is brought up to schema on boot. Otherwise fall back to the
	// legacy Supabase client. On failure DB is left nil — the API layer already
	// guards against a nil store.
	switch {
	case cfg.Database.PostgresDSN != "":
		if err := drivers.RunMigrations(cfg.Database.PostgresDSN); err != nil {
			fmt.Printf("ERROR: postgres migrations failed: %v\n", err)
		} else if pg, err := drivers.NewPostgresStorage(cfg.Database.PostgresDSN); err != nil {
			fmt.Printf("ERROR: postgres storage init failed: %v\n", err)
		} else {
			m.DB = pg
			fmt.Println("Storage backend: plain Postgres (OSS)")
		}
	case cfg.Database.SupabaseURL != "" && cfg.Database.SupabaseKey != "":
		m.DB = database.NewSupabaseClient(cfg.Database.SupabaseURL, cfg.Database.SupabaseKey)
		fmt.Println("Storage backend: Supabase")
	}

	// Initialize AI service if configured
	if cfg.AI.OpenAI.APIKey != "" || cfg.AI.Anthropic.APIKey != "" || cfg.AI.Gemini.APIKey != "" {
		m.AI = NewAIService(cfg)
	}

	// Initialize Browserbase service if configured
	if cfg.Browserbase.APIKey != "" {
		// Wrap the legacy *AIService in an adapter so BrowserbaseService can
		// dispatch through drivers.AIProvider — Plan 03 final phase.
		var aiProvider drivers.AIProvider
		if m.AI != nil {
			aiProvider = NewOpenAIProvider(m.AI) // any vendor wrapper works; they all delegate to the same *AIService
		}
		m.Browserbase = NewBrowserbaseService(cfg, m.DB, aiProvider)
	}

	// Initialize Recorder service
	if m.Browserbase != nil && m.AI != nil {
		m.Recorder = NewRecorderService(m.Browserbase, m.AI, m.DB)
	}

	// Initialize API runner service with configurable inter-step delay.
	m.APIRunner = NewAPIRunnerService(cfg.Execution.InterRequestDelayMs)

	// Wire API runner into Browserbase for hybrid test execution (API + UI steps).
	if m.Browserbase != nil {
		m.Browserbase.apiRunner = m.APIRunner
	}

	// Wire up Playwright CLI runner so tests with framework-runtime steps
	// (complex assertions, helper calls) delegate to npx playwright test.
	if m.Browserbase != nil {
		m.Browserbase.SetPlaywrightCLIRunner(NewPlaywrightCLIRunner())
	}

	// Initialize Exporter service
	m.Exporter = NewExporterService()

	// Initialize Robust Click service
	m.RobustClick = NewRobustClickService()

	// Construct the TestRunner so failure-handler registration (Plan 03 Phase
	// 2d) has a target. The live execution path still flows through
	// BrowserbaseService.ExecuteTestScenario today; this is a forward-compat
	// seam for the registry-based runner.
	m.TestRunner = NewTestRunnerService(m.DB, m.Browserbase, m.APIRunner)

	// Build the driver registry — Plan 03 Phase 2b.
	//
	// Local browser is always available. Cloud (Browserbase) is registered only
	// when the service is configured. AI providers are registered per
	// configured API key so the registry accurately reflects what's available
	// at runtime; `/api/v1/features` reads from this set.
	m.Drivers = drivers.NewRegistry()
	m.Drivers.RegisterBrowser(drivers.NewLocalBrowserDriver(cfg.Browserbase.UseLocal || cfg.Browserbase.APIKey == ""))
	if m.Browserbase != nil {
		m.Drivers.RegisterBrowser(NewBrowserbaseDriver(m.Browserbase))
		// Prefer cloud when available — matches the existing default in
		// BrowserbaseService.CreateSessionWithType.
		_ = m.Drivers.SetDefaultBrowser("browserbase")
	}
	if m.AI != nil {
		if cfg.AI.OpenAI.APIKey != "" {
			m.Drivers.RegisterAI(NewOpenAIProvider(m.AI))
		}
		if cfg.AI.Anthropic.APIKey != "" {
			m.Drivers.RegisterAI(NewAnthropicProvider(m.AI))
		}
		if cfg.AI.Gemini.APIKey != "" {
			m.Drivers.RegisterAI(NewGeminiProvider(m.AI))
		}
		// Honour the configured primary provider when callers pass an empty
		// name to Registry.AI(""). Ignore the error — the provider may not be
		// among the keys we just registered.
		if cfg.AI.Provider != "" {
			_ = m.Drivers.SetDefaultAI(cfg.AI.Provider)
		}
	}

	// Late-bind the registry into the TestRunner so it can resolve a
	// BrowserDriver instead of holding *BrowserbaseService directly.
	if m.TestRunner != nil {
		m.TestRunner.SetRegistry(m.Drivers)
	}

	// Construct the registry-driven scenario runner — Plan 03 Carry-over 1.
	// It is always built; callers consult CanRunScenario + the config flag
	// before routing through it.
	m.ScenarioRunner = drivers.NewScenarioRunner(m.Drivers, m.TestRunner, cfg.Execution.InterRequestDelayMs)

	// Phase 7 — construct the ai-chat-api gateway client. No-op if the env
	// vars aren't set; callAIWithUsage falls back to direct provider calls.
	m.initAIChatGateway()

	// Agent QA runner — enabled only when DB supports AgentQAStorage
	// (Postgres). AI may be nil: deterministic evals still run; model-graded
	// evals report an error result. The driver registry powers browser_ui
	// environments (Increment 3a).
	if m.DB != nil {
		m.AgentQA = NewAgentQAService(m.DB, m.AI)
		m.AgentQA.SetDrivers(m.Drivers)
	}

	return m
}
