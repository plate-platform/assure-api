package services

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ─── ContainerRunner ─────────────────────────────────────────────────────────

// ContainerRunner executes a Playwright run inside a Docker container, mounting
// the workspace at /repo. Returns *RunHandle so callers stream output and poll
// status identically to RepoCLIRunner.
type ContainerRunner struct{}

// NewContainerRunner creates a ContainerRunner.
func NewContainerRunner() *ContainerRunner { return &ContainerRunner{} }

// Start writes a minimal run script into .assure/run_playwright.sh, then launches
// docker run with the script path and test args as positional parameters.
//
// installArgs: e.g. ["npm", "ci", "--prefer-offline"]
// testArgs:    e.g. ["npm", "exec", "--", "playwright", "test", "file.spec.ts"]
// envExtra:    KEY=VALUE pairs forwarded into the container via --env flags
// image must be pre-pulled on the host — no pull is attempted.
//
// Design: user-supplied values (file path, --grep pattern) are in testArgs[1:] and
// are passed as Docker positional args into "$@" in the script — never interpolated
// into a shell string, so there is no quoting/injection risk.
func (r *ContainerRunner) Start(workDir, image string, installArgs, testArgs, envExtra []string) *RunHandle {
	ctx, cancel := context.WithCancel(context.Background())
	handle := &RunHandle{
		ID:        generateRunID(),
		Lines:     make(chan string, 512),
		Done:      make(chan struct{}),
		cancel:    cancel,
		BuildTool: "playwright",
		StartedAt: time.Now(),
	}

	go func() {
		defer close(handle.Lines)
		defer close(handle.Done)

		// Write run script into workspace .assure/ directory.
		// installLine: e.g. "npm ci --prefer-offline" — all static tokens, no user input.
		// testArgs[0]: executor name ("npm") — also static.
		// The script execs testArgs[0] with "$@" expanded to testArgs[1:] by Docker.
		scriptDir := filepath.Join(workDir, ".assure")
		if err := os.MkdirAll(scriptDir, 0755); err != nil {
			handle.Mu.Lock()
			handle.Error = fmt.Sprintf("failed to create .assure dir: %v", err)
			handle.Mu.Unlock()
			return
		}
		scriptPath := filepath.Join(scriptDir, "run_playwright.sh")
		installLine := strings.Join(installArgs, " ")
		scriptContent := "#!/bin/sh\nset -e\n" + installLine + "\nexec " + testArgs[0] + " \"$@\"\n"
		if err := os.WriteFile(scriptPath, []byte(scriptContent), 0755); err != nil {
			handle.Mu.Lock()
			handle.Error = fmt.Sprintf("failed to write run script: %v", err)
			handle.Mu.Unlock()
			return
		}

		// Build docker run command. testArgs[1:] are passed as positional args after the
		// script path — Docker hands them to sh as "$@" without further shell interpretation.
		dockerArgs := []string{"run", "--rm",
			"-v", workDir + ":/repo",
			"-w", "/repo",
		}
		for _, kv := range envExtra {
			dockerArgs = append(dockerArgs, "--env", kv)
		}
		dockerArgs = append(dockerArgs, image, "sh", "/repo/.assure/run_playwright.sh")
		dockerArgs = append(dockerArgs, testArgs[1:]...)

		cmdArgs := append([]string{"docker"}, dockerArgs...)
		r.runCmd(ctx, handle, cmdArgs)
	}()

	return handle
}

// runCmd executes a command, streams stdout+stderr into handle.Lines, and sets
// handle terminal state on exit. Identical pattern to RepoCLIRunner.runOnce.
func (r *ContainerRunner) runCmd(ctx context.Context, handle *RunHandle, cmdArgs []string) {
	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir = handle.ID // unused but harmless; workDir already encoded in docker args
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		handle.Mu.Lock()
		handle.Error = fmt.Sprintf("failed to start container: %v", err)
		handle.Mu.Unlock()
		pw.Close()
		return
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 256*1024), 256*1024)
		for scanner.Scan() {
			line := stripANSI(scanner.Text())
			handle.appendTail(line)
			select {
			case handle.Lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()

	err := cmd.Wait()
	pw.Close()
	wg.Wait()

	handle.Mu.Lock()
	handle.EndedAt = time.Now()
	if cmd.ProcessState != nil {
		handle.ExitCode = cmd.ProcessState.ExitCode()
	}
	if !handle.Cancelled {
		handle.Passed = err == nil
	}
	handle.Mu.Unlock()
}

// ─── NodeHostRunner ───────────────────────────────────────────────────────────

// NodeHostRunner executes a Playwright run on the host by running two sequential
// subprocess commands: an install step (npm ci) followed by the test step
// (npm exec -- playwright test ...). Both stream into the same RunHandle so the
// SSE client sees continuous output from start to finish.
//
// No shell is involved — args are passed directly to exec.CommandContext.
type NodeHostRunner struct{}

// NewNodeHostRunner creates a NodeHostRunner.
func NewNodeHostRunner() *NodeHostRunner { return &NodeHostRunner{} }

// Start runs installArgs to completion, then — if exit code 0 — runs testArgs.
// envExtra: KEY=VALUE pairs appended to the child environment.
func (r *NodeHostRunner) Start(workDir string, installArgs, testArgs, envExtra []string) *RunHandle {
	ctx, cancel := context.WithCancel(context.Background())
	handle := &RunHandle{
		ID:        generateRunID(),
		Lines:     make(chan string, 512),
		Done:      make(chan struct{}),
		cancel:    cancel,
		BuildTool: "playwright",
		StartedAt: time.Now(),
	}

	go func() {
		defer close(handle.Lines)
		defer close(handle.Done)

		// Step 1: install dependencies.
		if !r.runStep(ctx, handle, workDir, installArgs, envExtra) {
			return // process failed to start; error already recorded
		}

		handle.Mu.Lock()
		installExitCode := handle.ExitCode
		cancelled := handle.Cancelled
		handle.Mu.Unlock()

		if cancelled || installExitCode != 0 {
			return // install failed or cancelled; don't proceed to test
		}

		// Reset exit-code between steps so the test result is the final state.
		handle.Mu.Lock()
		handle.ExitCode = 0
		handle.Passed = false
		handle.Mu.Unlock()

		// Step 2: run tests.
		r.runStep(ctx, handle, workDir, testArgs, envExtra)
	}()

	return handle
}

// runStep executes one command, streaming output into handle.Lines.
// Returns false only if cmd.Start() fails (process could not launch).
func (r *NodeHostRunner) runStep(ctx context.Context, handle *RunHandle, workDir string, args, envExtra []string) bool {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(envExtra) > 0 {
		cmd.Env = append(os.Environ(), envExtra...)
	}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		handle.Mu.Lock()
		handle.Error = fmt.Sprintf("failed to start process: %v", err)
		handle.Mu.Unlock()
		pw.Close()
		return false
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 256*1024), 256*1024)
		for scanner.Scan() {
			line := stripANSI(scanner.Text())
			handle.appendTail(line)
			select {
			case handle.Lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()

	err := cmd.Wait()
	pw.Close()
	wg.Wait()

	handle.Mu.Lock()
	handle.EndedAt = time.Now()
	if cmd.ProcessState != nil {
		handle.ExitCode = cmd.ProcessState.ExitCode()
	}
	if !handle.Cancelled {
		handle.Passed = err == nil
	}
	handle.Mu.Unlock()
	return true
}
