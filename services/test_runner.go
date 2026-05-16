package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// TestRunnerService handles execution of test runs.
//
// Plan 03 Phase 2b adds a drivers.Registry seam — new execution paths should
// resolve a BrowserDriver from registry instead of holding *BrowserbaseService
// directly. The existing browserbase field is kept for the legacy
// ExecuteTestScenario call below; future work removes it once execution loops
// move onto BrowserDriver.Execute.
//
// Plan 03 Phase 2d adds the failureHandlers seam — see RegisterFailureHandler
// and ApplyFailureHandlers below.
type TestRunnerService struct {
	db          drivers.Storage
	browserbase *BrowserbaseService
	apiRunner   *APIRunnerService
	registry    *drivers.Registry
	activeRuns  map[string]context.CancelFunc
	mu          sync.RWMutex

	// failureHandlers are consulted in registration order when a step fails.
	// Empty in OSS — enterprise registers an AI self-healing handler on top.
	// Guarded by mu.
	failureHandlers []drivers.StepFailureHandler
}

// NewTestRunnerService creates a new TestRunner service.
func NewTestRunnerService(db drivers.Storage, bb *BrowserbaseService, ar *APIRunnerService) *TestRunnerService {
	return &TestRunnerService{
		db:          db,
		browserbase: bb,
		apiRunner:   ar,
		activeRuns:  make(map[string]context.CancelFunc),
	}
}

// SetRegistry wires the driver registry post-construction. Optional in Phase
// 2b — Manager calls this when assembling services. Once execution loops
// migrate to BrowserDriver this becomes a required constructor parameter.
func (s *TestRunnerService) SetRegistry(r *drivers.Registry) {
	s.registry = r
}

// RegisterFailureHandler appends a step-failure handler — Plan 03 Phase 2d.
//
// Handlers are consulted in registration order by ApplyFailureHandlers when a
// step fails. OSS registers none; the enterprise binary registers an AI
// self-healing handler at startup:
//
//	server.TestRunner.RegisterFailureHandler(
//	    healers.NewAISelectorHealer(server.Drivers.AI()))
//
// Safe to call concurrently, though in practice handlers are registered once
// at startup before any run begins.
func (s *TestRunnerService) RegisterFailureHandler(h drivers.StepFailureHandler) {
	if h == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failureHandlers = append(s.failureHandlers, h)
}

// FailureHandlerCount reports how many handlers are registered. Useful for
// /api/v1/features-style introspection and tests.
func (s *TestRunnerService) FailureHandlerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.failureHandlers)
}

// ApplyFailureHandlers runs the registered handlers against a failed step,
// returning the first handler's healed replacement (and true) or (nil, false)
// when nothing handled it. cause is classified into a selector mismatch or a
// timeout so the matching handler method is dispatched; an unclassifiable
// cause is offered to OnSelectorMismatch as the catch-all.
//
// With zero handlers registered (the OSS default) this is a cheap no-op that
// always returns (nil, false). The execution loop in browserbase.go does not
// yet call this — wiring it into the live retry path is tracked for Plan 03
// Phase 2f, when the loop moves onto BrowserDriver.Execute.
func (s *TestRunnerService) ApplyFailureHandlers(ctx context.Context, step *models.TestStep, cause error) (*models.TestStep, bool) {
	s.mu.RLock()
	handlers := s.failureHandlers
	s.mu.RUnlock()
	if len(handlers) == 0 {
		return nil, false
	}

	isTimeout := isTimeoutErr(cause)
	for _, h := range handlers {
		var (
			healed *models.TestStep
			ok     bool
		)
		if isTimeout {
			healed, ok = h.OnTimeout(ctx, step, cause)
		} else {
			healed, ok = h.OnSelectorMismatch(ctx, step, cause)
		}
		if ok && healed != nil {
			fmt.Printf("step-failure handler %q healed step %q\n", h.Name(), step.Description)
			return healed, true
		}
	}
	return nil, false
}

