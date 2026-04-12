package parser

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ParsedSuite represents a parsed test suite from a Playwright script
type ParsedSuite struct {
	Name         string
	SourceFile   string
	BaseURL      string // API base URL from test.use({ baseURL: ... })
	TestCases    []ParsedTestCase
	DetectedData []models.DetectedTestData // Test data detected during import
}

// ParsedTestCase represents a parsed test case with steps
type ParsedTestCase struct {
	Name        string
	Description string
	Priority    string
	Tags        []string
	TestType    string // e2e, auth, crud, negative, critical, smoke
	SourceFile  string
	SourceLine  int
	Steps       []models.TestStep
}

// locatorInfo stores resolved Playwright locator info for variable tracking
type locatorInfo struct {
	method       string // getByTestId, getByRole, getByPlaceholder, etc.
	value        string // primary argument
	selector     string // resolved CSS/XPath selector
	selectorType string
	nameOpt      string // for getByRole with { name: '...' }
}

// apiVarInfo tracks a variable holding an API response
type apiVarInfo struct {
	method string // post, get, put, delete, patch
	url    string // request URL or template
}

// parseContext holds variable resolution info for a test body
type parseContext struct {
	locators       map[string]locatorInfo // varName -> locator info
	arrays         map[string][]string    // constName -> array values
	consts         map[string]string      // constName -> single value
	apiVars        map[string]apiVarInfo  // varName -> API response info
	helpers        map[string]string      // funcName -> function body
	apiBaseURL     string                 // from test.use({ baseURL: '...' })
	defaultHeaders map[string]string      // from test.use({ extraHTTPHeaders: {...} })
}

// ParsePlaywrightScript parses a Playwright test file into structured test suites and cases.
func ParsePlaywrightScript(content string, filename string) ([]ParsedSuite, error) {
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("empty script content")
	}

	// Build file-level context for constants/arrays declared at file scope
	fileCtx := buildParseContext(content)

	suites := extractDescribeBlocks(content, &fileCtx)
	if len(suites) == 0 {
		tests := extractTestBlocks(content, &fileCtx)
		if len(tests) == 0 {
			return nil, fmt.Errorf("no test cases found in script")
		}
		suiteName := filename
		for _, suffix := range []string{".spec.ts", ".test.ts", ".spec.js", ".test.js", ".ts", ".js"} {
			suiteName = strings.TrimSuffix(suiteName, suffix)
		}
		if suiteName == "" {
			suiteName = "Imported Tests"
		}
		suites = []ParsedSuite{{Name: suiteName, TestCases: tests}}
	}

	// Enrich all test cases with auto-tags, test type, and source info
	for si := range suites {
		suites[si].SourceFile = filename
		// Propagate API base URL from test.use({ baseURL }) to suite
		if fileCtx.apiBaseURL != "" && suites[si].BaseURL == "" {
			suites[si].BaseURL = fileCtx.apiBaseURL
		}
		for ti := range suites[si].TestCases {
			tc := &suites[si].TestCases[ti]
			tc.SourceFile = filename
			if tc.Tags == nil {
				tc.Tags = autoTagTestCase(tc.Name, suites[si].Name)
			}
			// Classify based on step content: replayable, api, or component
			classification := classifyTestCase(tc.Steps)
			if classification == "component" {
				tc.TestType = "component"
			} else if classification == "api" {
				tc.TestType = "api"
			} else if tc.TestType == "" {
				tc.TestType = detectTestType(tc.Name, suites[si].Name)
			}
			if tc.Priority == "" || tc.Priority == "medium" {
				tc.Priority = detectPriority(tc.Name, tc.Tags)
			}
			// Compute source line number from the test name in content
			tc.SourceLine = findTestLineNumber(content, tc.Name)
		}
	}

	// Detect test data for each suite
	for si := range suites {
		suites[si].DetectedData = DetectTestData(&suites[si], &fileCtx, content)
	}

	return suites, nil
}

// autoTagTestCase generates tags based on test name and suite name patterns.
func autoTagTestCase(testName, suiteName string) []string {
	combined := strings.ToLower(testName + " " + suiteName)
	var tags []string
	seen := map[string]bool{}

	tagPatterns := []struct {
		patterns []string
		tag      string
	}{
		{[]string{"login", "signin", "sign in", "sign-in", "signup", "sign up", "sign-up", "auth", "credential", "password", "username", "email", "logout", "log out"}, "auth"},
		{[]string{"checkout", "payment", "purchase", "order", "billing", "shipping"}, "checkout"},
		{[]string{"cart", "basket", "add to cart", "remove from cart"}, "cart"},
		{[]string{"search", "filter", "sort", "query"}, "search"},
		{[]string{"navigation", "navigate", "menu", "sidebar", "header", "footer", "breadcrumb"}, "navigation"},
		{[]string{"form", "input", "submit", "validation", "required", "field"}, "form"},
		{[]string{"api", "endpoint", "request", "response"}, "api"},
		{[]string{"upload", "download", "file", "image", "attachment"}, "file"},
		{[]string{"profile", "account", "settings", "preferences"}, "account"},
		{[]string{"admin", "dashboard", "management"}, "admin"},
		{[]string{"register", "registration"}, "registration"},
		{[]string{"invalid", "error", "fail", "wrong", "incorrect", "bad", "reject", "denied", "unauthorized"}, "negative"},
		{[]string{"smoke", "basic", "sanity", "happy path"}, "smoke"},
		{[]string{"critical", "essential", "important"}, "critical"},
		{[]string{"add", "create", "update", "edit", "delete", "remove"}, "crud"},
		{[]string{"modal", "dialog", "popup", "toast", "notification"}, "ui"},
		{[]string{"table", "list", "grid", "pagination"}, "data-display"},
		{[]string{"responsive", "mobile", "desktop", "tablet"}, "responsive"},
	}

	for _, tp := range tagPatterns {
		for _, p := range tp.patterns {
			if strings.Contains(combined, p) && !seen[tp.tag] {
				tags = append(tags, tp.tag)
				seen[tp.tag] = true
				break
			}
		}
	}

	if len(tags) == 0 {
		tags = append(tags, "e2e")
	}
	return tags
}

// detectTestType determines the test type from name patterns.
func detectTestType(testName, suiteName string) string {
	combined := strings.ToLower(testName + " " + suiteName)

	typePatterns := []struct {
		patterns []string
		testType string
	}{
		{[]string{"invalid", "error", "fail", "wrong", "incorrect", "bad", "cannot", "should not", "denied", "reject"}, "negative"},
		{[]string{"login", "signin", "sign in", "signup", "sign up", "auth", "credential", "logout"}, "auth"},
		{[]string{"checkout", "purchase", "payment", "order"}, "critical"},
		{[]string{"add", "create", "update", "edit", "delete", "remove", "modify"}, "crud"},
		{[]string{"smoke", "basic", "sanity", "happy path"}, "smoke"},
		{[]string{"api", "endpoint", "request"}, "api"},
	}

	for _, tp := range typePatterns {
		for _, p := range tp.patterns {
			if strings.Contains(combined, p) {
				return tp.testType
			}
		}
	}
	return "e2e"
}

// detectPriority determines test priority from name and tags.
func detectPriority(testName string, tags []string) string {
	name := strings.ToLower(testName)
	for _, t := range tags {
		if t == "critical" || t == "checkout" {
			return "critical"
		}
	}
	if strings.Contains(name, "critical") || strings.Contains(name, "checkout") || strings.Contains(name, "payment") {
		return "critical"
	}
	if strings.Contains(name, "smoke") || strings.Contains(name, "login") || strings.Contains(name, "basic") {
		return "high"
	}
	for _, t := range tags {
		if t == "negative" {
			return "medium"
		}
	}
	return "medium"
}

// classifyTestCase determines if a test case is replayable, an API test, or a reusable component.
// Returns "replayable" for UI tests, "api" for API-only tests, "component" otherwise.
func classifyTestCase(steps []models.TestStep) string {
	hasAPI := false
	for _, s := range steps {
		switch s.Type {
		case "navigate":
			return "replayable"
		case "click", "fill", "type", "select", "hover", "scroll", "dblclick",
			"check", "uncheck", "press", "press_key", "upload", "drag", "screenshot":
			return "replayable"
		}
		switch s.Action {
		case "click", "fill", "type", "select", "hover", "scroll", "dblclick",
			"check", "uncheck", "press", "press_key", "selectOption", "pressSequentially",
			"goto", "navigate", "upload", "drag", "screenshot":
			return "replayable"
		case "api_post", "api_get", "api_put", "api_delete", "api_patch":
			hasAPI = true
		}
	}
	if hasAPI {
		return "api"
	}
	return "component"
}

// findTestLineNumber finds the 1-based line number of a test declaration.
func findTestLineNumber(content, testName string) int {
	lines := strings.Split(content, "\n")
	// Escape special regex chars in testName for safe matching
	escaped := regexp.QuoteMeta(testName)
	testRe := regexp.MustCompile(`(?:test|it)\s*\(\s*['"\x60]` + escaped + `['"\x60]`)
	for i, line := range lines {
		if testRe.MatchString(line) {
			return i + 1
		}
	}
	return 0
}

// extractQuotedString finds a quoted string starting at position `from` in `s`.
// It looks for the next quote character (' " `) and extracts the string within.
// Returns the extracted string and the position after the closing quote, or -1 if not found.
func extractQuotedString(s string, from int) (string, int) {
	// Skip whitespace
	i := from
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) {
		return "", -1
	}
	q := s[i]
	if q != '\'' && q != '"' && q != '`' {
		return "", -1
	}
	i++ // skip opening quote
	start := i
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == q {
			return s[start:i], i + 1
		}
		i++
	}
	return "", -1
}

