package importer

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/parser"
)

// ParseSeleniumFiles is the Selenium equivalent of ParseFiles.
// Rather than shelling out to the Node.js AST parser (TypeScript/JavaScript only),
// this uses regex-based extraction on Java or Python source directly.
func ParseSeleniumFiles(index *FileIndex, _ *DependencyGraph) (*ASTCache, []string) {
	cache := &ASTCache{
		Files:       make(map[string]*parser.ASTParseResult),
		ClassFields: make(map[string]map[string]parser.ASTClassField),
	}
	var warnings []string

	switch index.Language {
	case "python":
		warnings = parseSeleniumPython(index, cache)
	default:
		warnings = parseSeleniumJavaWithPOM(index, cache)
	}
	return cache, warnings
}

// ─── Java POM-aware parser ──────────────────────────────────────

// javaElement holds a WebElement field's selector, parsed from @FindBy.
type javaElement struct {
	SelectorType string // normalised: css, xpath, text, name, id
	Selector     string // the locator value
}

// javaClassDef is a parsed representation of one Java class.
type javaClassDef struct {
	Name     string
	Elements map[string]javaElement // @FindBy WebElement field name → element info
	Methods  map[string]string      // method name → body text (between { })
	Fields   map[string]string      // declared field: varName → typeName
}

