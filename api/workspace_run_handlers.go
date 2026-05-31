package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gin-gonic/gin"
	"github.com/plate-platform/assure-api/models"
	"github.com/plate-platform/assure-api/services"
	"github.com/plate-platform/assure-api/internal/tooling"
)

// ─── In-memory registry ───────────────────────────────────────────────────────

type activeRunRegistry struct {
	mu   sync.Mutex
	runs map[string]*services.RunHandle
}

func newActiveRunRegistry() *activeRunRegistry {
	return &activeRunRegistry{runs: make(map[string]*services.RunHandle)}
}

func (r *activeRunRegistry) add(h *services.RunHandle) {
	r.mu.Lock()
	r.runs[h.ID] = h
	r.mu.Unlock()
}

func (r *activeRunRegistry) get(id string) (*services.RunHandle, bool) {
	r.mu.Lock()
	h, ok := r.runs[id]
	r.mu.Unlock()
	return h, ok
}

func (r *activeRunRegistry) remove(id string) {
	r.mu.Lock()
	delete(r.runs, id)
	r.mu.Unlock()
}

// hasDBRunID reports whether any active workspace run has the given Supabase DB run ID.
// Used by the stale-run detector to avoid cancelling a run that just started.
func (r *activeRunRegistry) hasDBRunID(dbID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.runs {
		if h.DBRunID == dbID {
			return true
		}
	}
	return false
}

// ─── Start run ────────────────────────────────────────────────────────────────

type StartWorkspaceRunInput struct {
	ProjectID string `path:"projectId"`
	Body      struct {
		FilePath    string `json:"file_path,omitempty"`
		TestClass   string `json:"test_class,omitempty"`
		TestMethod  string `json:"test_method,omitempty"`
		BrowserMode string `json:"browser_mode,omitempty"` // "headless" (default) | "visible"
	}
}

type StartWorkspaceRunOutput struct {
	Body struct {
		RunID       string `json:"run_id"`
		BuildTool   string `json:"build_tool"`
		TargetClass string `json:"target_class,omitempty"`
	}
}

