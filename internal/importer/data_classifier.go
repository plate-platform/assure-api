package importer

import (
	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
	"github.com/plate-platform/assure-api/internal/services"
)

// ─── Stage 6: Data & Variable Classifier ───────────────────────
//
// Goal: Detect and classify secrets, runtime variables, test data,
// dynamic patterns, derived headers, and unresolved expressions.
//
// Input:  SemanticModel + []Workflow + ImportConfig + ASTCache
// Output: *models.ClassifiedVariables + *models.TestDataDetectionResult

// ClassifyData runs the variable classification pipeline using data
// from the semantic model and concrete workflows.
func ClassifyData(
	model *SemanticModel,
	workflows []Workflow,
	cache *ASTCache,
	config *ImportConfig,
) (*models.ClassifiedVariables, *models.TestDataDetectionResult, []string) {
	var warnings []string

	// 1. Build TestCaseRefs from workflows for the classification pipeline
	var testCaseRefs []services.TestCaseRef
	for _, wf := range workflows {
		for _, tw := range wf.Tests {
			testCaseRefs = append(testCaseRefs, services.TestCaseRef{
				Name:  tw.Name,
				Steps: tw.Steps,
			})
		}
	}

	// 2. Aggregate AST-sourced data for enriched classification
	var astDynamic []models.DynamicPattern
	var astUnresolved []models.UnresolvedExpr
	var astDerivedHeaders []models.DerivedHeader

	astDynamic = append(astDynamic, model.DynamicPatterns...)
	astUnresolved = append(astUnresolved, model.UnresolvedExprs...)

	// Extract derived headers from AST config
	for _, ast := range cache.Files {
		astDerivedHeaders = append(astDerivedHeaders, parser.ASTDerivedHeaders(ast)...)
	}

	// 3. Aggregate test data detection from parsed suites
	var detectedTestData *models.TestDataDetectionResult
	if len(cache.Files) > 0 {
		var allParsedSuites []parser.ParsedSuite
		for _, ast := range cache.Files {
			allParsedSuites = append(allParsedSuites, parser.ConvertASTToSuites(ast)...)
		}
		if len(allParsedSuites) > 0 {
			var allSuiteData [][]models.DetectedTestData
			for _, ps := range allParsedSuites {
				allSuiteData = append(allSuiteData, ps.DetectedData)
			}
			detectedTestData = parser.AggregateTestData(allSuiteData, allParsedSuites)
		}
	}

	// 4. Determine effective base URL
	baseURL := config.BaseURLOverride
	if baseURL == "" {
		for _, wf := range workflows {
			if wf.BaseURL != "" {
				baseURL = wf.BaseURL
				break
			}
		}
	}

	// 5. Run the classification pipeline
	classified := services.ClassifyImportVariables(&services.ClassifyImportVariablesInput{
		TestCases:          testCaseRefs,
		DetectedData:       detectedTestData,
		ConfigEnvVars:      collectConfigEnvVars(model),
		BaseURL:            baseURL,
		Owner:              config.Owner,
		Repo:               config.RepoName,
		ASTDynamicPatterns: astDynamic,
		ASTUnresolved:      astUnresolved,
		ASTDerivedHeaders:  astDerivedHeaders,
	})

	return classified, detectedTestData, warnings
}

// collectConfigEnvVars gathers all unique env var names from the semantic model.
func collectConfigEnvVars(model *SemanticModel) []string {
	seen := make(map[string]bool)
	var vars []string
	for _, ref := range model.EnvRefs {
		if !seen[ref.Name] {
			seen[ref.Name] = true
			vars = append(vars, ref.Name)
		}
	}
	return vars
}
