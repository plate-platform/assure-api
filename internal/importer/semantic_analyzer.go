package importer

import (
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
)

// ─── Stage 4: Semantic Analyser ────────────────────────────────
//
// Goal: Convert framework-specific AST constructs into a
// framework-agnostic semantic model. This is the layer that
// enables multi-framework support — only the mapping needs to
// change for each framework.
//
// Input:  ASTCache + FileIndex
// Output: SemanticModel

// AnalyzeSemantics converts AST results into a semantic model.
func AnalyzeSemantics(cache *ASTCache, index *FileIndex) (*SemanticModel, []string) {
	var warnings []string
	model := &SemanticModel{
		Config: SemanticConfig{
			BaseURL:         index.BaseURL,
			TestIdAttribute: index.TestIdAttribute,
		},
	}

	// Process each spec file's AST
	for relPath, ast := range cache.Files {
		// Only build suites from spec files
		isSpec := false
		for _, sf := range index.SpecFiles {
			if sf.RelPath == relPath {
				isSpec = true
				break
			}
		}
		if !isSpec {
			continue
		}

		// Merge per-file config
		if ast.TestUseConfig.BaseURL != "" && model.Config.BaseURL == "" {
			model.Config.BaseURL = ast.TestUseConfig.BaseURL
		}
		if len(ast.TestUseConfig.ExtraHTTPHeaders) > 0 {
			if model.Config.ExtraHTTPHeaders == nil {
				model.Config.ExtraHTTPHeaders = make(map[string]string)
			}
			for k, v := range ast.TestUseConfig.ExtraHTTPHeaders {
				model.Config.ExtraHTTPHeaders[k] = v
			}
		}
		if ast.TestUseConfig.StorageState != "" {
			model.Config.StorageState = ast.TestUseConfig.StorageState
		}

		// Convert suites
		for _, astSuite := range ast.Suites {
			suite := analysePlaywrightSuite(astSuite, ast, relPath)
			model.Suites = append(model.Suites, suite)
		}

		// Collect env references
		for _, ref := range ast.EnvRefs {
			model.EnvRefs = append(model.EnvRefs, EnvReference{
				Name:       ref.Name,
				Expression: ref.Expression,
				SourceFile: relPath,
			})
		}

		// Collect template variables
		for _, tv := range ast.TemplateVars {
			model.TemplateVars = append(model.TemplateVars, TemplateVarRef{
				Name:       tv.Name,
				Expression: tv.Expression,
				SourceFile: relPath,
			})
		}

		// Collect dynamic patterns
		for _, dp := range ast.DynamicPatterns {
			model.DynamicPatterns = append(model.DynamicPatterns, models.DynamicPattern{
				Type:       dp.Type,
				Expression: dp.Expression,
				Strategy:   "generate",
			})
		}

		// Collect unresolved expressions
		for _, u := range ast.UnresolvedExpressions {
			if !isCommonFalsePositive(u.Expression) {
				model.UnresolvedExprs = append(model.UnresolvedExprs, models.UnresolvedExpr{
					Expression: u.Expression,
					Context:    u.Context,
				})
			}
		}
	}

	return model, warnings
}

// analysePlaywrightSuite converts a Playwright AST suite to semantic form.
func analysePlaywrightSuite(astSuite parser.ASTSuite, ast *parser.ASTParseResult, relPath string) SemanticSuite {
	suite := SemanticSuite{
		Name:       astSuite.Name,
		SourceFile: relPath,
		BaseURL:    ast.TestUseConfig.BaseURL,
	}

	// Convert afterEach
	for _, step := range astSuite.AfterEach {
		suite.AfterEach = append(suite.AfterEach, classifyStep(step))
	}

	// Convert tests
	for _, astTest := range astSuite.Tests {
		test := SemanticTest{
			Name:       astTest.Name,
			SourceFile: relPath,
		}
		for _, step := range astTest.Steps {
			test.Steps = append(test.Steps, classifyStep(step))
		}
		suite.Tests = append(suite.Tests, test)
	}

	return suite
}

// classifyStep maps a framework-specific AST step to a semantic node.
// This is the core mapping function — extend for Cypress, Selenium, etc.
func classifyStep(s parser.ASTStep) SemanticStep {
	sem := SemanticStep{
		Action:            s.Action,
		Selector:          s.Selector,
		SelectorType:      s.SelectorType,
		Value:             s.Value,
		URL:               s.URL,
		Method:            s.Method,
		Headers:           s.Headers,
		Body:              s.Body,
		Target:            s.Target,
		Description:       s.Description,
		ResultVar:         s.ResultVar,
		MatcherExpression: s.MatcherExpression,
		Negated:           s.Negated,
		SubjectLabel:      s.SubjectLabel,
	}

	switch s.Type {
	case "navigate":
		sem.NodeType = NodeNavigation
	case "api":
		sem.NodeType = NodeAPICall
		sem.Method = strings.ToUpper(s.Method)
		if sem.Method == "" {
			sem.Method = strings.ToUpper(strings.TrimPrefix(s.Action, "api_"))
		}
	case "assert":
		sem.NodeType = NodeAssertion
	case "wait":
		sem.NodeType = NodeWait
	case "screenshot":
		sem.NodeType = NodeScreenshot
	case "helper_call":
		sem.NodeType = NodeHelperCall
	default:
		// UI actions: click, fill, check, hover, selectOption, press, dblclick, etc.
		sem.NodeType = NodeUIAction
	}

	return sem
}

// isCommonFalsePositive filters out unresolved expressions that are
// well-known Playwright assertion or locator patterns.
func isCommonFalsePositive(expr string) bool {
	lower := strings.ToLower(expr)
	if strings.Contains(lower, ".status(...)") || strings.Contains(lower, ".ok(...)") ||
		strings.Contains(lower, ".json(...)") || strings.Contains(lower, ".text(...)") {
		return true
	}
	if strings.HasPrefix(lower, "page.") {
		return true
	}
	falsePositives := []string{
		"resp.status(...)", "resp.ok(...)", "resp.json(...)",
		"response.status(...)", "response.ok(...)", "response.json(...)",
	}
	for _, fp := range falsePositives {
		if lower == strings.ToLower(fp) {
			return true
		}
	}
	return false
}