func extractDescribeBlocks(content string, fileCtx *parseContext) []ParsedSuite {
	// Find test.describe( or describe( patterns
	describeRe := regexp.MustCompile(`(?:test\.)?describe\s*\(`)
	locs := describeRe.FindAllStringIndex(content, -1)
	if len(locs) == 0 {
		return nil
	}

	// Determine describe block body ranges to exclude nested beforeEach
	var describeRanges [][2]int
	for i, loc := range locs {
		pp := loc[1] - 1
		_, aq := extractQuotedString(content, pp+1)
		if aq < 0 {
			continue
		}
		bs := findArrowBodyBrace(content, aq)
		if bs < 0 {
			continue
		}
		be := findMatchingBrace(content, bs)
		if be < 0 {
			if i+1 < len(locs) {
				be = locs[i+1][0]
			} else {
				be = len(content)
			}
		}
		describeRanges = append(describeRanges, [2]int{bs, be})
	}

	// Extract only file-level beforeEach (outside any describe block body)
	fileLevelBeforeEach := extractFileLevelBeforeEachSteps(content, fileCtx, describeRanges)

	var suites []ParsedSuite
	for i, loc := range locs {
		// Extract suite name from the quoted string after the opening paren
		parenPos := loc[1] - 1 // position of '('
		name, afterQuote := extractQuotedString(content, parenPos+1)
		if afterQuote < 0 || name == "" {
			continue
		}

		bodyStart := findArrowBodyBrace(content, afterQuote)
		if bodyStart < 0 {
			continue
		}
		bodyEnd := findMatchingBrace(content, bodyStart)
		if bodyEnd < 0 {
			if i+1 < len(locs) {
				bodyEnd = locs[i+1][0]
			} else {
				bodyEnd = len(content)
			}
		}
		body := content[bodyStart:bodyEnd]
		tests := extractTestBlocksWithParent(body, fileCtx, fileLevelBeforeEach)
		if len(tests) > 0 {
			suites = append(suites, ParsedSuite{Name: name, TestCases: tests})
		}
	}
	return suites
}

func extractTestBlocks(content string, fileCtx *parseContext) []ParsedTestCase {
	return extractTestBlocksWithParent(content, fileCtx, nil)
}

func extractTestBlocksWithParent(content string, fileCtx *parseContext, parentBeforeEach []models.TestStep) []ParsedTestCase {
	// Extract local beforeEach steps to prepend to each test
	localBeforeEach := extractBeforeEachSteps(content, fileCtx)

	// Combine: file-level (parent) beforeEach first, then local beforeEach
	var beforeEachSteps []models.TestStep
	beforeEachSteps = append(beforeEachSteps, parentBeforeEach...)
	beforeEachSteps = append(beforeEachSteps, localBeforeEach...)

	// Find test( or it( patterns — but not test.describe(
	testRe := regexp.MustCompile(`(?:^|[^.])(?:test|it)\s*\(`)
	locs := testRe.FindAllStringIndex(content, -1)

	var tests []ParsedTestCase
	for i, loc := range locs {
		// Skip if this matches test.beforeEach, test.afterEach, test.describe, etc.
		matchStr := content[loc[0]:loc[1]]
		// Check if the full context reveals a hook/describe
		lineStart := loc[0]
		for lineStart > 0 && content[lineStart-1] != '\n' {
			lineStart--
		}
		lineEnd := loc[1]
		for lineEnd < len(content) && content[lineEnd] != '\n' {
			lineEnd++
		}
		fullLine := strings.TrimSpace(content[lineStart:lineEnd])
		if strings.Contains(fullLine, ".beforeEach") || strings.Contains(fullLine, ".afterEach") ||
			strings.Contains(fullLine, ".beforeAll") || strings.Contains(fullLine, ".afterAll") {
			continue
		}

		// Find the actual '(' in the match
		parenIdx := strings.LastIndex(matchStr, "(")
		parenPos := loc[0] + parenIdx

		name, afterQuote := extractQuotedString(content, parenPos+1)
		if afterQuote < 0 || name == "" {
			continue
		}

		bodyStart := findArrowBodyBrace(content, afterQuote)
		if bodyStart < 0 {
			continue
		}
		bodyEnd := findMatchingBrace(content, bodyStart)
		if bodyEnd < 0 {
			if i+1 < len(locs) {
				bodyEnd = locs[i+1][0]
			} else {
				bodyEnd = len(content)
			}
		}
		body := content[bodyStart:bodyEnd]
		body = expandBody(body, fileCtx)
		steps := parseStepsFromBodyWithFileCtx(body, fileCtx)

		// Prepend beforeEach steps with renumbered step numbers
		if len(beforeEachSteps) > 0 {
			var allSteps []models.TestStep
			for _, s := range beforeEachSteps {
				clone := s
				allSteps = append(allSteps, clone)
			}
			allSteps = append(allSteps, steps...)
			// Renumber all steps
			for idx := range allSteps {
				allSteps[idx].StepNumber = idx + 1
			}
			steps = allSteps
		}

		tests = append(tests, ParsedTestCase{
			Name:        name,
			Description: fmt.Sprintf("Imported from Playwright: %s", name),
			Priority:    "medium",
			Steps:       steps,
		})
	}
	return tests
}

// extractBeforeEachSteps finds beforeEach blocks and extracts their steps.
func extractBeforeEachSteps(content string, fileCtx *parseContext) []models.TestStep {
	beforeRe := regexp.MustCompile(`(?:test\.)?beforeEach\s*\(`)
	locs := beforeRe.FindAllStringIndex(content, -1)
	if len(locs) == 0 {
		return nil
	}

	var allSteps []models.TestStep
	for _, loc := range locs {
		bodyStart := findArrowBodyBrace(content, loc[1])
		if bodyStart < 0 {
			continue
		}
		bodyEnd := findMatchingBrace(content, bodyStart)
		if bodyEnd < 0 {
			continue
		}
		body := content[bodyStart:bodyEnd]
		body = expandBody(body, fileCtx)
		steps := parseStepsFromBodyWithFileCtx(body, fileCtx)
		allSteps = append(allSteps, steps...)
	}
	return allSteps
}

// extractFileLevelBeforeEachSteps extracts only beforeEach blocks at file scope,
// skipping those nested inside describe block bodies.
func extractFileLevelBeforeEachSteps(content string, fileCtx *parseContext, excludeRanges [][2]int) []models.TestStep {
	beforeRe := regexp.MustCompile(`(?:test\.)?beforeEach\s*\(`)
	locs := beforeRe.FindAllStringIndex(content, -1)
	if len(locs) == 0 {
		return nil
	}

	var allSteps []models.TestStep
	for _, loc := range locs {
		// Skip if this beforeEach is inside any describe block body
		nested := false
		for _, r := range excludeRanges {
			if loc[0] >= r[0] && loc[0] <= r[1] {
				nested = true
				break
			}
		}
		if nested {
			continue
		}
		bodyStart := findArrowBodyBrace(content, loc[1])
		if bodyStart < 0 {
			continue
		}
		bodyEnd := findMatchingBrace(content, bodyStart)
		if bodyEnd < 0 {
			continue
		}
		body := content[bodyStart:bodyEnd]
		body = expandBody(body, fileCtx)
		steps := parseStepsFromBodyWithFileCtx(body, fileCtx)
		allSteps = append(allSteps, steps...)
	}
	return allSteps
}

func parseStepsFromBody(body string) []models.TestStep {
	return parseStepsFromBodyWithFileCtx(body, nil)
}

func parseStepsFromBodyWithFileCtx(body string, fileCtx *parseContext) []models.TestStep {
	ctx := buildParseContext(body)
	// Merge file-level context (body-level takes precedence)
	if fileCtx != nil {
		for k, v := range fileCtx.arrays {
			if _, exists := ctx.arrays[k]; !exists {
				ctx.arrays[k] = v
			}
		}
		for k, v := range fileCtx.consts {
			if _, exists := ctx.consts[k]; !exists {
				ctx.consts[k] = v
			}
		}
		for k, v := range fileCtx.locators {
			if _, exists := ctx.locators[k]; !exists {
				ctx.locators[k] = v
			}
		}
		for k, v := range fileCtx.apiVars {
			if _, exists := ctx.apiVars[k]; !exists {
				ctx.apiVars[k] = v
			}
		}
		for k, v := range fileCtx.helpers {
			if _, exists := ctx.helpers[k]; !exists {
				ctx.helpers[k] = v
			}
		}
		// Inherit API base URL and default headers from file scope
		if ctx.apiBaseURL == "" {
			ctx.apiBaseURL = fileCtx.apiBaseURL
		}
		if len(ctx.defaultHeaders) == 0 && len(fileCtx.defaultHeaders) > 0 {
			ctx.defaultHeaders = make(map[string]string)
			for k, v := range fileCtx.defaultHeaders {
				ctx.defaultHeaders[k] = v
			}
		}
	}
	var steps []models.TestStep
	stepNum := 1
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		step := parseLineWithContext(trimmed, stepNum, &ctx)
		if step != nil {
			steps = append(steps, *step)
			stepNum++
		}
	}
	return steps
}

