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
	ProjectID  string                  `json:"project_id"`
	DetectedAt time.Time               `json:"detected_at"`
	Framework  string                  `json:"framework"` // "selenium" | "playwright" | "unknown"
	BuildTool  BuildToolRequirement    `json:"build_tool"`
	RuntimeTool *RuntimeToolRequirement `json:"runtime_tool,omitempty"`
	Warnings   []string                `json:"warnings,omitempty"`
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
	RunID       string        `json:"run_id"`
	ProjectID   string        `json:"project_id"`
	ResolvedAt  time.Time     `json:"resolved_at"`
	BuildTool   ResolvedTool  `json:"build_tool"`
	RuntimeTool *ResolvedTool `json:"runtime_tool,omitempty"`
	EnvKeys     []string      `json:"env_keys"` // env var names only, no values
	Warnings    []string      `json:"warnings,omitempty"`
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
	CompilerRetryArgs []string // non-nil for Maven with unknown compiler level; not JSON-persisted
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
