package importer

import (
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ─── Stage 8: Result Builder ───────────────────────────────────
//
// Goal: Aggregate all pipeline outputs into the final ImportResult
// that the API handler maps to HTTP response and database records.
//
// Input:  all stage outputs
// Output: *ImportResult

// BuildResult assembles the final import result from all pipeline stage outputs.
// isBrowserBuiltin is adapter.IsBrowserBuiltin — passed in so result_builder has
// no framework-specific knowledge; it only uses the function to decide whether a
// dependency name is a built-in API call rather than a missing fixture.
func BuildResult(
	index *FileIndex,
	graph *DependencyGraph,
	workflows []Workflow,
	classified *models.ClassifiedVariables,
	detectedTestData *models.TestDataDetectionResult,
	executionPlan *ExecutionPlan,
	pipelineWarnings []string,
	pipelineErrors []string,
	isBrowserBuiltin func(string) bool,
) *ImportResult {
	result := &ImportResult{
		Framework:        index.Framework,
		AdapterVersion:   index.AdapterVersion,
		FileIndex:        index,
		DependencyGraph:  graph,
		Workflows:        workflows,
		ClassifiedData:   classified,
		DetectedTestData: detectedTestData,
		ExecutionPlan:    executionPlan,
		TagSummary:       make(map[string]int),
		Warnings:         pipelineWarnings,
		Errors:           pipelineErrors,
	}

	// Aggregate stats and build suite details
	result.Stats.Files = len(index.SpecFiles)
	totalConfidence := 0
	testCount := 0

	for _, wf := range workflows {
		result.Stats.Suites++
		sd := SuiteDetail{
			Name:       wf.SuiteName,
			SourceFile: wf.SourceFile,
			TestCount:  len(wf.Tests),
		}

		for _, tw := range wf.Tests {
			result.Stats.TestCases++
			result.Stats.Steps += len(tw.Steps)
			testCount++
			totalConfidence += tw.Confidence

			// Count by type
			switch tw.TestType {
			case "api":
				result.Stats.APITests++
			case "component":
				result.Stats.UITests++
			default:
				result.Stats.UITests++
			}

			sd.StepCount += len(tw.Steps)

			td := TestDetail{
				Name:                  tw.Name,
				TestType:              tw.TestType,
				Tags:                  tw.Tags,
				StepCount:             len(tw.Steps),
				SourceFile:            tw.SourceFile,
				SourceLine:            tw.SourceLine,
				Priority:              tw.Priority,
				Confidence:            tw.Confidence,
				ImportState:           tw.ImportState,
				EmptyReason:           tw.EmptyReason,
				UnresolvedDeps:        tw.UnresolvedDeps,
				ConfidenceExplanation: buildConfidenceExplanation(tw),
				Classification:        tw.Classification,
				UnsupportedPatterns:   tw.UnsupportedPatterns,
				RouteDetails:          tw.RouteDetails,
				DataDriven:            tw.DataDriven,
			}
			for _, uh := range tw.UnresolvedHelpers {
				td.UnresolvedHelpers = append(td.UnresolvedHelpers, uh.ObjectName+"."+uh.MethodName+"()")
			}
			td.ImportStatus = computeImportStatus(tw)
			sd.Tests = append(sd.Tests, td)

			for _, tag := range tw.Tags {
				result.TagSummary[tag]++
			}
		}

		sd.SuiteHealth = computeSuiteHealth(sd)
		result.SuiteDetails = append(result.SuiteDetails, sd)
	}

	// Override UITests/APITests with execution plan counts
	if executionPlan != nil {
		result.Stats.APITests = len(executionPlan.APITests)
		result.Stats.UITests = len(executionPlan.UITests)
		result.Stats.HybridTests = len(executionPlan.HybridTests)
	}

	// Pre-run validation
	result.Validation = computeValidation(classified, index, result, isBrowserBuiltin)

	// Run readiness
	result.RunReadiness = computeRunReadiness(result)

	// Project-level confidence, adjusted for replayability health.
	if testCount > 0 {
		avg := totalConfidence / testCount
		result.ProjectConfidence = adjustProjectConfidence(avg, result)
	}

	// Project-level import state
	result.ProjectState = computeProjectState(result)

	// User-facing import report metadata
	result.DetectedBaseURL = index.BaseURL
	result.BaseURLAutoDetected = index.BaseURL != "" && !index.ConfigFound
	result.PartialDetails = buildPartialImportDetails(result)
	result.OverallStatus = computeOverallStatus(result)

	// Enrich classified data for the health report
	enrichClassifiedData(classified)

	return result
}

// computeProjectState determines the overall project import state.
func computeProjectState(result *ImportResult) ImportState {
	hasPartial := false
	hasSourceOnly := false
	hasNeedsConfig := false
	hasRepoRuntime := false

	for _, sd := range result.SuiteDetails {
		for _, td := range sd.Tests {
			switch td.ImportState {
			case StateSourceLinkedOnly:
				hasSourceOnly = true
			case StatePartialImport:
				hasPartial = true
			case StateNeedsConfig:
				hasNeedsConfig = true
			case StateRepoRuntime:
				hasRepoRuntime = true
			}
		}
	}

	if hasNeedsConfig {
		return StateNeedsConfig
	}
	if hasSourceOnly && !hasPartial && result.Stats.TestCases > 0 {
		return StateSourceLinkedOnly
	}
	if hasPartial || hasSourceOnly {
		return StatePartialImport
	}
	// All tests run via Playwright CLI — not partial, but not natively replayable
	if hasRepoRuntime && !hasPartial && !hasSourceOnly {
		return StateRepoRuntime
	}
	if result.Validation != nil && !result.Validation.IsRunnable {
		return StateNeedsConfig
	}
	return StateFullyImported
}

// computeValidation checks for missing secrets, env vars, and auth
// requirements that would prevent tests from running.
// isBrowserBuiltin is adapter.IsBrowserBuiltin, used to distinguish built-in
// framework API calls from genuinely missing fixtures.
func computeValidation(classified *models.ClassifiedVariables, index *FileIndex, result *ImportResult, isBrowserBuiltin func(string) bool) *ImportValidation {
	v := &ImportValidation{IsRunnable: true}

	if classified != nil {
		// Check for required secrets
		for _, s := range classified.Secrets {
			if s.Required {
				v.MissingSecrets = append(v.MissingSecrets, s.Name)
			}
		}
		// Check for required runtime variables
		for _, rv := range classified.RuntimeVariables {
			if rv.Required {
				v.MissingEnvVars = append(v.MissingEnvVars, rv.Name)
			}
		}
		// Check for auth requirements
		if len(classified.AuthGuidance) > 0 {
			v.AuthRequired = true
		}
	}

	// Check if storage state is needed
	if result != nil {
		for _, wf := range result.Workflows {
			if wf.BaseURL == "" {
				v.BlockingReasons = append(v.BlockingReasons, "No base URL configured for suite: "+wf.SuiteName)
			}
		}
		fixtureSet := map[string]bool{}
		for _, sd := range result.SuiteDetails {
			for _, td := range sd.Tests {
				for _, dep := range td.UnresolvedDeps {
					if dep.Kind == "fixture" && dep.Name != "" && !isBrowserBuiltinCheck(dep.Name, isBrowserBuiltin) {
						fixtureSet[dep.Name] = true
					}
				}
			}
		}
		for fixture := range fixtureSet {
			v.MissingFixtures = append(v.MissingFixtures, fixture)
		}
	}

	// Mark as not runnable if blocking issues exist
	if len(v.MissingSecrets) > 0 {
		v.BlockingReasons = append(v.BlockingReasons, "Missing required secrets: "+strings.Join(v.MissingSecrets, ", "))
		v.IsRunnable = false
	}
	if len(v.MissingEnvVars) > 0 {
		v.BlockingReasons = append(v.BlockingReasons, "Missing required environment variables: "+strings.Join(v.MissingEnvVars, ", "))
		v.IsRunnable = false
	}
	if len(v.MissingFixtures) > 0 {
		v.BlockingReasons = append(v.BlockingReasons, "Missing fixture mappings: "+strings.Join(v.MissingFixtures, ", "))
		v.IsRunnable = false
	}

	return v
}

// computeImportStatus determines the badge label for a test case.
func computeLegacyImportStatus(confidence int, unresolvedCount int, stepCount int) string {
	if stepCount == 0 {
		return "needs_review"
	}
	if unresolvedCount > 0 || (confidence > 0 && confidence < 75) {
		return "partial"
	}
	if confidence >= 75 || confidence == 0 {
		return "complete"
	}
	return "needs_review"
}

// computeImportStatus determines a test-level badge from replayability state.
func computeImportStatus(tw TestWorkflow) string {
	if len(tw.Steps) == 0 || tw.ImportState == StateSourceLinkedOnly {
		return "needs_review"
	}
	if tw.ImportState == StateNeedsConfig {
		return "needs_review"
	}
	if tw.ImportState == StateRepoRuntime {
		return "framework_runtime"
	}
	if tw.ImportState == StatePartialImport {
		return "partial"
	}
	return computeLegacyImportStatus(tw.Confidence, len(tw.UnresolvedHelpers), len(tw.Steps))
}

// FlattenVariables returns all user-facing variables (secrets + runtime)
// as a flat slice for backward compatibility and DB persistence.
func FlattenVariables(classified *models.ClassifiedVariables) []models.VariableDetection {
	if classified == nil {
		return nil
	}
	var all []models.VariableDetection
	all = append(all, classified.Secrets...)
	all = append(all, classified.RuntimeVariables...)
	return all
}

// buildConfidenceExplanation analyses a TestWorkflow and produces a
// detailed factor-by-factor confidence breakdown.
func buildConfidenceExplanation(tw TestWorkflow) *ConfidenceExplanation {
	var factors []ConfidenceFactor

	// Factor 1: Steps extracted from Playwright actions
	concreteSteps := 0
	aiSteps := 0
	helperSteps := 0
	hasAssertions := false
	hasNavigation := false
	hasDynamic := false
	hasNormalized := false

	for _, step := range tw.Steps {
		meta := step.Metadata
		if meta != nil {
			if v, ok := meta["ai_expanded"]; ok && v == true {
				aiSteps++
			}
			if v, ok := meta["confidence_reason"]; ok {
				reason, _ := v.(string)
				if strings.Contains(reason, "AI") {
					aiSteps++
				}
			}
		}
		switch {
		case step.Type == "unresolved_helper" || step.Type == "helper_call" || step.Type == "unresolved_locator":
			helperSteps++
		case step.Type == "network_route":
			// Network route steps are detected but not executable
			concreteSteps++
		default:
			concreteSteps++
		}
		if step.Type == "assert" || strings.HasPrefix(step.Action, "assert") {
			hasAssertions = true
			if meta != nil {
				if _, ok := meta["matcher_expression"]; ok {
					hasNormalized = true
				}
			}
		}
		if step.Type == "navigate" {
			hasNavigation = true
		}
		if step.Value != "" && (strings.Contains(step.Value, "${") || strings.Contains(step.Value, "process.env")) {
			hasDynamic = true
		}
	}

	totalSteps := len(tw.Steps)

	// Concrete steps extracted
	if concreteSteps > 0 {
		factors = append(factors, ConfidenceFactor{
			Label:  "Steps extracted from Playwright actions",
			Status: "pass",
			Impact: 0,
		})
	} else if totalSteps == 0 {
		factors = append(factors, ConfidenceFactor{
			Label:  "No extractable steps found",
			Status: "fail",
			Impact: -50,
		})
	}

	// Selectors resolved
	resolvedSelectors := 0
	for _, step := range tw.Steps {
		if step.Selector != "" {
			resolvedSelectors++
		}
	}
	if resolvedSelectors > 0 {
		factors = append(factors, ConfidenceFactor{
			Label:  "Selectors resolved (" + itoa(resolvedSelectors) + " steps)",
			Status: "pass",
			Impact: 0,
		})
	}

	// Navigation present
	if hasNavigation {
		factors = append(factors, ConfidenceFactor{
			Label:  "Navigation step detected",
			Status: "pass",
			Impact: 0,
		})
	}

	// Assertions present
	if hasAssertions {
		factors = append(factors, ConfidenceFactor{
			Label:  "Assertions present",
			Status: "pass",
			Impact: 0,
		})
	} else if totalSteps > 0 {
		factors = append(factors, ConfidenceFactor{
			Label:  "No assertions — test has no verification",
			Status: "warn",
			Impact: -5,
		})
	}

	// Normalized assertions
	if hasNormalized {
		factors = append(factors, ConfidenceFactor{
			Label:  "Assertion expressions normalized",
			Status: "warn",
			Impact: 0,
		})
	}

	// AI-expanded steps
	if aiSteps > 0 {
		factors = append(factors, ConfidenceFactor{
			Label:  "AI-expanded steps (" + itoa(aiSteps) + ") — review recommended",
			Status: "warn",
			Impact: -10,
		})
	}

	// Unresolved helpers
	if len(tw.UnresolvedHelpers) > 0 {
		names := make([]string, 0, len(tw.UnresolvedHelpers))
		for _, uh := range tw.UnresolvedHelpers {
			names = append(names, uh.ObjectName+"."+uh.MethodName+"()")
		}
		factors = append(factors, ConfidenceFactor{
			Label:  "Unresolved helpers: " + strings.Join(names, ", "),
			Status: "fail",
			Impact: -20,
		})
	}

	// Network routing / unsupported patterns
	if len(tw.UnsupportedPatterns) > 0 {
		factors = append(factors, ConfidenceFactor{
			Label:  "Network routing APIs detected: " + strings.Join(tw.UnsupportedPatterns, ", "),
			Status: "warn",
			Impact: -15,
		})
		// Show route details if available
		for _, rd := range tw.RouteDetails {
			label := "Route: " + rd.URLPattern
			if rd.Alias != "" {
				label = "Route: " + rd.Alias + " (" + rd.URLPattern + ")"
			}
			if rd.Behavior != "" && rd.Behavior != "unknown" {
				label += " → " + rd.Behavior
			}
			status := "warn"
			impact := -5
			if !rd.IsResolved {
				status = "fail"
				impact = -10
				label += " [unresolved variable: " + rd.Variable + "]"
			}
			factors = append(factors, ConfidenceFactor{
				Label:  label,
				Status: status,
				Impact: impact,
			})
		}
	}

	// Classification-based factors
	if tw.Classification == ClassificationNetworkRouting {
		factors = append(factors, ConfidenceFactor{
			Label:  "Test classified as Network Routing — validates network interception behavior",
			Status: "warn",
			Impact: -5,
		})
	} else if tw.Classification == ClassificationFrameworkBehavior {
		factors = append(factors, ConfidenceFactor{
			Label:  "Test classified as Framework Behavior — validates Playwright internals",
			Status: "warn",
			Impact: -5,
		})
	}

	// Blocking first step — test cannot start execution
	if len(tw.Steps) > 0 && (tw.Steps[0].Type == "unresolved_helper" || tw.Steps[0].Type == "helper_call" || tw.Steps[0].Type == "unresolved_locator") {
		factors = append(factors, ConfidenceFactor{
			Label:  "First step is unresolved — test cannot execute",
			Status: "fail",
			Impact: -40,
		})
	}

	// Dynamic variables
	if hasDynamic {
		factors = append(factors, ConfidenceFactor{
			Label:  "Dynamic variable detected in step values",
			Status: "warn",
			Impact: -5,
		})
	}

	// Unresolved dependencies
	if len(tw.UnresolvedDeps) > 0 {
		for _, dep := range tw.UnresolvedDeps {
			factors = append(factors, ConfidenceFactor{
				Label:  "Unresolved " + dep.Kind + ": " + dep.Name,
				Status: "warn",
				Impact: -5,
			})
		}
	}

	level := "high"
	if tw.Confidence < 80 {
		level = "medium"
	}
	if tw.Confidence < 50 {
		level = "low"
	}

	return &ConfidenceExplanation{
		Score:   tw.Confidence,
		Level:   level,
		Factors: factors,
	}
}

// itoa converts int to string without importing strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	if neg {
		s = "-" + s
	}
	return s
}