// buildParseContext scans the body for variable declarations, const arrays, and const values.
func buildParseContext(body string) parseContext {
	ctx := parseContext{
		locators:       make(map[string]locatorInfo),
		arrays:         make(map[string][]string),
		consts:         make(map[string]string),
		apiVars:        make(map[string]apiVarInfo),
		helpers:        make(map[string]string),
		defaultHeaders: make(map[string]string),
	}

	// Extract test.use({ baseURL: '...' }) and extraHTTPHeaders from file scope
	testUseRe := regexp.MustCompile(`test\.use\s*\(\s*\{`)
	if m := testUseRe.FindStringIndex(body); m != nil {
		bracePos := m[1] - 1
		endBrace := findMatchingBrace(body, bracePos)
		if endBrace > 0 {
			useBlock := body[bracePos : endBrace+1]
			// Extract baseURL
			baseURLRe := regexp.MustCompile(`baseURL\s*:\s*['"]([^'"]+)['"]`)
			if bm := baseURLRe.FindStringSubmatch(useBlock); bm != nil {
				ctx.apiBaseURL = bm[1]
			}
			// Extract extraHTTPHeaders
			headersIdx := strings.Index(useBlock, "extraHTTPHeaders")
			if headersIdx >= 0 {
				hdrBrace := strings.Index(useBlock[headersIdx:], "{")
				if hdrBrace >= 0 {
					hdrStart := headersIdx + hdrBrace
					hdrEnd := findMatchingBrace(useBlock, hdrStart)
					if hdrEnd > 0 {
						hdrBlock := useBlock[hdrStart : hdrEnd+1]
						for k, v := range parseHeaderBlock(hdrBlock) {
							ctx.defaultHeaders[k] = v
						}
					}
				}
			}
		}
	}

	// Extract helper function declarations: (export) (async) function name(...) { ... }
	helperRe := regexp.MustCompile(`(?:export\s+)?(?:async\s+)?function\s+(\w+)\s*\([^)]*\)(?:\s*:\s*[^{]*)?\s*\{`)
	for _, m := range helperRe.FindAllStringSubmatchIndex(body, -1) {
		name := body[m[2]:m[3]]
		braceIdx := strings.Index(body[m[0]:], "{")
		if braceIdx < 0 {
			continue
		}
		bracePos := m[0] + braceIdx
		endBrace := findMatchingBrace(body, bracePos)
		if endBrace < 0 {
			continue
		}
		ctx.helpers[name] = body[bracePos+1 : endBrace]
	}

	// Extract multi-line const arrays from the full body first
	arrayRe := regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*\[`)
	for _, m := range arrayRe.FindAllStringSubmatchIndex(body, -1) {
		arrName := body[m[2]:m[3]]
		bracketPos := m[1] - 1 // position of [
		// Find matching ]
		depth := 1
		end := bracketPos + 1
		for end < len(body) && depth > 0 {
			if body[end] == '[' {
				depth++
			} else if body[end] == ']' {
				depth--
			}
			end++
		}
		// Normalize whitespace (handle multi-line arrays)
		arrContent := strings.Join(strings.Fields(body[bracketPos:end]), " ")
		// Extract all quoted strings from the array content
		var values []string
		pos := 1 // skip [
		for pos < len(arrContent) {
			val, nextPos := extractQuotedString(arrContent, pos)
			if nextPos < 0 {
				break
			}
			values = append(values, val)
			pos = nextPos
			for pos < len(arrContent) && arrContent[pos] != ',' && arrContent[pos] != ']' {
				pos++
			}
			if pos < len(arrContent) && arrContent[pos] == ',' {
				pos++
			}
		}
		if len(values) > 0 {
			ctx.arrays[arrName] = values
		}
	}

	lines := strings.Split(body, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Match: const/let/var VARNAME = page.getByXxx(...)
		varLocRe := regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*(?:page|this\.page)\.(getByRole|getByText|getByTestId|getByLabel|getByPlaceholder)\s*\(`)
		if m := varLocRe.FindStringSubmatchIndex(trimmed); m != nil {
			varName := trimmed[m[2]:m[3]]
			method := trimmed[m[4]:m[5]]
			value, afterQ := extractQuotedString(trimmed, m[1])
			if value != "" {
				nameOpt := ""
				if method == "getByRole" && afterQ >= 0 {
					nameOpt = extractRoleNameOption(trimmed[afterQ:])
				}
				sel := resolvePlaywrightSelector(method, value)
				if nameOpt != "" {
					sel = resolveRoleSelectorWithName(value, nameOpt)
				}
				sType := "css"
				switch method {
				case "getByRole":
					sType = "role"
				case "getByTestId":
					sType = "testid"
				case "getByText":
					sType = "text"
				}
				ctx.locators[varName] = locatorInfo{
					method: method, value: value, selector: sel,
					selectorType: sType, nameOpt: nameOpt,
				}
			}
			continue
		}

		// Match: const/let/var VARNAME = page.locator('selector')
		varLocCssRe := regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*(?:page|this\.page)\.locator\s*\(`)
		if m := varLocCssRe.FindStringSubmatchIndex(trimmed); m != nil {
			varName := trimmed[m[2]:m[3]]
			selector, _ := extractQuotedString(trimmed, m[1])
			if selector != "" {
				ctx.locators[varName] = locatorInfo{
					method: "locator", value: selector, selector: selector,
					selectorType: guessSelectorType(selector),
				}
			}
			continue
		}

		// Match: const VARNAME = 'value' or "value"
		constRe := regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*['"]`)
		if m := constRe.FindStringSubmatchIndex(trimmed); m != nil {
			varName := trimmed[m[2]:m[3]]
			eqIdx := strings.Index(trimmed[m[3]:], "=")
			if eqIdx >= 0 {
				val, _ := extractQuotedString(trimmed, m[3]+eqIdx+1)
				if val != "" {
					ctx.consts[varName] = val
				}
			}
		}
	}
	return ctx
}

// expandBody inlines helper function calls and unrolls for...of loops in a body.
// This turns e.g. `await createDefaultTodos(page)` into the helper's inline body,
// and expands `for (const item of TODO_ITEMS) { ... }` into individual iterations.
func expandBody(body string, ctx *parseContext) string {
	if ctx == nil || len(ctx.helpers) == 0 && len(ctx.arrays) == 0 {
		return body
	}

	// Phase 1: Inline helper function calls
	callRe := regexp.MustCompile(`^\s*(?:await\s+)?(\w+)\s*\(`)
	skipWords := map[string]bool{
		"if": true, "for": true, "while": true, "return": true,
		"switch": true, "catch": true, "throw": true, "new": true,
		"expect": true, "console": true, "require": true, "import": true,
	}
	lines := strings.Split(body, "\n")
	var expanded []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if m := callRe.FindStringSubmatch(trimmed); m != nil {
			funcName := m[1]
			if !skipWords[funcName] {
				if helperBody, ok := ctx.helpers[funcName]; ok {
					expanded = append(expanded, strings.Split(helperBody, "\n")...)
					continue
				}
			}
		}
		expanded = append(expanded, line)
	}

	// Phase 2: Unroll for...of loops
	return unrollForOfLoops(strings.Join(expanded, "\n"), ctx)
}

// unrollForOfLoops expands `for (const/let/var X of ARRAY) { ... }` into individual iterations,
// substituting the loop variable with each array value.
func unrollForOfLoops(body string, ctx *parseContext) string {
	forOfRe := regexp.MustCompile(`for\s*\(\s*(?:const|let|var)\s+(\w+)\s+of\s+(\w+)\s*\)\s*\{`)

	for iterations := 0; iterations < 10; iterations++ {
		loc := forOfRe.FindStringSubmatchIndex(body)
		if loc == nil {
			break
		}

		loopVar := body[loc[2]:loc[3]]
		arrayName := body[loc[4]:loc[5]]

		// The opening { is the last char matched
		braceStart := loc[1] - 1
		braceEnd := findMatchingBrace(body, braceStart)
		if braceEnd < 0 {
			break
		}

		loopBody := body[braceStart+1 : braceEnd]

		values, ok := ctx.arrays[arrayName]
		if !ok {
			// Can't unroll — remove the for wrapper and keep body once
			body = body[:loc[0]] + loopBody + body[braceEnd+1:]
			continue
		}

		// Unroll: substitute loop variable with each value
		wordRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(loopVar) + `\b`)
		var unrolled strings.Builder
		for _, val := range values {
			iteration := wordRe.ReplaceAllString(loopBody, `'`+val+`'`)
			unrolled.WriteString(iteration)
			unrolled.WriteString("\n")
		}

		body = body[:loc[0]] + unrolled.String() + body[braceEnd+1:]
	}

	return body
}

// resolveValueRef resolves a value that may be a constant/array reference.
func resolveValueRef(raw string, ctx *parseContext) string {
	raw = strings.TrimSpace(raw)
	// Check for ARRAY[N] pattern
	arrRe := regexp.MustCompile(`^(\w+)\[(\d+)\]$`)
	if m := arrRe.FindStringSubmatch(raw); m != nil {
		arrName := m[1]
		idx, err := strconv.Atoi(m[2])
		if err == nil {
			if arr, ok := ctx.arrays[arrName]; ok && idx < len(arr) {
				return arr[idx]
			}
		}
		return ""
	}
	// Check for simple CONST reference
	if val, ok := ctx.consts[raw]; ok {
		return val
	}
	return ""
}

// parseLineWithContext tries context-aware parsing first, then falls back to standard parseLine.
func parseLineWithContext(line string, stepNum int, ctx *parseContext) *models.TestStep {
	// Try network routing pattern matching first
	if step := matchNetworkRouting(line); step != nil {
		step.StepNumber = stepNum
		return step
	}
	// Try variable-based action matching first
	if step := matchVarAction(line, ctx); step != nil {
		step.StepNumber = stepNum
		return step
	}
	// Try API request matching (request.post/get/put/delete) and track response vars
	if step := matchAPIRequest(line, ctx); step != nil {
		step.StepNumber = stepNum
		return step
	}
	// Try assert with variable context (locators + API vars)
	if step := matchAssertWithContext(line, ctx); step != nil {
		step.StepNumber = stepNum
		return step
	}
	// Try page navigation actions (goBack, reload)
	if step := matchPageAction(line); step != nil {
		step.StepNumber = stepNum
		return step
	}
	// Fall through to standard line parsing
	return parseLine(line, stepNum)
}

// matchVarAction handles lines like: varName.fill('value'), varName.click(), varName.press('Enter'),
// varName.check(), varName.getByRole('checkbox').check(), etc.
func matchVarAction(line string, ctx *parseContext) *models.TestStep {
	if len(ctx.locators) == 0 {
		return nil
	}
	// Match: VARNAME.action( or VARNAME.getByXxx(...).action(
	varActionRe := regexp.MustCompile(`(?:await\s+)?(\w+)\.(fill|click|press|check|uncheck|dblclick|hover|selectOption|type|pressSequentially|getByRole|getByText|getByTestId|getByLabel|getByPlaceholder)\s*\(`)
	m := varActionRe.FindStringSubmatchIndex(line)
	if m == nil {
		return nil
	}
	varName := line[m[2]:m[3]]
	action := line[m[4]:m[5]]

	loc, ok := ctx.locators[varName]
	if !ok {
		return nil
	}

	selector := loc.selector
	selectorType := loc.selectorType
	target := loc.value
	if loc.nameOpt != "" {
		target = fmt.Sprintf("%s \"%s\"", loc.value, loc.nameOpt)
	}

	// If the "action" is actually a sub-locator method, follow the chain
	if isLocatorMethod(action) {
		return matchVarChainAction(line, m, loc, ctx)
	}

	// Extract action argument
	actionArgStart := m[1] // end of match, just after '('
	actionArg, _ := extractQuotedString(line, actionArgStart)
	// Try resolving variable references for the argument
	if actionArg == "" {
		rawArg := extractRawArg(line, actionArgStart)
		actionArg = resolveValueRef(rawArg, ctx)
	}

	return buildActionStep(action, selector, selectorType, target, actionArg)
}

