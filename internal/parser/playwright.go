package parser

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ParsedSuite represents a parsed test suite from a Playwright script
type ParsedSuite struct {
	Name      string
	TestCases []ParsedTestCase
}

// ParsedTestCase represents a parsed test case with steps
type ParsedTestCase struct {
	Name        string
	Description string
	Priority    string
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

	return suites, nil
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

		bodyStart := findOpeningBrace(content, afterQuote)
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
	// Find test( or it( patterns — but not test.describe(
	testRe := regexp.MustCompile(`(?:^|[^.])(?:test|it)\s*\(`)
	locs := testRe.FindAllStringIndex(content, -1)

	var tests []ParsedTestCase
	for i, loc := range locs {
		// Find the actual '(' in the match
		matchStr := content[loc[0]:loc[1]]
		parenIdx := strings.LastIndex(matchStr, "(")
		parenPos := loc[0] + parenIdx

		name, afterQuote := extractQuotedString(content, parenPos+1)
		if afterQuote < 0 || name == "" {
			continue
		}

		bodyStart := findOpeningBrace(content, afterQuote)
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
		tests = append(tests, ParsedTestCase{
			Name:        name,
			Description: fmt.Sprintf("Imported from Playwright: %s", name),
			Priority:    "medium",
			Steps:       steps,
		})
	}
	return tests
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
		Selector:     fmt.Sprintf("%s(%s)", locatorMethod, locatorValue),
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
