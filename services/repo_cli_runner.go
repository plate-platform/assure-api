package services

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RepoCLIRunner executes tests in a cloned workspace by delegating to the
// project's own build tool (Maven, Gradle, or pytest). It is framework-agnostic
// and works for any JVM or Python test suite.
type RepoCLIRunner struct{}

// NewRepoCLIRunner creates a RepoCLIRunner.
func NewRepoCLIRunner() *RepoCLIRunner { return &RepoCLIRunner{} }

// RunHandle holds the state for a single in-flight test run.
type RunHandle struct {
	ID          string
	ProjectID   string // set by the API handler after Start returns
	TargetClass string // set by the API handler after Start returns
	DBRunID     string // Supabase UUID of the test_run record; set after CreateTestRun
	Lines       chan string // stdout+stderr lines, ANSI-stripped
	Done        chan struct{}
	cancel      context.CancelFunc
	Mu          sync.Mutex // exported so the API handler can read terminal state safely
	Passed      bool
	Cancelled   bool
	Error       string
	BuildTool   string
	StartedAt   time.Time
	EndedAt     time.Time
	ExitCode    int

	// CompilerRetried is set to true when a Maven compiler-compat retry was performed.
	// Read by the handler after <-handle.Done to append the retry warning to the resolution manifest.
	CompilerRetried bool

	// retryArgs holds the augmented Maven args for a one-shot compiler-compat retry.
	// Set nil immediately before the retry so no second attempt can occur.
	retryArgs []string
	// compilerCompatErrorSeen is set inline as lines stream in; checked after process exits.
	compilerCompatErrorSeen bool

	// Tail retains the most recent output lines for polling clients that
	// are not attached to the SSE stream. Populated alongside Lines.
	TailMu sync.Mutex
	Tail   []string
}

// mavenCompilerCompatErrors are the exact strings emitted by javac when the declared
// source/target level is no longer supported by the host JDK (JDK 17+ dropped < 8).
var mavenCompilerCompatErrors = []string{
	"Source option 6 is no longer supported",
	"Source option 7 is no longer supported",
	"Target option 6 is no longer supported",
	"Target option 7 is no longer supported",
}

// MaxTailLines caps the per-run tail buffer.
const MaxTailLines = 200

// appendTail records a line in the ring buffer (drops the oldest when full).
func (h *RunHandle) appendTail(line string) {
	h.TailMu.Lock()
	defer h.TailMu.Unlock()
	if len(h.Tail) >= MaxTailLines {
		h.Tail = append(h.Tail[1:], line)
		return
	}
	h.Tail = append(h.Tail, line)
}

// SnapshotTail returns a copy of the current tail buffer.
func (h *RunHandle) SnapshotTail() []string {
	h.TailMu.Lock()
	defer h.TailMu.Unlock()
	out := make([]string, len(h.Tail))
	copy(out, h.Tail)
	return out
}

// IsRunning reports whether the process is still executing.
func (h *RunHandle) IsRunning() bool {
	select {
	case <-h.Done:
		return false
	default:
		return true
	}
}

// Cancel marks the run as cancelled and kills the process group.
func (h *RunHandle) Cancel() {
	h.Mu.Lock()
	h.Cancelled = true
	h.Mu.Unlock()
	if h.cancel != nil {
		h.cancel()
	}
}

// Start launches the CLI command in a goroutine and returns a RunHandle immediately.
// workDir must be the project root (where pom.xml / build.gradle / requirements.txt lives).
// buildTool is one of "maven", "gradle", "pytest" (from DetectBuildTool).
// args are the CLI arguments (already built by the caller based on target class/method).
// retryArgs, when non-nil, enables a one-shot Maven compiler-compat retry: if the first run
// fails with a recognized unsupported-source/target error, the run is restarted with retryArgs.
func (r *RepoCLIRunner) Start(workDir, buildTool string, args, envExtra, retryArgs []string) *RunHandle {
	ctx, cancel := context.WithCancel(context.Background())
	handle := &RunHandle{
		ID:        generateRunID(),
		Lines:     make(chan string, 512),
		Done:      make(chan struct{}),
		cancel:    cancel,
		BuildTool: buildTool,
		StartedAt: time.Now(),
		retryArgs: retryArgs,
	}

	go func() {
		// runOnce launches a subprocess and streams its output into handle.Lines.
		// Sets handle.EndedAt, handle.ExitCode, handle.Passed on exit.
		// Returns false if exec.Cmd.Start() fails (process could not launch at all).
		runOnce := func(cmdArgs []string) bool {
			cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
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
					// Tail first so pollers see output even if SSE isn't attached.
					handle.appendTail(line)
					// Detect compiler-compat error inline as lines stream in.
					if !handle.compilerCompatErrorSeen {
						for _, pattern := range mavenCompilerCompatErrors {
							if strings.Contains(line, pattern) {
								handle.compilerCompatErrorSeen = true
								break
							}
						}
					}
					select {
					case handle.Lines <- line:
					case <-ctx.Done():
						return
					}
				}
			}()

			err := cmd.Wait()
			pw.Close()
			wg.Wait() // scanner goroutine done; compilerCompatErrorSeen is safe to read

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

		// First run.
		if !runOnce(args) {
			close(handle.Lines)
			close(handle.Done)
			return
		}

		// Compiler-compat retry — Maven only, at most once.
		// Fires only when retryArgs were armed and the exact error strings appeared in output.
		if len(handle.retryArgs) > 0 {
			handle.Mu.Lock()
			shouldRetry := handle.ExitCode != 0 && !handle.Cancelled
			handle.Mu.Unlock()

			if shouldRetry && handle.compilerCompatErrorSeen {
				savedRetry := handle.retryArgs
				handle.retryArgs = nil              // prevent any second retry
				handle.compilerCompatErrorSeen = false

				select {
				case handle.Lines <- "[assure] Build failed with unsupported Java source/target. Retrying with Java 8 override...":
				case <-ctx.Done():
				}

				handle.Mu.Lock()
				handle.Passed = false
				handle.Error = ""
				handle.ExitCode = 0
				handle.Mu.Unlock()

				handle.CompilerRetried = true
				runOnce(savedRetry)
			}
		}

		close(handle.Lines)
		close(handle.Done)
	}()

	return handle
}

