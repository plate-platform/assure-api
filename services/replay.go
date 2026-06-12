package services

// Layer 4 — deterministic replay (docs/autopilot-guardrails-architecture.md
// §5, rollout §6 item 6, Appendix D "replay drift is fail-by-default").
//
// ReplayAutonomous iterates a scenario's FROZEN steps with NO LLM in the loop:
// resolution is seeded from each step's ResolvedHandle (never the planner),
// success is judged by the Layer-2 state-delta oracle plus the frozen
// PostState fingerprint, and divergence semantics follow Appendix D:
//
//   - selector rotted BUT effect achieved (a fallback resolved AND the state
//     asserts)  → heal the selector silently; re-freeze the HANDLE only.
//   - effect NOT achieved → TEST FAILURE with a precise reason. No re-plan,
//     no PostState overwrite — a test that re-baselines on divergence can
//     never report a regression.
//
// The planner being the only stochastic component, removing it makes the run
// deterministic by construction; TokenUsage on a replay run is zero.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/models"
)

// seedStepFromHandle rewrites a frozen step's targeting fields so resolution
// is anchored on the proven handle. Comet-id selectors are snapshot-scoped —
// in a fresh session they would resolve to arbitrary other elements — so they
// are stripped from both the primary selector and the fallback chain.
func seedStepFromHandle(step *models.TestStep) {
	h := step.ResolvedHandle
	if h != nil && h.ResolvedSelector != "" {
		step.Selector = h.ResolvedSelector
	}
	if strings.HasPrefix(step.Selector, "[data-comet-id='") {
		step.Selector = ""
	}
	// Fresh slice — `step` is a value copy whose AlternativeSelectors header
	// still aliases the frozen scenario's backing array; an in-place filter
	// would corrupt it.
	alts := make([]string, 0, len(step.AlternativeSelectors))
	for _, a := range step.AlternativeSelectors {
		if a != "" && !strings.HasPrefix(a, "[data-comet-id='") && a != step.Selector {
			alts = append(alts, a)
		}
	}
	step.AlternativeSelectors = alts
	if len(step.Coordinate) < 2 && h != nil && len(h.Coordinate) >= 2 {
		step.Coordinate = h.Coordinate
	}
	// A coordinate-strategy handle has no durable selector — drive the
	// executor's sanctioned coordinate path directly rather than letting a
	// rotted/invented discovery selector burn its retry budget first.
	if h != nil && h.ResolvedStrategy == "coordinate" && len(step.Coordinate) >= 2 {
		step.Selector = "visual-fallback-coords"
	}
}

