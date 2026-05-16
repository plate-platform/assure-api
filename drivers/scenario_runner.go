package drivers

// Plan 03 Carry-over 1 — registry-driven scenario runner.
//
// ScenarioRunner is the replacement for the legacy
// services.BrowserbaseService.ExecuteTestScenario, built against the
// BrowserDriver interface instead of the concrete service type. It resolves a
// driver from the registry, starts a session, dispatches steps via
// BrowserSession.Execute, and consults a FailureHandlerInvoker (typically
// services.TestRunnerService) for self-healing on failure.
//
// Scope today:
//   - Step coverage = whatever the resolved BrowserDriver supports.
//     LocalBrowserDriver covers ~22 chromedp-driven types; exotic types
//     (framework_runtime_required, network_route, api_*) still need the legacy
//     services.BrowserbaseService.ExecuteTestScenario path.
//   - Honors scenario.SelfHealingEnabled by calling ApplyFailureHandlers and
//     retrying the healed step once.
//   - Surfaces onStepComplete callbacks matching the legacy shape so the
//     existing test_runs UI streaming works unchanged.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// FailureHandlerInvoker is implemented by services.TestRunnerService — the
// runner consults it on step failure when self-healing is enabled. Defined
// here as an interface (not an import) so this package stays free of circular
// dependencies with services/.
type FailureHandlerInvoker interface {
	ApplyFailureHandlers(ctx context.Context, step *models.TestStep, cause error) (*models.TestStep, bool)
	FailureHandlerCount() int
}

// ScenarioRunner executes a full TestScenario through the BrowserDriver
// abstraction. Construct one per server and call ExecuteTestScenario from API
// handlers.
type ScenarioRunner struct {
	registry         *Registry
	failureInvoker   FailureHandlerInvoker
	interStepDelayMs int
}

// NewScenarioRunner builds a runner. registry must have at least one
// BrowserDriver registered. failureInvoker may be nil — when nil, no
// self-healing is attempted regardless of scenario.SelfHealingEnabled.
func NewScenarioRunner(registry *Registry, failureInvoker FailureHandlerInvoker, interStepDelayMs int) *ScenarioRunner {
	if registry == nil {
		panic("drivers: NewScenarioRunner called with nil registry")
	}
	return &ScenarioRunner{
		registry:         registry,
		failureInvoker:   failureInvoker,
		interStepDelayMs: interStepDelayMs,
	}
}

// ErrUnsupportedStep signals the driver couldn't handle the step type. Callers
// catching it can fall back to the legacy executor for that scenario.
var ErrUnsupportedStep = errors.New("drivers: step type not supported by registered driver")

// StepCallback mirrors the legacy executeStep onStepComplete shape so existing
// streaming UI keeps working.
type StepCallback func(map[string]interface{})

