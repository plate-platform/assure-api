package parser

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ParsedSuite represents a parsed test suite from a Playwright script
type ParsedSuite struct {
	Name       string
	SourceFile string
	TestCases  []ParsedTestCase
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

// ParsePlaywrightScript parses a Playwright test file into structured test suites and cases.
func ParsePlaywrightScript(content string, filename string) ([]ParsedSuite, error) {
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("empty script content")
	}

	suites := extractDescribeBlocks(content)
	if len(suites) == 0 {
		tests := extractTestBlocks(content)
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
		for ti := range suites[si].TestCases {
			tc := &suites[si].TestCases[ti]
			tc.SourceFile = filename
			if tc.Tags == nil {
				tc.Tags = autoTagTestCase(tc.Name, suites[si].Name)
			}
			if tc.TestType == "" {
				tc.TestType = detectTestType(tc.Name, suites[si].Name)
			}
			if tc.Priority == "" || tc.Priority == "medium" {
				tc.Priority = detectPriority(tc.Name, tc.Tags)
			}
			// Compute source line number from the test name in content
			tc.SourceLine = findTestLineNumber(content, tc.Name)
		}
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

func extractDescribeBlocks(content string) []ParsedSuite {
	// Find test.describe( or describe( patterns
	describeRe := regexp.MustCompile(`(?:test\.)?describe\s*\(`)
	locs := describeRe.FindAllStringIndex(content, -1)
	if len(locs) == 0 {
		return nil
	}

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
		tests := extractTestBlocks(body)
		if len(tests) > 0 {
			suites = append(suites, ParsedSuite{Name: name, TestCases: tests})
		}
	}
	return suites
}

func extractTestBlocks(content string) []ParsedTestCase {
	// Extract beforeEach steps to prepend to each test
	beforeEachSteps := extractBeforeEachSteps(content)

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
		steps := parseStepsFromBody(body)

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
func extractBeforeEachSteps(content string) []models.TestStep {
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
		steps := parseStepsFromBody(body)
		allSteps = append(allSteps, steps...)
	}
	return allSteps
}

func parseStepsFromBody(body string) []models.TestStep {
	var steps []models.TestStep
	stepNum := 1
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		step := parseLine(trimmed, stepNum)
		if step != nil {
			steps = append(steps, *step)
			stepNum++
		}
	}
	return steps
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
	// page.locator('selector').click()
	re2 := regexp.MustCompile(`(?:page|this\.page)\.locator\s*\(`)
	if loc := re2.FindStringIndex(line); loc != nil && strings.Contains(line[loc[1]:], ".click(") {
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
	re1 := regexp.MustCompile(`expect\s*\(\s*page\s*\)\s*\.(\w+)\s*\(`)
	if m := re1.FindStringSubmatchIndex(line); m != nil {
		assertion := line[m[2]:m[3]]
		value, _ := extractQuotedString(line, m[1])
		if value != "" {
			return &models.TestStep{
				Type:        "assert",
				Action:      "assert",
				Description: fmt.Sprintf("Assert page %s: %s", camelToWords(assertion), value),
				Value:       value,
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
			assertRe := regexp.MustCompile(`\)\s*\)\s*\.(\w+)\s*\(`)
			if am := assertRe.FindStringSubmatchIndex(line); am != nil {
				assertion := line[am[2]:am[3]]
				assertValue, _ := extractQuotedString(line, am[1])
				return &models.TestStep{
					Type:         "assert",
					Action:       "assert",
					Description:  fmt.Sprintf("Assert %s %s %s", describeSelector(selector), camelToWords(assertion), assertValue),
					Selector:     selector,
					SelectorType: guessSelectorType(selector),
					Target:       describeSelector(selector),
					Value:        assertValue,
				}
			}
		}
	}

	// Generic: expect(...).toHaveText('value') etc.
	re3 := regexp.MustCompile(`expect\s*\(.*?\)\s*\.(\w+)\s*\(`)
	if m := re3.FindStringSubmatchIndex(line); m != nil {
		assertion := line[m[2]:m[3]]
		value, _ := extractQuotedString(line, m[1])
		if value != "" {
			return &models.TestStep{
				Type:        "assert",
				Action:      "assert",
				Description: fmt.Sprintf("Assert %s: %s", camelToWords(assertion), value),
				Value:       value,
			}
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
		Type:        "click",
		Action:      "click",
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
	locatorValue, _ := extractQuotedString(line, loc[1])
	if locatorValue == "" {
		return nil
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

	// Find .action(
	actionRe := regexp.MustCompile(`^\s*\.\s*(\w+)\s*\(`)
	am := actionRe.FindStringSubmatch(rest)
	if am == nil {
		return nil
	}

	action := am[1]
	actionArgStart := strings.Index(rest, "(")
	actionArg := ""
	if actionArgStart >= 0 {
		actionArg, _ = extractQuotedString(rest, actionArgStart+1)
	}

	selectorType := "text"
	switch locatorMethod {
	case "getByRole":
		selectorType = "role"
	case "getByTestId":
		selectorType = "testid"
	}

	step := &models.TestStep{
		Selector:     resolvePlaywrightSelector(locatorMethod, locatorValue),
		SelectorType: selectorType,
		Target:       locatorValue,
	}

	switch action {
	case "click":
		step.Type = "click"
		step.Action = "click"
		step.Description = fmt.Sprintf("Click %s \"%s\"", locatorMethod, locatorValue)
	case "fill":
		step.Type = "fill"
		step.Action = "fill"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Fill %s \"%s\" with \"%s\"", locatorMethod, locatorValue, actionArg)
	case "type", "pressSequentially":
		step.Type = "fill"
		step.Action = "fill"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Type \"%s\" into %s \"%s\"", actionArg, locatorMethod, locatorValue)
	case "hover":
		step.Type = "hover"
		step.Action = "hover"
		step.Description = fmt.Sprintf("Hover over %s \"%s\"", locatorMethod, locatorValue)
	case "selectOption":
		step.Type = "select"
		step.Action = "select"
		step.Value = actionArg
		step.Description = fmt.Sprintf("Select \"%s\" from %s \"%s\"", actionArg, locatorMethod, locatorValue)
	default:
		step.Type = "click"
		step.Action = action
		step.Description = fmt.Sprintf("%s on %s \"%s\"", action, locatorMethod, locatorValue)
	}

	return step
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
		// XPath: find input/select/textarea associated with a label
		return fmt.Sprintf(`//label[contains(normalize-space(.), "%s")]//following::*[self::input or self::select or self::textarea][1]`, locatorValue)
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