// isTimeoutErr reports whether cause represents a deadline/timeout failure
// rather than a selector mismatch. It checks the context sentinel first, then
// falls back to a substring match for chromedp's timeout phrasing.
func isTimeoutErr(cause error) bool {
	if cause == nil {
		return false
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(cause.Error())
	return strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "deadline exceeded")
}

// ExecuteTestRun executes a test run asynchronously
func (s *TestRunnerService) ExecuteTestRun(run *models.TestRun) {
	// Update status to running
	run.Status = "running"
	startedAt := time.Now()
	run.StartedAt = &startedAt
	if err := s.db.UpdateTestRun(run.ID, run); err != nil {
		fmt.Printf("ERROR failed to update test run status: %v\n", err)
		return
	}

	// Fetch test cases
	var testCases []models.TestCase
	var err error
	if run.SuiteID != "" {
		testCases, err = s.db.ListTestCases(run.SuiteID)
	} else if run.ScenarioID != "" {
		// Single scenario run - we might need to handle this differently if we want to run a specific test case
		// But for now, if it's a suite run, we get all cases in the suite
	}

	if err != nil {
		s.failRun(run, fmt.Sprintf("failed to fetch test cases: %v", err))
		return
	}

	if len(testCases) == 0 {
		s.failRun(run, "no test cases found in suite")
		return
	}

	// Execute each test case
	passed := 0
	failed := 0
	results := make(map[string]interface{})

	// Create cancellable context for the entire run
	ctx, cancel := context.WithCancel(context.Background())

	// Store cancel function
	s.mu.Lock()
	s.activeRuns[run.ID] = cancel
	s.mu.Unlock()

	// Ensure cleanup
	defer func() {
		s.mu.Lock()
		delete(s.activeRuns, run.ID)
		s.mu.Unlock()
		cancel()
	}()

	for _, testCase := range testCases {
		// Check if run was cancelled
		select {
		case <-ctx.Done():
			fmt.Printf("Test run %s cancelled\n", run.ID)
			// Mark remaining as cancelled if needed, or just stop
			// For now, break loop, final status update will handle it
			goto EndRun
		default:
		}

		// For now, we only support AI generated steps that are stored as scenarios.
		// If TestCase maps to Scenario 1:1, we need to find the scenario.
		// Or if TestCase IS the source of truth, we execute its steps.
		// Assuming TestCase has ID, and we might have steps in it.

		// If using Browserbase, we need a TestScenario object.
		// Convert TestCase to Scenario or fetch linked Scenario?
		// For simplicity, let's assuming we construct a temporary scenario from the test case steps

		scenario := &models.TestScenario{
			ID:        testCase.ID,
			Name:      testCase.Name,
			TestSteps: testCase.Steps,
			// If we have generated steps in code, we might need parsing.
			// But if 'Steps' is populated (JSONB), we use that.
		}

		// If no steps, skip
		if len(scenario.TestSteps) == 0 {
			fmt.Printf("WARN skipping test case %s: no steps\n", testCase.Name)
			continue
		}

		fmt.Printf("Executing test case: %s\n", testCase.Name)

		// Execute with timeout (using parent context for cancellation)
		stepCtx, stepCancel := context.WithTimeout(ctx, 2*time.Minute)
		defer stepCancel()

		// Initialize result entry for this test case
		resultEntry := map[string]interface{}{
			"test_case_id": testCase.ID,
			"name":         testCase.Name,
			"status":       "running",
			"steps":        []map[string]interface{}{},
		}

		// Add to results immediately so UI sees it running
		results[testCase.ID] = resultEntry
		run.Results = results
		s.db.UpdateTestRun(run.ID, run)

		// Callback for real-time updates
		onStepComplete := func(stepResult map[string]interface{}) {
			// Update local steps list
			if existingSteps, ok := resultEntry["steps"].([]map[string]interface{}); ok {
				resultEntry["steps"] = append(existingSteps, stepResult)
			} else {
				// Initialize if needed (though we initialized above)
				resultEntry["steps"] = []map[string]interface{}{stepResult}
			}

			// Update status in results
			results[testCase.ID] = resultEntry
			run.Results = results

			// Persist to DB
			// Note: In high volume, we might want to throttle this, but for <50 steps it's fine.
			go s.db.UpdateTestRun(run.ID, run)
		}

		runResult, err := s.browserbase.ExecuteTestScenario(stepCtx, scenario, onStepComplete)

		// Finalize result entry
		if err != nil {
			fmt.Printf("ERROR executing test case %s: %v\n", testCase.Name, err)
			resultEntry["status"] = "failed"
			resultEntry["error"] = err.Error()
			failed++
		} else if runResult != nil {
			resultEntry["status"] = runResult.Status
			resultEntry["duration_ms"] = runResult.DurationMs
			resultEntry["session_replay"] = runResult.SessionReplay
			// Update steps from final result just in case
			if finalSteps, ok := runResult.Results["steps"].([]map[string]interface{}); ok {
				resultEntry["steps"] = finalSteps
			}

			if runResult.Status == "passed" {
				passed++
			} else {
				failed++
				if runResult.ErrorMessage != "" {
					resultEntry["error"] = runResult.ErrorMessage
				} else {
					resultEntry["error"] = "Test failed without specific error message"
				}
			}
		}

		// Update final state for this test case
		results[testCase.ID] = resultEntry

		results[testCase.ID] = resultEntry
	}

EndRun:
	// Update final status
	if ctx.Err() == context.Canceled {
		run.Status = "cancelled"
	} else {
		run.Status = "passed"
		if failed > 0 {
			run.Status = "failed"
			// Set top-level error message from the first failure found in results
			fmt.Printf("DEBUG: Test run failed with %d failures. Checking results for error message...\n", failed)
			foundError := false
			for k, v := range results {
				if entry, ok := v.(map[string]interface{}); ok {
					fmt.Printf("DEBUG: Checking result entry for %s: %+v\n", k, entry)
					if entry["status"] == "failed" {
						if errMsg, ok := entry["error"].(string); ok {
							run.ErrorMessage = errMsg
							fmt.Printf("DEBUG: Found error message: %s\n", errMsg)
							foundError = true
							break
						} else {
							fmt.Printf("DEBUG: Failed entry has no 'error' string field\n")
						}
					}
				} else {
					fmt.Printf("DEBUG: Result entry %s is not a map[string]interface{}\n", k)
				}
			}
			if !foundError {
				fmt.Printf("DEBUG: No error message found in results map\n")
			}
		}
	}
	completedAt := time.Now()
	run.CompletedAt = &completedAt
	run.DurationMs = int(completedAt.Sub(startedAt).Milliseconds())
	run.Results = results
	run.PassedTests = passed
	run.FailedTests = failed

	if err := s.db.UpdateTestRun(run.ID, run); err != nil {
		fmt.Printf("ERROR failed to complete test run: %v\n", err)
	}

	fmt.Printf("Test run %s completed. Status: %s\n", run.ID, run.Status)
}

// StopTestRun stops a running test run
func (s *TestRunnerService) StopTestRun(runID string) error {
	s.mu.RLock()
	cancel, ok := s.activeRuns[runID]
	s.mu.RUnlock()

	if !ok {
		return fmt.Errorf("test run %s not found or not active", runID)
	}

	cancel()
	return nil
}

// RegisterRun registers a test run with a cancel function
func (s *TestRunnerService) RegisterRun(runID string, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activeRuns[runID] = cancel
}

// UnregisterRun removes a test run from the active runs map
func (s *TestRunnerService) UnregisterRun(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.activeRuns, runID)
}

func (s *TestRunnerService) failRun(run *models.TestRun, msg string) {
	run.Status = "failed"
	run.ErrorMessage = msg
	completedAt := time.Now()
	run.CompletedAt = &completedAt
	s.db.UpdateTestRun(run.ID, run)
	fmt.Printf("Test run %s failed: %s\n", run.ID, msg)
}
