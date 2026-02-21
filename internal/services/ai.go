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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/plate-platform/assure-api/internal/config"
	"github.com/plate-platform/assure-api/internal/models"
)

// AIService handles AI-powered test generation and analysis
type AIService struct {
	config     *config.Config
	httpClient *http.Client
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

// GenerateTestSteps generates test steps from a natural language prompt
func (s *AIService) GenerateTestSteps(ctx context.Context, prompt string, baseURL string, screenshot []byte) ([]models.TestStep, error) {
	systemPrompt := `You are an expert test automation engineer. Generate test steps from the user's description. Return a JSON array of test steps. SELECTOR RULES:
Generate multiple selector candidates.
Priority: [data-testid] > ARIA role > Label text > Exact text > Stable CSS. JSON STRUCTURE: { type, description, selector, selector_candidates: [{type, value, confidence}], value, url }.`

	userPrompt := fmt.Sprintf("Base URL: %s\n\nTest Description: %s", baseURL, prompt)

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
	var stepDescriptions []string
	for _, step := range steps {
		stepDescriptions = append(stepDescriptions, step.Description)
	}

	prompt := fmt.Sprintf("Generate a concise test title (max 60 chars) for a test with these steps:\n%s",
		strings.Join(stepDescriptions, "\n"))

	messages := []map[string]interface{}{
		{"role": "system", "content": "You are a test automation expert. Generate concise, descriptive test titles."},
		{"role": "user", "content": prompt},
	}

	response, err := s.callAI(ctx, messages, 0.7)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(response), nil
}

// GenerateTestSummary generates a natural language summary of a test run
func (s *AIService) GenerateTestSummary(ctx context.Context, stepsLog string, status string, screenshot []byte) (string, error) {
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
	prompt := fmt.Sprintf("Visit the URL, extract page purpose, and suggest 5 critical test scenarios (e.g., \"Verify Login Flow\", \"Test Checkout\").\n\nURL: %s", url)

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
			{"role": "system", "content": "You are a QA expert. Analyze web applications and suggest important test scenarios. Return a JSON array of strings."},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are a QA expert. Analyze web applications and suggest important test scenarios. Return a JSON array of strings."},
			{"role": "user", "content": prompt},
		}
	}

	response, err := s.callAI(ctx, messages, 0.5)
	if err != nil {
		return nil, err
	}

	// Parse JSON array
	var scenarios []string
	if err := json.Unmarshal([]byte(extractJSON(response)), &scenarios); err != nil {
		// If parsing fails, split by newlines
		scenarios = strings.Split(response, "\n")
	}

	return scenarios, nil
}

