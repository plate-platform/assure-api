// DEPRECATED — Plan 03 Phase 2f.
//
// These AI-driven HTTP handlers depend on the legacy services.AIService and
// the agents/ package. The enterprise overlay will mount equivalent routes
// against drivers.Registry-backed providers. Kept here for one release while
// the enterprise route-mount seam lands.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/internal/costreporter"
	"github.com/plate-platform/assure-api/models"
	"github.com/plate-platform/assure-api/security"
	"github.com/plate-platform/assure-api/services"
)

// hasUIExecutor — Plan 03 Carry-over 1.
//
// Reports whether the server has *any* path to execute a UI test case: either
// the registry runner is enabled (and the scenario runner is built), or the
// legacy Browserbase service is configured. Used by handlers to pick the
// "mock" fallback only when nothing real is available.
func hasUIExecutor(m *services.Manager, tc *models.TestCase) bool {
	if m == nil {
		return false
	}
	if m.Browserbase != nil {
		return true
	}
	if m.Config != nil && m.Config.Execution.UseRegistryRunner &&
		m.ScenarioRunner != nil && m.ScenarioRunner.CanRunTestCase(tc) {
		return true
	}
	return false
}

// generateTestStepsViaRegistry — Plan 03 Carry-over 2.
//
// Routes test-step generation through drivers.Registry's AIProvider when one
// is registered, falling back to the legacy services.AIService otherwise.
// This is the wedge that lets the enterprise binary serve AI-generation
// without touching this OSS handler — once every AI method ai_handlers.go
// consumes has a drivers.AIProvider equivalent, this entire file can move.
func (s *Server) generateTestStepsViaRegistry(ctx context.Context, prompt, baseURL string, screenshot []byte) ([]models.TestStep, error) {
	// Prefer the registry path when an AIProvider is registered.
	if s.services.Drivers != nil && s.services.Drivers.HasAI() {
		provider, err := s.services.Drivers.AI("")
		if err == nil && provider != nil {
			steps, _, gErr := provider.GenerateTestSteps(ctx, drivers.GenerateRequest{
				Prompt:     prompt,
				BaseURL:    baseURL,
				Screenshot: screenshot,
			})
			if gErr == nil {
				return steps, nil
			}
			// Provider erred — log + fall through to legacy so callers still
			// get a response when both paths are wired.
			fmt.Printf("WARN: AIProvider %q GenerateTestSteps failed (%v) — falling back to legacy AIService\n", provider.Name(), gErr)
		}
	}
	if s.services.AI == nil {
		return nil, fmt.Errorf("AI not configured: register an AIProvider or set OpenAI/Anthropic/Gemini API key")
	}
	return s.services.AI.GenerateTestSteps(ctx, prompt, baseURL, screenshot)
}

// generateTestTitleViaRegistry — Plan 03 Carry-over 2.
//
// Routes test-title generation through drivers.Registry's AIProvider when one
// is registered, falling back to the legacy services.AIService.
func (s *Server) generateTestTitleViaRegistry(ctx context.Context, steps []models.TestStep) (string, error) {
	if s.services.Drivers != nil && s.services.Drivers.HasAI() {
		provider, err := s.services.Drivers.AI("")
		if err == nil && provider != nil {
			title, gErr := provider.GenerateTestTitle(ctx, steps)
			if gErr == nil {
				return title, nil
			}
			fmt.Printf("WARN: AIProvider %q GenerateTestTitle failed (%v) — falling back to legacy AIService\n", provider.Name(), gErr)
		}
	}
	if s.services.AI == nil {
		return "", fmt.Errorf("AI not configured")
	}
	return s.services.AI.GenerateTestTitle(ctx, steps)
}

// analyzeAppViaRegistry — Plan 03 Carry-over 2.
//
// Routes app analysis through drivers.Registry's AIProvider when one is
// registered, falling back to the legacy services.AIService.
func (s *Server) analyzeAppViaRegistry(ctx context.Context, url string, screenshot []byte, htmlContent string) ([]string, error) {
	if s.services.Drivers != nil && s.services.Drivers.HasAI() {
		provider, err := s.services.Drivers.AI("")
		if err == nil && provider != nil {
			suggestions, gErr := provider.AnalyzeApp(ctx, url, screenshot, htmlContent)
			if gErr == nil {
				return suggestions, nil
			}
			fmt.Printf("WARN: AIProvider %q AnalyzeApp failed (%v) — falling back to legacy AIService\n", provider.Name(), gErr)
		}
	}
	if s.services.AI == nil {
		return nil, fmt.Errorf("AI not configured")
	}
	return s.services.AI.AnalyzeApp(ctx, url, screenshot, htmlContent)
}

// chatViaRegistry — Plan 03 Carry-over 2.
//
// Routes generic chat through drivers.Registry's AIProvider when one is
// registered, falling back to the legacy services.AIService.
func (s *Server) chatViaRegistry(ctx context.Context, message, contextText string) (string, error) {
	if s.services.Drivers != nil && s.services.Drivers.HasAI() {
		provider, err := s.services.Drivers.AI("")
		if err == nil && provider != nil {
			resp, gErr := provider.Chat(ctx, message, contextText)
			if gErr == nil {
				return resp, nil
			}
			fmt.Printf("WARN: AIProvider %q Chat failed (%v) — falling back to legacy AIService\n", provider.Name(), gErr)
		}
	}
	if s.services.AI == nil {
		return "", fmt.Errorf("AI not configured")
	}
	return s.services.AI.Chat(ctx, message, contextText)
}

