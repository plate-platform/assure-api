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
	ProjectID   string      // set by the API handler after Start returns
	TargetClass string      // set by the API handler after Start returns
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

	// Tail retains the most recent output lines for polling clients that
	// are not attached to the SSE stream. Populated alongside Lines.
	TailMu sync.Mutex
	Tail   []string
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
func (r *RepoCLIRunner) Start(workDir, buildTool string, args []string) *RunHandle {
	ctx, cancel := context.WithCancel(context.Background())
	handle := &RunHandle{
		ID:        generateRunID(),
		Lines:     make(chan string, 512),
		Done:      make(chan struct{}),
		cancel:    cancel,
		BuildTool: buildTool,
		StartedAt: time.Now(),
	}

	go func() {
		defer close(handle.Lines)
		defer close(handle.Done)

		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = workDir
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

		// Merge stdout and stderr into a single pipe
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw

		if err := cmd.Start(); err != nil {
			handle.Mu.Lock()
			handle.Error = fmt.Sprintf("failed to start process: %v", err)
			handle.Mu.Unlock()
			pw.Close()
			return
		}

		// Read process output in a goroutine so cmd.Wait() can proceed
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			scanner := bufio.NewScanner(pr)
			scanner.Buffer(make([]byte, 256*1024), 256*1024) // 256 KB — Maven traces can be long
			for scanner.Scan() {
				line := stripANSI(scanner.Text())
				// Tail first so pollers see output even if SSE isn't attached
				// and the Lines channel eventually blocks.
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
		defer handle.Mu.Unlock()
		handle.EndedAt = time.Now()
		if cmd.ProcessState != nil {
			handle.ExitCode = cmd.ProcessState.ExitCode()
		}
		if handle.Cancelled {
			return // already marked
		}
		if err != nil {
			// Non-zero exit = test failure, not a runner error
			handle.Passed = false
		} else {
			handle.Passed = true
		}
	}()

	return handle
}

// DetectBuildTool inspects workDir and returns (toolName, executable).
// Wrapper scripts (mvnw / gradlew) are preferred over system-installed binaries.
func DetectBuildTool(workDir string) (tool, executable string) {
	if fileExistsAbs(filepath.Join(workDir, "mvnw")) {
		return "maven", "./mvnw"
	}
	if fileExistsAbs(filepath.Join(workDir, "pom.xml")) {
		return "maven", "mvn"
	}
	if fileExistsAbs(filepath.Join(workDir, "gradlew")) {
		return "gradle", "./gradlew"
	}
	if fileExistsAbs(filepath.Join(workDir, "build.gradle")) ||
		fileExistsAbs(filepath.Join(workDir, "build.gradle.kts")) {
		return "gradle", "gradle"
	}
	if fileExistsAbs(filepath.Join(workDir, "requirements.txt")) ||
		fileExistsAbs(filepath.Join(workDir, "setup.py")) ||
		fileExistsAbs(filepath.Join(workDir, "pyproject.toml")) {
		return "pytest", "pytest"
	}
	return "unknown", ""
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
