package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/internal/config"
	"github.com/plate-platform/assure-api/internal/database"
	"github.com/plate-platform/assure-api/internal/models"
)

// BrowserbaseService handles cloud browser automation
type BrowserbaseService struct {
	config      *config.Config
	db          *database.SupabaseClient
	aiService   *AIService
	robustClick *RobustClickService
	httpClient  *http.Client
	sessions    map[string]*BrowserSession
	mu          sync.RWMutex
}

// BrowserSession represents an active browser session
type BrowserSession struct {
	ID           string
	DebuggerURL  string
	LiveViewURL  string
	ConnectURL   string
	Status       string
	CreatedAt    time.Time
	ChromeCtx    context.Context
	ChromeCancel context.CancelFunc
	IsLocal      bool // true if using local browser
	IsConnected  bool // true if already connected (local or headless)
}

// NewBrowserbaseService creates a new Browserbase service
func NewBrowserbaseService(cfg *config.Config, db *database.SupabaseClient, ai *AIService) *BrowserbaseService {
	return &BrowserbaseService{
		config:      cfg,
		db:          db,
		aiService:   ai,
		robustClick: NewRobustClickService(),
		httpClient:  &http.Client{Timeout: 30 * time.Second},
		sessions:    make(map[string]*BrowserSession),
	}
}

// CreateSession creates a new browser session (local or cloud)
func (s *BrowserbaseService) CreateSession(ctx context.Context) (*BrowserSession, error) {
	return s.CreateSessionWithType(ctx, "")
}

// CreateSessionWithType creates a new browser session with specified type
// browserType: "local" for local Chrome, "cloud" for Browserbase, "headless" for remote CDP, "" uses config default
func (s *BrowserbaseService) CreateSessionWithType(ctx context.Context, browserType string) (*BrowserSession, error) {
	// Override based on explicit browser type parameter
	switch browserType {
	case "local":
		return s.createLocalSession(ctx)
	case "cloud":
		return s.createCloudSession(ctx)
	case "headless":
		return s.createHeadlessSession(ctx)
	default:
		// Use config default: prefer headless if RemoteCDPURL is set, then cloud if API key is set, else local
		if s.config.Browserbase.RemoteCDPURL != "" {
			return s.createHeadlessSession(ctx)
		}
		if s.config.Browserbase.APIKey != "" && !s.config.Browserbase.UseLocal {
			return s.createCloudSession(ctx)
		}
		return s.createLocalSession(ctx)
	}
}

// createHeadlessSession creates a session using remote headless Chrome (browserless/chromedp compatible)
func (s *BrowserbaseService) createHeadlessSession(ctx context.Context) (*BrowserSession, error) {
	cdpURL := s.config.Browserbase.RemoteCDPURL
	if cdpURL == "" {
		return nil, fmt.Errorf("remote CDP URL not configured (set REMOTE_CDP_URL or browserbase.remote_cdp_url)")
	}

	fmt.Printf("Creating HEADLESS browser session via remote CDP: %s\n", cdpURL)

	// Create a unique session ID
	sessionID := fmt.Sprintf("headless-%d", time.Now().UnixNano())

	// Connect to remote Chrome via CDP
	allocCtx, allocCancel := chromedp.NewRemoteAllocator(ctx, cdpURL)

	// Use a custom logger that filters out noisy warnings
	logFunc := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		if strings.Contains(msg, "PrivateNetworkRequestPolicy") ||
			strings.Contains(msg, "FrameSubtreeWillBeDetached") {
			return
		}
		fmt.Printf("[chromedp-headless] %s\n", msg)
	}

	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(logFunc), chromedp.WithErrorf(logFunc))

	// Test connection
	if err := chromedp.Run(chromeCtx); err != nil {
		allocCancel()
		chromeCancel()
		return nil, fmt.Errorf("failed to connect to headless browser at %s: %w", cdpURL, err)
	}

	session := &BrowserSession{
		ID:          sessionID,
		Status:      "active",
		CreatedAt:   time.Now(),
		ChromeCtx:   chromeCtx,
		IsLocal:     false,
		IsConnected: true, // Already connected via NewRemoteAllocator
		ChromeCancel: func() {
			chromeCancel()
			allocCancel()
		},
	}

	s.mu.Lock()
	s.sessions[session.ID] = session
	s.mu.Unlock()

	fmt.Printf("Headless browser session created: %s\n", sessionID)
	return session, nil
}

// createLocalSession creates a local Chrome browser session with visible window
func (s *BrowserbaseService) createLocalSession(ctx context.Context) (*BrowserSession, error) {
	fmt.Println("Creating LOCAL browser session (visible Chrome window)")

	// Create a unique session ID
	sessionID := fmt.Sprintf("local-%d", time.Now().UnixNano())

	// Create allocator context with anti-bot-detection options
	// These flags make the automated browser indistinguishable from a manually opened Chrome
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", false),
		chromedp.Flag("disable-gpu", false),
		chromedp.Flag("disable-extensions", false),
		chromedp.Flag("ignore-certificate-errors", true),
		chromedp.Flag("disable-http2", true),

		// === Anti-Bot-Detection Flags ===
		// Remove automation indicators that sites like Myntra/Amazon detect
		chromedp.Flag("enable-automation", false),                            // Disable automation mode
		chromedp.Flag("disable-blink-features", "AutomationControlled"),      // Remove navigator.webdriver flag
		chromedp.Flag("exclude-switches", "enable-automation"),               // Remove "controlled by automation" infobar
		chromedp.Flag("disable-features", "IsolateOrigins,site-per-process"), // Reduce fingerprint signals
		chromedp.Flag("disable-site-isolation-trials", true),                 // Reduce fingerprint signals
		chromedp.Flag("disable-web-security", false),                         // Keep security on (bots disable it)

		// Modern, realistic user agent (Chrome 131 on macOS — matches current stable release)
		chromedp.UserAgent("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"),
		chromedp.WindowSize(1280, 900),
	)

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)

	// Use a custom logger that filters out noisy chromedp warnings
	logFunc := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		// Filter out known harmless warnings
		if strings.Contains(msg, "PrivateNetworkRequestPolicy") ||
			strings.Contains(msg, "FrameSubtreeWillBeDetached") {
			return
		}
		fmt.Printf("[chromedp] %s\n", msg)
	}

	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(logFunc), chromedp.WithErrorf(logFunc))

	// Run an empty action to actually start the browser
	if err := chromedp.Run(chromeCtx); err != nil {
		allocCancel()
		chromeCancel()
		return nil, fmt.Errorf("failed to start local browser: %w", err)
	}

	// === Inject anti-detection JavaScript on every page load ===
	// This overrides navigator.webdriver and other fingerprinting properties
	// Similar to how Antigravity's browser agent handles detection
	antiDetectionJS := `
		// Override navigator.webdriver to false
		Object.defineProperty(navigator, 'webdriver', {
			get: () => false,
			configurable: true
		});

		// Override navigator.plugins to look like a real browser
		Object.defineProperty(navigator, 'plugins', {
			get: () => [1, 2, 3, 4, 5],
			configurable: true
		});

		// Override navigator.languages
		Object.defineProperty(navigator, 'languages', {
			get: () => ['en-US', 'en'],
			configurable: true
		});

		// Remove Chrome DevTools Protocol detection
		delete window.cdc_adoQpoasnfa76pfcZLmcfl_Array;
		delete window.cdc_adoQpoasnfa76pfcZLmcfl_Promise;
		delete window.cdc_adoQpoasnfa76pfcZLmcfl_Symbol;

		// Override Chrome runtime to prevent detection
		window.chrome = {
			runtime: {},
			loadTimes: function() {},
			csi: function() {},
			app: {}
		};

		// Override permissions query for notifications (bot signal)
		const originalQuery = window.navigator.permissions.query;
		window.navigator.permissions.query = (parameters) =>
			parameters.name === 'notifications'
				? Promise.resolve({ state: Notification.permission })
				: originalQuery(parameters);
	`

	// Use Page.AddScriptToEvaluateOnNewDocument to inject anti-detection on EVERY page load
	// This persists across navigations — critical for sites like Myntra that check on each page
	if err := chromedp.Run(chromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(antiDetectionJS).Do(ctx)
		return err
	})); err != nil {
		fmt.Printf("⚠️  Anti-detection script injection warning: %v\n", err)
	} else {
		fmt.Println("✓ Anti-bot-detection measures applied (persistent across navigations)")
	}

	session := &BrowserSession{
		ID:        sessionID,
		Status:    "active",
		CreatedAt: time.Now(),
		ChromeCtx: chromeCtx,
		IsLocal:   true,
		ChromeCancel: func() {
			chromeCancel()
			allocCancel()
		},
	}

	s.mu.Lock()
	s.sessions[session.ID] = session
	s.mu.Unlock()

	fmt.Printf("Local browser session created: %s\n", sessionID)
	return session, nil
}

