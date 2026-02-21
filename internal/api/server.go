package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humagin"
	"github.com/gin-gonic/gin"
	"github.com/plate-platform/assure-api/internal/config"
	"github.com/plate-platform/assure-api/internal/services"
	"github.com/plate-platform/plate-auth-common/auth"
	"github.com/plate-platform/plate-auth-common/permissions"
)

type Server struct {
	config       *config.Config
	services     *services.Manager
	router       *gin.Engine
	api          huma.API
	runningTests map[string]context.CancelFunc // test run ID -> cancel function
	runMu        sync.Mutex                    // protects runningTests
}

func NewServer(cfg *config.Config, serviceManager *services.Manager) *Server {
	router := gin.Default()

	// CORS middleware
	router.Use(func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	})

	// Authentication middleware
	if cfg.Auth.Enabled {
		authConfig := auth.Config{
			Enabled:    cfg.Auth.Enabled,
			Provider:   auth.ProviderType(cfg.Auth.Provider),
			JWKSURL:    cfg.Auth.JWKSURL,
			Issuer:     cfg.Auth.Issuer,
			Audience:   cfg.Auth.Audience,
			HMACSecret: cfg.Auth.HMACSecret,
			SkipVerify: cfg.Auth.SkipVerify,
			SkipPaths:  []string{"/health", "/metrics"},
		}
		authMiddleware, err := auth.NewMiddleware(authConfig)
		if err != nil {
			panic("Failed to initialize auth middleware: " + err.Error())
		}
		router.Use(authMiddleware)

		// Initialize permissions system
		var permManager *permissions.PermissionManager
		var permErr error

		permManager, permErr = permissions.LoadFromEnv()
		if permErr != nil {
			// Try loading from file
			permFile := os.Getenv("PERMISSIONS_CONFIG_FILE")
			if permFile == "" {
				possiblePaths := []string{
					"permissions.yaml",
					"/etc/plate/permissions.yaml",
					filepath.Join(os.Getenv("HOME"), ".plate", "permissions.yaml"),
				}
				for _, p := range possiblePaths {
					if _, err := os.Stat(p); err == nil {
						permFile = p
						break
					}
				}
			}
			if permFile != "" {
				permManager, permErr = permissions.LoadFromFile(permFile)
				if permErr != nil {
					gin.DefaultWriter.Write([]byte("Warning: Failed to load permissions config: " + permErr.Error() + "\n"))
					permManager = permissions.GetDefault()
				}
			} else {
				permManager = permissions.GetDefault()
			}
		}

		// Add permission middleware
		router.Use(permissions.PermissionMiddleware(permManager))
	}

	// Create Huma API with OpenAPI configuration
	humaConfig := huma.DefaultConfig("Test Automation Service API", "1.0.0")
	humaConfig.Info.Description = "AI-powered test automation service for generating, recording, and executing tests"
	humaConfig.Info.Contact = &huma.Contact{
		Name:  "Plate Team",
		Email: "support@plate.dev",
	}
	humaConfig.Servers = []*huma.Server{
		{URL: "http://localhost:8081", Description: "Local development server"},
	}
	humaConfig.DocsPath = "/docs"
	humaConfig.OpenAPIPath = "/openapi"

	api := humagin.New(router, humaConfig)

	// Redirect /openapi to /openapi.json
	router.GET("/openapi", func(c *gin.Context) {
		c.Redirect(301, "/openapi.json")
	})

	server := &Server{
		config:       cfg,
		services:     serviceManager,
		router:       router,
		api:          api,
		runningTests: make(map[string]context.CancelFunc),
	}

	server.setupRoutes()

	// Clean up orphaned "running" test runs from previous server instances
	go server.cleanupOrphanedRuns()

	return server
}

func (s *Server) Router() *gin.Engine {
	return s.router
}

func (s *Server) API() huma.API {
	return s.api
}

// cleanupOrphanedRuns marks any test runs stuck in "running" status as "cancelled".
// This handles orphaned runs from server crashes/restarts.
func (s *Server) cleanupOrphanedRuns() {
	if s.services.DB == nil {
		return
	}
	count, err := s.services.DB.MarkRunningTestRunsAsCancelled()
	if err != nil {
		fmt.Printf("⚠️  Failed to clean up orphaned test runs: %v\n", err)
	} else if count > 0 {
		fmt.Printf("🧹 Cleaned up %d orphaned test runs (marked as cancelled)\n", count)
	}
}