// matchVarChainAction follows chains like varName.getByRole('checkbox').check()
func matchVarChainAction(line string, m []int, parentLoc locatorInfo, ctx *parseContext) *models.TestStep {
	// The matched "action" is a locator method; we need to find the terminal action
	// Re-parse from after varName. to find the chain
	afterVarDot := m[4] // start of the method name
	subMethod := line[m[4]:m[5]]
	subValue, afterQ := extractQuotedString(line, m[1])
	if subValue == "" {
		return nil
	}

	nameOpt := ""
	if subMethod == "getByRole" && afterQ >= 0 {
		nameOpt = extractRoleNameOption(line[afterQ:])
	}

	// Resolve the sub-locator selector (use parent as context hint in description)
	var subSelector string
	if nameOpt != "" {
		subSelector = resolveRoleSelectorWithName(subValue, nameOpt)
	} else {
		subSelector = resolvePlaywrightSelector(subMethod, subValue)
	}
	_ = afterVarDot

	// Now find the terminal action after the sub-locator
	rest := line[m[1]:]
	// Skip past closing paren(s)
	parenDepth := 1
	i := 0
	for i < len(rest) && parenDepth > 0 {
		if rest[i] == '(' {
			parenDepth++
		} else if rest[i] == ')' {
			parenDepth--
		}
		i++
	}
	if i >= len(rest) {
		return nil
	}
	rest = rest[i:]

	// Find terminal .action(
	terminalAction, terminalArg := findTerminalAction(rest)
	if terminalAction == "" {
		return nil
	}

	sType := "css"
	if strings.HasPrefix(subSelector, "//") {
		sType = "xpath"
	}
	target := fmt.Sprintf("%s > %s", parentLoc.value, subValue)
	if nameOpt != "" {
		target = fmt.Sprintf("%s > %s \"%s\"", parentLoc.value, subValue, nameOpt)
	}

	return buildActionStep(terminalAction, subSelector, sType, target, terminalArg)
}

// matchPageAction handles page.goBack(), page.reload(), page.goForward()
// matchAPIRequest handles request.post/get/put/delete/patch calls.
// If the result is assigned to a variable, it tracks it in ctx.apiVars for later assertion matching.
func matchAPIRequest(line string, ctx *parseContext) *models.TestStep {
	// Match: [const/let/var VARNAME = ] [await] request.METHOD(url, { data: {...} })
	apiRe := regexp.MustCompile(`(?:(?:const|let|var)\s+(\w+)\s*=\s*)?(?:await\s+)?request\.(post|get|put|delete|patch|head)\s*\(`)
	m := apiRe.FindStringSubmatchIndex(line)
	if m == nil {
		return nil
	}

	varName := ""
	if m[2] >= 0 && m[3] >= 0 {
		varName = line[m[2]:m[3]]
	}
	method := line[m[4]:m[5]]

	// Extract URL argument (may be quoted string or template literal or expression)
	url := ""
	urlStart := m[1] // position after opening (
	// Try quoted string first
	if q, _ := extractQuotedString(line, urlStart); q != "" {
		url = q
	} else {
		// Try template literal `...` or expression up to comma/closing paren
		end := urlStart
		for end < len(line) && line[end] != ',' && line[end] != ')' {
			end++
		}
		raw := strings.TrimSpace(line[urlStart:end])
		// Strip backticks from template literal
		raw = strings.Trim(raw, "`")
		if raw != "" {
			url = raw
		}
	}

	// Resolve URL through consts if needed
	if ctx != nil && url != "" {
		resolved := resolveValueRef(url, ctx)
		if resolved != "" {
			url = resolved
		}
		// Resolve ${VAR} template literal expressions using known constants
		templateRe := regexp.MustCompile(`\$\{(\w+)\}`)
		url = templateRe.ReplaceAllStringFunc(url, func(match string) string {
			varN := match[2 : len(match)-1] // strip ${ and }
			if val, ok := ctx.consts[varN]; ok {
				return val
			}
			return match // leave unresolved vars as-is
		})
		// Prepend API base URL to relative paths
		if strings.HasPrefix(url, "/") && ctx.apiBaseURL != "" {
			url = strings.TrimRight(ctx.apiBaseURL, "/") + url
		}
	}

	// Extract request body from { data: {...} } if present
	body := ""
	dataIdx := strings.Index(line, "data:")
	if dataIdx >= 0 {
		// Find content between the braces after data:
		braceStart := strings.Index(line[dataIdx:], "{")
		if braceStart >= 0 {
			braceStart += dataIdx
			depth := 1
			end := braceStart + 1
			for end < len(line) && depth > 0 {
				if line[end] == '{' {
					depth++
				} else if line[end] == '}' {
					depth--
				}
				end++
			}
			body = strings.TrimSpace(line[braceStart:end])
		}
	}

	// Extract headers from { headers: {...} } if present
	headers := make(map[string]interface{})
	headersIdx := strings.Index(line, "headers:")
	if headersIdx >= 0 {
		braceStart := strings.Index(line[headersIdx:], "{")
		if braceStart >= 0 {
			braceStart += headersIdx
			depth := 1
			end := braceStart + 1
			for end < len(line) && depth > 0 {
				if line[end] == '{' {
					depth++
				} else if line[end] == '}' {
					depth--
				}
				end++
			}
			headersStr := strings.TrimSpace(line[braceStart:end])
			for k, v := range parseHeaderBlock(headersStr) {
				headers[k] = v
			}
		}
	}

	// Track the response variable for later assertion matching
	if varName != "" && ctx != nil {
		ctx.apiVars[varName] = apiVarInfo{method: method, url: url}
	}

	desc := fmt.Sprintf("API %s %s", strings.ToUpper(method), url)
	if body != "" {
		desc = fmt.Sprintf("API %s %s with body", strings.ToUpper(method), url)
	}

	step := &models.TestStep{
		Type:        "api",
		Action:      "api_" + method,
		Description: desc,
		URL:         url,
		Target:      fmt.Sprintf("%s %s", strings.ToUpper(method), url),
	}
	if body != "" {
		step.Value = body
	}
	if len(headers) > 0 || (ctx != nil && len(ctx.defaultHeaders) > 0) {
		merged := make(map[string]interface{})
		// Start with default headers from test.use({ extraHTTPHeaders })
		if ctx != nil {
			for k, v := range ctx.defaultHeaders {
				merged[k] = v
			}
		}
		// Per-request headers override defaults
		for k, v := range headers {
			merged[k] = v
		}
		step.Metadata = map[string]interface{}{
			"headers": merged,
		}
	}
	return step
}

// matchNetworkRouting detects Playwright network routing/interception patterns
// and produces structured metadata including resolved URL, route behavior, and
// confidence level.
func matchNetworkRouting(line string) *models.TestStep {
	// page.route(pattern, handler) or context.route(pattern, handler)
	routeRe := regexp.MustCompile(`(?:await\s+)?(?:page|context)\.route\s*\(\s*([^,]+)`)
	if m := routeRe.FindStringSubmatch(line); m != nil {
		raw := strings.TrimSpace(m[1])
		url := strings.Trim(raw, `"'`+"`")
		isResolved := strings.HasPrefix(url, "http") || strings.HasPrefix(url, "/") || strings.Contains(url, "*")
		alias := deriveRouteAliasGo(url)
		desc := "Intercept route: "
		if alias != "" {
			desc += alias
		} else {
			desc += url
		}
		meta := map[string]interface{}{
			"network_action":     "set_route_handler",
			"non_executable":     true,
			"route_url":          url,
			"route_url_resolved": isResolved,
			"route_alias":        alias,
			"confidence_level":   "high",
		}
		if !isResolved {
			meta["route_variable"] = url
			meta["confidence_level"] = "low"
			meta["unresolved_warning"] = "Route pattern '" + url + "' could not be resolved to a URL"
		}
		return &models.TestStep{
			Type: "network_route", Action: "set_route_handler",
			Description: desc, URL: url, Target: "page.route",
			Metadata: meta,
		}
	}
	// page.routeFromHAR(...)
	if regexp.MustCompile(`(?:await\s+)?(?:page|context)\.routeFromHAR\s*\(`).MatchString(line) {
		return &models.TestStep{
			Type: "network_route", Action: "route_from_har",
			Description: "Route from HAR file",
			Metadata: map[string]interface{}{
				"network_action": "route_from_har", "non_executable": true,
				"confidence_level": "medium",
			},
		}
	}
	// route.fulfill(), route.abort(), route.continue()
	routeHandlerRe := regexp.MustCompile(`(?:await\s+)?route\.(fulfill|abort|continue|fetch)\s*\(`)
	if m := routeHandlerRe.FindStringSubmatch(line); m != nil {
		return &models.TestStep{
			Type: "network_route", Action: "route_" + m[1],
			Description: "Route handler: " + m[1] + "()",
			Metadata: map[string]interface{}{
				"network_action": "route_" + m[1], "non_executable": true,
				"handler_method": m[1], "confidence_level": "high",
			},
		}
	}
	// page.waitForResponse(pattern) or page.waitForRequest(pattern)
	waitRe := regexp.MustCompile(`(?:await\s+)?page\.(waitForResponse|waitForRequest)\s*\(\s*([^)]+)`)
	if m := waitRe.FindStringSubmatch(line); m != nil {
		raw := strings.Trim(strings.TrimSpace(m[2]), `"'`+"`")
		isResolved := strings.HasPrefix(raw, "http") || strings.HasPrefix(raw, "/") || strings.Contains(raw, "*")
		alias := deriveRouteAliasGo(raw)
		desc := "Wait for "
		if alias != "" {
			desc += alias + " response"
		} else {
			desc += "response: " + raw
		}
		action := camelToSnake(m[1])
		return &models.TestStep{
			Type: "network_route", Action: action,
			Description: desc, URL: raw,
			Metadata: map[string]interface{}{
				"network_action":     m[1],
				"non_executable":     true,
				"route_url":          raw,
				"route_url_resolved": isResolved,
				"route_alias":        alias,
				"confidence_level":   ternaryStr(isResolved, "high", "low"),
			},
		}
	}
	// browser.newContext() or request.newContext()
	if regexp.MustCompile(`(?:await\s+)?(?:browser|request)\.newContext\s*\(`).MatchString(line) {
		return &models.TestStep{
			Type: "network_route", Action: "new_context",
			Description: "Create new browser/request context",
			Metadata: map[string]interface{}{
				"network_action": "new_context", "non_executable": true,
				"lifecycle_action": "create", "confidence_level": "high",
			},
		}
	}
	// context.dispose(), apiContext.dispose(), *.close()
	disposeRe := regexp.MustCompile(`(?:await\s+)?(\w*(?:context|ctx|Context)\w*)\.(?:dispose|close)\s*\(`)
	if m := disposeRe.FindStringSubmatch(line); m != nil {
		return &models.TestStep{
			Type: "network_route", Action: "context_dispose",
			Description: "Dispose context: " + m[1],
			Metadata: map[string]interface{}{
				"network_action": "context_dispose", "non_executable": true,
				"lifecycle_action": "dispose", "target_object": m[1],
				"confidence_level": "high",
			},
		}
	}
	// page.request.fetch(...)
	if regexp.MustCompile(`(?:await\s+)?page\.request\.fetch\s*\(`).MatchString(line) {
		return &models.TestStep{
			Type: "network_route", Action: "request_fetch",
			Description: "Fetch intercepted request via page.request",
			Metadata: map[string]interface{}{
				"network_action": "request_fetch", "non_executable": true,
				"handler_method": "fetch", "fetch_type": "page_request",
				"confidence_level": "high",
			},
		}
	}
	return nil
}

