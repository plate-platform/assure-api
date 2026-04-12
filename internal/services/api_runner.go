package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/plate-platform/assure-api/internal/models"
)

// InterStepDelayKey is the context key used to pass a per-run delay override (ms) to runner services.
type InterStepDelayKey struct{}

// APIRunnerService executes API test cases using HTTP requests (no browser).
type APIRunnerService struct {
	httpClient     *http.Client
	interStepDelay time.Duration
}

// NewAPIRunnerService creates a new API runner.
func NewAPIRunnerService(interRequestDelayMs int) *APIRunnerService {
	if interRequestDelayMs <= 0 {
		interRequestDelayMs = 1000
	}
	return &APIRunnerService{
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		interStepDelay: time.Duration(interRequestDelayMs) * time.Millisecond,
	}
}

func (r *APIRunnerService) waitInterStepDelay(ctx context.Context, stepIndex int, totalSteps int) error {
	delay := r.interStepDelay
	if v, ok := ctx.Value(InterStepDelayKey{}).(int); ok && v >= 0 {
		delay = time.Duration(v) * time.Millisecond
	}
	if delay <= 0 || stepIndex >= totalSteps-1 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// APIStepResult holds the result of executing a single API step.
type APIStepResult struct {
	StepNumber  int                    `json:"step_number"`
	Description string                 `json:"description"`
	Type        string                 `json:"type"`
	Action      string                 `json:"action"`
	Status      string                 `json:"status"` // passed, failed, skipped
	Error       string                 `json:"error,omitempty"`
	DurationMs  int64                  `json:"duration_ms"`
	Request     *APIRequestDetail      `json:"request,omitempty"`
	Response    *APIResponseDetail     `json:"response,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	RefStep     int                    `json:"ref_step,omitempty"` // step number of the API request this assertion references
}

// APIRequestDetail captures HTTP request details for display in the UI.
type APIRequestDetail struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

// APIResponseDetail captures HTTP response details for display in the UI.
type APIResponseDetail struct {
	StatusCode   int               `json:"status_code"`
	Headers      map[string]string `json:"headers,omitempty"`
	Body         string            `json:"body,omitempty"`
	ResponseTime int64             `json:"response_time_ms"`
}

// isUIStep returns true when the step's type or action indicates a browser UI interaction.
func isUIStep(s models.TestStep) bool {
	t := strings.ToLower(strings.TrimSpace(s.Type))
	a := strings.ToLower(strings.TrimSpace(s.Action))

	uiActions := map[string]bool{
		"navigate": true, "goto": true, "click": true, "fill": true, "check": true,
		"hover": true, "selectoption": true, "dblclick": true, "press": true,
		"type": true, "focus": true, "clear": true, "screenshot": true,
		"type_text": true, "presssequentially": true, "drag": true, "scroll": true,
		"select": true, "upload": true, "wait": true,
	}

	if uiActions[t] || uiActions[a] {
		return true
	}

	// Helper/page-object actions are UI-domain when they are not API/assert ops.
	if strings.Contains(a, ".") && !strings.HasPrefix(a, "api_") && !strings.HasPrefix(a, "assert") {
		return true
	}

	return false
}

// IsAPITestCase returns true only when the test is a PURE API test —
// it has at least one api_* step and zero browser UI steps.
// Tests that mix API + UI steps are run as hybrid tests via BrowserbaseService.
func IsAPITestCase(tc *models.TestCase) bool {
	hasAPIStep := false
	hasUIStep := false
	for _, s := range tc.Steps {
		action := strings.ToLower(strings.TrimSpace(s.Action))
		if strings.HasPrefix(action, "api_") || action == "assert_api" {
			hasAPIStep = true
		}
		if isUIStep(s) {
			hasUIStep = true
		}
	}

	// Mixed API + UI must run in Browserbase hybrid mode.
	if hasAPIStep && hasUIStep {
		return false
	}

	// Fallback for legacy records with stale test_type metadata.
	if !hasAPIStep && strings.EqualFold(strings.TrimSpace(tc.TestType), "api") {
		return true
	}

	return hasAPIStep && !hasUIStep
}

// IsHybridTestCase returns true when the test has both API steps AND UI interaction steps.
func IsHybridTestCase(tc *models.TestCase) bool {
	hasAPI := false
	hasUI := false
	for _, s := range tc.Steps {
		if strings.HasPrefix(s.Action, "api_") || s.Action == "assert_api" {
			hasAPI = true
		}
		if isUIStep(s) {
			hasUI = true
		}
	}
	return hasAPI && hasUI
}

// ExecuteTestCase executes an API test case by sending HTTP requests and validating responses.
func (r *APIRunnerService) ExecuteTestCase(ctx context.Context, tc *models.TestCase, onStepComplete func(map[string]interface{})) (*TestCaseResult, error) {
	startedAt := time.Now()
	var stepResults []map[string]interface{}
	passedSteps := 0
	failedSteps := 0
	skippedSteps := 0
	status := "passed"

	// Track response context: last API request step number + its response/body
	var lastResponse *http.Response
	var lastBody string
	var lastRespDetail *APIResponseDetail
	var lastReqDetail *APIRequestDetail
	lastAPIStepNum := 0
	halted := false // set to true when a required step fails, so downstream assertions are skipped

	for i, step := range tc.Steps {
		if ctx.Err() != nil {
			status = "cancelled"
			break
		}

		stepStart := time.Now()
		stepNum := i + 1
		stepResult := map[string]interface{}{
			"step_number": stepNum,
			"description": step.Description,
			"type":        step.Type,
			"action":      step.Action,
			"status":      "running",
		}

		var err error
		var respDetail *APIResponseDetail
		var reqDetail *APIRequestDetail

		isAPIStep := strings.HasPrefix(step.Action, "api_")
		isAssertStep := strings.HasPrefix(step.Action, "assert")

		switch {
		case isAPIStep:
			if halted {
				// A previous required step failed — skip this request
				stepResult["status"] = "skipped"
				stepResult["error"] = "skipped: prior step failed"
				skippedSteps++
				stepResults = append(stepResults, stepResult)
				if onStepComplete != nil {
					onStepComplete(stepResult)
				}
				continue
			}
			reqDetail, respDetail, lastResponse, lastBody, err = r.executeAPIStep(ctx, &step)
			if err == nil {
				lastRespDetail = respDetail
				lastReqDetail = reqDetail
				lastAPIStepNum = stepNum
			} else {
				// Request itself failed — halt downstream assertions
				halted = true
			}

		case isAssertStep:
			if halted || lastResponse == nil {
				stepResult["status"] = "skipped"
				if halted {
					stepResult["error"] = "skipped: prior API request failed"
				} else {
					stepResult["error"] = "skipped: no prior API response to assert against"
				}
				skippedSteps++
				// Link to the last API request step
				if lastAPIStepNum > 0 {
					stepResult["ref_step"] = lastAPIStepNum
				}
				stepResults = append(stepResults, stepResult)
				if onStepComplete != nil {
					onStepComplete(stepResult)
				}
				continue
			}
			stepResult["ref_step"] = lastAPIStepNum
			err = r.executeAssertStep(&step, lastResponse, lastBody)

		default:
			// Skip non-API steps
			stepResult["status"] = "skipped"
			stepResults = append(stepResults, stepResult)
			if onStepComplete != nil {
				onStepComplete(stepResult)
			}
			if err := r.waitInterStepDelay(ctx, i, len(tc.Steps)); err != nil {
				status = "cancelled"
				break
			}
			if err := r.waitInterStepDelay(ctx, i, len(tc.Steps)); err != nil {
				status = "cancelled"
				break
			}
			if err := r.waitInterStepDelay(ctx, i, len(tc.Steps)); err != nil {
				status = "cancelled"
				break
			}
			continue
		}

		stepResult["duration_ms"] = time.Since(stepStart).Milliseconds()

		if err != nil {
			stepResult["status"] = "failed"
			stepResult["error"] = err.Error()
			stepResult["error_type"] = "execution_error"
			failedSteps++
			status = "failed"
			// If a request step fails, halt downstream
			if isAPIStep {
				halted = true
			}
		} else {
			stepResult["status"] = "passed"
			passedSteps++
		}

		// For API steps that succeeded at the HTTP level but returned an error status,
		// classify the response as an api_error and add a user-friendly message
		if isAPIStep && err == nil && respDetail != nil && respDetail.StatusCode >= 400 {
			errCategory := classifyHTTPError(respDetail.StatusCode)
			stepResult["error_type"] = "api_error"
			stepResult["error_category"] = errCategory
			reason := httpStatusText(respDetail.StatusCode)
			hint := fmt.Sprintf("Request executed successfully, but the API returned %d %s.", respDetail.StatusCode, reason)
			if respDetail.StatusCode == 401 {
				hint += " This endpoint requires authentication. Configure the required auth token/key and retry."
			} else if respDetail.StatusCode == 403 {
				hint += " The provided credentials lack permission for this operation."
			}
			stepResult["api_error_message"] = hint
		}

		// For assertion steps, classify the error type
		if isAssertStep && err != nil {
			stepResult["error_type"] = "assertion_error"
			if lastRespDetail != nil && lastRespDetail.StatusCode >= 400 {
				stepResult["error_category"] = classifyHTTPError(lastRespDetail.StatusCode)
			}
		}

		// Attach request details if this was an API step
		if reqDetail != nil {
			stepResult["request"] = map[string]interface{}{
				"method":  reqDetail.Method,
				"url":     reqDetail.URL,
				"headers": reqDetail.Headers,
				"body":    reqDetail.Body,
			}
		}

		// Attach response details — for API steps, the current response; for assertions, the referenced response
		if isAPIStep && respDetail != nil {
			stepResult["response"] = map[string]interface{}{
				"status_code":      respDetail.StatusCode,
				"response_time_ms": respDetail.ResponseTime,
				"body":             respDetail.Body,
				"headers":          respDetail.Headers,
			}
		} else if isAssertStep && lastRespDetail != nil {
			// Attach the referenced response so the UI can display it
			stepResult["response"] = map[string]interface{}{
				"status_code":      lastRespDetail.StatusCode,
				"response_time_ms": lastRespDetail.ResponseTime,
				"body":             lastRespDetail.Body,
				"headers":          lastRespDetail.Headers,
			}
			if lastReqDetail != nil {
				stepResult["request"] = map[string]interface{}{
					"method":  lastReqDetail.Method,
					"url":     lastReqDetail.URL,
					"headers": lastReqDetail.Headers,
					"body":    lastReqDetail.Body,
				}
			}
		}

		stepResults = append(stepResults, stepResult)
		if onStepComplete != nil {
			onStepComplete(stepResult)
		}

		// Stop on first failure (non-optional)
		if status == "failed" && !step.Optional {
			// Mark remaining steps as skipped
			for j := i + 1; j < len(tc.Steps); j++ {
				skipped := map[string]interface{}{
					"step_number": j + 1,
					"description": tc.Steps[j].Description,
					"type":        tc.Steps[j].Type,
					"action":      tc.Steps[j].Action,
					"status":      "skipped",
					"error":       "skipped: prior step failed",
				}
				stepResults = append(stepResults, skipped)
				if onStepComplete != nil {
					onStepComplete(skipped)
				}
				skippedSteps++
			}
			break
		}

		if err := r.waitInterStepDelay(ctx, i, len(tc.Steps)); err != nil {
			status = "cancelled"
			break
		}
	}

	return &TestCaseResult{
		Status:      status,
		PassedSteps: passedSteps,
		FailedSteps: failedSteps,
		DurationMs:  time.Since(startedAt).Milliseconds(),
		StepResults: stepResults,
	}, nil
}

// executeAPIStep sends an HTTP request based on the step configuration.
// Returns: request detail, response detail, raw http.Response, body string, error
func (r *APIRunnerService) executeAPIStep(ctx context.Context, step *models.TestStep) (*APIRequestDetail, *APIResponseDetail, *http.Response, string, error) {
	method := strings.ToUpper(strings.TrimPrefix(step.Action, "api_"))
	url := step.URL
	if url == "" {
		return nil, nil, nil, "", fmt.Errorf("API step has no URL")
	}

	var bodyReader io.Reader
	var bodyStr string
	if step.Value != "" {
		bodyStr = step.Value
		bodyReader = strings.NewReader(bodyStr)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("failed to create request: %w", err)
	}

	// Set default headers
	req.Header.Set("Content-Type", "application/json")

	// Apply headers from step metadata if present
	if step.Metadata != nil {
		if hdrs, ok := step.Metadata["headers"].(map[string]interface{}); ok {
			for k, v := range hdrs {
				if sv, ok := v.(string); ok {
					req.Header.Set(k, sv)
				}
			}
		}
	}

	// Capture request details for UI display (mask sensitive headers)
	reqHeaders := make(map[string]string)
	for k := range req.Header {
		reqHeaders[k] = req.Header.Get(k)
	}
	reqDetail := &APIRequestDetail{
		Method:  method,
		URL:     url,
		Headers: MaskSecretHeaders(reqHeaders),
		Body:    bodyStr,
	}

	reqStart := time.Now()
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return reqDetail, nil, nil, "", fmt.Errorf("HTTP request failed: %w", err)
	}
	defer resp.Body.Close()

	// Read response body (limit to 1MB to prevent memory issues)
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return reqDetail, nil, resp, "", fmt.Errorf("failed to read response body: %w", err)
	}
	respBodyStr := string(respBytes)

	// Collect response headers
	respHeaders := make(map[string]string)
	for k := range resp.Header {
		respHeaders[k] = resp.Header.Get(k)
	}

	respDetail := &APIResponseDetail{
		StatusCode:   resp.StatusCode,
		Headers:      respHeaders,
		Body:         respBodyStr,
		ResponseTime: time.Since(reqStart).Milliseconds(),
	}

	return reqDetail, respDetail, resp, respBodyStr, nil
}

// executeAssertStep validates the last API response against the assertion step.
func (r *APIRunnerService) executeAssertStep(step *models.TestStep, lastResp *http.Response, lastBody string) error {
	if lastResp == nil {
		return fmt.Errorf("no API response to assert against")
	}

	switch step.Action {
	case "assert", "assert_contains":
		// Check if the response body contains the expected value
		if step.Value != "" && !strings.Contains(lastBody, step.Value) {
			return fmt.Errorf("assertion failed: response body does not contain '%s'", step.Value)
		}
		return nil

	case "assert_api":
		// API-specific assertions: check status, ok(), etc.
		desc := strings.ToLower(step.Description)
		if strings.Contains(desc, "ok") || strings.Contains(desc, "truthy") {
			if lastResp.StatusCode < 200 || lastResp.StatusCode >= 300 {
				reason := httpStatusText(lastResp.StatusCode)
				hint := ""
				if lastResp.StatusCode == 401 {
					hint = " This endpoint requires authentication. Configure the required auth token/key and retry."
				} else if lastResp.StatusCode == 403 {
					hint = " The provided credentials lack permission for this operation."
				}
				return fmt.Errorf("assertion failed: response.ok() was false because the API returned %d %s.%s", lastResp.StatusCode, reason, hint)
			}
		}
		if step.Value != "" {
			// Try to parse as status code
			if code, err := strconv.Atoi(step.Value); err == nil {
				if lastResp.StatusCode != code {
					return fmt.Errorf("assertion failed: expected status %d, got %d %s", code, lastResp.StatusCode, httpStatusText(lastResp.StatusCode))
				}
			} else if !strings.Contains(lastBody, step.Value) {
				return fmt.Errorf("assertion failed: response does not contain '%s'", step.Value)
			}
		}
		return nil

	case "assert_text":
		// Exact match against response body
		if step.Value != "" && strings.TrimSpace(lastBody) != step.Value {
			return fmt.Errorf("assertion failed: expected '%s', got '%s'", step.Value, truncate(lastBody, 200))
		}
		return nil

	default:
		// For unknown assert types, check response is successful
		if lastResp.StatusCode >= 200 && lastResp.StatusCode < 300 {
			return nil
		}
		return fmt.Errorf("assertion failed: response status %d", lastResp.StatusCode)
	}
}

// truncate shortens a string to maxLen chars, appending "..." if truncated.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// classifyHTTPError classifies an API response status into a user-friendly error category.
func classifyHTTPError(statusCode int) string {
	switch {
	case statusCode == 401:
		return "authentication_required"
	case statusCode == 403:
		return "permission_denied"
	case statusCode == 404:
		return "not_found"
	case statusCode == 422:
		return "validation_error"
	case statusCode >= 400 && statusCode < 500:
		return "client_error"
	case statusCode >= 500:
		return "server_error"
	default:
		return ""
	}
}

// httpStatusText returns a human-readable reason for common HTTP status codes.
func httpStatusText(code int) string {
	switch code {
	case 401:
		return "Unauthorized"
	case 403:
		return "Forbidden"
	case 404:
		return "Not Found"
	case 422:
		return "Unprocessable Entity"
	case 429:
		return "Too Many Requests"
	case 500:
		return "Internal Server Error"
	case 502:
		return "Bad Gateway"
	case 503:
		return "Service Unavailable"
	default:
		return http.StatusText(code)
	}
}

// MaskSecretHeaders returns a copy of headers with sensitive values masked.
func MaskSecretHeaders(headers map[string]string) map[string]string {
	sensitiveKeys := map[string]bool{
		"authorization":       true,
		"x-api-key":           true,
		"x-auth-token":        true,
		"cookie":              true,
		"proxy-authorization": true,
	}
	masked := make(map[string]string, len(headers))
	for k, v := range headers {
		if sensitiveKeys[strings.ToLower(k)] {
			if len(v) > 12 {
				masked[k] = v[:8] + "****" + v[len(v)-4:]
			} else {
				masked[k] = "****"
			}
		} else {
			masked[k] = v
		}
	}
	return masked
}

// ExecuteSteps runs a slice of API steps (for step-by-step replay).
func (r *APIRunnerService) ExecuteSteps(ctx context.Context, steps []models.TestStep, onStepComplete func(map[string]interface{})) (*TestCaseResult, error) {
	tc := &models.TestCase{Steps: steps}
	return r.ExecuteTestCase(ctx, tc, onStepComplete)
}

// FormatAPIResponse formats an API response for display in the UI.
func FormatAPIResponse(detail *APIResponseDetail) map[string]interface{} {
	result := map[string]interface{}{
		"status":        detail.StatusCode,
		"response_time": fmt.Sprintf("%dms", detail.ResponseTime),
	}

	// Try to parse body as JSON for prettier display
	var jsonBody interface{}
	if err := json.Unmarshal([]byte(detail.Body), &jsonBody); err == nil {
		result["body"] = jsonBody
	} else {
		result["body"] = detail.Body
	}

	return result
}