// Chat handles general AI chat for test assistance
func (s *AIService) Chat(ctx context.Context, message string, context string) (string, error) {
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
func (s *AIService) callAI(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, error) {
	provider := s.config.AI.Provider
	if provider == "" {
		provider = "openai"
	}

	var resp string
	var err error

	switch provider {
	case "gemini":
		resp, err = s.callGemini(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ Gemini failed: %v. Falling back to OpenAI...\n", err)
			resp, err = s.callOpenAI(ctx, messages, temperature)
			if err != nil {
				fmt.Printf("⚠️ OpenAI fallback failed: %v. Falling back to Anthropic...\n", err)
				resp, err = s.callAnthropic(ctx, messages, temperature)
			}
		}
	case "anthropic":
		resp, err = s.callAnthropic(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ Anthropic failed: %v. Falling back to OpenAI...\n", err)
			resp, err = s.callOpenAI(ctx, messages, temperature)
		}
	default:
		// "openai"
		resp, err = s.callOpenAI(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ OpenAI failed: %v. Falling back to Anthropic...\n", err)
			resp, err = s.callAnthropic(ctx, messages, temperature)
		}
	}

	return resp, err
}

// callAIWithUsage routes to the configured AI provider and returns token usage
func (s *AIService) callAIWithUsage(ctx context.Context, messages []map[string]interface{}, temperature float32) (string, *models.TokenUsage, error) {
	provider := s.config.AI.Provider
	if provider == "" {
		provider = "openai"
	}

	var resp string
	var usage *models.TokenUsage
	var err error

	switch provider {
	case "gemini":
		resp, usage, err = s.callGeminiWithUsage(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ Gemini failed: %v. Falling back to OpenAI...\n", err)
			resp, usage, err = s.callOpenAIWithUsage(ctx, messages, temperature)
			if err != nil {
				fmt.Printf("⚠️ OpenAI fallback failed: %v. Falling back to Anthropic...\n", err)
				resp, err = s.callAnthropic(ctx, messages, temperature)
				usage = nil // Anthropic usage not implemented yet
			}
		}
	case "anthropic":
		resp, err = s.callAnthropic(ctx, messages, temperature)
		usage = nil // Anthropic usage tracking not implemented
		if err != nil {
			fmt.Printf("⚠️ Anthropic failed: %v. Falling back to OpenAI...\n", err)
			resp, usage, err = s.callOpenAIWithUsage(ctx, messages, temperature)
		}
	default:
		resp, usage, err = s.callOpenAIWithUsage(ctx, messages, temperature)
		if err != nil {
			fmt.Printf("⚠️ OpenAI failed: %v. Falling back to Anthropic...\n", err)
			resp, err = s.callAnthropic(ctx, messages, temperature)
			usage = nil
		}
	}

	return resp, usage, err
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

	maxRetries := 3
	backoff := 2 * time.Second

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
	reqCtx, reqCancel := context.WithTimeout(ctx, 25*time.Second)
	defer reqCancel()
	req, err := http.NewRequestWithContext(reqCtx, "POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return "", err
	}

	req.Header.Set("Content-Type", "application/json")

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
		return "", fmt.Errorf("Gemini API error: %s", string(body))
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
			"responseSchema": map[string]interface{}{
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
			},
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

	maxRetries := 3
	backoff := 2 * time.Second

	for i := 0; i <= maxRetries; i++ {
		// Create new request for each attempt (body is consumed)
		reqCtx, reqCancel := context.WithTimeout(ctx, 25*time.Second)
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
		model = "claude-3-5-sonnet-20241022"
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

	reqCtx, reqCancel := context.WithTimeout(ctx, 25*time.Second)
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

// DecideNextActionWithCometTree uses the Comet architecture for smarter element selection
func (s *AIService) DecideNextActionWithCometTree(ctx context.Context, goal string, screenshot []byte, executedSteps []models.TestStep, cometTreeJSON string, openTabsJSON string) ([]models.TestStep, bool, *models.TokenUsage, error) {
	// Clean Comet tree to remove technical selectors (LLM doesn't need them) and reduce token usage
	var treeNodes []map[string]interface{}
	if err := json.Unmarshal([]byte(cometTreeJSON), &treeNodes); err == nil {
		for _, node := range treeNodes {
			delete(node, "selector") // Remove the robust selector from AI context
			delete(node, "rect")     // Remove coordinates from AI context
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

				isSizeSelector := strings.Contains(lowText, "select size") || (tag == "button" && len(text) <= 3) // "XL", "M", "42" etc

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
				} else if isSizeSelector || isForm {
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

		if cleanBytes, err := json.Marshal(treeNodes); err == nil {
			cometTreeJSON = string(cleanBytes)
		}
	}

	// Truncate Comet tree to avoid token limits
	if len(cometTreeJSON) > 15000 {
		cometTreeJSON = cometTreeJSON[:15000] + "...(truncated)"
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

**VISIBLE INTERACTABLE ELEMENTS (Comet Tree):**
%s
// Each element has: id, tag, role, text, label, placeholder, type
// For INPUT elements: use "placeholder" and "type" to identify purpose
// Example: {"id":"0","tag":"input","placeholder":"Search for products","type":"search"} = search bar

**OPEN TABS:**
%s

**KNOWLEDGE BASE (Common Web Patterns):**
%s

**INSTRUCTIONS:**
1. **Analyze**: Identify the current page type (Product, List, Login) and apply relevant patterns from the Knowledge Base.
2. **Select**: Use the **Comet ID** for reliable interaction. 
   - **CRITICAL**: If the target element found visually does NOT have a Comet ID in the tree (e.g. truncated), you **MUST** generate a robust CSS or XPath selector (e.g. 'button.add-to-bag', '//div[text()='ADD TO BAG']').
   - **NEVER** return an empty string "" for selector if the action is click, type, or select.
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
      "value": "text to type or URL",
      "description": "Short log summary",
      "selector_candidates": [
         { "type": "testid", "value": "[data-testid='...']", "confidence": 0.95 },
         { "type": "css", "value": ".btn-primary", "confidence": 0.6 }
      ]
    }
  ]
}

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

**CRITICAL BEHAVIOR RULES:**
1. **Search submission**: After typing in a search box, you MUST use a separate "press_key" action with value "Enter" to submit. The "type" action only enters text — it does NOT submit forms. IMPORTANT: provide the SAME selector you used for the "type" action in the "press_key" step, so the system can re-focus the element.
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

If the Comet Tree is empty, scroll.`, time.Now().Format("2006-01-02"), goal, stepsHistory.String(), cometTreeJSON, openTabsJSON, kbContent)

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

	if decision.Completed {
		return nil, true, usage, nil
	}

	var actionsToProcess []AgentActionStruct
	if len(decision.NextActions) > 0 {
		actionsToProcess = decision.NextActions
	} else if decision.NextAction != nil {
		actionsToProcess = append(actionsToProcess, *decision.NextAction)
	}

	// Handle "done" action in list
	for _, act := range actionsToProcess {
		if act.Action == "done" {
			return nil, true, usage, nil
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
		}
		steps = append(steps, step)
	}

	return steps, false, usage, nil
}

// VerifyStepCompletion verifies if the last action was successful using before/after visual comparison
func (s *AIService) VerifyStepCompletion(ctx context.Context, stepDescription string, action string, beforeURL string, afterURL string, beforeScreenshot []byte, afterScreenshot []byte) (bool, string, error) {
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

RULE: If NOTHING changed between screenshots = FAILURE
RULE: Never assume success without visual evidence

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
		return false, fmt.Sprintf("AI validation skipped (API error), marking as unverified: %v", err), nil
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