// generateScenarioTitle creates a clean title from description
func generateScenarioTitle(description string) string {
	title := strings.TrimSpace(description)

	// Capitalize first letter
	if len(title) > 0 {
		runes := []rune(title)
		runes[0] = unicode.ToUpper(runes[0])
		title = string(runes)
	}

	// Truncate if too long
	if len(title) > 80 {
		title = title[:77] + "..."
	}

	return title
}

// determinePriority assigns priority based on keywords in description
func determinePriority(description string) string {
	priority := "medium"
	descLower := strings.ToLower(description)

	// High priority: core flows, payment, booking, login, security
	if strings.Contains(descLower, "login") ||
		strings.Contains(descLower, "payment") ||
		strings.Contains(descLower, "book") ||
		strings.Contains(descLower, "checkout") ||
		strings.Contains(descLower, "security") ||
		strings.Contains(descLower, "authentication") ||
		strings.Contains(descLower, "cart") ||
		strings.Contains(descLower, "purchase") {
		priority = "high"
	}

	// Low priority: cosmetic, minor features, edge cases
	if strings.Contains(descLower, "language") ||
		strings.Contains(descLower, "promotional") ||
		strings.Contains(descLower, "help") ||
		strings.Contains(descLower, "faq") ||
		strings.Contains(descLower, "footer") ||
		strings.Contains(descLower, "cosmetic") {
		priority = "low"
	}

	return priority
}

// === AI Handlers ===
//
// Plan 03 final phase: GenerateTest, AnalyzeApp, and AIChat have physically
// moved to the enterprise repo at:
//
//	plate-platform-enterprise/apis/assure-enterprise/internal/api/ai_handlers.go
//
// Their routes (/api/v1/generate-test, /api/v1/analyze-app, /api/v1/ai-chat)
// are registered by the enterprise binary against this Server's huma.API.
// The OSS-only binary does NOT expose these routes — AI generation /
// analysis / chat are enterprise features.
//
// The OSS-side helpers below (generateTestStepsViaRegistry etc.) remain
// because scenario_handlers.go uses them for the create-scenario-from-
// description flow, which lives on every binary.
//
// ExecuteAutonomous stays here — see server.go for the rationale.

// CapturePageData captures a screenshot + HTML for a URL using a headless
// browser, unauthenticated. Retained for existing callers; delegates to
// CapturePageDataWithAuth.
func (s *Server) CapturePageData(ctx context.Context, url string) ([]byte, string, error) {
	screenshot, html, _, err := s.CapturePageDataWithAuth(ctx, url, nil, nil)
	return screenshot, html, err
}

// CapturePageDataWithAuth optionally runs a project's login sequence in the same
// browser session before navigating to url, so analyze/generate capture the
// authenticated app instead of the login screen. cfg==nil or disabled behaves
// like the old unauthenticated capture. The returned AuthResult lets callers
// flag login-page-only results. Captured HTML is sanitized before return.
func (s *Server) CapturePageDataWithAuth(ctx context.Context, url string, cfg *models.ProjectAuthConfig, vars map[string]string) ([]byte, string, models.AuthResult, error) {
	if s.services.Browserbase == nil {
		return nil, "", models.AuthResult{Status: models.AuthStatusNotConfigured}, fmt.Errorf("browser service not configured")
	}

	// Auth (login steps) can take up to its configured timeout; give the capture
	// context that plus headroom for navigation + screenshot.
	captureSeconds := 30
	if cfg.IsAuthEnabled() {
		captureSeconds = cfg.EffectiveTimeoutSeconds() + 30
	}
	captureCtx, cancel := context.WithTimeout(ctx, time.Duration(captureSeconds)*time.Second)
	defer cancel()

	// Use the configured default browser (local / cloud / headless) rather than
	// forcing "headless" — the latter requires remote_cdp_url, which is empty in
	// local/dev setups, so capture silently produced an empty page and the AI
	// only ever saw the URL (→ generic suggestions). The default resolves to
	// local Chrome here, which can reach 127.0.0.1 targets and ignores
	// self-signed certs.
	session, err := s.services.Browserbase.CreateSessionWithType(captureCtx, "")
	if err != nil {
		return nil, "", models.AuthResult{}, err
	}
	defer s.services.Browserbase.StopSession(session.ID)

	if err := s.services.Browserbase.ConnectToSession(captureCtx, session); err != nil {
		return nil, "", models.AuthResult{}, err
	}

	auth := models.AuthResult{Status: models.AuthStatusNotConfigured, CapturedSurface: models.AuthSurfacePublicPage}
	if cfg.IsAuthEnabled() {
		auth = s.services.Browserbase.ApplyAuth(captureCtx, session, cfg, vars)
	}

	var screenshot []byte
	var html string
	err = chromedp.Run(session.ChromeCtx,
		chromedp.Navigate(url),
		chromedp.WaitReady("body"),
		chromedp.CaptureScreenshot(&screenshot),
		chromedp.InnerHTML("html", &html),
	)

	html = security.SanitizeCapturedHTMLForAI(html)
	return screenshot, html, auth, err
}

type ExecuteAutonomousInput struct {
	Body struct {
		URL         string `json:"url,omitempty" doc:"Starting URL (optional if project_id provided)"`
		Goal        string `json:"goal" required:"true" doc:"Goal to achieve"`
		ProjectID   string `json:"project_id,omitempty" doc:"Project ID to get URL from and save results"`
		TestCaseID  string `json:"test_case_id,omitempty" doc:"Test case ID to update with generated steps"`
		ScenarioID  string `json:"scenario_id,omitempty" doc:"Layer 4: replay this scenario's frozen steps deterministically (no LLM) when they carry resolved handles"`
		MaxSteps    int    `json:"max_steps,omitempty" doc:"Maximum number of steps (default 20)"`
		BrowserType string `json:"browser_type,omitempty" doc:"Browser type: 'local' for Chromium, 'cloud' for Browserbase"`
	}
}