// deriveRouteAliasGo extracts a human-readable alias from a URL pattern.
func deriveRouteAliasGo(url string) string {
	if url == "" || url == "[complex]" {
		return ""
	}
	clean := regexp.MustCompile(`\*+`).ReplaceAllString(url, "")
	clean = strings.TrimRight(clean, "?&")
	// Try path segment
	segRe := regexp.MustCompile(`/([a-zA-Z][\w-]*)\s*$`)
	if m := segRe.FindStringSubmatch(clean); m != nil {
		seg := strings.ReplaceAll(m[1], "-", " ")
		if len(seg) > 3 && strings.HasSuffix(seg, "s") {
			seg = seg[:len(seg)-1]
		}
		return seg + " API"
	}
	// Try hostname
	hostRe := regexp.MustCompile(`://(?:api\.)?([^./]+)`)
	if m := hostRe.FindStringSubmatch(clean); m != nil {
		return m[1] + " API"
	}
	return ""
}

// camelToSnake converts camelCase to snake_case.
func camelToSnake(s string) string {
	re := regexp.MustCompile(`[A-Z]`)
	return re.ReplaceAllStringFunc(s, func(c string) string {
		return "_" + strings.ToLower(c)
	})
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func matchPageAction(line string) *models.TestStep {
	if regexp.MustCompile(`(?:page|this\.page)\.goBack\s*\(`).MatchString(line) {
		return &models.TestStep{
			Type: "navigate", Action: "navigate",
			Description: "Go back",
		}
	}
	if regexp.MustCompile(`(?:page|this\.page)\.reload\s*\(`).MatchString(line) {
		return &models.TestStep{
			Type: "navigate", Action: "navigate",
			Description: "Reload page",
		}
	}
	if regexp.MustCompile(`(?:page|this\.page)\.goForward\s*\(`).MatchString(line) {
		return &models.TestStep{
			Type: "navigate", Action: "navigate",
			Description: "Go forward",
		}
	}
	return nil
}

// matchAssertWithContext handles expect(varName).toXxx(...) where varName is a known locator or API response
func matchAssertWithContext(line string, ctx *parseContext) *models.TestStep {
	if !strings.Contains(line, "expect") {
		return nil
	}

	// API response assertions: expect(varName.ok()).toBeTruthy(), expect(varName.status()).toBe(200)
	apiAssertRe := regexp.MustCompile(`expect\s*\(\s*(\w+)\.(ok|status|statusText|json|text)\s*\(\)\s*\)\s*\.\s*(?:not\s*\.\s*)?(\w+)\s*\(`)
	if am := apiAssertRe.FindStringSubmatchIndex(line); am != nil {
		varName := line[am[2]:am[3]]
		property := line[am[4]:am[5]]
		assertion := line[am[6]:am[7]]
		if apiVar, ok := ctx.apiVars[varName]; ok {
			isNegated := strings.Contains(line[am[0]:am[6]], ".not.")
			negStr := ""
			if isNegated {
				negStr = "NOT "
			}
			value, _ := extractQuotedString(line, am[1])
			desc := fmt.Sprintf("Assert %s %s.%s() %s%s", strings.ToUpper(apiVar.method), apiVar.url, property, negStr, camelToWords(assertion))
			if value != "" {
				desc = fmt.Sprintf("Assert %s %s.%s() %s%s: %s", strings.ToUpper(apiVar.method), apiVar.url, property, negStr, camelToWords(assertion), value)
			}
			return &models.TestStep{
				Type:        "assert",
				Action:      "assert_api",
				Description: desc,
				Target:      fmt.Sprintf("%s %s", strings.ToUpper(apiVar.method), apiVar.url),
				Value:       value,
			}
		}
	}

	// API response body assertions: expect(await varName.json()).toXxx(...)
	apiJsonAssertRe := regexp.MustCompile(`expect\s*\(\s*(?:await\s+)?(\w+)\.(json|text)\s*\(\)\s*\)\s*\.\s*(?:not\s*\.\s*)?(\w+)\s*\(`)
	if am := apiJsonAssertRe.FindStringSubmatchIndex(line); am != nil {
		varName := line[am[2]:am[3]]
		property := line[am[4]:am[5]]
		assertion := line[am[6]:am[7]]
		if apiVar, ok := ctx.apiVars[varName]; ok {
			isNegated := strings.Contains(line[am[0]:am[6]], ".not.")
			negStr := ""
			if isNegated {
				negStr = "NOT "
			}
			desc := fmt.Sprintf("Assert %s %s %s() %s%s", strings.ToUpper(apiVar.method), apiVar.url, property, negStr, camelToWords(assertion))
			return &models.TestStep{
				Type:        "assert",
				Action:      "assert_api",
				Description: desc,
				Target:      fmt.Sprintf("%s %s", strings.ToUpper(apiVar.method), apiVar.url),
			}
		}
	}

	// Locator variable assertions: expect(VARNAME).assertion(...)
	expectVarRe := regexp.MustCompile(`expect\s*\(\s*(\w+)\s*\)\s*\.\s*(?:not\s*\.\s*)?(\w+)\s*\(`)
	m := expectVarRe.FindStringSubmatchIndex(line)
	if m == nil {
		return nil
	}
	varName := line[m[2]:m[3]]
	assertion := line[m[4]:m[5]]

	loc, ok := ctx.locators[varName]
	if !ok {
		return nil
	}

	isNegated := strings.Contains(line[m[0]:m[4]], ".not.")
	negStr := ""
	if isNegated {
		negStr = "NOT "
	}

	value, _ := extractQuotedString(line, m[1])
	desc := fmt.Sprintf("Assert %s %s%s", loc.value, negStr, camelToWords(assertion))
	if value != "" {
		desc = fmt.Sprintf("Assert %s %s%s: %s", loc.value, negStr, camelToWords(assertion), value)
	}

	return &models.TestStep{
		Type:         "assert",
		Action:       assertActionFromMethod(assertion),
		Description:  desc,
		Selector:     loc.selector,
		SelectorType: loc.selectorType,
		Target:       loc.value,
		Value:        value,
	}
}

// pageAssertionAction maps page-level Playwright assertions to executor actions.
func pageAssertionAction(assertion string) string {
	switch assertion {
	case "toHaveURL":
		return "assert_url"
	case "toContainURL":
		return "assert_url_contains"
	case "toHaveTitle":
		return "assert_title"
	default:
		return "assert"
	}
}

// assertActionFromMethod maps a Playwright assertion method name to a specific action type.
func assertActionFromMethod(assertion string) string {
	switch assertion {
	case "toContainText":
		return "assert_contains"
	case "toHaveText":
		return "assert_text"
	case "toBeVisible":
		return "assert_visible"
	case "toBeHidden":
		return "assert_hidden"
	case "toHaveCount":
		return "assert_count"
	case "toBeEmpty":
		return "assert_empty"
	case "toHaveValue":
		return "assert_value"
	case "toBeChecked":
		return "assert_checked"
	case "toBeEnabled":
		return "assert_enabled"
	case "toBeDisabled":
		return "assert_disabled"
	case "toBeTruthy", "toBeFalsy", "toBe", "toEqual":
		return "assert"
	default:
		return "assert"
	}
}

// buildActionStep creates a TestStep for a given action on a selector
func buildActionStep(action, selector, selectorType, target, actionArg string) *models.TestStep {
	step := &models.TestStep{
		Selector:     selector,
		SelectorType: selectorType,
		Target:       target,
	}
	switch action {
	case "click":
		step.Type = "click"
		step.Action = "click"
		step.Description = fmt.Sprintf("Click on %s", target)
	case "dblclick":
		step.Type = "click"
		step.Action = "click"
		step.Description = fmt.Sprintf("Double-click on %s", target)
	case "fill":
		step.Type = "fill"
		step.Action = "fill"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Fill %s with \"%s\"", target, actionArg)
	case "type", "pressSequentially":
		step.Type = "fill"
		step.Action = "fill"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Type \"%s\" into %s", actionArg, target)
	case "press":
		step.Type = "press_key"
		step.Action = "press_key"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Press key: %s", actionArg)
		step.Target = fmt.Sprintf("Keyboard: %s on %s", actionArg, target)
	case "check":
		step.Type = "click"
		step.Action = "click"
		step.Description = fmt.Sprintf("Check %s", target)
	case "uncheck":
		step.Type = "click"
		step.Action = "click"
		step.Description = fmt.Sprintf("Uncheck %s", target)
	case "hover":
		step.Type = "hover"
		step.Action = "hover"
		step.Description = fmt.Sprintf("Hover over %s", target)
	case "selectOption":
		step.Type = "select"
		step.Action = "select"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Select \"%s\" from %s", actionArg, target)
	default:
		step.Type = "click"
		step.Action = action
		step.Description = fmt.Sprintf("%s on %s", action, target)
	}
	return step
}

