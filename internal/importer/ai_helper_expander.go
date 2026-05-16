// DEPRECATED — Plan 03 Phase 2f.
//
// AI-assisted importer pass that depends on services.AIService. In the
// enterprise overlay this should be reimplemented against drivers.AIProvider.
// Kept here for one release.
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ─── Stage 4d: AI Helper Expansion ─────────────────────────────
//
// Goal: Use AI to expand unresolved helper calls that the
// deterministic helper resolver (Stage 4c) could not inline.
//
// The AI analyses the helper's source code, the test context,
// and the page-object structure, then outputs structured steps
// in a format that can be converted to SemanticSteps.
//
// AI only runs when:
//   - An OpenAI API key is configured
//   - Deterministic parsing has already failed to resolve the helper
//   - The helper source code can be located in the repo
//
// Safety guardrails:
//   - AI must only analyse code that exists in the repository
//   - Never invent selectors — fall back to helper_call if unsure
//   - Reject results with confidence < 50%
//   - Timeout per helper expansion: 30s
//
// Input:  SemanticModel + ASTCache + FileIndex + AIConfig
// Output: Modified SemanticModel (unresolved helpers replaced
//         with AI-expanded steps where possible)

// aiExpandedStep is the JSON structure the AI returns for each step.
type aiExpandedStep struct {
	Type        string `json:"type"`        // fill, click, navigate, select, check, wait, assert
	Selector    string `json:"selector"`    // CSS selector, testid, role, etc.
	Value       string `json:"value"`       // value for fill/type actions
	Description string `json:"description"` // human-readable step description
}

// aiExpansionResult is the full AI response structure.
type aiExpansionResult struct {
	Steps      []aiExpandedStep `json:"steps"`
	Confidence int              `json:"confidence"` // 0-100 self-assessed confidence
	Reasoning  string           `json:"reasoning"`  // brief explanation
}

// AIExpandHelpers processes the semantic model, using AI to expand
// unresolved helper calls where the helper source code is available.
func AIExpandHelpers(model *SemanticModel, cache *ASTCache, index *FileIndex, config *ImportConfig) (*SemanticModel, []string) {
	var warnings []string

	if config.AIAPIKey == "" {
		return model, warnings
	}

	// Build a source-code index: relPath → content, for helper lookup
	sourceIndex := buildSourceIndex(index)

	// Count unresolved helpers to decide if AI expansion is worthwhile
	unresolvedCount := countUnresolvedHelpers(model)
	if unresolvedCount == 0 {
		fmt.Println("[ai_expander]   → no unresolved helpers, skipping AI expansion")
		return model, warnings
	}

	fmt.Printf("[ai_expander]   → %d unresolved helpers found, attempting AI expansion\n", unresolvedCount)

	expanded := 0
	failed := 0

	for si := range model.Suites {
		suite := &model.Suites[si]

		suite.BeforeEach = aiExpandStepList(suite.BeforeEach, suite.Name, sourceIndex, cache, config, &warnings, &expanded, &failed)
		suite.AfterEach = aiExpandStepList(suite.AfterEach, suite.Name, sourceIndex, cache, config, &warnings, &expanded, &failed)

		for ti := range suite.Tests {
			test := &suite.Tests[ti]
			testContext := fmt.Sprintf("Suite: %s / Test: %s", suite.Name, test.Name)
			test.Steps = aiExpandStepList(test.Steps, testContext, sourceIndex, cache, config, &warnings, &expanded, &failed)
		}
	}

	model.GlobalBeforeEach = aiExpandStepList(model.GlobalBeforeEach, "globalBeforeEach", sourceIndex, cache, config, &warnings, &expanded, &failed)
	model.GlobalAfterEach = aiExpandStepList(model.GlobalAfterEach, "globalAfterEach", sourceIndex, cache, config, &warnings, &expanded, &failed)

	fmt.Printf("[ai_expander]   → %d helpers expanded by AI, %d failed\n", expanded, failed)

	return model, warnings
}

