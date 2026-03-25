package importer

import (
	"fmt"
	"path/filepath"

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
		Files: make(map[string]*parser.ASTParseResult),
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

	cache.Warnings = warnings
	return cache, warnings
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