// isLocatorMethod returns true if the method name is a locator chain method rather than a terminal action
func isLocatorMethod(method string) bool {
	switch method {
	case "getByRole", "getByText", "getByTestId", "getByLabel", "getByPlaceholder":
		return true
	}
	return false
}

// findTerminalAction follows a locator chain to find the terminal action.
// rest is the string after the closing paren of the last locator.
func findTerminalAction(rest string) (action string, arg string) {
	for {
		// Skip whitespace
		trimmed := strings.TrimSpace(rest)
		if !strings.HasPrefix(trimmed, ".") {
			return "", ""
		}
		// Find .xxx(
		actionRe := regexp.MustCompile(`^\.\s*(\w+)\s*\(`)
		m := actionRe.FindStringSubmatch(trimmed)
		if m == nil {
			return "", ""
		}
		name := m[1]
		// Skip past the arguments
		parenStart := strings.Index(trimmed, "(")
		remaining := trimmed[parenStart+1:]

		// Check if this is a chain method or terminal
		switch name {
		case "nth", "first", "last", "locator",
			"getByRole", "getByText", "getByTestId", "getByLabel", "getByPlaceholder":
			// Skip past closing paren
			depth := 1
			i := 0
			for i < len(remaining) && depth > 0 {
				if remaining[i] == '(' {
					depth++
				} else if remaining[i] == ')' {
					depth--
				}
				i++
			}
			rest = remaining[i:]
			continue
		default:
			// This is the terminal action
			argVal, _ := extractQuotedString(remaining, 0)
			return name, argVal
		}
	}
}

// extractRawArg extracts a raw (possibly non-quoted) argument after position `from`
func extractRawArg(line string, from int) string {
	i := from
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	end := i
	depth := 0
	for end < len(line) {
		c := line[end]
		if c == '(' || c == '[' {
			depth++
		} else if c == ')' || c == ']' {
			if depth == 0 {
				break
			}
			depth--
		} else if c == ',' && depth == 0 {
			break
		}
		end++
	}
	return strings.TrimSpace(line[i:end])
}

// extractRoleNameOption extracts the { name: '...' } option from a getByRole call
func extractRoleNameOption(rest string) string {
	nameRe := regexp.MustCompile(`\{\s*name:\s*['"]([^'"]+)['"]\s*\}`)
	if m := nameRe.FindStringSubmatch(rest); m != nil {
		return m[1]
	}
	return ""
}

// resolveRoleSelectorWithName generates an XPath selector for a role + name combination
func resolveRoleSelectorWithName(role, name string) string {
	switch role {
	case "button":
		return fmt.Sprintf(`//button[contains(normalize-space(.), "%s")] | //input[(@type="button" or @type="submit") and @value="%s"] | //*[@role="button" and contains(normalize-space(.), "%s")]`, name, name, name)
	case "link":
		return fmt.Sprintf(`//a[contains(normalize-space(.), "%s")] | //*[@role="link" and contains(normalize-space(.), "%s")]`, name, name)
	case "heading":
		return fmt.Sprintf(`//*[self::h1 or self::h2 or self::h3 or self::h4 or self::h5 or self::h6][contains(normalize-space(.), "%s")] | //*[@role="heading" and contains(normalize-space(.), "%s")]`, name, name)
	case "textbox":
		return fmt.Sprintf(
			`//input[(@type="text" or not(@type)) and (@name="%s" or @aria-label="%s" or @placeholder="%s" or @title="%s")]`+
				` | //textarea[@name="%s" or @aria-label="%s" or @placeholder="%s" or @title="%s"]`+
				` | //*[@role="textbox" and (@name="%s" or @aria-label="%s")]`+
				` | //*[self::input or self::textarea][@id=//label[contains(normalize-space(.), "%s")]/@for]`,
			name, name, name, name, name, name, name, name, name, name, name)
	case "checkbox":
		// Match checkboxes by: aria-label, name attr, label for→id, inside label, or sibling of label
		return fmt.Sprintf(
			`//input[@type="checkbox"][@name="%s" or @aria-label="%s"]`+
				` | //*[@role="checkbox" and contains(normalize-space(.), "%s")]`+
				` | //input[@type="checkbox"][@id=//label[contains(normalize-space(.), "%s")]/@for]`+
				` | //label[contains(normalize-space(.), "%s")]//input[@type="checkbox"]`+
				` | //label[contains(normalize-space(.), "%s")]/preceding-sibling::input[@type="checkbox"]`+
				` | //label[contains(normalize-space(.), "%s")]/following-sibling::input[@type="checkbox"]`,
			name, name, name, name, name, name, name)
	default:
		return fmt.Sprintf(`//*[@role="%s" and contains(normalize-space(.), "%s")]`, role, name)
	}
}