var (
	// matches @Test, @Test(priority=1), @Test(groups={"x"}) etc.
	javaTestMethodRe = regexp.MustCompile(`(?m)@Test(?:\([^)]*\))?\s+(?:(?:public|protected|private|static|final)\s+)*\w+\s+(\w+)\s*\(`)
	javaClassNameRe  = regexp.MustCompile(`(?m)(?:public\s+)?class\s+(\w+)`)

	// @FindBy with optional interleaved annotations like @CacheLookup
	javaFindByRe = regexp.MustCompile(`@FindBy\(([^)]+)\)\s*(?:@\w+(?:\([^)]*\))?\s*)*WebElement\s+(\w+)`)

	// field declarations in a class body — handles optional access/other modifiers:
	//   LoginPage loginPage;
	//   private LoginPage loginPage;
	//   private static final LoginPage loginPage = ...;
	javaFieldDeclRe = regexp.MustCompile(`(?m)^\s+(?:(?:public|protected|private|static|final|volatile|transient)\s+)*([A-Z]\w*)\s+(\w+)\s*[;=]`)

	// method signatures (non-constructor, non-annotation)
	javaMethodSigRe = regexp.MustCompile(`(?m)(?:public|protected|private)\s+(?:static\s+)?(?:[\w<>\[\]]+\s+)+(\w+)\s*\([^)]*\)\s*(?:throws\s+[\w,\s]+)?(?:\{|$)`)

	// direct driver calls
	javaDriverGetRe     = regexp.MustCompile(`driver\.(?:get|navigate\(\)\.to)\(["']([^"']+)["']\)`)
	javaFindClickRe     = regexp.MustCompile(`driver\.findElement\(By\.(\w+)\(["']([^"']+)["']\)\)\.(\w+)\((?:["']([^"']*?)["'])?\)`)
	javaDriverQuitRe    = regexp.MustCompile(`driver\.(?:quit|close)\(\)`)
	javaExecuteScriptRe = regexp.MustCompile(`(?:js|driver)\.executeScript\(`)

	// Wait regexes — split by type for smart classification
	javaWebDriverWaitRe      = regexp.MustCompile(`new\s+WebDriverWait\s*\(`)
	javaFluentWaitRe         = regexp.MustCompile(`new\s+FluentWait\s*\(`)
	javaWaitUntilConditionRe = regexp.MustCompile(`\.until\s*\(\s*ExpectedConditions\.(\w+)\s*\(`)

	// WebElement field action calls: fieldName.action(args)
	javaWeActionRe = regexp.MustCompile(`(\w+)\.(click|sendKeys|clear|submit|isDisplayed|isEnabled|isSelected|getText|getAttribute)\(([^)]*)\)`)

	// Assert / assertTrue / assertEquals etc.
	javaAssertMethodRe = regexp.MustCompile(`Assert\.(\w+)\(`)

	// Specific Assert patterns (checked before generic Assert.*)
	javaAssertTitleRe = regexp.MustCompile(`assertEquals\s*\(\s*driver\.getTitle\(\)\s*,\s*["']([^"']+)["']\)`)
	javaAssertURLRe   = regexp.MustCompile(`assertTrue\s*\(\s*driver\.getCurrentUrl\(\)\.contains\s*\(\s*["']([^"']+)["']\s*\)\s*\)`)

	// Boolean assertion provenance resolution
	javaBooleanVarRe          = regexp.MustCompile(`boolean\s+(\w+)\s*=\s*([^;\n]+)`)
	javaIsDisplayedFieldRe    = regexp.MustCompile(`(\w+)\.isDisplayed\(\)`)
	javaFindIsDisplayedRe     = regexp.MustCompile(`driver\.findElement\s*\(\s*By\.(\w+)\s*\(\s*["']([^"']+)["']\s*\)\s*\)\.isDisplayed\(\)`)
	javaReturnIsDisplayedRe   = regexp.MustCompile(`return\s+(\w+)\.isDisplayed\(\)`)
	javaReturnFindIsDisplayedRe = regexp.MustCompile(`return\s+driver\.findElement\s*\(\s*By\.(\w+)\s*\(\s*["']([^"']+)["']\s*\)\s*\)\.isDisplayed\(\)`)
	javaAssertSimpleBoolRe    = regexp.MustCompile(`(?:Assert\.)?assert(True|False)\s*\(\s*(\w+)\s*\)`)
	javaAssertMethodCallBoolRe = regexp.MustCompile(`(?:Assert\.)?assert(True|False)\s*\(\s*(\w+)\.(\w+)\s*\(\s*\)\s*\)`)
	javaAssertNoReceiverBoolRe = regexp.MustCompile(`(?:Assert\.)?assert(True|False)\s*\(\s*(\w+)\s*\(\s*\)\s*\)`)

	// driver.switchTo() variants
	javaSwitchToAlertRe  = regexp.MustCompile(`driver\.switchTo\(\)\.alert\(\)`)
	javaSwitchToFrameRe  = regexp.MustCompile(`driver\.switchTo\(\)\.frame\(([^)]+)\)`)
	javaSwitchToWindowRe = regexp.MustCompile(`driver\.switchTo\(\)\.window\(([^)]+)\)`)

	// Select dropdown
	javaSelectVisibleRe = regexp.MustCompile(`new\s+Select\s*\((\w+)\)\.selectByVisibleText\(["']([^"']+)["']\)`)
	javaSelectValueRe   = regexp.MustCompile(`new\s+Select\s*\((\w+)\)\.selectByValue\(["']([^"']+)["']\)`)

	// Actions API composite
	javaActionsRe = regexp.MustCompile(`new\s+Actions\s*\(\s*driver\s*\)`)

	// Setup lifecycle — skip as steps
	javaMaximizeRe = regexp.MustCompile(`driver\.manage\(\)\.window\(\)\.maximize\(\)`)

	// Phase 5: WebElement variable assignment (e.g. WebElement btn = driver.findElement(By.id("x")))
	javaWebElementVarRe = regexp.MustCompile(`WebElement\s+(\w+)\s*=\s*driver\.findElement\s*\(\s*By\.(\w+)\s*\(\s*["']([^"']+)["']\s*\)\s*\)`)

	// page-object method call: varName.methodName(args)  — low priority
	javaPageCallRe = regexp.MustCompile(`(\w+)\.(\w+)\(([^)]*)\)`)
)

// ── parseSeleniumJavaWithPOM ───────────────────────────────────

func parseSeleniumJavaWithPOM(index *FileIndex, cache *ASTCache) []string {
	var warnings []string

	// Build class registry from ALL files (spec + helper).
	allFiles := append(index.SpecFiles, index.HelperFiles...)
	registry := buildJavaClassRegistry(allFiles)

	for _, f := range index.SpecFiles {
		cls := registry[classNameFromContent(f.Content)]
		if cls == nil {
			warnings = append(warnings, fmt.Sprintf("selenium java parser: could not parse class from %s", f.RelPath))
			continue
		}

		result := buildJavaASTResultPOM(f.RelPath, f.Content, cls, registry)
		if result != nil {
			cache.Files[f.RelPath] = result
		} else {
			warnings = append(warnings, fmt.Sprintf("selenium java parser: no @Test methods found in %s", f.RelPath))
		}
	}
	return warnings
}

