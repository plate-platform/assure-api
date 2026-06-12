// DEPRECATED — Plan 03 Phase 2f.
//
// AIService is the legacy multi-vendor HTTP client (OpenAI / Anthropic /
// Gemini). The enterprise overlay now ships per-vendor drivers.AIProvider
// impls under plate-platform-enterprise/apis/assure-enterprise/internal/drivers/{openai,anthropic,gemini}.
// New code MUST resolve providers through drivers.Registry; do not extend this
// file. Kept for one release so OSS users with existing AI keys continue to
// work.
package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/plate-platform/assure-api/config"
	"github.com/plate-platform/assure-api/internal/aichatclient"
	"github.com/plate-platform/assure-api/internal/costreporter"
	"github.com/plate-platform/assure-api/models"
)

// isSizeValue returns true if text looks like a garment/shoe size label.
// Covers numeric sizes (4-50), letter sizes (XS–4XL), age-based kids sizes, and free-size variants.
func isSizeValue(text string) bool {
	text = strings.TrimSpace(strings.ToUpper(text))
	if text == "" {
		return false
	}

	// Numeric sizes: "38", "40", etc.
	if n, err := strconv.Atoi(text); err == nil {
		if n >= 4 && n <= 50 { // shoe (6-12) + clothing (28-50)
			return true
		}
	}

	// Age-based kids sizes: "2-3Y", "4-5 Y", "6-7 YRS", "3-4 YEARS", "12M", "18-24M"
	if matched, _ := regexp.MatchString(`^\d{1,2}(-\d{1,2})?\s*(Y|YRS|YEARS|M|MOS|MONTHS)$`, text); matched {
		return true
	}

	// Letter sizes
	sizeLabels := map[string]bool{
		"XS": true, "S": true, "M": true, "L": true,
		"XL": true, "XXL": true, "2XL": true, "3XL": true,
		"XXXL": true, "XXXXL": true, "4XL": true,
		"FREE SIZE": true, "FREESIZE": true, "ONE SIZE": true,
	}
	return sizeLabels[text]
}

// AIService handles AI-powered test generation and analysis
type AIService struct {
	config     *config.Config
	httpClient *http.Client
	// cr posts cost-attribution events to cost-api per plan §5/§6. nil when
	// disabled (no S2S token configured). Reporter calls are non-blocking
	// and never affect AI request success.
	cr *costreporter.Reporter
	// gateway is the Phase 7 ai-chat-api client (plan §8.3). nil when
	// disabled or the gateway env vars are missing. callAIWithUsage checks
	// both this AND cfg.Execution.UseAIChatGateway before routing through.
	gateway *aichatclient.Client
}

// NewAIService creates a new AI service
func NewAIService(cfg *config.Config) *AIService {
	return &AIService{
		config: cfg,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

// SetCostReporter attaches a cost reporter. Called by services.Manager once
// the reporter is constructed. Phase 2.
func (s *AIService) SetCostReporter(cr *costreporter.Reporter) {
	s.cr = cr
}

// SetAIChatGatewayClient attaches the Phase 7 gateway client (plan §8.3).
// Routing only happens when cfg.Execution.UseAIChatGateway=true AND the
// client is Enabled() — otherwise callAIWithUsage stays on the legacy
// direct-provider path.
func (s *AIService) SetAIChatGatewayClient(c *aichatclient.Client) {
	s.gateway = c
}

// GenerateTestSteps generates test steps from a natural language prompt
func (s *AIService) GenerateTestSteps(ctx context.Context, prompt string, baseURL string, screenshot []byte) ([]models.TestStep, error) {
	ctx = withSubmodule(ctx, subTestGeneration)
	// Force a complete steps list. Without this the Gemini path uses its default
	// autonomous {completed, reasoning, next_actions} schema, so the model emits
	// a couple of exploratory agent actions (e.g. "capture screenshot to find
	// the elements") and stops — producing a shallow, non-runnable test.
	ctx = withGeminiResponseSchema(ctx, stepsGeminiResponseSchema())
	systemPrompt := `You are an expert test automation engineer. Generate a COMPLETE, deterministic, end-to-end test from the user's description — every concrete step needed to perform the whole flow, in order, ready to execute.

Rules:
- Output the FULL sequence of steps, not a plan or exploration. Do NOT include meta steps like "capture a screenshot to identify the elements" — emit concrete actions instead.
- Each step "type" is one of: navigate, click, fill, select, press_key, wait_for_visible, assert_text, assert_visible, assert_url_contains.
- Provide a robust CSS/role/text "selector" for each interacting step; prefer [data-testid] > ARIA role > label/text > stable CSS.
- "value" holds text to type/select; "url" is for navigate steps.
- Do NOT include login/authentication steps — assume the session is already authenticated.
Return ONLY JSON: {"steps": [{ "type": "...", "description": "...", "selector": "...", "value": "...", "url": "..." }, ...]}.`

	userPrompt := fmt.Sprintf("Base URL: %s\n\nGenerate the complete test for: %s", baseURL, prompt)

	var messages []map[string]interface{}

	if len(screenshot) > 0 {
		// Include screenshot for visual context
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": userPrompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		}
	}

	response, err := s.callAI(ctx, messages, 0.3)
	if err != nil {
		return nil, fmt.Errorf("AI request failed: %w", err)
	}

	// Debug: log the AI response
	fmt.Printf("GenerateTestSteps AI Response (first 1000 chars): %.1000s\n", response)

	// Parse JSON from response
	steps, err := parseTestStepsFromJSON(response)
	if err != nil {
		return nil, fmt.Errorf("failed to parse AI response: %w", err)
	}

	// Assign IDs to steps
	for i := range steps {
		steps[i].ID = uuid.New().String()
	}

	return steps, nil
}

// GenerateTestTitle generates a title for a test based on steps
func (s *AIService) GenerateTestTitle(ctx context.Context, steps []models.TestStep) (string, error) {
	ctx = withSubmodule(ctx, subTestSummary)
	// Force the title shape — otherwise the Gemini path returns the default
	// autonomous {completed, reasoning, next_actions} object and the whole blob
	// ends up as the "title".
	ctx = withGeminiResponseSchema(ctx, titleGeminiResponseSchema())
	var stepDescriptions []string
	for _, step := range steps {
		stepDescriptions = append(stepDescriptions, step.Description)
	}

	prompt := fmt.Sprintf("Generate a concise test title (max 60 chars) for a test with these steps:\n%s\n\nReturn ONLY JSON of the form {\"title\": \"...\"}.",
		strings.Join(stepDescriptions, "\n"))

	messages := []map[string]interface{}{
		{"role": "system", "content": "You are a test automation expert. Generate concise, descriptive test titles. Return ONLY JSON of the form {\"title\": \"...\"}."},
		{"role": "user", "content": prompt},
	}

	response, err := s.callAI(ctx, messages, 0.7)
	if err != nil {
		return "", err
	}

	// Gemini returns {"title": "..."}; the prompt asks OpenAI/Anthropic for the
	// same, but tolerate a plain-string reply too.
	raw := strings.TrimSpace(response)
	var obj struct {
		Title string `json:"title"`
	}
	if jErr := json.Unmarshal([]byte(extractJSON(raw)), &obj); jErr == nil && strings.TrimSpace(obj.Title) != "" {
		return strings.TrimSpace(obj.Title), nil
	}
	return raw, nil
}

// VerifyGoalCompletion performs a visual verification asking the AI whether the
// goal was actually achieved based on the final screenshot and executed steps.
// This is the last line of defence against false-positive completions.
func (s *AIService) VerifyGoalCompletion(ctx context.Context, goal string, executedSteps []models.TestStep, screenshot []byte) (bool, string, error) {
	ctx = withSubmodule(ctx, subSelfHealing)
	// Gemini structured output defaults to the autonomous {completed,
	// reasoning, next_actions} schema, which silently drops the confidence/
	// evidence/reason fields this verifier parses — confidence then reads as
	// 0 and the 0.7 gate vetoes every genuine completion. Pin the schema the
	// prompt actually asks for.
	ctx = withGeminiResponseSchema(ctx, goalVerificationGeminiResponseSchema())
	if len(screenshot) == 0 {
		return false, "no screenshot available for goal verification", nil
	}

	// Build step history
	var stepsLog strings.Builder
	for _, step := range executedSteps {
		status := "✓"
		if step.Status != "passed" {
			status = "✗"
		}
		stepsLog.WriteString(fmt.Sprintf("%d. [%s] %s: %s\n", step.StepNumber, status, step.Action, step.Description))
	}

	prompt := fmt.Sprintf(`GOAL COMPLETION VERIFICATION

You are a strict QA auditor. Look at the SCREENSHOT and determine if the goal was ACTUALLY achieved.

**GOAL:** %s

**EXECUTED STEPS:**
%s

**VERIFICATION RULES:**
- For "add to bag/cart" goals: The screenshot MUST show EITHER:
  - A success confirmation (toast, "Added to bag", "Go to Bag" button visible)
  - OR the cart/bag page with the item listed
  - If you only see a product page, search results, or homepage → NOT COMPLETE
- For "search" goals: Search results must be visible on screen
- For "login" goals: The user must be logged in (dashboard/profile visible)
- For "checkout" goals: Checkout page or order confirmation must be visible
- For "navigate" goals: The target page must be visible

**IMPORTANT:** Be STRICT. If there is any doubt, return completed=false.
Look at what is ACTUALLY visible in the screenshot, not what the step log says happened.
Steps can report "passed" even if the actual browser state is wrong.

Respond with JSON ONLY:
{
  "completed": boolean,
  "confidence": 0.0-1.0,
  "evidence": "What you see in the screenshot that proves/disproves completion",
  "reason": "Why you believe the goal is/isn't complete"
}`, goal, stepsLog.String())

	b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
	messages := []map[string]interface{}{
		{"role": "system", "content": "You are a strict QA auditor. Verify if a test goal was completed by examining the final browser screenshot. Respond in JSON only."},
		{"role": "user", "content": []map[string]interface{}{
			{"type": "text", "text": prompt},
			{"type": "image_url", "image_url": map[string]string{
				"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
			}},
		}},
	}

	response, err := s.callAI(ctx, messages, 0.0)
	if err != nil {
		return false, fmt.Sprintf("verification AI call failed: %v", err), err
	}

	// Parse response
	var result struct {
		Completed  bool    `json:"completed"`
		Confidence float64 `json:"confidence"`
		Evidence   string  `json:"evidence"`
		Reason     string  `json:"reason"`
	}

	jsonStr := extractJSON(response)
	if err := json.Unmarshal([]byte(jsonStr), &result); err != nil {
		fmt.Printf("⚠️ Goal verification parse error: %v (response: %.200s)\n", err, response)
		// If we can't parse, assume NOT completed (strict)
		return false, "could not parse verification response", nil
	}

	fmt.Printf("🔍 Goal Verification: completed=%v confidence=%.2f evidence='%s'\n", result.Completed, result.Confidence, result.Evidence)

	// Require high confidence for completion
	if result.Completed && result.Confidence < 0.7 {
		fmt.Printf("⚠️ Goal verification: AI says completed but confidence too low (%.2f < 0.7). Treating as NOT completed.\n", result.Confidence)
		return false, fmt.Sprintf("low confidence (%.0f%%): %s", result.Confidence*100, result.Reason), nil
	}

	return result.Completed, result.Reason, nil
}

// GenerateTestSummary generates a natural language summary of a test run
func (s *AIService) GenerateTestSummary(ctx context.Context, stepsLog string, status string, screenshot []byte) (string, error) {
	ctx = withSubmodule(ctx, subTestSummary)
	prompt := fmt.Sprintf("Summarize this test execution in 2-3 sentences:\n\nStatus: %s\n\nSteps:\n%s", status, stepsLog)

	var messages []map[string]interface{}

	if len(screenshot) > 0 {
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are a QA analyst. Provide brief, actionable test summaries."},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are a QA analyst. Provide brief, actionable test summaries."},
			{"role": "user", "content": prompt},
		}
	}

	return s.callAI(ctx, messages, 0.5)
}

// AnalyzeApp analyzes a webpage and suggests test scenarios
func (s *AIService) AnalyzeApp(ctx context.Context, url string, screenshot []byte, htmlContent string) ([]string, error) {
	ctx = withSubmodule(ctx, subImportAnalysis)
	// Force structured output to the suggestions shape. Without this the Gemini
	// path applies its default autonomous-decision schema and returns
	// {completed, reasoning, next_actions} regardless of this prompt.
	ctx = withGeminiResponseSchema(ctx, suggestionsGeminiResponseSchema())
	prompt := fmt.Sprintf("Visit the URL, extract page purpose, and suggest 5 critical test scenarios (e.g., \"Verify Login Flow\", \"Test Checkout\").\n\nReturn ONLY JSON of the form {\"suggestions\": [\"scenario 1\", \"scenario 2\"]} — a flat array of short scenario descriptions, no other fields.\n\nURL: %s", url)

	if htmlContent != "" {
		// Truncate HTML if too long
		if len(htmlContent) > 10000 {
			htmlContent = htmlContent[:10000] + "..."
		}
		prompt += fmt.Sprintf("\n\nPage Structure:\n%s", htmlContent)
	}

	var messages []map[string]interface{}

	if len(screenshot) > 0 {
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are a QA expert. Analyze web applications and suggest important test scenarios. Return ONLY JSON of the form {\"suggestions\": [\"scenario 1\", \"scenario 2\"]} — a flat array of short scenario description strings."},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are a QA expert. Analyze web applications and suggest important test scenarios. Return ONLY JSON of the form {\"suggestions\": [\"scenario 1\", \"scenario 2\"]} — a flat array of short scenario description strings."},
			{"role": "user", "content": prompt},
		}
	}

	response, err := s.callAI(ctx, messages, 0.5)
	if err != nil {
		return nil, err
	}

	// Parse the JSON array of scenario strings the model was asked to return.
	// Use extractJSONArray — extractJSON only finds {...} objects, so an array
	// reply parsed to "" and fell through to a raw newline split that kept the
	// ```json fence and brackets as bogus "scenarios".
	var scenarios []string
	if err := json.Unmarshal([]byte(extractJSONArray(response)), &scenarios); err != nil || len(scenarios) == 0 {
		// Maybe the model returned an object {"suggestions": [...]} rather than a
		// bare array — accept that before falling back to salvage.
		var obj struct {
			Suggestions []string `json:"suggestions"`
		}
		if jErr := json.Unmarshal([]byte(extractJSON(response)), &obj); jErr == nil && len(obj.Suggestions) > 0 {
			scenarios = obj.Suggestions
		} else {
			// Last resort: salvage line by line, but DROP JSON-structure
			// fragments (braces, `"key": value` lines, bare booleans). Without
			// this filter a wrong-shaped object reply — e.g. the autonomous
			// {reasoning, next_actions, completed} schema a login wall elicits —
			// becomes bogus "scenarios" like `{` or `completed": true`.
			scenarios = nil
			for _, line := range strings.Split(response, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "```") {
					continue
				}
				line = strings.Trim(line, "[],\"' \t-")
				if isLikelyScenario(line) {
					scenarios = append(scenarios, line)
				}
			}
		}
	}

	return scenarios, nil
}

