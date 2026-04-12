package parser

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// --------------------------------------------------------------------------
// Types matching the AST parser JSON output
// --------------------------------------------------------------------------

// ASTParseResult is the top-level JSON returned by ast-parser/parse.js
type ASTParseResult struct {
	Filename              string               `json:"filename"`
	Imports               []ASTImport          `json:"imports"`
	Constants             []ASTConstant        `json:"constants"`
	TestUseConfig         ASTTestUseConfig     `json:"testUseConfig"`
	Fixtures              []ASTFixture         `json:"fixtures"`
	FixtureClassMap       []ASTFixtureClassMap `json:"fixtureClassMap"`
	ClassDefs             []ASTClassDef        `json:"classDefs"`
	Helpers               []ASTHelper          `json:"helpers"`
	Suites                []ASTSuite           `json:"suites"`
	EnvRefs               []ASTEnvRef          `json:"envRefs"`
	TemplateVars          []ASTTemplateVar     `json:"templateVars"`
	DynamicPatterns       []ASTDynamicPattern  `json:"dynamicPatterns"`
	UnresolvedExpressions []ASTUnresolved      `json:"unresolvedExpressions"`
	APICalls              []ASTStep            `json:"apiCalls"`
	// RuntimeVars maps variable names to their capture metadata (source, method, producer info).
	// Populated for variables captured via textContent(), inputValue(), getAttribute(), response.json(), etc.
	RuntimeVars map[string]map[string]interface{} `json:"runtimeVars,omitempty"`
	Error       string                            `json:"error,omitempty"`
}

type ASTImport struct {
	Source     string          `json:"source"`
	Specifiers []ASTImportSpec `json:"specifiers"`
}

type ASTImportSpec struct {
	Local    string `json:"local"`
	Imported string `json:"imported"`
	Type     string `json:"type"`
}

type ASTConstant struct {
	Name  string      `json:"name"`
	Value interface{} `json:"value"`
	Kind  string      `json:"kind"`
}

type ASTTestUseConfig struct {
	BaseURL          string            `json:"baseURL"`
	ExtraHTTPHeaders map[string]string `json:"extraHTTPHeaders"`
	StorageState     string            `json:"storageState"`
}

type ASTFixture struct {
	Name string `json:"name"`
}

// ASTFixtureClassMap maps a fixture name to a class name from test.extend({}).
type ASTFixtureClassMap struct {
	FixtureName string `json:"fixtureName"`
	ClassName   string `json:"className"`
}

// ASTClassDef holds a class definition with its methods and their extracted steps.
type ASTClassDef struct {
	Name    string           `json:"name"`
	Methods []ASTClassMethod `json:"methods"`
	// Fields maps field name → { selector, selectorType } for POM locator fields.
	Fields map[string]ASTClassField `json:"fields,omitempty"`
}

// ASTClassField is a resolved POM locator (e.g. readonly addToCart = this.page.getByRole(...))
type ASTClassField struct {
	Selector     string `json:"selector"`
	SelectorType string `json:"selectorType"`
}

// ASTClassMethod holds a single class method with its extracted Playwright steps.
type ASTClassMethod struct {
	Name   string    `json:"name"`
	Params []string  `json:"params"`
	Async  bool      `json:"async"`
	Steps  []ASTStep `json:"steps"`
}

type ASTHelper struct {
	Name   string    `json:"name"`
	Params []string  `json:"params"`
	Async  bool      `json:"async"`
	Steps  []ASTStep `json:"steps,omitempty"`
}

type ASTSuite struct {
	Name      string    `json:"name"`
	Tests     []ASTTest `json:"tests"`
	AfterEach []ASTStep `json:"afterEach"`
	IsDefault bool      `json:"isDefault"`
}

type ASTTestEach struct {
	RowCount int            `json:"rowCount"`
	FirstRow interface{}    `json:"firstRow"`
	Injected map[string]string `json:"injected"`
}

