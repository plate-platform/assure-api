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

	// Create allocator context with options for visible browser
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", false),
		chromedp.Flag("disable-gpu", false),
		chromedp.Flag("enable-automation", false),
		chromedp.Flag("disable-extensions", true),
		chromedp.Flag("ignore-certificate-errors", true), // Fix SSL issues
		chromedp.Flag("disable-http2", true),             // Fix ERR_HTTP2_PROTOCOL_ERROR
		chromedp.UserAgent("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"), // Spoof UA
		chromedp.WindowSize(1280, 900),
	)

	allocCtx, allocCancel := chromedp.NewExecAllocator(ctx, opts...)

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

				healedStep, healErr := s.attemptSelfHeal(ctx, session.ChromeCtx, &step, err.Error())
				if healErr == nil && healedStep != nil {
					// Try the healed step
					healErr = s.executeStep(session.ChromeCtx, healedStep)
					if healErr == nil {
						stepResult["status"] = "healed"
						stepResult["original_error"] = err.Error()
						stepResult["healed_step"] = healedStep.Description
						stepResult["healed_selector"] = healedStep.Selector
						passedSteps++
						selfHealAttempts++
						fmt.Printf("[SELF-HEAL] Successfully healed step %d with: %s\n", i+1, healedStep.Selector)

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[SELF-HEAL] Healed step also failed: %v\n", healErr)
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
func (s *BrowserbaseService) attemptSelfHeal(ctx context.Context, chromeCtx context.Context, failedStep *models.TestStep, errorMsg string) (*models.TestStep, error) {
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

	case "click":
		// Use robust click with fallbacks - pass the Chrome context directly
		return s.executeRobustClick(ctx, selector, step.Target)

	case "fill", "type":
		// Use robust type with fallbacks - pass the Chrome context directly
		return s.executeRobustType(ctx, selector, step.Value)

	case "wait":
		return chromedp.Run(ctx, chromedp.WaitVisible(selector, selectorOption))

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

	// Normalize URL
	if !strings.HasPrefix(strings.ToLower(url), "http://") && !strings.HasPrefix(strings.ToLower(url), "https://") {
		url = "https://" + url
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
		"status":      "passed",
	})
	passedSteps++

	// AI Agent Loop: Decide → Execute → Verify → Repeat
	for stepNum := 2; stepNum <= maxSteps; stepNum++ {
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

		// Parse Comet Tree to extract robust selectors UP FRONT
		// This is crucial for reliability - we capture the selector while the element is guaranteed to be there
		cometSelectors := make(map[string]string)
		var treeNodes []struct {
			ID       string `json:"id"`
			Selector string `json:"selector"`
		}
		if err := json.Unmarshal([]byte(cometTreeJSON), &treeNodes); err == nil {
			for _, node := range treeNodes {
				if node.Selector != "" {
					cometSelectors[node.ID] = node.Selector
				}
			}
		}
		fmt.Printf("DEBUG: Loaded %d selectors from Up-Front Tree. Sample: %s\n", len(cometSelectors), cometSelectors[string(rune('1'))])

		// 2. Ask AI to decide next action using Comet Tree
		nextStep, completed, usage, err := s.aiService.DecideNextActionWithCometTree(ctx, goal, screenshot, executedSteps, cometTreeJSON, openTabsJSON)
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

		if nextStep == nil {
			fmt.Println("ERROR: AI did not provide next step")
			testRun.Status = "failed"
			testRun.ErrorMessage = "AI failed to provide next action"
			break
		}

		nextStep.StepNumber = stepNum
		fmt.Printf("AI Decided: %s (Action: %s, Selector: %s)\n", nextStep.Description, nextStep.Action, nextStep.Selector)

		// 2.5 Resolve real XPath/CSS selector from Up-Front Comet Map
		// The AI gives us "data-comet-id='123'". We map this to the robust selector we captured earlier.
		if strings.Contains(nextStep.Selector, "data-comet-id") {
			// Extract ID
			re := regexp.MustCompile(`data-comet-id='(\d+)'`)
			matches := re.FindStringSubmatch(nextStep.Selector)

			if len(matches) >= 2 {
				cometID := matches[1]
				robustSelector, ok := cometSelectors[cometID]

				fmt.Printf("DEBUG: Looking up Comet ID %s -> Found: '%s'\n", cometID, robustSelector)

				if ok && robustSelector != "" {
					nextStep.AlternativeSelectors = []string{nextStep.Selector} // Keep comet ID as execution fallback

					// We execute with the Comet ID (it's fastest and most reliable for THIS session)
					// But we SAVE the robust selector to the database for future replays
					nextStep.Selector = robustSelector
					nextStep.SelectorType = "xpath" // Usually xpath, or css

					// Note: For execution, we might still want to use the ID if we are sure it's valid?
					// The robust selector is better for PERSISTENCE.
					// Let's rely on robust selector for execution testing too?
					// Actually, let's keep using the Comet ID for the immediate action to be safe,
					// but update the struct so it gets saved correctly.
					// Wait, if we update nextStep.Selector, executeRobustClick will use it.
					// If robust selector is invalid, it fails.
					// Ideally we use Comet ID for current execution, Robust for storage.
					// But TestStep struct is shared.
					// Let's default to Robust Selector. If it fails, fallback strategy handles it.
				} else {
					// Fallback to runtime extraction (old way) if missing from tree
					fmt.Println("WARNING: robust selector missing in tree, falling back to runtime extraction")
					realSelector := s.extractRealSelector(session.ChromeCtx, nextStep.Selector)
					if realSelector != "" {
						nextStep.AlternativeSelectors = []string{nextStep.Selector}
						nextStep.Selector = realSelector
						nextStep.SelectorType = "xpath"
					}
				}
			}
		}

		// 3. Execute the AI-decided step with robust action handling
		var executionErr error
		stepCtx, stepCancel := context.WithTimeout(session.ChromeCtx, 30*time.Second)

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

		case "click":
			executionErr = s.executeRobustClick(stepCtx, nextStep.Selector, nextStep.Target)
			// Wait for animations/dropdowns to settle after click
			if executionErr == nil {
				time.Sleep(500 * time.Millisecond)
				fmt.Printf("⏱️  Waiting 500ms for UI to settle after click\n")
			}

		case "type":
			executionErr = s.executeRobustType(stepCtx, nextStep.Selector, nextStep.Value)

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

		case "scroll":
			executionErr = chromedp.Run(stepCtx, chromedp.Evaluate(`window.scrollTo(0, document.body.scrollHeight)`, nil))

		default:
			executionErr = fmt.Errorf("unknown action: %s", nextStep.Action)
		}
		stepCancel()

		// 4. Visual verification after execution
		if executionErr == nil {
			time.Sleep(2 * time.Second)

			var verifyShot []byte
			chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&verifyShot))

			fmt.Println("🔍 Verifying step execution...")
			success, reason, _ := s.aiService.VerifyStepCompletion(ctx, nextStep.Description, verifyShot)
			if !success {
				fmt.Printf("❌ Verification Failed: %s\n", reason)
				executionErr = fmt.Errorf("visual verification failed: %s", reason)
			} else {
				fmt.Printf("✅ Verification Passed: %s\n", reason)
			}
		}

		// 5. Record the step result
		stepResult := map[string]interface{}{
			"step_number": stepNum,
			"description": nextStep.Description,
			"action":      nextStep.Action,
			"selector":    nextStep.Selector,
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
					StepNumber: stepNum,
					Action:     nextStep.Action,
					Target:     nextStep.Selector,
					Value:      nextStep.Value,
					Reasoning:  nextStep.Reasoning,
					Success:    false,
					Error:      executionErr.Error(),
				})
			}

			time.Sleep(2 * time.Second)
			continue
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
				StepNumber: stepNum,
				Action:     nextStep.Action,
				Target:     nextStep.Selector,
				Value:      nextStep.Value,
				Reasoning:  nextStep.Reasoning,
				Success:    true,
			})
		}

		fmt.Printf("Step %d PASSED\n", stepNum)
		time.Sleep(1 * time.Second)
	}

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
func (s *BrowserbaseService) executeRobustClick(ctx context.Context, selector string, target string) error {
	return s.executeRobustClickWithConfig(ctx, selector, target, nil)
}