// aiExpandStepList processes a step list, expanding unresolved helpers via AI.
func aiExpandStepList(steps []SemanticStep, testContext string, sourceIndex map[string]string,
	cache *ASTCache, config *ImportConfig, warnings *[]string, expanded, failed *int) []SemanticStep {

	var result []SemanticStep

	for _, step := range steps {
		if step.NodeType != NodeHelperCall {
			result = append(result, step)
			continue
		}

		// unresolved_locator steps are locator variable references, not helper method calls.
		// Skip AI expansion for them — they need a concrete selector fix, not AI inference.
		if isLocatorRef, _ := step.Metadata["is_locator_ref"].(bool); isLocatorRef {
			result = append(result, step)
			continue
		}

		// Parse helper call: "objectName.methodName"
		parts := strings.SplitN(step.Action, ".", 2)
		if len(parts) != 2 {
			result = append(result, step)
			continue
		}
		objectName := parts[0]
		methodName := parts[1]

		// Try to find the helper source code
		helperCode := findHelperSource(objectName, methodName, sourceIndex, cache)
		if helperCode == "" {
			// No source code found — can't expand
			*warnings = append(*warnings, fmt.Sprintf("ai_expander: no source found for %s.%s()", objectName, methodName))
			result = append(result, step)
			continue
		}

		// Determine if this helper is complex enough to warrant AI
		if !shouldUseAI(helperCode) {
			result = append(result, step)
			continue
		}

		// Build the class/page-object context
		classContext := findClassContext(objectName, sourceIndex, cache)

		// Call AI to expand the helper
		aiResult, err := callAIExpander(helperCode, testContext, classContext, config)
		if err != nil {
			*warnings = append(*warnings, fmt.Sprintf("ai_expander: AI call failed for %s.%s(): %v", objectName, methodName, err))
			*failed++
			result = append(result, step)
			continue
		}

		// Validate confidence threshold
		if aiResult.Confidence < 50 {
			*warnings = append(*warnings, fmt.Sprintf("ai_expander: low confidence (%d%%) for %s.%s(), keeping as unresolved",
				aiResult.Confidence, objectName, methodName))
			*failed++
			result = append(result, step)
			continue
		}

		// Validate the steps — reject if any selector looks fabricated
		if !validateAISteps(aiResult.Steps, helperCode) {
			*warnings = append(*warnings, fmt.Sprintf("ai_expander: validation failed for %s.%s() — AI may have invented selectors",
				objectName, methodName))
			*failed++
			result = append(result, step)
			continue
		}

		// Convert AI steps to SemanticSteps
		helperAction := fmt.Sprintf("%s.%s()", objectName, methodName)
		for _, aiStep := range aiResult.Steps {
			sem := aiStepToSemantic(aiStep, helperAction, aiResult.Confidence)
			result = append(result, sem)
		}
		*expanded++
	}

	return result
}

// buildSourceIndex creates a map of relPath → file content for quick lookup.
func buildSourceIndex(index *FileIndex) map[string]string {
	m := make(map[string]string)
	for _, f := range index.AllFiles() {
		if f.Content != "" {
			m[f.RelPath] = f.Content
		}
	}
	return m
}

// countUnresolvedHelpers counts remaining NodeHelperCall steps in the model.
func countUnresolvedHelpers(model *SemanticModel) int {
	count := 0
	for _, suite := range model.Suites {
		for _, step := range suite.BeforeEach {
			if step.NodeType == NodeHelperCall {
				count++
			}
		}
		for _, step := range suite.AfterEach {
			if step.NodeType == NodeHelperCall {
				count++
			}
		}
		for _, test := range suite.Tests {
			for _, step := range test.Steps {
				if step.NodeType == NodeHelperCall {
					count++
				}
			}
		}
	}
	return count
}

// findHelperSource locates the source code of a helper method.
// It searches the AST cache for class definitions matching the helper's object name.
func findHelperSource(objectName, methodName string, sourceIndex map[string]string, cache *ASTCache) string {
	// Strategy 1: Find the class that matches objectName via PascalCase heuristic
	className := toPascalCase(objectName)

	for relPath, ast := range cache.Files {
		for _, cd := range ast.ClassDefs {
			if cd.Name == className {
				// Found the class — extract the method source from the file content
				if content, ok := sourceIndex[relPath]; ok {
					// Try to extract the relevant class from the source
					classSource := extractClassSource(content, className)
					if classSource != "" {
						return classSource
					}
					// Fall back to full file if extraction fails
					return content
				}
			}
		}
	}

	// Strategy 2: Search for standalone functions matching methodName
	for relPath, ast := range cache.Files {
		for _, h := range ast.Helpers {
			if h.Name == methodName {
				if content, ok := sourceIndex[relPath]; ok {
					return content
				}
			}
		}
	}

	return ""
}

// extractClassSource extracts the class definition from a file by finding
// the class keyword and matching braces.
func extractClassSource(content, className string) string {
	// Find "class ClassName" in the source
	marker := "class " + className
	idx := strings.Index(content, marker)
	if idx == -1 {
		return ""
	}

	// Find the opening brace
	braceStart := strings.Index(content[idx:], "{")
	if braceStart == -1 {
		return ""
	}
	braceStart += idx

	// Count braces to find the matching close
	depth := 0
	for i := braceStart; i < len(content); i++ {
		switch content[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return content[idx : i+1]
			}
		}
	}

	return ""
}