type ASTTest struct {
	Name     string       `json:"name"`
	Steps    []ASTStep    `json:"steps"`
	TestEach *ASTTestEach `json:"testEach,omitempty"`
}

type ASTStep struct {
	Type              string                 `json:"type"`
	Action            string                 `json:"action"`
	Method            string                 `json:"method,omitempty"`
	URL               string                 `json:"url,omitempty"`
	Selector          string                 `json:"selector,omitempty"`
	SelectorType      string                 `json:"selectorType,omitempty"`
	Value             string                 `json:"value,omitempty"`
	Target            string                 `json:"target,omitempty"`
	Description       string                 `json:"description,omitempty"`
	Headers           map[string]string      `json:"headers,omitempty"`
	Body              interface{}            `json:"body,omitempty"`
	ResultVar         string                 `json:"resultVar,omitempty"`
	MatcherExpression string                 `json:"matcher_expression,omitempty"`
	Negated           bool                   `json:"negated,omitempty"`
	SubjectLabel      string                 `json:"subject_label,omitempty"`
	Metadata          map[string]interface{} `json:"metadata,omitempty"`
}

type ASTEnvRef struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

type ASTTemplateVar struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

type ASTDynamicPattern struct {
	Type       string `json:"type"`       // timestamp, uuid, faker, random, nanoid
	Expression string `json:"expression"` // Date.now(), faker.internet.email(), etc.
}

type ASTUnresolved struct {
	Expression string `json:"expression"`
	Context    string `json:"context"`
	Reason     string `json:"reason,omitempty"`
}

// --------------------------------------------------------------------------
// AST parser invocation
// --------------------------------------------------------------------------

// astParserDir returns the path to the ast-parser directory.
func astParserDir() string {
	// Locate parse.js relative to this Go source file
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "ast-parser")
}

// RunASTParser invokes the Node.js AST parser on the given script content.
// It writes content to stdin and captures JSON from stdout.
func RunASTParser(content string, filename string) (*ASTParseResult, error) {
	parserDir := astParserDir()
	parseJS := filepath.Join(parserDir, "parse.js")

	cmd := exec.Command("node", parseJS, "--filename", filename)
	cmd.Stdin = strings.NewReader(content)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("ast parser error: %s", string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("ast parser exec error: %w", err)
	}

	var result ASTParseResult
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("ast parser JSON error: %w", err)
	}

	if result.Error != "" {
		return nil, fmt.Errorf("ast parser: %s", result.Error)
	}

	return &result, nil
}

// --------------------------------------------------------------------------
// Conversion: ASTParseResult → []ParsedSuite (existing model)
// --------------------------------------------------------------------------

// ConvertASTToSuites converts AST parse output into the ParsedSuite model
// used by the rest of the pipeline (classification, test data detection, etc.)
func ConvertASTToSuites(ast *ASTParseResult) []ParsedSuite {
	var suites []ParsedSuite

	for _, astSuite := range ast.Suites {
		ps := ParsedSuite{
			Name:       astSuite.Name,
			SourceFile: ast.Filename,
			BaseURL:    ast.TestUseConfig.BaseURL,
		}

		for _, astTest := range astSuite.Tests {
			tc := ParsedTestCase{
				Name:        astTest.Name,
				Description: fmt.Sprintf("Imported from Playwright: %s", astTest.Name),
				Priority:    "medium",
				SourceFile:  ast.Filename,
			}

			for i, astStep := range astTest.Steps {
				step := convertASTStep(astStep, i+1, ast)
				tc.Steps = append(tc.Steps, step)
			}

			// Auto-tag and classify
			tc.Tags = autoTagTestCase(tc.Name, ps.Name)
			classification := classifyTestCase(tc.Steps)
			if classification == "api" {
				tc.TestType = "api"
			} else if classification == "component" {
				tc.TestType = "component"
			} else {
				tc.TestType = detectTestType(tc.Name, ps.Name)
			}
			tc.Priority = detectPriority(tc.Name, tc.Tags)

			ps.TestCases = append(ps.TestCases, tc)
		}

		suites = append(suites, ps)
	}

	return suites
}