// buildJavaClassRegistry parses every file and returns a name → classdef map.
func buildJavaClassRegistry(files []DiscoveredFile) map[string]*javaClassDef {
	registry := make(map[string]*javaClassDef)
	for _, f := range files {
		cls := parseJavaClass(f.Content, f.RelPath)
		if cls != nil && cls.Name != "" {
			registry[cls.Name] = cls
		}
	}
	return registry
}

// parseJavaClass extracts class name, @FindBy elements, declared fields, and method bodies.
func parseJavaClass(content, _ string) *javaClassDef {
	cls := &javaClassDef{
		Elements: make(map[string]javaElement),
		Methods:  make(map[string]string),
		Fields:   make(map[string]string),
	}

	// Class name
	if m := javaClassNameRe.FindStringSubmatch(content); len(m) > 1 {
		cls.Name = m[1]
	}

	// @FindBy WebElement fields
	for _, m := range javaFindByRe.FindAllStringSubmatch(content, -1) {
		attrStr, fieldName := m[1], m[2]
		st, sel := parseFindByAttr(attrStr)
		if sel != "" {
			cls.Elements[fieldName] = javaElement{SelectorType: st, Selector: sel}
		}
	}

	// Declared reference-type fields (for page-object variable types)
	for _, m := range javaFieldDeclRe.FindAllStringSubmatch(content, -1) {
		typeName, varName := m[1], m[2]
		// Skip Java primitives and common utility types
		if !isJavaPrimitive(typeName) {
			cls.Fields[varName] = typeName
		}
	}

	// Method bodies (all non-constructor methods)
	for _, sm := range javaMethodSigRe.FindAllStringSubmatchIndex(content, -1) {
		// group 1 = method name
		nameStart, nameEnd := sm[2], sm[3]
		if nameStart < 0 {
			continue
		}
		methodName := content[nameStart:nameEnd]

		// Find opening brace for this signature
		sigEnd := sm[1] // end of full match
		bracePos := strings.Index(content[sigEnd-1:], "{")
		if bracePos < 0 {
			continue
		}
		absStart := sigEnd - 1 + bracePos
		body := extractJavaMethodBody(content, absStart)
		cls.Methods[methodName] = body
	}

	return cls
}

// parseFindByAttr parses the attribute string inside @FindBy(...).
// Returns (normalised selectorType, selector value).
func parseFindByAttr(attrs string) (string, string) {
	// Try how=By.TYPE, using="value" format first
	howRe := regexp.MustCompile(`how\s*=\s*By\.(\w+)`)
	usingRe := regexp.MustCompile(`using\s*=\s*"([^"]*)"`)
	if hm := howRe.FindStringSubmatch(attrs); len(hm) > 1 {
		if um := usingRe.FindStringSubmatch(attrs); len(um) > 1 {
			return normalizeSelectorType(strings.ToLower(hm[1])), um[1]
		}
	}

	// Try key="value" pairs: xpath=, id=, name=, css=, className=, linkText=
	kvRe := regexp.MustCompile(`(\w+)\s*=\s*"([^"]*)"`)
	for _, kv := range kvRe.FindAllStringSubmatch(attrs, -1) {
		key, val := strings.ToLower(kv[1]), kv[2]
		switch key {
		case "xpath", "id", "name", "css", "classname", "class_name",
			"linktext", "link_text", "partiallinktext", "partial_link_text",
			"cssselector", "css_selector", "tagname", "tag_name":
			return normalizeSelectorType(key), val
		case "value":
			// value= without explicit type — skip, ambiguous
		}
	}
	return "css", ""
}

// buildJavaASTResultPOM creates an ASTParseResult for one test file using
// the class registry to inline page-object method calls.
func buildJavaASTResultPOM(relPath, content string, cls *javaClassDef, registry map[string]*javaClassDef) *parser.ASTParseResult {
	methods := javaTestMethodRe.FindAllStringSubmatch(content, -1)
	if len(methods) == 0 {
		return nil
	}

	result := &parser.ASTParseResult{Filename: relPath}
	suiteName := cls.Name
	if suiteName == "" {
		suiteName = relPath
	}

	var astTests []parser.ASTTest
	for _, m := range methods {
		testName := m[1]
		bodyStart := strings.Index(content, m[0])
		if bodyStart < 0 {
			continue
		}
		bodyStart = strings.Index(content[bodyStart:], "{") + bodyStart
		body := extractJavaMethodBody(content, bodyStart)

		steps := extractPOMSteps(body, cls, registry, 0)
		astTests = append(astTests, parser.ASTTest{Name: testName, Steps: steps})
	}

	result.Suites = []parser.ASTSuite{{Name: suiteName, Tests: astTests}}
	return result
}