func (s *Server) StartWorkspaceRun(ctx context.Context, input *StartWorkspaceRunInput) (*StartWorkspaceRunOutput, error) {
	ws, workDir, err := s.resolveWorkspace(input.ProjectID)
	if err != nil {
		return nil, err
	}
	if ws.Status == "stale" {
		return nil, fmt.Errorf("workspace is stale — re-import the project to refresh")
	}

	// Run guard: in-progress generation must finish before running, and a
	// failed-generation row blocks runs against the generated workspace
	// (detached workspaces are user-owned and runnable regardless).
	if ws.Status == models.WorkspaceStatusGenerating {
		return nil, huma.Error409Conflict("Workspace generation is in progress.")
	}
	if ws.Status == models.WorkspaceStatusError && ws.Origin == models.WorkspaceOriginGenerated {
		return nil, huma.Error409Conflict("Workspace generation failed; regenerate before running.")
	}

	buildTool, executable := services.DetectBuildTool(workDir)
	if buildTool == "unknown" {
		return nil, huma.Error422UnprocessableEntity("could not detect build tool in workspace (no pom.xml, build.gradle, or requirements.txt found)")
	}

	// Derive target class. Playwright uses file paths as-is; Java needs FQN conversion.
	targetClass := input.Body.TestClass
	filePath := input.Body.FilePath
	if targetClass == "" && filePath != "" {
		switch buildTool {
		case "maven", "gradle":
			targetClass = services.DeriveJavaFQN(filePath)
		case "pytest", "playwright":
			targetClass = filePath
		}
	}

	mode := strings.ToLower(strings.TrimSpace(input.Body.BrowserMode))
	if mode != "visible" {
		mode = "headless"
	}
	baseEnv := []string{"ASSURE_BROWSER_MODE=" + mode}

	// Generated specs use relative URLs (page.goto('/login')); pass the
	// project's Base URL so they resolve at run time without per-test config.
	if project, _ := s.services.DB.GetTestProject(input.ProjectID); project != nil && project.BaseURL != "" {
		baseEnv = append(baseEnv, "ASSURE_BASE_URL="+project.BaseURL)
	}

	dm, _ := tooling.LoadDetectionManifest(workDir) // nil → Resolve() detects synchronously inline

	plan, resolveErr := tooling.Resolve(
		workDir, input.ProjectID, buildTool, executable,
		targetClass, input.Body.TestMethod, baseEnv, dm, s.toolingPolicy,
	)
	if resolveErr != nil {
		// Only typed validation errors become 422 — genuine internal errors stay as 500.
		var mpe *tooling.MissingPrerequisiteError
		var upe *tooling.UnsupportedPackageManagerError
		var pde *tooling.PolicyDeniedToolError
		if errors.As(resolveErr, &mpe) || errors.As(resolveErr, &upe) || errors.As(resolveErr, &pde) {
			return nil, huma.Error422UnprocessableEntity(resolveErr.Error())
		}
		return nil, resolveErr
	}

	// Ensure the assure/ output directory exists so the Playwright JSON reporter
	// can write its report file (PLAYWRIGHT_JSON_OUTPUT_NAME points inside it).
	_ = os.MkdirAll(filepath.Join(workDir, "assure"), 0755)

	// Launch run — Playwright repos use NodeRunConfig; all other repos use plan.Args.
	var handle *services.RunHandle
	if plan.NodeRunConfig != nil {
		switch plan.NodeRunConfig.RunnerMode {
		case "container":
			cr := services.NewContainerRunner()
			handle = cr.Start(
				plan.WorkDir,
				plan.NodeRunConfig.Image,
				plan.NodeRunConfig.InstallArgs,
				plan.NodeRunConfig.TestArgs,
				plan.Env,
			)
		case "host":
			nr := services.NewNodeHostRunner()
			handle = nr.Start(plan.WorkDir, plan.NodeRunConfig.InstallArgs, plan.NodeRunConfig.TestArgs, plan.Env)
		default:
			return nil, fmt.Errorf("unknown node runner mode %q", plan.NodeRunConfig.RunnerMode)
		}
	} else {
		runner := services.NewRepoCLIRunner()
		handle = runner.Start(plan.WorkDir, buildTool, plan.Args, plan.Env, plan.CompilerRetryArgs)
	}
	handle.ProjectID = input.ProjectID
	handle.TargetClass = targetClass

	// Create a "running" test run record immediately so it appears live in Recent Test Runs.
	var dbRunID string
	if s.services.DB != nil {
		startedAt := handle.StartedAt
		dbRun := &models.TestRun{
			ProjectID:     input.ProjectID,
			Status:        "running",
			ExecutionMode: "repo_mode",
			StartedAt:     &startedAt,
			Results: map[string]interface{}{
				"run_id":       handle.ID,
				"build_tool":   buildTool,
				"target_class": targetClass,
			},
		}
		if err := s.services.DB.CreateTestRun(dbRun); err != nil {
			fmt.Printf("[workspace] could not create test run record: %v\n", err)
		} else {
			dbRunID = dbRun.ID
			handle.DBRunID = dbRunID // allows stale-detector to find this run by DB UUID
		}
	}

	// Write resolution manifest + run result to disk; update the DB record on completion.
	plan.Resolution.RunID = handle.ID
	go func() {
		<-handle.Done
		if handle.CompilerRetried {
			plan.Resolution.Warnings = append(plan.Resolution.Warnings,
				"Maven compiler level could not be determined from pom.xml; initial build failed with "+
					"unsupported Java source/target. Retried with Java 8 compile override for runner compatibility.",
			)
		}
		if err := tooling.WriteResolutionManifest(workDir, handle.ID, plan.Resolution); err != nil {
			fmt.Printf("[tooling] could not write resolution manifest for run %s: %v\n", handle.ID, err)
		}

		// Persist run result so GetWorkspaceRun can serve it after the registry evicts the entry.
		handle.Mu.Lock()
		status := "failed"
		if handle.Passed {
			status = "passed"
		} else if handle.Cancelled {
			status = "cancelled"
		}
		result := &tooling.RunResult{
			RunID:       handle.ID,
			ProjectID:   handle.ProjectID,
			Status:      status,
			ExitCode:    handle.ExitCode,
			Error:       handle.Error,
			BuildTool:   handle.BuildTool,
			TargetClass: handle.TargetClass,
			DurationMs:  handle.EndedAt.Sub(handle.StartedAt).Milliseconds(),
			StartedAt:   handle.StartedAt,
			CompletedAt: handle.EndedAt,
			Output:      handle.SnapshotTail(),
		}
		handle.Mu.Unlock()

		if err := tooling.WriteRunResult(workDir, result); err != nil {
			fmt.Printf("[tooling] could not write run result for %s: %v\n", handle.ID, err)
		}

		// Parse structured test steps from the report file or output lines.
		steps := parseRunSteps(plan, workDir, result.Output)

		// Tally pass/fail counts from the parsed steps.
		passedTests, failedTests := 0, 0
		for _, step := range steps {
			if s, _ := step["status"].(string); s == "passed" || s == "healed" {
				passedTests++
			} else if s == "failed" {
				failedTests++
			}
		}

		// Update the persistent record to final status.
		if s.services.DB != nil && dbRunID != "" {
			completedAt := result.CompletedAt
			runResults := map[string]interface{}{
				"run_id":        handle.ID,
				"build_tool":    handle.BuildTool,
				"target_class":  handle.TargetClass,
				"exit_code":     handle.ExitCode,
				"passed_tests":  passedTests,
				"failed_tests":  failedTests,
			}
			if len(steps) > 0 {
				runResults["steps"] = steps
			}
			if err := s.services.DB.UpdateTestRun(dbRunID, &models.TestRun{
				Status:       status,
				ErrorMessage: result.Error,
				DurationMs:   int(result.DurationMs),
				CompletedAt:  &completedAt,
				Results:      runResults,
			}); err != nil {
				fmt.Printf("[workspace] could not update test run record %s: %v\n", dbRunID, err)
			}
		}
	}()

	s.runRegistry.add(handle)

	// Keep completed runs in the registry for 10 min so the frontend can reconnect
	// after tab navigation without losing live output.
	go func() {
		<-handle.Done
		time.Sleep(10 * time.Minute)
		s.runRegistry.remove(handle.ID)
	}()

	out := &StartWorkspaceRunOutput{}
	out.Body.RunID = handle.ID
	out.Body.BuildTool = buildTool
	out.Body.TargetClass = targetClass
	return out, nil
}