// DetectBuildTool inspects workDir and returns (toolName, executable).
// Wrapper scripts (mvnw / gradlew) are preferred over system-installed binaries.
// System binaries (mvn, gradle, pytest) are resolved to absolute paths via PATH
// at detection time so the subprocess launch never depends on the child's PATH.
func DetectBuildTool(workDir string) (tool, executable string) {
	if fileExistsAbs(filepath.Join(workDir, "mvnw")) {
		return "maven", "./mvnw"
	}
	if fileExistsAbs(filepath.Join(workDir, "pom.xml")) {
		return "maven", resolveBin("mvn")
	}
	if fileExistsAbs(filepath.Join(workDir, "gradlew")) {
		return "gradle", "./gradlew"
	}
	if fileExistsAbs(filepath.Join(workDir, "build.gradle")) ||
		fileExistsAbs(filepath.Join(workDir, "build.gradle.kts")) {
		return "gradle", resolveBin("gradle")
	}
	if fileExistsAbs(filepath.Join(workDir, "requirements.txt")) ||
		fileExistsAbs(filepath.Join(workDir, "setup.py")) ||
		fileExistsAbs(filepath.Join(workDir, "pyproject.toml")) {
		return "pytest", resolveBin("pytest")
	}
	if fileExistsAbs(filepath.Join(workDir, "playwright.config.ts")) ||
		fileExistsAbs(filepath.Join(workDir, "playwright.config.js")) {
		return "playwright", resolveBin("npx")
	}
	return "unknown", ""
}

// resolveBin resolves a command name to its absolute path via exec.LookPath.
// Falls back to the bare name if not found (caller checks for empty executable).
func resolveBin(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	return ""
}

// BuildArgs constructs the CLI arguments for running tests.
// targetClass: fully-qualified Java class (e.g. "com.example.LoginPageTest")
//   or a pytest file path (e.g. "src/test/test_login.py").
// targetMethod: optional — if set, restricts to a single test method.
func BuildArgs(executable, buildTool, targetClass, targetMethod string) []string {
	switch buildTool {
	case "maven":
		if targetClass == "" {
			return []string{executable, "test", "-B"} // -B = batch/non-interactive
		}
		testArg := targetClass
		if targetMethod != "" {
			testArg += "#" + targetMethod
		}
		return []string{executable, "test", "-B", "-Dtest=" + testArg}

	case "gradle":
		if targetClass == "" {
			return []string{executable, "test"}
		}
		testArg := targetClass
		if targetMethod != "" {
			testArg += "." + targetMethod
		}
		return []string{executable, "test", "--tests", testArg}

	case "pytest":
		if targetClass == "" {
			return []string{executable}
		}
		target := targetClass // file path for pytest
		if targetMethod != "" {
			target += "::" + targetMethod
		}
		return []string{executable, target, "-v"}

	case "playwright":
		if targetClass == "" {
			return []string{executable, "playwright", "test"}
		}
		if targetMethod != "" {
			return []string{executable, "playwright", "test", targetClass, "--grep", targetMethod}
		}
		return []string{executable, "playwright", "test", targetClass}
	}
	return []string{executable}
}

// DeriveJavaFQN converts a workspace-relative file path to a fully-qualified
// Java class name by stripping the source root prefix and converting separators.
// e.g. "src/test/java/com/example/tests/LoginPageTest.java" → "com.example.tests.LoginPageTest"
func DeriveJavaFQN(relFilePath string) string {
	rel := filepath.ToSlash(relFilePath)
	rel = strings.TrimSuffix(rel, ".java")

	// Strip known Maven / Gradle source roots
	for _, root := range []string{
		"src/test/java/",
		"src/main/java/",
		"src/it/java/",
		"test/java/",
		"tests/java/",
	} {
		if idx := strings.Index(rel, root); idx != -1 {
			rel = rel[idx+len(root):]
			break
		}
	}
	return strings.ReplaceAll(rel, "/", ".")
}

// ─── helpers ──────────────────────────────────────────────────────────────────

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func stripANSI(s string) string { return ansiEscapeRe.ReplaceAllString(s, "") }

func fileExistsAbs(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

var runIDCounter uint64
var runIDMu sync.Mutex

func generateRunID() string {
	runIDMu.Lock()
	runIDCounter++
	id := runIDCounter
	runIDMu.Unlock()
	return fmt.Sprintf("wrun-%d-%d", time.Now().UnixMilli(), id)
}