// extractPOMSteps extracts ASTSteps from a method body with page-object awareness.
// depth caps recursive inlining at 2 levels to prevent cycles.
func extractPOMSteps(body string, owningClass *javaClassDef, registry map[string]*javaClassDef, depth int) []parser.ASTStep {
	if depth > 2 {
		return nil
	}
	var steps []parser.ASTStep
	consumed := make(map[string]bool)

	// Phase 5: Build WebElement variable map from local assignments in this body.
	varElements := make(map[string]javaElement)
	for _, m := range javaWebElementVarRe.FindAllStringSubmatch(body, -1) {
		varElements[m[1]] = javaElement{SelectorType: normalizeSelectorType(strings.ToLower(m[2])), Selector: m[3]}
		consumed[m[0]] = true
	}

	// Declare localVarTypes early so step 2.a boolean resolution can use it.
	localVarTypes := buildLocalVarTypes(owningClass)

	// Boolean variable pre-scan — resolve Assert.assertTrue(flag) back to its source expr.
	boolVars := make(map[string]string)
	for _, m := range javaBooleanVarRe.FindAllStringSubmatch(body, -1) {
		boolVars[m[1]] = strings.TrimSpace(m[2])
	}

	// Skip setup lifecycle calls (maximize etc.)
	for _, m := range javaMaximizeRe.FindAllString(body, -1) {
		consumed[m] = true
	}

	// 1. Direct driver.get / driver.navigate().to calls
	for _, m := range javaDriverGetRe.FindAllStringSubmatch(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "navigate", URL: m[1]})
		consumed[m[0]] = true
	}

	// 2. driver.findElement(By.xxx("sel")).action() — direct WebDriver API
	for _, m := range javaFindClickRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		steps = append(steps, parser.ASTStep{
			Action:       seleniumJavaMethodToAction(m[3]),
			Selector:     m[2],
			SelectorType: strings.ToLower(m[1]),
			Value:        m[4],
		})
		consumed[m[0]] = true
	}

	// 2b. Specific title/URL assertions (before generic Assert.*)
	for _, m := range javaAssertTitleRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		steps = append(steps, parser.ASTStep{Action: "assert_title", Value: m[1]})
		consumed[m[0]] = true
	}
	for _, m := range javaAssertURLRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		steps = append(steps, parser.ASTStep{Action: "assert_url", Value: m[1]})
		consumed[m[0]] = true
	}

	// 2.a Boolean assertion resolution — must run after boolVars scan, before generic Assert.*
	// Case 1: Assert.assertTrue(flag) where flag → tracked boolean var
	for _, m := range javaAssertSimpleBoolRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		negated := strings.EqualFold(m[1], "False")
		varName := m[2]
		expr, ok := boolVars[varName]
		if !ok {
			continue
		}
		step := resolveVisibilityExpr(expr, owningClass, varElements, registry, localVarTypes)
		if step == nil {
			continue
		}
		if negated {
			step.Action = "assert_hidden"
		}
		steps = append(steps, *step)
		consumed[m[0]] = true
	}
	// Case 2: Assert.assertTrue(pageObj.method()) — receiver.method() boolean assert
	for _, m := range javaAssertMethodCallBoolRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		negated := strings.EqualFold(m[1], "False")
		step := resolvePageMethodVisibility(m[2], m[3], owningClass, varElements, registry, localVarTypes)
		if step == nil {
			continue
		}
		if negated {
			step.Action = "assert_hidden"
		}
		steps = append(steps, *step)
		consumed[m[0]] = true
	}
	// Case 3: Assert.assertTrue(verifyLogo()) — no-receiver method on owning class only
	for _, m := range javaAssertNoReceiverBoolRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		negated := strings.EqualFold(m[1], "False")
		methodName := m[2]
		methodBody, ok := owningClass.Methods[methodName]
		if !ok {
			continue
		}
		step := resolveMethodBodyVisibility(methodBody, owningClass, varElements)
		if step == nil {
			continue
		}
		if negated {
			step.Action = "assert_hidden"
		}
		steps = append(steps, *step)
		consumed[m[0]] = true
	}

	// 2c. driver.switchTo() variants
	for _, m := range javaSwitchToAlertRe.FindAllString(body, -1) {
		if consumed[m] {
			continue
		}
		steps = append(steps, parser.ASTStep{Action: "switch_alert"})
		consumed[m] = true
	}
	for _, m := range javaSwitchToFrameRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		steps = append(steps, parser.ASTStep{Action: "switch_frame", Value: strings.TrimSpace(m[1])})
		consumed[m[0]] = true
	}
	for _, m := range javaSwitchToWindowRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		steps = append(steps, parser.ASTStep{Action: "switch_window", Value: strings.TrimSpace(m[1])})
		consumed[m[0]] = true
	}

	// 2d. Select dropdown
	for _, m := range javaSelectVisibleRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		el, found := varElements[m[1]]
		if !found {
			el = owningClass.Elements[m[1]]
		}
		step := parser.ASTStep{Action: "select_option", Value: m[2]}
		if found || owningClass.Elements[m[1]].Selector != "" {
			step.Selector = el.Selector
			step.SelectorType = el.SelectorType
		}
		steps = append(steps, step)
		consumed[m[0]] = true
	}
	for _, m := range javaSelectValueRe.FindAllStringSubmatch(body, -1) {
		if consumed[m[0]] {
			continue
		}
		el, found := varElements[m[1]]
		if !found {
			el = owningClass.Elements[m[1]]
		}
		step := parser.ASTStep{Action: "select_option", Value: m[2]}
		if found || owningClass.Elements[m[1]].Selector != "" {
			step.Selector = el.Selector
			step.SelectorType = el.SelectorType
		}
		steps = append(steps, step)
		consumed[m[0]] = true
	}

	// 2e. Actions API composite
	for _, m := range javaActionsRe.FindAllString(body, -1) {
		if consumed[m] {
			continue
		}
		steps = append(steps, parser.ASTStep{Action: "actions_composite"})
		consumed[m] = true
	}

	// 3. WebElement field calls — checks owningClass.Elements AND varElements (Phase 5)
	for _, m := range javaWeActionRe.FindAllStringSubmatch(body, -1) {
		fieldName, action, arg := m[1], m[2], m[3]
		if consumed[m[0]] {
			continue
		}
		el, ok := owningClass.Elements[fieldName]
		if !ok {
			el, ok = varElements[fieldName]
		}
		if !ok {
			continue
		}
		consumed[m[0]] = true
		steps = append(steps, parser.ASTStep{
			Action:       seleniumJavaMethodToAction(action),
			Selector:     el.Selector,
			SelectorType: el.SelectorType,
			Value:        stripQuotes(arg),
		})
	}

	// 4. Assert.* calls (generic fallback — unresolved; semantic analyzer downgrades to runtime)
	for _, m := range javaAssertMethodRe.FindAllStringSubmatchIndex(body, -1) {
		assertCall := body[m[0]:findClosingParen(body, m[1]-1)]
		if consumed[assertCall] {
			continue
		}
		consumed[assertCall] = true
		steps = append(steps, parser.ASTStep{Action: "assert_unresolved", Value: assertCall})
	}

	// 5. Page-object method calls: varName.method(args)
	inlinedCalls := make(map[string]bool)
	for _, m := range javaPageCallRe.FindAllStringSubmatch(body, -1) {
		varName, methodName := m[1], m[2]
		callKey := varName + "." + methodName
		if consumed[m[0]] || inlinedCalls[callKey] {
			continue
		}
		if isKnownNonPagePrefix(varName) {
			continue
		}
		typeName, ok := localVarTypes[varName]
		if !ok {
			continue
		}
		pageCls, ok := registry[typeName]
		if !ok {
			continue
		}
		methodBody, ok := pageCls.Methods[methodName]
		if !ok {
			continue
		}
		inlinedCalls[callKey] = true
		inlined := extractPOMSteps(methodBody, pageCls, registry, depth+1)
		steps = append(steps, inlined...)
	}

	// 6. driver.quit / driver.close — teardown, skip
	_ = javaDriverQuitRe

	// 7. Wait handling — smart classification by ExpectedConditions condition type.
	// If ExpectedConditions.xxx( is found, classify it (native or runtime).
	// If WebDriverWait present but no ExpectedConditions → emit runtime webDriverWait.
	hasEC := false
	for _, m := range javaWaitUntilConditionRe.FindAllStringSubmatch(body, -1) {
		hasEC = true
		steps = append(steps, classifyExpectedConditionStep(m[1]))
	}
	if !hasEC {
		for range javaWebDriverWaitRe.FindAllString(body, -1) {
			steps = append(steps, parser.ASTStep{Action: "webDriverWait"})
		}
	}
	for range javaFluentWaitRe.FindAllString(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "fluentWait"})
	}
	for range javaExecuteScriptRe.FindAllString(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "executeScript"})
	}

	return steps
}

