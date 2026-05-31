package config

import (
	"os"
	"strconv"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server      ServerConfig      `yaml:"server"`
	Auth        AuthConfig        `yaml:"auth"`
	Database    DatabaseConfig    `yaml:"database"`
	Browserbase BrowserbaseConfig `yaml:"browserbase"`
	Execution   ExecutionConfig   `yaml:"execution"`
	AI          AIConfig          `yaml:"ai"`
}

type ExecutionConfig struct {
	InterRequestDelayMs int `yaml:"inter_request_delay_ms"`
	// UseRegistryRunner — Plan 03 Carry-over 1. When true, scenarios whose
	// every step is supported by drivers.ScenarioRunner.CanRunScenario route
	// through the registry-driven runner instead of the legacy
	// services.BrowserbaseService.ExecuteTestScenario. Scenarios with
	// unsupported step types (framework_runtime_required, network_route,
	// api_*, etc.) always fall back to the legacy path regardless. Default
	// false — flip per-deployment once parity is verified.
	UseRegistryRunner bool `yaml:"use_registry_runner"`
	// UseAIChatGateway — cost dashboard plan Phase 7 (§8.3). When true,
	// AIService.callAIWithUsage delegates to ai-chat-api's POST /api/completion
	// instead of calling providers directly. Centralizes credentials, model
	// routing, and cost reporting in one chokepoint — and is the prerequisite
	// for any future budget enforcement or model-downgrade policy.
	//
	// Defaults to false so existing deployments don't change behavior. Flip
	// per-deployment once AI_CHAT_API_URL and AI_CHAT_API_S2S_TOKEN are set
	// and the gateway is verified for the same providers Assure currently uses.
	UseAIChatGateway bool `yaml:"use_ai_chat_gateway"`
}

type AuthConfig struct {
	Enabled    bool   `yaml:"enabled"`
	Provider   string `yaml:"provider"`
	JWKSURL    string `yaml:"jwks_url"`
	Issuer     string `yaml:"issuer"`
	Audience   string `yaml:"audience"`
	HMACSecret string `yaml:"hmac_secret"`
	SkipVerify bool   `yaml:"skip_verify"`
}

type ServerConfig struct {
	Port          int    `yaml:"port"`
	Host          string `yaml:"host"`
	WorkspaceRoot string `yaml:"workspace_root"` // base dir for persistent repo clones; defaults to ~/.plate/workspaces
}

type DatabaseConfig struct {
	SupabaseURL string `yaml:"supabase_url"`
	SupabaseKey string `yaml:"supabase_key"`
	// PostgresDSN selects the OSS plain-Postgres storage backend (Plan 03
	// Phase 2c). When set it takes precedence over Supabase. Standard URL:
	// postgres://user:pass@host:5432/assure?sslmode=disable
	PostgresDSN string `yaml:"postgres_dsn"`
}

type BrowserbaseConfig struct {
	APIKey       string `yaml:"api_key"`
	ProjectID    string `yaml:"project_id"`
	BaseURL      string `yaml:"base_url"`
	UseLocal     bool   `yaml:"use_local"`      // If true, use local Chrome instead of Browserbase cloud
	RemoteCDPURL string `yaml:"remote_cdp_url"` // URL for remote CDP (e.g., ws://browserless:3000)
}

type AIConfig struct {
	Provider  string          `yaml:"provider"` // openai, anthropic, gemini
	OpenAI    OpenAIConfig    `yaml:"openai"`
	Anthropic AnthropicConfig `yaml:"anthropic"`
	Gemini    GeminiConfig    `yaml:"gemini"`
}

type OpenAIConfig struct {
	APIKey string `yaml:"api_key"`
	Model  string `yaml:"model"`
}

type AnthropicConfig struct {
	APIKey string `yaml:"api_key"`
	Model  string `yaml:"model"`
}

type GeminiConfig struct {
	APIKey string `yaml:"api_key"`
	Model  string `yaml:"model"`
}