// ReplayAutonomous executes a frozen scenario deterministically. It returns
// the test run, the executed steps (with any silently-healed handles
// re-frozen), and whether any handle was healed (so the caller can persist
// the updated scenario).
func (s *BrowserbaseService) ReplayAutonomous(ctx context.Context, scenario *models.TestScenario, browserType string, onStep func(*models.AgentAction)) (*models.TestRun, []models.TestStep, bool, error) {
	frozen := scenario.GeneratedSteps
	if len(frozen) == 0 {
		frozen = scenario.TestSteps
	}
	if !HasFrozenSteps(frozen) {
		return nil, nil, false, fmt.Errorf("scenario %s has no frozen steps to replay", scenario.ID)
	}

	testRun := &models.TestRun{
		Status:        "running",
		ScenarioID:    scenario.ID,
		ProjectID:     scenario.ProjectID,
		ExecutionMode: "replay",
		Environment:   "autonomous",
		TokenUsage:    &models.TokenUsage{}, // no LLM in the loop — stays zero
	}

	session, err := s.CreateSessionWithType(ctx, browserType)
	if err != nil {
		return nil, nil, false, fmt.Errorf("failed to create browser session: %w", err)
	}
	defer func() {
		if session != nil && session.ID != "" {
			s.StopSession(session.ID)
		}
	}()
	if session.ChromeCtx == nil {
		return nil, nil, false, fmt.Errorf("session ChromeCtx is nil after creation (ID: %s)", session.ID)
	}
	if err := s.ConnectToSession(ctx, session); err != nil {
		return nil, nil, false, fmt.Errorf("failed to connect to browser: %w", err)
	}
	if err := chromedp.Run(session.ChromeCtx); err != nil {
		return nil, nil, false, fmt.Errorf("chromedp.Run validation failed: %w", err)
	}
	// Auto-login (Issue 2a) — replay needs the same authenticated context the
	// discovery run had.
	if err := s.applyRunAuth(ctx, session); err != nil {
		return nil, nil, false, err
	}
	testRun.SessionID = session.ID

	cdpCtx := context.WithValue(session.ChromeCtx, cdpURLContextKey{}, session.ConnectURL)
	startedAt := time.Now()
	var executed []models.TestStep
	var stepResults []map[string]interface{}
	passedSteps, failedSteps := 0, 0
	healedAny := false
	flag := func(kind, reason string, stepNum int) {
		testRun.Flags = append(testRun.Flags, models.RunFlag{Kind: kind, Reason: reason, StepNumber: stepNum})
	}

	for i := range frozen {
		if ctx.Err() != nil || session.ChromeCtx.Err() != nil {
			testRun.Status = "cancelled"
			break
		}
		step := frozen[i] // copy; healed handles written back to frozen[i]
		if replaySkippable(step) {
			continue
		}
		stepNum := len(executed) + 1
		fmt.Printf("\n=== Replay Step %d: %s (%s) ===\n", stepNum, truncStr(step.Description, 70), step.Action)

		seedStepFromHandle(&step)

		beforeState := s.captureObservedState(session, "replay-pre")
		preSelector := step.Selector
		execErr := s.executeStep(cdpCtx, &step)
		if execErr == errStepSkipped {
			continue
		}
		// Collapsed-composer recovery, same as the discovery loop's type case:
		// the frozen anchor may be a trigger (placeholder row) that opens the
		// real editor only on click. revealAndTypeComposer is deterministic
		// (text-match + click + type) — replay stays LLM-free.
		if execErr != nil && (strings.EqualFold(step.Action, "type") || strings.EqualFold(step.Action, "fill")) {
			target := strings.TrimSpace(step.Target)
			if target == "" {
				target = step.Description
			}
			revealCtx, revealCancel := context.WithTimeout(session.ChromeCtx, 45*time.Second)
			if rerr := s.revealAndTypeComposer(revealCtx, session, target, step.Value); rerr == nil {
				execErr = nil
				fmt.Printf("  🔧 [replay] composer reveal recovered the type step\n")
			} else {
				fmt.Printf("  ⚠️ [replay] composer reveal failed: %v\n", rerr)
			}
			revealCancel()
		}

		stepStatus := "passed"
		var stepErrText string
		if execErr != nil {
			// Appendix D: the frozen anchor (plus its observed fallbacks)
			// could not act — this is a TEST FAILURE. No planner, no re-plan.
			stepStatus = "failed"
			stepErrText = fmt.Sprintf("frozen step failed to execute: %v", execErr)
		} else {
			afterState := s.captureObservedState(session, "replay-post")
			delta := ComputeStateDelta(beforeState, afterState)
			navTarget := ""
			if strings.EqualFold(step.Action, "navigate") {
				navTarget = step.Value
				if navTarget == "" {
					navTarget = step.URL
				}
			}
			verdict := VerifyByState(delta, ExpectedEffect(step.ExpectedEffect), beforeState, afterState, navTarget)
			if verdict.Outcome == VerdictFail {
				stepStatus = "failed"
				stepErrText = "replay effect not achieved: " + verdict.Reason
			} else if step.PostState != nil {
				// Hard oracle: surface count. (URL and focus are soft — dynamic
				// ids and blur timing drift across replays; FC10.)
				if afterState.DialogCount() != step.PostState.DialogCount {
					stepStatus = "failed"
					stepErrText = fmt.Sprintf("post-state divergence: dialog count %d, frozen oracle expected %d", afterState.DialogCount(), step.PostState.DialogCount)
				} else if step.PostState.URL != "" && afterState.Route != step.PostState.URL {
					flag("replay_url_drift", fmt.Sprintf("route %q differs from frozen %q", afterState.Route, step.PostState.URL), stepNum)
				}
			}

			// Silent selector heal (Appendix D): the step succeeded but the
			// executor mutated the step's selector to make it work (a rotted
			// primary anchor, a fallback that won) — re-freeze the HANDLE only.
			// The PostState oracle is NEVER overwritten here. Heal clones the
			// handle so the caller's original scenario steps are not mutated
			// through the shared pointer.
			if stepStatus == "passed" && step.ResolvedHandle != nil {
				if w := strings.TrimSpace(step.Selector); durableSelector(w) && w != preSelector {
					healed := *step.ResolvedHandle
					healed.ResolvedSelector = w
					healed.CapturedAt = time.Now()
					frozen[i].ResolvedHandle = &healed
					step.ResolvedHandle = &healed
					healedAny = true
					flag("replay_selector_healed", fmt.Sprintf("step %d anchor re-frozen to %q", stepNum, truncStr(w, 60)), stepNum)
					fmt.Printf("  🔧 [replay] selector healed silently → %s\n", truncStr(w, 70))
				}
			}
		}

		step.Status = stepStatus
		step.Error = stepErrText
		executed = append(executed, step)
		stepResult := map[string]interface{}{
			"step_number": stepNum,
			"description": step.Description,
			"action":      step.Action,
			"selector":    step.Selector,
			"value":       step.Value,
			"status":      stepStatus,
		}
		if stepErrText != "" {
			stepResult["error"] = stepErrText
		}
		stepResults = append(stepResults, stepResult)
		if onStep != nil {
			onStep(&models.AgentAction{
				StepNumber:  stepNum,
				Action:      step.Action,
				Target:      step.Target,
				Description: step.Description,
				Selector:    step.Selector,
				Value:       step.Value,
				Success:     stepStatus == "passed",
				Error:       stepErrText,
			})
		}

		if stepStatus == "failed" {
			failedSteps++
			testRun.Status = "failed"
			testRun.ErrorMessage = fmt.Sprintf("replay step %d (%s) failed: %s", stepNum, truncStr(step.Description, 60), stepErrText)
			fmt.Printf("  ❌ [replay] %s\n", testRun.ErrorMessage)
			break // fail-fast: subsequent frozen steps depend on this one's state
		}
		passedSteps++
		fmt.Printf("  ✅ [replay] step %d passed\n", stepNum)
	}

	if testRun.Status == "running" {
		testRun.Status = "passed"
	}
	testRun.Results = map[string]interface{}{
		"steps":        stepResults,
		"passed_steps": passedSteps,
		"failed_steps": failedSteps,
		"total_steps":  len(executed),
		"mode":         "replay",
		"goal":         scenario.Description,
	}
	if len(testRun.Flags) > 0 {
		testRun.Results["flags"] = testRun.Flags
	}
	testRun.StepsExecuted = executed
	testRun.DurationMs = int(time.Since(startedAt).Milliseconds())
	return testRun, frozen, healedAny, nil
}