// ExecuteTestScenario is the registry-driven replacement for
// services.BrowserbaseService.ExecuteTestScenario. Behavior contract:
//
//   - browserName "" picks the registry default. Pass "browserbase" to force
//     cloud, "local" for local.
//   - On any non-Optional step failure, the scenario marks failed and stops.
//   - On a non-Optional failure with SelfHealing enabled, FailureHandlers are
//     consulted; if one returns a healed step it's retried once.
//   - Returns the populated TestRun model — caller is responsible for
//     persisting it.
func (r *ScenarioRunner) ExecuteTestScenario(
	ctx context.Context,
	scenario *models.TestScenario,
	browserName string,
	onStep StepCallback,
) (*models.TestRun, error) {
	if scenario == nil {
		return nil, fmt.Errorf("scenario runner: scenario is nil")
	}

	driver, err := r.registry.Browser(browserName)
	if err != nil {
		return nil, fmt.Errorf("scenario runner: resolve browser %q: %w", browserName, err)
	}

	// Start a session bound to the scenario's BaseURL when present.
	startedAt := time.Now()
	session, err := driver.StartSession(ctx, SessionOpts{
		ProjectID: scenario.ProjectID,
		// BaseURL deliberately not set from the scenario — TestScenario doesn't
		// carry one; callers pass it via the first navigate step.
	})
	if err != nil {
		return nil, fmt.Errorf("scenario runner: start session: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = session.Close(closeCtx)
	}()

	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}

	testRun := &models.TestRun{
		ScenarioID:  scenario.ID,
		ProjectID:   scenario.ProjectID,
		Status:      "running",
		StartedAt:   &startedAt,
		Environment: driver.Name(),
		SessionID:   session.ID(),
		Results:     map[string]interface{}{},
	}
	if rec, ok := session.(RecordableSession); ok {
		// Surface the replay URL at start time so the streaming UI can link to
		// it while the run is still in flight.
		if err := rec.StartRecording(ctx); err == nil {
			if rr, err := rec.StopRecording(ctx); err == nil {
				testRun.SessionReplay = rr.URL
			}
		}
	}

	var stepResults []map[string]interface{}
	passed, failed, healed, skipped := 0, 0, 0, 0
	maxHealAttempts := 3
	healAttempts := 0

	for i := range steps {
		step := steps[i]
		entry := map[string]interface{}{
			"step_index":  i,
			"description": step.Description,
			"type":        step.Type,
			"status":      "running",
		}

		stepRes, runErr := session.Execute(ctx, &step)

		// Empty/explicit skip — driver may signal via Status="skipped".
		if stepRes != nil && stepRes.Status == "skipped" {
			entry["status"] = "skipped"
			skipped++
			stepResults = append(stepResults, entry)
			emitStep(onStep, entry)
			continue
		}

		if runErr != nil {
			tried := false
			// Self-healing path — invoke registered handlers if enabled.
			if scenario.SelfHealingEnabled && r.failureInvoker != nil &&
				r.failureInvoker.FailureHandlerCount() > 0 && healAttempts < maxHealAttempts {

				if healedStep, ok := r.failureInvoker.ApplyFailureHandlers(ctx, &step, runErr); ok && healedStep != nil {
					tried = true
					healAttempts++

					retryRes, retryErr := session.Execute(ctx, healedStep)
					if retryErr == nil {
						entry["status"] = "healed"
						entry["original_error"] = runErr.Error()
						entry["healed_selector"] = healedStep.Selector
						if retryRes != nil {
							entry["duration_ms"] = retryRes.Duration.Milliseconds()
						}
						healed++
						stepResults = append(stepResults, entry)
						emitStep(onStep, entry)
						continue
					}
					// Healed retry also failed — fall through to fail path.
					entry["heal_retry_error"] = retryErr.Error()
				}
			}

			entry["status"] = "failed"
			entry["error"] = runErr.Error()
			if !tried {
				entry["healed"] = false
			}
			failed++

			if !step.Optional {
				testRun.Status = "failed"
				testRun.ErrorMessage = runErr.Error()
				stepResults = append(stepResults, entry)
				emitStep(onStep, entry)
				break
			}
		} else {
			entry["status"] = "passed"
			if stepRes != nil {
				entry["duration_ms"] = stepRes.Duration.Milliseconds()
				if len(stepRes.Captured) > 0 {
					entry["captured"] = stepRes.Captured
				}
			}
			passed++
		}

		stepResults = append(stepResults, entry)
		emitStep(onStep, entry)

		// Inter-step delay (config-driven, matches legacy behavior).
		if r.interStepDelayMs > 0 && i < len(steps)-1 {
			select {
			case <-ctx.Done():
				testRun.Status = "cancelled"
				break
			case <-time.After(time.Duration(r.interStepDelayMs) * time.Millisecond):
			}
		}
	}

	// Finalize.
	testRun.Results = map[string]interface{}{
		"steps":        stepResults,
		"passed_steps": passed,
		"failed_steps": failed,
		"healed_steps": healed,
		"skipped_steps": skipped,
		"total_steps":  len(steps),
	}
	if testRun.Status == "running" {
		if failed > 0 {
			testRun.Status = "failed"
		} else {
			testRun.Status = "passed"
		}
	}
	completedAt := time.Now()
	testRun.CompletedAt = &completedAt
	testRun.DurationMs = int(completedAt.Sub(startedAt).Milliseconds())
	testRun.Duration = int(completedAt.Sub(startedAt).Seconds())
	testRun.PassedTests = passed
	testRun.FailedTests = failed
	testRun.TotalTests = len(steps)
	return testRun, nil
}

// TestCaseResult mirrors the legacy services.TestCaseResult so handlers can
// swap registry-runner output in without reaching back into the services
// package. Plan 03 Carry-over 1.
type TestCaseResult struct {
	Status      string
	PassedSteps int
	FailedSteps int
	DurationMs  int64
	StepResults []map[string]interface{}
	SessionID   string
	StreamURL   string
}