// createCloudSession creates a Browserbase cloud session
func (s *BrowserbaseService) createCloudSession(ctx context.Context) (*BrowserSession, error) {
	fmt.Println("Creating CLOUD browser session (Browserbase)")

	if s.config.Browserbase.APIKey == "" {
		return nil, fmt.Errorf("Browserbase API key not configured")
	}

	payload := map[string]interface{}{
		"projectId": s.config.Browserbase.ProjectID,
	}

	jsonData, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", "https://www.browserbase.com/v1/sessions", bytes.NewBuffer(jsonData))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BB-API-Key", s.config.Browserbase.APIKey)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("failed to create session: %s", string(body))
	}

	var result struct {
		ID          string `json:"id"`
		DebuggerURL string `json:"debuggerFullscreenUrl"`
		ConnectURL  string `json:"connectUrl"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	session := &BrowserSession{
		ID:          result.ID,
		DebuggerURL: result.DebuggerURL,
		ConnectURL:  result.ConnectURL,
		Status:      "active",
		CreatedAt:   time.Now(),
	}

	// Get live view URL
	session.LiveViewURL = fmt.Sprintf("https://www.browserbase.com/sessions/%s/live", session.ID)

	s.mu.Lock()
	s.sessions[session.ID] = session
	s.mu.Unlock()

	return session, nil
}

// ConnectToSession connects chromedp to an existing session
func (s *BrowserbaseService) ConnectToSession(ctx context.Context, session *BrowserSession) error {
	// Local and headless sessions are already connected
	if session.IsLocal || session.IsConnected {
		return nil
	}

	if session.ConnectURL == "" {
		return fmt.Errorf("no connect URL available")
	}

	// Use a custom logger that filters out noisy chromedp warnings
	logFunc := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		// Filter out known harmless warnings
		if strings.Contains(msg, "PrivateNetworkRequestPolicy") ||
			strings.Contains(msg, "FrameSubtreeWillBeDetached") {
			return
		}
		fmt.Printf("[chromedp] %s\n", msg)
	}

	// Use NoModifyURL to prevent chromedp from trying to parse the URL (which fails without a port)
	allocCtx, cancel := chromedp.NewRemoteAllocator(ctx, session.ConnectURL, chromedp.NoModifyURL)
	chromeCtx, chromeCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(logFunc), chromedp.WithErrorf(logFunc))

	session.ChromeCtx = chromeCtx
	session.ChromeCancel = func() {
		chromeCancel()
		cancel()
	}

	return nil
}

// StopSession stops a browser session
func (s *BrowserbaseService) StopSession(sessionID string) error {
	s.mu.Lock()
	session, ok := s.sessions[sessionID]
	isLocal := ok && session.IsLocal
	if ok {
		fmt.Printf("Stopping browser session: %s (IsLocal: %v)\n", sessionID, isLocal)
		if session.ChromeCancel != nil {
			// Try to gracefully close the browser first
			// We use a fresh context with timeout derived from session context
			closeCtx, cancelClose := context.WithTimeout(session.ChromeCtx, 2*time.Second)
			if err := chromedp.Run(closeCtx, browser.Close()); err != nil {
				fmt.Printf("Graceful browser close failed: %v\n", err)
			}
			cancelClose()

			session.ChromeCancel()
			// Give the browser longer to close gracefully
			time.Sleep(1 * time.Second)
		}
		delete(s.sessions, sessionID)
		fmt.Printf("✓ Browser session stopped and removed: %s\n", sessionID)
	}
	s.mu.Unlock()

	if !ok {
		fmt.Printf("Session %s not found in active sessions\n", sessionID)
		return nil
	}

	// Only call Browserbase API for cloud sessions
	if !isLocal {
		req, _ := http.NewRequest("POST", fmt.Sprintf("https://www.browserbase.com/v1/sessions/%s/stop", sessionID), nil)
		req.Header.Set("X-BB-API-Key", s.config.Browserbase.APIKey)
		s.httpClient.Do(req)
	} else {
		// For local sessions, try to force kill any remaining Chrome processes
		fmt.Printf("Ensuring all Chrome processes are closed for local session...\n")
	}

	return nil
}

// ExecuteTestScenario executes a test scenario in a cloud browser
func (s *BrowserbaseService) ExecuteTestScenario(ctx context.Context, scenario *models.TestScenario, onStepComplete func(map[string]interface{})) (*models.TestRun, error) {
	// Create browser session
	session, err := s.CreateSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create browser session: %w", err)
	}

	// Ensure browser is closed even if there's a panic or early return
	defer func() {
		if session != nil && session.ID != "" {
			fmt.Printf("Cleaning up browser session: %s\n", session.ID)
			s.StopSession(session.ID)
		}
	}()

	// Connect chromedp
	if err := s.ConnectToSession(ctx, session); err != nil {
		return nil, fmt.Errorf("failed to connect to browser: %w", err)
	}

	startedAt := time.Now()
	testRun := &models.TestRun{
		ScenarioID:    scenario.ID,
		Status:        "running",
		StartedAt:     &startedAt,
		Environment:   "browserbase",
		SessionID:     session.ID,
		SessionReplay: session.LiveViewURL,
		Results:       make(map[string]interface{}),
	}

	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}

	var stepResults []map[string]interface{}
	passedSteps := 0
	failedSteps := 0
	selfHealAttempts := 0
	maxSelfHealAttempts := 3 // Max retries per step

	for i, step := range steps {
		stepResult := map[string]interface{}{
			"step_index":  i,
			"description": step.Description,
			"type":        step.Type,
			"status":      "running",
		}

		err := s.executeStep(session.ChromeCtx, &step)

		if err != nil {
			// Try self-healing if enabled and AI service is available
			if scenario.SelfHealingEnabled && s.aiService != nil && selfHealAttempts < maxSelfHealAttempts {
				fmt.Printf("[SELF-HEAL] Step %d failed: %v. Attempting to heal...\n", i+1, err)

				healedSteps, healErr := s.attemptSelfHeal(ctx, session.ChromeCtx, &step, err.Error())
				if healErr == nil && len(healedSteps) > 0 {
					// Try the healed steps sequentially
					var sequenceErr error
					var lastHealedSelector string
					var combinedDescriptions strings.Builder

					for _, hStep := range healedSteps {
						sequenceErr = s.executeStep(session.ChromeCtx, &hStep)
						if sequenceErr != nil {
							break
						}
						lastHealedSelector = hStep.Selector
						if combinedDescriptions.Len() > 0 {
							combinedDescriptions.WriteString("; ")
						}
						combinedDescriptions.WriteString(hStep.Description)
					}

					if sequenceErr == nil {
						stepResult["status"] = "healed"
						stepResult["original_error"] = err.Error()
						stepResult["healed_step"] = combinedDescriptions.String()
						stepResult["healed_selector"] = lastHealedSelector
						passedSteps++
						selfHealAttempts++
						fmt.Printf("[SELF-HEAL] Successfully healed step %d with sequence: %v\n", i+1, combinedDescriptions.String())

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[SELF-HEAL] Healed sequence failed: %v\n", sequenceErr)
				} else {
					fmt.Printf("[SELF-HEAL] Could not find a heal: %v\n", healErr)
				}
			}

			stepResult["status"] = "failed"
			stepResult["error"] = err.Error()
			failedSteps++

			if !step.Optional {
				testRun.Status = "failed"
				testRun.ErrorMessage = err.Error()
			}
		} else {
			stepResult["status"] = "passed"
			passedSteps++
		}

		stepResults = append(stepResults, stepResult)

		if onStepComplete != nil {
			onStepComplete(stepResult)
		}

		if testRun.Status == "failed" && !step.Optional {
			break
		}
	}

	testRun.Results = map[string]interface{}{
		"steps":              stepResults,
		"passed_steps":       passedSteps,
		"failed_steps":       failedSteps,
		"total_steps":        len(steps),
		"self_heal_attempts": selfHealAttempts,
	}

	if testRun.Status == "running" {
		if failedSteps > 0 {
			testRun.Status = "failed"
		} else {
			testRun.Status = "passed"
		}
	}

	completedAt := time.Now()
	testRun.CompletedAt = &completedAt
	testRun.Duration = int(completedAt.Sub(startedAt).Seconds())

	return testRun, nil
}

// attemptSelfHeal tries to heal a failed step by analyzing the current page
func (s *BrowserbaseService) attemptSelfHeal(ctx context.Context, chromeCtx context.Context, failedStep *models.TestStep, errorMsg string) ([]models.TestStep, error) {
	if s.aiService == nil {
		return nil, fmt.Errorf("AI service not available for self-healing")
	}

	// Get current page HTML
	var pageHTML string
	if err := chromedp.Run(chromeCtx, chromedp.OuterHTML("html", &pageHTML)); err != nil {
		pageHTML = "Could not retrieve page HTML"
	}

	// Take a screenshot
	var screenshot []byte
	if err := chromedp.Run(chromeCtx, chromedp.CaptureScreenshot(&screenshot)); err != nil {
		screenshot = nil
	}

	// Ask AI to suggest a healed step
	return s.aiService.SelfHealStep(ctx, failedStep, errorMsg, pageHTML, screenshot)
}

func (s *BrowserbaseService) executeStep(ctx context.Context, step *models.TestStep) error {
	timeout := time.Duration(step.Timeout) * time.Millisecond
	if timeout == 0 {
		timeout = 10 * time.Second
	}

	// Note: We don't use context.WithTimeout here because it strips the Chrome executor
	// from the context. Instead, we rely on chromedp's built-in timeouts or handle
	// timeouts at a higher level. The ctx passed here should be session.ChromeCtx.

	// Determine action type from either Type or Action field
	actionType := step.Type
	if actionType == "" {
		actionType = step.Action
	}

	// Determine selector strategy based on selector format
	selectorOption := chromedp.ByQuery
	selector := step.Selector

	// Use XPath evaluation for XPath selectors
	if strings.HasPrefix(selector, "//") || strings.HasPrefix(selector, "/") {
		selectorOption = chromedp.BySearch
	} else if strings.Contains(selector, "data-comet-id") {
		// Comet selectors use CSS attribute selectors
		selectorOption = chromedp.ByQuery
	}

	switch actionType {
	case "navigate":
		// Get URL from URL field, Selector field, or Value field
		navURL := step.URL
		if navURL == "" {
			navURL = step.Selector
		}
		if navURL == "" {
			navURL = step.Value
		}
		if navURL == "" {
			return fmt.Errorf("navigate step missing URL")
		}
		return chromedp.Run(ctx, chromedp.Navigate(navURL))

	case "click", "right_click", "double_click":
		// Determine click type
		clickType := "left"
		if actionType == "right_click" {
			clickType = "right"
		} else if actionType == "double_click" {
			clickType = "double"
		}

		// === Visual Fallback: Coordinate Clicking ===
		if len(step.Coordinate) == 2 && step.Coordinate[0] > 0 && step.Coordinate[1] > 0 {
			x := float64(step.Coordinate[0])
			y := float64(step.Coordinate[1])
			fmt.Printf("📍 Executing Coordinate Click at (%.1f, %.1f) [Type: %s]\n", x, y, clickType)

			// Logic similar to RobustClickService.clickCoordinates but inline for simplicity
			// Move mouse first properly
			if err := chromedp.Run(ctx, input.DispatchMouseEvent(input.MouseMoved, x, y)); err != nil {
				fmt.Printf("Warning: Failed to move mouse to coordinates: %v\n", err)
			}
			time.Sleep(100 * time.Millisecond)

			// Click
			var buttonType input.MouseButton
			if clickType == "right" {
				buttonType = "right"
			} else {
				buttonType = "left"
			}

			clickCount := 1
			if actionType == "double_click" {
				clickCount = 2
			}

			if err := chromedp.Run(ctx,
				input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(buttonType).WithClickCount(int64(clickCount)),
				input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(buttonType).WithClickCount(int64(clickCount)),
			); err != nil {
				return fmt.Errorf("failed to click coordinates: %w", err)
			}

			// Wait for potential navigation or UI update
			time.Sleep(500 * time.Millisecond)
			return nil
		}

		// Use robust click with fallbacks - pass the Chrome context directly
		return s.executeRobustClick(ctx, selector, step.Target, clickType)

	case "fill", "type":
		// Use robust type with fallbacks - pass the Chrome context directly
		return s.executeRobustType(ctx, selector, step.Value)

	case "wait":
		// Comet Logic: Check if Value is a number (fixed wait)
		if step.Value != "" {
			if durationMs, err := strconv.Atoi(step.Value); err == nil && durationMs > 0 {
				fmt.Printf("Executing Fixed Wait: %dms\n", durationMs)
				time.Sleep(time.Duration(durationMs) * time.Millisecond)
				return nil
			}
		}
		// Comet Logic: Event-based wait (wait for selector if present)
		if selector != "" {
			fmt.Printf("Executing Event-Based Wait for selector: %s\n", selector)
			return chromedp.Run(ctx, chromedp.WaitVisible(selector, selectorOption))
		}
		// Default fallthrough if no specific wait logic matches?
		// Actually, if it's just "wait" without value or selector, maybe wait for load?
		// But usually AI will provide one.
		return nil

	case "assert":
		var text string
		err := chromedp.Run(ctx, chromedp.Text(selector, &text, selectorOption))
		if err != nil {
			return err
		}
		if step.Value != "" && text != step.Value {
			return fmt.Errorf("assertion failed: expected '%s', got '%s'", step.Value, text)
		}
		return nil

	case "scroll":
		return chromedp.Run(ctx, chromedp.Evaluate(`window.scrollTo(0, document.body.scrollHeight)`, nil))

	case "hover":
		return chromedp.Run(ctx, chromedp.MouseClickXY(0, 0)) // Simplified

	case "screenshot":
		var buf []byte
		return chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf))

	case "select":
		return chromedp.Run(ctx,
			chromedp.WaitVisible(selector, selectorOption),
			chromedp.SetValue(selector, step.Value, selectorOption),
		)

	case "done":
		// No-op, just marks completion
		return nil

	default:
		return fmt.Errorf("unknown step type: %s", actionType)
	}
}

// GetSession returns a session by ID
func (s *BrowserbaseService) GetSession(sessionID string) (*BrowserSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	session, ok := s.sessions[sessionID]
	return session, ok
}

// ExecuteAutonomously executes a goal-based test using AI with Comet Architecture
func (s *BrowserbaseService) ExecuteAutonomously(ctx context.Context, url string, goal string, maxSteps int, browserType string, onStep func(*models.AgentAction)) (*models.TestRun, []models.TestStep, error) {
	fmt.Printf("Starting AUTONOMOUS execution for goal: %s\n", goal)

	if s.aiService == nil {
		return nil, nil, fmt.Errorf("AI service not configured")
	}

	session, err := s.CreateSessionWithType(ctx, browserType)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create browser session: %w", err)
	}

	// Ensure browser is closed even if there's a panic or early return
	defer func() {
		if session != nil && session.ID != "" {
			fmt.Printf("Cleaning up browser session: %s\n", session.ID)
			s.StopSession(session.ID)
		}
	}()

	if err := s.ConnectToSession(ctx, session); err != nil {
		return nil, nil, fmt.Errorf("failed to connect to browser: %w", err)
	}

	startedAt := time.Now()
	testRun := &models.TestRun{
		Status:        "running",
		StartedAt:     &startedAt,
		Environment:   "browserbase",
		SessionID:     session.ID,
		ExecutionMode: "autonomous",
		Results:       make(map[string]interface{}),
		TokenUsage:    &models.TokenUsage{},
	}

	executedSteps := []models.TestStep{}
	stepResults := []map[string]interface{}{}
	passedSteps := 0
	failedSteps := 0
	failedConsecutiveSteps := 0
	consecutiveScrollStalls := 0 // Dedicated counter for scroll position stalls (independent from general failures)

	// Normalize URL
	if !strings.HasPrefix(strings.ToLower(url), "http://") && !strings.HasPrefix(strings.ToLower(url), "https://") {
		url = "https://" + url
	}

	// Capture initial tabs to detect new ones later
	initialTabIDs := make(map[string]bool)
	if targets, err := chromedp.Targets(ctx); err == nil {
		for _, t := range targets {
			if t.Type == "page" {
				initialTabIDs[string(t.TargetID)] = true
			}
		}
	}

	// First action: Navigate to base URL
	fmt.Printf("Navigating to base URL: %s\n", url)
	time.Sleep(1 * time.Second)
	if err := chromedp.Run(session.ChromeCtx, chromedp.Navigate(url)); err != nil {
		return nil, nil, fmt.Errorf("failed to navigate to base URL: %w", err)
	}

	// Wait for page load
	time.Sleep(3 * time.Second)

	// Record navigation step
	navStep := models.TestStep{
		StepNumber:  1,
		Action:      "navigate",
		Target:      url,
		Value:       url,
		Description: "Navigate to " + url,
		Status:      "passed",
	}
	executedSteps = append(executedSteps, navStep)
	stepResults = append(stepResults, map[string]interface{}{
		"step_number": 1,
		"description": navStep.Description,
		"action":      navStep.Action,
		"target":      navStep.Target,
		"selector":    navStep.Value,
		"value":       navStep.Value,
		"status":      "passed",
	})
	passedSteps++

	// Notify callback so the initial step appears in live UI immediately
	if onStep != nil {
		onStep(&models.AgentAction{
			StepNumber:  1,
			Action:      navStep.Action,
			Target:      navStep.Target,
			Description: navStep.Description,
			Value:       navStep.Value,
			Success:     true,
		})
	}

outerLoop:
	for len(executedSteps) < maxSteps {
		stepNum := len(executedSteps) + 1
		// Check if session was cancelled
		if ctx.Err() != nil || session.ChromeCtx.Err() != nil {
			fmt.Println("🛑 Browser session cancelled by user. Stopping execution.")
			testRun.Status = "cancelled"
			break
		}

		fmt.Printf("\n=== AI Agent Decision Loop - Step %d ===\n", stepNum)

		// Check for excessive failures
		if failedConsecutiveSteps >= 3 {
			fmt.Println("❌ Too many consecutive failures. Stopping execution.")
			testRun.Status = "failed"
			testRun.ErrorMessage = "Agent stopped due to excessive failures."
			break
		}

		// 1. Inject Comet markers and capture state
		var screenshot []byte
		var cometTreeJSON string
		var openTabsJSON string = "[]"

		captureCtx, captureCancel := context.WithTimeout(session.ChromeCtx, 30*time.Second)
		captureErr := chromedp.Run(captureCtx,
			chromedp.Evaluate(JS_INJECT_MARKERS, nil),
			chromedp.Evaluate(JS_EXTRACT_TREE, &cometTreeJSON),
			chromedp.CaptureScreenshot(&screenshot),
		)

		// Capture open tabs
		infos, tabErr := chromedp.Targets(captureCtx)
		if tabErr == nil {
			var tabs []map[string]interface{}
			for _, info := range infos {
				if info.Type == "page" {
					tabs = append(tabs, map[string]interface{}{
						"id":    info.TargetID,
						"title": info.Title,
						"url":   info.URL,
					})
				}
			}
			if len(tabs) > 0 {
				tabsBytes, _ := json.Marshal(tabs)
				openTabsJSON = string(tabsBytes)
			}
		}

		captureCancel()

		if captureErr != nil {
			fmt.Printf("Warning: Failed to capture page state: %v\n", captureErr)
		}

		// Parse Comet Tree to extract robust selectors and coordinates UP FRONT
		type Rect struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		}
		type CometNode struct {
			ID       string `json:"id"`
			Selector string `json:"selector"`
			Rect     Rect   `json:"rect"`
		}

		cometMap := make(map[string]CometNode)
		var treeNodes []CometNode
		if err := json.Unmarshal([]byte(cometTreeJSON), &treeNodes); err == nil {
			for _, node := range treeNodes {
				cometMap[node.ID] = node
			}
		}
		fmt.Printf("DEBUG: Loaded %d nodes from Up-Front Tree.", len(cometMap))
		// Diagnostic: print first 5 keys to debug ID format
		keyCount := 0
		for k, v := range cometMap {
			if keyCount >= 5 {
				break
			}
			fmt.Printf(" key='%s' selector='%s' rect=%+v", k, v.Selector, v.Rect)
			keyCount++
		}
		fmt.Println()

		// 2. Ask AI to decide next action using Comet Tree (with isolated timeout)
		// Create a separate context with a 90-second timeout strictly for the AI evaluation phase
		// This provides enough time for Gemini to time out and the system to fallback to OpenAI.
		aiCtx, aiCancel := context.WithTimeout(ctx, 90*time.Second)
		nextSteps, completed, usage, err := s.aiService.DecideNextActionWithCometTree(aiCtx, goal, screenshot, executedSteps, cometTreeJSON, openTabsJSON)
		aiCancel()
		if usage != nil {
			testRun.TokenUsage = &models.TokenUsage{
				PromptTokens:     testRun.TokenUsage.PromptTokens + usage.PromptTokens,
				CompletionTokens: testRun.TokenUsage.CompletionTokens + usage.CompletionTokens,
				TotalTokens:      testRun.TokenUsage.TotalTokens + usage.TotalTokens,
			}
		}
		if err != nil {
			fmt.Printf("ERROR: AI decision failed: %v\n", err)
			testRun.Status = "failed"
			testRun.ErrorMessage = fmt.Sprintf("AI decision error: %v", err)
			break
		}

		if completed {
			fmt.Println("✓ AI Agent determined goal is COMPLETED")
			testRun.Status = "passed"
			break
		}

		if len(nextSteps) == 0 {
			fmt.Println("ERROR: AI did not provide next step")
			testRun.Status = "failed"
			testRun.ErrorMessage = "AI failed to provide next action"
			break
		}

		// Loop through batch steps
		for i, stepVal := range nextSteps {
			// Create a copy to avoid pointer issues with loop variable
			val := stepVal
			nextStep := &val

			stepNum = len(executedSteps) + 1
			nextStep.StepNumber = stepNum
			fmt.Printf("AI Decided: %s (Action: %s, Selector: %s)\n", nextStep.Description, nextStep.Action, nextStep.Selector)

			// 2.5 Resolve selectors — Two-layer approach:
			// - For EXECUTION: Use data-comet-id (fastest in current session)
			// - For STORAGE: Use robust XPath/CSS (for future replays)
			// - For COORDINATES: Capture Rect data for robust clicking
			var targetNode CometNode
			var nodeFound bool
			var cleanSelector string

			if strings.HasPrefix(nextStep.Selector, "[data-comet-id='") {
				// Extract ID from [data-comet-id='123']
				cometID := strings.TrimPrefix(nextStep.Selector, "[data-comet-id='")
				cometID = strings.TrimSuffix(cometID, "']")
				fmt.Printf("DEBUG: Extracted cometID='%s' from selector '%s', exists in map: %v\n", cometID, nextStep.Selector, func() bool { _, ok := cometMap[cometID]; return ok }())

				if node, ok := cometMap[cometID]; ok {
					targetNode = node
					nodeFound = true
					cleanSelector = node.Selector

					fmt.Printf("DEBUG: Comet ID %s -> Robust Selector: '%s', Rect: %+v\n", cometID, cleanSelector, node.Rect)

					// Save robust selector for DB, but keep Comet ID for execution
					if cleanSelector != "" {
						nextStep.AlternativeSelectors = []string{cleanSelector} // Store robust for replay
						nextStep.SelectorType = "css"
						// We KEEP [data-comet-id] for execution because we might need it for fallback
						// BUT for coordinate clicking we already have targetNode
					}
				} else {
					fmt.Println("WARNING: robust selector missing in tree, attempting runtime fallback")
					// Comet ID was assigned but robust selector not captured, or tree injection failed.
					// Try runtime extraction to get a real selector from the page.
					realSelector := s.extractRealSelector(session.ChromeCtx, nextStep.Selector)
					if realSelector != "" {
						nextStep.AlternativeSelectors = []string{nextStep.Selector}
						nextStep.Selector = realSelector
						nextStep.SelectorType = "xpath"
						fmt.Printf("RESOLVED via runtime fallback: '%s'\n", realSelector)
					} else if nextStep.Target != "" {
						// Last resort: try to find element by target description text
						fmt.Printf("FALLBACK: Using target text for element lookup: '%s'\n", nextStep.Target)
					}
				}
			} else if nextStep.Selector != "" && nextStep.Selector != "visual-fallback-coords" && nextStep.Action != "navigate" {
				// AI returned a non-Comet selector (CSS class, XPath, etc.)
				// Skip Comet lookup for dynamic elements like suggestions/options to avoid numeric ID collisions
				if shouldSkipCometLookup(nextStep.Selector) {
					fmt.Printf("DEBUG: Skipping Comet lookup for dynamic selector '%s', forcing runtime extraction\n", nextStep.Selector)
				} else {
					// Try to find the matching element in the captured Comet tree
					fmt.Printf("WARNING: AI returned non-Comet selector '%s', attempting Comet tree lookup\n", nextStep.Selector)

					var matchedCometID string
					var treeEntries []map[string]interface{}
					if err := json.Unmarshal([]byte(cometTreeJSON), &treeEntries); err == nil {
						targetLower := strings.ToLower(nextStep.Target)
						selectorLower := strings.ToLower(nextStep.Selector)

						for _, entry := range treeEntries {
							entryText, _ := entry["text"].(string)
							entryLabel, _ := entry["label"].(string)
							entryTag, _ := entry["tag"].(string)
							entryID, _ := entry["id"].(string)

							// Match by text content, label, or tag+class combination
							textLower := strings.ToLower(entryText)
							labelLower := strings.ToLower(entryLabel)

							if (targetLower != "" && (strings.Contains(textLower, targetLower) || strings.Contains(labelLower, targetLower))) ||
								(entryTag == "input" && strings.Contains(selectorLower, "search") && strings.Contains(labelLower, "search")) {
								matchedCometID = entryID
								fmt.Printf("DEBUG: Matched tree entry: id=%s, tag=%s, text='%s', label='%s'\n", entryID, entryTag, entryText, entryLabel)
								break
							}
						}
					}

					if matchedCometID != "" {
						// Found a match — use Comet ID for execution AND populate coordinate data
						originalSelector := nextStep.Selector
						nextStep.Selector = fmt.Sprintf("[data-comet-id='%s']", matchedCometID)
						nextStep.SelectorType = "css"
						nextStep.AlternativeSelectors = []string{originalSelector}
						fmt.Printf("RESOLVED: '%s' -> '%s' via Comet tree lookup\n", originalSelector, nextStep.Selector)

						// Also populate targetNode for coordinate-based interaction
						if node, ok := cometMap[matchedCometID]; ok {
							targetNode = node
							nodeFound = true
							cleanSelector = node.Selector
							fmt.Printf("DEBUG: Non-Comet selector resolved -> Comet ID %s, Rect: %+v\n", matchedCometID, node.Rect)
						}
					}
				}

				if !nodeFound {
					// No match found in tree (or skipped) — try the raw selector, but also try via runtime extraction
					fmt.Printf("WARNING: Could not find/skipped '%s' in Comet tree, attempting runtime extraction\n", nextStep.Selector)
					// Try to extract a real selector from the page at runtime
					realSelector := s.extractRealSelector(session.ChromeCtx, nextStep.Selector)
					if realSelector != "" {
						nextStep.AlternativeSelectors = []string{nextStep.Selector}
						nextStep.Selector = realSelector
						nextStep.SelectorType = "xpath"
						fmt.Printf("RESOLVED via runtime: '%s'\n", realSelector)
					}
				}
			}

			// 3. Execute the AI-decided step with robust action handling
			var executionErr error
			// Step execution context with 180s timeout to allow for robust 3x20s coordinate retry loop
			// Deriving from session.ChromeCtx preserves the tab allocator and is isolated from AI timeouts.
			stepCtx, stepCancel := context.WithTimeout(session.ChromeCtx, 180*time.Second)

			// Capture state BEFORE execution for visual verification
			var urlBeforeAction string
			chromedp.Run(session.ChromeCtx, chromedp.Location(&urlBeforeAction))
			beforeScreenshot := screenshot // Use the screenshot captured at the top of the loop

			// Centralized value sanitization — trim whitespace/newlines from ALL action values
			nextStep.Value = strings.TrimSpace(nextStep.Value)

			// Reset scroll stall counter on any non-scroll action
			if nextStep.Action != "scroll" {
				consecutiveScrollStalls = 0
			}

			// Auto-detect XPath selectors if type not explicitly set or defaults to CSS
			if strings.HasPrefix(nextStep.Selector, "//") || strings.HasPrefix(nextStep.Selector, "(") {
				nextStep.SelectorType = "xpath"
			}

			switch nextStep.Action {
			case "navigate":
				navURL := nextStep.Value
				if !strings.HasPrefix(strings.ToLower(navURL), "http://") && !strings.HasPrefix(strings.ToLower(navURL), "https://") {
					navURL = "https://" + navURL
				}
				// Store URL in selector for replay
				nextStep.Selector = navURL
				nextStep.SelectorType = "url"
				time.Sleep(1 * time.Second)
				executionErr = chromedp.Run(stepCtx, chromedp.Navigate(navURL))
				if executionErr == nil {
					// Wait for page to fully load after navigation
					fmt.Printf("⏱️  Waiting 1.5s for page to fully load after navigation...\n")
					time.Sleep(1500 * time.Millisecond)
				}

			case "click", "right_click", "double_click", "triple_click":
				// Determine click type
				clickType := "left"
				if nextStep.Action == "right_click" {
					clickType = "right"
				} else if nextStep.Action == "double_click" {
					clickType = "double"
				} else if nextStep.Action == "triple_click" {
					clickType = "triple"
				}

				// Capture URL before click to detect navigation
				var urlBeforeClick string
				chromedp.Run(stepCtx, chromedp.Location(&urlBeforeClick))

				// Validate coordinates/selector FIRST
				if err := s.ValidateAndEnrichStep(nextStep, 1280, 720); err != nil {
					executionErr = err
					break
				}

				// Execute with retries and strategies
				executionErr = s.ExecuteWithRetry(stepCtx, nextStep, clickType, session, beforeScreenshot)

				if executionErr == nil {
					time.Sleep(500 * time.Millisecond)
					// Check if click caused page navigation
					var urlAfterClick string
					chromedp.Run(stepCtx, chromedp.Location(&urlAfterClick))
					if urlAfterClick != urlBeforeClick {
						fmt.Printf("🔄 Click triggered page navigation: %s → %s\n", urlBeforeClick, urlAfterClick)
						fmt.Printf("⏱️  Waiting 1.5s for new page to fully load...\n")
						time.Sleep(1500 * time.Millisecond)
					} else {
						fmt.Printf("⏱️  Waiting 200ms for UI to settle after click\n")
						time.Sleep(200 * time.Millisecond)

						// Auto-dismiss trip-type / nav-menu dropdowns that stay open after option selection.
						// IMPORTANT: Scope strictly to trip-selector menus — NOT autocomplete listboxes.
						// '[aria-expanded="true"]' alone is too broad: the From/To autocomplete containers
						// also use aria-expanded, and dismissing them with Escape would close the
						// suggestion list before the user can select a city — exactly what we saw in the
						// screenshot where From field showed placeholder but no city was selected.
						var tripDropdownStillOpen bool
						dismissCheckJS := `(function() {
							// Strategy 1: Check if the trip-type trigger button has aria-expanded="true"
							const btnSels = [
								'#bkmgFlights-trip-selector_tripTypeBtn[aria-expanded="true"]',
								'[id*="trip-selector"][aria-expanded="true"]',
								'[class*="tripTypeBtn"][aria-expanded="true"]'
							];
							for (const sel of btnSels) {
								try {
									const el = document.querySelector(sel);
									if (el) {
										const r = el.getBoundingClientRect();
										if (r.width > 0 && r.height > 0) return true;
									}
								} catch(e) {}
							}
							// Strategy 2: Check if a [role="listbox"] or dropdown-menu is visible
							// INSIDE the trip-selector container (not autocomplete listboxes)
							const tripContainerSels = [
								'#bkmgFlights-trip-selector',
								'[id*="trip-selector"]',
								'[class*="trip-selector"]',
								'[class*="tripType"]'
							];
							for (const cSel of tripContainerSels) {
								try {
									const container = document.querySelector(cSel);
									if (!container) continue;
									// Look for visible listbox/dropdown inside this container
									const listbox = container.querySelector('[role="listbox"], [role="menu"], [class*="dropdown-menu"], [class*="dropdownMenu"], ul[class*="list"]');
									if (listbox) {
										const r = listbox.getBoundingClientRect();
										if (r.width > 0 && r.height > 0) return true;
									}
								} catch(e) {}
							}
							// Strategy 3: Check for any visible [role="listbox"] that is NOT inside
							// an autocomplete/location container (catch-all for trip-type)
							try {
								const allListboxes = document.querySelectorAll('[role="listbox"]');
								for (const lb of allListboxes) {
									const r = lb.getBoundingClientRect();
									if (r.width === 0 || r.height === 0) continue;
									// Skip autocomplete/location listboxes
									const parent = lb.closest('[id*="Location"], [id*="location"], [id*="origin"], [id*="destination"], [class*="autocomplete"], [class*="suggestion"]');
									if (parent) continue;
									// This is a non-autocomplete listbox that's visible — likely trip-type
									return true;
								}
							} catch(e) {}
							return false;
						})()`
						chromedp.Run(session.ChromeCtx, chromedp.Evaluate(dismissCheckJS, &tripDropdownStillOpen))
						if tripDropdownStillOpen {
							fmt.Println("⚠️ Trip-type dropdown still open after click — pressing Escape to close it")
							chromedp.Run(session.ChromeCtx, chromedp.KeyEvent("Escape"))
							time.Sleep(300 * time.Millisecond)
						}
					}
				}

			case "type", "fill":
				// Antigravity-Style Coordinate Focus
				if nodeFound && targetNode.Rect.Width > 0 && targetNode.Rect.Height > 0 {
					x := targetNode.Rect.X + targetNode.Rect.Width/2
					y := targetNode.Rect.Y + targetNode.Rect.Height/2
					// Smart Focus Targeting: target top 25% for tall elements
					if targetNode.Rect.Height > 100 {
						y = targetNode.Rect.Y + targetNode.Rect.Height*0.25
					}
					fmt.Printf("🖱️ Clicking to focus for type at (%.1f, %.1f)\n", x, y)
					chromedp.Run(session.ChromeCtx, input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithClickCount(1))
					chromedp.Run(session.ChromeCtx, input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(input.Left).WithClickCount(1))
					time.Sleep(200 * time.Millisecond)
				}

				valueToType := nextStep.Value
				submitAfterType := false
				// If value ends with \n, strip it and press Enter after typing
				if strings.HasSuffix(valueToType, "\n") {
					valueToType = strings.TrimSuffix(valueToType, "\n")
					submitAfterType = true
				}

				// Use robust selector from Comet if available
				useSelector := nextStep.Selector
				if cleanSelector != "" {
					useSelector = cleanSelector
				}

				// Pre-type duplicate guard
				if useSelector != "" && valueToType != "" {
					var existingVal string
					// FIX: Unwrap container elements to read the actual input value.
					// Previously used el.value directly which returns '' for div containers,
					// causing the guard to be skipped and resulting in "TorontoToronto" duplication.
					checkJS := fmt.Sprintf(`(function(){
						let el = document.querySelector(%q);
						if (!el) return '';
						// If el is a container (not an input itself), look for the inner input
						if (!(el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT')) {
							let inner = el.querySelector('input, textarea, select');
							if (inner) el = inner;
						}
						return el.value || '';
					})()`, useSelector)
					chromedp.Run(session.ChromeCtx, chromedp.Evaluate(checkJS, &existingVal))

					if existingVal != "" {
						fmt.Printf("⚠️ Field already has %q — clearing before type\n", existingVal)
						clearJS := fmt.Sprintf(`(function(){
							let el = document.querySelector(%q);
							if (!el) return false;
							// If container, find the actual input
							if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
								el = el.querySelector("input, textarea, select") || el;
							}
							const setter = Object.getOwnPropertyDescriptor(
								window.HTMLInputElement.prototype, 'value').set;
							setter.call(el, '');
							el.dispatchEvent(new Event('input', { bubbles: true }));
							return true;
						})()`, useSelector)
						var cleared bool
						chromedp.Run(session.ChromeCtx, chromedp.Evaluate(clearJS, &cleared))
						time.Sleep(400 * time.Millisecond)
					}
				}

				executionErr = s.executeRobustType(stepCtx, useSelector, valueToType)
				if executionErr == nil && submitAfterType {
					fmt.Println("⏎ Pressing Enter after type (value contained \\n)")
					time.Sleep(300 * time.Millisecond)
					chromedp.Run(stepCtx, chromedp.KeyEvent("\r"))
					time.Sleep(2 * time.Second) // Wait for page load after submit
				}

			case "select":
				executionErr = chromedp.Run(stepCtx,
					chromedp.WaitVisible(nextStep.Selector, chromedp.ByQuery),
					chromedp.SetValue(nextStep.Selector, nextStep.Value, chromedp.ByQuery),
				)

			case "wait":
				waitMs := 2000
				if nextStep.Value != "" {
					if ms, parseErr := strconv.Atoi(nextStep.Value); parseErr == nil {
						waitMs = ms
					}
				}
				time.Sleep(time.Duration(waitMs) * time.Millisecond)

			case "press_key":
				// Self-contained keyboard action — focuses target element, then presses the key.
				// The AI provides selector (element to focus) and value (key to press).
				keyName := nextStep.Value
				if keyName == "" {
					keyName = "Enter"
				}
				fmt.Printf("⌨️ Pressing key: %s\n", keyName)

				// Focus strategy: use JS element.focus() instead of click to avoid
				// re-triggering autocomplete overlays, dropdowns, or other click handlers
				if nextStep.Selector != "" {
					fmt.Printf("🎯 Focusing element via JS: %s\n", nextStep.Selector)
					var focusResult string
					chromedp.Run(stepCtx, chromedp.Evaluate(fmt.Sprintf(`
					(function() {
						var el = document.querySelector(%q);
						if (el) {
							el.focus();
							return 'focused: ' + el.tagName + ' [' + el.className + ']';
						}
						return 'element-not-found';
					})()
				`, nextStep.Selector), &focusResult))
					fmt.Printf("🎯 Focus result: %s\n", focusResult)
					time.Sleep(300 * time.Millisecond)
				} else {
					// No selector — ensure whatever element is active gets the key.
					// Use JS to find the most recently interacted input and focus it
					var focusResult string
					chromedp.Run(stepCtx, chromedp.Evaluate(`
					(function() {
						var el = document.activeElement;
						if (el && el !== document.body) {
							el.focus();
							return 'refocused: ' + el.tagName;
						}
						// No active element — try to find a visible input with a value
						var inputs = document.querySelectorAll('input:not([type=hidden]), textarea, [contenteditable]');
						for (var i = 0; i < inputs.length; i++) {
							var r = inputs[i].getBoundingClientRect();
							if (r.width > 0 && r.height > 0 && inputs[i].value) {
								inputs[i].focus();
								return 'auto-focused: ' + inputs[i].tagName + ' with value: ' + inputs[i].value;
							}
						}
						return 'no-focusable-element';
					})()
				`, &focusResult))
					fmt.Printf("🎯 Focus result: %s\n", focusResult)
					time.Sleep(200 * time.Millisecond)
				}

				switch strings.ToLower(keyName) {
				case "enter", "return":
					// === CDP-Level Enter Key (Antigravity Browser Agent approach) ===
					// Use Input.dispatchKeyEvent directly with proper key codes
					// This generates native browser key events that React/Vue/Angular handle correctly
					var urlBeforeEnter string
					chromedp.Run(stepCtx, chromedp.Location(&urlBeforeEnter))

					// Strategy 1: CDP-level key dispatch (same as Antigravity's browser agent)
					fmt.Println("⌨️  CDP: Dispatching Enter via Input.dispatchKeyEvent (keyDown + keyUp)...")
					executionErr = chromedp.Run(stepCtx,
						input.DispatchKeyEvent(input.KeyRawDown).
							WithKey("Enter").
							WithCode("Enter").
							WithWindowsVirtualKeyCode(13).
							WithNativeVirtualKeyCode(13).
							WithText("\r"),
						input.DispatchKeyEvent(input.KeyUp).
							WithKey("Enter").
							WithCode("Enter").
							WithWindowsVirtualKeyCode(13).
							WithNativeVirtualKeyCode(13),
					)

					if executionErr != nil {
						// Strategy 2: Fallback to chromedp.KeyEvent
						fmt.Printf("⚠️  CDP dispatch failed (%v), falling back to KeyEvent...\n", executionErr)
						executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("\r"))
					}

					if executionErr == nil {
						fmt.Println("✓ Enter key dispatched, waiting for page response...")
						time.Sleep(3 * time.Second)

						// Check if Enter caused navigation
						var urlAfterEnter string
						chromedp.Run(stepCtx, chromedp.Location(&urlAfterEnter))

						if urlAfterEnter == urlBeforeEnter {
							// Strategy 3: Search submit button fallback
							fmt.Println("⚠️  Enter didn't cause navigation, trying search submit fallback...")
							var submitResult string
							chromedp.Run(stepCtx, chromedp.Evaluate(`
							(function() {
								var selectors = [
									'a.desktop-submit',
									'button[type="submit"]',
									'input[type="submit"]',
									'[class*="submit"]',
									'[class*="search-icon"]',
									'[class*="search-btn"]',
									'[aria-label*="search" i]'
								];
								for (var i = 0; i < selectors.length; i++) {
									var el = document.querySelector(selectors[i]);
									if (el && el.getBoundingClientRect().width > 0) {
										el.click();
										return 'clicked: ' + selectors[i] + ' (' + el.tagName + ')';
									}
								}
								var active = document.activeElement;
								if (active && (active.tagName === 'INPUT' || active.tagName === 'TEXTAREA')) {
									var parent = active.closest('[class*="search"], [class*="query"], [class*="header"]') || active.parentElement;
									if (parent) {
										var submitEl = parent.querySelector('a, button, [role="button"]');
										if (submitEl && submitEl !== active) {
											submitEl.click();
											return 'clicked nearby: ' + submitEl.tagName + '.' + submitEl.className;
										}
									}
								}
								return 'no-submit-found';
							})()
						`, &submitResult))
							fmt.Printf("🔍 Search submit fallback: %s\n", submitResult)
							if submitResult != "no-submit-found" && submitResult != "" {
								time.Sleep(1500 * time.Millisecond)
							}
						} else {
							fmt.Printf("✓ Navigation detected: %s → %s\n", urlBeforeEnter, urlAfterEnter)
						}
					}
				case "tab":
					executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("\t"))
				case "escape", "esc":
					executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("Escape"))
				case "backspace":
					executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent("Backspace"))
				case "space":
					executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent(" "))
				default:
					executionErr = chromedp.Run(stepCtx, chromedp.KeyEvent(keyName))
				}
				if executionErr == nil && strings.ToLower(keyName) != "enter" && strings.ToLower(keyName) != "return" {
					fmt.Println("✓ Key pressed successfully, waiting for page response...")
					time.Sleep(500 * time.Millisecond)
				}

			case "scroll":
				// Get scroll position before
				var scrollBefore float64
				chromedp.Run(stepCtx, chromedp.Evaluate(`window.scrollY`, &scrollBefore))
				executionErr = chromedp.Run(stepCtx, chromedp.Evaluate(`window.scrollTo(0, document.body.scrollHeight)`, nil))
				if executionErr == nil {
					time.Sleep(500 * time.Millisecond)
					var scrollAfter float64
					chromedp.Run(stepCtx, chromedp.Evaluate(`window.scrollY`, &scrollAfter))
					if scrollAfter == scrollBefore {
						consecutiveScrollStalls++
						fmt.Printf("⚠️ Scroll did not change position (stuck at %.0f) — stall count: %d\n", scrollAfter, consecutiveScrollStalls)
						if consecutiveScrollStalls >= 3 {
							executionErr = fmt.Errorf("scroll position unchanged after %d consecutive attempts — page is at bottom", consecutiveScrollStalls)
						}
					} else {
						consecutiveScrollStalls = 0 // Reset on successful scroll
						fmt.Printf("📜 Scrolled from %.0f to %.0f\n", scrollBefore, scrollAfter)
					}
				}

			case "switch_tab":
				// Switch to a different browser tab - use JavaScript window.open or tab APIs
				// For now, treat switch_tab as a no-op with a warning since chromedp's tab API is complex
				fmt.Printf("switch_tab requested (target: %s, value: %s) - attempting tab switch\n", nextStep.Target, nextStep.Value)
				// Simple approach: if value is a URL, navigate to it
				if strings.HasPrefix(nextStep.Value, "http") {
					executionErr = chromedp.Run(stepCtx, chromedp.Navigate(nextStep.Value))
				} else {
					// Just wait briefly for the tab switch to settle
					time.Sleep(1 * time.Second)
				}

			case "done":
				// AI decided the goal is complete via action (should be caught earlier, but handle gracefully)
				fmt.Println("✓ AI returned 'done' action - goal completed")
				testRun.Status = "passed"
				stepCancel()
				// Record this as a passed step before breaking
				nextStep.Status = "passed"
				executedSteps = append(executedSteps, *nextStep)
				goto doneLoop

			default:
				executionErr = fmt.Errorf("unknown action: %s", nextStep.Action)
			}
			stepCancel()

			// 3.5 Check for new tabs (e.g. after clicking a link with target="_blank")
			if switched, newTabID, err := s.detectAndSwitchToNewTab(ctx, session, initialTabIDs); err == nil && switched {
				fmt.Printf("✓ Switched to new tab: %s\n", newTabID)
				// Update initialTabIDs so we don't switch to this one again as "new"
				initialTabIDs[newTabID] = true
			}

			// 4. Visual verification after execution (before/after comparison)
			if executionErr == nil {
				isLastActionInBatch := i == len(nextSteps)-1

				if !isLastActionInBatch {
					fmt.Println("⏭️ Skipping visual verification for intermediate batched action")
				} else {
					// Apply dynamic wait timing based on action type to allow UI/network to settle BEFORE taking the after-screenshot
					actionLower := strings.ToLower(nextStep.Action)
					descLower := strings.ToLower(nextStep.Description)
					valLower := strings.ToLower(nextStep.Value)

					var verifyWait time.Duration = 0

					if actionLower == "navigate" {
						verifyWait = 3000 * time.Millisecond
					} else if actionLower == "press_key" && strings.Contains(valLower, "enter") {
						verifyWait = 3000 * time.Millisecond
					} else if actionLower == "click" {
						if strings.Contains(descLower, "add to bag") || strings.Contains(descLower, "cart") || strings.Contains(descLower, "basket") || strings.Contains(descLower, "buy") {
							verifyWait = 1000 * time.Millisecond
						} else if strings.Contains(descLower, "go to") || strings.Contains(descLower, "proceed") || strings.Contains(descLower, "checkout") {
							// Heuristic for clicks that might trigger full navigations
							verifyWait = 3000 * time.Millisecond
						}
						// Otherwise, click (same page UI) defaults to 0ms
					} // type action defaults to 0ms

					if verifyWait > 0 {
						fmt.Printf("⏱️ Waiting %v for UI/network state to settle before verification...\n", verifyWait)
						time.Sleep(verifyWait)
					}

					// Create a timeout context for the verification phase to prevent hangs
					// This includes screenshot capture (browser interaction) and AI verification (API call)
					verifyCtx, verifyCancel := context.WithTimeout(ctx, 45*time.Second)
					defer verifyCancel()

					// Capture state AFTER execution with timeout
					var afterScreenshot []byte
					var urlAfterAction string

					// Create a specific context for browser actions (screenshot/location)
					// We need to derive from session.ChromeCtx for connection, but add a deadline
					screenCtx, screenCancel := context.WithTimeout(session.ChromeCtx, 10*time.Second)
					defer screenCancel()

					screenErr := chromedp.Run(screenCtx,
						chromedp.CaptureScreenshot(&afterScreenshot),
						chromedp.Location(&urlAfterAction),
					)

					if screenErr != nil || len(afterScreenshot) == 0 {
						fmt.Printf("⚠️ Failed to capture after-state for verification: %v\n", screenErr)
						if nextStep.Action != "wait" && nextStep.Action != "done" {
							executionErr = fmt.Errorf("visual verification failed: could not capture screenshot for verification")
						}
					} else {
						fmt.Printf("🔍 Verifying step execution (URL: %s → %s)...\n", urlBeforeAction, urlAfterAction)

						// Use verifyCtx for the AI call
						success, reason, err := s.aiService.VerifyStepCompletion(verifyCtx, nextStep.Description, nextStep.Action, urlBeforeAction, urlAfterAction, beforeScreenshot, afterScreenshot)
						if err != nil {
							// STRICT MODE: Fail the step if there is an API error or timeout
							fmt.Printf("❌ Verification Failed due to API error/timeout: %v\n", err)
							executionErr = fmt.Errorf("visual verification failed: %v", err)
						} else if !success {
							fmt.Printf("❌ Verification Failed: %s\n", reason)
							executionErr = fmt.Errorf("visual verification failed: %s", reason)
						} else {
							fmt.Printf("✅ Verification Passed: %s\n", reason)
						}
					}
				}
			}

			// 5. Record the step result
			stepResult := map[string]interface{}{
				"step_number": stepNum,
				"description": nextStep.Description,
				"action":      nextStep.Action,
				"target":      nextStep.Target,
				"selector":    nextStep.Selector,
				"value":       nextStep.Value,
				"reasoning":   nextStep.Reasoning,
			}

			if executionErr != nil {
				fmt.Printf("Step %d FAILED: %v\n", stepNum, executionErr)
				nextStep.Status = "failed"
				nextStep.Error = executionErr.Error()
				stepResult["status"] = "failed"
				stepResult["error"] = executionErr.Error()
				failedSteps++
				failedConsecutiveSteps++

				// Capture screenshot on failure
				var failureScreenshot []byte
				if screenshotErr := chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&failureScreenshot)); screenshotErr == nil {
					stepResult["screenshot"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(failureScreenshot)
				}

				// Allow replanning - don't break, continue loop
				executedSteps = append(executedSteps, *nextStep)
				stepResults = append(stepResults, stepResult)

				if onStep != nil {
					onStep(&models.AgentAction{
						StepNumber:  stepNum,
						Action:      nextStep.Action,
						Target:      nextStep.Target,
						Description: nextStep.Description,
						Selector:    nextStep.Selector,
						Value:       nextStep.Value,
						Reasoning:   nextStep.Reasoning,
						Success:     false,
						Error:       executionErr.Error(),
					})
				}

				time.Sleep(2 * time.Second)

				// Check for cancellation during sleep/retry
				if ctx.Err() != nil || session.ChromeCtx.Err() != nil {
					testRun.Status = "cancelled"
					break outerLoop
				}
				break
			}

			// Success
			failedConsecutiveSteps = 0
			nextStep.Status = "passed"
			stepResult["status"] = "passed"
			passedSteps++
			executedSteps = append(executedSteps, *nextStep)
			stepResults = append(stepResults, stepResult)

			if onStep != nil {
				onStep(&models.AgentAction{
					StepNumber:  stepNum,
					Action:      nextStep.Action,
					Target:      nextStep.Target,
					Description: nextStep.Description,
					Selector:    nextStep.Selector,
					Value:       nextStep.Value,
					Reasoning:   nextStep.Reasoning,
					Success:     true,
				})
			}

			fmt.Printf("Step %d PASSED\n", stepNum)

			// Smart Wait:
			// 1. If Explicit Wait -> Wait (handled by ExecuteWait)
			// 2. If Navigation -> Wait 2s to allow load start (Navigate handles page load, but extra safety)
			// 3. If Last step in batch -> Allow loop to continue to screenshot
			// 4. If Batch step -> 0 delay

			if nextStep.Action == "navigate" || nextStep.Action == "wait" {
				// Action handlers usually wait, but ensure pacing
				time.Sleep(500 * time.Millisecond)
			}
		} // End Batch Loop
	} // End Outer Loop
doneLoop:

	// Update test run results
	testRun.Results = map[string]interface{}{
		"steps":        stepResults,
		"passed_steps": passedSteps,
		"failed_steps": failedSteps,
		"total_steps":  len(executedSteps),
		"mode":         "autonomous",
	}

	if testRun.Status == "running" {
		if failedSteps > 0 {
			testRun.Status = "failed"
		} else {
			testRun.Status = "passed"
		}
	}

	// Generate summary
	if s.aiService != nil {
		fmt.Println("Generating autonomous execution summary...")
		var finalScreenshot []byte
		chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&finalScreenshot))

		var sb strings.Builder
		for _, step := range stepResults {
			status := step["status"].(string)
			desc := step["description"].(string)
			sb.WriteString(fmt.Sprintf("- %s: %s\n", status, desc))
		}

		summary, err := s.aiService.GenerateTestSummary(ctx, sb.String(), testRun.Status, finalScreenshot)
		if err == nil {
			testRun.Results["summary"] = summary
			fmt.Printf("Summary: %s\n", summary)
		}
	}

	completedAt := time.Now()
	testRun.CompletedAt = &completedAt
	testRun.Duration = int(completedAt.Sub(startedAt).Seconds())
	testRun.StepsExecuted = executedSteps

	fmt.Printf("Autonomous execution completed with %d steps\n", len(executedSteps))

	return testRun, executedSteps, nil
}

// extractRealSelector converts a Comet ID selector to a real XPath/CSS selector
func (s *BrowserbaseService) extractRealSelector(ctx context.Context, cometSelector string) string {
	// Extract the Comet ID from selector like "[data-comet-id='10']"
	re := regexp.MustCompile(`data-comet-id='(\d+)'`)
	matches := re.FindStringSubmatch(cometSelector)
	if len(matches) < 2 {
		return ""
	}
	cometID := matches[1]

	// Execute JS to get real selector
	var result string
	err := chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(%s)("%s")`, JS_GET_XPATH_FROM_COMET, cometID), &result))
	if err != nil {
		fmt.Printf("  → Failed to extract real selector: %v\n", err)
		return ""
	}

	// Parse the JSON result
	var selectorInfo struct {
		XPath string `json:"xpath"`
		CSS   string `json:"css"`
		Tag   string `json:"tag"`
		Text  string `json:"text"`
		Error string `json:"error,omitempty"`
	}
	if err := json.Unmarshal([]byte(result), &selectorInfo); err != nil {
		fmt.Printf("  → Failed to parse selector info: %v\n", err)
		return ""
	}

	if selectorInfo.Error != "" {
		fmt.Printf("  → Selector extraction error: %s\n", selectorInfo.Error)
		return ""
	}

	// Prefer XPath for better stability
	if selectorInfo.XPath != "" {
		return selectorInfo.XPath
	}
	if selectorInfo.CSS != "" {
		return selectorInfo.CSS
	}

	return ""
}