func convertASTStep(s ASTStep, stepNum int, ast *ASTParseResult) models.TestStep {
	step := models.TestStep{
		StepNumber:   stepNum,
		Type:         s.Type,
		Action:       s.Action,
		Description:  s.Description,
		Target:       s.Target,
		Selector:     s.Selector,
		SelectorType: s.SelectorType,
		Value:        s.Value,
		URL:          s.URL,
	}

	// Resolve full URL for API steps using baseURL
	if s.Type == "api" && s.URL != "" && !strings.HasPrefix(s.URL, "http") && ast.TestUseConfig.BaseURL != "" {
		step.URL = strings.TrimRight(ast.TestUseConfig.BaseURL, "/") + "/" + strings.TrimLeft(s.URL, "/")
	}

	// Merge default headers with step-specific headers for API calls
	if s.Type == "api" {
		mergedHeaders := make(map[string]interface{})
		for k, v := range ast.TestUseConfig.ExtraHTTPHeaders {
			mergedHeaders[k] = v
		}
		for k, v := range s.Headers {
			mergedHeaders[k] = v
		}
		if len(mergedHeaders) > 0 {
			step.Metadata = mergedHeaders
		}

		// If body is present, serialize to JSON string
		if s.Body != nil {
			bodyJSON, err := json.Marshal(s.Body)
			if err == nil {
				step.Value = string(bodyJSON)
			}
		}
	}

	return step
}

// --------------------------------------------------------------------------
// Extract additional data from AST result
// --------------------------------------------------------------------------

// ExtractASTEnvVars returns all environment variable names referenced in the script.
func ExtractASTEnvVars(ast *ASTParseResult) []string {
	seen := map[string]bool{}
	var vars []string
	for _, ref := range ast.EnvRefs {
		if !seen[ref.Name] {
			vars = append(vars, ref.Name)
			seen[ref.Name] = true
		}
	}
	return vars
}

// ExtractASTTemplateVars returns all template variable names.
func ExtractASTTemplateVars(ast *ASTParseResult) []string {
	seen := map[string]bool{}
	var vars []string
	for _, ref := range ast.TemplateVars {
		if !seen[ref.Name] {
			vars = append(vars, ref.Name)
			seen[ref.Name] = true
		}
	}
	return vars
}

// ASTDerivedHeaders inspects the test.use config headers for patterns
// like "Bearer ${VAR}" and returns them as DerivedHeader models.
func ASTDerivedHeaders(ast *ASTParseResult) []models.DerivedHeader {
	var headers []models.DerivedHeader
	schemeRe := strings.NewReplacer() // just for readability
	_ = schemeRe

	for name, value := range ast.TestUseConfig.ExtraHTTPHeaders {
		// Check if value matches pattern: "Scheme ${VAR_NAME}"
		if idx := strings.Index(value, "${"); idx >= 0 {
			endIdx := strings.Index(value[idx:], "}")
			if endIdx < 0 {
				continue
			}
			varName := value[idx+2 : idx+endIdx]
			scheme := strings.TrimSpace(value[:idx])
			headers = append(headers, models.DerivedHeader{
				Name:      name,
				Value:     value,
				Scheme:    scheme,
				DependsOn: varName,
			})
		}
	}
	return headers
}

// ExtractASTConstants returns a map of constant name → string value.
func ExtractASTConstants(ast *ASTParseResult) map[string]string {
	consts := make(map[string]string)
	for _, c := range ast.Constants {
		if s, ok := c.Value.(string); ok {
			consts[c.Name] = s
		}
	}
	return consts
}

// HasDynamicPattern checks if the AST result contains a specific dynamic pattern type.
func HasDynamicPattern(ast *ASTParseResult, patternType string) bool {
	for _, p := range ast.DynamicPatterns {
		if p.Type == patternType {
			return true
		}
	}
	return false
}
