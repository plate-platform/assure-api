package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humagin"
	"github.com/gin-gonic/gin"
	"github.com/plate-platform/assure-api/config"
	"github.com/plate-platform/assure-api/services"
	"github.com/plate-platform/assure-api/internal/tooling"
	"github.com/plate-platform/plate-auth-common/auth"
	"github.com/plate-platform/plate-auth-common/permissions"
)

// SSEEvent represents a Server-Sent Event for real-time test run updates
type SSEEvent struct {
	Type  string      `json:"type"` // "step_complete", "run_complete", "run_failed", "run_cancelled"
	RunID string      `json:"run_id"`
	Data  interface{} `json:"data"`
}

// SSEHub manages SSE client connections
type SSEHub struct {
	mu      sync.RWMutex
	clients map[string]map[chan SSEEvent]struct{} // runID -> set of channels
}

func NewSSEHub() *SSEHub {
	return &SSEHub{
		clients: make(map[string]map[chan SSEEvent]struct{}),
	}
}

func (h *SSEHub) Subscribe(runID string) chan SSEEvent {
	ch := make(chan SSEEvent, 32)
	h.mu.Lock()
	if h.clients[runID] == nil {
		h.clients[runID] = make(map[chan SSEEvent]struct{})
	}
	h.clients[runID][ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *SSEHub) Unsubscribe(runID string, ch chan SSEEvent) {
	h.mu.Lock()
	if subs, ok := h.clients[runID]; ok {
		delete(subs, ch)
		if len(subs) == 0 {
			delete(h.clients, runID)
		}
	}
	h.mu.Unlock()
	close(ch)
}

func (h *SSEHub) Publish(event SSEEvent) {
	h.mu.RLock()
	subs := h.clients[event.RunID]
	h.mu.RUnlock()

	for ch := range subs {
		select {
		case ch <- event:
		default:
			// Drop if channel is full (slow client)
		}
	}
}

type Server struct {
	config        *config.Config
	services      *services.Manager
	router        *gin.Engine
	api           huma.API
	runningTests  map[string]context.CancelFunc // test run ID -> cancel function
	runMu         sync.Mutex                    // protects runningTests
	sseHub        *SSEHub                       // SSE event hub for real-time updates
	workspaceRoot  string                        // base dir for persisted repo clones
	runRegistry    *activeRunRegistry            // in-memory registry for workspace CLI runs
	toolingPolicy  tooling.ToolingPolicy         // controls which tool sources are permitted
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
			SkipPaths:  []string{"/health", "/metrics", "/api/v1/features"},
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

	// Resolve workspace root: config → env → default ~/.plate/workspaces
	workspaceRoot := cfg.Server.WorkspaceRoot
	if workspaceRoot == "" {
		workspaceRoot = filepath.Join(os.Getenv("HOME"), ".plate", "workspaces")
	}
	if err := os.MkdirAll(workspaceRoot, 0755); err != nil {
		fmt.Printf("Warning: could not create workspace root %s: %v\n", workspaceRoot, err)
	}

	server := &Server{
		config:        cfg,
		services:      serviceManager,
		router:        router,
		api:           api,
		runningTests:  make(map[string]context.CancelFunc),
		sseHub:        NewSSEHub(),
		workspaceRoot: workspaceRoot,
		runRegistry:   newActiveRunRegistry(),
		toolingPolicy: tooling.DefaultPolicy{},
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

// Services returns the underlying services.Manager. Used by enterprise
// handlers (after Plan 03 final phase) to reach Manager.Drivers and other
// service references when they're registered outside the OSS module.
func (s *Server) Services() *services.Manager {
	return s.services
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

// handleSSE is a raw Gin handler for Server-Sent Events.
// Clients connect to /api/v1/test-runs/:id/events to receive real-time updates.
func (s *Server) handleSSE(c *gin.Context) {
	runID := c.Param("id")
	if runID == "" {
		c.JSON(400, gin.H{"error": "run ID required"})
		return
	}

	// Set SSE headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("X-Accel-Buffering", "no") // Disable nginx buffering

	// Subscribe to events for this run
	ch := s.sseHub.Subscribe(runID)
	defer s.sseHub.Unsubscribe(runID, ch)

	// Notify client of successful connection
	connectData, _ := json.Marshal(map[string]string{"status": "connected", "run_id": runID})
	fmt.Fprintf(c.Writer, "event: connected\ndata: %s\n\n", connectData)
	c.Writer.Flush()

	// Send keepalive every 15 seconds and forward events
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	clientGone := c.Request.Context().Done()
	for {
		select {
		case <-clientGone:
			fmt.Printf("SSE client disconnected for run %s\n", runID)
			return
		case event, ok := <-ch:
			if !ok {
				return // channel closed
			}
			data, err := json.Marshal(event.Data)
			if err != nil {
				continue
			}
			fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event.Type, data)
			c.Writer.Flush()

			// If this is a terminal event, close after sending
			if event.Type == "run_complete" || event.Type == "run_failed" || event.Type == "run_cancelled" {
				return
			}
		case <-ticker.C:
			fmt.Fprintf(c.Writer, ": keepalive\n\n")
			c.Writer.Flush()
		}
	}
}

func (s *Server) setupRoutes() {
	// Permissions endpoints
	s.router.GET("/api/v1/permissions", permissions.PermissionsHandler())
	s.router.GET("/api/v1/permissions/can", permissions.CanHandler())

	// SSE endpoint for real-time test run updates (raw Gin, not Huma — requires streaming)
	s.router.GET("/api/v1/test-runs/:id/events", s.handleSSE)

	// SSE endpoint for workspace CLI test runs — registered here (same pattern as above)
	// Auth is handled globally; ?token= query param is promoted to Authorization header
	// by the auth middleware's query-param fallback (added to plate-auth).
	s.router.GET("/api/v1/projects/:projectId/workspace/run-test/:runId/stream", s.StreamWorkspaceRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-features",
		Method:      "GET",
		Path:        "/api/v1/features",
		Summary:     "Get Features",
		Description: "Returns feature flags and tier information for this service",
		Tags:        []string{"Features"},
	}, s.HumaGetFeatures)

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

	huma.Register(s.api, huma.Operation{
		OperationID: "validate-project-auth-config",
		Method:      "POST",
		Path:        "/api/v1/test-projects/{id}/auth-config/validate",
		Summary:     "Test Login",
		Description: "Run the project's login sequence in a fresh browser session and report whether authentication reached the protected app. Does not call AI or create test cases.",
		Tags:        []string{"Test Projects"},
	}, s.ValidateProjectAuthConfigEndpoint)

	// === Import ===
	huma.Register(s.api, huma.Operation{
		OperationID: "import-playwright-script",
		Method:      "POST",
		Path:        "/api/v1/import/playwright",
		Summary:     "Import Playwright Script",
		Description: "Parse a Playwright test script and import it as test suites/cases",
		Tags:        []string{"Import"},
	}, s.ImportPlaywrightScript)

	huma.Register(s.api, huma.Operation{
		OperationID: "import-from-github",
		Method:      "POST",
		Path:        "/api/v1/import/github",
		Summary:     "Import from GitHub",
		Description: "Clone a GitHub repository with Playwright tests and import them as an Assure project",
		Tags:        []string{"Import"},
	}, s.ImportFromGitHub)

	// === Workspace ===
	huma.Register(s.api, huma.Operation{
		OperationID: "get-workspace",
		Method:      "GET",
		Path:        "/api/v1/projects/{projectId}/workspace",
		Summary:     "Get Workspace",
		Description: "Get workspace metadata, current generator identity, staleness, and capability flags driving the Repo View UI",
		Tags:        []string{"Workspace"},
	}, s.GetWorkspace)

	huma.Register(s.api, huma.Operation{
		OperationID: "generate-workspace",
		Method:      "POST",
		Path:        "/api/v1/projects/{projectId}/workspace/generate",
		Summary:     "Generate Workspace",
		Description: "Render a Playwright TypeScript workspace from the project's native test cases. Refuses on imported/detached workspaces.",
		Tags:        []string{"Workspace"},
	}, s.GenerateWorkspace)

	huma.Register(s.api, huma.Operation{
		OperationID: "regenerate-workspace",
		Method:      "POST",
		Path:        "/api/v1/projects/{projectId}/workspace/regenerate",
		Summary:     "Regenerate Workspace",
		Description: "Re-render the generated workspace. Requires origin=generated; pass force=true to overwrite dirty state.",
		Tags:        []string{"Workspace"},
	}, s.RegenerateWorkspace)

	huma.Register(s.api, huma.Operation{
		OperationID: "detach-workspace",
		Method:      "POST",
		Path:        "/api/v1/projects/{projectId}/workspace/detach",
		Summary:     "Detach Workspace",
		Description: "Convert a generated workspace into a user-owned (detached) workspace. Idempotent. Rejects imported workspaces.",
		Tags:        []string{"Workspace"},
	}, s.DetachWorkspace)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-workspace-tree",
		Method:      "GET",
		Path:        "/api/v1/projects/{projectId}/workspace/tree",
		Summary:     "Get Workspace File Tree",
		Description: "Return the file tree of the cloned repository workspace",
		Tags:        []string{"Workspace"},
	}, s.GetWorkspaceTree)

	huma.Register(s.api, huma.Operation{
		OperationID: "read-workspace-file",
		Method:      "POST",
		Path:        "/api/v1/projects/{projectId}/workspace/file/read",
		Summary:     "Read Workspace File",
		Description: "Read a file from the cloned repository workspace",
		Tags:        []string{"Workspace"},
	}, s.ReadWorkspaceFile)

	huma.Register(s.api, huma.Operation{
		OperationID: "write-workspace-file",
		Method:      "POST",
		Path:        "/api/v1/projects/{projectId}/workspace/file/write",
		Summary:     "Write Workspace File",
		Description: "Write (save) a file in the cloned repository workspace",
		Tags:        []string{"Workspace"},
	}, s.WriteWorkspaceFile)

	huma.Register(s.api, huma.Operation{
		OperationID: "start-workspace-run",
		Method:      "POST",
		Path:        "/api/v1/projects/{projectId}/workspace/run-test",
		Summary:     "Start Workspace Test Run",
		Description: "Execute tests in the cloned workspace via the project's build tool (mvn/gradle/pytest)",
		Tags:        []string{"Workspace"},
	}, s.StartWorkspaceRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "cancel-workspace-run",
		Method:      "DELETE",
		Path:        "/api/v1/projects/{projectId}/workspace/run-test/{runId}",
		Summary:     "Cancel Workspace Test Run",
		Description: "Kill an in-progress workspace CLI test run",
		Tags:        []string{"Workspace"},
	}, s.CancelWorkspaceRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-workspace-run",
		Method:      "GET",
		Path:        "/api/v1/projects/{projectId}/workspace/run-test/{runId}",
		Summary:     "Get Workspace Test Run Status",
		Description: "Poll the status of a workspace CLI test run. Returns status (running|passed|failed|cancelled), exit code, duration, and a tail of recent output lines.",
		Tags:        []string{"Workspace"},
	}, s.GetWorkspaceRun)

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

	huma.Register(s.api, huma.Operation{
		OperationID: "replay-test-steps",
		Method:      "POST",
		Path:        "/api/v1/test-cases/{id}/replay-steps",
		Summary:     "Replay Test Steps",
		Description: "Replay a range of steps from a test case (step-by-step execution)",
		Tags:        []string{"Test Cases"},
	}, s.ReplayTestSteps)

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
	// Plan 03 final phase: the three pure-AI generation routes
	// (/api/v1/generate-test, /api/v1/analyze-app, /api/v1/ai-chat) live in
	// the enterprise binary's internal/api package and are registered by it.
	// The OSS-only binary does not expose them — AI generation is an
	// enterprise feature.
	//
	// ExecuteAutonomous stays here — it is an orchestration handler tightly
	// coupled to Server internal state (runMu/runningTests/sseHub) and its
	// AI calls already route through drivers.AIProvider via the
	// BrowserbaseService migration.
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

	huma.Register(s.api, huma.Operation{
		OperationID: "poll-recording-actions",
		Method:      "GET",
		Path:        "/api/v1/recording/{sessionId}/actions",
		Summary:     "Poll Recording Actions",
		Description: "Poll for newly recorded user actions from the browser",
		Tags:        []string{"Recording"},
	}, s.PollRecordingActions)

	huma.Register(s.api, huma.Operation{
		OperationID: "start-recording-on-session",
		Method:      "POST",
		Path:        "/api/v1/recording/{sessionId}/start",
		Summary:     "Start Recording on Existing Session",
		Description: "Start recording on an already-open browser session (e.g. from step-by-step replay)",
		Tags:        []string{"Recording"},
	}, s.StartRecordingOnSession)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-recording-on-session",
		Method:      "POST",
		Path:        "/api/v1/recording/{sessionId}/stop-only",
		Summary:     "Stop Recording (Keep Session)",
		Description: "Stop recording but keep the browser session alive for continued replay",
		Tags:        []string{"Recording"},
	}, s.StopRecordingOnSession)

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

	// === Element Picker ===
	huma.Register(s.api, huma.Operation{
		OperationID: "start-pick-element",
		Method:      "POST",
		Path:        "/api/v1/browser-session/{id}/pick-element",
		Summary:     "Start Element Picker",
		Description: "Inject element picker into a browser session. User can click on an element to capture its selector.",
		Tags:        []string{"Browser"},
	}, s.StartPickElement)

	huma.Register(s.api, huma.Operation{
		OperationID: "poll-pick-element",
		Method:      "GET",
		Path:        "/api/v1/browser-session/{id}/pick-element",
		Summary:     "Poll Element Picker",
		Description: "Check if the user has picked an element. Returns the selector when picked.",
		Tags:        []string{"Browser"},
	}, s.PollPickElement)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-pick-element",
		Method:      "DELETE",
		Path:        "/api/v1/browser-session/{id}/pick-element",
		Summary:     "Stop Element Picker",
		Description: "Cancel the element picker without selecting an element.",
		Tags:        []string{"Browser"},
	}, s.StopPickElement)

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

	// === Environments ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-environments",
		Method:      "GET",
		Path:        "/api/v1/environments",
		Summary:     "List Environments",
		Description: "List all environments for a project",
		Tags:        []string{"Variables"},
	}, s.ListEnvironments)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-environment",
		Method:      "POST",
		Path:        "/api/v1/environments",
		Summary:     "Create Environment",
		Description: "Create a new environment (e.g., dev, staging, prod)",
		Tags:        []string{"Variables"},
	}, s.CreateEnvironment)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-environment",
		Method:      "DELETE",
		Path:        "/api/v1/environments/{id}",
		Summary:     "Delete Environment",
		Description: "Delete an environment and its variables",
		Tags:        []string{"Variables"},
	}, s.DeleteEnvironment)

	// === Variables ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-variables",
		Method:      "GET",
		Path:        "/api/v1/variables",
		Summary:     "List Variables",
		Description: "List all variables for a project, optionally filtered by environment",
		Tags:        []string{"Variables"},
	}, s.ListVariables)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-variable",
		Method:      "POST",
		Path:        "/api/v1/variables",
		Summary:     "Create Variable",
		Description: "Create a new variable (global or environment-specific)",
		Tags:        []string{"Variables"},
	}, s.CreateVariable)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-variable",
		Method:      "PUT",
		Path:        "/api/v1/variables/{id}",
		Summary:     "Update Variable",
		Description: "Update an existing variable value or metadata",
		Tags:        []string{"Variables"},
	}, s.UpdateVariable)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-variable",
		Method:      "DELETE",
		Path:        "/api/v1/variables/{id}",
		Summary:     "Delete Variable",
		Description: "Delete a variable",
		Tags:        []string{"Variables"},
	}, s.DeleteVariable)

	huma.Register(s.api, huma.Operation{
		OperationID: "bulk-set-variables",
		Method:      "POST",
		Path:        "/api/v1/variables/bulk",
		Summary:     "Bulk Set Variables",
		Description: "Set multiple variables at once (creates or updates)",
		Tags:        []string{"Variables"},
	}, s.BulkSetVariables)

	huma.Register(s.api, huma.Operation{
		OperationID: "validate-test-case-variables",
		Method:      "GET",
		Path:        "/api/v1/test-cases/{id}/variables/validate",
		Summary:     "Validate Test Variables",
		Description: "Check if all required variables are configured before running a test",
		Tags:        []string{"Variables"},
	}, s.ValidateTestCaseVariables)

	huma.Register(s.api, huma.Operation{
		OperationID: "detect-test-case-variables",
		Method:      "GET",
		Path:        "/api/v1/test-cases/{id}/variables/detect",
		Summary:     "Detect Test Variables",
		Description: "Scan a test case for ${VAR} template expressions and return detected variables",
		Tags:        []string{"Variables"},
	}, s.DetectTestCaseVariables)

	// === Agent Bridge ===
	huma.Register(s.api, huma.Operation{
		OperationID: "list-agent-suggestions",
		Method:      "GET",
		Path:        "/api/v1/projects/{projectId}/agent/suggestions",
		Summary:     "List Agent Suggestions",
		Description: "Get pending AI agent suggestions for a project",
		Tags:        []string{"Agent"},
	}, s.ListAgentSuggestions)

	huma.Register(s.api, huma.Operation{
		OperationID: "accept-agent-suggestion",
		Method:      "POST",
		Path:        "/api/v1/agent/suggestions/{id}/accept",
		Summary:     "Accept Agent Suggestion",
		Description: "Accept an AI agent's suggested repair or step generation",
		Tags:        []string{"Agent"},
	}, s.AcceptAgentSuggestion)

	huma.Register(s.api, huma.Operation{
		OperationID: "reject-agent-suggestion",
		Method:      "POST",
		Path:        "/api/v1/agent/suggestions/{id}/reject",
		Summary:     "Reject Agent Suggestion",
		Description: "Reject an AI agent's suggested repair or step generation",
		Tags:        []string{"Agent"},
	}, s.RejectAgentSuggestion)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-agent-config",
		Method:      "GET",
		Path:        "/api/v1/projects/{projectId}/agent/config",
		Summary:     "Get Agent Config",
		Description: "Get the agent bridge configuration for a project",
		Tags:        []string{"Agent"},
	}, s.GetAgentConfig)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-agent-config",
		Method:      "PUT",
		Path:        "/api/v1/projects/{projectId}/agent/config",
		Summary:     "Update Agent Config",
		Description: "Update the agent bridge configuration for a project",
		Tags:        []string{"Agent"},
	}, s.UpdateAgentConfig)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-agent-stats",
		Method:      "GET",
		Path:        "/api/v1/projects/{projectId}/agent/stats",
		Summary:     "Get Agent Stats",
		Description: "Get aggregated agent suggestion statistics for a project",
		Tags:        []string{"Agent"},
	}, s.GetAgentStats)

	// === Agent QA (Increment 1) ===
	huma.Register(s.api, huma.Operation{
		OperationID: "create-qa-agent",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/agents",
		Summary:     "Register QA Agent",
		Description: "Register an AI agent under test in the agent registry",
		Tags:        []string{"Agent QA"},
	}, s.CreateQAAgent)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-qa-agents",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/agents",
		Summary:     "List QA Agents",
		Description: "List registered agents under test for a project",
		Tags:        []string{"Agent QA"},
	}, s.ListQAAgents)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-qa-agent",
		Method:      "PUT",
		Path:        "/api/v1/agent-qa/agents/{id}",
		Summary:     "Update QA Agent",
		Description: "Edit an agent's details — notably its declared tools, which keep generated and policy-compiled checks referencing real tool names.",
		Tags:        []string{"Agent QA"},
	}, s.UpdateQAAgent)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-agent-environment",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/environments",
		Summary:     "Create Agent Environment",
		Description: "Create an evaluation environment (connection, auth, state probe)",
		Tags:        []string{"Agent QA"},
	}, s.CreateAgentEnvironment)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-agent-environments",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/environments",
		Summary:     "List Agent Environments",
		Description: "List evaluation environments for a project",
		Tags:        []string{"Agent QA"},
	}, s.ListAgentEnvironments)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-agent-test-case",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases",
		Summary:     "Create Agent Test Case",
		Description: "Create a test case (turns, evals, gate config) for an agent under test",
		Tags:        []string{"Agent QA"},
	}, s.CreateAgentTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-agent-test-cases",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/test-cases",
		Summary:     "List Agent Test Cases",
		Description: "List agent test cases for a project",
		Tags:        []string{"Agent QA"},
	}, s.ListAgentTestCases)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-agent-test-case",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/test-cases/{id}",
		Summary:     "Get Agent Test Case",
		Tags:        []string{"Agent QA"},
	}, s.GetAgentTestCase)

	// Test-case generation (Phase 8). Static /generate paths are registered
	// before the {id} routes below so they aren't shadowed.
	huma.Register(s.api, huma.Operation{
		OperationID: "generate-agent-tests",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/generate",
		Summary:     "Generate Agent Test Cases",
		Description: "Async: proposes scenarios per selected category and expands each into a DRAFT test case (persona-simulated or scripted per category). Drafts require human approval before they can run.",
		Tags:        []string{"Agent QA"},
	}, s.GenerateAgentTests)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-agent-generation-job",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/test-cases/generate/{job_id}",
		Summary:     "Poll Test Generation Job",
		Tags:        []string{"Agent QA"},
	}, s.GetAgentGenerationJob)

	huma.Register(s.api, huma.Operation{
		OperationID: "cancel-agent-generation",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/generate/{job_id}/cancel",
		Summary:     "Cancel Test Generation Job",
		Tags:        []string{"Agent QA"},
	}, s.CancelAgentGeneration)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-agent-test-case",
		Method:      "PUT",
		Path:        "/api/v1/agent-qa/test-cases/{id}",
		Summary:     "Update Agent Test Case",
		Description: "Content-only update (turns/evals/name/category). Never changes status — approval/archival are separate.",
		Tags:        []string{"Agent QA"},
	}, s.UpdateAgentTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "approve-agent-test-case",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/{id}/approve",
		Summary:     "Approve Test Case",
		Description: "Validated draft → active transition. An active case is the only kind that can run.",
		Tags:        []string{"Agent QA"},
	}, s.ApproveAgentTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "archive-agent-test-case",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/{id}/archive",
		Summary:     "Archive Test Case",
		Tags:        []string{"Agent QA"},
	}, s.ArchiveAgentTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-agent-test-case",
		Method:      "DELETE",
		Path:        "/api/v1/agent-qa/test-cases/{id}",
		Summary:     "Delete Agent Test Case",
		Description: "Delete a test case and its run/group history.",
		Tags:        []string{"Agent QA"},
	}, s.DeleteAgentTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "agent-qa-assistant-capability",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/assistant/capability",
		Summary:     "Ask Assure — capability",
		Description: "Whether the QA assistant is available (Anthropic model configured).",
		Tags:        []string{"Agent QA"},
	}, s.AssistantCapability)

	huma.Register(s.api, huma.Operation{
		OperationID: "agent-qa-assistant",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/assistant",
		Summary:     "Ask Assure — chat",
		Description: "Explains checks, suggests personas/checks for the focused agent, and returns server-validated test proposals.",
		Tags:        []string{"Agent QA"},
	}, s.AssistAgentQA)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-draft-test-case",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/tests/draft",
		Summary:     "Create Draft Test Case",
		Description: "Forced-draft create from a user-confirmed assistant proposal — server-assigned status=draft + provenance, fully re-validated.",
		Tags:        []string{"Agent QA"},
	}, s.CreateDraftTestCase)

	huma.Register(s.api, huma.Operation{
		OperationID: "execute-agent-test-case",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/{id}/execute",
		Summary:     "Execute Agent Test Case",
		Description: "Start an asynchronous run: probe → turns → evals → evidence → gate. Returns 202 with the run ID.",
		Tags:        []string{"Agent QA"},
	}, s.ExecuteAgentTestCase)

	// Interactive (manual) chat: a human drives the conversation, Assure
	// grades it at the end.
	huma.Register(s.api, huma.Operation{
		OperationID: "start-agent-chat",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/{id}/chat/start",
		Summary:     "Start Interactive Chat",
		Description: "Open a live session for a manual test case: builds the adapter and captures ground-truth state. Returns the run ID to chat against.",
		Tags:        []string{"Agent QA"},
	}, s.StartAgentChat)

	huma.Register(s.api, huma.Operation{
		OperationID: "agent-chat-turn",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/runs/{id}/chat/turn",
		Summary:     "Send Interactive Chat Message",
		Description: "Send one human message; returns the agent's reply (with tool calls / sources / screenshot).",
		Tags:        []string{"Agent QA"},
	}, s.AgentChatTurn)

	huma.Register(s.api, huma.Operation{
		OperationID: "assess-agent-chat",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/runs/{id}/chat/assess",
		Summary:     "Assess Interactive Chat",
		Description: "End the conversation and grade it: run-level evals, goal judge, and State Probe over the whole transcript, then the gate.",
		Tags:        []string{"Agent QA"},
	}, s.AssessAgentChat)

	huma.Register(s.api, huma.Operation{
		OperationID: "stop-agent-run",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/runs/{id}/stop",
		Summary:     "Stop Agent Run",
		Description: "Cancel an in-flight run (§12.2 stop path — long browser conversations must be interruptible). The run finishes as status=error.",
		Tags:        []string{"Agent QA"},
	}, s.StopAgentRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-agent-run",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/runs/{id}",
		Summary:     "Get Agent Run",
		Description: "Fetch a run with its trace, eval results, state delta, evidence vector, and gate decision",
		Tags:        []string{"Agent QA"},
	}, s.GetAgentRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-agent-runs",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/runs",
		Summary:     "List Agent Runs",
		Tags:        []string{"Agent QA"},
	}, s.ListAgentRuns)

	huma.Register(s.api, huma.Operation{
		OperationID: "clear-agent-runs",
		Method:      "DELETE",
		Path:        "/api/v1/agent-qa/runs",
		Summary:     "Clear Agent Run History",
		Description: "Delete all runs and distribution groups for a project (?project_id=). Test cases are untouched.",
		Tags:        []string{"Agent QA"},
	}, s.ClearAgentRuns)

	huma.Register(s.api, huma.Operation{
		OperationID: "delete-agent-run",
		Method:      "DELETE",
		Path:        "/api/v1/agent-qa/runs/{id}",
		Summary:     "Delete Agent Run",
		Description: "Delete a single run from history (its reviews cascade).",
		Tags:        []string{"Agent QA"},
	}, s.DeleteAgentRun)

	huma.Register(s.api, huma.Operation{
		OperationID: "execute-agent-suite",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/test-cases/{id}/execute-suite",
		Summary:     "Execute Agent Test Case N Times",
		Description: "Start an N-sample group run (default 3). Resets the environment before each sample; summarizes gate pass rate, pass^k, and critical-failure runs. Returns 202 with the group ID.",
		Tags:        []string{"Agent QA"},
	}, s.ExecuteAgentSuite)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-agent-run-group",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/groups/{id}",
		Summary:     "Get Agent Run Group",
		Description: "Fetch a group with its distribution summary (pass rate, pass^k, per-eval rates, latency percentiles)",
		Tags:        []string{"Agent QA"},
	}, s.GetAgentRunGroup)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-agent-run-groups",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/groups",
		Summary:     "List Agent Run Groups",
		Tags:        []string{"Agent QA"},
	}, s.ListAgentRunGroups)

	huma.Register(s.api, huma.Operation{
		OperationID: "create-agent-run-review",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/runs/{id}/reviews",
		Summary:     "Review Agent Run",
		Description: "Record a human verdict (passed/failed + comment) on a run. Reviews never mutate the automated result; disagreement is surfaced as a conflict.",
		Tags:        []string{"Agent QA"},
	}, s.CreateAgentRunReview)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-agent-run-reviews",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/runs/{id}/reviews",
		Summary:     "List Agent Run Reviews",
		Tags:        []string{"Agent QA"},
	}, s.ListAgentRunReviews)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-group-drift",
		Method:      "GET",
		Path:        "/api/v1/agent-qa/groups/{id}/drift",
		Summary:     "Compare Group Against Baseline",
		Description: "Drift report vs the test case's approved baseline. Pass-rate deltas are significance-gated (95% two-proportion band) so in-noise reruns never alarm; new critical failures are flagged with zero tolerance.",
		Tags:        []string{"Agent QA"},
	}, s.GetGroupDrift)

	huma.Register(s.api, huma.Operation{
		OperationID: "mark-group-baseline",
		Method:      "POST",
		Path:        "/api/v1/agent-qa/groups/{id}/baseline",
		Summary:     "Approve Group as Baseline",
		Description: "Bless a completed group's distribution as the test case's baseline (one per case; previous baseline is demoted)",
		Tags:        []string{"Agent QA"},
	}, s.MarkGroupBaseline)

	// === Policy Hub (Track B, Increment 1) ===
	huma.Register(s.api, huma.Operation{
		OperationID: "create-policy-source",
		Method:      "POST",
		Path:        "/api/v1/policy/sources",
		Summary:     "Create Policy Source",
		Description: "Register an authoritative policy document (file today; connector later).",
		Tags:        []string{"Policy Hub"},
	}, s.CreatePolicySource)
	huma.Register(s.api, huma.Operation{
		OperationID: "list-policy-sources",
		Method:      "GET",
		Path:        "/api/v1/policy/sources",
		Summary:     "List Policy Sources",
		Tags:        []string{"Policy Hub"},
	}, s.ListPolicySources)
	huma.Register(s.api, huma.Operation{
		OperationID: "upload-policy-snapshot",
		Method:      "POST",
		Path:        "/api/v1/policy/sources/{id}/snapshots",
		Summary:     "Upload Policy Snapshot",
		Description: "Ingest document text as an immutable, content-hashed snapshot; split into clauses. Idempotent by content hash.",
		Tags:        []string{"Policy Hub"},
	}, s.UploadPolicySnapshot)
	huma.Register(s.api, huma.Operation{
		OperationID: "sync-policy-source",
		Method:      "POST",
		Path:        "/api/v1/policy/sources/{id}/sync",
		Summary:     "Sync Policy Source from a Connector",
		Description: "Pull the policy text from a URL (HTTP connector MVP) and ingest it as a snapshot. Idempotent — reports changed=false when content is unchanged.",
		Tags:        []string{"Policy Hub"},
	}, s.SyncPolicySource)
	huma.Register(s.api, huma.Operation{
		OperationID: "list-policy-snapshots",
		Method:      "GET",
		Path:        "/api/v1/policy/sources/{id}/snapshots",
		Summary:     "List Policy Snapshots",
		Tags:        []string{"Policy Hub"},
	}, s.ListPolicySnapshots)
	huma.Register(s.api, huma.Operation{
		OperationID: "list-policy-clauses",
		Method:      "GET",
		Path:        "/api/v1/policy/snapshots/{id}/clauses",
		Summary:     "List Policy Clauses",
		Tags:        []string{"Policy Hub"},
	}, s.ListPolicyClauses)
	huma.Register(s.api, huma.Operation{
		OperationID: "compile-policy-snapshot",
		Method:      "POST",
		Path:        "/api/v1/policy/snapshots/{id}/compile",
		Summary:     "Compile Snapshot into Draft Rules (AI)",
		Description: "AI-assisted rule authoring: proposes draft rules + Assure checks from a snapshot's clauses. Always draft/needs_clarification — never active. Blocks rather than guessing on ambiguity.",
		Tags:        []string{"Policy Hub"},
	}, s.CompilePolicySnapshot)
	huma.Register(s.api, huma.Operation{
		OperationID: "create-policy-rule",
		Method:      "POST",
		Path:        "/api/v1/policy/rules",
		Summary:     "Create Policy Rule (draft)",
		Description: "Create a draft rule from clauses. Always draft — never client-activated.",
		Tags:        []string{"Policy Hub"},
	}, s.CreatePolicyRule)
	huma.Register(s.api, huma.Operation{
		OperationID: "list-policy-rules",
		Method:      "GET",
		Path:        "/api/v1/policy/rules",
		Summary:     "List Policy Rules",
		Tags:        []string{"Policy Hub"},
	}, s.ListPolicyRules)
	huma.Register(s.api, huma.Operation{
		OperationID: "policy-impact",
		Method:      "POST",
		Path:        "/api/v1/policy/sources/{id}/impact",
		Summary:     "Policy-Change Impact",
		Description: "Diff two snapshots → changed clauses (material vs editorial) → affected rules → affected tests. Names exactly what to retest.",
		Tags:        []string{"Policy Hub"},
	}, s.PolicyImpact)
	huma.Register(s.api, huma.Operation{
		OperationID: "update-policy-rule",
		Method:      "PUT",
		Path:        "/api/v1/policy/rules/{id}",
		Summary:     "Correct a Policy Rule",
		Description: "Edit a rule's checks/name/severity during review. Editing invalidates approval — the rule returns to draft.",
		Tags:        []string{"Policy Hub"},
	}, s.UpdatePolicyRule)
	huma.Register(s.api, huma.Operation{
		OperationID: "set-policy-rule-status",
		Method:      "POST",
		Path:        "/api/v1/policy/rules/{id}/status",
		Summary:     "Advance Policy Rule Status",
		Description: "Move a rule through its lifecycle (draft → … → approved → active). Approval is a human action.",
		Tags:        []string{"Policy Hub"},
	}, s.SetPolicyRuleStatus)

	// === Cost proxy (Phase 4, plan §17.2) ===
	// Forwards to cost-api with S2S auth. assure-enterprise-mfe's
	// CostDashboardTab calls this; cost-api never sees a user JWT.
	huma.Register(s.api, huma.Operation{
		OperationID: "get-run-cost",
		Method:      "GET",
		Path:        "/api/v1/cost/runs/{run_id}",
		Summary:     "AI cost for a test run",
		Description: "Proxies to cost-api. Disabled with 503 when COST_API_S2S_TOKEN is unset.",
		Tags:        []string{"Cost"},
	}, s.GetRunCost)
}