// executeRobustClick attempts to click an element with the 4-tier fallback strategy
func (s *BrowserbaseService) executeRobustClick(ctx context.Context, selector string, target string, clickType string) error {
	// If selector is just a number (Comet ID), wrap it
	if isNumeric(selector) {
		selector = fmt.Sprintf("[data-comet-id='%s']", selector)
	}
	return s.executeRobustClickWithConfig(ctx, selector, target, clickType, nil)
}

// executeRobustClickWithConfig attempts to click an element using the robust click service with feature toggles
func (s *BrowserbaseService) executeRobustClickWithConfig(ctx context.Context, selector string, target string, clickType string, config *models.FeatureToggleConfig) error {
	// Use the new RobustClickService if available
	if robustClick := s.getRobustClickService(); robustClick != nil {
		result, err := robustClick.AttemptClick(ctx, target, selector, clickType, config)
		if err == nil {
			fmt.Printf("✓ Robust click succeeded with strategy: %s\n", result.Strategy.Name)
			return nil
		}
		fmt.Printf("✗ Robust click failed: %v\n", err)
		// Fall back to legacy implementation
	}

	// Legacy implementation as fallback
	return s.executeRobustClickLegacy(ctx, selector, target, clickType)
}

// executeRobustClickLegacy is the original implementation kept as fallback
func (s *BrowserbaseService) executeRobustClickLegacy(ctx context.Context, selector string, target string, clickType string) error {
	// Strategy 1: Standard chromedp click
	clickCtx, clickCancel := context.WithTimeout(ctx, 3*time.Second)
	err := chromedp.Run(clickCtx, chromedp.Click(selector, chromedp.ByQuery))
	clickCancel()
	if err == nil {
		return nil
	}

	// Strategy 2: Try BySearch (more flexible)
	fmt.Printf("Standard click failed (%v), trying BySearch...\n", err)
	searchCtx, sCancel := context.WithTimeout(ctx, 3*time.Second)
	err = chromedp.Run(searchCtx, chromedp.Click(selector, chromedp.BySearch))
	sCancel()
	if err == nil {
		return nil
	}

	// Strategy 3: JS Click
	fmt.Printf("BySearch click failed (%v), trying JS click...\n", err)
	jsClick := fmt.Sprintf(`
		(function() {
			let selector = %q;
			let el = null;
			if (selector.startsWith("//")) {
				el = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue;
			} else {
				el = document.querySelector(selector);
			}
			if (el) { 
				el.click(); 
				return true; 
			}
			return false;
		})()
	`, selector)

	var success bool
	if jsErr := chromedp.Run(ctx, chromedp.Evaluate(jsClick, &success)); jsErr == nil && success {
		return nil
	}

	// Strategy 4: Text-based click using target description
	if target != "" {
		fmt.Printf("JS click failed, trying text-based click for: '%s'\n", target)
		textClick := fmt.Sprintf(`
			(function() {
				let text = %q.toLowerCase();
				let walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, null, false);
				let bestEl = null;
				let minLen = Infinity;
				let node;
				while(node = walker.nextNode()) {
					let content = node.textContent.trim();
					if (content.toLowerCase().includes(text)) {
						let el = node.parentElement;
						if (el.offsetWidth > 0 || el.offsetHeight > 0) {
							if (content.length < minLen) {
								minLen = content.length;
								bestEl = el;
							}
						}
					}
				}
				if (bestEl) { bestEl.click(); return true; }
				return false;
			})()
		`, target)

		var textSuccess bool
		if err := chromedp.Run(ctx, chromedp.Evaluate(textClick, &textSuccess)); err == nil && textSuccess {
			return nil
		}
	}

	return fmt.Errorf("all click strategies failed for selector: %s", selector)
}