// findClassContext gathers the page-object class structure for context.
func findClassContext(objectName string, sourceIndex map[string]string, cache *ASTCache) string {
	className := toPascalCase(objectName)

	for relPath, ast := range cache.Files {
		for _, cd := range ast.ClassDefs {
			if cd.Name == className {
				if content, ok := sourceIndex[relPath]; ok {
					return extractClassSource(content, className)
				}
			}
		}
	}

	return ""
}

// shouldUseAI determines if a helper method is complex enough to warrant AI expansion.
// Simple cases should be handled by the deterministic resolver; AI is reserved for:
//   - Chained method calls
//   - Dynamic data patterns
//   - Builder patterns
//   - Methods with conditional logic
func shouldUseAI(helperCode string) bool {
	// Skip tiny helpers that failed for simple reasons (likely just a missing class)
	lines := strings.Count(helperCode, "\n")
	if lines < 3 {
		return false
	}

	// Look for complexity indicators
	complexityMarkers := []string{
		"await ",                                  // async operations
		".fill(", ".click(", ".press(", ".check(", // Playwright actions
		".goto(", ".navigate(", // navigation
		"this.",                            // class references
		"for ", "if ", "while ", "switch ", // control flow
		".then(", ".catch(", // promise chains
	}

	score := 0
	for _, marker := range complexityMarkers {
		if strings.Contains(helperCode, marker) {
			score++
		}
	}

	// Need at least 2 complexity indicators
	return score >= 2
}

// callAIExpander sends the helper code to OpenAI for expansion into structured steps.
func callAIExpander(helperCode, testContext, classContext string, config *ImportConfig) (*aiExpansionResult, error) {
	model := config.AIModel
	if model == "" {
		model = "gpt-4o"
	}

	systemPrompt := `You are an expert Playwright test analyzer. Your job is to analyze helper function code and extract the concrete UI test steps it performs.

RULES:
1. Only extract steps that are EXPLICITLY present in the source code
2. NEVER invent selectors — only use selectors that appear in the code
3. NEVER guess what a method might do — only report what you can see
4. If a step references a variable or parameter, use the parameter name as the value
5. Map Playwright actions to these step types: navigate, fill, click, dblclick, check, uncheck, select, hover, press_key, wait, assert, screenshot, scroll
6. For locators: preserve the exact selector from the code (CSS, testid, role, text, etc.)

OUTPUT FORMAT:
Respond with ONLY a JSON object (no markdown, no code fences):
{
  "steps": [
    {"type": "fill", "selector": "[data-testid=\"email\"]", "value": "email", "description": "Fill email field"},
    {"type": "click", "selector": "#login-btn", "value": "", "description": "Click login button"}
  ],
  "confidence": 85,
  "reasoning": "Brief explanation of the extraction"
}`

	var userPrompt strings.Builder
	userPrompt.WriteString("Analyze the following Playwright helper and extract its UI test steps.\n\n")
	userPrompt.WriteString("## Helper Code\n```typescript\n")
	userPrompt.WriteString(helperCode)
	userPrompt.WriteString("\n```\n\n")

	if testContext != "" {
		userPrompt.WriteString("## Test Context\n")
		userPrompt.WriteString(testContext)
		userPrompt.WriteString("\n\n")
	}

	if classContext != "" && classContext != helperCode {
		userPrompt.WriteString("## Page Object Class\n```typescript\n")
		userPrompt.WriteString(classContext)
		userPrompt.WriteString("\n```\n\n")
	}

	userPrompt.WriteString("Extract the concrete UI steps. Respond with ONLY the JSON object.")

	messages := []map[string]interface{}{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": userPrompt.String()},
	}

	payload := map[string]interface{}{
		"model":       model,
		"messages":    messages,
		"max_tokens":  2048,
		"temperature": 0.1, // low temperature for deterministic extraction
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	// Retry with exponential backoff for transient failures (429, 500, 502, 503, 504)
	var body []byte
	maxRetries := 3
	for attempt := 0; attempt <= maxRetries; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)

		req, err := http.NewRequestWithContext(ctx, "POST", "https://api.openai.com/v1/chat/completions", bytes.NewBuffer(jsonData))
		if err != nil {
			cancel()
			return nil, fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+config.AIAPIKey)

		client := &http.Client{Timeout: 35 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if attempt < maxRetries {
				time.Sleep(time.Duration(1<<uint(attempt)) * time.Second) // 1s, 2s, 4s
				continue
			}
			return nil, fmt.Errorf("API call after %d retries: %w", maxRetries+1, err)
		}

		body, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}

		// Retry on transient HTTP errors
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			if attempt < maxRetries {
				time.Sleep(time.Duration(1<<uint(attempt)) * time.Second)
				continue
			}
			return nil, fmt.Errorf("OpenAI API error (status %d) after %d retries: %s", resp.StatusCode, maxRetries+1, truncate(string(body), 200))
		}

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("OpenAI API error (status %d): %s", resp.StatusCode, truncate(string(body), 200))
		}

		break // success
	}

	// Parse the OpenAI response
	var apiResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, fmt.Errorf("parse API response: %w", err)
	}
	if len(apiResp.Choices) == 0 {
		return nil, fmt.Errorf("no response from OpenAI")
	}

	content := strings.TrimSpace(apiResp.Choices[0].Message.Content)

	// Strip markdown code fences if present
	content = stripCodeFences(content)

	var result aiExpansionResult
	if err := json.Unmarshal([]byte(content), &result); err != nil {
		return nil, fmt.Errorf("parse AI output: %w (raw: %s)", err, truncate(content, 200))
	}

	return &result, nil
}