func parseLine(line string, stepNum int) *models.TestStep {
	if m := matchGoto(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchGetBy(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchFill(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchType(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchClick(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchSelect(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchHover(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchWait(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchAssert(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchScreenshot(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	if m := matchKeyboard(line); m != nil {
		m.StepNumber = stepNum
		return m
	}
	return nil
}

// extractTwoArgs extracts two quoted arguments from a string like ('sel', 'val')
func extractTwoArgs(s string, from int) (string, string, bool) {
	arg1, pos := extractQuotedString(s, from)
	if pos < 0 {
		return "", "", false
	}
	// Skip to next comma
	for pos < len(s) && s[pos] != ',' {
		pos++
	}
	if pos >= len(s) {
		return arg1, "", false
	}
	pos++ // skip comma
	arg2, _ := extractQuotedString(s, pos)
	if arg2 == "" {
		return arg1, "", false
	}
	return arg1, arg2, true
}

func matchGoto(line string) *models.TestStep {
	re := regexp.MustCompile(`(?:page|this\.page)\.goto\s*\(`)
	loc := re.FindStringIndex(line)
	if loc == nil {
		return nil
	}
	url, _ := extractQuotedString(line, loc[1])
	if url == "" {
		return nil
	}
	return &models.TestStep{
		Type:        "navigate",
		Action:      "navigate",
		Description: fmt.Sprintf("Navigate to %s", url),
		URL:         url,
		Target:      url,
	}
}

func matchClick(line string) *models.TestStep {
	// page.click('selector')
	re1 := regexp.MustCompile(`(?:page|this\.page)\.click\s*\(`)
	if loc := re1.FindStringIndex(line); loc != nil {
		selector, _ := extractQuotedString(line, loc[1])
		if selector != "" {
			return &models.TestStep{
				Type:         "click",
				Action:       "click",
				Description:  fmt.Sprintf("Click on %s", describeSelector(selector)),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
			}
		}
	}
	// page.locator('selector').click() / .check() / .uncheck() / .dblclick() / .first().check() etc.
	re2 := regexp.MustCompile(`(?:page|this\.page)\.locator\s*\(`)
	if loc := re2.FindStringIndex(line); loc != nil {
		rest := line[loc[1]:]
		if strings.Contains(rest, ".click(") || strings.Contains(rest, ".check(") ||
			strings.Contains(rest, ".uncheck(") || strings.Contains(rest, ".dblclick(") {
			selector, _ := extractQuotedString(line, loc[1])
			if selector != "" {
				// Find the terminal action through chain
				// Skip past closing paren of locator()
				parenDepth := 1
				i := 0
				inner := rest[strings.Index(rest, "'")+1:] // raw rest after first quote
				// Simpler: skip from after extracting selector
				afterSel := rest
				for idx := 0; idx < len(afterSel); idx++ {
					if afterSel[idx] == ')' {
						afterSel = afterSel[idx+1:]
						break
					}
				}
				_ = parenDepth
				_ = i
				_ = inner
				termAction, termArg := findTerminalAction(afterSel)
				if termAction == "" {
					termAction = "click"
				}
				return buildActionStep(termAction, selector, guessSelectorType(selector), describeSelector(selector), termArg)
			}
		}
	}
	return nil
}

func matchFill(line string) *models.TestStep {
	// page.fill('selector', 'value')
	re1 := regexp.MustCompile(`(?:page|this\.page)\.fill\s*\(`)
	if loc := re1.FindStringIndex(line); loc != nil {
		selector, value, ok := extractTwoArgs(line, loc[1])
		if ok {
			return &models.TestStep{
				Type:         "fill",
				Action:       "fill",
				Description:  fmt.Sprintf("Fill %s with \"%s\"", describeSelector(selector), value),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
				Value:        value,
			}
		}
	}
	// page.locator('selector').fill('value')
	re2 := regexp.MustCompile(`(?:page|this\.page)\.locator\s*\(`)
	if loc := re2.FindStringIndex(line); loc != nil && strings.Contains(line[loc[1]:], ".fill(") {
		selector, _ := extractQuotedString(line, loc[1])
		fillIdx := strings.Index(line[loc[1]:], ".fill(")
		if selector != "" && fillIdx >= 0 {
			fillStart := loc[1] + fillIdx + len(".fill(")
			value, _ := extractQuotedString(line, fillStart)
			if value != "" {
				return &models.TestStep{
					Type:         "fill",
					Action:       "fill",
					Description:  fmt.Sprintf("Fill %s with \"%s\"", describeSelector(selector), value),
					Selector:     selector,
					SelectorType: guessSelectorType(selector),
					Target:       describeSelector(selector),
					Value:        value,
				}
			}
		}
	}
	return nil
}

func matchType(line string) *models.TestStep {
	// page.type('selector', 'value')
	re1 := regexp.MustCompile(`(?:page|this\.page)\.type\s*\(`)
	if loc := re1.FindStringIndex(line); loc != nil {
		selector, value, ok := extractTwoArgs(line, loc[1])
		if ok {
			return &models.TestStep{
				Type:         "fill",
				Action:       "fill",
				Description:  fmt.Sprintf("Type \"%s\" into %s", value, describeSelector(selector)),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
				Value:        value,
			}
		}
	}
	// page.locator('selector').type('value') or .pressSequentially('value')
	re2 := regexp.MustCompile(`(?:page|this\.page)\.locator\s*\(`)
	if loc := re2.FindStringIndex(line); loc != nil {
		rest := line[loc[1]:]
		if strings.Contains(rest, ".type(") || strings.Contains(rest, ".pressSequentially(") {
			selector, _ := extractQuotedString(line, loc[1])
			var actionStart int
			if idx := strings.Index(rest, ".type("); idx >= 0 {
				actionStart = loc[1] + idx + len(".type(")
			} else if idx := strings.Index(rest, ".pressSequentially("); idx >= 0 {
				actionStart = loc[1] + idx + len(".pressSequentially(")
			}
			if selector != "" && actionStart > 0 {
				value, _ := extractQuotedString(line, actionStart)
				if value != "" {
					return &models.TestStep{
						Type:         "fill",
						Action:       "fill",
						Description:  fmt.Sprintf("Type \"%s\" into %s", value, describeSelector(selector)),
						Selector:     selector,
						SelectorType: guessSelectorType(selector),
						Target:       describeSelector(selector),
						Value:        value,
					}
				}
			}
		}
	}
	return nil
}

func matchSelect(line string) *models.TestStep {
	re1 := regexp.MustCompile(`(?:page|this\.page)\.selectOption\s*\(`)
	if loc := re1.FindStringIndex(line); loc != nil {
		selector, value, ok := extractTwoArgs(line, loc[1])
		if ok {
			return &models.TestStep{
				Type:         "select",
				Action:       "select",
				Description:  fmt.Sprintf("Select \"%s\" from %s", value, describeSelector(selector)),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
				Value:        value,
			}
		}
	}
	return nil
}

func matchHover(line string) *models.TestStep {
	re1 := regexp.MustCompile(`(?:page|this\.page)\.hover\s*\(`)
	if loc := re1.FindStringIndex(line); loc != nil {
		selector, _ := extractQuotedString(line, loc[1])
		if selector != "" {
			return &models.TestStep{
				Type:         "hover",
				Action:       "hover",
				Description:  fmt.Sprintf("Hover over %s", describeSelector(selector)),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
			}
		}
	}
	re2 := regexp.MustCompile(`(?:page|this\.page)\.locator\s*\(`)
	if loc := re2.FindStringIndex(line); loc != nil && strings.Contains(line[loc[1]:], ".hover(") {
		selector, _ := extractQuotedString(line, loc[1])
		if selector != "" {
			return &models.TestStep{
				Type:         "hover",
				Action:       "hover",
				Description:  fmt.Sprintf("Hover over %s", describeSelector(selector)),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
			}
		}
	}
	return nil
}

func matchWait(line string) *models.TestStep {
	re1 := regexp.MustCompile(`(?:page|this\.page)\.waitForSelector\s*\(`)
	if loc := re1.FindStringIndex(line); loc != nil {
		selector, _ := extractQuotedString(line, loc[1])
		if selector != "" {
			return &models.TestStep{
				Type:         "wait",
				Action:       "wait",
				Description:  fmt.Sprintf("Wait for %s", describeSelector(selector)),
				Selector:     selector,
				SelectorType: guessSelectorType(selector),
				Target:       describeSelector(selector),
			}
		}
	}
	re2 := regexp.MustCompile(`(?:page|this\.page)\.waitForTimeout\s*\(\s*(\d+)`)
	if m := re2.FindStringSubmatch(line); m != nil {
		return &models.TestStep{
			Type:        "wait",
			Action:      "wait",
			Description: fmt.Sprintf("Wait %sms", m[1]),
			Value:       m[1],
		}
	}
	re3 := regexp.MustCompile(`(?:page|this\.page)\.waitForURL\s*\(`)
	if loc := re3.FindStringIndex(line); loc != nil {
		url, _ := extractQuotedString(line, loc[1])
		if url != "" {
			return &models.TestStep{
				Type:        "wait",
				Action:      "wait",
				Description: fmt.Sprintf("Wait for URL: %s", url),
				URL:         url,
				Target:      url,
			}
		}
	}
	re4 := regexp.MustCompile(`(?:page|this\.page)\.waitForLoadState\s*\(`)
	if re4.MatchString(line) {
		return &models.TestStep{
			Type:        "wait",
			Action:      "wait",
			Description: "Wait for page load",
		}
	}
	return nil
}

func matchAssert(line string) *models.TestStep {
	if !strings.Contains(line, "expect") {
		return nil
	}

	// expect(page).toHaveURL('...')  / toHaveTitle('...')
	re1 := regexp.MustCompile(`expect\s*\(\s*page\s*\)\s*\.(?:not\s*\.\s*)?(\w+)\s*\(`)
	if m := re1.FindStringSubmatchIndex(line); m != nil {
		assertion := line[m[2]:m[3]]
		isNegated := strings.Contains(line[m[0]:m[2]], ".not.")
		negStr := ""
		if isNegated {
			negStr = "NOT "
		}
		value, _ := extractQuotedString(line, m[1])
		if value != "" {
			action := pageAssertionAction(assertion)
			return &models.TestStep{
				Type:        "assert",
				Action:      action,
				Description: fmt.Sprintf("Assert page %s%s: %s", negStr, camelToWords(assertion), value),
				Value:       value,
			}
		}
	}

	// expect(page.getByXxx('...')).toXxx() — locators inside expect
	reGetBy := regexp.MustCompile(`expect\s*\(.*?\.(getByRole|getByText|getByTestId|getByLabel|getByPlaceholder)\s*\(`)
	if loc := reGetBy.FindStringSubmatchIndex(line); loc != nil {
		locatorMethod := line[loc[2]:loc[3]]
		locatorValue, afterQ := extractQuotedString(line, loc[1])
		if locatorValue != "" {
			nameOpt := ""
			if locatorMethod == "getByRole" && afterQ >= 0 {
				nameOpt = extractRoleNameOption(line[afterQ:])
			}
			var selector string
			if nameOpt != "" {
				selector = resolveRoleSelectorWithName(locatorValue, nameOpt)
			} else {
				selector = resolvePlaywrightSelector(locatorMethod, locatorValue)
			}
			sType := guessSelectorType(selector)
			if strings.HasPrefix(selector, "//") {
				sType = "xpath"
			}

			// Find the assertion after the closing )). pattern
			assertRe := regexp.MustCompile(`\)\s*\)\s*\.(?:not\s*\.\s*)?(\w+)\s*\(`)
			if am := assertRe.FindStringSubmatchIndex(line); am != nil {
				assertion := line[am[2]:am[3]]
				isNegated := strings.Contains(line[am[0]:am[2]], ".not.")
				negStr := ""
				if isNegated {
					negStr = "NOT "
				}
				assertValue, _ := extractQuotedString(line, am[1])
				target := locatorValue
				if nameOpt != "" {
					target = fmt.Sprintf("%s \"%s\"", locatorValue, nameOpt)
				}
				desc := fmt.Sprintf("Assert %s %s%s", target, negStr, camelToWords(assertion))
				if assertValue != "" {
					desc = fmt.Sprintf("Assert %s %s%s: %s", target, negStr, camelToWords(assertion), assertValue)
				}
				return &models.TestStep{
					Type:         "assert",
					Action:       "assert",
					Description:  desc,
					Selector:     selector,
					SelectorType: sType,
					Target:       target,
					Value:        assertValue,
				}
			}
		}
	}

	// expect(page.locator('selector')).toBeVisible() etc.
	re2 := regexp.MustCompile(`expect\s*\(.*?\.locator\s*\(`)
	if loc := re2.FindStringIndex(line); loc != nil {
		// Find the selector
		locatorIdx := strings.Index(line[loc[0]:], ".locator(")
		if locatorIdx >= 0 {
			selectorStart := loc[0] + locatorIdx + len(".locator(")
			selector, _ := extractQuotedString(line, selectorStart)

			// Find the assertion method
			assertRe := regexp.MustCompile(`\)\s*\)\s*\.(?:not\s*\.\s*)?(\w+)\s*\(`)
			if am := assertRe.FindStringSubmatchIndex(line); am != nil {
				assertion := line[am[2]:am[3]]
				isNegated := strings.Contains(line[am[0]:am[2]], ".not.")
				negStr := ""
				if isNegated {
					negStr = "NOT "
				}
				assertValue, _ := extractQuotedString(line, am[1])
				desc := fmt.Sprintf("Assert %s %s%s", describeSelector(selector), negStr, camelToWords(assertion))
				if assertValue != "" {
					desc = fmt.Sprintf("Assert %s %s%s %s", describeSelector(selector), negStr, camelToWords(assertion), assertValue)
				}
				return &models.TestStep{
					Type:         "assert",
					Action:       assertActionFromMethod(assertion),
					Description:  desc,
					Selector:     selector,
					SelectorType: guessSelectorType(selector),
					Target:       describeSelector(selector),
					Value:        assertValue,
				}
			}
		}
	}

	// Generic: expect(...).toHaveText('value') / .toBeVisible() / .toBeEmpty() etc.
	re3 := regexp.MustCompile(`expect\s*\(.*?\)\s*\.(?:not\s*\.\s*)?(\w+)\s*\(`)
	if m := re3.FindStringSubmatchIndex(line); m != nil {
		assertion := line[m[2]:m[3]]
		isNegated := strings.Contains(line[m[0]:m[2]], ".not.")
		negStr := ""
		if isNegated {
			negStr = "NOT "
		}
		value, _ := extractQuotedString(line, m[1])
		desc := fmt.Sprintf("Assert %s%s", negStr, camelToWords(assertion))
		if value != "" {
			desc = fmt.Sprintf("Assert %s%s: %s", negStr, camelToWords(assertion), value)
		}
		return &models.TestStep{
			Type:        "assert",
			Action:      assertActionFromMethod(assertion),
			Description: desc,
			Value:       value,
		}
	}
	return nil
}

func matchScreenshot(line string) *models.TestStep {
	if strings.Contains(line, ".screenshot(") {
		return &models.TestStep{
			Type:        "screenshot",
			Action:      "screenshot",
			Description: "Take screenshot",
		}
	}
	return nil
}

func matchKeyboard(line string) *models.TestStep {
	re := regexp.MustCompile(`(?:page|this\.page)\.keyboard\.press\s*\(`)
	loc := re.FindStringIndex(line)
	if loc == nil {
		return nil
	}
	key, _ := extractQuotedString(line, loc[1])
	if key == "" {
		return nil
	}
	return &models.TestStep{
		Type:        "press_key",
		Action:      "press_key",
		Description: fmt.Sprintf("Press key: %s", key),
		Value:       key,
		Target:      fmt.Sprintf("Keyboard: %s", key),
	}
}

func matchGetBy(line string) *models.TestStep {
	// Match page.getByRole/getByText/getByTestId/getByLabel/getByPlaceholder
	re := regexp.MustCompile(`(?:page|this\.page)\.(getByRole|getByText|getByTestId|getByLabel|getByPlaceholder)\s*\(`)
	loc := re.FindStringSubmatchIndex(line)
	if loc == nil {
		return nil
	}
	locatorMethod := line[loc[2]:loc[3]]
	locatorValue, afterQ := extractQuotedString(line, loc[1])
	if locatorValue == "" {
		return nil
	}

	// Check for getByRole with { name: '...' } option
	nameOpt := ""
	if locatorMethod == "getByRole" && afterQ >= 0 {
		nameOpt = extractRoleNameOption(line[afterQ:])
	}

	// Find the chained action: .click() .fill('value') etc.
	rest := line[loc[1]:]
	// Skip to after the closing paren of the locator call
	parenDepth := 1
	i := 0
	for i < len(rest) && parenDepth > 0 {
		if rest[i] == '(' {
			parenDepth++
		} else if rest[i] == ')' {
			parenDepth--
		}
		i++
	}
	if i >= len(rest) {
		return nil
	}
	rest = rest[i:]

	// Follow chain methods (.nth(), .first(), .last(), .getByXxx()) to find terminal action
	terminalAction, terminalArg := findTerminalAction(rest)
	if terminalAction == "" {
		return nil
	}

	selectorType := "text"
	switch locatorMethod {
	case "getByRole":
		selectorType = "role"
	case "getByTestId":
		selectorType = "testid"
	}

	var selector string
	if nameOpt != "" {
		selector = resolveRoleSelectorWithName(locatorValue, nameOpt)
	} else {
		selector = resolvePlaywrightSelector(locatorMethod, locatorValue)
	}
	if strings.HasPrefix(selector, "//") {
		selectorType = "xpath"
	}

	target := locatorValue
	if nameOpt != "" {
		target = fmt.Sprintf("%s \"%s\"", locatorValue, nameOpt)
	}

	return buildActionStep(terminalAction, selector, selectorType, target, terminalArg)
}

// --- Helpers ---

// resolvePlaywrightSelector converts a Playwright locator method + value
// into a real CSS or XPath selector that chromedp can execute.
func resolvePlaywrightSelector(locatorMethod, locatorValue string) string {
	switch locatorMethod {
	case "getByTestId":
		return fmt.Sprintf(`[data-testid="%s"]`, locatorValue)
	case "getByPlaceholder":
		return fmt.Sprintf(`[placeholder="%s"]`, locatorValue)
	case "getByLabel":
		// Match: aria-label attribute, input inside label, or input referenced by label's for attribute
		return fmt.Sprintf(
			`//*[@aria-label="%s"]`+
				` | //label[contains(normalize-space(.), "%s")]//*[self::input or self::select or self::textarea]`+
				` | //*[self::input or self::select or self::textarea][@id=//label[contains(normalize-space(.), "%s")]/@for]`,
			locatorValue, locatorValue, locatorValue)
	case "getByText":
		return fmt.Sprintf(`//*[contains(normalize-space(.), "%s")]`, locatorValue)
	case "getByRole":
		return resolveRoleSelector(locatorValue)
	default:
		return fmt.Sprintf(`[data-testid="%s"]`, locatorValue)
	}
}

// resolveRoleSelector maps ARIA role names to CSS/XPath selectors.
func resolveRoleSelector(role string) string {
	switch role {
	case "button":
		return `button, input[type="button"], input[type="submit"], [role="button"]`
	case "link":
		return `a[href], [role="link"]`
	case "textbox":
		return `input[type="text"], input:not([type]), textarea, [role="textbox"]`
	case "checkbox":
		return `input[type="checkbox"], [role="checkbox"]`
	case "radio":
		return `input[type="radio"], [role="radio"]`
	case "combobox":
		return `select, [role="combobox"]`
	case "heading":
		return `h1, h2, h3, h4, h5, h6, [role="heading"]`
	case "img", "image":
		return `img, [role="img"]`
	case "navigation":
		return `nav, [role="navigation"]`
	case "dialog":
		return `dialog, [role="dialog"]`
	case "list":
		return `ul, ol, [role="list"]`
	case "listitem":
		return `li, [role="listitem"]`
	default:
		return fmt.Sprintf(`[role="%s"]`, role)
	}
}

func guessSelectorType(selector string) string {
	if strings.HasPrefix(selector, "//") || strings.Contains(selector, "xpath=") {
		return "xpath"
	}
	if strings.HasPrefix(selector, "text=") || strings.HasPrefix(selector, "text>>") {
		return "text"
	}
	if strings.HasPrefix(selector, "role=") {
		return "role"
	}
	if strings.HasPrefix(selector, "data-testid=") || strings.Contains(selector, "[data-testid") {
		return "testid"
	}
	return "css"
}

func describeSelector(selector string) string {
	if strings.HasPrefix(selector, "#") {
		return fmt.Sprintf("element #%s", selector[1:])
	}
	if strings.HasPrefix(selector, ".") {
		return fmt.Sprintf("element .%s", selector[1:])
	}
	if strings.HasPrefix(selector, "text=") {
		return fmt.Sprintf("\"%s\"", selector[5:])
	}
	if strings.HasPrefix(selector, "[data-testid=") {
		val := strings.TrimPrefix(selector, "[data-testid=")
		val = strings.Trim(val, "\"']")
		return fmt.Sprintf("test ID \"%s\"", val)
	}
	if len(selector) > 50 {
		return selector[:47] + "..."
	}
	return selector
}

func camelToWords(s string) string {
	re := regexp.MustCompile(`([a-z])([A-Z])`)
	result := re.ReplaceAllString(s, "${1} ${2}")
	return strings.ToLower(result)
}

func findOpeningBrace(s string, from int) int {
	for i := from; i < len(s); i++ {
		if s[i] == '{' {
			return i
		}
	}
	return -1
}

// findArrowBodyBrace finds the opening brace of the arrow function body.
// It skips past destructuring patterns like ({ page }) in "async ({ page }) => {".
// It looks for "=>" first, then finds the "{" after it.
func findArrowBodyBrace(s string, from int) int {
	// Look for "=>" after the given position
	for i := from; i < len(s)-1; i++ {
		if s[i] == '=' && s[i+1] == '>' {
			// Found arrow, now find the opening brace of the body
			return findOpeningBrace(s, i+2)
		}
	}
	// Fallback: if no arrow found, try function() { pattern
	return findOpeningBrace(s, from)
}

// parseHeaderBlock extracts key-value pairs from a JS object block containing headers.
// It handles quoted strings, template literals, process.env references, and concatenations.
func parseHeaderBlock(block string) map[string]string {
	result := make(map[string]string)

	// Match standard quoted values: 'key': 'value' or "key": "value"
	quotedRe := regexp.MustCompile(`['"]?([\w][\w-]*)['"]?\s*:\s*['"]([^'"]+)['"]`)
	for _, m := range quotedRe.FindAllStringSubmatch(block, -1) {
		result[m[1]] = m[2]
	}

	// Match template literal values: 'key': `value ${expr}`
	templateRe := regexp.MustCompile("(?i)['\"]?([\\w][\\w-]*)['\"]?\\s*:\\s*`([^`]+)`")
	for _, m := range templateRe.FindAllStringSubmatch(block, -1) {
		key := m[1]
		if _, exists := result[key]; !exists {
			// Convert ${process.env.X} to ${X} for template variable system
			val := m[2]
			envInTemplate := regexp.MustCompile(`\$\{process\.env\.(\w+)\}`)
			val = envInTemplate.ReplaceAllString(val, "${$1}")
			result[key] = val
		}
	}

	// Match process.env references: 'key': process.env.VAR
	envRe := regexp.MustCompile(`['"]?([\w][\w-]*)['"]?\s*:\s*process\.env\.(\w+)`)
	for _, m := range envRe.FindAllStringSubmatch(block, -1) {
		key := m[1]
		if _, exists := result[key]; !exists {
			result[key] = "${" + m[2] + "}"
		}
	}

	// Match concatenation: 'key': 'prefix ' + process.env.VAR
	concatRe := regexp.MustCompile(`['"]?([\w][\w-]*)['"]?\s*:\s*['"]([^'"]*)['"]\s*\+\s*process\.env\.(\w+)`)
	for _, m := range concatRe.FindAllStringSubmatch(block, -1) {
		key := m[1]
		if _, exists := result[key]; !exists {
			result[key] = m[2] + "${" + m[3] + "}"
		}
	}

	return result
}

func findMatchingBrace(s string, openPos int) int {
	depth := 0
	inString := byte(0)
	escaped := false

	for i := openPos; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if inString != 0 {
			if c == inString {
				inString = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			inString = c
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// ExtractHelperFunctions parses a file's content and returns a map of
// top-level function name → concrete Playwright steps extracted from that
// function's body. This is used by the import pipeline to resolve helper
// calls (e.g. createDefaultTodos(page)) defined in imported helper files.
// Only functions with at least one recognized Playwright step are included.
func ExtractHelperFunctions(content string) map[string][]models.TestStep {
	ctx := buildParseContext(content)
	result := make(map[string][]models.TestStep)
	for name, body := range ctx.helpers {
		steps := parseStepsFromBodyWithFileCtx(body, &ctx)
		if len(steps) > 0 {
			result[name] = steps
		}
	}
	return result
}
