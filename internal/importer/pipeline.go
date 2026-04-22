package importer

import (
	"context"
	"fmt"
	"time"
)

// ─── Pipeline Orchestrator ─────────────────────────────────────
//
// RunImportPipeline executes the full import pipeline:
//
//   Repo Scanner → Dependency Resolver → AST Parser →
//   Semantic Analyser → Fixture Resolver → Helper Resolver →
//   AI Helper Expansion → Workflow Builder → Data Classifier →
//   Execution Model → Result Builder
//
// Each stage has a single responsibility and communicates through
// well-defined types. The pipeline is framework-aware at the early
// stages (scanner, AST parser) and framework-agnostic from the
// semantic layer onward — enabling future support for Cypress,
// Selenium, Postman, and other frameworks.
//
// Enterprise features:
//   - Per-stage timing and observability via PipelineTrace
//   - Graceful degradation: non-critical stages log errors and continue
//   - Versioned pipeline output for audit and reproducibility

// RunImportPipeline runs the complete import pipeline on a cloned repository.
func RunImportPipeline(ctx context.Context, config *ImportConfig) (*ImportResult, error) {
	pipelineStart := time.Now()
	var allWarnings []string
	var allErrors []string
	var stages []PipelineStageResult

	checkCancelled := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("import cancelled: %w", err)
		}
		return nil
	}

	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Framework detection ────────────────────────────────────
	adapter, err := selectAdapter(config.RepoDir, config.FrameworkHint)
	if err != nil {
		return nil, fmt.Errorf("framework detection failed: %w", err)
	}

	// ── Stage 1: Repo Scanner ──────────────────────────────────
	t1 := startStage("Stage 1: Scanning repository")
	index, caps, scanWarnings := adapter.Scan(config.RepoDir)
	allWarnings = append(allWarnings, scanWarnings...)

	if len(index.SpecFiles) == 0 {
		stages = append(stages, t1.failed(fmt.Errorf("no test files found")))
		return nil, fmt.Errorf("no test files found in repository")
	}
	stages = append(stages, t1.success(map[string]int{
		"spec_files":    len(index.SpecFiles),
		"helper_files":  len(index.HelperFiles),
		"fixture_files": len(index.FixtureFiles),
	}))
	fmt.Printf("[pipeline]   → %d spec files, %d helpers, %d fixtures, config=%v\n",
		len(index.SpecFiles), len(index.HelperFiles), len(index.FixtureFiles), index.ConfigFound)

	if config.BaseURLOverride != "" {
		index.BaseURL = config.BaseURLOverride
	}

	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 2: Dependency Resolver ───────────────────────────
	t2 := startStage("Stage 2: Resolving dependencies")
	graph, depWarnings := ResolveDependencies(index, config.RepoDir)
	allWarnings = append(allWarnings, depWarnings...)
	stages = append(stages, t2.success(map[string]int{
		"import_edges":   len(graph.Edges),
		"resolved_files": len(graph.ResolvedFiles),
	}))
	fmt.Printf("[pipeline]   → %d import edges, %d new files resolved\n",
		len(graph.Edges), len(graph.ResolvedFiles))

	// ── Stage 3: AST Parser ────────────────────────────────────
	// Dispatch based on index.Framework (set by adapter.Scan) so Selenium and
	// future non-JS frameworks never enter the Node.js parser path.
	t3 := startStage("Stage 3: Parsing files (AST)")
	var cache *ASTCache
	var parseWarnings []string
	switch index.Framework {
	case "selenium":
		cache, parseWarnings = ParseSeleniumFiles(index, graph)
	default:
		cache, parseWarnings = ParseFiles(index, graph)
	}
	allWarnings = append(allWarnings, parseWarnings...)

	if len(cache.Files) == 0 {
		stages = append(stages, t3.failed(fmt.Errorf("no files could be parsed")))
		return nil, fmt.Errorf("no files could be parsed (AST and regex both failed)")
	}
	if err := checkCancelled(); err != nil {
		return nil, err
	}
	stages = append(stages, t3.success(map[string]int{"files_parsed": len(cache.Files)}))
	fmt.Printf("[pipeline]   → %d files parsed\n", len(cache.Files))

	// ── Stage 3b: Standalone Helper Map ───────────────────────
	t3b := startStage("Stage 3b: Building cross-file helper map")
	standaloneHelpers := BuildStandaloneHelperMap(index, graph)
	stages = append(stages, t3b.success(map[string]int{"functions": len(standaloneHelpers.Functions)}))
	fmt.Printf("[pipeline]   → %d standalone helpers extracted from imported files\n", len(standaloneHelpers.Functions))

	// ── Stage 4: Semantic Analyser ─────────────────────────────
	// AnalyzeSemanticsForFramework dispatches to the correct path — Selenium
	// semantic logic never touches the Playwright path and vice versa.
	t4 := startStage("Stage 4: Analysing semantics")
	model, semWarnings := AnalyzeSemanticsForFramework(cache, index)
	allWarnings = append(allWarnings, semWarnings...)

	if len(model.Suites) == 0 {
		stages = append(stages, t4.failed(fmt.Errorf("no test suites found")))
		return nil, fmt.Errorf("no test suites found after semantic analysis")
	}
	if err := checkCancelled(); err != nil {
		return nil, err
	}
	stages = append(stages, t4.success(map[string]int{
		"suites":           len(model.Suites),
		"env_refs":         len(model.EnvRefs),
		"dynamic_patterns": len(model.DynamicPatterns),
	}))
	fmt.Printf("[pipeline]   → %d suites, %d env refs, %d dynamic patterns\n",
		len(model.Suites), len(model.EnvRefs), len(model.DynamicPatterns))

	// ── Stage 4a: Semantic Naming Enhancement ──────────────────
	t4a := startStage("Stage 4a: Enhancing semantic names")
	EnhanceSemanticNames(model)
	stages = append(stages, t4a.success(nil))

	// ── Stage 4b: Fixture Resolver ─────────────────────────────
	t4b := startStage("Stage 4b: Resolving fixtures")
	fixtureMap, fixWarnings := ResolveFixtures(cache)
	allWarnings = append(allWarnings, fixWarnings...)
	stages = append(stages, t4b.success(map[string]int{
		"fixture_mappings": len(fixtureMap.FixtureToClass),
		"class_methods":    len(fixtureMap.ClassMethods),
	}))
	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 4c: Helper Resolver ──────────────────────────────
	t4c := startStage("Stage 4c: Resolving helper methods")
	model, helperWarnings := ResolveHelpers(model, fixtureMap, standaloneHelpers, index.Framework)
	allWarnings = append(allWarnings, helperWarnings...)
	stages = append(stages, t4c.success(map[string]int{"warnings": len(helperWarnings)}))
	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 4d: AI Helper Expansion (graceful degradation) ───
	t4d := startStage("Stage 4d: AI helper expansion")
	model, aiWarnings := AIExpandHelpers(model, cache, index, config)
	allWarnings = append(allWarnings, aiWarnings...)
	if len(aiWarnings) > 0 {
		stages = append(stages, t4d.warning(fmt.Sprintf("%d AI warnings", len(aiWarnings)), map[string]int{"warnings": len(aiWarnings)}))
	} else {
		stages = append(stages, t4d.success(nil))
	}
	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 4e: Agent Bridge (graceful degradation) ──────────
	t4e := startStage("Stage 4e: Agent Bridge suggestion pass")
	agentSuggestions, agentWarnings := RunAgentBridgePass(ctx, model, index, config)
	allWarnings = append(allWarnings, agentWarnings...)
	stages = append(stages, t4e.success(map[string]int{"suggestions": len(agentSuggestions)}))
	fmt.Printf("[pipeline]   → %d agent suggestions generated\n", len(agentSuggestions))
	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 5: Workflow Builder ──────────────────────────────
	t5 := startStage("Stage 5: Building workflows")
	workflows, wfWarnings := BuildWorkflows(model, index, cache, config.RepoDir, adapter, caps)
	allWarnings = append(allWarnings, wfWarnings...)

	totalTests := 0
	for _, wf := range workflows {
		totalTests += len(wf.Tests)
	}
	stages = append(stages, t5.success(map[string]int{
		"workflows": len(workflows),
		"tests":     totalTests,
	}))
	fmt.Printf("[pipeline]   → %d workflows, %d tests\n", len(workflows), totalTests)

	if index.BaseURL == "" {
		index.BaseURL = InferBaseURL(workflows)
	}
	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 6: Data & Variable Classifier ────────────────────
	t6 := startStage("Stage 6: Classifying data & variables")
	classified, detectedTestData, classWarnings := ClassifyData(model, workflows, cache, config)
	allWarnings = append(allWarnings, classWarnings...)
	stages = append(stages, t6.success(map[string]int{
		"secrets":      len(classified.Secrets),
		"runtime_vars": len(classified.RuntimeVariables),
		"test_data":    len(classified.TestData),
		"derived_hdrs": len(classified.DerivedHeaders),
	}))
	fmt.Printf("[pipeline]   → %d secrets, %d runtime vars, %d test data, %d derived headers\n",
		len(classified.Secrets), len(classified.RuntimeVariables),
		len(classified.TestData), len(classified.DerivedHeaders))

	// ── Stage 6b: Auth Flow Detection ──────────────────────────
	t6b := startStage("Stage 6b: Detecting auth flows")
	authResult := DetectAuthFlows(model)
	authMetrics := map[string]int{"login_flows": 0, "token_auth": 0, "storage_state": 0}
	if authResult.HasLoginFlow {
		authMetrics["login_flows"] = len(authResult.LoginURLs)
	}
	if authResult.HasTokenAuth {
		authMetrics["token_auth"] = 1
	}
	if authResult.HasStorageState {
		authMetrics["storage_state"] = 1
	}
	stages = append(stages, t6b.success(authMetrics))
	if authResult.HasLoginFlow || authResult.HasTokenAuth || authResult.HasStorageState {
		fmt.Printf("[pipeline]   → auth detected: login=%v, token=%v, storageState=%v\n",
			authResult.HasLoginFlow, authResult.HasTokenAuth, authResult.HasStorageState)
	}
	if err := checkCancelled(); err != nil {
		return nil, err
	}

	// ── Stage 7: Execution Model Generator ─────────────────────
	t7 := startStage("Stage 7: Generating execution model")
	executionPlan := GenerateExecutionModel(workflows)
	stages = append(stages, t7.success(map[string]int{
		"ui_tests":     len(executionPlan.UITests),
		"api_tests":    len(executionPlan.APITests),
		"hybrid_tests": len(executionPlan.HybridTests),
	}))
	fmt.Printf("[pipeline]   → %d UI tests, %d API tests, %d hybrid tests\n",
		len(executionPlan.UITests), len(executionPlan.APITests), len(executionPlan.HybridTests))

	// ── Stage 8: Result Builder ────────────────────────────────
	t8 := startStage("Stage 8: Building result")
	result := BuildResult(index, graph, workflows, classified, detectedTestData, executionPlan, allWarnings, allErrors, adapter.IsBrowserBuiltin)
	stages = append(stages, t8.success(map[string]int{
		"suites": result.Stats.Suites,
		"tests":  result.Stats.TestCases,
		"steps":  result.Stats.Steps,
	}))

	result.FallbackRuntimeCmd = caps.FallbackRuntimeCmd

	// Attach pipeline trace
	pipelineEnd := time.Now()
	result.Trace = &PipelineTrace{
		StartTime:     pipelineStart,
		EndTime:       pipelineEnd,
		TotalDuration: pipelineEnd.Sub(pipelineStart),
		Stages:        stages,
		Version:       PipelineVersion,
		RepoURL:       config.RepoURL,
	}
	result.AuthFlows = authResult
	result.AgentSuggestions = agentSuggestions

	fmt.Printf("[pipeline] Import complete: %d suites, %d tests, %d steps, %d warnings (v%s, %dms)\n",
		result.Stats.Suites, result.Stats.TestCases, result.Stats.Steps, len(result.Warnings),
		PipelineVersion, result.Trace.TotalDuration.Milliseconds())

	return result, nil
}