type ExecuteAutonomousOutput struct {
	Body struct {
		TestRun        models.TestRun       `json:"test_run"`
		GeneratedSteps []models.TestStep    `json:"generated_steps"`
		Scenario       *models.TestScenario `json:"scenario,omitempty"`
		BrowserSession struct {
			ID        string `json:"id,omitempty"`
			StreamURL string `json:"stream_url,omitempty"`
			Status    string `json:"status,omitempty"`
			IsLocal   bool   `json:"is_local,omitempty"`
		} `json:"browser_session,omitempty"`
	}
}

// executeReplay runs a frozen scenario through ReplayAutonomous (Layer 4 —
// deterministic, no LLM) in the same fire-and-poll shape as discovery: it
// creates the test run, returns immediately, and the background goroutine
// persists the final run plus any silently-healed handles back onto the
// scenario. PostState oracles are never overwritten here (Appendix D).
func (s *Server) executeReplay(ctx context.Context, scenario *models.TestScenario, browserType string) (*ExecuteAutonomousOutput, error) {
	var testRunID string
	if s.services.DB != nil {
		now := time.Now()
		initialRun := &models.TestRun{
			Status:        "running",
			Environment:   "autonomous",
			ExecutionMode: "replay",
			ProjectID:     scenario.ProjectID,
			ScenarioID:    scenario.ID,
			StartedAt:     &now,
			Results: map[string]interface{}{
				"goal":  scenario.Description,
				"mode":  "replay",
				"steps": []map[string]interface{}{},
			},
			TokenUsage: &models.TokenUsage{},
		}
		if err := s.services.DB.CreateTestRun(initialRun); err != nil {
			fmt.Printf("Warning: failed to create initial replay run: %v\n", err)
		} else {
			testRunID = initialRun.ID
			fmt.Printf("Created replay test run %s in 'running' state\n", testRunID)
		}
	}

	capturedTestRunID := testRunID
	scenarioCopy := *scenario
	// Deep-copy the steps: the goroutine's replay heals handles in place, and
	// the HTTP response below serializes the original scenario concurrently —
	// they must not share a backing array.
	scenarioCopy.GeneratedSteps = append([]models.TestStep(nil), scenarioCopy.GeneratedSteps...)
	scenarioCopy.TestSteps = append([]models.TestStep(nil), scenarioCopy.TestSteps...)
	go func() {
		bgCtx, cancelFn := context.WithCancel(context.Background())
		defer cancelFn()
		if capturedTestRunID != "" {
			s.runMu.Lock()
			s.runningTests[capturedTestRunID] = cancelFn
			s.runMu.Unlock()
			defer func() {
				s.runMu.Lock()
				delete(s.runningTests, capturedTestRunID)
				s.runMu.Unlock()
			}()
		}
		// Same auto-login context as discovery runs (Issue 2a).
		bgCtx = s.withProjectAuth(bgCtx, scenarioCopy.ProjectID)

		testRun, healedSteps, healedAny, err := s.services.Browserbase.ReplayAutonomous(bgCtx, &scenarioCopy, browserType, nil)
		if err != nil {
			fmt.Printf("Replay execution error: %v\n", err)
			if capturedTestRunID != "" && s.services.DB != nil {
				now := time.Now()
				_ = s.services.DB.UpdateTestRun(capturedTestRunID, &models.TestRun{
					Status: "failed", ErrorMessage: err.Error(), CompletedAt: &now,
				})
			}
			return
		}
		if capturedTestRunID != "" {
			testRun.ID = capturedTestRunID
		}
		now := time.Now()
		testRun.CompletedAt = &now
		if s.services.DB != nil {
			if capturedTestRunID != "" {
				if uErr := s.services.DB.UpdateTestRun(capturedTestRunID, testRun); uErr != nil {
					fmt.Printf("Warning: failed to persist replay run: %v\n", uErr)
				} else {
					fmt.Printf("Updated replay run %s with final results (Status: %s)\n", capturedTestRunID, testRun.Status)
				}
			}
			// Persist silently-healed handles (selector re-freeze only).
			// Re-fetch the scenario and patch ONLY the steps onto the full
			// object: UpdateTestScenario writes zero-valued fields verbatim, so
			// a steps-only partial struct would silently reset flags like
			// self_healing_enabled.
			if healedAny {
				fresh, gErr := s.services.DB.GetTestScenario(scenarioCopy.ID)
				if gErr != nil || fresh == nil {
					fmt.Printf("Warning: failed to reload scenario for re-freeze persist: %v\n", gErr)
				} else {
					fresh.GeneratedSteps = healedSteps
					fresh.TestSteps = healedSteps
					if uErr := s.services.DB.UpdateTestScenario(fresh.ID, fresh); uErr != nil {
						fmt.Printf("Warning: failed to persist re-frozen handles: %v\n", uErr)
					} else {
						fmt.Printf("Persisted re-frozen handles for scenario %s\n", fresh.ID)
					}
				}
			}
		}
	}()

	output := &ExecuteAutonomousOutput{}
	output.Body.TestRun = models.TestRun{
		ID:            testRunID,
		Status:        "running",
		Environment:   "autonomous",
		ExecutionMode: "replay",
		ScenarioID:    scenario.ID,
		Results:       map[string]interface{}{"goal": scenario.Description, "mode": "replay"},
	}
	output.Body.Scenario = scenario
	return output, nil
}