// jsonKeyFragmentRe matches a leftover JSON object key like `reasoning":` or
// `next_actions": [`. The quote immediately before the colon is the tell that
// distinguishes a split-object fragment from real prose ("Login: verify ...").
var jsonKeyFragmentRe = regexp.MustCompile(`^"?[A-Za-z0-9_]+"\s*:`)

// isLikelyScenario rejects lines that are JSON structure rather than a test
// scenario description, so a wrong-shaped model reply can't create junk tests.
func isLikelyScenario(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 8 || strings.ContainsAny(s, "{}") {
		return false
	}
	if jsonKeyFragmentRe.MatchString(s) {
		return false
	}
	switch strings.ToLower(s) {
	case "true", "false", "null":
		return false
	}
	return true
}

// Chat handles general AI chat for test assistance
func (s *AIService) Chat(ctx context.Context, message string, context string) (string, error) {
	ctx = withSubmodule(ctx, subAssistant)
	systemPrompt := "You are an expert test automation assistant. Help users write better tests, debug issues, and understand test results."

	if context != "" {
		systemPrompt += fmt.Sprintf("\n\nContext:\n%s", context)
	}

	messages := []map[string]interface{}{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": message},
	}

	return s.callAI(ctx, messages, 0.7)
}

// DecideNextAction decides the next action for autonomous testing
func (s *AIService) DecideNextAction(ctx context.Context, goal string, currentState string, screenshot []byte, previousActions []models.AgentAction) (*models.AgentAction, bool, error) {
	ctx = withSubmodule(ctx, subAutonomousTesting)
	var actionsLog strings.Builder
	for _, a := range previousActions {
		status := "✓"
		if !a.Success {
			status = "✗"
		}
		actionsLog.WriteString(fmt.Sprintf("%d. [%s] %s: %s\n", a.StepNumber, status, a.Action, a.Target))
	}

	prompt := fmt.Sprintf(`Goal: %s
	
	Current State: %s
	
	Previous Actions:
	%s
	
	Decide the next action. RETURN JSON ONLY.
	
	COMET REASONING LOGIC:
	1. Task Analysis (Level 1): Parse user intent to determine necessary sequence.
	2. Visual Element Recognition (Level 2): Match visual elements to task requirements.
	3. Priority Scoring (Level 3): Rank elements (High=Primary CTA, Med=Required/Nav, Low=Dismissible).
	
	JSON Schema:
	{
	  "analysis_task": "Level 1: Parse intent...",
	  "analysis_visual": "Level 2: Identify elements...",
	  "analysis_priority": "Level 3: Rank elements...",
	  "action": "click|right_click|double_click|type|navigate|scroll|wait|assert|done",
	  "description": "Scanning page for login button...", // User-facing description
	  "target": "element description or URL",
	  "selector": "css_selector", // Use data-comet-id if available (e.g. '[data-comet-id=\"123\"]')
	  "value": "text to type if action is 'type' OR wait time in ms if action is 'wait'",
	  "reasoning": "Synthesis of analysis into final decision"
	}
	
	IMPORTANT:
	- Use 'type' for input fields, NOT 'fill'.
	- selector is REQUIRED for click/type/wait(element).
	- description is REQUIRED and must be user-friendly.
	- For 'wait' action: set value="3000" for fixed wait, or selector for event-based wait.
	- Use "done" action when the goal is achieved.`, goal, currentState, actionsLog.String())

	var messages []map[string]interface{}

	if len(screenshot) > 0 {
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are an autonomous web testing agent. Decide the next action to achieve the goal."},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are an autonomous web testing agent. Decide the next action to achieve the goal."},
			{"role": "user", "content": prompt},
		}
	}

	response, err := s.callAI(ctx, messages, 0.0)
	if err != nil {
		return nil, false, err
	}

	// Parse response
	var decision struct {
		AnalysisTask     string `json:"analysis_task"`
		AnalysisVisual   string `json:"analysis_visual"`
		AnalysisPriority string `json:"analysis_priority"`
		Action           string `json:"action"`
		Description      string `json:"description"`
		Target           string `json:"target"`
		Selector         string `json:"selector"`
		Value            string `json:"value"`
		Reasoning        string `json:"reasoning"`
	}

	jsonStr := extractJSON(response)
	if err := json.Unmarshal([]byte(jsonStr), &decision); err != nil {
		return nil, false, fmt.Errorf("failed to parse AI decision: %w", err)
	}

	if decision.Action == "done" {
		return nil, true, nil
	}

	action := &models.AgentAction{
		StepNumber:       len(previousActions) + 1,
		Action:           decision.Action,
		Description:      decision.Description,
		Target:           decision.Target,
		Selector:         decision.Selector,
		Value:            decision.Value,
		Reasoning:        decision.Reasoning,
		AnalysisTask:     decision.AnalysisTask,
		AnalysisVisual:   decision.AnalysisVisual,
		AnalysisPriority: decision.AnalysisPriority,
	}

	return action, false, nil
}

// callAI routes to the configured AI provider
// callAI is the convenience wrapper used by methods that don't need the
// token usage in their return signature. It delegates to callAIWithUsage
// so all dispatch logic (fallback chain, gateway routing, cost reporting,
// Anthropic usage parsing) stays in one place — see Phase 7.5 review.
//
// Previously this was a parallel copy of callAIWithUsage's switch
// statement that called the no-usage variants. The duplication meant that
// (a) the 10 methods using callAI never emitted cost events, and (b) any
// change to fallback or gateway logic had to be made twice. Both gone.
func (s *AIService) callAI(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, error) {
	resp, _, err := s.callAIWithUsage(ctx, messages, temperature)
	return resp, err
}

// callAIWithUsage routes to the configured AI provider and returns token usage.
// Tracks the actually-used provider (after any fallback) for cost-api attribution.
//
// Phase 7 — if UseAIChatGateway is on and the gateway client is configured,
// delegate to ai-chat-api instead. Cost reporting in that path is owned by
// ai-chat-api (its own CostReporter); we skip our local reportCost to avoid
// double-counting. The legacy direct-provider path below is unchanged.
func (s *AIService) callAIWithUsage(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, *models.TokenUsage, error) {
	if s.config.Execution.UseAIChatGateway && s.gateway.Enabled() {
		// Pass through to the gateway. provider/model selection happens server-
		// side in ai-chat-api's pickModel(); we don't override unless the
		// caller asked for a specific Anthropic/OpenAI/Gemini model on the
		// AIService config.
		modelHint := s.modelForProvider(s.config.AI.Provider)
		resp, usage, err := s.gateway.Generate(ctx, messages, aichatclient.CompletionOptions{
			Model:       modelHint,
			Temperature: temperature,
		})
		return resp, usage, err
	}

	start := time.Now()
	provider := s.config.AI.Provider
	if provider == "" {
		provider = "openai"
	}

	var resp string
	var usage *models.TokenUsage
	var err error
	actualProvider := provider // tracks the provider that ultimately handled the call

	switch provider {
	case "gemini":
		resp, usage, err = s.callGeminiWithUsage(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ Gemini failed: %v. Falling back to OpenAI...\n", err)
			actualProvider = "openai"
			resp, usage, err = s.callOpenAIWithUsage(ctx, messages, temperature)
			if err != nil {
				fmt.Printf("⚠️ OpenAI fallback failed: %v. Falling back to Anthropic...\n", err)
				actualProvider = "anthropic"
				resp, usage, err = s.callAnthropicWithUsage(ctx, messages, temperature)
			}
		}
	case "anthropic":
		actualProvider = "anthropic"
		resp, usage, err = s.callAnthropicWithUsage(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ Anthropic failed: %v. Falling back to OpenAI...\n", err)
			actualProvider = "openai"
			resp, usage, err = s.callOpenAIWithUsage(ctx, messages, temperature)
		}
	default:
		actualProvider = "openai"
		resp, usage, err = s.callOpenAIWithUsage(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ OpenAI failed: %v. Falling back to Anthropic...\n", err)
			actualProvider = "anthropic"
			resp, usage, err = s.callAnthropicWithUsage(ctx, messages, temperature)
		}
	}

	// Plan §6 cost attribution. Non-blocking; never affects the AI request.
	s.reportCost(ctx, actualProvider, usage, err, time.Since(start).Milliseconds())
	return resp, usage, err
}

// reportCost posts a usage event to cost-api for the just-completed call.
// Silently no-ops if the reporter isn't configured (e.g. local dev without
// COST_API_S2S_TOKEN).
func (s *AIService) reportCost(ctx context.Context, provider string, usage *models.TokenUsage, callErr error, latencyMs int64) {
	if s.cr == nil {
		return
	}
	status := "success"
	errType := ""
	if callErr != nil {
		status = "failed"
		errType = callErr.Error()
	}
	var inTok, outTok int64
	if usage != nil {
		inTok = int64(usage.PromptTokens)
		outTok = int64(usage.CompletionTokens)
	}
	s.cr.Report(ctx, costreporter.ReportInput{
		Provider:     provider,
		Model:        s.modelForProvider(provider),
		InputTokens:  inTok,
		OutputTokens: outTok,
		Status:       status,
		ErrorType:    errType,
		LatencyMs:    latencyMs,
	})
}

func (s *AIService) modelForProvider(provider string) string {
	switch provider {
	case "anthropic":
		return s.config.AI.Anthropic.Model
	case "gemini":
		return s.config.AI.Gemini.Model
	default:
		return s.config.AI.OpenAI.Model
	}
}

func (s *AIService) callOpenAI(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, error) {
	if s.config.AI.OpenAI.APIKey == "" {
		return "", fmt.Errorf("OpenAI API key not configured")
	}

	model := s.config.AI.OpenAI.Model
	if model == "" {
		model = "gpt-4o"
	}

	payload := map[string]interface{}{
		"model":       model,
		"messages":    messages,
		"max_tokens":  4096,
		"temperature": temperature,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	reqCtx, reqCancel := context.WithTimeout(ctx, 60*time.Second)
	req, err := http.NewRequestWithContext(reqCtx, "POST", "https://api.openai.com/v1/chat/completions", bytes.NewBuffer(jsonData))
	if err != nil {
		reqCancel()
		return "", err
	}
	defer reqCancel()

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.config.AI.OpenAI.APIKey)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenAI API error: %s", string(body))
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	if len(result.Choices) == 0 {
		return "", fmt.Errorf("no response from OpenAI")
	}

	return result.Choices[0].Message.Content, nil
}