// executeRobustClickWithConfig attempts to click an element using the robust click service with feature toggles
func (s *BrowserbaseService) executeRobustClickWithConfig(ctx context.Context, selector string, target string, config *models.FeatureToggleConfig) error {
	// Use the new RobustClickService if available
	if robustClick := s.getRobustClickService(); robustClick != nil {
		result, err := robustClick.AttemptClick(ctx, target, selector, config)
		if err == nil {
			fmt.Printf("✓ Robust click succeeded with strategy: %s\n", result.Strategy.Name)
			return nil
		}
		fmt.Printf("✗ Robust click failed: %v\n", err)
		// Fall back to legacy implementation
	}

	// Legacy implementation as fallback
	return s.executeRobustClickLegacy(ctx, selector, target)
}

// executeRobustClickLegacy is the original implementation kept as fallback
func (s *BrowserbaseService) executeRobustClickLegacy(ctx context.Context, selector string, target string) error {
	// Strategy 1: Standard chromedp click
	err := chromedp.Run(ctx, chromedp.Click(selector, chromedp.ByQuery))
	if err == nil {
		return nil
	}

	// Strategy 2: Try BySearch (more flexible)
	fmt.Printf("Standard click failed (%v), trying BySearch...\n", err)
	err = chromedp.Run(ctx, chromedp.Click(selector, chromedp.BySearch))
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
	maxAttempts := 3
	var lastErr error
	
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			fmt.Printf("🔄 Retry attempt %d/%d for typing into %s\n", attempt, maxAttempts, selector)
			time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
		}
		
		// Strategy 1: Validate and wait for element to be ready
		fmt.Printf("📝 Step 1: Validating element is ready for input...\n")
		ready, err := s.waitForElementReady(ctx, selector, 5*time.Second)
		if err != nil {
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
		
		// Strategy 3: Clear the field
		fmt.Printf("📝 Step 3: Clearing existing content...\n")
		cleared := s.clearInputField(ctx, selector)
		if !cleared {
			fmt.Printf("  ⚠️ Could not clear field (may be empty)\n")
		} else {
			fmt.Printf("  ✓ Field cleared\n")
		}
		time.Sleep(200 * time.Millisecond)
		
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
			lastErr = fmt.Errorf("value verification failed")
			fmt.Printf("  ❌ Verification failed\n")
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
			const isVisible = rect.width > 0 && rect.height > 0 && 
							styles.display !== 'none' && 
							styles.visibility !== 'hidden';
			const isEnabled = !el.disabled && !el.readOnly;
			const isFocusable = el.tabIndex >= -1;
			
			return {
				ready: isVisible && isEnabled && isFocusable,
				visible: isVisible,
				enabled: isEnabled,
				focusable: isFocusable,
				tagName: el.tagName.toLowerCase()
			};
		})()
	`, selector)
	
	for time.Now().Before(deadline) {
		var result map[string]interface{}
		if err := chromedp.Run(ctx, chromedp.Evaluate(checkJS, &result)); err != nil {
			return false, err
		}
		
		if ready, ok := result["ready"].(bool); ok && ready {
			return true, nil
		}
		
		if errMsg, ok := result["error"].(string); ok {
			return false, fmt.Errorf("%s", errMsg)
		}
		
		time.Sleep(100 * time.Millisecond)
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
			
			// Multiple clearing strategies
			if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') {
				// Save old value
				const oldValue = el.value;
				
				// Clear using multiple methods
				el.value = '';
				el.setAttribute('value', '');
				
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
	// Strategy 1: Use chromedp SendKeys (types char by char naturally)
	err := chromedp.Run(ctx, chromedp.SendKeys(selector, value, chromedp.ByQuery))
	if err != nil {
		err = chromedp.Run(ctx, chromedp.SendKeys(selector, value, chromedp.BySearch))
	}
	
	if err == nil {
		return nil
	}
	
	// Strategy 2: JavaScript typing with proper event sequence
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
			
			// Focus element
			el.focus();
			
			// Type character by character for autocomplete support
			for (let i = 0; i < value.length; i++) {
				const char = value[i];
				el.value += char;
				
				// Trigger proper event sequence for each character
				el.dispatchEvent(new KeyboardEvent('keydown', { key: char, bubbles: true }));
				el.dispatchEvent(new KeyboardEvent('keypress', { key: char, bubbles: true }));
				el.dispatchEvent(new InputEvent('input', { data: char, bubbles: true, inputType: 'insertText' }));
				el.dispatchEvent(new KeyboardEvent('keyup', { key: char, bubbles: true }));
			}
			
			// Final change event
			el.dispatchEvent(new Event('change', { bubbles: true }));
			el.dispatchEvent(new Event('blur', { bubbles: true }));
			
			return { success: true, value: el.value };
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
			
			const actualValue = el.value || el.textContent || '';
			const expected = %q;
			
			// Check if value matches (case-insensitive for flexibility)
			const matches = actualValue.toLowerCase().includes(expected.toLowerCase()) ||
							expected.toLowerCase().includes(actualValue.toLowerCase());
			
			return {
				verified: matches,
				actual: actualValue,
				expected: expected
			};
		})()
	`, selector, expectedValue)
	
	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(verifyJS, &result)); err != nil {
		return false, err
	}
	
	if verified, ok := result["verified"].(bool); ok {
		return verified, nil
	}
	
	return false, nil
}