func (s *Server) ExecuteAutonomous(ctx context.Context, input *ExecuteAutonomousInput) (*ExecuteAutonomousOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	// ── Layer 4 routing: frozen scenario → deterministic replay (no LLM) ──
	// A scenario whose steps carry ResolvedHandle replays through
	// ReplayAutonomous; one without frozen steps falls back to discovery
	// below (its description becomes the goal when none was provided).
	if input.Body.ScenarioID != "" && s.services.DB != nil {
		scenario, err := s.services.DB.GetTestScenario(input.Body.ScenarioID)
		if err != nil || scenario == nil {
			return nil, fmt.Errorf("scenario not found: %w", err)
		}
		frozen := scenario.GeneratedSteps
		if len(frozen) == 0 {
			frozen = scenario.TestSteps
		}
		if services.HasFrozenSteps(frozen) {
			return s.executeReplay(ctx, scenario, input.Body.BrowserType)
		}
		fmt.Printf("Scenario %s has no frozen steps — falling back to autonomous discovery\n", scenario.ID)
		if input.Body.Goal == "" {
			input.Body.Goal = scenario.Description
		}
		if input.Body.ProjectID == "" {
			input.Body.ProjectID = scenario.ProjectID
		}
	}

	// Get URL from input or from project
	urlToExecute := input.Body.URL
	if urlToExecute == "" && input.Body.ProjectID != "" && s.services.DB != nil {
		project, err := s.services.DB.GetTestProject(input.Body.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("project not found: %w", err)
		}
		urlToExecute = project.BaseURL
	}

	if urlToExecute == "" {
		return nil, fmt.Errorf("no URL provided for execution")
	}

	maxSteps := input.Body.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 20
	}
	const AbsoluteMaxSteps = 50
	if maxSteps > AbsoluteMaxSteps {
		fmt.Printf("Warning: capping maxSteps from %d to %d\n", maxSteps, AbsoluteMaxSteps)
		maxSteps = AbsoluteMaxSteps
	}

	fmt.Printf("Starting AUTONOMOUS execution for goal: %s at URL: %s\n", input.Body.Goal, urlToExecute)

	// Create test run early so UI can show it's running
	var testRunID string
	var suiteID string
	if s.services.DB != nil {
		// Get suite ID if test case provided
		if input.Body.TestCaseID != "" {
			tc, err := s.services.DB.GetTestCase(input.Body.TestCaseID)
			if err == nil && tc != nil {
				suiteID = tc.SuiteID
			}
		}

		// Create initial test run
		now := time.Now()
		initialRun := &models.TestRun{
			Status:        "running",
			Environment:   "autonomous",
			ExecutionMode: "autonomous",
			SuiteID:       suiteID,
			ProjectID:     input.Body.ProjectID,
			TestCaseID:    input.Body.TestCaseID,
			StartedAt:     &now,
			Results: map[string]interface{}{
				"goal":         input.Body.Goal,
				"steps":        []map[string]interface{}{},
				"passed_steps": 0,
				"failed_steps": 0,
				"total_steps":  0,
			},
			TokenUsage: &models.TokenUsage{},
		}
		if err := s.services.DB.CreateTestRun(initialRun); err != nil {
			fmt.Printf("Warning: failed to create initial test run: %v\n", err)
		} else {
			testRunID = initialRun.ID
			fmt.Printf("Created test run %s in 'running' state\n", testRunID)
		}
	}

	// Capture values needed by the goroutine before returning
	browserType := input.Body.BrowserType
	goal := input.Body.Goal
	projectID := input.Body.ProjectID
	testCaseID := input.Body.TestCaseID
	capturedTestRunID := testRunID // Fix: Snapshot to avoid capturing mutable variable

	// Launch autonomous execution in background goroutine
	go func() {
		// Use a cancellable context (not the HTTP request context which will be cancelled on response)
		bgCtx, cancelFn := context.WithCancel(context.Background())
		defer cancelFn() // Fix: ensuring cancelFn is ALWAYS called regardless of early returns or testRunID presence

		// Register the cancel function so the stop API can cancel this test run
		if capturedTestRunID != "" {
			s.runMu.Lock()
			s.runningTests[capturedTestRunID] = cancelFn
			s.runMu.Unlock()

			// Cleanup: remove from map when goroutine finishes
			defer func() {
				s.runMu.Lock()
				delete(s.runningTests, capturedTestRunID)
				s.runMu.Unlock()
			}()
		}

		// Create callback to update test run as steps complete
		onStepComplete := func(action *models.AgentAction) {
			if capturedTestRunID != "" && s.services.DB != nil {
				// Fix: using a mutex to prevent race conditions during read-append-write
				s.runMu.Lock()
				defer s.runMu.Unlock()

				// Get current test run
				run, err := s.services.DB.GetTestRun(capturedTestRunID)
				if err != nil || run == nil {
					fmt.Printf("ERROR in onStepComplete: Failed to get test run %s: %v\n", capturedTestRunID, err)
					return
				}

				// Update results with new step
				if run.Results == nil {
					run.Results = make(map[string]interface{})
				}

				// Safe Type Assertion for steps
				var steps []map[string]interface{}
				if existingSteps, ok := run.Results["steps"].([]map[string]interface{}); ok {
					steps = existingSteps
				} else if existingRaw, ok := run.Results["steps"].([]interface{}); ok {
					for _, item := range existingRaw {
						if m, ok := item.(map[string]interface{}); ok {
							steps = append(steps, m)
						}
					}
				}

				stepResult := map[string]interface{}{
					"step_number": action.StepNumber,
					"action":      action.Action,
					"target":      action.Target,
					"value":       action.Value,
					"reasoning":   action.Reasoning,
					"description": action.Description,
					"status":      "passed",
				}
				if !action.Success {
					stepResult["status"] = "failed"
					stepResult["error"] = action.Error
				}

				steps = append(steps, stepResult)
				run.Results["steps"] = steps
				run.Results["total_steps"] = len(steps)

				// Count statuses correctly
				passed := 0
				failed := 0
				for _, step := range steps {
					if status, ok := step["status"].(string); ok {
						switch status {
						case "passed", "healed":
							passed++
						case "failed":
							failed++
						}
					}
				}
				run.Results["passed_steps"] = passed
				run.Results["failed_steps"] = failed

				// Update test run in DB
				s.services.DB.UpdateTestRun(capturedTestRunID, run)
				fmt.Printf("Updated test run %s with step %d (status: %s)\n", capturedTestRunID, action.StepNumber, stepResult["status"])

				// Publish SSE event for real-time UI updates
				s.sseHub.Publish(SSEEvent{
					Type:  "step_complete",
					RunID: capturedTestRunID,
					Data: map[string]interface{}{
						"step":         stepResult,
						"total_steps":  len(steps),
						"passed_steps": passed,
						"failed_steps": failed,
						"status":       "running",
					},
				})
			}
		}

		// Cost attribution (Phase 7.5 review). Tag the goroutine ctx so every
		// AIService method invoked downstream inherits project_id + run_id
		// via the context value chain. Submodule is stamped by each
		// AIService method itself (see services/cost_context.go).
		bgCtx = costreporter.NewContext(bgCtx, costreporter.CostContext{
			ProjectID: projectID,
			RunID:     capturedTestRunID,
		})
		// Auto-login for login-gated projects (Issue 2a) — autopilot/autonomous
		// runs authenticate before the loop, same as deterministic test runs.
		bgCtx = s.withProjectAuth(bgCtx, projectID)

		testRun, steps, err := s.services.Browserbase.ExecuteAutonomously(bgCtx, urlToExecute, goal, maxSteps, browserType, onStepComplete)
		if err != nil {
			fmt.Printf("Autonomous execution error: %v\n", err)
			// Update test run to failed
			if capturedTestRunID != "" && s.services.DB != nil {
				failedRun := &models.TestRun{
					Status:       "failed",
					ErrorMessage: err.Error(),
				}
				s.services.DB.UpdateTestRun(capturedTestRunID, failedRun)
			}
			// Notify SSE subscribers of failure
			if capturedTestRunID != "" {
				s.sseHub.Publish(SSEEvent{
					Type:  "run_failed",
					RunID: capturedTestRunID,
					Data: map[string]interface{}{
						"status": "failed",
						"error":  err.Error(),
					},
				})
			}
			return
		}

		// IMMEDIATELY update DB status so the UI stops showing "running"
		// This must happen before any slow operations (scenario creation, summary generation)
		// CRITICAL: Use time.Sleep (NOT bgCtx) for retry delays — we MUST persist final
		// status even if the context was cancelled (e.g. user clicked Stop).
		//
		// IMPORTANT: Strip screenshots from the immediate status payload.
		// The full results with screenshots can be several MB, causing Supabase timeouts.
		// The lightweight status-only update MUST succeed. Full data goes in the final update.
		if capturedTestRunID != "" && s.services.DB != nil {
			now := time.Now()

			// Build lightweight results (steps without screenshots)
			lightResults := make(map[string]interface{})
			for k, v := range testRun.Results {
				if k == "steps" {
					// Strip screenshots from steps for the lightweight update
					if rawSteps, ok := v.([]map[string]interface{}); ok {
						cleanSteps := make([]map[string]interface{}, len(rawSteps))
						for i, step := range rawSteps {
							cleanStep := make(map[string]interface{})
							for sk, sv := range step {
								if sk != "screenshot" {
									cleanStep[sk] = sv
								}
							}
							cleanSteps[i] = cleanStep
						}
						lightResults[k] = cleanSteps
					} else {
						lightResults[k] = v // fallback: include as-is
					}
				} else {
					lightResults[k] = v
				}
			}

			immediateUpdate := &models.TestRun{
				Status:      testRun.Status,
				Results:     lightResults,
				CompletedAt: &now,
			}
			var updateErr error
			for attempt := 1; attempt <= 5; attempt++ {
				updateErr = s.services.DB.UpdateTestRun(capturedTestRunID, immediateUpdate)
				if updateErr == nil {
					fmt.Printf("✓ Test run %s status updated to '%s' immediately\n", capturedTestRunID, testRun.Status)
					break
				}
				fmt.Printf("⚠️  Attempt %d/5: failed to update test run status: %v\n", attempt, updateErr)
				if attempt < 5 {
					retryDelay := time.Duration(attempt*2) * time.Second
					fmt.Printf("   Retrying in %v...\n", retryDelay)
					time.Sleep(retryDelay) // Do NOT use bgCtx here — must persist regardless
				}
			}
			if updateErr != nil {
				fmt.Printf("❌ CRITICAL: Could not update test run %s status to '%s' after 5 attempts. Run will remain as 'running' until server restart cleanup.\n", capturedTestRunID, testRun.Status)
			}

			// ALWAYS publish SSE event for run completion — even if DB update failed.
			// This ensures the frontend gets notified in real-time regardless of DB state.
			eventType := "run_complete"
			if testRun.Status == "failed" {
				eventType = "run_failed"
			} else if testRun.Status == "cancelled" {
				eventType = "run_cancelled"
			}
			s.sseHub.Publish(SSEEvent{
				Type:  eventType,
				RunID: capturedTestRunID,
				Data: map[string]interface{}{
					"status":       testRun.Status,
					"completed_at": now.Format(time.RFC3339),
				},
			})
		}

		// Use the ID we created earlier
		if capturedTestRunID != "" {
			testRun.ID = capturedTestRunID
		}

		fmt.Printf("ExecuteAutonomous completed with %d steps\n", len(steps))
		for i, step := range steps {
			fmt.Printf("  Step %d: action=%s, desc=%s, selector=%s, status=%s\n",
				i+1, step.Action, step.Description, step.Selector, step.Status)
		}

		// Save scenario and test run to database
		if s.services.DB != nil {
			if projectID != "" {
				// Create a new scenario with the generated steps
				newScenario := &models.TestScenario{
					ProjectID:      projectID,
					Name:           generateScenarioTitle(goal),
					Description:    goal,
					Status:         testRun.Status,
					GeneratedSteps: steps,
					TestSteps:      steps,
					TestData:       models.TestData{"priority": "medium"},
				}

				if err := s.services.DB.CreateTestScenario(newScenario); err != nil {
					fmt.Printf("Warning: failed to save generated scenario: %v\n", err)
				} else {
					testRun.ScenarioID = newScenario.ID
					fmt.Printf("Created scenario %s with %d autonomous steps\n", newScenario.ID, len(steps))
				}

				// Link to SuiteID if executing a specific Test Case
				if testCaseID != "" {
					tc, err := s.services.DB.GetTestCase(testCaseID)
					if err == nil && tc != nil {
						testRun.SuiteID = tc.SuiteID
						fmt.Printf("Linked TestRun to SuiteID: %s\n", tc.SuiteID)
					} else {
						fmt.Printf("Warning: failed to get test case for suite linkage: %v\n", err)
					}
				}

				// Update test case with generated steps if test_case_id provided
				if testCaseID != "" {
					updateTC := &models.TestCase{
						Steps:  steps,
						Status: testRun.Status,
					}
					if err := s.services.DB.UpdateTestCase(testCaseID, updateTC); err != nil {
						fmt.Printf("Warning: failed to update test case with steps: %v\n", err)
					} else {
						fmt.Printf("Updated test case %s with %d steps\n", testCaseID, len(steps))
					}
				}
			}

			// Update the test run with final data (whether we created a scenario or not)
			// Use retry logic — this is the final chance to persist data
			if capturedTestRunID != "" {
				var finalErr error
				for attempt := 1; attempt <= 3; attempt++ {
					finalErr = s.services.DB.UpdateTestRun(capturedTestRunID, testRun)
					if finalErr == nil {
						fmt.Printf("Updated test run %s with final results (Status: %s)\n", capturedTestRunID, testRun.Status)
						break
					}
					fmt.Printf("⚠️  Final update attempt %d/3 failed: %v\n", attempt, finalErr)
					if attempt < 3 {
						time.Sleep(time.Duration(attempt*2) * time.Second)
					}
				}
				if finalErr != nil {
					fmt.Printf("❌ Final update for test run %s completely failed: %v\n", capturedTestRunID, finalErr)
				}
			}
		}
	}()

	// Return immediately with test run ID so frontend can start polling
	output := &ExecuteAutonomousOutput{}
	output.Body.TestRun = models.TestRun{
		ID:            testRunID,
		Status:        "running",
		Environment:   "autonomous",
		ExecutionMode: "autonomous",
		Results: map[string]interface{}{
			"goal":         input.Body.Goal,
			"steps":        []map[string]interface{}{},
			"passed_steps": 0,
			"failed_steps": 0,
			"total_steps":  0,
		},
	}
	output.Body.BrowserSession.IsLocal = browserType == "local" || browserType == ""
	output.Body.BrowserSession.Status = "running"

	fmt.Printf("Returning test run %s immediately, execution continues in background\n", testRunID)
	return output, nil
}