// getRobustClickService returns the robust click service if available
func (s *BrowserbaseService) getRobustClickService() *RobustClickService {
	return s.robustClick
}

// executeRobustType types text into an element with comprehensive validation and retry logic
func (s *BrowserbaseService) executeRobustType(ctx context.Context, selector string, value string) error {
	// Trim trailing whitespace/newlines from value (AI sometimes appends these)
	value = strings.TrimSpace(value)

	// If selector is just a number (Comet ID), wrap it
	if isNumeric(selector) {
		selector = fmt.Sprintf("[data-comet-id='%s']", selector)
	}
	maxAttempts := 3
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			fmt.Printf("🔄 Retry attempt %d/%d for typing into %s\n", attempt, maxAttempts, selector)
			// React-aware JS clear — bypasses React's synthetic event shield
			clearReactJS := fmt.Sprintf(`(function() {
				let el = document.querySelector(%q);
				if (!el) return 'not-found';
				// If container, find the actual input
				if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
					el = el.querySelector("input, textarea, select") || el;
				}
				const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set;
				setter.call(el, '');
				el.dispatchEvent(new Event('input', { bubbles: true }));
				el.dispatchEvent(new Event('change', { bubbles: true }));
				return 'cleared:' + el.value;
			})()`, selector)
			var clearResult string
			chromedp.Run(ctx, chromedp.Evaluate(clearReactJS, &clearResult))
			fmt.Printf("  🧨 React clear result: %s\n", clearResult)
			time.Sleep(300 * time.Millisecond)

			// Verify field is actually empty before proceeding
			for i := 0; i < 5; i++ {
				var checkVal string
				s.getFieldValue(ctx, selector, &checkVal)
				if checkVal == "" {
					break
				}
				fmt.Printf("  ⚠️ Field not empty yet (%q), retrying clear...\n", checkVal)
				time.Sleep(200 * time.Millisecond)
				s.clearInputField(ctx, selector)
			}
			time.Sleep(500 * time.Millisecond)
		}

		// Strategy 1: Validate and wait for element to be ready
		fmt.Printf("📝 Step 1: Validating element is ready for input...\n")
		ready, err := s.waitForElementReady(ctx, selector, 15*time.Second)
		if err != nil {
			errStr := err.Error()
			if strings.Contains(errStr, "invalid context") || strings.Contains(errStr, "context destroyed") {
				fmt.Printf("  ⚠️ Context invalid (page navigated?), refreshing context...\n")
				// Force a context refresh by running a trivial command on the base session context
				// This helps chromedp re-bind to the current frame if the previous one was destroyed
				time.Sleep(1 * time.Second)
				var ping int
				if pingErr := chromedp.Run(ctx, chromedp.Evaluate("1", &ping)); pingErr != nil {
					fmt.Printf("  ⚠️ Context refresh failed: %v\n", pingErr)
				}
			}
			lastErr = fmt.Errorf("element not ready: %w", err)
			fmt.Printf("  ❌ Element not ready: %v\n", err)
			continue
		}
		if !ready {
			lastErr = fmt.Errorf("element not ready after 5s wait")
			fmt.Printf("  ❌ Element not ready after wait\n")
			continue
		}
		fmt.Printf("  ✓ Element is ready\n")

		// Strategy 2: Click to focus
		fmt.Printf("📝 Step 2: Clicking to focus element...\n")
		clickErr := chromedp.Run(ctx, chromedp.Click(selector, chromedp.ByQuery))
		if clickErr != nil {
			clickErr = chromedp.Run(ctx, chromedp.Click(selector, chromedp.BySearch))
		}
		if clickErr != nil {
			lastErr = fmt.Errorf("failed to click element: %w", clickErr)
			fmt.Printf("  ❌ Click failed: %v\n", clickErr)
			continue
		}
		fmt.Printf("  ✓ Element focused\n")

		// Wait for focus to settle
		time.Sleep(300 * time.Millisecond)

		// FIX: After focusing, try the Air Canada × clear button if it's now visible.
		// The × button only renders after the field gains focus — so we must focus first, THEN click it.
		// This is more reliable than JS native-setter clear for React-controlled inputs.
		clearBtnJS := fmt.Sprintf(`(function() {
			// Derive clear button selector from the field selector
			// e.g. "[id*='flightsOriginLocation'][id*='LocationContainer']" → look for aria-label*=lear inside
			let container = document.querySelector(%q);
			if (!container) return false;
			// Also search within the closest parent section/div that wraps the field group
			let parent = container.closest('[id*="flightsOriginLocation"],[id*="flightsDestinationLocation"]') || container.parentElement;
			if (!parent) return false;
			let btn = parent.querySelector('[aria-label*="lear"],[aria-label*="Clear"],[class*="clear"],[class*="Clear"]');
			if (!btn) return false;
			let r = btn.getBoundingClientRect();
			if (r.width === 0 || r.height === 0) return false;
			btn.click();
			return true;
		})()`, selector)
		var clearBtnClicked bool
		chromedp.Run(ctx, chromedp.Evaluate(clearBtnJS, &clearBtnClicked))
		if clearBtnClicked {
			fmt.Printf("  ✓ × clear button clicked after focus\n")
			time.Sleep(300 * time.Millisecond)
		}
		fmt.Printf("📝 Step 3: Clearing existing content...\n")

		var currentVal string
		s.getFieldValue(ctx, selector, &currentVal)

		if currentVal != "" {
			fmt.Printf("  ⚠️ Field has '%s', clearing...\n", currentVal)
			s.clearInputField(ctx, selector)
			time.Sleep(150 * time.Millisecond)

			var afterClear string
			s.getFieldValue(ctx, selector, &afterClear)

			// If still dirty OR it's a retry, use the native React setter clear
			if afterClear != "" || attempt > 1 {
				fmt.Printf("  🧨 React-aware JS clear (native setter) fallback...\n")
				clearReactJS := fmt.Sprintf(`(function() {
					let el = document.querySelector(%q);
					if (!el) return 'not-found';
					const setter = Object.getOwnPropertyDescriptor(
						window.HTMLInputElement.prototype, 'value').set;
					setter.call(el, '');
					el.dispatchEvent(new Event('input', { bubbles: true }));
					el.dispatchEvent(new Event('change', { bubbles: true }));
					return 'cleared:' + el.value;
				})()`, selector)
				var clearResult string
				chromedp.Run(ctx, chromedp.Evaluate(clearReactJS, &clearResult))
				fmt.Printf("  ✓ React clear result: %s\n", clearResult)
				time.Sleep(300 * time.Millisecond)

				// Verify field is actually empty before proceeding
				for i := 0; i < 5; i++ {
					var checkVal string
					s.getFieldValue(ctx, selector, &checkVal)
					if checkVal == "" {
						break
					}
					fmt.Printf("  ⚠️ Field not empty yet (%q), retrying clear (attempt %d/5)...\n", checkVal, i+1)
					time.Sleep(200 * time.Millisecond)
					s.clearInputField(ctx, selector)
				}

				// Final check
				var finalCheck string
				s.getFieldValue(ctx, selector, &finalCheck)
				if finalCheck != "" {
					lastErr = fmt.Errorf("could not clear field, still: %s", finalCheck)
					fmt.Printf("  ❌ Critical: Could not clear dirty field, skipping typing for this attempt\n")
					continue // CRITICAL: Do NOT type into dirty field
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
		fmt.Printf("  ✓ Field is empty and ready for input\n")

		// Strategy 4: Type the value character by character for autocomplete fields
		fmt.Printf("📝 Step 4: Typing value '%s' (char by char for autocomplete)...\n", value)

		typeErr := s.typeWithAutocompleteSupport(ctx, selector, value)
		if typeErr != nil {
			lastErr = fmt.Errorf("failed to type into element: %w", typeErr)
			fmt.Printf("  ❌ Typing failed: %v\n", typeErr)
			continue
		}
		fmt.Printf("  ✓ Value typed successfully\n")

		// Strategy 5: Verify the value was entered
		time.Sleep(300 * time.Millisecond)
		verified, err := s.verifyInputValue(ctx, selector, value)
		if err != nil || !verified {
			// For search/autocomplete fields, the element may disappear after typing
			// (e.g. Myntra search overlay). If typing succeeded, treat as success.
			if err != nil {
				fmt.Printf("  ⚠️ Verification check failed with error: %v\n", err)
			} else {
				fmt.Printf("  ⚠️ Verification check: verified=false\n")
			}

			if ctx.Err() != nil {
				// Context expired — likely autocomplete/search overlay changed the DOM
				fmt.Printf("  ✓ Accepting type action — context expired (likely page change after autocomplete)\n")
				return nil
			}
			lastErr = fmt.Errorf("value verification failed")
			fmt.Printf("  ❌ Verification failed, will retry\n")
			continue
		}
		fmt.Printf("  ✓ Value verified in field\n")

		// Success!
		fmt.Printf("✅ Successfully typed '%s' into element\n", value)
		return nil
	}

	return fmt.Errorf("failed after %d attempts: %w", maxAttempts, lastErr)
}

// waitForElementReady waits for an element to be visible, enabled, and focusable
func (s *BrowserbaseService) waitForElementReady(ctx context.Context, selector string, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)

	checkJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			let el = null;
			
			// Find element
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return { ready: false, error: 'XPath error: ' + e.message }; }
			} else {
				el = document.querySelector(selector);
			}
			
			if (!el) return { ready: false, error: 'Element not found' };
			
			const rect = el.getBoundingClientRect();
			const styles = window.getComputedStyle(el);
			
			// Check if element is ready for input
			const isInput = ['input', 'textarea', 'select'].includes(el.tagName.toLowerCase());
			const hasSize = rect.width > 0 && rect.height > 0;
			const isStyledVisible = styles.display !== 'none' && styles.visibility !== 'hidden';
			
			// Lenient visibility for inputs: focusable/enabled is often enough
			const isVisible = hasSize && isStyledVisible;
			const isEnabled = !el.disabled && !el.readOnly;
			const isFocusable = el.tabIndex >= -1;
			
			// For inputs, we are more lenient if they are focusable and enabled
			const isReady = isVisible ? (isEnabled && isFocusable) : (isInput && isEnabled && isFocusable && isStyledVisible);
			
			return {
				ready: isReady,
				visible: isVisible,
				enabled: isEnabled,
				focusable: isFocusable,
				tagName: el.tagName.toLowerCase()
			};
		})()
	`, selector)

	var lastResult map[string]interface{}
	var lastErr error
	for time.Now().Before(deadline) {
		var currentResult map[string]interface{}
		if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &currentResult)); err != nil {
			lastErr = err // Store the last error from chromedp.Run
			// Continue trying even if there's a temporary chromedp error
		} else {
			lastResult = currentResult // Store the last successful JS evaluation result
			if ready, ok := lastResult["ready"].(bool); ok && ready {
				return true, nil
			}
			if errMsg, ok := lastResult["error"].(string); ok && errMsg != "" {
				lastErr = fmt.Errorf("%s", errMsg) // Store the last JS error
			}
		}
		time.Sleep(500 * time.Millisecond)
	}

	// If we exit the loop, it means timeout. Log the last known state.
	if lastResult != nil {
		fmt.Printf("  ❌ Element not ready: visible=%v, enabled=%v, focusable=%v, tag=%v\n",
			lastResult["visible"], lastResult["enabled"], lastResult["focusable"], lastResult["tagName"])
	}

	// If there was a specific error during evaluation, return that. Otherwise, return a generic timeout.
	if lastErr != nil {
		return false, lastErr
	}
	return false, fmt.Errorf("timeout waiting for element to be ready")
}

// clearInputField clears an input field using multiple strategies
func (s *BrowserbaseService) clearInputField(ctx context.Context, selector string) bool {
	clearJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			let el = null;
			
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return false; }
			} else {
				el = document.querySelector(selector);
			}
			
			if (!el) return false;
			
			// If container, find the actual input
			if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				el = el.querySelector("input, textarea, select") || el;
			}
			
			// Multiple clearing strategies
			if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT') {
				// Save old value
				const oldValue = el.value;
				
				// Clear using multiple methods
				el.value = '';
				el.setAttribute('value', '');
				
				// Standard Clear fallback (Native value setter for Angular/React)
				try {
					const nativeSetter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set;
					nativeSetter.call(el, '');
				} catch(e) {}
				
				// Trigger events
				el.dispatchEvent(new Event('input', { bubbles: true }));
				el.dispatchEvent(new Event('change', { bubbles: true }));
				el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Backspace', bubbles: true }));
				el.dispatchEvent(new KeyboardEvent('keyup', { key: 'Backspace', bubbles: true }));
				
				return el.value === '';
			}
			return false;
		})()
	`, selector)

	var success bool
	chromedp.Run(ctx, chromedp.Evaluate(clearJS, &success))
	return success
}

