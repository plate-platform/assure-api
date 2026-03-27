package services

import (
	"github.com/plate-platform/assure-api/internal/config"
	"github.com/plate-platform/assure-api/internal/database"
)

// Manager holds all service instances
type Manager struct {
	Config      *config.Config
	DB          *database.SupabaseClient
	AI          *AIService
	Browserbase *BrowserbaseService
	APIRunner   *APIRunnerService
	Recorder    *RecorderService
	Exporter    *ExporterService
	RobustClick *RobustClickService
}

// NewManager creates a new service manager with all services initialized
func NewManager(cfg *config.Config) *Manager {
	m := &Manager{
		Config: cfg,
	}

	// Initialize database client if configured
	if cfg.Database.SupabaseURL != "" && cfg.Database.SupabaseKey != "" {
		m.DB = database.NewSupabaseClient(cfg.Database.SupabaseURL, cfg.Database.SupabaseKey)
	}

	// Initialize AI service if configured
	if cfg.AI.OpenAI.APIKey != "" || cfg.AI.Anthropic.APIKey != "" || cfg.AI.Gemini.APIKey != "" {
		m.AI = NewAIService(cfg)
	}

	// Initialize Browserbase service if configured
	if cfg.Browserbase.APIKey != "" {
		m.Browserbase = NewBrowserbaseService(cfg, m.DB, m.AI)
	}

	// Initialize Recorder service
	if m.Browserbase != nil && m.AI != nil {
		m.Recorder = NewRecorderService(m.Browserbase, m.AI, m.DB)
	}

	// Initialize API Runner service (no dependencies needed - uses plain HTTP)
	m.APIRunner = NewAPIRunnerService()

	// Wire API runner into Browserbase so hybrid tests (API + UI) can execute
	// API steps inline within a browser session.
	if m.Browserbase != nil {
		m.Browserbase.apiRunner = m.APIRunner
	}

	// Initialize Exporter service
	m.Exporter = NewExporterService()

	// Initialize Robust Click service
	m.RobustClick = NewRobustClickService()

	return m
}