// === Recording Handlers ===

type StartRecordingInput struct {
	Body struct {
		ProjectID string `json:"project_id,omitempty" doc:"Project ID to associate recording with"`
		URL       string `json:"url" required:"true" doc:"URL to start recording at"`
	}
}

type StartRecordingOutput struct {
	Body struct {
		SessionID string `json:"session_id"`
		LiveURL   string `json:"live_url"`
	}
}

func (s *Server) StartRecording(ctx context.Context, input *StartRecordingInput) (*StartRecordingOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	sessionID, liveURL, err := s.services.Recorder.StartRecording(ctx, input.Body.ProjectID, input.Body.URL)
	if err != nil {
		return nil, err
	}

	output := &StartRecordingOutput{}
	output.Body.SessionID = sessionID
	output.Body.LiveURL = liveURL
	return output, nil
}

// StartRecordingOnSessionInput starts recording on an existing browser session
type StartRecordingOnSessionInput struct {
	SessionID string `path:"sessionId" doc:"Existing browser session ID to record on"`
	Body      struct {
		ProjectID string `json:"project_id,omitempty" doc:"Project ID to associate recording with"`
	}
}

type StartRecordingOnSessionOutput struct {
	Body struct {
		SessionID string `json:"session_id"`
	}
}

func (s *Server) StartRecordingOnSession(ctx context.Context, input *StartRecordingOnSessionInput) (*StartRecordingOnSessionOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	err := s.services.Recorder.StartRecordingOnSession(ctx, input.SessionID, input.Body.ProjectID)
	if err != nil {
		return nil, err
	}

	output := &StartRecordingOnSessionOutput{}
	output.Body.SessionID = input.SessionID
	return output, nil
}