// validateAISteps checks that AI-generated steps don't contain fabricated selectors.
// Each selector should appear somewhere in the helper source code.
func validateAISteps(steps []aiExpandedStep, helperCode string) bool {
	for _, step := range steps {
		if step.Selector == "" {
			continue
		}
		// Extract the core selector (strip data-testid wrapper, quotes, etc.)
		core := extractSelectorCore(step.Selector)
		if core != "" && !strings.Contains(helperCode, core) {
			// Selector not found in source — likely fabricated
			return false
		}
	}
	return true
}

// extractSelectorCore strips wrapper syntax to find the core selector string.
// e.g. [data-testid="email"] → email, #login-btn → login-btn
func extractSelectorCore(sel string) string {
	sel = strings.TrimSpace(sel)

	// data-testid pattern
	if strings.Contains(sel, "data-testid") {
		start := strings.Index(sel, "\"")
		end := strings.LastIndex(sel, "\"")
		if start != -1 && end > start {
			return sel[start+1 : end]
		}
	}

	// Strip # and . prefixes for CSS selectors
	sel = strings.TrimPrefix(sel, "#")
	sel = strings.TrimPrefix(sel, ".")

	// Strip role= prefix
	sel = strings.TrimPrefix(sel, "role=")
	sel = strings.TrimPrefix(sel, "text=")

	return sel
}

// aiStepToSemantic converts an AI-expanded step to a SemanticStep.
func aiStepToSemantic(step aiExpandedStep, helperAction string, confidence int) SemanticStep {
	nodeType := classifyAIStepType(step.Type)

	return SemanticStep{
		NodeType:     nodeType,
		Action:       step.Type,
		Selector:     step.Selector,
		SelectorType: guessSelectorType(step.Selector),
		Value:        step.Value,
		URL:          extractURL(step),
		Target:       step.Selector,
		Description:  step.Description,
		AIExpanded:   true,
		AISource:     helperAction,
		AIConfidence: confidence,
		Provenance: StepProvenance{
			ExtractionPath: []string{"spec", "fixture", "AI", helperAction},
			Stage:          "ai_helper_expander",
		},
		Confidence: StepConfidence{
			Score:  confidence,
			Reason: fmt.Sprintf("AI-expanded from %s (self-assessed %d%%)", helperAction, confidence),
		},
	}
}

// classifyAIStepType maps an AI step type string to a SemanticNodeType.
func classifyAIStepType(t string) SemanticNodeType {
	switch strings.ToLower(t) {
	case "navigate", "goto":
		return NodeNavigation
	case "assert", "expect":
		return NodeAssertion
	case "wait":
		return NodeWait
	case "screenshot":
		return NodeScreenshot
	case "api", "api_get", "api_post", "api_put", "api_delete":
		return NodeAPICall
	default:
		return NodeUIAction
	}
}

// guessSelectorType determines the selector type from its format.
func guessSelectorType(sel string) string {
	if sel == "" {
		return ""
	}
	if strings.Contains(sel, "data-testid") {
		return "testid"
	}
	if strings.HasPrefix(sel, "role=") {
		return "role"
	}
	if strings.HasPrefix(sel, "text=") {
		return "text"
	}
	if strings.HasPrefix(sel, "//") || strings.HasPrefix(sel, "xpath=") {
		return "xpath"
	}
	return "css"
}

// extractURL extracts a URL from a navigate step.
func extractURL(step aiExpandedStep) string {
	if strings.ToLower(step.Type) == "navigate" || strings.ToLower(step.Type) == "goto" {
		if step.Value != "" {
			return step.Value
		}
		return step.Selector
	}
	return ""
}

// stripCodeFences removes markdown code fence wrappers from a string.
func stripCodeFences(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```json") {
		s = strings.TrimPrefix(s, "```json")
	} else if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```")
	}
	if strings.HasSuffix(s, "```") {
		s = strings.TrimSuffix(s, "```")
	}
	return strings.TrimSpace(s)
}

// truncate limits a string to maxLen characters.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}