// classifyExpectedConditionStep maps an ExpectedConditions condition name to the
// appropriate ASTStep. Unknown conditions fall back to webDriverWait (runtime).
func classifyExpectedConditionStep(condition string) parser.ASTStep {
	switch condition {
	case "visibilityOf", "visibilityOfElementLocated", "presenceOfElementLocated", "elementToBeClickable":
		return parser.ASTStep{Action: "wait_visible"}
	case "urlContains", "urlMatches", "urlToBe":
		return parser.ASTStep{Action: "assert_url"}
	case "titleContains", "titleIs":
		return parser.ASTStep{Action: "assert_title"}
	default:
		return parser.ASTStep{Action: "webDriverWait"}
	}
}

// resolveVisibilityExpr attempts to extract a selector from an isDisplayed() expression.
// Returns a partially-built ASTStep with Action/Selector/SelectorType set, or nil if unresolvable.
func resolveVisibilityExpr(expr string, cls *javaClassDef, varElements map[string]javaElement,
	registry map[string]*javaClassDef, localVarTypes map[string]string) *parser.ASTStep {

	// driver.findElement(By.xxx("sel")).isDisplayed()
	if m := javaFindIsDisplayedRe.FindStringSubmatch(expr); len(m) > 2 {
		return &parser.ASTStep{
			Action:       "assert_visible",
			Selector:     m[2],
			SelectorType: normalizeSelectorType(strings.ToLower(m[1])),
		}
	}

	// fieldName.isDisplayed() — check @FindBy elements then varElements
	if m := javaIsDisplayedFieldRe.FindStringSubmatch(expr); len(m) > 1 {
		fieldName := m[1]
		if el, ok := cls.Elements[fieldName]; ok {
			return &parser.ASTStep{Action: "assert_visible", Selector: el.Selector, SelectorType: el.SelectorType}
		}
		if el, ok := varElements[fieldName]; ok {
			return &parser.ASTStep{Action: "assert_visible", Selector: el.Selector, SelectorType: el.SelectorType}
		}
		// fieldName is a page-object variable — try resolving through its type
		return resolvePageMethodVisibility(fieldName, "isDisplayed", cls, varElements, registry, localVarTypes)
	}

	// pageObj.method() — treat the whole expression as a receiver.method() call
	if m := javaPageCallRe.FindStringSubmatch(expr); len(m) > 2 {
		return resolvePageMethodVisibility(m[1], m[2], cls, varElements, registry, localVarTypes)
	}

	// method() — no-receiver call on owning class (e.g. boolean flag = verifyLogo())
	// Scope: owning class only; inherited base-class methods out of scope for this iteration.
	if m := regexp.MustCompile(`^(\w+)\s*\(\s*\)$`).FindStringSubmatch(strings.TrimSpace(expr)); len(m) > 1 {
		if methodBody, ok := cls.Methods[m[1]]; ok {
			return resolveMethodBodyVisibility(methodBody, cls, varElements)
		}
	}
	return nil
}