func (s *AIService) callOpenAIWithUsage(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, *models.TokenUsage, error) {
	if s.config.AI.OpenAI.APIKey == "" {
		return "", nil, fmt.Errorf("OpenAI API key not configured")
	}

	model := s.config.AI.OpenAI.Model
	if model == "" {
		model = "gpt-4o"
	}

	payload := map[string]interface{}{
		"model":       model,
		"messages":    messages,
		"max_tokens":  4096,
		"temperature": temperature,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}

	var resp *http.Response
	var body []byte
	var executionErr error

	maxRetries := 5
	backoff := 15 * time.Second

	for i := 0; i <= maxRetries; i++ {
		// Create new request context for each attempt
		reqCtx, reqCancel := context.WithTimeout(ctx, 60*time.Second)

		// Internal helper to avoid defer in loop and handle resource cleanup
		success := func() bool {
			defer reqCancel()

			req, err := http.NewRequestWithContext(reqCtx, "POST", "https://api.openai.com/v1/chat/completions", bytes.NewBuffer(jsonData))
			if err != nil {
				executionErr = err
				return false
			}

			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+s.config.AI.OpenAI.APIKey)

			resp, executionErr = s.httpClient.Do(req)
			if executionErr != nil {
				fmt.Printf("⚠️ OpenAI network error (attempt %d/%d): %v\n", i+1, maxRetries+1, executionErr)
				return false
			}
			defer resp.Body.Close()

			body, executionErr = io.ReadAll(resp.Body)
			if executionErr != nil {
				fmt.Printf("⚠️ OpenAI body read error (attempt %d/%d): %v\n", i+1, maxRetries+1, executionErr)
				return false
			}

			if resp.StatusCode == http.StatusOK {
				executionErr = nil
				return true // Success!
			}

			// Handle API errors (429, 5xx, etc.)
			if resp.StatusCode == 429 || resp.StatusCode >= 500 {
				fmt.Printf("⚠️ OpenAI API error %d (attempt %d/%d): %s\n", resp.StatusCode, i+1, maxRetries+1, string(body))
				executionErr = fmt.Errorf("OpenAI API error %d: %s", resp.StatusCode, string(body))
			} else {
				executionErr = fmt.Errorf("OpenAI API error %d: %s", resp.StatusCode, string(body))
				return true // Fatal error (e.g. 400), don't retry (but using break/exit logic below)
			}
			return false
		}()

		if success || (executionErr != nil && !strings.Contains(executionErr.Error(), "error 429") && !strings.Contains(executionErr.Error(), "error 5")) {
			break
		}

		if i < maxRetries {
			fmt.Printf("⏳ Retrying OpenAI in %v...\n", backoff)
			select {
			case <-ctx.Done():
				return "", nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
			}
		}
	}

	if executionErr != nil {
		return "", nil, executionErr
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage models.TokenUsage `json:"usage"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", nil, err
	}

	if len(result.Choices) == 0 {
		return "", nil, fmt.Errorf("no response from OpenAI")
	}

	return result.Choices[0].Message.Content, &result.Usage, nil
}

func (s *AIService) callGemini(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, error) {
	if s.config.AI.Gemini.APIKey == "" {
		return "", fmt.Errorf("Gemini API key not configured")
	}

	model := s.config.AI.Gemini.Model
	if model == "" {
		model = "gemini-1.5-pro"
	}

	// Convert OpenAI message format to Gemini format
	var contents []map[string]interface{}
	var systemInstruction string

	for _, msg := range messages {
		role := msg["role"].(string)
		content := msg["content"]

		if role == "system" {
			if contentStr, ok := content.(string); ok {
				systemInstruction = contentStr
			}
			continue
		}

		geminiRole := "user"
		if role == "assistant" {
			geminiRole = "model"
		}

		var parts []map[string]interface{}

		switch c := content.(type) {
		case string:
			parts = append(parts, map[string]interface{}{"text": c})
		case []map[string]interface{}:
			for _, item := range c {
				if item["type"] == "text" {
					parts = append(parts, map[string]interface{}{"text": item["text"]})
				} else if item["type"] == "image_url" {
					imageURL := item["image_url"].(map[string]string)["url"]
					if strings.HasPrefix(imageURL, "data:image/") {
						dataParts := strings.SplitN(imageURL, ",", 2)
						if len(dataParts) == 2 {
							mimeType := "image/png"
							if strings.Contains(dataParts[0], "jpeg") {
								mimeType = "image/jpeg"
							}
							parts = append(parts, map[string]interface{}{
								"inline_data": map[string]string{
									"mime_type": mimeType,
									"data":      dataParts[1],
								},
							})
						}
					}
				}
			}
		}

		contents = append(contents, map[string]interface{}{
			"role":  geminiRole,
			"parts": parts,
		})
	}

	payload := map[string]interface{}{
		"contents": contents,
		"generationConfig": map[string]interface{}{
			"temperature":     temperature,
			"maxOutputTokens": 8192,
		},
	}

	if systemInstruction != "" {
		payload["systemInstruction"] = map[string]interface{}{
			"parts": []map[string]interface{}{
				{"text": systemInstruction},
			},
		}
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent?key=%s", model, s.config.AI.Gemini.APIKey)
	var resp *http.Response
	var body []byte
	var executionErr error

	maxRetries := 5
	backoff := 15 * time.Second

	for i := 0; i <= maxRetries; i++ {
		reqCtx, reqCancel := context.WithTimeout(ctx, 60*time.Second)
		defer reqCancel()
		req, err := http.NewRequestWithContext(reqCtx, "POST", url, bytes.NewBuffer(jsonData))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")

		resp, executionErr = s.httpClient.Do(req)
		if executionErr != nil {
			fmt.Printf("⚠️ Gemini network error (attempt %d/%d): %v\n", i+1, maxRetries+1, executionErr)
		} else {
			body, executionErr = io.ReadAll(resp.Body)
			resp.Body.Close()

			if executionErr == nil && resp.StatusCode == http.StatusOK {
				executionErr = nil
				break
			}

			if executionErr == nil {
				if resp.StatusCode == 429 || resp.StatusCode >= 500 {
					fmt.Printf("⚠️ Gemini API error %d (attempt %d/%d): %s\n", resp.StatusCode, i+1, maxRetries+1, string(body))
					executionErr = fmt.Errorf("Gemini API error %d: %s", resp.StatusCode, string(body))
				} else {
					return "", fmt.Errorf("Gemini API error %d: %s", resp.StatusCode, string(body))
				}
			}
		}

		if i < maxRetries {
			fmt.Printf("⏳ Retrying Gemini in %v...\n", backoff)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
			}
		}
	}

	if executionErr != nil {
		return "", executionErr
	}

	var result struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	if len(result.Candidates) == 0 || len(result.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("no response from Gemini")
	}

	return result.Candidates[0].Content.Parts[0].Text, nil
}

// geminiSchemaCtxKey carries a per-request override for the Gemini structured-
// output responseSchema. Without an override the default autonomous-decision
// schema is used — preserving behavior for step generation and autonomous
// execution, whose output maps onto next_actions.
type geminiSchemaCtxKey struct{}

// withGeminiResponseSchema returns a ctx that forces the Gemini responseSchema
// for the next callAI/callGemini on that ctx. Use it for tasks whose output is
// NOT the autonomous {completed, reasoning, next_actions} shape (e.g. AnalyzeApp,
// which needs {suggestions: [...]}). Without it, every Gemini call was pinned to
// the autonomous schema regardless of the prompt — which is why AnalyzeApp got
// reasoning/next_actions/completed back instead of a suggestions list.
func withGeminiResponseSchema(ctx context.Context, schema map[string]interface{}) context.Context {
	return context.WithValue(ctx, geminiSchemaCtxKey{}, schema)
}

// geminiResponseSchema returns the ctx override if present, else the default
// autonomous-decision schema.
func geminiResponseSchema(ctx context.Context) map[string]interface{} {
	if v, ok := ctx.Value(geminiSchemaCtxKey{}).(map[string]interface{}); ok && v != nil {
		return v
	}
	return autonomousGeminiResponseSchema()
}

// autonomousGeminiResponseSchema is the default Gemini schema for the autonomous
// executor / step generator (output is a list of next_actions).
func autonomousGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"completed": map[string]interface{}{"type": "boolean"},
			"reasoning": map[string]interface{}{"type": "string"},
			"next_actions": map[string]interface{}{
				"type": "array",
				"items": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"action":        map[string]interface{}{"type": "string"},
						"target":        map[string]interface{}{"type": "string"},
						"selector":      map[string]interface{}{"type": "string"},
						"selector_type": map[string]interface{}{"type": "string"},
						"value":         map[string]interface{}{"type": "string"},
						"coordinate": map[string]interface{}{
							"type":  "array",
							"items": map[string]interface{}{"type": "integer"},
						},
						"description": map[string]interface{}{"type": "string"},
					},
					"required": []string{"action", "target", "description"},
				},
			},
		},
		"required": []string{"completed", "reasoning", "next_actions"},
	}
}

// suggestionsGeminiResponseSchema constrains Gemini to a flat suggestions list,
// the shape AnalyzeApp expects.
func suggestionsGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"suggestions": map[string]interface{}{
				"type":  "array",
				"items": map[string]interface{}{"type": "string"},
			},
		},
		"required": []string{"suggestions"},
	}
}

// titleGeminiResponseSchema constrains Gemini to a single title string.
func titleGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"title": map[string]interface{}{"type": "string"},
		},
		"required": []string{"title"},
	}
}

// stepsGeminiResponseSchema constrains Gemini to a COMPLETE, flat list of
// concrete test steps — deliberately omitting the autonomous schema's
// `completed`/`reasoning` so the model writes the whole deterministic flow
// instead of taking a couple of exploratory agent actions and stopping.
func stepsGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"steps": map[string]interface{}{
				"type": "array",
				"items": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"type":        map[string]interface{}{"type": "string"}, // navigate|click|fill|select|press_key|wait_for_visible|assert_*
						"description": map[string]interface{}{"type": "string"},
						"selector":    map[string]interface{}{"type": "string"},
						"value":       map[string]interface{}{"type": "string"},
						"url":         map[string]interface{}{"type": "string"},
					},
					"required": []string{"type", "description"},
				},
			},
		},
		"required": []string{"steps"},
	}
}

// goalVerificationGeminiResponseSchema matches VerifyGoalCompletion's prompt
// contract: {completed, confidence, evidence, reason}.
func goalVerificationGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"completed":  map[string]interface{}{"type": "boolean"},
			"confidence": map[string]interface{}{"type": "number"},
			"evidence":   map[string]interface{}{"type": "string"},
			"reason":     map[string]interface{}{"type": "string"},
		},
		"required": []string{"completed", "confidence", "evidence", "reason"},
	}
}

// stepVerificationGeminiResponseSchema matches VerifyStepCompletion's prompt
// contract: {success, reason, failure_type}.
func stepVerificationGeminiResponseSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"success":      map[string]interface{}{"type": "boolean"},
			"reason":       map[string]interface{}{"type": "string"},
			"failure_type": map[string]interface{}{"type": "string"},
		},
		"required": []string{"success", "reason"},
	}
}

func (s *AIService) callGeminiWithUsage(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, *models.TokenUsage, error) {
	if s.config.AI.Gemini.APIKey == "" {
		return "", nil, fmt.Errorf("Gemini API key not configured")
	}

	model := s.config.AI.Gemini.Model
	if model == "" {
		model = "gemini-1.5-pro"
	}

	// Convert OpenAI message format to Gemini format
	var contents []map[string]interface{}
	var systemInstruction string

	for _, msg := range messages {
		role := msg["role"].(string)
		content := msg["content"]

		if role == "system" {
			if contentStr, ok := content.(string); ok {
				systemInstruction = contentStr
			}
			continue
		}

		geminiRole := "user"
		if role == "assistant" {
			geminiRole = "model"
		}

		var parts []map[string]interface{}

		switch c := content.(type) {
		case string:
			parts = append(parts, map[string]interface{}{"text": c})
		case []map[string]interface{}:
			for _, item := range c {
				if item["type"] == "text" {
					parts = append(parts, map[string]interface{}{"text": item["text"]})
				} else if item["type"] == "image_url" {
					imageURL := item["image_url"].(map[string]string)["url"]
					if strings.HasPrefix(imageURL, "data:image/") {
						dataParts := strings.SplitN(imageURL, ",", 2)
						if len(dataParts) == 2 {
							mimeType := "image/png"
							if strings.Contains(dataParts[0], "jpeg") {
								mimeType = "image/jpeg"
							}
							parts = append(parts, map[string]interface{}{
								"inline_data": map[string]string{
									"mime_type": mimeType,
									"data":      dataParts[1],
								},
							})
						}
					}
				}
			}
		}

		contents = append(contents, map[string]interface{}{
			"role":  geminiRole,
			"parts": parts,
		})
	}

	payload := map[string]interface{}{
		"contents": contents,
		"generationConfig": map[string]interface{}{
			"temperature":      temperature,
			"maxOutputTokens":  8192,
			"responseMimeType": "application/json",
			"responseSchema":   geminiResponseSchema(ctx),
		},
	}

	if systemInstruction != "" {
		payload["systemInstruction"] = map[string]interface{}{
			"parts": []map[string]interface{}{
				{"text": systemInstruction},
			},
		}
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}

	url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent?key=%s", model, s.config.AI.Gemini.APIKey)
	var resp *http.Response
	var body []byte
	var executionErr error

	maxRetries := 5
	backoff := 15 * time.Second

	for i := 0; i <= maxRetries; i++ {
		// Create new request for each attempt (body is consumed)
		reqCtx, reqCancel := context.WithTimeout(ctx, 60*time.Second)
		defer reqCancel()
		req, err := http.NewRequestWithContext(reqCtx, "POST", url, bytes.NewBuffer(jsonData))
		if err != nil {
			return "", nil, err
		}
		req.Header.Set("Content-Type", "application/json")

		resp, executionErr = s.httpClient.Do(req)
		if executionErr != nil {
			fmt.Printf("⚠️ Gemini network error (attempt %d/%d): %v\n", i+1, maxRetries+1, executionErr)
		} else {
			body, executionErr = io.ReadAll(resp.Body)
			resp.Body.Close() // Close immediately to avoid leak in loop

			if executionErr == nil && resp.StatusCode == http.StatusOK {
				// Success!
				executionErr = nil
				break
			}

			// Handle API errors
			if executionErr == nil {
				if resp.StatusCode == 429 || resp.StatusCode >= 500 {
					fmt.Printf("⚠️ Gemini API error %d (attempt %d/%d): %s\n", resp.StatusCode, i+1, maxRetries+1, string(body))
					executionErr = fmt.Errorf("Gemini API error %d: %s", resp.StatusCode, string(body))
				} else {
					// 4xx errors (except 429) are likely client errors, don't retry
					return "", nil, fmt.Errorf("Gemini API error %d: %s", resp.StatusCode, string(body))
				}
			}
		}

		if i < maxRetries {
			fmt.Printf("⏳ Retrying Gemini in %v...\n", backoff)
			select {
			case <-ctx.Done():
				return "", nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
			}
		}
	}

	if executionErr != nil {
		return "", nil, executionErr
	}

	var result struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			TotalTokenCount      int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", nil, err
	}

	if len(result.Candidates) == 0 || len(result.Candidates[0].Content.Parts) == 0 {
		return "", nil, fmt.Errorf("no response from Gemini")
	}

	// Map usage
	usage := &models.TokenUsage{
		PromptTokens:     result.UsageMetadata.PromptTokenCount,
		CompletionTokens: result.UsageMetadata.CandidatesTokenCount,
		TotalTokens:      result.UsageMetadata.TotalTokenCount,
	}

	// Aggregate text from parts
	var sb strings.Builder
	for _, part := range result.Candidates[0].Content.Parts {
		sb.WriteString(part.Text)
	}

	return sb.String(), usage, nil
}

func (s *AIService) callAnthropic(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, error) {
	if s.config.AI.Anthropic.APIKey == "" {
		return "", fmt.Errorf("Anthropic API key not configured")
	}

	model := s.config.AI.Anthropic.Model
	if model == "" {
		model = "claude-sonnet-4-6"
	}

	var system string
	var anthropicMessages []map[string]interface{}

	for _, msg := range messages {
		role := msg["role"].(string)
		content := msg["content"]

		if role == "system" {
			if contentStr, ok := content.(string); ok {
				system = contentStr
			}
			continue
		}

		anthropicMessages = append(anthropicMessages, map[string]interface{}{
			"role":    role,
			"content": content,
		})
	}

	payload := map[string]interface{}{
		"model":       model,
		"max_tokens":  4096,
		"messages":    anthropicMessages,
		"temperature": temperature,
	}

	if system != "" {
		payload["system"] = system
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	reqCtx, reqCancel := context.WithTimeout(ctx, 60*time.Second)
	defer reqCancel()
	req, err := http.NewRequestWithContext(reqCtx, "POST", "https://api.anthropic.com/v1/messages", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", s.config.AI.Anthropic.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Anthropic API error: %s", string(body))
	}

	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	if len(result.Content) == 0 {
		return "", fmt.Errorf("no response from Anthropic")
	}

	return result.Content[0].Text, nil
}

// callAnthropicWithUsage mirrors callAnthropic but parses Anthropic's
// top-level `usage` block (input_tokens / output_tokens) — the same source
// of truth the Anthropic console bills against. Without this, Anthropic-
// branch events in callAIWithUsage land with 0 tokens / 0 cost, which
// silently undercounts every dashboard view.
//
// Reference response shape (Anthropic Messages API):
//
//	{
//	  "id": "msg_...",
//	  "content": [{"type": "text", "text": "..."}],
//	  "usage": { "input_tokens": 123, "output_tokens": 456 }
//	}
//
// Total tokens are derived locally (Anthropic doesn't return a total).
func (s *AIService) callAnthropicWithUsage(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, *models.TokenUsage, error) {
	if s.config.AI.Anthropic.APIKey == "" {
		return "", nil, fmt.Errorf("Anthropic API key not configured")
	}

	model := s.config.AI.Anthropic.Model
	if model == "" {
		model = "claude-sonnet-4-6"
	}

	var system string
	var anthropicMessages []map[string]interface{}
	for _, msg := range messages {
		role, _ := msg["role"].(string)
		content := msg["content"]
		if role == "system" {
			if s, ok := content.(string); ok {
				system = s
			}
			continue
		}
		anthropicMessages = append(anthropicMessages, map[string]interface{}{
			"role":    role,
			"content": content,
		})
	}

	payload := map[string]interface{}{
		"model":       model,
		"max_tokens":  4096,
		"messages":    anthropicMessages,
		"temperature": temperature,
	}
	if system != "" {
		payload["system"] = system
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}

	reqCtx, reqCancel := context.WithTimeout(ctx, 60*time.Second)
	defer reqCancel()
	req, err := http.NewRequestWithContext(reqCtx, "POST", "https://api.anthropic.com/v1/messages", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", s.config.AI.Anthropic.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("Anthropic API error: %s", string(body))
	}

	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", nil, err
	}
	if len(result.Content) == 0 {
		return "", nil, fmt.Errorf("no response from Anthropic")
	}

	usage := &models.TokenUsage{
		PromptTokens:     result.Usage.InputTokens,
		CompletionTokens: result.Usage.OutputTokens,
		TotalTokens:      result.Usage.InputTokens + result.Usage.OutputTokens,
	}
	return result.Content[0].Text, usage, nil
}

func parseTestStepsFromJSON(response string) ([]models.TestStep, error) {
	jsonStr := extractJSONArray(response)

	// Debug: log what extractJSON returned
	fmt.Printf("parseTestStepsFromJSON extracted JSON (first 500 chars): %.500s\n", jsonStr)

	// First, try to parse as a direct array
	var steps []models.TestStep
	if err := json.Unmarshal([]byte(jsonStr), &steps); err == nil {
		fmt.Printf("parseTestStepsFromJSON: successfully parsed %d steps as direct array\n", len(steps))
		return steps, nil
	} else {
		fmt.Printf("parseTestStepsFromJSON: direct array parse failed: %v\n", err)
	}

	// If that fails, try to parse as an object with a "steps" or "test_steps" field
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jsonStr), &wrapper); err != nil {
		return nil, fmt.Errorf("failed to parse response as array or object: %w", err)
	}

	// Try common field names for the steps array
	for _, key := range []string{"steps", "test_steps", "testSteps", "data"} {
		if rawSteps, ok := wrapper[key]; ok {
			if err := json.Unmarshal(rawSteps, &steps); err == nil {
				return steps, nil
			}
		}
	}

	// If we still can't find steps, try the first array field in the object
	for _, value := range wrapper {
		if err := json.Unmarshal(value, &steps); err == nil && len(steps) > 0 {
			return steps, nil
		}
	}

	return nil, fmt.Errorf("could not find steps array in response")
}

// SelfHealStep analyzes the current page state and suggests an alternative action when a step fails
func (s *AIService) SelfHealStep(ctx context.Context, failedStep *models.TestStep, errorMsg string, pageHTML string, screenshot []byte) ([]models.TestStep, error) {
	ctx = withSubmodule(ctx, subSelfHealing)
	prompt := fmt.Sprintf(`A test step failed.

FAILED STEP:
- Type: %s
- Description: %s  
- Selector: %s
- Error: %s

DIAGNOSE using this decision tree:
1. Is it a dynamic ID? → Use stable attributes (data-testid, aria-label, text)
2. Is element in a popup/shadow DOM? → Use visual coordinates
3. Is element blocked by overlay? → Return close_popup action first
4. Is a prerequisite missing (e.g. size not selected)? → Return prerequisite action first
5. Is element off-screen? → Return scroll action first
6. Is it a text matching issue? → Normalize text (lowercase, trim, collapse spaces)

CURRENT PAGE HTML: %s

Return JSON with:
{
  "rootCause": "dynamic_id|popup_blocked|prerequisite_missing|off_screen|text_mismatch|shadow_dom",
  "fix": "description of fix",
  "steps": [  // Can return MULTIPLE steps
    {
      "type": "click|scroll|wait",
      "description": "...",
      "selector": "...",
      "value": "...",
      "coordinate": [x, y],  // if visual fallback
      "confidence": 0.0-1.0
    }
  ]
}`,
		failedStep.Type, failedStep.Description,
		failedStep.Selector, errorMsg,
		truncateHTML(pageHTML, 3000))

	var messages []map[string]interface{}

	if len(screenshot) > 0 {
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are an expert test automation engineer specializing in self-healing tests. Analyze failures and suggest robust fixes."},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are an expert test automation engineer specializing in self-healing tests. Analyze failures and suggest robust fixes."},
			{"role": "user", "content": prompt},
		}
	}

	response, err := s.callAI(ctx, messages, 0.1)
	if err != nil {
		return nil, fmt.Errorf("AI self-heal failed: %w", err)
	}

	// Parse the response
	var healedStepResponse struct {
		RootCause string            `json:"rootCause"`
		Fix       string            `json:"fix"`
		Steps     []models.TestStep `json:"steps"`
	}

	jsonStr := extractJSON(response)
	if err := json.Unmarshal([]byte(jsonStr), &healedStepResponse); err != nil {
		return nil, fmt.Errorf("failed to parse healed steps: %w", err)
	}

	var validSteps []models.TestStep
	for _, step := range healedStepResponse.Steps {
		step.Description = fmt.Sprintf("[HEALED] %s - Cause: %s, Fix: %s", step.Description, healedStepResponse.RootCause, healedStepResponse.Fix)
		validSteps = append(validSteps, step)
	}

	if len(validSteps) == 0 {
		return nil, fmt.Errorf("AI self-heal returned no valid steps. Root cause: %s", healedStepResponse.RootCause)
	}

	return validSteps, nil
}

// splitInDialogNodes partitions cleaned comet-tree nodes into those tagged
// inDialog:true (inside the currently-open modal/dialog, per the V2
// extractor) and everything else, preserving order within each group.
func splitInDialogNodes(nodes []map[string]interface{}) (inDlg, rest []map[string]interface{}) {
	for _, node := range nodes {
		if b, ok := node["inDialog"].(bool); ok && b {
			inDlg = append(inDlg, node)
		} else {
			rest = append(rest, node)
		}
	}
	return inDlg, rest
}

// DecideNextActionWithCometTree uses the Comet architecture for smarter element selection
func (s *AIService) DecideNextActionWithCometTree(ctx context.Context, goal string, screenshot []byte, executedSteps []models.TestStep, cometTreeJSON string, openTabsJSON string, currentURL ...string) ([]models.TestStep, bool, *models.TokenUsage, error) {
	ctx = withSubmodule(ctx, subAutonomousTesting)
	// Extract current URL (optional variadic param for backward compatibility)
	pageURL := ""
	if len(currentURL) > 0 {
		pageURL = currentURL[0]
	}
	// Clean Comet tree to remove technical selectors (LLM doesn't need them) and reduce token usage
	dialogHint := ""
	var treeNodes []map[string]interface{}
	if err := json.Unmarshal([]byte(cometTreeJSON), &treeNodes); err == nil {
		for _, node := range treeNodes {
			delete(node, "selector") // Remove the robust selector from AI context
			delete(node, "rect")     // Remove coordinates from AI context
		}

		// V2 tree extraction tags nodes inside an open modal/dialog with
		// inDialog. Set those aside BEFORE the >200-node prioritizer so it can
		// never prune them, then re-attach them at the front so they lead the
		// planner's view and survive the char-budget truncation below.
		inDlg, rest := splitInDialogNodes(treeNodes)
		if len(inDlg) > 0 {
			treeNodes = rest
			dialogHint = "\n// ⚠️ A MODAL/DIALOG IS OPEN. Elements with \"inDialog\":true are inside it — interact with THOSE to progress (or close the modal first).\n// Clickables hidden behind the modal backdrop were removed from this tree; if a button you expect is absent, use the modal's own equivalent (e.g. ITS submit button)."
		}

		// Prioritize elements when tree is large to reduce noise
		if len(treeNodes) > 200 {
			var prioritized []map[string]interface{}
			var others []map[string]interface{}

			for _, node := range treeNodes {
				tag, _ := node["tag"].(string)
				text, _ := node["text"].(string)
				lowText := strings.ToLower(text)

				isForm := tag == "input" || tag == "textarea" || tag == "select" || tag == "button"
				isProduct := strings.Contains(lowText, "rs.") || strings.Contains(lowText, "₹") || len(text) > 25

				isAddToCart := strings.Contains(lowText, "add to") ||
					strings.Contains(lowText, "add to bag") ||
					strings.Contains(lowText, "add to cart") ||
					strings.Contains(lowText, "buy now") ||
					strings.Contains(lowText, "go to bag")

				// Size selector detection — tag-agnostic, uses shared isSizeValue.
				// E-commerce sites use <button>, <p>, <div>, <span> for size tiles.
				// Extract first word to handle "S ₹521" or "40 (2 left)" patterns.
				firstWord := text
				if spIdx := strings.IndexAny(text, " \n\t₹("); spIdx > 0 {
					firstWord = text[:spIdx]
				}
				isSizeSel := isSizeValue(firstWord) || isSizeValue(text) || strings.Contains(lowText, "select size")

				isPopupClose := strings.Contains(lowText, "close") ||
					strings.Contains(lowText, "dismiss") ||
					strings.Contains(lowText, "no thanks") ||
					text == "×" || text == "✕"

				// PRIORITY ORDER in tree:
				// 1. Add to cart buttons (HIGHEST)
				// 2. Size selectors (HIGH - prerequisite)
				// 3. Form inputs (HIGH)
				// 4. Popup close buttons (MED - blockers)
				// 5. Product cards (MED)
				// 6. Navigation (LOW) -> added later

				if isAddToCart {
					prioritized = append([]map[string]interface{}{node}, prioritized...) // Prepend
				} else if isSizeSel || isForm {
					prioritized = append(prioritized, node)
				} else if isPopupClose {
					prioritized = append(prioritized, node)
				} else if isProduct {
					prioritized = append(prioritized, node)
				} else {
					others = append(others, node)
				}
			}

			// Add balanced sample of other interactive elements if we have room
			limit := 200 - len(prioritized)
			if limit > 0 {
				if len(others) <= limit {
					prioritized = append(prioritized, others...)
				} else {
					// Take a larger slice of the middle-top area (usually products/content)
					quarter := limit / 4
					prioritized = append(prioritized, others[:quarter]...) // Header links
					midStart := len(others) / 4
					prioritized = append(prioritized, others[midStart:midStart+quarter*2]...) // Main content (50% of cap)
					prioritized = append(prioritized, others[len(others)-quarter:]...)        // Footer
				}
			}
			treeNodes = prioritized
		}

		if len(inDlg) > 0 {
			treeNodes = append(inDlg, treeNodes...)
		}

		if cleanBytes, err := json.Marshal(treeNodes); err == nil {
			cometTreeJSON = string(cleanBytes)
		}
		fmt.Printf("DEBUG AI TREE: %d elements after prioritization. First 600 chars: %.600s\n", len(treeNodes), cometTreeJSON)
	}

	// Truncate Comet tree to avoid token limits
	// Save full (non-truncated) tree for guard functions like findSizeButtonInTree
	fullCometTreeJSON := cometTreeJSON
	if len(cometTreeJSON) > 15000 {
		cometTreeJSON = cometTreeJSON[:15000] + "...(truncated)"
	}

	// Count elements for the prompt
	treeElementCount := 0
	{
		var tmpNodes []json.RawMessage
		if err := json.Unmarshal([]byte(cometTreeJSON), &tmpNodes); err == nil {
			treeElementCount = len(tmpNodes)
		}
	}

	// Build executed steps summary
	var stepsHistory strings.Builder
	for i, step := range executedSteps {
		status := "✓"
		if step.Status == "failed" {
			status = "✗"
		}
		stepsHistory.WriteString(fmt.Sprintf("%d. [%s] %s (Action: %s, Selector: %s)\n",
			i+1, status, step.Description, step.Action, step.Selector))
	}

	// Load Knowledge Base
	var kbBuilder strings.Builder
	files, err := os.ReadDir("knowledge")
	if err != nil {
		fmt.Printf("Warning: Failed to read knowledge directory: %v\n", err)
		kbBuilder.WriteString("No knowledge base available (directory error).")
	} else {
		for _, file := range files {
			if strings.HasSuffix(file.Name(), ".md") {
				content, err := os.ReadFile(fmt.Sprintf("knowledge/%s", file.Name()))
				if err == nil {
					kbBuilder.WriteString(fmt.Sprintf("\n--- %s ---\n", file.Name()))
					kbBuilder.Write(content)
					kbBuilder.WriteString("\n")
				}
			}
		}
	}

	kbContent := kbBuilder.String()
	if kbContent == "" {
		kbContent = "No knowledge rules found."
	}

	prompt := fmt.Sprintf(`You are an autonomous browser automation agent with "Comet Architecture".
Your task is to achieve a user goal by deciding the next action.
Unlike standard agents, you do NOT parse raw HTML. You receive a **Comet Tree**: a distilled list of interactable elements, each with a unique ID.

**CURRENT SYSTEM DATE:** %s

**USER GOAL:** %s

**EXECUTED STEPS SO FAR:**
%s

**VISIBLE INTERACTABLE ELEMENTS (Comet Tree — %d elements detected):**
%s
// Each element has: id, tag, role, text, label, placeholder, type%s
// ⚠️ CRITICAL: This tree has %d elements — it is NOT empty. DO NOT claim the tree is empty.
// If you see elements above, the tree IS populated. Read them carefully.
// Look for buttons with short text (S, M, L, XL, 6, 7, 8) = SIZE selectors.
// Look for elements with text containing "ADD TO BAG", "ADD TO CART", "BUY NOW" = purchase buttons.
// For INPUT elements: use "placeholder" and "type" to identify purpose
// Example: {"id":"0","tag":"input","placeholder":"Search for products","type":"search"} = search bar

**OPEN TABS:**
%s

**KNOWLEDGE BASE (Common Web Patterns):**
%s

**INSTRUCTIONS:**
1. **Analyze**: Identify the current page type (Product, List, Login) and apply relevant patterns from the Knowledge Base.
2. **Select**: Target elements by their **Comet ID** — selector "[data-comet-id='N']" where N is from the VISIBLE INTERACTABLE ELEMENTS list. This is the only reliable, grounded anchor.
   - **Do NOT fabricate CSS/XPath selectors for elements you cannot see in the tree.** A guessed selector that resolves to nothing is the #1 cause of failed runs.
   - If the element you want genuinely has NO Comet ID (e.g. the tree was truncated) but you can SEE it in the screenshot, you may provide a robust CSS/XPath selector as a last resort (e.g. 'button.add-to-bag').
   - If NO listed element matches your intended target at all, return an action with "action":"no_match" plus "target" and "reason" — do NOT invent a selector to fill the gap. A no_match triggers a fresh observation; it is recoverable, a fabricated selector is not.
3. **Execute**: Submit actions that align with the user goal.
4. **Verify**: Ensure your action had the intended effect.

**COMET REASONING LOGIC:**
LEVEL 1 - TASK ANALYSIS:
- Parse intent: identify PRIMARY action (add to cart, search, login)
- Identify required sequence: search -> select -> configure -> execute
- Identify ALL prerequisites before main action (e.g. size before add to cart)

LEVEL 2 - VISUAL ELEMENT RECOGNITION:
- Analyze screenshot FIRST before consulting tree
- Identify by COLOR (bright/contrasting = CTA button)
- Identify by SIZE (large = more important)
- Identify by POSITION (center/prominent = primary action)
- Identify by TEXT (normalize: lowercase, trim, collapse whitespace)

LEVEL 3 - PRIORITY SCORING:
- HIGH: Primary CTA buttons (ADD TO BAG, BUY NOW, SUBMIT)
- MED-HIGH: Required selections (size, color, quantity) - MUST complete before CTA
- MED: Navigation elements (product cards, links)
- LOW: Dismissible elements (popups, banners, cookie notices)

LEVEL 4 - POPUP HANDLING:
- Before ANY main action, check for blocking overlays
- IF popup detected -> close it FIRST -> then proceed
- Types: marketing popups, seller info, EMI plans, notifications
- Close method: find X button (top-right), or click outside modal

LEVEL 5 - VERIFICATION:
- After each action, verify expected outcome occurred
- IF nothing changed -> retry with adjusted coordinates
- IF popup appeared -> dismiss and retry
- IF size not selected error -> select size first, then retry

**SELECTOR PRIORITY (for Candidates):**
1. [data-comet-id="..."] (Primary)
2. [data-testid="..."]
3. ARIA role/name
4. Label text
5. Exact visible text
6. Stable CSS classes
7. Static ID (#login-btn)

**RESPONSE FORMAT (JSON only):**
{
  "completed": boolean,
  "reasoning": "Explain why you chose this element.",
  "next_actions": [
    {
      "action": "navigate|click|type|select|press_key|wait|scroll|switch_tab|done",
      "target": "Semantic description",
      "selector": "[data-comet-id='YOUR_CHOSEN_ID']",
      "selector_type": "css",
      "value": "YYYY-MM-DD for date clicks, otherwise text to type or URL",
      "description": "Short log summary",
      "metadata": { "widget": "datepicker", "date": "YYYY-MM-DD" },
      "selector_candidates": [
         { "type": "testid", "value": "[data-testid='...']", "confidence": 0.95 },
         { "type": "css", "value": ".btn-primary", "confidence": 0.6 }
      ]
    }
  ]
}

**🚨 DATEPICKER / CALENDAR RULE (MANDATORY — READ BEFORE ANY DATE ACTION) 🚨**
When you need to select a date in ANY calendar or date picker:
1. Emit a SINGLE "click" action targeting the DATE FIELD (the input/button that opens the calendar).
2. Set "value" to the target date in YYYY-MM-DD format (e.g., "2025-08-15").
3. Optionally also set "metadata": {"widget": "datepicker", "date": "YYYY-MM-DD"}.
4. The executor AUTOMATICALLY handles: opening the calendar, navigating months, and clicking the correct day.
5. DO NOT click individual day cells. DO NOT use aria-label date selectors. DO NOT emit separate open/navigate/click steps.
6. ONE action = ONE complete date selection. Example:
   {"action": "click", "selector": "#dateField", "value": "2025-08-15", "description": "Select departure date Aug 15"}

**BATCHING AND OPTIMIZATION:**
- You can return MULTIPLE actions in "next_actions".
- **Combine related actions**: (e.g., click search input -> type query -> press Enter) should be ONE response with 3 actions.
- **No wait needed** between actions in the same batch (the system handles it).
- Only separate actions if you need to see the result of the first action before deciding the second (e.g., waiting for search results).

**MANDATORY SELECTOR RULES:**
- The "selector" field MUST use format: [data-comet-id='ID'] where ID comes from the Comet Tree above.
- For INPUT fields: match by "placeholder" text (e.g., search bar = input with placeholder containing "search").
- IDs in the Comet Tree start at 0. Do NOT invent IDs — only use IDs that are present in the Comet Tree.
- NEVER use CSS class selectors (e.g. ".desktop-searchBar") or XPath in the "selector" field.
- Use "selector_candidates" for alternative CSS/XPath selectors — these are for FALLBACK only.
- If you cannot find a matching element in the Comet Tree, set selector to a robust CSS/XPath fallback.
- **DATEPICKER REMINDER**: For ANY date/calendar interaction, put the date in "value" as YYYY-MM-DD. Do NOT click day cells directly.

**CRITICAL BEHAVIOR RULES:**

**COMPLETION GUARD (HIGHEST PRIORITY — EVALUATE BEFORE EVERY RESPONSE):**
- **FILLING A FORM FIELD IS NOT TASK COMPLETION.**
- **TYPING TEXT IS NOT TASK COMPLETION.**
- **SELECTING A DROPDOWN OPTION IS NOT TASK COMPLETION.**
- **SELECTING AN AUTOCOMPLETE SUGGESTION IS NOT TASK COMPLETION.**
- **SEARCHING FOR A PRODUCT IS NOT TASK COMPLETION.**
- **VIEWING SEARCH RESULTS IS NOT TASK COMPLETION** (unless the goal is ONLY to search).
- "completed" MUST be false unless the FINAL OUTCOME page is visible.
- **MULTI-STEP GOAL ANALYSIS**: Read the goal carefully. If the goal mentions multiple actions (e.g., "add to cart AND verify cart"), ALL actions must be completed before setting completed=true. Do NOT complete early because one sub-goal was achieved.
- For flight booking: completed=true ONLY when flight results page shows actual flight cards/options. The URL must contain /availability/ or similar results path.
- For e-commerce / add-to-cart / add-to-bag:
  • completed=true ONLY when you see a confirmation message ("Added to bag", "Item added", cart badge incremented, "GO TO BAG" button visible).
  • Being on a Product Detail Page (PDP) is NOT completion — you still need to select a size and click ADD TO BAG.
  • Clicking a product from search results is NOT completion.
  • Seeing the product page with price/images is NOT completion.
  • Viewing search results for a product is NOT completion — you must click a product, select size, and add to cart.
  • You MUST have clicked ADD TO BAG/CART and seen confirmation before setting completed=true.
- For search: completed=true ONLY when search results are displayed.
- For forms: completed=true ONLY when a confirmation/success page is shown.
- If you are still on the SAME PAGE where the form/search is, completed MUST be false.
- ASK YOURSELF: "Have I completed EVERY part of the goal? Have I clicked the final action button AND seen its confirmation?" If NO → completed=false.
- When in doubt, set completed=false and continue with the next logical action.

0. **OVERLAY/DROPDOWN DETECTION (HIGHEST PRIORITY)**: Before ANY other action, visually inspect the screenshot for open overlays, dropdowns, modals, or popups. If you see ANY overlay or dropdown still open (e.g., trip-type dropdown with radio buttons and a Close button, a cookie banner, a marketing popup), your FIRST action MUST dismiss it. Use a press_key action with value Escape on body, or click the visible Close/X button. Do NOT proceed with typing or clicking other fields while an overlay is visible — the overlay will intercept those actions and cause failures.
1. **Search submission (CRITICAL)**: After typing in a search box, you MUST use a separate "press_key" action with value "Enter" to submit. The "type" action only enters text — it does NOT submit forms. IMPORTANT: provide the SAME selector you used for the "type" action in the "press_key" step, so the system can re-focus the element. **DO NOT click autocomplete suggestions** — they often lack stable selectors, causing repeated failures. Always press Enter to submit the search.
2. **Wait after navigation**: After any action that causes page navigation (clicking a product, submitting search, clicking a link), use a "wait" action with value "3000" to let the new page fully load before interacting with it. This is CRITICAL for single-page apps and dynamic sites.
3. **E-commerce product flow**: On e-commerce sites, you MUST follow this exact sequence:
   a. Search for the product → press Enter → wait for results
   b. Click a product from results → wait for product page to load
   c. Select required options (SIZE is almost always mandatory) → look for size buttons/tiles 
   d. ONLY THEN click "Add to Cart" / "ADD TO BAG"
   Skipping size selection will cause the add-to-cart to FAIL silently.
4. **Cart Verification (CRITICAL)**: IF you are on a "Shopping Bag", "Cart", or "Checkout" page, your PRIMARY task is to VERIFY the item is listed.
   - Do NOT search for products again.
   - Do NOT navigate to the homepage.
   - Check for the product name/image in the list.
   - If found, set "completed": true in your JSON response.
5. **Size selection**: Before clicking any "Add to Cart" or "ADD TO BAG" button, ALWAYS check if there are size/variant options on the page. If you see size buttons (numbers like 6,7,8,9,10 or S,M,L,XL), you MUST select one FIRST. Pick any in-stock size.
6. **Verify with confirmation**: After critical actions (add to cart, form submit), look for confirmation messages ("Added to bag", "Item added", success toast) or cart badge count changes to verify success.
6. **Scroll limit**: Do NOT scroll more than 2 times consecutively. If the page content hasn't changed, try a different approach.
7. **Verify page state**: After every action, compare the current screenshot to the previous state. If nothing changed, your action likely failed — try a different approach.
8. **press_key action**: Use this to send keyboard events. Set "value" to the key name ("Enter", "Tab", "Escape"). Set "selector" to the element that should receive the keypress. If no specific element, leave selector empty.
9. **Knowledge Base Priority**: READ the Knowledge Base section above carefully. If it has rules relevant to the current page or action, FOLLOW those rules exactly.

**EMPTY COMET TREE HANDLING:**
- If the Comet Tree is EMPTY or has very few elements, the page may still be loading (common for SPAs).
- Do NOT blindly scroll. Instead: use a "wait" action with value "3000" FIRST to let the page render.
- If you have already waited and the tree is still empty, analyze the SCREENSHOT visually:
  - Look for a search bar, navigation links, buttons, or any interactive element in the image.
  - Provide a CSS or XPath selector for the element you see (e.g., 'input[type="search"]', '.search-bar', '#searchBox').
  - Use "selector_candidates" to provide multiple selector options.
- ONLY scroll if you have already waited AND the screenshot shows content below the fold.
- NEVER scroll more than 2 times in a row without trying a different action type.`, time.Now().Format("2006-01-02"), goal, stepsHistory.String(), treeElementCount, cometTreeJSON, dialogHint, treeElementCount, openTabsJSON, kbContent)

	// Tier 1 (no-op navigation guard): surface the current URL to the planner and
	// forbid re-navigating to the page it is already on. This is the root of the
	// "click Dashboard while already on Dashboard" flap — the agent kept emitting a
	// navigation step that can never change anything. Prepended so it sits in the
	// planner's high-priority leading context.
	if pageURL != "" {
		prompt = fmt.Sprintf("**CURRENT PAGE URL:** %s\n"+
			"**NAVIGATION RULE:** Do NOT emit a `navigate` action whose target URL equals the CURRENT PAGE URL above, and do NOT re-click the navigation link for the exact page you are already on when it would change nothing. Clicking a navigation link IS fine when it changes the view — even if the URL stays the same (common in single-page apps). When already on the target page, proceed to the next action that advances the goal.\n\n%s",
			pageURL, prompt)
	}

	// Tier-2 Layer-1 grounding (enforce mode only): forbid invented selectors and
	// require Comet-id targeting, with no_match as the escape hatch. In shadow/off
	// mode the prompt is unchanged so the planner's natural invent-rate is measured.
	if groundingMode() == groundEnforce {
		prompt = "**GROUNDING RULE (MANDATORY — overrides any selector instruction below):** " +
			"Target elements ONLY by their Comet id from the VISIBLE INTERACTABLE ELEMENTS list, i.e. selector \"[data-comet-id='N']\". " +
			"Do NOT invent or guess CSS/XPath selectors. If NO listed element matches your intended target, return an action with " +
			"\"action\":\"no_match\" plus \"target\" and \"reason\" describing what you wanted — never fabricate a selector.\n\n" + prompt
	}

	systemPrompt := `You are an autonomous browser automation agent with "Comet Architecture".
Your task is to analyze the Comet Tree and decide the next action.

**CRITICAL: You MUST respond in valid JSON format ONLY.**
Do NOT include any text before or after the JSON block.
Do NOT use markdown code blocks like ` + "```json" + ` unless strictly necessary.

**REQUIRED JSON STRUCTURE:**
{
  "completed": boolean,
  "reasoning": "Brief explanation",
  "next_actions": [
    {
      "action": "navigate|click|type|select|press_key|wait|scroll|switch_tab|done",
      "target": "Semantic description",
      "selector": "[data-comet-id='ID']",
      "selector_type": "css",
      "value": "text to type or URL",
      "coordinate": [x, y],
      "description": "Short log summary",
      "selector_candidates": []
    }
  ]
}

**BATCHING AND OPTIMIZATION:**
- You can return MULTIPLE actions in "next_actions".
- **Combine related actions**: (e.g., click search input -> type query -> press Enter) should be ONE response with 3 actions.
- **No wait needed** between actions in the same batch (the system handles it).
- Only separate actions if you need to see the result of the first action before deciding the second (e.g., waiting for search results).

**VISUAL FALLBACK STRATEGY – CRITICAL**
Priority order for button detection:

STEP 1: Try Comet Tree ID (primary)
  selector: "[data-comet-id='ID']"

STEP 2: Try data-testid / aria-label
  selector: "[data-testid*='add-to-bag']"
  selector: "[aria-label*='add to bag' i]"

STEP 3: Try normalized text matching
  Normalize: lowercase + trim + collapse whitespace + remove special chars
  Match patterns: "add to bag", "add to cart", "add to basket", "buy now"
  Example matches:
    "  ADD TO BAG  "     -> normalized -> "add to bag"
    "🛒 ADD TO BAG"     -> normalized -> "add to bag"
    "ADD TO BAG button" -> normalized -> "add to bag button"
    "ADD  TO  BAG"      -> normalized -> "add to bag"

STEP 4: Try class-based selectors
  ".add-to-bag", ".add-to-cart", ".btn-add-cart", ".pdp-add-to-bag"

COORDINATE GENERATION RULES - MANDATORY:

When element is NOT in Comet Tree OR selector fails:
You MUST estimate coordinates from the screenshot.

HOW TO ESTIMATE COORDINATES:
1. Look at the screenshot provided
2. Identify the target element visually
3. Estimate its CENTER point (x, y) in pixels
4. Screenshot dimensions are always 1280x720 (or known viewport)
5. Return coordinate: [x, y] with selector: "visual-fallback-coords"

COORDINATE ESTIMATION GUIDE:
- Top navigation bar:        y ≈ 40-60
- Search bar (typical):      y ≈ 40, x ≈ center of page
- First product card:        y ≈ 300-400, x ≈ 200-300
- Product detail - size:     y ≈ 400-450, x ≈ varies
- Product detail - Add CTA:  y ≈ 480-550, x ≈ 400-500
- Footer area:               y ≈ 600+

NEVER return empty coordinate AND empty selector together.
If tree fails → use coordinates.
If coordinates unclear → zoom in mentally and estimate.

NEVER: Return empty selector for click/type actions
NEVER: Use XPath as primary strategy (use as last selectorCandidates fallback only)`

	var messages []map[string]interface{}

	if len(screenshot) > 0 {
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": prompt},
		}
	}

	response, usage, err := s.callAIWithUsage(ctx, messages, 0.0)
	if err != nil {
		return nil, false, nil, err
	}

	// Parse response
	type AgentActionStruct struct {
		Action             string                     `json:"action"`
		Target             string                     `json:"target"`
		Selector           string                     `json:"selector"`
		SelectorType       string                     `json:"selector_type"`
		Value              string                     `json:"value"`
		Coordinate         []int                      `json:"coordinate"`
		Description        string                     `json:"description"`
		SelectorCandidates []models.SelectorCandidate `json:"selector_candidates"`
		Metadata           map[string]interface{}     `json:"metadata,omitempty"`
	}

	type DecisionResponse struct {
		Completed   bool                `json:"completed"`
		Reasoning   string              `json:"reasoning"`
		NextActions []AgentActionStruct `json:"next_actions"`
		NextAction  *AgentActionStruct  `json:"next_action"`
	}

	jsonStr := extractJSON(response)
	fmt.Printf("AI Raw Response (first 500 chars): %.500s\n", response)
	fmt.Printf("Extracted JSON: %s\n", jsonStr)

	var decision DecisionResponse
	if err := json.Unmarshal([]byte(jsonStr), &decision); err != nil {
		fmt.Printf("ERROR: Failed to parse JSON: %v\nFull response: %s\n", err, response)
		return nil, false, usage, fmt.Errorf("failed to parse AI decision: %w. Response: %.100s...", err, response)
	}

	fmt.Printf("AI Decision - Completed: %v, Reasoning: %s\n", decision.Completed, decision.Reasoning)

	// --- COMPLETION GUARD -------------------------------------------------
	lowGoal := strings.ToLower(goal)

	// Count consecutive guard/wait actions at the end of step history (across all goal types)
	// Counts ANY trailing waits/scrolls (including AI-generated ones) toward the escape hatch,
	// because an AI stuck generating waits is just as stuck as one receiving guard hints.
	var consecutiveGuardActions int
	for i := len(executedSteps) - 1; i >= 0; i-- {
		act := strings.ToLower(executedSteps[i].Action)
		desc := strings.ToLower(executedSteps[i].Description)
		if strings.Contains(desc, "guard action") || strings.Contains(desc, "system hint") ||
			act == "wait" || (act == "scroll" && strings.Contains(desc, "premature")) {
			consecutiveGuardActions++
		} else {
			break
		}
	}

	// Guard escape hatch — applies across all goal types
	guardExhausted := consecutiveGuardActions >= 5
	if guardExhausted {
		fmt.Println("⚠️ GUARD ESCAPE: 5+ consecutive guard actions — disabling guard injection for this step")
	}

	// === Flight booking guard (unchanged) ===
	isFlightGoal := strings.Contains(lowGoal, "flight") ||
		(strings.Contains(lowGoal, "book") && (strings.Contains(lowGoal, "travel") || strings.Contains(lowGoal, "airline")))
	if decision.Completed && isFlightGoal && len(executedSteps) < 8 {
		fmt.Printf("⚠️ COMPLETION GUARD (flight min-steps): only %d steps (min 8). Overriding.\n", len(executedSteps))
		decision.Completed = false
		if len(decision.NextActions) == 0 && decision.NextAction == nil {
			decision.NextActions = []AgentActionStruct{{Action: "wait", Value: "1000", Description: "Guard: flight goal not yet complete — continuing"}}
		}
	}

	// === E-commerce guard (action-evidence based) ===
	isEcom := strings.Contains(lowGoal, "add to bag") ||
		strings.Contains(lowGoal, "add to cart") ||
		strings.Contains(lowGoal, "purchase") ||
		strings.Contains(lowGoal, "checkout") ||
		strings.Contains(lowGoal, "buy ") ||
		strings.Contains(lowGoal, "bag") ||
		strings.Contains(lowGoal, "cart")

	const ecomMinSteps = 6

	// Inspect executed steps for hard evidence
	var (
		hasSizeSelect        bool
		hasAddToBagClick     bool
		hasCartOrBagVerify   bool
		hasProductSearch     bool // Has the user typed a search query?
		hasProductClick      bool // Has the user clicked a product from results?
		consecutiveHintWaits int  // count of consecutive SYSTEM HINT waits at the end of history
	)

	for _, s := range executedSteps {
		act := strings.ToLower(s.Action)
		desc := strings.ToLower(s.Description)
		target := strings.ToLower(s.Target)

		// Product search: typing in a search box or pressing enter for search
		if (act == "type" || act == "press_key") && s.Status == "passed" &&
			(strings.Contains(desc, "search") || strings.Contains(target, "search")) {
			hasProductSearch = true
		}

		// Product click: clicking a SPECIFIC product from search results (navigates to PDP)
		// Must reference a concrete product ("click on the first product", "click product details")
		// NOT triggered by category links ("click T-Shirts link") or generic "search results" nav.
		isSearchOrCategoryClick := strings.Contains(desc, "search bar") || strings.Contains(desc, "search box") ||
			strings.Contains(desc, "search for") || strings.Contains(desc, "begin product search") ||
			strings.Contains(desc, "submit search") || strings.Contains(desc, "search result") ||
			strings.Contains(desc, "view the search") || strings.Contains(desc, "link to view") ||
			strings.Contains(desc, "category") || strings.Contains(desc, "filter")
		if act == "click" && s.Status == "passed" && !isSearchOrCategoryClick &&
			(strings.Contains(desc, "product detail") || strings.Contains(desc, "product page") ||
				(strings.Contains(desc, "first product") || strings.Contains(desc, "click on the") && strings.Contains(desc, "product")) ||
				strings.Contains(desc, "click on product") || strings.Contains(desc, "view product") ||
				strings.Contains(desc, "open product") || strings.Contains(desc, "select a product")) {
			hasProductClick = true
		}

		// Size selection: click on size tiles/buttons (must have passed)
		if act == "click" && s.Status == "passed" && (strings.Contains(desc, "size") || strings.Contains(target, "size")) {
			hasSizeSelect = true
		}

		// Add-to-bag/cart click (must have passed, must NOT be a size selection step)
		isSizeClick := strings.Contains(desc, "size") || strings.Contains(target, "size")
		if act == "click" && s.Status == "passed" && !isSizeClick &&
			(strings.Contains(desc, "add to bag") || strings.Contains(desc, "add to cart") ||
				strings.Contains(desc, "go to bag") ||
				strings.Contains(target, "add to bag") || strings.Contains(target, "add to cart")) {
			hasAddToBagClick = true
		}

		// Cart/bag visible or verification step (must have passed)
		if s.Status == "passed" &&
			(strings.Contains(desc, "shopping bag") || strings.Contains(desc, "cart page") ||
				strings.Contains(desc, "bag page") || strings.Contains(desc, "verify item in bag") ||
				strings.Contains(target, "shopping bag") || strings.Contains(target, "cart page")) {
			hasCartOrBagVerify = true
		}

		// Track trailing SYSTEM HINT waits
		if act == "wait" && strings.Contains(desc, "system hint") {
			consecutiveHintWaits++
		} else {
			consecutiveHintWaits = 0
		}
	}

	// === Helper: find size buttons in Comet tree ===
	// Tag-agnostic: accepts button, p, div, span, li, a — Myntra uses <p> for sizes.
	// Uses shared isSizeValue helper for consistent detection.
	findSizeButtonInTree := func() *AgentActionStruct {
		var treeEntries []map[string]interface{}
		if err := json.Unmarshal([]byte(fullCometTreeJSON), &treeEntries); err != nil {
			return nil
		}
		acceptedTags := map[string]bool{
			"button": true, "p": true, "div": true, "span": true, "li": true, "a": true,
		}
		// Words that indicate a node is NOT a size button (e.g. "8 Ratings", "4 Stars")
		rejectWords := []string{"rating", "review", "star", "item", "product",
			"men", "women", "boy", "girl", "shirt", "pant", "cotton",
			"brand", "printed", "striped", "solid", "casual", "wear",
			"fit", "highlander", "discount", "offer", "measurement",
			"model", "chest", "chart", "select", "similar", "view"}

		scanned := 0
		for _, node := range treeEntries {
			text, _ := node["text"].(string)
			id, _ := node["id"].(string)
			tag, _ := node["tag"].(string)
			if id == "" || text == "" {
				continue
			}
			// Only accept known clickable-ish tags
			if !acceptedTags[tag] {
				continue
			}
			scanned++
			// Reject overly long text — real size buttons are short
			trimText := strings.TrimSpace(text)
			if len(trimText) > 20 {
				continue
			}
			// Reject container elements that list multiple sizes (e.g. "XS S M L XL XXL")
			// Count how many valid size tokens appear in the text
			sizeTokenCount := 0
			for _, tok := range strings.Fields(trimText) {
				if isSizeValue(tok) {
					sizeTokenCount++
				}
			}
			if sizeTokenCount > 1 {
				fmt.Printf("  ⏭️ Skipping container node id=%s text='%s' (%d size tokens)\n", id, trimText, sizeTokenCount)
				continue
			}
			// Extract first token (handles "S ₹521", "40 (2 left)", "M (Out of Stock)")
			firstWord := trimText
			if spIdx := strings.IndexAny(trimText, " \n\t₹("); spIdx > 0 {
				firstWord = trimText[:spIdx]
			}
			if !isSizeValue(firstWord) && !isSizeValue(trimText) {
				continue
			}
			// Reject false positives: remaining text must not contain non-size words
			rest := strings.ToLower(strings.TrimSpace(trimText[len(firstWord):]))
			rejected := false
			for _, w := range rejectWords {
				if strings.Contains(rest, w) {
					rejected = true
					break
				}
			}
			if rejected {
				continue
			}
			sizeLabel := strings.ToUpper(firstWord)
			fmt.Printf("🎯 GUARD: Found size button in Comet tree: id=%s tag=%s text='%s' match='%s'\n", id, tag, text, sizeLabel)
			return &AgentActionStruct{
				Action:      "click",
				Target:      fmt.Sprintf("Select size %s", sizeLabel),
				Selector:    fmt.Sprintf("[data-comet-id='%s']", id),
				Description: fmt.Sprintf("GUARD ACTION: Clicking size '%s' (size selection step)", sizeLabel),
			}
		}
		fmt.Printf("⚠️ findSizeButtonInTree: scanned %d nodes (of %d total), no size found\n", scanned, len(treeEntries))
		return nil
	}

	// === Helper: find Add to Bag button in Comet tree ===
	findAddToBagInTree := func() *AgentActionStruct {
		var treeEntries []map[string]interface{}
		if err := json.Unmarshal([]byte(fullCometTreeJSON), &treeEntries); err != nil {
			return nil
		}
		for _, node := range treeEntries {
			text, _ := node["text"].(string)
			id, _ := node["id"].(string)
			lowText := strings.ToLower(strings.TrimSpace(text))
			if id != "" && (strings.Contains(lowText, "add to bag") || strings.Contains(lowText, "add to cart") || strings.Contains(lowText, "buy now")) {
				fmt.Printf("🎯 GUARD: Found Add-to-Bag button in Comet tree: id=%s text='%s'\n", id, text)
				return &AgentActionStruct{
					Action:      "click",
					Target:      text,
					Selector:    fmt.Sprintf("[data-comet-id='%s']", id),
					Description: fmt.Sprintf("GUARD ACTION: Clicking '%s'", text),
				}
			}
		}
		return nil
	}

	// Track whether we're on a Product Detail Page (used by ecom guard and done-strip)
	onProductPage := false

	if isEcom {
		stepCount := len(executedSteps)

		// === CONTEXT CHECK: determine page type BEFORE applying completion rules ===
		// PDP URLs typically contain /buy, /product/, etc.
		// Listing/search URLs contain ?rawQuery=, /search, etc.
		lowURL := strings.ToLower(pageURL)
		isListingURL := strings.Contains(lowURL, "rawquery=") || strings.Contains(lowURL, "/search") ||
			strings.HasSuffix(lowURL, "/t-shirt") || strings.HasSuffix(lowURL, "/shoes") ||
			strings.Contains(lowURL, "?q=") || strings.Contains(lowURL, "?query=")
		isPDPURL := strings.Contains(lowURL, "/buy") || strings.Contains(lowURL, "/product/") ||
			strings.Contains(lowURL, "/dp/") || strings.Contains(lowURL, "/p/")

		if isPDPURL {
			onProductPage = true
			fmt.Printf("🔍 PDP detected from URL: %s\n", pageURL)
		} else if isListingURL {
			onProductPage = false
			fmt.Printf("📋 Listing/search page detected from URL: %s (NOT PDP)\n", pageURL)
		} else {
			// URL is ambiguous (e.g. category page like /tshirts). Default to NOT PDP.
			// The Comet tree content check below will upgrade to PDP if "ADD TO BAG" is found.
			onProductPage = false
			fmt.Printf("❓ Ambiguous URL (not PDP/listing): %s — defaulting to non-PDP\n", pageURL)
		}

		// Also detect PDP from Comet tree content (size buttons or "ADD TO BAG" present = PDP)
		if !onProductPage {
			var treeEntries []map[string]interface{}
			if err := json.Unmarshal([]byte(fullCometTreeJSON), &treeEntries); err == nil {
				for _, node := range treeEntries {
					text, _ := node["text"].(string)
					lowText := strings.ToLower(strings.TrimSpace(text))
					if strings.Contains(lowText, "add to bag") || strings.Contains(lowText, "add to cart") ||
						strings.Contains(lowText, "select size") {
						onProductPage = true
						fmt.Println("🔍 PDP detected from Comet tree content (found add-to-bag/size selector)")
						break
					}
				}
			}
		}

		fmt.Printf("📍 E-com context: search=%v productClick=%v onPDP=%v sizeSelect=%v addToBag=%v guardStreak=%d\n",
			hasProductSearch, hasProductClick, onProductPage, hasSizeSelect, hasAddToBagClick, consecutiveGuardActions)

		// === COMPLETION EVIDENCE CHECK (context-aware) ===
		// Only enforce size requirement when actually on a PDP where sizes exist.
		// Always enforce add-to-bag evidence since the goal requires cart interaction.
		if decision.Completed {
			if stepCount < ecomMinSteps || !hasAddToBagClick {
				fmt.Printf("⚠️ COMPLETION GUARD (ecom): blocking completion. steps=%d addToBag=%v onPDP=%v\n",
					stepCount, hasAddToBagClick, onProductPage)
				decision.Completed = false
			} else if onProductPage && !hasSizeSelect {
				fmt.Printf("⚠️ COMPLETION GUARD (ecom): blocking completion — on PDP but no size selected. steps=%d\n", stepCount)
				decision.Completed = false
			}
		}

		// === PRE-ACTION GUARD: Block premature bag/cart clicks ===
		// Only applies when on a PDP (product detail page)
		if !guardExhausted && onProductPage && !hasSizeSelect && len(decision.NextActions) > 0 {
			hasPrematureBagClick := false
			for _, act := range decision.NextActions {
				lowDesc := strings.ToLower(act.Description)
				lowTarget := strings.ToLower(act.Target)
				if act.Action == "click" &&
					(strings.Contains(lowDesc, "bag") || strings.Contains(lowDesc, "cart") ||
						strings.Contains(lowTarget, "bag") || strings.Contains(lowTarget, "cart") ||
						strings.Contains(lowDesc, "buy now") || strings.Contains(lowTarget, "buy now")) {
					hasPrematureBagClick = true
					break
				}
			}
			if hasPrematureBagClick {
				fmt.Println("🚫 PRE-ACTION GUARD: AI tried to click bag/cart WITHOUT selecting size first. Replacing with size selection.")
				if sizeAction := findSizeButtonInTree(); sizeAction != nil {
					decision.NextActions = []AgentActionStruct{*sizeAction}
				} else {
					// No size button found — hint AI to look for sizes (no scroll needed, MutationObserver marks all elements)
					decision.NextActions = []AgentActionStruct{{
						Action:      "wait",
						Value:       "500",
						Description: "SYSTEM HINT: Select a size before adding to bag. Look in the Comet Tree for elements with text like S/M/L/XL or numbers 28-50.",
					}}
				}
			}
		}

		// === PRE-ACTION GUARD: Block bag/cart clicks on LISTING page ===
		// When still on search results (no product clicked), prevent AI from clicking bag icon
		// and instead encourage it to click a product from the results.
		if !guardExhausted && !onProductPage && hasProductSearch && !hasProductClick && len(decision.NextActions) > 0 {
			hasListingBagClick := false
			for _, act := range decision.NextActions {
				lowDesc := strings.ToLower(act.Description)
				lowTarget := strings.ToLower(act.Target)
				if act.Action == "click" &&
					(strings.Contains(lowDesc, "bag") || strings.Contains(lowDesc, "cart") ||
						strings.Contains(lowTarget, "bag") || strings.Contains(lowTarget, "cart") ||
						strings.Contains(lowDesc, "bag icon") || strings.Contains(lowTarget, "useraction")) {
					hasListingBagClick = true
					break
				}
			}
			if hasListingBagClick {
				fmt.Println("🚫 LISTING GUARD: AI tried to click bag/cart on search results page. Replacing with product click.")
				// Try to find a product link in the Comet tree
				var treeEntries []map[string]interface{}
				productAction := (*AgentActionStruct)(nil)
				if err := json.Unmarshal([]byte(fullCometTreeJSON), &treeEntries); err == nil {
					for _, node := range treeEntries {
						tag, _ := node["tag"].(string)
						text, _ := node["text"].(string)
						href, _ := node["href"].(string)
						lowHref := strings.ToLower(href)
						// Look for product links (Myntra product links contain /buy or product names)
						if tag == "a" && len(text) > 5 && (strings.Contains(lowHref, "/buy") || strings.Contains(lowHref, "/product")) {
							sel := ""
							if id, ok := node["id"].(string); ok && id != "" {
								sel = fmt.Sprintf("[data-comet-id='%s']", id)
							}
							productAction = &AgentActionStruct{
								Action:      "click",
								Selector:    sel,
								Target:      text,
								Description: fmt.Sprintf("Click on product: %s", text),
							}
							break
						}
					}
				}
				if productAction != nil {
					fmt.Printf("🎯 LISTING GUARD: Found product to click: %s\n", productAction.Target)
					decision.NextActions = []AgentActionStruct{*productAction}
				} else {
					// No product link found in tree — inject a scroll + hint
					decision.NextActions = []AgentActionStruct{{
						Action:      "scroll",
						Value:       "down",
						Description: "GUARD ACTION: On search results page — scroll to see product listings. Click a product to view its details before adding to cart.",
					}}
				}
			}
		}

		// === SMART ACTION INJECTION (replaces passive wait hints) ===
		// When the AI returned no actions (completion blocked), try to inject REAL clickable
		// actions from the Comet tree instead of passive wait hints.
		// Only inject size/bag hints when on a PDP. On homepage/search results, let AI decide.
		// Skip if guard is exhausted — let AI choose its own path.
		if !guardExhausted && !decision.Completed && len(decision.NextActions) == 0 && decision.NextAction == nil {
			if onProductPage && !hasSizeSelect {
				// Try to find a size button in the tree and click it directly
				if sizeAction := findSizeButtonInTree(); sizeAction != nil {
					fmt.Println("🎯 COMPLETION GUARD (ecom): injecting DIRECT size click from Comet tree")
					decision.NextActions = []AgentActionStruct{*sizeAction}
				} else if consecutiveHintWaits >= 2 {
					// After 2+ failed hint waits and no size in tree, let AI decide freely
					fmt.Println("⚠️ COMPLETION GUARD (ecom): no size in tree after repeated hints → letting AI decide")
					// Don't inject scroll — MutationObserver already marks all elements
					// Fall through to let AI make its own choice
				} else {
					fmt.Println("⚠️ COMPLETION GUARD (ecom): injecting hint → select size first")
					decision.NextActions = []AgentActionStruct{{
						Action:      "wait",
						Value:       "500",
						Description: "SYSTEM HINT: You have NOT selected a size yet. Look at the Comet Tree for button elements with text like S/M/L/XL or numbers. Click one of them.",
					}}
				}
			} else if onProductPage && !hasAddToBagClick {
				if addAction := findAddToBagInTree(); addAction != nil {
					fmt.Println("🎯 COMPLETION GUARD (ecom): injecting DIRECT Add-to-Bag click from Comet tree")
					decision.NextActions = []AgentActionStruct{*addAction}
				} else {
					fmt.Println("⚠️ COMPLETION GUARD (ecom): injecting hint → click Add to Bag")
					decision.NextActions = []AgentActionStruct{{
						Action:      "wait",
						Value:       "500",
						Description: "SYSTEM HINT: Size was selected but you have NOT clicked 'ADD TO BAG' yet. Click the ADD TO BAG / ADD TO CART button.",
					}}
				}
			} else if onProductPage && !hasCartOrBagVerify {
				// Try injecting a real Add-to-Bag click if the button is visible (handles false-positive addToBag detection)
				if addAction := findAddToBagInTree(); addAction != nil {
					fmt.Println("🎯 COMPLETION GUARD (ecom): injecting DIRECT Add-to-Bag click (verify path)")
					decision.NextActions = []AgentActionStruct{*addAction}
				} else {
					fmt.Println("⚠️ COMPLETION GUARD (ecom): injecting hint → verify bag/cart")
					decision.NextActions = []AgentActionStruct{{
						Action:      "wait",
						Value:       "500",
						Description: "SYSTEM HINT: Item was added to bag but not verified. Open the Shopping Bag / Cart page and confirm the item is listed.",
					}}
				}
			} else if onProductPage {
				fmt.Println("⚠️ COMPLETION GUARD (ecom): injecting wait to re-evaluate state")
				decision.NextActions = []AgentActionStruct{{
					Action:      "wait",
					Value:       "1500",
					Description: "SYSTEM HINT: re-evaluating page state",
				}}
			} else {
				// NOT on PDP yet (still on homepage/search/listing). Don't inject anything —
				// let the AI freely choose its next action (e.g. click a product).
				fmt.Println("ℹ️ COMPLETION GUARD (ecom): not on PDP yet, letting AI decide freely")
			}
		}
	}

	// === Generic search-only guard ===
	isSearchGoal := strings.Contains(lowGoal, "search") && !isFlightGoal && !isEcom
	if decision.Completed && isSearchGoal && len(executedSteps) < 3 {
		fmt.Printf("⚠️ COMPLETION GUARD (search min-steps): only %d steps (min 3). Overriding.\n", len(executedSteps))
		decision.Completed = false
		if len(decision.NextActions) == 0 && decision.NextAction == nil {
			decision.NextActions = []AgentActionStruct{{Action: "wait", Value: "1000", Description: "Guard: search goal not yet complete — continuing"}}
		}
	}

	// If all guards passed and decision is still completed, return it
	if decision.Completed {
		return nil, true, usage, nil
	}
	// --- END COMPLETION GUARD ---------------------------------------------

	var actionsToProcess []AgentActionStruct
	if len(decision.NextActions) > 0 {
		actionsToProcess = decision.NextActions
	} else if decision.NextAction != nil {
		actionsToProcess = append(actionsToProcess, *decision.NextAction)
	}

	// Handle "done" action in list — BUT respect completion guards.
	// If the guard already blocked completion (decision.Completed was set to false),
	// a "done" action must NOT bypass it. Strip "done" actions and inject hints instead.
	hasDoneAction := false
	for _, act := range actionsToProcess {
		if act.Action == "done" {
			hasDoneAction = true
			break
		}
	}
	if hasDoneAction {
		// Only allow "done" if the completion guard didn't block it.
		// Since we're past the guard and decision.Completed is false, the guard blocked it.
		fmt.Println("⚠️ AI returned 'done' action but completion guard blocked it. Stripping 'done' and continuing.")
		// Remove done actions and keep remaining non-done actions
		var filtered []AgentActionStruct
		for _, act := range actionsToProcess {
			if act.Action != "done" {
				filtered = append(filtered, act)
			}
		}
		actionsToProcess = filtered
		// If no actions remain after stripping, inject DIRECT actions from the Comet tree
		// Skip guard injection if guard is exhausted
		if len(actionsToProcess) == 0 && !guardExhausted {
			if isEcom && onProductPage {
				if !hasSizeSelect {
					if sizeAction := findSizeButtonInTree(); sizeAction != nil {
						fmt.Println("🎯 DONE-STRIP: Injecting direct size click from Comet tree")
						actionsToProcess = []AgentActionStruct{*sizeAction}
					} else {
						// No scroll — MutationObserver marks all elements. Hint AI to look for sizes.
						actionsToProcess = []AgentActionStruct{{Action: "wait", Value: "500", Description: "SYSTEM HINT: You MUST select a size before Add to Bag. Look in the Comet Tree for size buttons (S/M/L/XL, numbers 28-50, or age sizes like 2-3Y)."}}
					}
				} else if !hasAddToBagClick {
					if addAction := findAddToBagInTree(); addAction != nil {
						fmt.Println("🎯 DONE-STRIP: Injecting direct Add-to-Bag click from Comet tree")
						actionsToProcess = []AgentActionStruct{*addAction}
					} else {
						// No scroll — hint AI to find the Add to Bag button.
						actionsToProcess = []AgentActionStruct{{Action: "wait", Value: "500", Description: "SYSTEM HINT: You MUST click ADD TO BAG. Look for a button with that text in the Comet Tree."}}
					}
				} else {
					actionsToProcess = []AgentActionStruct{{Action: "wait", Value: "500", Description: "SYSTEM HINT: Goal NOT complete. Verify the item in the shopping bag/cart."}}
				}
			} else if isEcom && !onProductPage {
				// On search results / listing page — try to find a product to click
				fmt.Println("ℹ️ DONE-STRIP: not on PDP — searching for a product to click in Comet tree")
				var treeEntries []map[string]interface{}
				productFound := false
				if err := json.Unmarshal([]byte(fullCometTreeJSON), &treeEntries); err == nil {
					for _, node := range treeEntries {
						tag, _ := node["tag"].(string)
						text, _ := node["text"].(string)
						id, _ := node["id"].(string)
						href, _ := node["href"].(string)
						lowHref := strings.ToLower(href)
						lowText := strings.ToLower(text)
						// Product links on Myntra contain /buy in href, or are anchor tags with product-like text
						if tag == "a" && id != "" && len(text) > 5 &&
							(strings.Contains(lowHref, "/buy") || strings.Contains(lowHref, "/product") ||
								strings.Contains(lowHref, "/dp/")) &&
							!strings.Contains(lowText, "search") && !strings.Contains(lowText, "filter") {
							fmt.Printf("🎯 DONE-STRIP: Found product link: id=%s text='%s'\n", id, text)
							actionsToProcess = []AgentActionStruct{{
								Action:      "click",
								Selector:    fmt.Sprintf("[data-comet-id='%s']", id),
								Target:      text,
								Description: fmt.Sprintf("Click on product: %s", text),
							}}
							productFound = true
							break
						}
					}
				}
				if !productFound {
					// No product link found — inject hint to click a product
					actionsToProcess = []AgentActionStruct{{
						Action:      "wait",
						Value:       "500",
						Description: "SYSTEM HINT: You are on a search results page. You MUST click on a product to view its details before you can add it to the bag. DO NOT declare completion.",
					}}
				}
			} else if isFlightGoal {
				actionsToProcess = []AgentActionStruct{{Action: "wait", Value: "500", Description: "SYSTEM HINT: Goal NOT complete. Flight results must be visible before task is done."}}
			} else {
				actionsToProcess = []AgentActionStruct{{Action: "wait", Value: "500", Description: "SYSTEM HINT: Goal NOT yet achieved. Continue with the next logical action."}}
			}
		}
	}

	if len(actionsToProcess) == 0 {
		return nil, false, usage, fmt.Errorf("AI did not provide next action")
	}

	var steps []models.TestStep

	for _, act := range actionsToProcess {
		description := act.Description
		if description == "" {
			description = fmt.Sprintf("%s %s", act.Action, act.Target)
		}

		step := models.TestStep{
			StepNumber:         len(executedSteps) + len(steps) + 1,
			Action:             act.Action,
			Target:             act.Target,
			Selector:           act.Selector,
			Value:              act.Value,
			Coordinate:         act.Coordinate,
			Description:        description,
			Reasoning:          decision.Reasoning,
			SelectorCandidates: act.SelectorCandidates,
			Metadata:           act.Metadata,
		}
		steps = append(steps, step)
	}

	return steps, false, usage, nil
}

// VerifyStepCompletion verifies if the last action was successful using before/after visual comparison
func (s *AIService) VerifyStepCompletion(ctx context.Context, stepDescription string, action string, beforeURL string, afterURL string, beforeScreenshot []byte, afterScreenshot []byte) (bool, string, error) {
	ctx = withSubmodule(ctx, subSelfHealing)
	// Same schema pinning as VerifyGoalCompletion: without an override the
	// Gemini response carries no success/reason/failure_type fields, so
	// success always parses false and every visual step verification fails.
	ctx = withGeminiResponseSchema(ctx, stepVerificationGeminiResponseSchema())
	if len(afterScreenshot) == 0 {
		return false, "could not capture screenshot for verification (visual validation is strictly required)", nil
	}

	prompt := fmt.Sprintf(`
VERIFICATION TASK: Did this action succeed?

ACTION: %s
DESCRIPTION: %s

CHECK FOR THESE SPECIFIC SIGNALS:

IF action was "Add to Bag/Cart":
  SUCCESS signals (look for ANY):
  - Toast notification: "Added to bag", "Item added"  
  - Button text changed: "ADD TO BAG" → "GO TO BAG"
  - Cart icon badge number increased
  FAILURE signals (if ANY visible = FAILED):
  - Text: "Please select a size"
  - Text: "Size not selected"  
  - No change whatsoever between screenshots
  - Error toast/notification

IF action was "Select Size":
  SUCCESS signals:
  - Size button has highlight/border/filled state
  - Previously unselected button now appears selected
  FAILURE signals:
  - No visual change on size buttons
  - Same appearance before and after

IF action was "Close Popup":
  SUCCESS signals:
  - Overlay/modal no longer visible
  - Background content now accessible
  FAILURE signals:
  - Popup still visible
  - Backdrop still present

IF action was "click" and description contains "open" and "dropdown" (e.g., "Open Trip Type dropdown"):
  SUCCESS signals:
  - Dropdown/listbox/popover/menu IS NOW visible in AFTER screenshot (it was not visible before)
  - New options/items have appeared (radio buttons, menu items, list options)
  FAILURE signals:
  - No dropdown/popover appeared — screenshots look identical
  - Dropdown was already open before and nothing changed

IF action was "click" and description contains "one-way", "round trip", "trip type", or any dropdown option selection:
  SUCCESS signals:
  - Dropdown/listbox/popover is NO LONGER visible in AFTER screenshot
  - The trigger button's label or text has changed to reflect the chosen option
  - The previously open menu has closed
  FAILURE signals:
  - Dropdown is still visible (listbox still open)
  - Trigger button label is unchanged
  - No visual change between screenshots

IF action was "click" and description contains autocomplete suggestion (e.g., "Select Toronto", "Select Vancouver"):
  SUCCESS signals:
  - Input field now shows the selected city name (e.g., "Toronto" or "Toronto YYZ")
  - Autocomplete dropdown has disappeared
  FAILURE signals:
  - Dropdown still showing suggestions
  - Field is empty or shows wrong value

IF action was "type" on a flight booking site (airline, travel):
  SUCCESS signals:
  - Text now appears in the target input field
  - Autocomplete dropdown may have appeared
  FAILURE signals:
  - Field is still empty
  - Text went into wrong field
  CRITICAL: A successful type action is NEVER task completion. The field being filled is step success, NOT goal completion. Do NOT confuse these.

IF action was "click" and description contains "Search" or "Find Flights" on a flight booking site:
  SUCCESS signals:
  - URL changed to contain /availability/ or /results/
  - Flight cards/rows are now visible with times and prices
  - The search form is no longer the primary content
  FAILURE signals:
  - Still on the same search form page
  - Error message appeared (e.g., "Please fill in all fields")
  - Loading spinner appeared but no results loaded

RULE: If NOTHING changed between screenshots = FAILURE
RULE: Never assume success without visual evidence
RULE: Step verification checks if the ACTION succeeded, NOT if the overall GOAL is complete. These are different things.

IMAGE 1: BEFORE
IMAGE 2: AFTER

**RESPONSE FORMAT (JSON only)**:
{
  "success": boolean,
  "reason": "what specifically changed or didn't change between the screenshots",
  "failure_type": "element_not_found|wrong_value|no_change|no_navigation|other"
}
`, action, stepDescription)

	// Build message content with both screenshots
	content := []map[string]interface{}{
		{"type": "text", "text": prompt},
	}

	// Add BEFORE screenshot if available
	if len(beforeScreenshot) > 0 {
		b64Before := base64.StdEncoding.EncodeToString(beforeScreenshot)
		content = append(content, map[string]interface{}{
			"type": "text", "text": "**BEFORE screenshot:**",
		})
		content = append(content, map[string]interface{}{
			"type": "image_url", "image_url": map[string]string{
				"url": fmt.Sprintf("data:image/png;base64,%s", b64Before),
			},
		})
	}

	// Add AFTER screenshot
	b64After := base64.StdEncoding.EncodeToString(afterScreenshot)
	content = append(content, map[string]interface{}{
		"type": "text", "text": "**AFTER screenshot:**",
	})
	content = append(content, map[string]interface{}{
		"type": "image_url", "image_url": map[string]string{
			"url": fmt.Sprintf("data:image/png;base64,%s", b64After),
		},
	})

	messages := []map[string]interface{}{
		{"role": "system", "content": "You are a strict QA automation expert. Never assume success — require visual proof."},
		{"role": "user", "content": content},
	}

	response, err := s.callAI(ctx, messages, 0.0)
	if err != nil {
		// API error (rate limit, network, etc.) — return error so caller can decide
		// whether to fail the step or treat as unverified pass
		return false, "", fmt.Errorf("AI validation skipped (API error): %v", err)
	}

	// Parse response
	jsonStr := extractJSON(response)
	var result struct {
		Success     bool   `json:"success"`
		Reason      string `json:"reason"`
		FailureType string `json:"failure_type"`
	}

	if err := json.Unmarshal([]byte(jsonStr), &result); err != nil {
		return false, "AI validation skipped (parse error), marking as unverified", nil
	}

	return result.Success, result.Reason, nil
}

// truncateHTML truncates HTML to a maximum length while trying to keep it valid
func truncateHTML(html string, maxLen int) string {
	if len(html) <= maxLen {
		return html
	}
	return html[:maxLen] + "\n... [truncated]"
}

// extractJSONArray extracts JSON from text, preferring arrays over objects
func extractJSONArray(text string) string {
	return extractJSONWithPreference(text, true)
}

func extractJSON(text string) string {
	return extractJSONWithPreference(text, false)
}

func extractJSONWithPreference(text string, preferArray bool) string {
	// First, try to extract from markdown code blocks
	text = strings.TrimSpace(text)

	// 1. Attempt to find the largest valid JSON block
	var bestJSON string
	var maxScore int

	for i, c := range text {
		// Only start looking if it matches our preference
		if (preferArray && c == '[') || (!preferArray && c == '{') {
			balance := 0
			isOpen := false
			for j := i; j < len(text); j++ {
				if text[j] == '{' || text[j] == '[' {
					balance++
					isOpen = true
				} else if text[j] == '}' || text[j] == ']' {
					balance--
				}

				if isOpen && balance == 0 {
					// Potential complete JSON
					candidate := text[i : j+1]
					if isValidJSON(candidate) {
						if len(candidate) > maxScore {
							maxScore = len(candidate)
							bestJSON = candidate
						}
					}
					break // Found the closing matching the start
				}
			}
		}
	}

	if bestJSON != "" {
		return bestJSON
	}

	// 2. Fallback: Find the first appropriate start char and try to repair
	start := strings.Index(text, "{")
	if preferArray {
		start = strings.Index(text, "[")
	}

	if start == -1 {
		return text // No JSON start found
	}

	// Try to parse/repair from the start
	jsonStr := text[start:]
	repaired := repairTruncatedJSON(jsonStr)
	if isValidJSON(repaired) {
		return repaired
	}

	return jsonStr
}

// isValidJSON checks if a string is valid JSON
func isValidJSON(s string) bool {
	var js json.RawMessage
	return json.Unmarshal([]byte(s), &js) == nil
}

// repairTruncatedJSON attempts to close open JSON structures iteratively
func repairTruncatedJSON(s string) string {
	// Try repairing the full string first
	repaired := repairJSONStructure(s)
	if isValidJSON(repaired) {
		return repaired
	}

	// If that failed, try iteratively removing characters from the end
	// until we find a repairable prefix.
	original := s
	// Limit lookback to reasonable amount (e.g. 50 chars or full length) to avoid perf issues on huge strings
	// mostly the corruption is at the very end.
	limit := len(original)
	if limit > 200 { // Check last 200 chars should be enough for any partial token
		limit = 200
	}

	for i := 0; i < limit; i++ {
		s = original[:len(original)-1-i]
		s = strings.TrimSpace(s)

		repaired = repairJSONStructure(s)
		if isValidJSON(repaired) {
			return repaired
		}
	}

	return "{}" // Fallback
}

// repairJSONStructure adds missing closing braces/quotes
func repairJSONStructure(s string) string {
	var stack []rune
	var inString bool
	var escaped bool

	for _, c := range s {
		if escaped {
			escaped = false
			continue
		}

		if c == '\\' {
			escaped = true
			continue
		}

		if c == '"' {
			inString = !inString
			continue
		}

		if !inString {
			if c == '{' {
				stack = append(stack, '}')
			} else if c == '[' {
				stack = append(stack, ']')
			} else if c == '}' || c == ']' {
				if len(stack) > 0 {
					expected := stack[len(stack)-1]
					if c == expected {
						stack = stack[:len(stack)-1]
					}
				}
			}
		}
	}

	// Remove trailing comma if present (common in truncated lists/objects)
	s = strings.TrimSpace(s)
	if !inString && strings.HasSuffix(s, ",") {
		s = s[:len(s)-1]
	}

	// Close string if open
	if inString {
		s += "\""
	}

	// Close remaining structures in reverse order
	for i := len(stack) - 1; i >= 0; i-- {
		s += string(stack[i])
	}

	return s
}

// NormalizeText normalizes text for flexible matching
// Fixes: whitespace issues, case differences, special chars, zero-width chars
func NormalizeText(text string) string {
	if text == "" {
		return ""
	}

	// Remove zero-width characters
	text = strings.ReplaceAll(text, "\u200b", "")
	text = strings.ReplaceAll(text, "\ufeff", "")
	text = strings.ReplaceAll(text, "\u00a0", " ") // non-breaking space

	// Lowercase
	text = strings.ToLower(text)

	// Collapse multiple whitespace into single space
	spaceRegex := regexp.MustCompile(`\s+`)
	text = spaceRegex.ReplaceAllString(text, " ")

	// Trim
	text = strings.TrimSpace(text)

	return text
}

// MatchesButtonIntent checks if element text matches a button intent
// Solves: "ADD TO BAG button" not matching "ADD TO BAG"
func MatchesButtonIntent(elementText string, intent string) bool {
	normElement := NormalizeText(elementText)
	normIntent := NormalizeText(intent)

	// Strategy 1: Exact match
	if normElement == normIntent {
		return true
	}

	// Strategy 2: Contains match (handles extra words)
	if strings.Contains(normElement, normIntent) {
		return true
	}
	if strings.Contains(normIntent, normElement) {
		return true
	}

	// Strategy 3: Synonym matching for e-commerce CTAs
	addToCartSynonyms := []string{
		"add to bag", "add to cart", "add to basket",
		"add item", "buy now", "purchase",
	}
	for _, synonym := range addToCartSynonyms {
		if strings.Contains(normElement, synonym) {
			return true
		}
	}

	return false
}

// GenerateCoordinates asks AI specifically for coordinates
func (s *AIService) GenerateCoordinates(ctx context.Context,
	target string,
	description string,
	screenshot []byte) ([]int, error) {

	ctx = withSubmodule(ctx, subAutonomousTesting)
	prompt := fmt.Sprintf(`
Look at this screenshot carefully.

I need to click: "%s"
Description: "%s"

Task: Find this element in the screenshot and return its CENTER coordinates.

Rules:
- Return ONLY a JSON object: {"x": number, "y": number, "confidence": 0.0-1.0}
- x = pixels from left edge
- y = pixels from top edge  
- confidence = how certain you are (0.0 = not sure, 1.0 = certain)
- If element not visible, return {"x": 0, "y": 0, "confidence": 0.0}

DO NOT return anything except the JSON object.
`, target, description)

	b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)

	messages := []map[string]interface{}{
		{
			"role":    "system",
			"content": "You are a precise UI element locator. Return only JSON coordinates.",
		},
		{
			"role": "user",
			"content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			},
		},
	}

	response, err := s.callAI(ctx, messages, 0.0)
	if err != nil {
		return nil, err
	}

	var result struct {
		X          int     `json:"x"`
		Y          int     `json:"y"`
		Confidence float64 `json:"confidence"`
	}

	jsonStr := extractJSON(response)
	if err := json.Unmarshal([]byte(jsonStr), &result); err != nil {
		return nil, err
	}

	// Only use if confident
	if result.Confidence < 0.5 {
		return nil, fmt.Errorf("low confidence coordinate: %.2f", result.Confidence)
	}

	return []int{result.X, result.Y}, nil
}