func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	// Expand environment variables
	expandedData := os.ExpandEnv(string(data))

	var cfg Config
	if err := yaml.Unmarshal([]byte(expandedData), &cfg); err != nil {
		return nil, err
	}

	// Override with environment variables if set
	if enabled := os.Getenv("AUTH_ENABLED"); enabled != "" {
		cfg.Auth.Enabled = enabled == "true" || enabled == "TRUE" || enabled == "1"
	}
	if provider := os.Getenv("AUTH_PROVIDER"); provider != "" {
		cfg.Auth.Provider = provider
	}
	if jwksURL := os.Getenv("AUTH_JWKS_URL"); jwksURL != "" {
		cfg.Auth.JWKSURL = jwksURL
	}
	if issuer := os.Getenv("AUTH_ISSUER"); issuer != "" {
		cfg.Auth.Issuer = issuer
	}
	if audience := os.Getenv("AUTH_AUDIENCE"); audience != "" {
		cfg.Auth.Audience = audience
	}
	if skipVerify := os.Getenv("AUTH_SKIP_VERIFY"); skipVerify != "" {
		cfg.Auth.SkipVerify = skipVerify == "true" || skipVerify == "TRUE" || skipVerify == "1"
	}
	if url := os.Getenv("SUPABASE_URL"); url != "" {
		cfg.Database.SupabaseURL = url
	}
	if key := os.Getenv("SUPABASE_KEY"); key != "" {
		cfg.Database.SupabaseKey = key
	}
	// POSTGRES_DSN / DATABASE_URL select the OSS plain-Postgres backend.
	if dsn := os.Getenv("POSTGRES_DSN"); dsn != "" {
		cfg.Database.PostgresDSN = dsn
	} else if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		cfg.Database.PostgresDSN = dsn
	}
	if key := os.Getenv("BROWSERBASE_API_KEY"); key != "" {
		cfg.Browserbase.APIKey = key
	}
	if projectID := os.Getenv("BROWSERBASE_PROJECT_ID"); projectID != "" {
		cfg.Browserbase.ProjectID = projectID
	}
	if cdpURL := os.Getenv("REMOTE_CDP_URL"); cdpURL != "" {
		cfg.Browserbase.RemoteCDPURL = cdpURL
	}
	if v := os.Getenv("USE_REGISTRY_RUNNER"); v != "" {
		cfg.Execution.UseRegistryRunner = v == "true" || v == "TRUE" || v == "1"
	}
	if v := os.Getenv("USE_AI_CHAT_GATEWAY"); v != "" {
		cfg.Execution.UseAIChatGateway = v == "true" || v == "TRUE" || v == "1"
	}
	if key := os.Getenv("OPENAI_API_KEY"); key != "" {
		cfg.AI.OpenAI.APIKey = key
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		cfg.AI.Anthropic.APIKey = key
	}
	if key := os.Getenv("GEMINI_API_KEY"); key != "" {
		cfg.AI.Gemini.APIKey = key
	}
	if provider := os.Getenv("AI_PROVIDER"); provider != "" {
		cfg.AI.Provider = provider
	}
	if root := os.Getenv("WORKSPACE_ROOT"); root != "" {
		cfg.Server.WorkspaceRoot = root
	}
	if delay := os.Getenv("EXECUTION_INTER_REQUEST_DELAY_MS"); delay != "" {
		if parsed, parseErr := strconv.Atoi(delay); parseErr == nil {
			cfg.Execution.InterRequestDelayMs = parsed
		}
	}
	if cfg.Execution.InterRequestDelayMs <= 0 {
		cfg.Execution.InterRequestDelayMs = 1000
	}

	return &cfg, nil
}

// firstNonEmpty returns the first non-empty string from vals, or "".
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Port: 8081,
			Host: "0.0.0.0",
		},
		Database: DatabaseConfig{
			SupabaseURL: os.Getenv("SUPABASE_URL"),
			SupabaseKey: os.Getenv("SUPABASE_KEY"),
			PostgresDSN: firstNonEmpty(os.Getenv("POSTGRES_DSN"), os.Getenv("DATABASE_URL")),
		},
		Browserbase: BrowserbaseConfig{
			APIKey:    os.Getenv("BROWSERBASE_API_KEY"),
			ProjectID: os.Getenv("BROWSERBASE_PROJECT_ID"),
			BaseURL:   "https://www.browserbase.com",
		},
		Execution: ExecutionConfig{
			InterRequestDelayMs: 1000,
		},
		AI: AIConfig{
			Provider: "openai",
			OpenAI: OpenAIConfig{
				APIKey: os.Getenv("OPENAI_API_KEY"),
				Model:  "gpt-4o",
			},
			Anthropic: AnthropicConfig{
				APIKey: os.Getenv("ANTHROPIC_API_KEY"),
				Model:  "claude-3-5-sonnet-20241022",
			},
			Gemini: GeminiConfig{
				APIKey: os.Getenv("GEMINI_API_KEY"),
				Model:  "gemini-1.5-pro",
			},
		},
	}
}