// StopRecordingOnSessionInput stops recording but keeps the browser session alive
type StopRecordingOnSessionInput struct {
	SessionID string `path:"sessionId" doc:"Recording session ID"`
}

type StopRecordingOnSessionOutput struct {
	Body struct {
		Steps []models.TestStep `json:"steps"`
	}
}

func (s *Server) StopRecordingOnSession(ctx context.Context, input *StopRecordingOnSessionInput) (*StopRecordingOnSessionOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	steps, err := s.services.Recorder.StopRecordingOnly(input.SessionID)
	if err != nil {
		return nil, err
	}

	output := &StopRecordingOnSessionOutput{}
	output.Body.Steps = steps
	return output, nil
}

type StopRecordingInput struct {
	SessionID string `path:"sessionId" doc:"Recording session ID"`
}

type StopRecordingOutput struct {
	Body struct {
		Steps []models.TestStep `json:"steps"`
	}
}

func (s *Server) StopRecording(ctx context.Context, input *StopRecordingInput) (*StopRecordingOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	steps, err := s.services.Recorder.StopRecording(input.SessionID)
	if err != nil {
		return nil, err
	}

	output := &StopRecordingOutput{}
	output.Body.Steps = steps
	return output, nil
}

// PollRecordingActionsInput for polling captured actions from an active recording session
type PollRecordingActionsInput struct {
	SessionID string `path:"sessionId" doc:"Recording session ID"`
}