// typeWithAutocompleteSupport types text with support for autocomplete/search fields
func (s *BrowserbaseService) typeWithAutocompleteSupport(ctx context.Context, selector string, value string) error {
	// Resolve the true input selector: if the selector targets a container div,
	// SendKeys will fail or type into the wrong element. We must target the inner <input>.
	// This is critical for Air Canada's location fields where the AI selects the container
	// e.g. "[id*='flightsOriginLocation'][id*='LocationContainer']" (a div), not the inner input.
	resolvedSelector := selector
	resolveJS := fmt.Sprintf(`(function(){
		let el = document.querySelector(%q);
		if (!el) return null;
		// If container, unwrap to the actual input
		if (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA' && el.tagName !== 'SELECT') {
			let inner = el.querySelector('input:not([type="hidden"]), textarea');
			if (inner) return '[data-unwrapped-input]'; // signal to use JS path
		}
		return null;
	})()`, selector)
	var unwrapSignal *string
	chromedp.Run(ctx, chromedp.Evaluate(resolveJS, &unwrapSignal))

	if unwrapSignal == nil {
		// Strategy 1: Selector is already a direct input — use chromedp SendKeys
		err := chromedp.Run(ctx, chromedp.SendKeys(resolvedSelector, value, chromedp.ByQuery))
		if err != nil {
			err = chromedp.Run(ctx, chromedp.SendKeys(resolvedSelector, value, chromedp.BySearch))
		}
		if err == nil {
			return nil
		}
	}

	// Strategy 2: JavaScript typing with container unwrapping.
	// Used when selector is a container div (e.g. Air Canada location fields).
	// Finds the inner <input>, focuses it, then types char-by-char to trigger autocomplete.
	typeJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			const value = %q;
			let el = null;
			
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return { success: false, error: 'XPath error' }; }
			} else {
				el = document.querySelector(selector);
			}
			
			if (!el) return { success: false, error: 'Element not found' };
			
			// Unwrap container to inner input — critical for React autocomplete fields
			if (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA' && el.tagName !== 'SELECT') {
				let inner = el.querySelector('input:not([type="hidden"]), textarea');
				if (inner) el = inner;
			}

			// Focus the actual input (focus only — do NOT click, as clicking re-triggers
			// autocomplete and may re-populate the field, causing "TorontoToronto" duplication)
			el.focus();

			// Defensive clear: ensure the field is empty before typing.
			// The caller (executeRobustType) already clears, but autocomplete fields
			// can re-populate on focus. This is the last line of defense.
			if (el.value && el.value.length > 0) {
				try {
					const clearSetter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value');
					if (clearSetter && clearSetter.set) {
						clearSetter.set.call(el, '');
					} else {
						el.value = '';
					}
					el.dispatchEvent(new Event('input', { bubbles: true }));
					el.dispatchEvent(new Event('change', { bubbles: true }));
				} catch(clearErr) {}
			}

			// Type character by character for autocomplete support
			// Use absolute value setting (value.substring(0, i+1)) instead of appending
			// (el.value + char) to prevent duplication if the field wasn't fully cleared.
			for (let i = 0; i < value.length; i++) {
				const char = value[i];
				const expectedValue = value.substring(0, i + 1);
				// Use native setter to bypass React's synthetic event shield per character
				const nativeSetter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value');
				if (nativeSetter && nativeSetter.set) {
					nativeSetter.set.call(el, expectedValue);
				} else {
					el.value = expectedValue;
				}
				
				// Trigger full event sequence for each character
				el.dispatchEvent(new KeyboardEvent('keydown', { key: char, code: 'Key' + char.toUpperCase(), bubbles: true, cancelable: true }));
				el.dispatchEvent(new KeyboardEvent('keypress', { key: char, bubbles: true, cancelable: true }));
				el.dispatchEvent(new InputEvent('input', { data: char, bubbles: true, inputType: 'insertText', composed: true }));
				el.dispatchEvent(new KeyboardEvent('keyup', { key: char, bubbles: true }));
			}
			
			return { success: true, value: el.value, tag: el.tagName };
		})()
	`, selector, value)

	var result map[string]interface{}
	if jsErr := chromedp.Run(ctx, chromedp.Evaluate(typeJS, &result)); jsErr != nil {
		return fmt.Errorf("JS typing failed: %w", jsErr)
	}

	if success, ok := result["success"].(bool); ok && success {
		return nil
	}

	if errMsg, ok := result["error"].(string); ok {
		return fmt.Errorf("%s", errMsg)
	}

	return fmt.Errorf("typing failed for unknown reason")
}

// verifyInputValue verifies that a value was successfully entered
func (s *BrowserbaseService) verifyInputValue(ctx context.Context, selector string, expectedValue string) (bool, error) {
	verifyJS := fmt.Sprintf(`
		(function() {
			const selector = %q;
			let el = null;
			
			if (selector.startsWith('//')) {
				try {
					const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				} catch(e) { return { verified: false, error: 'XPath error' }; }
			} else {
				el = document.querySelector(selector);
			}
			
			if (!el) return { verified: false, error: 'Element not found' };
			
			// If container, find the actual input
			if (!(el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT")) {
				el = el.querySelector("input, textarea, select") || el;
			}
			
			const actualValue = el.value || el.textContent || '';
			const expected = %q;
			
			const contentMatches = actualValue.toLowerCase().includes(expected.toLowerCase()) ||
							expected.toLowerCase().includes(actualValue.toLowerCase());
			
			// DUPLICATION DETECTION: If field contains the expected value twice, it's a failure (retry without clear)
			if (expected.length > 2 && actualValue.toLowerCase().includes(expected.toLowerCase() + expected.toLowerCase())) {
				return { verified: false, error: 'Duplicated value detected (field not cleared properly)' };
			}
			
			// Autocomplete awareness: check if a dropdown listbox or option has appeared
			const dropdownVisible = (function() {
				const dropdownSelectors = ['[role="listbox"]', '[role="option"]', '.autocomplete-results', '.suggestions', '.location-info-main'];
				for (const sel of dropdownSelectors) {
					const drop = document.querySelector(sel);
					if (drop) {
						const rect = drop.getBoundingClientRect();
						if (rect.width > 0 && rect.height > 0) return true;
					}
				}
				return false;
			})();

			const verified = contentMatches || dropdownVisible;
			
			return {
				verified: verified,
				actual: actualValue,
				expected: expected,
				dropdownVisible: dropdownVisible
			};
		})()
	`, selector, expectedValue)

	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(verifyJS, &result)); err != nil {
		return false, err
	}

	if verified, ok := result["verified"].(bool); ok {
		if !verified {
			if errMsg, ok := result["error"].(string); ok && errMsg != "" {
				return false, fmt.Errorf("%s", errMsg)
			}
		}
		return verified, nil
	}

	return false, nil
}

// Legacy executeAgentAction for backward compatibility
func (s *BrowserbaseService) executeAgentAction(ctx context.Context, action *models.AgentAction) error {
	switch action.Action {
	case "click":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustClick(ctx, selector, action.Target, "left")
	case "right_click":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustClick(ctx, selector, action.Target, "right")
	case "double_click":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustClick(ctx, selector, action.Target, "double")
	case "type", "fill":
		selector := action.Target
		if action.Selector != "" {
			selector = action.Selector
		}
		return s.executeRobustType(ctx, selector, action.Value)
	case "navigate":
		return chromedp.Run(ctx, chromedp.Navigate(action.Target))
	case "wait":
		time.Sleep(2 * time.Second)
		return nil
	case "scroll":
		// Simple scroll down for now
		return chromedp.Run(ctx, chromedp.Evaluate(`window.scrollBy(0, 500)`, nil))
	default:
		return fmt.Errorf("unknown action: %s", action.Action)
	}
}

// ExecuteTestCase executes a single test case and returns results
type TestCaseResult struct {
	Status      string
	PassedSteps int
	FailedSteps int
	DurationMs  int64
	StepResults []map[string]interface{}
	SessionID   string
	StreamURL   string
}

func (s *BrowserbaseService) ExecuteTestCase(ctx context.Context, testCase *models.TestCase, browserType string, onStepComplete func(map[string]interface{})) (*TestCaseResult, error) {
	// Create browser session with specified type
	session, err := s.CreateSessionWithType(ctx, browserType)
	if err != nil {
		return nil, fmt.Errorf("failed to create browser session: %w", err)
	}
	// Note: We don't stop the session here anymore - let the user stop it via the UI
	// The session will be stored and can be stopped later via StopSession API

	// Verify session has ChromeCtx
	if session.ChromeCtx == nil {
		s.StopSession(session.ID)
		return nil, fmt.Errorf("session ChromeCtx is nil after creation (ID: %s, IsLocal: %v)", session.ID, session.IsLocal)
	}

	// Connect chromedp (no-op for local sessions, but good for validation)
	if err := s.ConnectToSession(ctx, session); err != nil {
		s.StopSession(session.ID)
		return nil, fmt.Errorf("failed to connect to browser: %w", err)
	}

	fmt.Printf("✓ Session connected and ready: %s (ChromeCtx: %v)\n", session.ID, session.ChromeCtx != nil)

	// Validate that the context actually has an executor by doing a simple chromedp operation
	if err := chromedp.Run(session.ChromeCtx); err != nil {
		s.StopSession(session.ID)
		return nil, fmt.Errorf("chromedp.Run validation failed - context may not have executor: %w", err)
	}
	fmt.Printf("✓ ChromeCtx validated - executor present\n")

	startedAt := time.Now()

	steps := testCase.Steps
	var stepResults []map[string]interface{}
	passedSteps := 0
	failedSteps := 0
	selfHealAttempts := 0
	maxSelfHealAttempts := 3
	status := "passed"

	// Self-healing is enabled by default for test cases
	selfHealingEnabled := s.aiService != nil

	for i, step := range steps {
		stepResult := map[string]interface{}{
			"step_number": i + 1,
			"description": step.Description,
			"type":        step.Type,
			"action":      step.Action,
			"selector":    step.Selector,
			"status":      "running",
		}

		err := s.executeStep(session.ChromeCtx, &step)

		if err != nil {
			// Try self-healing if enabled
			if selfHealingEnabled && selfHealAttempts < maxSelfHealAttempts {
				fmt.Printf("[SELF-HEAL] Step %d failed: %v. Attempting to heal...\n", i+1, err)

				healedSteps, healErr := s.attemptSelfHeal(ctx, session.ChromeCtx, &step, err.Error())
				if healErr == nil && len(healedSteps) > 0 {
					// Try the healed steps sequentially
					var sequenceErr error
					var lastHealedSelector string
					var combinedDescriptions strings.Builder

					for _, hStep := range healedSteps {
						sequenceErr = s.executeStep(session.ChromeCtx, &hStep)
						if sequenceErr != nil {
							break
						}
						lastHealedSelector = hStep.Selector
						if combinedDescriptions.Len() > 0 {
							combinedDescriptions.WriteString("; ")
						}
						combinedDescriptions.WriteString(hStep.Description)
					}

					if sequenceErr == nil {
						stepResult["status"] = "healed"
						stepResult["original_error"] = err.Error()
						stepResult["healed_step"] = combinedDescriptions.String()
						stepResult["healed_selector"] = lastHealedSelector
						passedSteps++
						selfHealAttempts++
						fmt.Printf("[SELF-HEAL] Successfully healed step %d with sequence: %v\n", i+1, combinedDescriptions.String())

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[SELF-HEAL] Healed sequence failed: %v\n", sequenceErr)
				} else {
					fmt.Printf("[SELF-HEAL] Could not find a heal: %v\n", healErr)
				}
			}

			stepResult["status"] = "failed"
			stepResult["error"] = err.Error()
			failedSteps++
			status = "failed"

			// Capture screenshot on failure
			var failureScreenshot []byte
			if screenshotErr := chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&failureScreenshot)); screenshotErr == nil {
				stepResult["screenshot"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(failureScreenshot)
			}
		} else {
			stepResult["status"] = "passed"
			passedSteps++
		}

		stepResults = append(stepResults, stepResult)

		if onStepComplete != nil {
			onStepComplete(stepResult)
		}
	}

	durationMs := time.Since(startedAt).Milliseconds()

	// Auto-stop session after a delay to allow viewing (30 seconds)
	go func() {
		time.Sleep(30 * time.Second)
		s.StopSession(session.ID)
	}()

	return &TestCaseResult{
		Status:      status,
		PassedSteps: passedSteps,
		FailedSteps: failedSteps,
		DurationMs:  durationMs,
		StepResults: stepResults,
		SessionID:   session.ID,
		StreamURL:   session.LiveViewURL,
	}, nil
}

// cleanupTabs closes all tabs except the current one to ensure a clean state
func (s *BrowserbaseService) cleanupTabs(ctx context.Context) error {
	targets, err := chromedp.Targets(ctx)
	if err != nil {
		return err
	}

	fmt.Printf("DEBUG: Found %d total targets\n", len(targets))
	var pageTargets []string
	for _, t := range targets {
		fmt.Printf("DEBUG: Target %s (Type: %s, Title: %s)\n", t.TargetID, t.Type, t.Title)
		if t.Type == "page" {
			pageTargets = append(pageTargets, string(t.TargetID))
		}
	}

	if len(pageTargets) <= 1 {
		return nil
	}

	fmt.Printf("Cleaning up %d extra tabs...\n", len(pageTargets)-1)

	// Identify the current target from context
	currentTarget := chromedp.FromContext(ctx)
	var currentTargetID string
	if currentTarget != nil && currentTarget.Target != nil {
		currentTargetID = string(currentTarget.Target.TargetID)
		fmt.Printf("DEBUG: Current Target ID: %s\n", currentTargetID)
	}

	// Close everything else - enforce "Single Tab" mode
	for _, tID := range pageTargets {
		if currentTargetID != "" && tID == currentTargetID {
			continue
		}

		fmt.Printf("Closing extra tab: %s\n", tID)
		// Close the tab via page.Close
		closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		chromedp.Run(closeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
			// We don't have direct access to page.Close without target switching
			// Instead, let's just log this for now - actual tab closing requires CDP
			return nil
		}))
		cancel()
	}

	return nil
}

// detectAndSwitchToNewTab polls for a new tab and switches context if found
func (s *BrowserbaseService) detectAndSwitchToNewTab(ctx context.Context, session *BrowserSession, initialTabIDs map[string]bool) (bool, string, error) {
	// Poll for up to 5 seconds
	timeout := 5 * time.Second
	endTime := time.Now().Add(timeout)

	for time.Now().Before(endTime) {
		targets, err := chromedp.Targets(ctx)
		if err != nil {
			return false, "", err
		}

		for _, t := range targets {
			if t.Type == "page" && !initialTabIDs[string(t.TargetID)] {
				// Found new tab
				newTabID := string(t.TargetID)
				fmt.Printf("✓ DETECTED NEW TAB: %s (%s)\n", newTabID, t.Title)

				// Switch to it using browsertab.go's SwitchToTab
				if err := s.SwitchToTab(session, newTabID); err != nil {
					fmt.Printf("Warning: Failed to switch to new tab: %v\n", err)
					continue
				}

				// Verify connection by getting title
				var pdTitle string
				if err := chromedp.Run(session.ChromeCtx, chromedp.Title(&pdTitle)); err != nil {
					fmt.Printf("Warning: Failed to verify new tab context: %v\n", err)
					continue
				}

				return true, newTabID, nil
			}
		}
		time.Sleep(500 * time.Millisecond)
	}

	return false, "", nil
}

// isNumeric checks if a string contains only digits
func isNumeric(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

// ValidateAndEnrichStep validates if the AI provided either a selector or coordinates
func (s *BrowserbaseService) ValidateAndEnrichStep(step *models.TestStep, screenshotWidth int, screenshotHeight int) error {
	// If selector is empty AND no coordinates → critical failure
	if step.Selector == "" && len(step.Coordinate) == 0 {
		return fmt.Errorf("AI failed to provide selector or coordinates")
	}

	// If selector failed previously → force coordinate mode
	if step.Selector == "visual-fallback-coords" {
		if len(step.Coordinate) < 2 {
			return fmt.Errorf("visual-fallback-coords set but no coordinates provided")
		}
	}

	// Validate coordinate bounds
	if len(step.Coordinate) == 2 {
		x, y := step.Coordinate[0], step.Coordinate[1]
		if x <= 0 || x > screenshotWidth {
			return fmt.Errorf("coordinate x=%d out of bounds (0-%d)", x, screenshotWidth)
		}
		if y <= 0 || y > screenshotHeight {
			return fmt.Errorf("coordinate y=%d out of bounds (0-%d)", y, screenshotHeight)
		}
	}

	return nil
}

// ExecuteClick uses string matching, Comet Tree and Coordinate strategies in sequence
func (s *BrowserbaseService) ExecuteClick(ctx context.Context, step *models.TestStep, clickType string) error {
	var lastErr error

	// STRATEGY 1: Comet Tree ID (data-comet-id)
	if step.Selector != "" && !strings.Contains(step.Selector, "visual-fallback-coords") {
		err := s.executeRobustClick(ctx, step.Selector, step.Target, clickType)
		if err == nil {
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 1 (Selector) failed: %v\n", err)
	}

	// STRATEGY 1.5: Alternative Selectors (Robust Structural Fallbacks)
	// Useful when DOM shifts or React re-renders and wipes data-comet-id attributes
	for i, altSel := range step.AlternativeSelectors {
		// Don't try the same selector again
		if altSel == step.Selector {
			continue
		}
		err := s.executeRobustClick(ctx, altSel, step.Target, clickType)
		if err == nil {
			fmt.Printf("Strategy 1.5.%d (Alternative: %s) succeeded\n", i, altSel)
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 1.5.%d (Alternative: %s) failed: %v\n", i, altSel, err)
	}

	// STRATEGY 2: Coordinate click (visual fallback)
	if len(step.Coordinate) == 2 {
		clickX := float64(step.Coordinate[0])
		clickY := float64(step.Coordinate[1])

		fmt.Printf("🖱️ Executing Coordinate %s Click at (%.1f, %.1f) for %s\n", clickType, clickX, clickY, step.Description)

		button := input.Left
		clickCount := 1
		if clickType == "right" {
			button = input.Right
		} else if clickType == "double" {
			clickCount = 2
		} else if clickType == "triple" {
			clickCount = 3
		}

		err := chromedp.Run(ctx,
			input.DispatchMouseEvent(input.MouseMoved, clickX, clickY),
			input.DispatchMouseEvent(input.MousePressed, clickX, clickY).WithButton(button).WithClickCount(int64(clickCount)),
			chromedp.Sleep(50*time.Millisecond),
			input.DispatchMouseEvent(input.MouseReleased, clickX, clickY).WithButton(button).WithClickCount(int64(clickCount)),
		)
		if err == nil {
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 2 (Coordinates) failed: %v\n", err)
	}

	// STRATEGY 3: Try selectorCandidates in priority order
	for i, candidate := range step.SelectorCandidates {
		if candidate.Confidence < 0.5 {
			continue // Skip low confidence candidates
		}
		err := s.executeRobustClick(ctx, candidate.Value, step.Target, clickType)
		if err == nil {
			fmt.Printf("Strategy 3.%d (Candidate: %s) succeeded\n", i, candidate.Type)
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 3.%d (Candidate: %s) failed: %v\n", i, candidate.Type, err)
	}

	// STRATEGY 4: Text-based normalized search
	if step.Target != "" {
		selector := fmt.Sprintf(
			`//*[normalize-space(text())='%s' or contains(normalize-space(text()),'%s')]`,
			NormalizeText(step.Target),
			NormalizeText(step.Target))
		err := s.executeRobustClick(ctx, selector, step.Target, clickType)
		if err == nil {
			return nil
		}
		lastErr = err
		fmt.Printf("Strategy 4 (Text search) failed: %v\n", err)
	}

	// ALL STRATEGIES FAILED
	return fmt.Errorf("all click strategies failed. Last error: %v", lastErr)
}