// resolvePageMethodVisibility resolves varName.methodName() when the method body contains
// a simple return fieldName.isDisplayed() or return driver.findElement(...).isDisplayed().
func resolvePageMethodVisibility(varName, methodName string, cls *javaClassDef, varElements map[string]javaElement,
	registry map[string]*javaClassDef, localVarTypes map[string]string) *parser.ASTStep {

	if isKnownNonPagePrefix(varName) {
		return nil
	}
	typeName, ok := localVarTypes[varName]
	if !ok {
		return nil
	}
	pageCls, ok := registry[typeName]
	if !ok {
		return nil
	}
	methodBody, ok := pageCls.Methods[methodName]
	if !ok {
		return nil
	}
	return resolveMethodBodyVisibility(methodBody, pageCls, varElements)
}

// resolveMethodBodyVisibility inspects a method body for simple return isDisplayed() patterns.
// Used for receiver-method, no-receiver-method, and boolean-var resolution paths.
func resolveMethodBodyVisibility(methodBody string, cls *javaClassDef, varElements map[string]javaElement) *parser.ASTStep {
	// return driver.findElement(By.xxx("sel")).isDisplayed()
	if m := javaReturnFindIsDisplayedRe.FindStringSubmatch(methodBody); len(m) > 2 {
		return &parser.ASTStep{
			Action:       "assert_visible",
			Selector:     m[2],
			SelectorType: normalizeSelectorType(strings.ToLower(m[1])),
		}
	}
	// return fieldName.isDisplayed()
	if m := javaReturnIsDisplayedRe.FindStringSubmatch(methodBody); len(m) > 1 {
		fieldName := m[1]
		if el, ok := cls.Elements[fieldName]; ok {
			return &parser.ASTStep{Action: "assert_visible", Selector: el.Selector, SelectorType: el.SelectorType}
		}
		if el, ok := varElements[fieldName]; ok {
			return &parser.ASTStep{Action: "assert_visible", Selector: el.Selector, SelectorType: el.SelectorType}
		}
	}
	return nil
}