// PollRecordingActionsOutput returns newly captured actions
type PollRecordingActionsOutput struct {
	Body struct {
		Actions []RecordedActionDTO `json:"actions"`
	}
}

// RecordedActionDTO is the JSON-friendly representation of a recorded action
type RecordedActionDTO struct {
	Action      string `json:"action"`
	Selector    string `json:"selector"`
	Target      string `json:"target"`
	Value       string `json:"value"`
	Description string `json:"description"`
	Timestamp   string `json:"timestamp"`
}

func (s *Server) PollRecordingActions(ctx context.Context, input *PollRecordingActionsInput) (*PollRecordingActionsOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	events, err := s.services.Recorder.PollRecordedActions(input.SessionID)
	if err != nil {
		return nil, err
	}

	output := &PollRecordingActionsOutput{}
	for _, ev := range events {
		desc := ""
		if ev.Metadata != nil {
			if d, ok := ev.Metadata["description"].(string); ok {
				desc = d
			}
		}
		output.Body.Actions = append(output.Body.Actions, RecordedActionDTO{
			Action:      ev.Type,
			Selector:    ev.Selector,
			Target:      ev.URL,
			Value:       ev.Value,
			Description: desc,
			Timestamp:   ev.Timestamp.Format(time.RFC3339Nano),
		})
	}

	return output, nil
}

// === Browser Session Handlers ===

type StartBrowserSessionInput struct {
	Body struct {
		URL string `json:"url,omitempty" doc:"Optional URL to navigate to"`
	}
}

type StartBrowserSessionOutput struct {
	Body struct {
		SessionID string `json:"session_id"`
		LiveURL   string `json:"live_url"`
	}
}

func (s *Server) StartBrowserSession(ctx context.Context, input *StartBrowserSessionInput) (*StartBrowserSessionOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	session, err := s.services.Browserbase.CreateSession(ctx)
	if err != nil {
		return nil, err
	}

	output := &StartBrowserSessionOutput{}
	output.Body.SessionID = session.ID
	output.Body.LiveURL = session.LiveViewURL
	return output, nil
}

type StopBrowserSessionInput struct {
	Body struct {
		SessionID string `json:"session_id" required:"true" doc:"Session ID to stop"`
	}
}

type StopBrowserSessionOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) StopBrowserSession(ctx context.Context, input *StopBrowserSessionInput) (*StopBrowserSessionOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	if err := s.services.Browserbase.StopSession(input.Body.SessionID); err != nil {
		return nil, err
	}

	output := &StopBrowserSessionOutput{}
	output.Body.Success = true
	return output, nil
}

type StopBrowserSessionByIDInput struct {
	ID string `path:"id" required:"true" doc:"Session ID to stop"`
}

type StopBrowserSessionByIDOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) StopBrowserSessionByID(ctx context.Context, input *StopBrowserSessionByIDInput) (*StopBrowserSessionByIDOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	if err := s.services.Browserbase.StopSession(input.ID); err != nil {
		return nil, err
	}

	output := &StopBrowserSessionByIDOutput{}
	output.Body.Success = true
	return output, nil
}

// === Element Picker Handlers ===

type StartPickElementInput struct {
	ID string `path:"id" doc:"Browser session ID"`
}

type StartPickElementOutput struct {
	Body struct {
		Status string `json:"status"`
	}
}

func (s *Server) StartPickElement(ctx context.Context, input *StartPickElementInput) (*StartPickElementOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	session, ok := s.services.Browserbase.GetSession(input.ID)
	if !ok {
		return nil, fmt.Errorf("session not found: %s", input.ID)
	}

	var result string
	if err := chromedp.Run(session.ChromeCtx, chromedp.Evaluate(services.JS_PICK_ELEMENT_START, &result)); err != nil {
		return nil, fmt.Errorf("failed to start element picker: %w", err)
	}
	fmt.Printf("[PickElement] Start result: %q\n", result)

	output := &StartPickElementOutput{}
	output.Body.Status = "picking"
	return output, nil
}

type PollPickElementInput struct {
	ID string `path:"id" doc:"Browser session ID"`
}

type PollPickElementOutput struct {
	Body struct {
		Status    string `json:"status"`
		Selector  string `json:"selector,omitempty"`
		CometID   string `json:"comet_id,omitempty"`
		Tag       string `json:"tag,omitempty"`
		Text      string `json:"text,omitempty"`
		AriaLabel string `json:"aria_label,omitempty"`
	}
}

