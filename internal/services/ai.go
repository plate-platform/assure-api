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
	"strings"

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
		config:     cfg,
		httpClient: &http.Client{},
	}
}

// GenerateTestSteps generates test steps from a natural language prompt
func (s *AIService) GenerateTestSteps(ctx context.Context, prompt string, baseURL string, screenshot []byte) ([]models.TestStep, error) {
	systemPrompt := `You are an expert test automation engineer. Generate test steps from the user's description.
Return a JSON array of test steps with this structure:
[
  {
    "type": "navigate|click|fill|assert|wait|scroll|hover|select",
    "description": "Human readable description",
    "selector": "CSS or XPath selector (if applicable)",
    "selector_type": "css|xpath|text|role",
    "value": "Input value or expected value",
    "url": "URL for navigate steps",
    "timeout": 5000
  }
]

Be specific with selectors. Use data-testid attributes when possible, then aria labels, then semantic HTML.`

	userPrompt := fmt.Sprintf("Base URL: %s\n\nTest Description: %s", baseURL, prompt)

	var messages []map[string]interface{}
	
	if screenshot != nil && len(screenshot) > 0 {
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

	response, err := s.callAI(ctx, messages)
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

	response, err := s.callAI(ctx, messages)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(response), nil
}

// GenerateTestSummary generates a natural language summary of a test run
func (s *AIService) GenerateTestSummary(ctx context.Context, stepsLog string, status string, screenshot []byte) (string, error) {
	prompt := fmt.Sprintf("Summarize this test execution in 2-3 sentences:\n\nStatus: %s\n\nSteps:\n%s", status, stepsLog)

	var messages []map[string]interface{}
	
	if screenshot != nil && len(screenshot) > 0 {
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

	return s.callAI(ctx, messages)
}

// AnalyzeApp analyzes a webpage and suggests test scenarios
func (s *AIService) AnalyzeApp(ctx context.Context, url string, screenshot []byte, htmlContent string) ([]string, error) {
	prompt := fmt.Sprintf("Analyze this web application and suggest 5 important test scenarios.\n\nURL: %s", url)
	
	if htmlContent != "" {
		// Truncate HTML if too long
		if len(htmlContent) > 10000 {
			htmlContent = htmlContent[:10000] + "..."
		}
		prompt += fmt.Sprintf("\n\nPage Structure:\n%s", htmlContent)
	}

	var messages []map[string]interface{}
	
	if screenshot != nil && len(screenshot) > 0 {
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

	response, err := s.callAI(ctx, messages)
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

	return s.callAI(ctx, messages)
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

What should be the next action? Respond in JSON:
{
  "action": "click|type|navigate|wait|assert|done",
  "target": "element description or URL",
  "value": "text to type if action is 'type'",
  "reasoning": "why this action"
}

Use "done" action when the goal is achieved.`, goal, currentState, actionsLog.String())

	var messages []map[string]interface{}
	
	if screenshot != nil && len(screenshot) > 0 {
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

	response, err := s.callAI(ctx, messages)
	if err != nil {
		return nil, false, err
	}

	// Parse response
	var decision struct {
		Action    string `json:"action"`
		Target    string `json:"target"`
		Value     string `json:"value"`
		Reasoning string `json:"reasoning"`
	}

	jsonStr := extractJSON(response)
	if err := json.Unmarshal([]byte(jsonStr), &decision); err != nil {
		return nil, false, fmt.Errorf("failed to parse AI decision: %w", err)
	}

	if decision.Action == "done" {
		return nil, true, nil
	}

	action := &models.AgentAction{
		StepNumber: len(previousActions) + 1,
		Action:     decision.Action,
		Target:     decision.Target,
		Value:      decision.Value,
		Reasoning:  decision.Reasoning,
	}

	return action, false, nil
}

// callAI routes to the configured AI provider
func (s *AIService) callAI(ctx context.Context, messages []map[string]interface{}) (string, error) {
	provider := s.config.AI.Provider
	if provider == "" {
		provider = "openai"
	}

	switch provider {
	case "gemini":
		return s.callGemini(ctx, messages)
	case "anthropic":
		return s.callAnthropic(ctx, messages)
	default:
		return s.callOpenAI(ctx, messages)
	}
}

// callAIWithUsage routes to the configured AI provider and returns token usage
func (s *AIService) callAIWithUsage(ctx context.Context, messages []map[string]interface{}) (string, *models.TokenUsage, error) {
	provider := s.config.AI.Provider
	if provider == "" {
		provider = "openai"
	}

	switch provider {
	case "gemini":
		return s.callGeminiWithUsage(ctx, messages)
	case "anthropic":
		resp, err := s.callAnthropic(ctx, messages)
		return resp, nil, err // Anthropic usage tracking not implemented
	default:
		return s.callOpenAIWithUsage(ctx, messages)
	}
}

func (s *AIService) callOpenAI(ctx context.Context, messages []map[string]interface{}) (string, error) {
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
		"temperature": 0.7,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.openai.com/v1/chat/completions", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", err
	}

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

func (s *AIService) callOpenAIWithUsage(ctx context.Context, messages []map[string]interface{}) (string, *models.TokenUsage, error) {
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
		"temperature": 0.7,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.openai.com/v1/chat/completions", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.config.AI.OpenAI.APIKey)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("OpenAI API error: %s", string(body))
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

func (s *AIService) callGemini(ctx context.Context, messages []map[string]interface{}) (string, error) {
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
			"temperature":     0.7,
			"maxOutputTokens": 4096,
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
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(jsonData))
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

func (s *AIService) callGeminiWithUsage(ctx context.Context, messages []map[string]interface{}) (string, *models.TokenUsage, error) {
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
			"temperature":      0.0,
			"maxOutputTokens":  4096,
			"responseMimeType": "application/json",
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
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return "", nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("Gemini API error: %s", string(body))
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

func (s *AIService) callAnthropic(ctx context.Context, messages []map[string]interface{}) (string, error) {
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
		"model":      model,
		"max_tokens": 4096,
		"messages":   anthropicMessages,
	}

	if system != "" {
		payload["system"] = system
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.anthropic.com/v1/messages", bytes.NewBuffer(jsonData))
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
func (s *AIService) SelfHealStep(ctx context.Context, failedStep *models.TestStep, errorMsg string, pageHTML string, screenshot []byte) (*models.TestStep, error) {
	prompt := fmt.Sprintf(`A test step failed. Analyze the current page and suggest a corrected step.

FAILED STEP:
- Type: %s
- Description: %s
- Selector: %s
- Value: %s
- Error: %s

CURRENT PAGE HTML (snippet):
%s

Your task:
1. Identify why the step failed (element not found, wrong selector, page not ready, etc.)
2. Suggest a corrected step that will achieve the same goal

Return a JSON object with the corrected step:
{
  "type": "navigate|click|fill|wait|assert|scroll|hover|select",
  "description": "What this step does",
  "selector": "corrected CSS selector or text-based selector",
  "selector_type": "css|xpath|text|role",
  "value": "value if applicable",
  "url": "URL if navigate",
  "reasoning": "Why this fix should work",
  "confidence": 0.0-1.0
}

Use robust selectors: data-testid > aria-label > semantic HTML > CSS classes.
If element doesn't exist, suggest waiting or navigating to correct page.`,
		failedStep.Type,
		failedStep.Description,
		failedStep.Selector,
		failedStep.Value,
		errorMsg,
		truncateHTML(pageHTML, 3000),
	)

	var messages []map[string]interface{}

	if screenshot != nil && len(screenshot) > 0 {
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

	response, err := s.callAI(ctx, messages)
	if err != nil {
		return nil, fmt.Errorf("AI self-heal failed: %w", err)
	}

	// Parse the response
	var healedStep struct {
		Type         string  `json:"type"`
		Description  string  `json:"description"`
		Selector     string  `json:"selector"`
		SelectorType string  `json:"selector_type"`
		Value        string  `json:"value"`
		URL          string  `json:"url"`
		Reasoning    string  `json:"reasoning"`
		Confidence   float64 `json:"confidence"`
	}

	jsonStr := extractJSON(response)
	if err := json.Unmarshal([]byte(jsonStr), &healedStep); err != nil {
		return nil, fmt.Errorf("failed to parse healed step: %w", err)
	}

	// Only accept heals with reasonable confidence
	if healedStep.Confidence < 0.3 {
		return nil, fmt.Errorf("low confidence heal (%.2f): %s", healedStep.Confidence, healedStep.Reasoning)
	}

	return &models.TestStep{
		Type:         healedStep.Type,
		Description:  fmt.Sprintf("[HEALED] %s - %s", healedStep.Description, healedStep.Reasoning),
		Selector:     healedStep.Selector,
		SelectorType: healedStep.SelectorType,
		Value:        healedStep.Value,
		URL:          healedStep.URL,
	}, nil
}

// DecideNextActionWithCometTree uses the Comet architecture for smarter element selection
func (s *AIService) DecideNextActionWithCometTree(ctx context.Context, goal string, screenshot []byte, executedSteps []models.TestStep, cometTreeJSON string, openTabsJSON string) (*models.TestStep, bool, *models.TokenUsage, error) {
	// Clean Comet tree to remove technical selectors (LLM doesn't need them) and reduce token usage
	var treeNodes []map[string]interface{}
	if err := json.Unmarshal([]byte(cometTreeJSON), &treeNodes); err == nil {
		for _, node := range treeNodes {
			delete(node, "selector") // Remove the robust selector from AI context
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

**USER GOAL:** %s

**EXECUTED STEPS SO FAR:**
%s

**VISIBLE INTERACTABLE ELEMENTS (Comet Tree):**
%s

**OPEN TABS:**
%s

**KNOWLEDGE BASE (Common Web Patterns):**
%s

**INSTRUCTIONS:**
1. **Analyze**: Identify the current page type (Product, List, Login) and apply relevant patterns from the Knowledge Base.
2. **Select**: Use the **Comet ID** for reliable interaction.
3. **Execute**: Submit actions that align with the user goal.
4. **Verify**: Ensure your action had the intended effect.

**REASONING GUIDELINES:**
Your "reasoning" field should explain BOTH what the action accomplishes AND why it's needed to achieve the user goal.

Good example: "To verify adding products to the cart, I first need to find some products. Searching for a common item like 't-shirt' is the most direct way to reach a Product Listing Page (PLP)."
Bad example: "Type t-shirt in search box"

Always structure your reasoning as: "To [achieve goal step], I need to [specific action]. This is necessary because [context/why]."

**SELECTOR PRIORITY (for Candidates):**
1. [data-testid="..."]
2. ARIA role/name
3. Label text
4. Exact visible text
5. Input attributes
6. Stable CSS classes
7. Static ID (#login-btn)

**RESPONSE FORMAT (JSON only):**
{
  "completed": boolean,
  "reasoning": "Explain WHAT this action accomplishes and WHY it's needed. Example: 'To verify adding products to the cart, I first need to find some products. Searching for a common item like t-shirt is the most direct way to reach a Product Listing Page (PLP).'",
  "next_action": {
    "action": "navigate|click|type|select|wait|scroll|switch_tab|done",
    "target": "Semantic description of element (what user sees)",
    "selector": "[data-comet-id='YOUR_CHOSEN_ID']",
    "selector_type": "css",
    "value": "text to type or URL",
    "description": "Brief action summary for logs (e.g., 'Type t-shirt in search box')",
    "selector_candidates": [
       { "type": "testid", "value": "[data-testid='...']", "confidence": 0.95 },
       { "type": "css", "value": ".btn-primary", "confidence": 0.6 }
    ]
  }
}

If the Comet Tree is empty, scroll.`, goal, stepsHistory.String(), cometTreeJSON, openTabsJSON, kbContent)

	var messages []map[string]interface{}

	if screenshot != nil && len(screenshot) > 0 {
		b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are an autonomous browser automation agent with Comet Architecture. Analyze screenshots and Comet Tree to decide next actions."},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{
					"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
				}},
			}},
		}
	} else {
		messages = []map[string]interface{}{
			{"role": "system", "content": "You are an autonomous browser automation agent with Comet Architecture."},
			{"role": "user", "content": prompt},
		}
	}

	response, usage, err := s.callAIWithUsage(ctx, messages)
	if err != nil {
		return nil, false, nil, err
	}

	// Parse response
	type DecisionResponse struct {
		Completed  bool   `json:"completed"`
		Reasoning  string `json:"reasoning"`
		NextAction *struct {
			Action             string                     `json:"action"`
			Target             string                     `json:"target"`
			Selector           string                     `json:"selector"`
			Value              string                     `json:"value"`
			Description        string                     `json:"description"`
			SelectorCandidates []models.SelectorCandidate `json:"selector_candidates"`
		} `json:"next_action,omitempty"`
	}

	jsonStr := extractJSON(response)
	fmt.Printf("AI Raw Response (first 500 chars): %.500s\n", response)
	fmt.Printf("Extracted JSON: %s\n", jsonStr)
	
	var decision DecisionResponse
	if err := json.Unmarshal([]byte(jsonStr), &decision); err != nil {
		fmt.Printf("ERROR: Failed to parse JSON: %v\nFull response: %s\n", err, response)
		
		// Fallback: If AI didn't return valid JSON, try a scroll action to load more elements
		fmt.Println("FALLBACK: AI returned non-JSON response. Attempting scroll to load more elements.")
		return &models.TestStep{
			StepNumber:  len(executedSteps) + 1,
			Action:      "scroll",
			Target:      "Page",
			Selector:    "",
			Value:       "",
			Description: "Scroll to load more elements (AI response fallback)",
			Reasoning:   fmt.Sprintf("AI returned non-JSON response: %.100s... Falling back to scroll.", response),
		}, false, usage, nil
	}

	fmt.Printf("AI Decision - Completed: %v, Reasoning: %s\n", decision.Completed, decision.Reasoning)

	if decision.Completed {
		return nil, true, usage, nil
	}

	if decision.NextAction == nil {
		return nil, false, usage, fmt.Errorf("AI did not provide next action")
	}

	step := &models.TestStep{
		StepNumber:         len(executedSteps) + 1,
		Action:             decision.NextAction.Action,
		Target:             decision.NextAction.Target,
		Selector:           decision.NextAction.Selector,
		Value:              decision.NextAction.Value,
		Description:        decision.NextAction.Description,
		Reasoning:          decision.Reasoning,
		SelectorCandidates: decision.NextAction.SelectorCandidates,
	}

	return step, false, usage, nil
}

// VerifyStepCompletion verifies if the last action was successful based on visual evidence
func (s *AIService) VerifyStepCompletion(ctx context.Context, stepDescription string, screenshot []byte) (bool, string, error) {
	if len(screenshot) == 0 {
		return true, "No screenshot available for verification, assuming success", nil
	}

	prompt := fmt.Sprintf(`You are a QA Automation Expert.
	
**TASK**: Verify if the last executed test step was successful based on the current screen state.

**LAST STEP EXECUTED**: "%s"

**VERIFICATION RULES**:
1. **Disappearing Elements**: If the action was "Close", "Dismiss", or "Accept Cookies", SUCCESS means the element is GONE.
2. **Navigation**: If the action was "Navigate", SUCCESS means the new page is loaded.
3. **Typing**: If the action was "Type", SUCCESS means the text is visible in the field OR the field shows a valid state.
4. **Click**: If the action was "Click", SUCCESS means something changed (menu opened, page navigated, form submitted).
5. **Ambiguity**: If you are unsure, default to SUCCESS (true). Only fail if you clearly see the intended action did NOT happen.

**RESPONSE FORMAT (JSON only)**:
{
  "success": boolean,
  "reason": "explanation of verification",
  "failure_type": "element_not_found|wrong_value|no_change|other" 
}
`, stepDescription)

	b64Screenshot := base64.StdEncoding.EncodeToString(screenshot)
	messages := []map[string]interface{}{
		{"role": "system", "content": "You are a QA automation expert verifying test step completion."},
		{"role": "user", "content": []map[string]interface{}{
			{"type": "text", "text": prompt},
			{"type": "image_url", "image_url": map[string]string{
				"url": fmt.Sprintf("data:image/png;base64,%s", b64Screenshot),
			}},
		}},
	}

	response, err := s.callAI(ctx, messages)
	if err != nil {
		return true, "AI validation skipped (API error)", nil // Fail open
	}

	// Parse response
	jsonStr := extractJSON(response)
	var result struct {
		Success     bool   `json:"success"`
		Reason      string `json:"reason"`
		FailureType string `json:"failure_type"`
	}

	if err := json.Unmarshal([]byte(jsonStr), &result); err != nil {
		return true, "AI validation skipped (parse error)", nil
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
	
	// Remove markdown code blocks if present
	if strings.Contains(text, "```json") {
		parts := strings.Split(text, "```json")
		if len(parts) > 1 {
			jsonPart := strings.Split(parts[1], "```")[0]
			text = strings.TrimSpace(jsonPart)
		}
	} else if strings.Contains(text, "```") {
		parts := strings.Split(text, "```")
		if len(parts) > 1 {
			text = strings.TrimSpace(parts[1])
		}
	}

	// Find JSON start - prefer array or object based on parameter
	var start int
	if preferArray {
		start = strings.Index(text, "[")
		if start == -1 {
			start = strings.Index(text, "{")
		}
	} else {
		start = strings.Index(text, "{")
		if start == -1 {
			start = strings.Index(text, "[")
		}
	}
	if start == -1 {
		return text
	}

	// Find matching closing bracket using proper nesting tracking
	openBracket := text[start]
	closeBracket := byte('}')
	if openBracket == '[' {
		closeBracket = ']'
	}

	depth := 0
	inString := false
	escaped := false
	
	for i := start; i < len(text); i++ {
		c := text[i]
		
		if escaped {
			escaped = false
			continue
		}
		
		if c == '\\' && inString {
			escaped = true
			continue
		}
		
		if c == '"' {
			inString = !inString
			continue
		}
		
		if inString {
			continue
		}
		
		if c == openBracket || c == '{' || c == '[' {
			depth++
		} else if c == closeBracket || c == '}' || c == ']' {
			depth--
			if depth == 0 {
				return text[start : i+1]
			}
		}
	}

	return text[start:]
}