// buildLocalVarTypes returns a map of varName → typeName from the class's field declarations.
func buildLocalVarTypes(cls *javaClassDef) map[string]string {
	if cls == nil {
		return nil
	}
	return cls.Fields
}

// findClosingParen returns the index just after the closing ')' of a call
// starting at openPos in content. Falls back to the end of the line.
func findClosingParen(content string, openPos int) int {
	if openPos >= len(content) {
		return len(content)
	}
	depth := 0
	for i := openPos; i < len(content); i++ {
		switch content[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		case '\n':
			if depth == 0 {
				return i
			}
		}
	}
	return len(content)
}

// classNameFromContent extracts the first class name from Java source.
func classNameFromContent(content string) string {
	if m := javaClassNameRe.FindStringSubmatch(content); len(m) > 1 {
		return m[1]
	}
	return ""
}

// isJavaPrimitive returns true for primitive types and common non-page types
// we don't want to treat as page-object references.
func isJavaPrimitive(t string) bool {
	switch t {
	case "int", "long", "double", "float", "boolean", "char", "byte", "short",
		"void", "String", "Integer", "Long", "Double", "Float", "Boolean",
		"Object", "List", "Map", "Set", "File", "WebDriver", "WebElement",
		"JavascriptExecutor", "Actions", "WebDriverWait", "FluentWait",
		"ChromeDriver", "FirefoxDriver", "EdgeDriver", "RemoteWebDriver":
		return true
	}
	return false
}

// isKnownNonPagePrefix returns true for variable names that are never page objects.
func isKnownNonPagePrefix(name string) bool {
	switch name {
	case "Assert", "driver", "js", "action", "wait", "System", "Thread",
		"PageFactory", "By", "Keys", "ExpectedConditions", "Duration",
		"TimeUnit", "log", "logger", "prop", "config":
		return true
	}
	return false
}

// stripQuotes removes surrounding single or double quotes from a string.
func stripQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

// extractJavaMethodBody returns the content between the opening and closing brace
// of the first { } block found at or after pos.
func extractJavaMethodBody(content string, pos int) string {
	depth := 0
	start := -1
	for i := pos; i < len(content); i++ {
		switch content[i] {
		case '{':
			depth++
			if start < 0 {
				start = i
			}
		case '}':
			depth--
			if depth == 0 && start >= 0 {
				return content[start+1 : i]
			}
		}
	}
	return ""
}

func seleniumJavaMethodToAction(method string) string {
	switch method {
	case "click":
		return "click"
	case "sendKeys":
		return "fill"
	case "clear":
		return "clear"
	case "submit":
		return "submit"
	case "getText":
		return "capture_text"
	case "getAttribute":
		return "capture_attribute"
	case "isDisplayed", "isEnabled", "isSelected":
		return "assert_visible"
	default:
		return method
	}
}