// InferBaseURL extracts a base URL from workflow navigate steps when
// no baseURL was found in config.
func InferBaseURL(workflows []Workflow) string {
	for _, wf := range workflows {
		for _, tw := range wf.Tests {
			for _, step := range tw.Steps {
				if step.Type == "navigate" && step.URL != "" &&
					(strings.HasPrefix(step.URL, "http://") || strings.HasPrefix(step.URL, "https://")) {
					after := strings.Index(step.URL, "://")
					if after < 0 {
						continue
					}
					rest := step.URL[after+3:]
					slash := strings.Index(rest, "/")
					if slash > 0 {
						return step.URL[:after+3+slash]
					}
					return step.URL
				}
			}
		}
	}
	return ""
}

// computeRunReadiness calculates how many tests are ready to execute,
// split into three buckets:
//   - TestsReady: fully translated, runs via native step replay
//   - TestsFrameworkRuntime: runs via Playwright CLI (not native step replay)
//   - TestsPartial / TestsNeedConfig: genuinely incomplete, needs review
func computeRunReadiness(result *ImportResult) *RunReadiness {
	rr := &RunReadiness{}
	for _, sd := range result.SuiteDetails {
		for _, td := range sd.Tests {
			rr.Total++
			switch td.ImportState {
			case StateFullyImported:
				rr.TestsReady++
			case StateRepoRuntime:
				rr.TestsFrameworkRuntime++
			case StateNeedsConfig:
				rr.TestsNeedConfig++
			case StatePartialImport:
				rr.TestsPartial++
			case StateSourceLinkedOnly:
				rr.TestsPartial++
			default:
				if td.Confidence >= 80 {
					rr.TestsReady++
				} else {
					rr.TestsPartial++
				}
			}
		}
	}
	if rr.Total > 0 {
		rr.PercentReady = rr.TestsReady * 100 / rr.Total
		rr.PercentRunnable = (rr.TestsReady + rr.TestsFrameworkRuntime) * 100 / rr.Total
	}
	rr.TestsRequireReview = rr.TestsPartial + rr.TestsNeedConfig
	// Label: show native + framework-runtime breakdown
	nativeLabel := itoa(rr.TestsReady) + "/" + itoa(rr.Total) + " native"
	if rr.TestsFrameworkRuntime > 0 {
		fw := result.Framework
		if fw == "" {
			fw = "Playwright"
		}
		rr.ReplayabilityLabel = nativeLabel + ", " + itoa(rr.TestsFrameworkRuntime) + " via " + fw + " CLI"
	} else {
		rr.ReplayabilityLabel = nativeLabel + " replayable"
	}
	return rr
}