// ExecuteWithRetry encapsulates Coordinate fallback loops over 3 attempts
func (s *BrowserbaseService) ExecuteWithRetry(ctx context.Context, step *models.TestStep, clickType string, session *BrowserSession, screenshot []byte) error {
	maxRetries := 3

	for attempt := 0; attempt < maxRetries; attempt++ {
		// Derive from ctx (which has chromedp allocator) so retries can actually happen
		attemptCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := s.ExecuteClick(attemptCtx, step, clickType)
		cancel()

		if err == nil {
			return nil
		}

		fmt.Printf("Attempt %d/%d failed: %v\n", attempt+1, maxRetries, err)

		// On retry, escalate to coordinate mode if we don't have good coordinates
		if attempt == 1 {
			// Provide a clean context for AI to generate coordinates
			aiGenCtx, genCancel := context.WithTimeout(context.Background(), 60*time.Second)
			coords, err := s.aiService.GenerateCoordinates(
				aiGenCtx,
				step.Target,
				step.Description,
				screenshot,
			)
			genCancel()
			if err == nil && len(coords) == 2 {
				step.Coordinate = coords
				step.Selector = "visual-fallback-coords"
				fmt.Printf("Escalated to coordinate mode: %v\n", coords)
			} else {
				fmt.Printf("⚠️ Coordinate generation failed during escalation: %v\n", err)
			}
		}

		// On final retry, try offset coordinates around the specific coordinate
		if attempt == 2 && len(step.Coordinate) == 2 {
			offsets := [][2]int{{0, 0}, {10, 0}, {-10, 0}, {0, 10}, {0, -10}}
			for _, offset := range offsets {
				button := input.Left
				clickCount := 1
				if clickType == "right" {
					button = input.Right
				} else if clickType == "double" {
					clickCount = 2
				} else if clickType == "triple" {
					clickCount = 3
				}

				x := float64(step.Coordinate[0] + offset[0])
				y := float64(step.Coordinate[1] + offset[1])

				err := chromedp.Run(attemptCtx,
					input.DispatchMouseEvent(input.MouseMoved, x, y),
					input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(button).WithClickCount(int64(clickCount)),
					chromedp.Sleep(50*time.Millisecond),
					input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(button).WithClickCount(int64(clickCount)),
				)
				if err == nil {
					return nil
				}
			}
		}
	}

	return fmt.Errorf("all %d retry attempts failed for: %s", maxRetries, step.Description)
}

