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
func BuildResult(
	index *FileIndex,
	graph *DependencyGraph,
	workflows []Workflow,
	classified *models.ClassifiedVariables,
	detectedTestData *models.TestDataDetectionResult,
	executionPlan *ExecutionPlan,
	pipelineWarnings []string,
	pipelineErrors []string,
) *ImportResult {
	result := &ImportResult{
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
				Name:           tw.Name,
				TestType:       tw.TestType,
				Tags:           tw.Tags,
				StepCount:      len(tw.Steps),
				SourceFile:     tw.SourceFile,
				SourceLine:     tw.SourceLine,
				Priority:       tw.Priority,
				Confidence:     tw.Confidence,
				ImportState:    tw.ImportState,
				EmptyReason:    tw.EmptyReason,
				UnresolvedDeps: tw.UnresolvedDeps,
			}
			for _, uh := range tw.UnresolvedHelpers {
				td.UnresolvedHelpers = append(td.UnresolvedHelpers, uh.ObjectName+"."+uh.MethodName+"()")
			}
			td.ImportStatus = computeImportStatus(tw.Confidence, len(tw.UnresolvedHelpers), len(tw.Steps))
			sd.Tests = append(sd.Tests, td)

			for _, tag := range tw.Tags {
				result.TagSummary[tag]++
			}
		}

		result.SuiteDetails = append(result.SuiteDetails, sd)
	}

	// Override UITests/APITests with execution plan counts
	if executionPlan != nil {
		result.Stats.APITests = len(executionPlan.APITests)
		result.Stats.UITests = len(executionPlan.UITests)
		result.Stats.HybridTests = len(executionPlan.HybridTests)
	}

	// Project-level confidence
	if testCount > 0 {
		result.ProjectConfidence = totalConfidence / testCount
	}

	// Project-level import state
	result.ProjectState = computeProjectState(result)

	// Pre-run validation
	result.Validation = computeValidation(classified, index, result)

	return result
}

// computeProjectState determines the overall project import state.
func computeProjectState(result *ImportResult) ImportState {
	hasPartial := false
	hasSourceOnly := false

	for _, sd := range result.SuiteDetails {
		for _, td := range sd.Tests {
			switch td.ImportState {
			case StateSourceLinkedOnly:
				hasSourceOnly = true
			case StatePartialImport:
				hasPartial = true
			case StateNeedsConfig:
				hasPartial = true
			}
		}
	}

	if hasSourceOnly && !hasPartial && result.Stats.TestCases > 0 {
		return StateSourceLinkedOnly
	}
	if hasPartial || hasSourceOnly {
		return StatePartialImport
	}
	if result.Validation != nil && !result.Validation.IsRunnable {
		return StateNeedsConfig
	}
	return StateFullyImported
}

// computeValidation checks for missing secrets, env vars, and auth
// requirements that would prevent tests from running.
func computeValidation(classified *models.ClassifiedVariables, index *FileIndex, result *ImportResult) *ImportValidation {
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

	return v
}

// computeImportStatus determines the badge label for a test case.
func computeImportStatus(confidence int, unresolvedCount int, stepCount int) string {
	if stepCount == 0 {
		return "needs_review"
	}
	if unresolvedCount > 0 || (confidence > 0 && confidence < 80) {
		return "partial"
	}
	if confidence >= 80 || confidence == 0 {
		return "complete"
	}
	return "needs_review"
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

// InferBaseURL extracts a base URL from workflow navigate steps when
// no baseURL was found in config.
func InferBaseURL(workflows []Workflow) string {
	for _, wf := range workflows {
		for _, tw := range wf.Tests {
			for _, step := range tw.Steps {
				if step.Type == "navigate" && step.URL != "" &&
					(strings.HasPrefix(step.URL, "http://") || strings.HasPrefix(step.URL, "https://")) &&
					!strings.Contains(step.URL, "localhost") {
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