func adjustProjectConfidence(avg int, result *ImportResult) int {
	score := avg
	if result.RunReadiness != nil {
		score -= result.RunReadiness.TestsPartial * 4
		score -= result.RunReadiness.TestsNeedConfig * 5
	}
	if result.Validation != nil {
		score -= len(result.Validation.MissingFixtures) * 5
		score -= len(result.Validation.MissingEnvVars) * 3
		score -= len(result.Validation.MissingSecrets) * 3
		if result.Validation.AuthRequired && !result.Validation.IsRunnable {
			score -= 6
		}
	}
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func computeSuiteHealth(sd SuiteDetail) SuiteHealth {
	if len(sd.Tests) == 0 {
		return SuiteHealthNeedsReview
	}
	allFull := true
	for _, td := range sd.Tests {
		if td.ImportState == StateSourceLinkedOnly || td.ImportState == StateNeedsConfig {
			return SuiteHealthNeedsReview
		}
		if td.ImportState != StateFullyImported {
			allFull = false
		}
	}
	if allFull {
		return SuiteHealthFullyImported
	}
	return SuiteHealthPartial
}

func buildPartialImportDetails(result *ImportResult) *PartialImportDetails {
	pd := &PartialImportDetails{}
	if result == nil {
		return nil
	}

	for _, sd := range result.SuiteDetails {
		for _, td := range sd.Tests {
			for _, h := range td.UnresolvedHelpers {
				pd.UnresolvedHelpers = append(pd.UnresolvedHelpers, h)
			}
			for _, dep := range td.UnresolvedDeps {
				switch dep.Kind {
				case "fixture":
					pd.MissingFixtures = append(pd.MissingFixtures, dep.Name)
				case "env_var":
					pd.MissingEnvVars = append(pd.MissingEnvVars, dep.Name)
				case "auth_setup":
					pd.AuthSetupDependencies = append(pd.AuthSetupDependencies, dep.Name)
				case "wrapper_pattern":
					pd.RetryWrappers = append(pd.RetryWrappers, dep.Name)
				case "framework_runtime_pattern":
					// Playwright API that runs via CLI — separated from truly unsupported patterns
					pd.FrameworkRuntimePatterns = append(pd.FrameworkRuntimePatterns, dep.Name)
				case "unsupported_pattern":
					pd.UnsupportedPatterns = append(pd.UnsupportedPatterns, dep.Name)
				}
			}
		}
	}

	if result.Validation != nil {
		pd.MissingEnvVars = append(pd.MissingEnvVars, result.Validation.MissingEnvVars...)
		if result.Validation.AuthRequired {
			pd.AuthSetupDependencies = append(pd.AuthSetupDependencies, "Authentication setup required")
		}
	}

	if result.ClassifiedData != nil {
		for _, ue := range result.ClassifiedData.Unresolved {
			if ue.Severity == "assertion-risk" {
				pd.UnresolvedAssertions = append(pd.UnresolvedAssertions, ue.Expression)
			}
		}
	}

	pd.UnresolvedHelpers = dedupeStrings(pd.UnresolvedHelpers)
	pd.MissingFixtures = dedupeStrings(pd.MissingFixtures)
	pd.MissingEnvVars = dedupeStrings(pd.MissingEnvVars)
	pd.RetryWrappers = dedupeStrings(pd.RetryWrappers)
	pd.UnsupportedPatterns = dedupeStrings(pd.UnsupportedPatterns)
	pd.AuthSetupDependencies = dedupeStrings(pd.AuthSetupDependencies)
	pd.UnresolvedAssertions = dedupeStrings(pd.UnresolvedAssertions)

	pd.FrameworkRuntimePatterns = dedupeStrings(pd.FrameworkRuntimePatterns)

	if len(pd.UnresolvedHelpers) == 0 && len(pd.MissingFixtures) == 0 && len(pd.MissingEnvVars) == 0 &&
		len(pd.RetryWrappers) == 0 && len(pd.UnsupportedPatterns) == 0 && len(pd.AuthSetupDependencies) == 0 &&
		len(pd.UnresolvedAssertions) == 0 && len(pd.FrameworkRuntimePatterns) == 0 {
		return nil
	}
	return pd
}

func computeOverallStatus(result *ImportResult) string {
	if result == nil {
		return "Needs Review"
	}
	rr := result.RunReadiness
	if rr == nil {
		if result.ProjectState == StateFullyImported {
			return "Import Successful"
		}
		return "Needs Review"
	}

	if rr.Total == 0 || result.ProjectState == StateSourceLinkedOnly || result.ProjectState == StateNeedsConfig {
		return "Needs Review"
	}
	if result.ProjectState == StatePartialImport || rr.TestsPartial > 0 {
		return "Partial Import"
	}
	// All tests run via Playwright CLI — runnable but not natively translated
	if result.ProjectState == StateRepoRuntime ||
		(rr.TestsFrameworkRuntime > 0 && rr.TestsPartial == 0 && rr.TestsReady == 0) {
		return "Runnable with Framework Support"
	}
	// Mixed: some native, some framework-runtime, none partial
	if rr.TestsFrameworkRuntime > 0 && rr.TestsPartial == 0 {
		if len(result.Warnings) == 0 && len(result.Errors) == 0 {
			return "Import Successful"
		}
		return "Import Completed with Warnings"
	}
	if rr.TestsReady == rr.Total && len(result.Warnings) == 0 && len(result.Errors) == 0 {
		return "Import Successful"
	}
	return "Import Completed with Warnings"
}

func dedupeStrings(items []string) []string {
	if len(items) == 0 {
		return items
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// isBrowserBuiltinCheck extracts the method name from a dependency string like
// "adminContext.newPage()" and delegates to the adapter-supplied isBrowserBuiltin
// predicate. Falls back to isBrowserAPICall when fn is nil.
func isBrowserBuiltinCheck(name string, fn func(string) bool) bool {
	if fn == nil {
		return isBrowserAPICall(name)
	}
	clean := strings.TrimSuffix(name, "()")
	dot := strings.LastIndex(clean, ".")
	if dot < 0 {
		return false
	}
	return fn(clean[dot+1:])
}

// isBrowserAPICall returns true when the dependency name looks like a Playwright
// browser/context/locator API call rather than a real test-fixture helper.
// These are recorded as "fixture" kind because the variable appears as a test
// parameter, but they are built-in Playwright APIs — not missing fixtures.
//
// Examples that should return true:
//
//	adminContext.newPage()   customerContext.newPage()
//	skeletonLocator.locator()   imageBox.evaluate()
//	browser.newContext()
func isBrowserAPICall(name string) bool {
	// Extract the method part after the last dot (before the parentheses)
	// e.g. "adminContext.newPage()" → "newPage"
	clean := strings.TrimSuffix(name, "()")
	dot := strings.LastIndex(clean, ".")
	if dot < 0 {
		return false
	}
	method := clean[dot+1:]
	// Playwright BrowserContext / Page / Locator built-in methods that are NOT fixtures
	playwrightBuiltins := map[string]bool{
		"newPage":         true,
		"newContext":      true,
		"locator":         true,
		"evaluate":        true,
		"evaluateHandle":  true,
		"waitForSelector": true,
		"waitForResponse": true,
		"waitForRequest":  true,
		"waitForEvent":    true,
		"route":           true,
		"unroute":         true,
		"close":           true,
		"reload":          true,
	}
	return playwrightBuiltins[method]
}

// enrichClassifiedData adds ExampleValues to DynamicPatterns, Severity
// and SuggestedFix to UnresolvedExprs, and deduplicates FrameworkConstructs.
func enrichClassifiedData(classified *models.ClassifiedVariables) {
	if classified == nil {
		return
	}

	// 1. DynamicPattern example values
	for i := range classified.DynamicPatterns {
		dp := &classified.DynamicPatterns[i]
		dp.ExampleValue = dynamicPatternExample(dp.Type, dp.Expression)
	}

	// 2. UnresolvedExpr severity & suggested fix
	for i := range classified.Unresolved {
		ue := &classified.Unresolved[i]
		ue.Severity = classifyUnresolvedSeverity(ue)
		ue.SuggestedFix = suggestedFixForUnresolved(ue)
	}

	// 3. Dedup FrameworkConstructs by expression
	if len(classified.FrameworkConstructs) > 0 {
		seen := map[string]int{} // expression -> index in deduped
		var deduped []models.FrameworkConstruct
		for _, fc := range classified.FrameworkConstructs {
			if idx, ok := seen[fc.Expression]; ok {
				deduped[idx].Count++
			} else {
				seen[fc.Expression] = len(deduped)
				fc.Count = 1
				deduped = append(deduped, fc)
			}
		}
		classified.FrameworkConstructs = deduped
	}
}

// dynamicPatternExample returns a representative generated value.
func dynamicPatternExample(patternType, expression string) string {
	lower := strings.ToLower(expression)
	switch patternType {
	case "faker":
		if strings.Contains(lower, "firstname") || strings.Contains(lower, "first_name") {
			return "Emily"
		}
		if strings.Contains(lower, "lastname") || strings.Contains(lower, "last_name") {
			return "Johnson"
		}
		if strings.Contains(lower, "fullname") || strings.Contains(lower, "name") {
			return "Emily Johnson"
		}
		if strings.Contains(lower, "email") {
			return "emily.johnson@example.com"
		}
		if strings.Contains(lower, "phone") {
			return "+1-555-0123"
		}
		if strings.Contains(lower, "company") {
			return "Acme Corp"
		}
		if strings.Contains(lower, "address") || strings.Contains(lower, "street") {
			return "123 Main St"
		}
		if strings.Contains(lower, "city") {
			return "San Francisco"
		}
		if strings.Contains(lower, "word") {
			return "lorem"
		}
		if strings.Contains(lower, "sentence") {
			return "Lorem ipsum dolor sit amet."
		}
		if strings.Contains(lower, "number") || strings.Contains(lower, "int") {
			return "42"
		}
		if strings.Contains(lower, "url") {
			return "https://example.com/path"
		}
		return "<generated>"
	case "uuid":
		return "550e8400-e29b-41d4-a716-446655440000"
	case "nanoid":
		return "V1StGXR8_Z5jdHi6B-myT"
	case "timestamp":
		return "1719849600000"
	case "random":
		if strings.Contains(lower, "math.random") {
			return "0.7342"
		}
		return "8472"
	}
	return ""
}

// classifyUnresolvedSeverity determines the impact of an unresolved expression.
func classifyUnresolvedSeverity(ue *models.UnresolvedExpr) string {
	lower := strings.ToLower(ue.Expression)

	// Blocking: navigation/setup-critical references
	if strings.Contains(lower, "baseurl") || strings.Contains(lower, "base_url") ||
		strings.Contains(lower, "login") || strings.Contains(lower, "auth") {
		return "blocking"
	}

	// Execution risk: object references that will cause runtime errors
	if ue.Context == "object_reference" || ue.Context == "spread_in_object" {
		return "execution-risk"
	}

	// Assertion risk: used in expect/assert
	if strings.Contains(lower, "expect") || strings.Contains(lower, "assert") ||
		strings.Contains(lower, "tocontain") || strings.Contains(lower, "tobe") {
		return "assertion-risk"
	}

	return "low-impact"
}

// suggestedFixForUnresolved returns a plain-text fix suggestion.
func suggestedFixForUnresolved(ue *models.UnresolvedExpr) string {
	lower := strings.ToLower(ue.Expression)

	if ue.Context == "spread_in_object" {
		return "Extract spread properties into explicit key-value pairs"
	}
	if ue.Context == "object_reference" {
		return "Replace object reference with a variable or inline the value"
	}
	if strings.Contains(lower, "process.env") {
		name := ue.Expression
		if idx := strings.LastIndex(name, "."); idx >= 0 {
			name = name[idx+1:]
		}
		return "Add " + name + " to project variables"
	}
	if strings.Contains(lower, "config") || strings.Contains(lower, "baseurl") {
		return "Set value in project configuration"
	}
	if strings.Contains(lower, "helper") || strings.Contains(lower, "utils") {
		return "Inline the helper logic or mark as fixture"
	}

	return "Review and replace with a literal value or variable"
}