func (s *Server) setupRoutes() {
	// Permissions endpoints
	s.router.GET("/api/v1/permissions", permissions.PermissionsHandler())
	s.router.GET("/api/v1/permissions/can", permissions.CanHandler())

	// Health check
	huma.Register(s.api, huma.Operation{
		OperationID: "health-check",
		Method:      "GET",
		Path:        "/health",
		Summary:     "Health Check",
		Description: "Check if the service is healthy",
		Tags:        []string{"Health"},
	}, s.HealthCheck)

	// === Test Projects ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-test-projects",
		Method:      "GET",
		Path:        "/api/v1/test-projects",
		Summary:     "List Test Projects",
		Description: "Get all test automation projects",
		Tags:        []string{"Test Projects"},
	}, s.ListTestProjects)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-test-project",
		Method:      "POST",
		Path:        "/api/v1/test-projects",
		Summary:     "Create Test Project",
		Description: "Create a new test automation project",
		Tags:        []string{"Test Projects"},
	}, s.CreateTestProject)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-test-project",
		Method:      "GET",
		Path:        "/api/v1/test-projects/{id}",
		Summary:     "Get Test Project",
		Description: "Get a specific test project by ID",
		Tags:        []string{"Test Projects"},
	}, s.GetTestProject)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-test-project",
		Method:      "PUT",
		Path:        "/api/v1/test-projects/{id}",
		Summary:     "Update Test Project",
		Description: "Update an existing test project",
		Tags:        []string{"Test Projects"},
	}, s.UpdateTestProject)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-test-project",
		Method:      "DELETE",
		Path:        "/api/v1/test-projects/{id}",
		Summary:     "Delete Test Project",
		Description: "Delete a test project",
		Tags:        []string{"Test Projects"},
	}, s.DeleteTestProject)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-project-test-runs",
		Method:      "DELETE",
		Path:        "/api/v1/test-projects/{id}/runs",
		Summary:     "Delete Project Test Runs",
		Description: "Clear all test run history for a specific project",
		Tags:        []string{"Test Projects"},
	}, s.HandleDeleteProjectTestRuns)

	// === Test Suites ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-test-suites",
		Method:      "GET",
		Path:        "/api/v1/test-suites",
		Summary:     "List Test Suites",
		Description: "Get all test suites, optionally filtered by project",
		Tags:        []string{"Test Suites"},
	}, s.ListTestSuites)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-test-suite",
		Method:      "POST",
		Path:        "/api/v1/test-suites",
		Summary:     "Create Test Suite",
		Description: "Create a new test suite",
		Tags:        []string{"Test Suites"},
	}, s.CreateTestSuite)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-test-suite",
		Method:      "GET",
		Path:        "/api/v1/test-suites/{id}",
		Summary:     "Get Test Suite",
		Description: "Get a specific test suite by ID",
		Tags:        []string{"Test Suites"},
	}, s.GetTestSuite)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-test-suite",
		Method:      "PUT",
		Path:        "/api/v1/test-suites/{id}",
		Summary:     "Update Test Suite",
		Description: "Update an existing test suite",
		Tags:        []string{"Test Suites"},
	}, s.UpdateTestSuite)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-test-suite",
		Method:      "DELETE",
		Path:        "/api/v1/test-suites/{id}",
		Summary:     "Delete Test Suite",
		Description: "Delete a test suite",
		Tags:        []string{"Test Suites"},
	}, s.DeleteTestSuite)

	huma.Register(s.api, huma.Operation{
		OperationID: "export-test-suite",
		Method:      "GET",
		Path:        "/api/v1/test-suites/{id}/export",
		Summary:     "Export Test Suite",
		Description: "Export a test suite as Playwright code",
		Tags:        []string{"Test Suites"},
	}, s.ExportTestSuite)

	huma.Register(s.api, huma.Operation{
		OperationID: "run-test-suite",
		Method:      "POST",
		Path:        "/api/v1/test-suites/{id}/run",
		Summary:     "Run Test Suite",
		Description: "Execute all test cases in a test suite",
		Tags:        []string{"Test Suites"},
	}, s.RunTestSuite)

	// === Test Cases ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-test-cases",
		Method:      "GET",
		Path:        "/api/v1/test-cases",
		Summary:     "List Test Cases",
		Description: "Get all test cases, optionally filtered by suite",
		Tags:        []string{"Test Cases"},
	}, s.ListTestCases)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-test-case",
		Method:      "POST",
		Path:        "/api/v1/test-cases",
		Summary:     "Create Test Case",
		Description: "Create a new test case",
		Tags:        []string{"Test Cases"},
	}, s.CreateTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-test-case",
		Method:      "GET",
		Path:        "/api/v1/test-cases/{id}",
		Summary:     "Get Test Case",
		Description: "Get a specific test case by ID",
		Tags:        []string{"Test Cases"},
	}, s.GetTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-test-case",
		Method:      "PUT",
		Path:        "/api/v1/test-cases/{id}",
		Summary:     "Update Test Case",
		Description: "Update an existing test case",
		Tags:        []string{"Test Cases"},
	}, s.UpdateTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-test-case",
		Method:      "DELETE",
		Path:        "/api/v1/test-cases/{id}",
		Summary:     "Delete Test Case",
		Description: "Delete a test case",
		Tags:        []string{"Test Cases"},
	}, s.DeleteTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "execute-test-case",
		Method:      "POST",
		Path:        "/api/v1/test-cases/{id}/execute",
		Summary:     "Execute Test Case",
		Description: "Execute a single test case",
		Tags:        []string{"Test Cases"},
	}, s.ExecuteTestCase)

	// === Test Scenarios ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-test-scenarios",
		Method:      "GET",
		Path:        "/api/v1/test-scenarios",
		Summary:     "List Test Scenarios",
		Description: "Get all test scenarios for a project",
		Tags:        []string{"Test Scenarios"},
	}, s.ListTestScenarios)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-test-scenario",
		Method:      "POST",
		Path:        "/api/v1/test-scenarios",
		Summary:     "Create Test Scenario",
		Description: "Create a new test scenario",
		Tags:        []string{"Test Scenarios"},
	}, s.CreateTestScenario)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-test-scenario",
		Method:      "GET",
		Path:        "/api/v1/test-scenarios/{id}",
		Summary:     "Get Test Scenario",
		Description: "Get a specific test scenario by ID",
		Tags:        []string{"Test Scenarios"},
	}, s.GetTestScenario)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-test-scenario",
		Method:      "PUT",
		Path:        "/api/v1/test-scenarios/{id}",
		Summary:     "Update Test Scenario",
		Description: "Update an existing test scenario",
		Tags:        []string{"Test Scenarios"},
	}, s.UpdateTestScenario)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-test-scenario",
		Method:      "DELETE",
		Path:        "/api/v1/test-scenarios/{id}",
		Summary:     "Delete Test Scenario",
		Description: "Delete a test scenario",
		Tags:        []string{"Test Scenarios"},
	}, s.DeleteTestScenario)

	huma.Register(s.api, huma.Operation{
		OperationID: "execute-test-scenario",
		Method:      "POST",
		Path:        "/api/v1/test-scenarios/{id}/execute",
		Summary:     "Execute Test Scenario",
		Description: "Execute a test scenario in a cloud browser",
		Tags:        []string{"Test Scenarios"},
	}, s.ExecuteTestScenario)

	huma.Register(s.api, huma.Operation{
		OperationID: "export-test-scenario",
		Method:      "GET",
		Path:        "/api/v1/test-scenarios/{id}/export",
		Summary:     "Export Test Scenario",
		Description: "Export a test scenario to Playwright/Cypress code",
		Tags:        []string{"Test Scenarios"},
	}, s.ExportTestScenario)

	// === Test Runs ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-test-runs",
		Method:      "GET",
		Path:        "/api/v1/test-runs",
		Summary:     "List Test Runs",
		Description: "Get all test runs for a scenario",
		Tags:        []string{"Test Runs"},
	}, s.ListTestRuns)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-test-run",
		Method:      "GET",
		Path:        "/api/v1/test-runs/{id}",
		Summary:     "Get Test Run",
		Description: "Get a specific test run by ID",
		Tags:        []string{"Test Runs"},
	}, s.GetTestRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "trigger-test-run",
		Method:      "POST",
		Path:        "/api/v1/test-runs",
		Summary:     "Trigger Test Run",
		Description: "Trigger a new test run for a suite",
		Tags:        []string{"Test Runs"},
	}, s.TriggerTestRun)

	// === AI Operations ===
	huma.Register(s.api, huma.Operation{
		OperationID: "generate-test",
		Method:      "POST",
		Path:        "/api/v1/generate-test",
		Summary:     "Generate Test",
		Description: "Generate test steps from a natural language prompt",
		Tags:        []string{"AI"},
	}, s.GenerateTest)

	huma.Register(s.api, huma.Operation{
		OperationID: "analyze-app",
		Method:      "POST",
		Path:        "/api/v1/analyze-app",
		Summary:     "Analyze App",
		Description: "Analyze a web application and suggest test scenarios",
		Tags:        []string{"AI"},
	}, s.AnalyzeApp)

	huma.Register(s.api, huma.Operation{
		OperationID: "ai-chat",
		Method:      "POST",
		Path:        "/api/v1/ai-chat",
		Summary:     "AI Chat",
		Description: "Chat with AI for test automation assistance",
		Tags:        []string{"AI"},
	}, s.AIChat)

	huma.Register(s.api, huma.Operation{
		OperationID: "execute-autonomous",
		Method:      "POST",
		Path:        "/api/v1/execute-autonomous",
		Summary:     "Execute Autonomous Test",
		Description: "Execute a goal-based autonomous test using AI",
		Tags:        []string{"AI"},
	}, s.ExecuteAutonomous)

	// === Recording ===
	huma.Register(s.api, huma.Operation{
		OperationID: "start-recording",
		Method:      "POST",
		Path:        "/api/v1/recording/start",
		Summary:     "Start Recording",
		Description: "Start a browser recording session",
		Tags:        []string{"Recording"},
	}, s.StartRecording)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-recording",
		Method:      "POST",
		Path:        "/api/v1/recording/{sessionId}/stop",
		Summary:     "Stop Recording",
		Description: "Stop a recording session and get recorded steps",
		Tags:        []string{"Recording"},
	}, s.StopRecording)

	// === Browser Sessions ===
	huma.Register(s.api, huma.Operation{
		OperationID: "start-browser-session",
		Method:      "POST",
		Path:        "/api/v1/browser-session/start",
		Summary:     "Start Browser Session",
		Description: "Start a cloud browser session",
		Tags:        []string{"Browser"},
	}, s.StartBrowserSession)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-browser-session",
		Method:      "POST",
		Path:        "/api/v1/browser-session/stop",
		Summary:     "Stop Browser Session",
		Description: "Stop a cloud browser session (with session_id in body)",
		Tags:        []string{"Browser"},
	}, s.StopBrowserSession)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-browser-session-by-id",
		Method:      "POST",
		Path:        "/api/v1/browser-session/{id}/stop",
		Summary:     "Stop Browser Session by ID",
		Description: "Stop a cloud browser session by ID in path",
		Tags:        []string{"Browser"},
	}, s.StopBrowserSessionByID)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-test-run",
		Method:      "POST",
		Path:        "/api/v1/test-runs/{id}/stop",
		Summary:     "Stop Test Run",
		Description: "Stop a running autonomous test execution by cancelling its context",
		Tags:        []string{"Test Runs"},
	}, s.StopTestRun)

	// === RAG Sources ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-rag-sources",
		Method:      "GET",
		Path:        "/api/v1/rag-sources",
		Summary:     "List RAG Sources",
		Description: "Get all RAG sources for a project",
		Tags:        []string{"RAG"},
	}, s.ListRAGSources)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-rag-source",
		Method:      "POST",
		Path:        "/api/v1/rag-sources",
		Summary:     "Create RAG Source",
		Description: "Create a new RAG source for AI context",
		Tags:        []string{"RAG"},
	}, s.CreateRAGSource)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-rag-source",
		Method:      "DELETE",
		Path:        "/api/v1/rag-sources/{id}",
		Summary:     "Delete RAG Source",
		Description: "Delete a RAG source",
		Tags:        []string{"RAG"},
	}, s.DeleteRAGSource)

	// === Cost Management ===
	huma.Register(s.api, huma.Operation{
		OperationID: "get-cost-metrics",
		Method:      "GET",
		Path:        "/api/v1/cost/metrics",
		Summary:     "Get Cost Metrics",
		Description: "Get aggregated cost and usage metrics",
		Tags:        []string{"Cost Management"},
	}, s.GetCostMetrics)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-orphan-test-runs",
		Method:      "DELETE",
		Path:        "/api/v1/test-runs/orphans",
		Summary:     "Delete Orphan Test Runs",
		Description: "Delete detached test runs (no suite/scenario/project)",
		Tags:        []string{"Test Runs"},
	}, s.HandleDeleteOrphanTestRuns)

	// === Feature Toggles ===
	huma.Register(s.api, huma.Operation{
		OperationID: "update-scenario-feature-toggles",
		Method:      "PUT",
		Path:        "/api/v1/test-scenarios/{id}/feature-toggles",
		Summary:     "Update Scenario Feature Toggles",
		Description: "Update feature toggles for a test scenario",
		Tags:        []string{"Feature Toggles"},
	}, s.UpdateScenarioFeatureToggles)

	// === Robust Click Strategy ===
	huma.Register(s.api, huma.Operation{
		OperationID: "get-click-strategies",
		Method:      "GET",
		Path:        "/api/v1/click-strategies",
		Summary:     "Get Click Strategies",
		Description: "Get all available click strategies",
		Tags:        []string{"Click Strategies"},
	}, s.GetClickStrategies)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-click-strategy",
		Method:      "PUT",
		Path:        "/api/v1/click-strategies/{type}",
		Summary:     "Update Click Strategy",
		Description: "Enable or disable a specific click strategy",
		Tags:        []string{"Click Strategies"},
	}, s.UpdateClickStrategy)
}