// ExecuteTestCase runs a TestCase via the registry. It wraps the case in a
// throwaway scenario (so the existing scenario loop handles the work) and
// reshapes the resulting *TestRun into a TestCaseResult.
//
// This is the api/handlers.go ExecuteTestCase replacement — callers can dispatch
// between this and the legacy services.BrowserbaseService.ExecuteTestCase based
// on cfg.Execution.UseRegistryRunner + CanRunTestCase.
func (r *ScenarioRunner) ExecuteTestCase(
	ctx context.Context,
	testCase *models.TestCase,
	browserName string,
	onStep StepCallback,
) (*TestCaseResult, error) {
	if testCase == nil {
		return nil, fmt.Errorf("scenario runner: testCase is nil")
	}
	scenario := &models.TestScenario{
		ID:                      testCase.ID,
		Name:                    testCase.Name,
		Description:             testCase.Description,
		TestSteps:               testCase.Steps,
		SelfHealingEnabled:      testCase.SelfHealingEnabled,
		VisualValidationEnabled: testCase.VisualValidationEnabled,
		RobustClickEnabled:      testCase.RobustClickEnabled,
		FeatureToggles:          testCase.FeatureToggles,
	}
	run, err := r.ExecuteTestScenario(ctx, scenario, browserName, onStep)
	if err != nil {
		return nil, err
	}
	stepResults, _ := run.Results["steps"].([]map[string]interface{})
	return &TestCaseResult{
		Status:      run.Status,
		PassedSteps: run.PassedTests,
		FailedSteps: run.FailedTests,
		DurationMs:  int64(run.DurationMs),
		StepResults: stepResults,
		SessionID:   run.SessionID,
		StreamURL:   run.SessionReplay,
	}, nil
}

// CanRunTestCase reports whether every step in the test case maps to a
// driver-supported step type. Mirrors CanRunScenario for the TestCase shape.
func (r *ScenarioRunner) CanRunTestCase(tc *models.TestCase) bool {
	if tc == nil {
		return false
	}
	for i := range tc.Steps {
		if !r.SupportsStep(tc.Steps[i].Type) {
			return false
		}
	}
	return true
}

// SupportsStep reports whether the registered default BrowserDriver supports
// the given step type. Callers use this to choose between the registry
// runner and the legacy executor for a given scenario.
func (r *ScenarioRunner) SupportsStep(stepType string) bool {
	driver, err := r.registry.Browser("")
	if err != nil {
		return false
	}
	// We don't have a clean "list supported" API on BrowserDriver — the
	// pragmatic check is: try a dry-run dispatch by name. For now, hardcode the
	// known LocalBrowserDriver coverage. When more drivers land they can
	// participate via a SupportedSteps() method on a sub-interface.
	if driver.Name() != "local" {
		// Conservative: only LocalBrowserDriver has a known dispatch table; the
		// enterprise BrowserbaseDriver is similarly minimal but its supported
		// set isn't enumerated here yet.
		return false
	}
	switch strings.ToLower(stepType) {
	case "navigate", "click", "double_click", "dblclick", "right_click",
		"hover", "focus", "blur", "fill", "type", "select", "check", "uncheck",
		"press_key", "scroll", "capture_text", "capture_value",
		"capture_attribute", "wait", "screenshot", "assert", "assert_text",
		"assert_contains", "assert_value", "assert_visible", "assert_hidden",
		"assert_count", "assert_url", "assert_url_contains", "assert_title",
		// Newly ported in the post-2f tail:
		"assert_class", "assert_not_class",
		"assert_local_storage", "assert_session_storage",
		"js_eval", "page_eval", "wait_for_function", "expect_poll",
		// Import artifacts that must fail loudly (not silently skipped):
		"helper_call", "unresolved_helper",
		"done":
		return true
	default:
		return false
	}
}

// CanRunScenario reports whether every step in the scenario is supported by
// the resolved driver. False means callers should fall back to the legacy
// executor.
func (r *ScenarioRunner) CanRunScenario(scenario *models.TestScenario) bool {
	if scenario == nil {
		return false
	}
	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}
	for i := range steps {
		if !r.SupportsStep(steps[i].Type) {
			return false
		}
	}
	return true
}

func emitStep(cb StepCallback, entry map[string]interface{}) {
	if cb != nil {
		cb(entry)
	}
}
