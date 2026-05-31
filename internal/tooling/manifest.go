package tooling

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// DetectionManifest records what a workspace repo requires at a tool level.
// Written async at import time. Contains repo facts only — no host-resolved paths.
type DetectionManifest struct {
	ProjectID         string                  `json:"project_id"`
	DetectedAt        time.Time               `json:"detected_at"`
	Framework         string                  `json:"framework"`                    // "selenium" | "playwright" | "unknown"
	RunnerFamily      string                  `json:"runner_family,omitempty"`      // "node" | "java" | "python" | "unknown"
	PackageManager    string                  `json:"package_manager,omitempty"`    // "npm" | "yarn" | "pnpm" | "unknown"
	PlaywrightVersion string                  `json:"playwright_version,omitempty"` // raw version string from package.json
	Lockfiles         *LockfilePresence       `json:"lockfiles,omitempty"`
	BuildTool         BuildToolRequirement    `json:"build_tool"`
	RuntimeTool       *RuntimeToolRequirement `json:"runtime_tool,omitempty"`
	Warnings          []string                `json:"warnings,omitempty"`
}

// LockfilePresence records which package manager lockfiles exist in the repo root.
type LockfilePresence struct {
	PackageLock bool `json:"package_lock"` // package-lock.json present
	YarnLock    bool `json:"yarn_lock"`    // yarn.lock present
	PnpmLock    bool `json:"pnpm_lock"`    // pnpm-lock.yaml present
}

// BuildToolRequirement describes the build system the project uses.
type BuildToolRequirement struct {
	Name    string `json:"name"`    // "maven" | "gradle" | "pytest"
	Wrapper bool   `json:"wrapper"` // true if mvnw/gradlew present in repo root
}

// RuntimeToolRequirement describes what browser driver the project needs.
// Name is "chromedriver" in MVP; geckodriver is future work.
type RuntimeToolRequirement struct {
	Name     string `json:"name"`
	Needed   bool   `json:"needed"`
	Strategy string `json:"strategy"` // "selenium_manager" | "expect_on_path" | "assure_managed" | "unknown"
}

// ResolutionManifest records what was actually used for a specific run.
type ResolutionManifest struct {
	RunID                     string        `json:"run_id"`
	ProjectID                 string        `json:"project_id"`
	ResolvedAt                time.Time     `json:"resolved_at"`
	Framework                 string        `json:"framework,omitempty"`
	RunnerFamily              string        `json:"runner_family,omitempty"`
	RunnerMode                string        `json:"runner_mode,omitempty"`                  // "host" | "container"
	PackageManager            string        `json:"package_manager,omitempty"`
	DetectedPlaywrightVersion string        `json:"detected_playwright_version,omitempty"`
	SelectedRunnerImage       string        `json:"selected_runner_image,omitempty"`
	BuildTool                 ResolvedTool  `json:"build_tool"`
	RuntimeTool               *ResolvedTool `json:"runtime_tool,omitempty"`
	EnvKeys                   []string      `json:"env_keys"` // env var names only, no values
	Warnings                  []string      `json:"warnings,omitempty"`
}

// ResolvedTool records the concrete binary that was used for a run.
type ResolvedTool struct {
	Name     string `json:"name"`
	Path     string `json:"path"`               // absolute path; empty if source = "selenium_manager"
	Source   string `json:"source"`             // "wrapper" | "system_path" | "cache" | "selenium_manager" | "container"
	Strategy string `json:"strategy,omitempty"` // for runtime tools: matches DetectionManifest.RuntimeTool.Strategy
}

// RunPlan is the ephemeral result of Resolve(), consumed by the API handler.
type RunPlan struct {
	WorkDir           string
	BuildTool         string
	Args              []string
	Env               []string
	Resolution        *ResolutionManifest
	CompilerRetryArgs []string       // Maven only; non-nil for unknown compiler level; not JSON-persisted
	NodeRunConfig     *NodeRunConfig // Playwright only; non-nil when framework=playwright; not JSON-persisted
}

// NodeRunConfig tells the handler how to execute a Playwright run.
// All arg lists are passed directly to exec — no shell strings — to avoid
// quoting/injection risks from file paths or test titles with spaces.
type NodeRunConfig struct {
	RunnerMode  string   // "host" | "container"
	Image       string   // container image name (container mode only)
	NpmPath     string   // absolute npm binary path (host mode only)
	InstallArgs []string // e.g. ["/usr/local/bin/npm", "ci", "--prefer-offline"]
	TestArgs    []string // e.g. ["/usr/local/bin/npm", "exec", "--", "playwright", "test", "file.spec.ts"]
	ReportPath  string   // absolute path for Playwright JSON report output (empty = not enabled)
	// StepsReportPath is where the bundled assure step reporter writes per-action
	// results (empty = the workspace has no step reporter, e.g. imported repos).
	StepsReportPath string
}

const detectionManifestRelPath = "assure/detection_manifest.json"
const resolutionManifestRelDir = "assure/runs"

func WriteDetectionManifest(workDir string, dm *DetectionManifest) error {
	path := filepath.Join(workDir, detectionManifestRelPath)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(dm, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func LoadDetectionManifest(workDir string) (*DetectionManifest, error) {
	path := filepath.Join(workDir, detectionManifestRelPath)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var dm DetectionManifest
	if err := json.Unmarshal(data, &dm); err != nil {
		return nil, err
	}
	return &dm, nil
}

func WriteResolutionManifest(workDir, runID string, rm *ResolutionManifest) error {
	dir := filepath.Join(workDir, resolutionManifestRelDir, runID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	path := filepath.Join(dir, "resolution_manifest.json")
	data, err := json.MarshalIndent(rm, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

// RunResult holds the final outcome of a workspace CLI run persisted to disk.
// This lets GetWorkspaceRun serve completed-run data even after the in-memory
// registry entry has been evicted.
type RunResult struct {
	RunID       string    `json:"run_id"`
	ProjectID   string    `json:"project_id"`
	Status      string    `json:"status"` // passed | failed | cancelled
	ExitCode    int       `json:"exit_code"`
	Error       string    `json:"error,omitempty"`
	BuildTool   string    `json:"build_tool"`
	TargetClass string    `json:"target_class,omitempty"`
	DurationMs  int64     `json:"duration_ms"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Output      []string  `json:"output"`
}

func WriteRunResult(workDir string, result *RunResult) error {
	dir := filepath.Join(workDir, resolutionManifestRelDir, result.RunID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "run_result.json"), data, 0644)
}

func LoadRunResult(workDir, runID string) (*RunResult, error) {
	path := filepath.Join(workDir, resolutionManifestRelDir, runID, "run_result.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var result RunResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