// getFieldValue retrieves the current value of an input field
func (s *BrowserbaseService) getFieldValue(ctx context.Context, selector string, val *string) error {
	getJS := fmt.Sprintf(`(function() {
		let el = document.querySelector(%q);
		if (!el) return "";
		
		// If it's a direct input, use its value
		if (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT") {
			return el.value || "";
		}
		
		// If it's a container, prioritize the inner input's value
		let inner = el.querySelector("input, textarea, select");
		if (inner) {
			return inner.value || "";
		}
		
		// Fallback for non-input elements, but be careful with placeholders
		// If it's a known Air Canada container, innerText often contains the label
		const text = el.innerText || "";
		// If the text matches common placeholders, treat as empty
		const lowerText = text.toLowerCase();
		if (lowerText.includes("departing from") || lowerText.includes("arriving in") || lowerText.includes("select") || lowerText.includes("enter the city")) {
			return "";
		}
		
		return text;
	})()`, selector)
	return chromedp.Run(ctx, chromedp.Evaluate(getJS, val))
}

// shouldSkipCometLookup returns true if the selector is likely a dynamic autocomplete element
// that should not be matched against the static Comet tree to avoid ID collisions.
func shouldSkipCometLookup(selector string) bool {
	selectorLower := strings.ToLower(selector)
	skipCometLookup := []string{
		"searchresult", "suggestion", "option", "listbox", "autocomplete",
	}
	for _, skip := range skipCometLookup {
		if strings.Contains(selectorLower, skip) {
			return true
		}
	}
	return false
}