// ─── Python parser ─────────────────────────────────────────────

var (
	pyTestFuncRe  = regexp.MustCompile(`(?m)^def (test_\w+)\s*\(`)
	pyClassRe     = regexp.MustCompile(`(?m)^class (\w+)`)
	pyFindClickRe = regexp.MustCompile(
		`driver\.find_element\(By\.(\w+),\s*["']([^"']+)["']\)\.(\w+)\((?:["']([^"']*?)["'])?\)`)
	pyNavigateRe = regexp.MustCompile(`driver\.get\(["']([^"']+)["']\)`)
	pyAssertRe   = regexp.MustCompile(`(?m)^\s+assert\s+(.+)`)
	pyWaitRe     = regexp.MustCompile(`WebDriverWait\s*\(`)
	pyExecRe     = regexp.MustCompile(`driver\.execute_script\(`)
)

func parseSeleniumPython(index *FileIndex, cache *ASTCache) []string {
	var warnings []string
	for _, f := range index.SpecFiles {
		result := buildPythonASTResult(f.RelPath, f.Content)
		if result != nil {
			cache.Files[f.RelPath] = result
		} else {
			warnings = append(warnings, fmt.Sprintf("selenium python parser: no test_ functions found in %s", f.RelPath))
		}
	}
	return warnings
}

func buildPythonASTResult(relPath, content string) *parser.ASTParseResult {
	funcs := pyTestFuncRe.FindAllStringSubmatch(content, -1)
	if len(funcs) == 0 {
		return nil
	}

	suiteName := relPath
	if m := pyClassRe.FindStringSubmatch(content); len(m) > 1 {
		suiteName = m[1]
	}

	result := &parser.ASTParseResult{Filename: relPath}
	lines := strings.Split(content, "\n")
	var astTests []parser.ASTTest

	for _, fm := range funcs {
		body := extractPythonFuncBody(lines, fm[1])
		astTests = append(astTests, parser.ASTTest{
			Name:  fm[1],
			Steps: extractSeleniumPythonSteps(body),
		})
	}

	result.Suites = []parser.ASTSuite{{Name: suiteName, Tests: astTests}}
	return result
}

// extractPythonFuncBody returns the body of the named def block.
func extractPythonFuncBody(lines []string, funcName string) string {
	prefix := "def " + funcName
	var body strings.Builder
	inFunc := false
	baseIndent := -1

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFunc {
			if strings.Contains(line, prefix) {
				inFunc = true
				baseIndent = len(line) - len(strings.TrimLeft(line, " \t"))
			}
			continue
		}
		if trimmed == "" {
			body.WriteString("\n")
			continue
		}
		currentIndent := len(line) - len(strings.TrimLeft(line, " \t"))
		if currentIndent <= baseIndent {
			break
		}
		body.WriteString(line + "\n")
	}
	return body.String()
}

func extractSeleniumPythonSteps(body string) []parser.ASTStep {
	var steps []parser.ASTStep

	for _, m := range pyNavigateRe.FindAllStringSubmatch(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "navigate", URL: m[1]})
	}
	for _, m := range pyFindClickRe.FindAllStringSubmatch(body, -1) {
		steps = append(steps, parser.ASTStep{
			Action:       seleniumPythonMethodToAction(m[3]),
			Selector:     m[2],
			SelectorType: strings.ToLower(m[1]),
			Value:        m[4],
		})
	}
	for _, m := range pyAssertRe.FindAllStringSubmatch(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "assert", Value: strings.TrimSpace(m[1])})
	}
	for range pyWaitRe.FindAllString(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "webDriverWait"})
	}
	for range pyExecRe.FindAllString(body, -1) {
		steps = append(steps, parser.ASTStep{Action: "executeScript"})
	}
	return steps
}

func seleniumPythonMethodToAction(method string) string {
	switch method {
	case "click":
		return "click"
	case "send_keys":
		return "fill"
	case "clear":
		return "clear"
	case "text":
		return "capture_text"
	case "get_attribute":
		return "capture_attribute"
	case "is_displayed", "is_enabled":
		return "assert_visible"
	default:
		return method
	}
}