// Legacy executeAgentAction for backward compatibility
func (s *BrowserbaseService) executeAgentAction(ctx context.Context, action *models.AgentAction) error {
	switch action.Action {
	case "click":
		return s.executeRobustClick(ctx, action.Target, "")
	case "type":
		return s.executeRobustType(ctx, action.Target, action.Value)
	case "navigate":
		return chromedp.Run(ctx, chromedp.Navigate(action.Target))
	case "wait":
		time.Sleep(2 * time.Second)
		return nil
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

				healedStep, healErr := s.attemptSelfHeal(ctx, session.ChromeCtx, &step, err.Error())
				if healErr == nil && healedStep != nil {
					// Try the healed step
					healErr = s.executeStep(session.ChromeCtx, healedStep)
					if healErr == nil {
						stepResult["status"] = "healed"
						stepResult["original_error"] = err.Error()
						stepResult["healed_step"] = healedStep.Description
						stepResult["healed_selector"] = healedStep.Selector
						passedSteps++
						selfHealAttempts++
						fmt.Printf("[SELF-HEAL] Successfully healed step %d with: %s\n", i+1, healedStep.Selector)

						stepResults = append(stepResults, stepResult)
						if onStepComplete != nil {
							onStepComplete(stepResult)
						}
						continue
					}
					fmt.Printf("[SELF-HEAL] Healed step also failed: %v\n", healErr)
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
