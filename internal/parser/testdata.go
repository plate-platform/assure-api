package parser

import (
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// DetectTestData analyzes a parsed suite and the original file content to detect
// test data items. It does multi-pass detection:
//
//  1. File-level: constants, process.env references, baseURL config, default headers
//  2. Step-level: API request body fields, page.fill values, assertion expected values
//  3. Unresolved: helper/factory function calls, unresolved template vars
func DetectTestData(suite *ParsedSuite, ctx *parseContext, fileContent string) []models.DetectedTestData {
	var items []models.DetectedTestData

	// Phase 1: File-level detection
	items = append(items, detectConstants(ctx, suite.SourceFile)...)
	items = append(items, detectEnvReferences(fileContent, suite.SourceFile)...)
	items = append(items, detectBaseURLConfig(ctx, suite.SourceFile)...)
	items = append(items, detectDefaultHeaders(ctx, suite.SourceFile)...)

	// Phase 2: Step-level detection from parsed test cases
	for _, tc := range suite.TestCases {
		items = append(items, detectAPIBodyData(tc, suite.SourceFile)...)
		items = append(items, detectFillData(tc, suite.SourceFile)...)
		items = append(items, detectAssertData(tc, suite.SourceFile)...)
		items = append(items, detectUnresolvedTemplateVars(tc, suite.SourceFile)...)
	}

	// Phase 2b: Source-level detection for multi-line patterns the line parser misses
	items = append(items, detectAPIBodiesFromSource(fileContent, suite.SourceFile)...)
	items = append(items, detectAssertValuesFromSource(fileContent, suite.SourceFile)...)

	// Phase 3: Unresolved helper/factory calls
	items = append(items, detectHelperCalls(fileContent, ctx, suite.SourceFile)...)

	return deduplicateTestData(items)
}

// AggregateTestData merges detected data from multiple suites, deduplicates, and
// attaches UsedIn references (test case names that use each data item).
func AggregateTestData(allSuiteData [][]models.DetectedTestData, suites []ParsedSuite) *models.TestDataDetectionResult {
	seen := make(map[string]*models.DetectedTestData) // key = category:name:value
	var ordered []string

	for si, suiteItems := range allSuiteData {
		for _, item := range suiteItems {
			key := item.Category + ":" + item.Name + ":" + item.Value
			if existing, ok := seen[key]; ok {
				// Merge UsedIn from this suite's test cases
				for _, tc := range suites[si].TestCases {
					if testUsesData(tc, item) {
						existing.UsedIn = appendUnique(existing.UsedIn, tc.Name)
					}
				}
			} else {
				copy := item
				copy.UsedIn = nil
				for _, tc := range suites[si].TestCases {
					if testUsesData(tc, item) {
						copy.UsedIn = appendUnique(copy.UsedIn, tc.Name)
					}
				}
				seen[key] = &copy
				ordered = append(ordered, key)
			}
		}
	}

	result := &models.TestDataDetectionResult{}
	for _, key := range ordered {
		item := *seen[key]
		result.Items = append(result.Items, item)
	}

	// Build summary
	result.Summary = buildSummary(result.Items)
	return result
}

// --- Phase 1: File-level detectors ---

// detectConstants records file-scope `const X = 'value'` declarations
// that are used in test steps (not just declared).
func detectConstants(ctx *parseContext, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	for name, value := range ctx.consts {
		// Skip very short names (likely loop vars) or locator-related
		if len(name) <= 1 {
			continue
		}
		// Skip if it's also a locator (already captured as selector, not data)
		if _, isLocator := ctx.locators[name]; isLocator {
			continue
		}
		items = append(items, models.DetectedTestData{
			Name:       name,
			Value:      value,
			Category:   classifyConstantCategory(name, value),
			Usage:      "constant_decl",
			Confidence: "high",
			Source:     "const_declaration",
			SourceFile: sourceFile,
			Resolved:   true,
		})
	}
	// Also record array constants used for iteration data
	for name, values := range ctx.arrays {
		if len(values) == 0 {
			continue
		}
		items = append(items, models.DetectedTestData{
			Name:       name,
			Value:      strings.Join(values, ", "),
			Category:   "test_input",
			Usage:      "constant_decl",
			Confidence: "high",
			Source:     "const_declaration",
			SourceFile: sourceFile,
			Resolved:   true,
		})
	}
	return items
}

// detectEnvReferences scans for process.env.VAR or process.env['VAR'] patterns.
func detectEnvReferences(content string, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	seen := make(map[string]bool)

	// process.env.VAR_NAME
	dotRe := regexp.MustCompile(`process\.env\.(\w+)`)
	for _, m := range dotRe.FindAllStringSubmatch(content, -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		items = append(items, models.DetectedTestData{
			Name:       name,
			Category:   "runtime_config",
			Usage:      "env_var",
			Confidence: "high",
			Source:     "env_reference",
			SourceFile: sourceFile,
			Resolved:   false,
			Expression: "process.env." + name,
		})
	}

	// process.env['VAR_NAME'] or process.env["VAR_NAME"]
	bracketRe := regexp.MustCompile(`process\.env\[['"](\w+)['"]\]`)
	for _, m := range bracketRe.FindAllStringSubmatch(content, -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		items = append(items, models.DetectedTestData{
			Name:       name,
			Category:   "runtime_config",
			Usage:      "env_var",
			Confidence: "high",
			Source:     "env_reference",
			SourceFile: sourceFile,
			Resolved:   false,
			Expression: "process.env['" + name + "']",
		})
	}

	return items
}

// detectBaseURLConfig records base URL from test.use() configuration.
func detectBaseURLConfig(ctx *parseContext, sourceFile string) []models.DetectedTestData {
	if ctx.apiBaseURL == "" {
		return nil
	}
	return []models.DetectedTestData{{
		Name:       "BASE_URL",
		Value:      ctx.apiBaseURL,
		Category:   "runtime_config",
		Usage:      "base_url",
		Confidence: "high",
		Source:     "inline_literal",
		SourceFile: sourceFile,
		Resolved:   true,
	}}
}

// detectDefaultHeaders records headers from test.use({ extraHTTPHeaders: {...} }).
func detectDefaultHeaders(ctx *parseContext, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	templateRe := regexp.MustCompile(`\$\{(\w+)\}`)
	for name, value := range ctx.defaultHeaders {
		cat := "test_input"
		if isAuthRelatedHeader(name) {
			cat = "runtime_config"
		}
		resolved := !templateRe.MatchString(value)
		items = append(items, models.DetectedTestData{
			Name:       name,
			Value:      value,
			Category:   cat,
			Usage:      "header",
			Confidence: "high",
			Source:     "inline_literal",
			SourceFile: sourceFile,
			Resolved:   resolved,
		})
	}
	return items
}

// --- Phase 2: Step-level detectors ---

// detectAPIBodyData parses API request body JSON to extract field-level test data.
func detectAPIBodyData(tc ParsedTestCase, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	for _, step := range tc.Steps {
		if step.Type != "api" || step.Value == "" {
			continue
		}
		// The Value field contains the JSON-like body: { name: 'John', email: 'test@example.com' }
		fields := parseJSObjectFields(step.Value)
		for fieldName, fieldValue := range fields {
			conf := "high"
			resolved := true
			expr := ""

			// Check if value looks like a variable reference
			if strings.HasPrefix(fieldValue, "${") || strings.Contains(fieldValue, "process.env") {
				conf = "medium"
				resolved = false
				expr = fieldValue
			}
			// Check if value looks like a function call
			if strings.Contains(fieldValue, "(") && strings.Contains(fieldValue, ")") {
				conf = "low"
				resolved = false
				expr = fieldValue
			}

			items = append(items, models.DetectedTestData{
				Name:       fieldName,
				Value:      fieldValue,
				Category:   "test_input",
				Usage:      "request_body",
				Confidence: conf,
				Source:     "payload_field",
				SourceFile: sourceFile,
				Resolved:   resolved,
				Expression: expr,
			})
		}

		// Also detect headers per-request
		if step.Metadata != nil {
			if hdrs, ok := step.Metadata["headers"].(map[string]interface{}); ok {
				for k, v := range hdrs {
					sv, _ := v.(string)
					if sv == "" {
						continue
					}
					cat := "test_input"
					if isAuthRelatedHeader(k) {
						cat = "runtime_config"
					}
					items = append(items, models.DetectedTestData{
						Name:       k,
						Value:      sv,
						Category:   cat,
						Usage:      "header",
						Confidence: "high",
						Source:     "inline_literal",
						SourceFile: sourceFile,
						Resolved:   !strings.Contains(sv, "${"),
					})
				}
			}
		}
	}
	return items
}

// detectFillData extracts values from page.fill / type steps as UI input test data.
func detectFillData(tc ParsedTestCase, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	for _, step := range tc.Steps {
		if step.Type != "fill" || step.Value == "" {
			continue
		}
		// Derive a field name from the selector or target
		fieldName := inferFieldName(step.Selector, step.Target)
		conf := "high"
		resolved := true
		if strings.HasPrefix(step.Value, "${") {
			conf = "medium"
			resolved = false
		}
		items = append(items, models.DetectedTestData{
			Name:       fieldName,
			Value:      step.Value,
			Category:   "ui_input",
			Usage:      "page_fill",
			Confidence: conf,
			Source:     "inline_literal",
			SourceFile: sourceFile,
			Resolved:   resolved,
		})
	}
	return items
}

// detectAssertData extracts expected values from assertion steps.
func detectAssertData(tc ParsedTestCase, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	for _, step := range tc.Steps {
		if step.Type != "assert" || step.Value == "" {
			continue
		}
		name := inferAssertName(step.Description, step.Target)
		items = append(items, models.DetectedTestData{
			Name:       name,
			Value:      step.Value,
			Category:   "expected_output",
			Usage:      "assertion",
			Confidence: "high",
			Source:     "inline_literal",
			SourceFile: sourceFile,
			Resolved:   true,
		})
	}
	return items
}

// detectUnresolvedTemplateVars finds ${VAR} patterns in steps that weren't resolved.
func detectUnresolvedTemplateVars(tc ParsedTestCase, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	seen := make(map[string]bool)
	templateRe := regexp.MustCompile(`\$\{(\w+)\}`)

	for _, step := range tc.Steps {
		for _, field := range []string{step.URL, step.Value, step.Target, step.Description} {
			for _, m := range templateRe.FindAllStringSubmatch(field, -1) {
				name := m[1]
				if seen[name] {
					continue
				}
				seen[name] = true
				usage := "template_variable"
				if strings.Contains(step.URL, m[0]) {
					usage = "url_param"
				}
				items = append(items, models.DetectedTestData{
					Name:       name,
					Category:   "runtime_config",
					Usage:      usage,
					Confidence: "high",
					Source:     "template_variable",
					SourceFile: sourceFile,
					Resolved:   false,
					Expression: m[0],
				})
			}
		}
	}
	return items
}

// --- Phase 3: Unresolved pattern detectors ---

// detectHelperCalls scans for common factory/helper patterns that produce test data
// but can't be statically resolved.
func detectHelperCalls(content string, ctx *parseContext, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData
	seen := make(map[string]bool)

	// Patterns like: const data = generateUser(), createTestData(), buildPayload()
	factoryRe := regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*(?:await\s+)?(\w+)\s*\(`)
	skipFuncs := map[string]bool{
		"require": true, "import": true, "String": true, "Number": true,
		"parseInt": true, "parseFloat": true, "JSON": true, "Date": true,
		"Array": true, "Object": true, "Boolean": true, "Math": true,
		"Promise": true, "Buffer": true, "Error": true, "Map": true, "Set": true,
	}

	for _, m := range factoryRe.FindAllStringSubmatch(content, -1) {
		varName := m[1]
		funcName := m[2]

		// Skip known non-data functions
		if skipFuncs[funcName] {
			continue
		}
		// Skip if this is a known helper that was already inlined
		if _, ok := ctx.helpers[funcName]; ok {
			continue
		}
		// Skip if this is a locator assignment
		if _, ok := ctx.locators[varName]; ok {
			continue
		}
		// Skip if this is a known const
		if _, ok := ctx.consts[varName]; ok {
			continue
		}
		// Skip common Playwright API calls
		if isPlaywrightCall(funcName) {
			continue
		}

		key := funcName + ":" + varName
		if seen[key] {
			continue
		}
		seen[key] = true

		// Heuristic: if function name suggests data generation, flag it
		if looksLikeDataFactory(funcName) {
			items = append(items, models.DetectedTestData{
				Name:       varName,
				Category:   "test_input",
				Usage:      "factory_call",
				Confidence: "low",
				Source:     "helper_call",
				SourceFile: sourceFile,
				Resolved:   false,
				Expression: funcName + "(...)",
			})
		}
	}

	// Fixture patterns: test.extend<{...}> or base.extend<{...}>
	fixtureRe := regexp.MustCompile(`\w+\.extend\s*<`)
	if fixtureRe.MatchString(content) {
		items = append(items, models.DetectedTestData{
			Name:       "_fixtures",
			Category:   "runtime_config",
			Usage:      "fixture",
			Confidence: "low",
			Source:     "helper_call",
			SourceFile: sourceFile,
			Resolved:   false,
			Expression: "test.extend<...>",
		})
	}

	return items
}

// --- Phase 2b: Source-level detectors for multi-line patterns ---

// detectAPIBodiesFromSource scans raw file content for request.post/get/put/delete
// calls with data: { ... } blocks, including multi-line bodies the line parser misses.
func detectAPIBodiesFromSource(content string, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData

	// Find all request.METHOD( calls
	apiCallRe := regexp.MustCompile(`request\.(post|get|put|delete|patch)\s*\(`)
	for _, loc := range apiCallRe.FindAllStringIndex(content, -1) {
		// Find the closing ) for the API call
		callEnd := findMatchingParen(content, loc[1]-1) // loc[1]-1 is the position of (
		if callEnd < 0 {
			continue
		}
		callBody := content[loc[1]:callEnd]
		extractBodyFields(&items, callBody, sourceFile)
	}
	return items
}

// detectAssertValuesFromSource scans raw file content for expect(...).toBe(value) patterns
// that include numeric values, which the line-by-line parser may miss.
func detectAssertValuesFromSource(content string, sourceFile string) []models.DetectedTestData {
	var items []models.DetectedTestData

	// Find all expect( positions and trace through to assertion values
	expectRe := regexp.MustCompile(`expect\s*\(`)
	for _, loc := range expectRe.FindAllStringIndex(content, -1) {
		// Find matching ) for the expect(
		parenPos := loc[1] - 1
		closeExpect := findMatchingParen(content, parenPos)
		if closeExpect < 0 || closeExpect+1 >= len(content) {
			continue
		}
		// After the closing ), look for .toBe(...), .toEqual(...), etc.
		rest := content[closeExpect+1:]
		assertRe := regexp.MustCompile(`^\s*\.\s*(?:not\s*\.\s*)?to(?:Be|Equal|StrictEqual)\s*\(\s*(\d+)\s*\)`)
		if m := assertRe.FindStringSubmatch(rest); m != nil {
			items = append(items, models.DetectedTestData{
				Name:       "expected_status",
				Value:      m[1],
				Category:   "expected_output",
				Usage:      "assertion",
				Confidence: "high",
				Source:     "inline_literal",
				SourceFile: sourceFile,
				Resolved:   true,
			})
		}
		// String values: .toBe('value') or .toEqual("value")
		strAssertRe := regexp.MustCompile(`^\s*\.\s*(?:not\s*\.\s*)?to(?:Be|Equal|StrictEqual|Contain|Match)\s*\(\s*['"]([^'"]+)['"]\s*\)`)
		if m := strAssertRe.FindStringSubmatch(rest); m != nil {
			items = append(items, models.DetectedTestData{
				Name:       "expected_value",
				Value:      m[1],
				Category:   "expected_output",
				Usage:      "assertion",
				Confidence: "high",
				Source:     "inline_literal",
				SourceFile: sourceFile,
				Resolved:   true,
			})
		}
	}

	return items
}

// extractBodyFields parses the argument section of an API call for data: { ... } blocks.
func extractBodyFields(items *[]models.DetectedTestData, callBody string, sourceFile string) {
	dataIdx := strings.Index(callBody, "data:")
	if dataIdx < 0 {
		dataIdx = strings.Index(callBody, "data :")
	}
	if dataIdx < 0 {
		return
	}

	// Find the { after data:
	rest := callBody[dataIdx+5:]
	braceStart := strings.Index(rest, "{")
	if braceStart < 0 {
		return
	}

	// Find matching }
	depth := 1
	end := braceStart + 1
	for end < len(rest) && depth > 0 {
		if rest[end] == '{' {
			depth++
		} else if rest[end] == '}' {
			depth--
		}
		end++
	}
	if depth != 0 {
		return
	}

	bodyStr := rest[braceStart:end]
	fields := parseJSObjectFields(bodyStr)
	for fieldName, fieldValue := range fields {
		conf := "high"
		resolved := true
		expr := ""
		if strings.HasPrefix(fieldValue, "${") || strings.Contains(fieldValue, "process.env") {
			conf = "medium"
			resolved = false
			expr = fieldValue
		}
		if strings.Contains(fieldValue, "(") && strings.Contains(fieldValue, ")") {
			conf = "low"
			resolved = false
			expr = fieldValue
		}
		*items = append(*items, models.DetectedTestData{
			Name:       fieldName,
			Value:      fieldValue,
			Category:   "test_input",
			Usage:      "request_body",
			Confidence: conf,
			Source:     "payload_field",
			SourceFile: sourceFile,
			Resolved:   resolved,
			Expression: expr,
		})
	}
}

// findMatchingParen finds the matching closing ) for an opening ( at position pos.
func findMatchingParen(s string, pos int) int {
	if pos >= len(s) || s[pos] != '(' {
		return -1
	}
	depth := 1
	for i := pos + 1; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// --- Helper functions ---

// parseJSObjectFields extracts key-value pairs from a JS object literal string.
// Input: `{ name: 'John', email: "test@example.com", age: 25 }`
// Returns: map[name:John email:test@example.com age:25]
func parseJSObjectFields(body string) map[string]string {
	fields := make(map[string]string)
	body = strings.TrimSpace(body)
	if len(body) < 2 {
		return fields
	}
	// Strip outer braces
	if body[0] == '{' {
		body = body[1:]
	}
	if len(body) > 0 && body[len(body)-1] == '}' {
		body = body[:len(body)-1]
	}

	// Simple field extraction: key: 'value' or key: "value" or key: number
	fieldRe := regexp.MustCompile(`['"]?(\w+)['"]?\s*:\s*(?:'([^']*)'|"([^"]*)"|` + "`([^`]*)`" + `|(\d+(?:\.\d+)?)|(\w[\w.]*(?:\([^)]*\))?))`)
	for _, m := range fieldRe.FindAllStringSubmatch(body, -1) {
		name := m[1]
		// Pick first non-empty capture group for value
		value := ""
		for _, g := range m[2:] {
			if g != "" {
				value = g
				break
			}
		}
		if name != "" {
			fields[name] = value
		}
	}
	return fields
}

// inferFieldName derives a readable field name from a selector or target.
func inferFieldName(selector, target string) string {
	// Try to extract from common patterns
	// [data-testid="email-input"] → email-input
	testIdRe := regexp.MustCompile(`data-testid=["']([^"']+)["']`)
	if m := testIdRe.FindStringSubmatch(selector); m != nil {
		return sanitizeFieldName(m[1])
	}
	// #email or #password → email, password
	idRe := regexp.MustCompile(`#([\w-]+)`)
	if m := idRe.FindStringSubmatch(selector); m != nil {
		return sanitizeFieldName(m[1])
	}
	// [name="email"] → email
	nameAttrRe := regexp.MustCompile(`\[name=["']([^"']+)["']\]`)
	if m := nameAttrRe.FindStringSubmatch(selector); m != nil {
		return sanitizeFieldName(m[1])
	}
	// [placeholder="Enter email"] → enter_email
	placeholderRe := regexp.MustCompile(`\[placeholder=["']([^"']+)["']\]`)
	if m := placeholderRe.FindStringSubmatch(selector); m != nil {
		return sanitizeFieldName(m[1])
	}
	// getByLabel, getByPlaceholder: target often has the label text
	if target != "" {
		// Remove quotes
		t := strings.Trim(target, `"'`)
		if t != "" && len(t) < 40 {
			return sanitizeFieldName(t)
		}
	}
	return "input_value"
}

// inferAssertName derives a name from an assertion description.
func inferAssertName(description, target string) string {
	desc := strings.ToLower(description)

	// "Assert POST /api/users .status() toBe: 200" → api_status
	if strings.Contains(desc, "assert") && strings.Contains(desc, "status") {
		return "expected_status"
	}
	if strings.Contains(desc, "assert") && strings.Contains(desc, "url") {
		return "expected_url"
	}
	if strings.Contains(desc, "assert") && strings.Contains(desc, "title") {
		return "expected_title"
	}
	if strings.Contains(desc, "assert") && strings.Contains(desc, "text") {
		return "expected_text"
	}
	if strings.Contains(desc, "assert") && strings.Contains(desc, "visible") {
		return "expected_visible"
	}

	// API assertion: target is "POST /api/users"
	if target != "" && len(target) < 50 {
		return "expected_" + sanitizeFieldName(target)
	}
	return "expected_value"
}

// sanitizeFieldName converts a human-readable label into a snake_case identifier.
func sanitizeFieldName(s string) string {
	s = strings.ToLower(s)
	// Replace non-alphanumeric with underscore
	re := regexp.MustCompile(`[^a-z0-9]+`)
	s = re.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return "field"
	}
	// Truncate very long names
	if len(s) > 30 {
		s = s[:30]
	}
	return s
}

// classifyConstantCategory guesses the category of a constant from its name and value.
func classifyConstantCategory(name, value string) string {
	lower := strings.ToLower(name)
	// URL-like constants are runtime config
	if strings.Contains(lower, "url") || strings.Contains(lower, "endpoint") ||
		strings.Contains(lower, "host") || strings.Contains(lower, "base") {
		return "runtime_config"
	}
	// Auth-related constants
	if strings.Contains(lower, "token") || strings.Contains(lower, "key") ||
		strings.Contains(lower, "secret") || strings.Contains(lower, "password") ||
		strings.Contains(lower, "auth") {
		return "runtime_config"
	}
	// If value looks like a URL
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		return "runtime_config"
	}
	// Everything else is test input data
	return "test_input"
}

// isAuthRelatedHeader returns true for headers that carry auth/secret data.
func isAuthRelatedHeader(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "authorization") ||
		strings.Contains(lower, "auth") ||
		strings.Contains(lower, "token") ||
		strings.Contains(lower, "api-key") ||
		strings.Contains(lower, "apikey") ||
		strings.Contains(lower, "x-api-key")
}

// isPlaywrightCall returns true for Playwright API methods commonly used in assignments.
func isPlaywrightCall(funcName string) bool {
	pw := map[string]bool{
		"chromium": true, "firefox": true, "webkit": true,
		"newPage": true, "newContext": true, "launch": true,
		"request": true, "test": true, "expect": true,
		"page": true, "browser": true, "context": true,
		"describe": true, "beforeEach": true, "afterEach": true,
		"beforeAll": true, "afterAll": true, "setTimeout": true,
		"setInterval": true, "clearTimeout": true, "clearInterval": true,
	}
	return pw[funcName]
}

// looksLikeDataFactory heuristically checks if a function name suggests data generation.
func looksLikeDataFactory(name string) bool {
	lower := strings.ToLower(name)
	prefixes := []string{"create", "generate", "build", "make", "get", "fetch", "load", "seed", "setup", "init", "prepare"}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	suffixes := []string{"factory", "fixture", "data", "payload", "mock"}
	for _, s := range suffixes {
		if strings.HasSuffix(lower, s) || strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

// testUsesData checks if a test case uses a particular detected data item.
func testUsesData(tc ParsedTestCase, item models.DetectedTestData) bool {
	for _, step := range tc.Steps {
		// Check if value appears in any step field
		if item.Value != "" {
			if strings.Contains(step.Value, item.Value) || strings.Contains(step.URL, item.Value) ||
				strings.Contains(step.Target, item.Value) || strings.Contains(step.Description, item.Value) {
				return true
			}
		}
		// Check if the expression appears
		if item.Expression != "" {
			if strings.Contains(step.Value, item.Expression) || strings.Contains(step.URL, item.Expression) {
				return true
			}
		}
	}
	return false
}

// deduplicateTestData removes duplicate entries based on category+name+value.
func deduplicateTestData(items []models.DetectedTestData) []models.DetectedTestData {
	seen := make(map[string]bool)
	var result []models.DetectedTestData
	for _, item := range items {
		key := item.Category + ":" + item.Name + ":" + item.Value
		if !seen[key] {
			seen[key] = true
			result = append(result, item)
		}
	}
	return result
}

// appendUnique appends a string to a slice only if not already present.
func appendUnique(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

// buildSummary computes aggregate counts from a list of detected test data items.
func buildSummary(items []models.DetectedTestData) models.TestDataSummary {
	s := models.TestDataSummary{TotalItems: len(items)}
	for _, item := range items {
		switch item.Category {
		case "runtime_config":
			s.RuntimeConfig++
		case "test_input":
			s.TestInputs++
		case "ui_input":
			s.UIInputs++
		case "expected_output":
			s.ExpectedValues++
		case "constant":
			s.Constants++
		}
		if !item.Resolved {
			s.Unresolved++
		}
		switch item.Confidence {
		case "high":
			s.HighConfidence++
		case "medium":
			s.MedConfidence++
		case "low":
			s.LowConfidence++
		}
	}
	return s
}