// ─── Cancel run ───────────────────────────────────────────────────────────────

type CancelWorkspaceRunInput struct {
	ProjectID string `path:"projectId"`
	RunID     string `path:"runId"`
}

type CancelWorkspaceRunOutput struct{}

func (s *Server) CancelWorkspaceRun(ctx context.Context, input *CancelWorkspaceRunInput) (*CancelWorkspaceRunOutput, error) {
	handle, ok := s.runRegistry.get(input.RunID)
	if !ok || handle.ProjectID != input.ProjectID {
		return nil, fmt.Errorf("run not found")
	}
	handle.Cancel()
	s.runRegistry.remove(input.RunID)
	return &CancelWorkspaceRunOutput{}, nil
}

// ─── Get run status (poll) ────────────────────────────────────────────────────

type GetWorkspaceRunInput struct {
	ProjectID string `path:"projectId"`
	RunID     string `path:"runId"`
}

type GetWorkspaceRunOutput struct {
	Body struct {
		RunID       string   `json:"run_id"`
		Status      string   `json:"status"` // running | passed | failed | cancelled
		BuildTool   string   `json:"build_tool"`
		TargetClass string   `json:"target_class,omitempty"`
		StartedAt   string   `json:"started_at"`
		EndedAt     string   `json:"ended_at,omitempty"`
		DurationMs  int64    `json:"duration_ms"`
		ExitCode    *int     `json:"exit_code,omitempty"`
		Error       string   `json:"error,omitempty"`
		Tail        []string `json:"tail"`
	}
}

