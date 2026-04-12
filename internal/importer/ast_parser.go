package importer

import (
	"fmt"
	"path/filepath"

	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
)

// ─── Stage 3: AST Parser ──────────────────────────────────────
//
// Goal: Parse all relevant files once and cache the results.
// Uses the Node.js @babel/parser via parser.RunASTParser().
// Falls back to the regex parser when AST parsing fails for a file.
//
// Input:  FileIndex + DependencyGraph
// Output: ASTCache

// ParseFiles runs the AST parser on every discovered file and caches results.
func ParseFiles(index *FileIndex, graph *DependencyGraph) (*ASTCache, []string) {
	var warnings []string
	cache := &ASTCache{
		Files:       make(map[string]*parser.ASTParseResult),
		ClassFields: make(map[string]map[string]parser.ASTClassField),
	}

	// Collect all files to parse (spec files + dependency-resolved files)
	var filesToParse []DiscoveredFile
	filesToParse = append(filesToParse, index.SpecFiles...)

	// Add helper and fixture files already in the index
	filesToParse = append(filesToParse, index.HelperFiles...)
	filesToParse = append(filesToParse, index.FixtureFiles...)

	// Add files discovered through dependency resolution
	for _, dep := range graph.ResolvedFiles {
		filesToParse = append(filesToParse, *dep)
	}

	// Parse each file
	for _, f := range filesToParse {
		if f.Content == "" {
			continue
		}

		filename := filepath.Base(f.RelPath)
		result, err := parser.RunASTParser(f.Content, filename)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("AST parse warning (%s): %v", f.RelPath, err))

			// For spec files, attempt regex fallback
			if f.Category == CategorySpec {
				regexSuites, regexErr := parser.ParsePlaywrightScript(f.Content, filename)
				if regexErr == nil && len(regexSuites) > 0 {
					// Convert regex result to a minimal ASTParseResult for uniformity
					result = regexSuitesToAST(regexSuites, f.RelPath)
					warnings = append(warnings, fmt.Sprintf("  → regex fallback succeeded for %s (%d suites)", f.RelPath, len(regexSuites)))
				}
			}

			if result == nil {
				continue
			}
		}

		cache.Files[f.RelPath] = result
	}

	// Build cross-file class field map for POM selector resolution.
	// After all files are parsed, collect every classDef's fields into cache.ClassFields.
	for _, result := range cache.Files {
		for _, cls := range result.ClassDefs {
			if len(cls.Fields) == 0 {
				continue
			}
			if cache.ClassFields[cls.Name] == nil {
				cache.ClassFields[cls.Name] = make(map[string]parser.ASTClassField)
			}
			for fieldName, fieldInfo := range cls.Fields {
				cache.ClassFields[cls.Name][fieldName] = fieldInfo
			}
		}
	}

	cache.Warnings = warnings
	return cache, warnings
}

// BuildStandaloneHelperMap builds a map of top-level function name → extracted
// steps for use by Stage 4c (helper inlining). It prefers the AST cache (which
// can translate page.waitForFunction, localStorage assertions, expect.poll, etc.
// via matchPlaywrightPattern) and falls back to the regex parser for functions
// whose AST extraction produced no steps.
//
// Spec files are scanned first so helpers defined inline in a spec take
// precedence over same-named helpers in shared helper/fixture files.
//
// The Params map carries parameter names so the caller can substitute call
// arguments for {{paramName}} placeholders in the inlined steps.
func BuildStandaloneHelperMap(index *FileIndex, graph *DependencyGraph) *StandaloneHelperMap {
	m := &StandaloneHelperMap{
		Functions:      make(map[string][]parser.ASTStep),
		Params:         make(map[string][]string),
		FoundFunctions: make(map[string]bool),
	}

	var filesToScan []DiscoveredFile
	filesToScan = append(filesToScan, index.SpecFiles...)
	filesToScan = append(filesToScan, index.HelperFiles...)
	filesToScan = append(filesToScan, index.FixtureFiles...)
	for _, dep := range graph.ResolvedFiles {
		filesToScan = append(filesToScan, *dep)
	}

	for _, f := range filesToScan {
		if f.Content == "" {
			continue
		}

		// ── Primary: AST parser (handles waitForFunction, localStorage, etc.) ──
		filename := filepath.Base(f.RelPath)
		if astResult, err := parser.RunASTParser(f.Content, filename); err == nil {
			for _, h := range astResult.Helpers {
				// Track every discovered function name regardless of step count.
				// This lets helper_resolver distinguish "not found" from "found but untranslatable".
				if !m.FoundFunctions[h.Name] {
					m.FoundFunctions[h.Name] = true
				}
				if _, exists := m.Functions[h.Name]; exists {
					continue // first definition wins
				}
				if len(h.Steps) > 0 {
					m.Functions[h.Name] = h.Steps
					m.Params[h.Name] = h.Params
				}
			}
		}

		// ── Fallback: regex parser for functions not resolved by AST ──
		for name, steps := range parser.ExtractHelperFunctions(f.Content) {
			if _, exists := m.Functions[name]; exists {
				continue
			}
			m.Functions[name] = testStepsToASTSteps(steps)
			// No params available from regex parser — leave empty.
		}
	}
	return m
}

// testStepsToASTSteps converts []models.TestStep (regex parser output) to
// []parser.ASTStep (the common step type used throughout the pipeline).
func testStepsToASTSteps(steps []models.TestStep) []parser.ASTStep {
	result := make([]parser.ASTStep, 0, len(steps))
	for _, s := range steps {
		ast := parser.ASTStep{
			Type:         s.Type,
			Action:       s.Action,
			URL:          s.URL,
			Selector:     s.Selector,
			SelectorType: s.SelectorType,
			Value:        s.Value,
			Target:       s.Target,
			Description:  s.Description,
		}
		if s.Metadata != nil {
			if rawHeaders, ok := s.Metadata["headers"].(map[string]interface{}); ok {
				ast.Headers = make(map[string]string)
				for k, v := range rawHeaders {
					if sv, ok := v.(string); ok {
						ast.Headers[k] = sv
					}
				}
			}
		}
		result = append(result, ast)
	}
	return result
}

// regexSuitesToAST converts regex-parsed ParsedSuites into an ASTParseResult
// so the rest of the pipeline works uniformly.
func regexSuitesToAST(suites []parser.ParsedSuite, relPath string) *parser.ASTParseResult {
	result := &parser.ASTParseResult{
		Filename: filepath.Base(relPath),
	}

	for _, ps := range suites {
		astSuite := parser.ASTSuite{
			Name: ps.Name,
		}
		for _, tc := range ps.TestCases {
			astTest := parser.ASTTest{
				Name: tc.Name,
			}
			for _, step := range tc.Steps {
				astStep := parser.ASTStep{
					Type:         step.Type,
					Action:       step.Action,
					URL:          step.URL,
					Selector:     step.Selector,
					SelectorType: step.SelectorType,
					Value:        step.Value,
					Target:       step.Target,
					Description:  step.Description,
				}
				if step.Metadata != nil {
					if hdrs, ok := step.Metadata["headers"].(map[string]interface{}); ok {
						astStep.Headers = make(map[string]string)
						for k, v := range hdrs {
							if sv, ok := v.(string); ok {
								astStep.Headers[k] = sv
							}
						}
					}
				}
				astTest.Steps = append(astTest.Steps, astStep)
			}
			astSuite.Tests = append(astSuite.Tests, astTest)
		}
		result.Suites = append(result.Suites, astSuite)
	}

	return result
}