func (s *Server) PollPickElement(ctx context.Context, input *PollPickElementInput) (*PollPickElementOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	session, ok := s.services.Browserbase.GetSession(input.ID)
	if !ok {
		return nil, fmt.Errorf("session not found: %s", input.ID)
	}

	// Use a more robust check — evaluate and get raw interface
	var rawResult interface{}
	if err := chromedp.Run(session.ChromeCtx, chromedp.Evaluate(services.JS_PICK_ELEMENT_POLL, &rawResult)); err != nil {
		fmt.Printf("[PickElement] Poll error: %v\n", err)
		return nil, fmt.Errorf("failed to poll element picker: %w", err)
	}

	output := &PollPickElementOutput{}

	// Handle various return types from chromedp
	var jsonStr string
	switch v := rawResult.(type) {
	case string:
		jsonStr = v
	case map[string]interface{}:
		// chromedp may return parsed object directly
		if b, err := json.Marshal(v); err == nil {
			jsonStr = string(b)
		}
	case nil:
		jsonStr = ""
	default:
		fmt.Printf("[PickElement] Poll unexpected type: %T = %v\n", rawResult, rawResult)
		jsonStr = ""
	}

	if jsonStr == "" {
		output.Body.Status = "picking"
		return output, nil
	}

	fmt.Printf("[PickElement] Poll got data: %s\n", jsonStr)
	output.Body.Status = "picked"
	// Parse the JSON result
	var picked struct {
		Selector  string `json:"selector"`
		CometID   string `json:"comet_id"`
		Tag       string `json:"tag"`
		Text      string `json:"text"`
		AriaLabel string `json:"aria_label"`
	}
	if err := json.Unmarshal([]byte(jsonStr), &picked); err == nil {
		output.Body.Selector = picked.Selector
		output.Body.CometID = picked.CometID
		output.Body.Tag = picked.Tag
		output.Body.Text = picked.Text
		output.Body.AriaLabel = picked.AriaLabel
	}

	return output, nil
}

type StopPickElementInput struct {
	ID string `path:"id" doc:"Browser session ID"`
}

type StopPickElementOutput struct {
	Body struct {
		Status string `json:"status"`
	}
}

func (s *Server) StopPickElement(ctx context.Context, input *StopPickElementInput) (*StopPickElementOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	session, ok := s.services.Browserbase.GetSession(input.ID)
	if !ok {
		return nil, fmt.Errorf("session not found: %s", input.ID)
	}

	var result string
	chromedp.Run(session.ChromeCtx, chromedp.Evaluate(services.JS_PICK_ELEMENT_STOP, &result))

	output := &StopPickElementOutput{}
	output.Body.Status = "stopped"
	return output, nil
}

// === Stop Test Run Handler ===

type StopTestRunInput struct {
	ID string `path:"id" doc:"Test run ID to stop"`
}

type StopTestRunOutput struct {
	Body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
}

func (s *Server) StopTestRun(ctx context.Context, input *StopTestRunInput) (*StopTestRunOutput, error) {
	fmt.Printf("🛑 StopTestRun API called for run: %s\n", input.ID)

	s.runMu.Lock()
	cancelFn, exists := s.runningTests[input.ID]
	if exists {
		cancelFn()
		delete(s.runningTests, input.ID)
		fmt.Printf("🛑 Cancelled context for test run %s\n", input.ID)
	} else {
		fmt.Printf("⚠️  Test run %s not found in active runs map\n", input.ID)
	}
	s.runMu.Unlock()

	// Update test run status in DB regardless
	if s.services.DB != nil {
		run, err := s.services.DB.GetTestRun(input.ID)
		if err == nil && run != nil && (run.Status == "running" || run.Status == "pending") {
			run.Status = "cancelled"
			now := time.Now()
			run.CompletedAt = &now
			s.services.DB.UpdateTestRun(input.ID, run)
			fmt.Printf("🛑 Test run %s marked as cancelled in DB\n", input.ID)
		}
	}

	output := &StopTestRunOutput{}
	output.Body.Success = true
	if exists {
		output.Body.Message = "Test run cancelled successfully"
	} else {
		output.Body.Message = "Test run not found in active runs (may have already completed)"
	}
	return output, nil
}

// === RAG Source Handlers ===

type ListRAGSourcesInput struct {
	ProjectID string `query:"project_id" required:"true" doc:"Project ID to filter RAG sources"`
}

type ListRAGSourcesOutput struct {
	Body []models.RAGSource
}

func (s *Server) ListRAGSources(ctx context.Context, input *ListRAGSourcesInput) (*ListRAGSourcesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	sources, err := s.services.DB.ListRAGSources(input.ProjectID)
	if err != nil {
		return nil, err
	}

	return &ListRAGSourcesOutput{Body: sources}, nil
}

type CreateRAGSourceInput struct {
	Body struct {
		ProjectID string `json:"project_id" required:"true"`
		Type      string `json:"type" required:"true" doc:"Source type (url, file, text)"`
		Name      string `json:"name" required:"true"`
		URL       string `json:"url,omitempty"`
		Content   string `json:"content,omitempty"`
	}
}

type CreateRAGSourceOutput struct {
	Body models.RAGSource
}

func (s *Server) CreateRAGSource(ctx context.Context, input *CreateRAGSourceInput) (*CreateRAGSourceOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	source := &models.RAGSource{
		ProjectID: input.Body.ProjectID,
		Type:      input.Body.Type,
		Name:      input.Body.Name,
		URL:       input.Body.URL,
		Content:   input.Body.Content,
		Status:    "pending",
	}

	if err := s.services.DB.CreateRAGSource(source); err != nil {
		return nil, err
	}

	return &CreateRAGSourceOutput{Body: *source}, nil
}

type DeleteRAGSourceInput struct {
	ID string `path:"id" doc:"RAG source ID"`
}

type DeleteRAGSourceOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) DeleteRAGSource(ctx context.Context, input *DeleteRAGSourceInput) (*DeleteRAGSourceOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	if err := s.services.DB.DeleteRAGSource(input.ID); err != nil {
		return nil, err
	}

	output := &DeleteRAGSourceOutput{}
	output.Body.Success = true
	return output, nil
}
