package importer

import "fmt"

// ─── Pipeline Orchestrator ─────────────────────────────────────
//
// RunImportPipeline executes the full import pipeline:
//
//   Repo Scanner → Dependency Resolver → AST Parser →
//   Semantic Analyser → Fixture Resolver → Helper Resolver →
//   Workflow Builder → Data Classifier →
//   Execution Model → Result Builder
//
// Each stage has a single responsibility and communicates through
// well-defined types. The pipeline is framework-aware at the early
// stages (scanner, AST parser) and framework-agnostic from the
// semantic layer onward — enabling future support for Cypress,
// Selenium, Postman, and other frameworks.

// RunImportPipeline runs the complete import pipeline on a cloned repository.
func RunImportPipeline(config *ImportConfig) (*ImportResult, error) {
	var allWarnings []string
	var allErrors []string

	// ── Stage 1: Repo Scanner ──────────────────────────────────
	fmt.Println("[pipeline] Stage 1: Scanning repository...")
	index, scanWarnings := ScanRepository(config.RepoDir)
	allWarnings = append(allWarnings, scanWarnings...)

	if len(index.SpecFiles) == 0 {
		return nil, fmt.Errorf("no test files found in repository")
	}
	fmt.Printf("[pipeline]   → %d spec files, %d helpers, %d fixtures, config=%v\n",
		len(index.SpecFiles), len(index.HelperFiles), len(index.FixtureFiles), index.ConfigFound)

	// Apply base URL override from config
	if config.BaseURLOverride != "" {
		index.BaseURL = config.BaseURLOverride
	}

	// ── Stage 2: Dependency Resolver ───────────────────────────
	fmt.Println("[pipeline] Stage 2: Resolving dependencies...")
	graph, depWarnings := ResolveDependencies(index, config.RepoDir)
	allWarnings = append(allWarnings, depWarnings...)
	fmt.Printf("[pipeline]   → %d import edges, %d new files resolved\n",
		len(graph.Edges), len(graph.ResolvedFiles))

	// ── Stage 3: AST Parser ────────────────────────────────────
	fmt.Println("[pipeline] Stage 3: Parsing files (AST)...")
	cache, parseWarnings := ParseFiles(index, graph)
	allWarnings = append(allWarnings, parseWarnings...)
	fmt.Printf("[pipeline]   → %d files parsed\n", len(cache.Files))

	if len(cache.Files) == 0 {
		return nil, fmt.Errorf("no files could be parsed (AST and regex both failed)")
	}

	// ── Stage 4: Semantic Analyser ─────────────────────────────
	fmt.Println("[pipeline] Stage 4: Analysing semantics...")
	model, semWarnings := AnalyzeSemantics(cache, index)
	allWarnings = append(allWarnings, semWarnings...)
	fmt.Printf("[pipeline]   → %d suites, %d env refs, %d dynamic patterns\n",
		len(model.Suites), len(model.EnvRefs), len(model.DynamicPatterns))

	if len(model.Suites) == 0 {
		return nil, fmt.Errorf("no test suites found after semantic analysis")
	}

	// ── Stage 4b: Fixture Resolver ─────────────────────────────
	fmt.Println("[pipeline] Stage 4b: Resolving fixtures...")
	fixtureMap, fixWarnings := ResolveFixtures(cache)
	allWarnings = append(allWarnings, fixWarnings...)

	// ── Stage 4c: Helper Resolver ──────────────────────────────
	fmt.Println("[pipeline] Stage 4c: Resolving helper methods...")
	model, helperWarnings := ResolveHelpers(model, fixtureMap)
	allWarnings = append(allWarnings, helperWarnings...)

	// ── Stage 4d: AI Helper Expansion ──────────────────────────
	fmt.Println("[pipeline] Stage 4d: AI helper expansion...")
	model, aiWarnings := AIExpandHelpers(model, cache, index, config)
	allWarnings = append(allWarnings, aiWarnings...)

	// ── Stage 5: Workflow Builder ──────────────────────────────
	fmt.Println("[pipeline] Stage 5: Building workflows...")
	workflows, wfWarnings := BuildWorkflows(model, index)
	allWarnings = append(allWarnings, wfWarnings...)

	totalTests := 0
	for _, wf := range workflows {
		totalTests += len(wf.Tests)
	}
	fmt.Printf("[pipeline]   → %d workflows, %d tests\n", len(workflows), totalTests)

	// Infer baseURL from workflows if still empty
	if index.BaseURL == "" {
		index.BaseURL = InferBaseURL(workflows)
	}

	// ── Stage 6: Data & Variable Classifier ────────────────────
	fmt.Println("[pipeline] Stage 6: Classifying data & variables...")
	classified, detectedTestData, classWarnings := ClassifyData(model, workflows, cache, config)
	allWarnings = append(allWarnings, classWarnings...)
	fmt.Printf("[pipeline]   → %d secrets, %d runtime vars, %d test data, %d derived headers\n",
		len(classified.Secrets), len(classified.RuntimeVariables),
		len(classified.TestData), len(classified.DerivedHeaders))

	// ── Stage 7: Execution Model Generator ─────────────────────
	fmt.Println("[pipeline] Stage 7: Generating execution model...")
	executionPlan := GenerateExecutionModel(workflows)
	fmt.Printf("[pipeline]   → %d UI tests, %d API tests, %d hybrid tests\n",
		len(executionPlan.UITests), len(executionPlan.APITests), len(executionPlan.HybridTests))

	// ── Stage 8: Result Builder ────────────────────────────────
	fmt.Println("[pipeline] Stage 8: Building result...")
	result := BuildResult(index, graph, workflows, classified, detectedTestData, executionPlan, allWarnings, allErrors)

	fmt.Printf("[pipeline] Import complete: %d suites, %d tests, %d steps, %d warnings\n",
		result.Stats.Suites, result.Stats.TestCases, result.Stats.Steps, len(result.Warnings))

	return result, nil
}