func (s *Server) GetWorkspaceRun(ctx context.Context, input *GetWorkspaceRunInput) (*GetWorkspaceRunOutput, error) {
	handle, ok := s.runRegistry.get(input.RunID)
	if ok && handle.ProjectID != input.ProjectID {
		return nil, fmt.Errorf("run not found")
	}

	// Registry hit — serve live data.
	if ok {
		running := handle.IsRunning()

		handle.Mu.Lock()
		started := handle.StartedAt
		ended := handle.EndedAt
		passed := handle.Passed
		cancelled := handle.Cancelled
		errMsg := handle.Error
		buildTool := handle.BuildTool
		targetClass := handle.TargetClass
		exitCode := handle.ExitCode
		handle.Mu.Unlock()

		var status string
		switch {
		case running:
			status = "running"
		case cancelled:
			status = "cancelled"
		case passed:
			status = "passed"
		default:
			status = "failed"
		}

		var durationMs int64
		if running || ended.IsZero() {
			durationMs = time.Since(started).Milliseconds()
		} else {
			durationMs = ended.Sub(started).Milliseconds()
		}

		out := &GetWorkspaceRunOutput{}
		out.Body.RunID = handle.ID
		out.Body.Status = status
		out.Body.BuildTool = buildTool
		out.Body.TargetClass = targetClass
		out.Body.StartedAt = started.UTC().Format(time.RFC3339Nano)
		if !ended.IsZero() {
			out.Body.EndedAt = ended.UTC().Format(time.RFC3339Nano)
		}
		out.Body.DurationMs = durationMs
		if !running {
			ec := exitCode
			out.Body.ExitCode = &ec
		}
		out.Body.Error = errMsg
		out.Body.Tail = handle.SnapshotTail()
		return out, nil
	}

	// Registry miss — fall back to disk-persisted result (handles returns after 10-min eviction).
	_, workDir, wsErr := s.resolveWorkspace(input.ProjectID)
	if wsErr != nil {
		return nil, fmt.Errorf("run not found")
	}
	saved, loadErr := tooling.LoadRunResult(workDir, input.RunID)
	if loadErr != nil || saved == nil || saved.ProjectID != input.ProjectID {
		return nil, fmt.Errorf("run not found")
	}

	out := &GetWorkspaceRunOutput{}
	out.Body.RunID = saved.RunID
	out.Body.Status = saved.Status
	out.Body.BuildTool = saved.BuildTool
	out.Body.TargetClass = saved.TargetClass
	out.Body.StartedAt = saved.StartedAt.UTC().Format(time.RFC3339Nano)
	out.Body.EndedAt = saved.CompletedAt.UTC().Format(time.RFC3339Nano)
	out.Body.DurationMs = saved.DurationMs
	ec := saved.ExitCode
	out.Body.ExitCode = &ec
	out.Body.Error = saved.Error
	out.Body.Tail = saved.Output
	return out, nil
}

// ─── SSE stream ───────────────────────────────────────────────────────────────

// StreamWorkspaceRun is a raw Gin handler (not Huma) because Huma cannot
// stream SSE. Auth is handled by the caller via ?token= query param promotion
// in the auth middleware before this handler runs.
func (s *Server) StreamWorkspaceRun(c *gin.Context) {
	projectID := c.Param("projectId")
	runID := c.Param("runId")

	handle, ok := s.runRegistry.get(runID)
	// Ownership: runId must belong to the projectId in the URL.
	// Return 404 (not 403) so callers cannot probe for run IDs from other projects.
	if !ok || handle.ProjectID != projectID {
		c.Status(http.StatusNotFound)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // disable nginx buffering
	c.Header("Access-Control-Allow-Origin", "*")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.Status(http.StatusInternalServerError)
		return
	}

	// Send an initial connected event
	connData, _ := json.Marshal(map[string]string{"status": "connected", "run_id": runID})
	fmt.Fprintf(c.Writer, "event: connected\ndata: %s\n\n", connData)
	flusher.Flush()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case line, open := <-handle.Lines:
			if !open {
				// Channel closed — process ended, send done event
				s.sendDoneEvent(c.Writer, flusher, handle)
				// Do NOT remove from registry here — the cleanup goroutine handles that.
				return
			}
			// The bundled step reporter prints per-action markers to stdout. Turn
			// them into structured step_complete events the UI renders live
			// (liveRunSteps), and keep them out of the raw terminal stream.
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "##ASSURE_STEP##"); ok {
				fmt.Fprintf(c.Writer, "event: step_complete\ndata: {\"step\": %s}\n\n", rest)
				flusher.Flush()
				continue
			}
			lineData, _ := json.Marshal(line)
			fmt.Fprintf(c.Writer, "data: %s\n\n", lineData)
			flusher.Flush()

		case <-handle.Done:
			s.sendDoneEvent(c.Writer, flusher, handle)
			return

		case <-keepalive.C:
			fmt.Fprintf(c.Writer, ": keepalive\n\n")
			flusher.Flush()

		case <-c.Request.Context().Done():
			// Browser disconnected early — do NOT cancel the run or remove from registry.
			// The cleanup goroutine removes the entry when the process finishes.
			return
		}
	}
}

func (s *Server) sendDoneEvent(w http.ResponseWriter, flusher http.Flusher, handle *services.RunHandle) {
	handle.Mu.Lock()
	donePayload := map[string]interface{}{
		"passed":     handle.Passed,
		"cancelled":  handle.Cancelled,
		"build_tool": handle.BuildTool,
		"duration_ms": time.Since(handle.StartedAt).Milliseconds(),
	}
	if handle.Error != "" {
		donePayload["error"] = handle.Error
	}
	handle.Mu.Unlock()

	data, _ := json.Marshal(donePayload)
	fmt.Fprintf(w, "event: done\ndata: %s\n\n", data)
	flusher.Flush()
}

// ─── helpers ─────────────────────────────────────────────────────────────────

// parseRunSteps extracts structured test step results from a completed workspace run.
// For Playwright it reads the JSON reporter output; for Maven/Gradle it reads Surefire XML;
// for all others it falls back to parsing raw output lines.
func parseRunSteps(plan *tooling.RunPlan, workDir string, outputLines []string) []map[string]interface{} {
	buildTool := plan.BuildTool

	// Playwright: prefer the per-action step report (generated workspaces bundle
	// the assure step reporter), then the spec-level JSON report, then raw text.
	if buildTool == "playwright" || (plan.NodeRunConfig != nil) {
		reportPath := ""
		stepsReportPath := ""
		if plan.NodeRunConfig != nil {
			reportPath = plan.NodeRunConfig.ReportPath
			stepsReportPath = plan.NodeRunConfig.StepsReportPath
		}
		if stepsReportPath != "" {
			if steps, err := tooling.ParsePlaywrightStepsReport(stepsReportPath); err == nil && len(steps) > 0 {
				return steps
			}
		}
		if reportPath != "" {
			if steps, err := tooling.ParsePlaywrightReport(reportPath); err == nil && len(steps) > 0 {
				return steps
			}
		}
		// Fallback: parse raw terminal output lines.
		return tooling.ParsePlaywrightTextOutput(outputLines)
	}

	// Maven: read Surefire XML reports.
	if buildTool == "maven" {
		if steps, err := tooling.ParseMavenSurefireReports(workDir); err == nil && len(steps) > 0 {
			return steps
		}
	}

	// Gradle: read JUnit XML reports from build/test-results/.
	if buildTool == "gradle" {
		if steps, err := tooling.ParseGradleTestResults(workDir); err == nil && len(steps) > 0 {
			return steps
		}
	}

	return nil
}

// isTestFile returns the base class/module name if the file looks like a test,
// or empty string for non-test files. Used by the frontend guard, not the backend.
// Kept here as documentation of the naming conventions the frontend enforces.
func isTestFilePath(relPath string) string {
	name := filepath.Base(relPath)
	// Java: *Test.java, *Tests.java, *IT.java, *Spec.java
	for _, suffix := range []string{"Test.java", "Tests.java", "IT.java", "Spec.java"} {
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, ".java")
		}
	}
	// Python: test_*.py, *_test.py
	if strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test.py") {
		return strings.TrimSuffix(name, ".py")
	}
	return ""
}
