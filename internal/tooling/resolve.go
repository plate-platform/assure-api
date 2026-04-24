package tooling

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/plate-platform/assure-api/internal/services"
)

// Resolve determines the final executable, args, and env for a workspace run.
// It owns arg construction (via services.BuildArgs) and env assembly.
// If dm is nil (detection not yet complete), Detect() is run synchronously as a fallback.
//
// Contract: executable must be either an absolute path from services.DetectBuildTool
// (via exec.LookPath) or an empty string. A bare command name will silently break
// AllowSystemPath and os.Stat checks; DetectBuildTool must not be changed to return bare names.
func Resolve(
	workDir, projectID, buildTool, executable, targetClass, testMethod string,
	baseEnv []string, dm *DetectionManifest, policy ToolingPolicy,
) (*RunPlan, error) {
	// Step 0: manifest fallback — synchronous detect if manifest is absent
	if dm == nil {
		detected, err := Detect(workDir, projectID, "")
		if err != nil {
			detected = &DetectionManifest{ProjectID: projectID}
		} else {
			go func() { WriteDetectionManifest(workDir, detected) }() //nolint:errcheck
		}
		dm = detected
	}

	resolution := &ResolutionManifest{
		ProjectID:  projectID,
		ResolvedAt: time.Now(),
	}

	// Build tool resolution
	finalExec, btSource, err := resolveBuildTool(buildTool, executable, dm, policy)
	if err != nil {
		return nil, err
	}
	resolution.BuildTool = ResolvedTool{
		Name:   buildTool,
		Path:   finalExec,
		Source: btSource,
	}

	args := services.BuildArgs(finalExec, buildTool, targetClass, testMethod)

	// Maven compiler compatibility: detect source/target level and inject Java 8 override
	// when the pom declares an unsupported level, or arm the runner for a one-shot retry
	// when the level is unknown (property ref, BOM, parent POM).
	var compilerRetryArgs []string
	if buildTool == "maven" {
		overrideFlags := []string{"-Dmaven.compiler.source=8", "-Dmaven.compiler.target=8"}
		level, found := ParseMavenCompilerLevel(filepath.Join(workDir, "pom.xml"))
		if found && level < 8 {
			args = insertAfterGoal(args, overrideFlags)
			resolution.Warnings = append(resolution.Warnings,
				fmt.Sprintf("pom.xml declares Java %d compiler level (unsupported by host JDK 17+); overriding to Java 8.", level),
			)
		} else if !found {
			compilerRetryArgs = insertAfterGoal(args, overrideFlags)
		}
	}

	// Runtime tool resolution
	if dm.RuntimeTool != nil && dm.RuntimeTool.Needed {
		rt, warnings, rtErr := resolveRuntimeTool(dm.RuntimeTool, policy)
		if rtErr != nil {
			return nil, rtErr
		}
		resolution.RuntimeTool = rt
		resolution.Warnings = append(resolution.Warnings, warnings...)
	}

	env := BuildEnv(baseEnv, resolution)

	return &RunPlan{
		WorkDir:           workDir,
		BuildTool:         buildTool,
		Args:              args,
		Env:               env,
		Resolution:        resolution,
		CompilerRetryArgs: compilerRetryArgs,
	}, nil
}

// insertAfterGoal inserts flags after the goal element (index 1) in a Maven args slice.
// [mvn, "test", "-B", ...] → [mvn, "test", flags..., "-B", ...]
// This places -D properties before any class/method filters, which is the safe Maven convention.
func insertAfterGoal(args, flags []string) []string {
	if len(args) < 2 {
		return append(append([]string{}, args...), flags...)
	}
	result := make([]string, 0, len(args)+len(flags))
	result = append(result, args[0], args[1])
	result = append(result, flags...)
	result = append(result, args[2:]...)
	return result
}

func resolveBuildTool(buildTool, executable string, dm *DetectionManifest, policy ToolingPolicy) (finalExec, source string, err error) {
	// Wrapper takes precedence — no policy check needed (wrapper is repo-owned)
	if dm.BuildTool.Wrapper {
		switch buildTool {
		case "maven":
			return "./mvnw", "wrapper", nil
		case "gradle":
			return "./gradlew", "wrapper", nil
		}
	}

	if executable != "" {
		if !policy.AllowSystemPath(buildTool, executable) {
			return "", "", fmt.Errorf("system PATH tools are not permitted by the active tooling policy")
		}
		return executable, "system_path", nil
	}

	// No wrapper and no system binary found — return tool-specific actionable error
	switch buildTool {
	case "maven":
		return "", "", fmt.Errorf(
			"Maven is required but not found. " +
				"Import a project with an mvnw wrapper, or install Maven on the runner host and ensure it is on PATH")
	case "gradle":
		return "", "", fmt.Errorf(
			"Gradle is required but not found. " +
				"Import a project with a gradlew wrapper, or install Gradle on the runner host and ensure it is on PATH")
	case "pytest":
		return "", "", fmt.Errorf(
			"pytest is required but not found. " +
				"Install pytest on the runner host and ensure it is on PATH")
	case "playwright":
		return "", "", fmt.Errorf(
			"npx is required but not found. " +
				"Install Node.js on the runner host and ensure it is on PATH")
	default:
		return "", "", fmt.Errorf("build tool %q is required but the binary was not found on PATH", buildTool)
	}
}

func resolveRuntimeTool(rt *RuntimeToolRequirement, policy ToolingPolicy) (resolved *ResolvedTool, warnings []string, err error) {
	switch rt.Strategy {
	case "selenium_manager":
		warnings = append(warnings, chromePreflight()...)
		return &ResolvedTool{
			Name:     rt.Name,
			Path:     "",
			Source:   "selenium_manager",
			Strategy: "selenium_manager",
		}, warnings, nil

	case "expect_on_path":
		path, src, policyErr := resolveDriverPath(rt.Name, policy)
		if policyErr != nil {
			return nil, nil, policyErr
		}
		if path == "" {
			return nil, nil, fmt.Errorf(
				"this project requires chromedriver (Selenium < 4.6). " +
					"Set CHROMEDRIVER_PATH to an existing binary, install chromedriver on PATH, " +
					"or upgrade to Selenium 4.6+ to use Selenium Manager",
			)
		}
		return &ResolvedTool{Name: rt.Name, Path: path, Source: src, Strategy: "expect_on_path"}, nil, nil

	case "unknown":
		path, src, policyErr := resolveDriverPath(rt.Name, policy)
		if policyErr != nil {
			return nil, nil, policyErr
		}
		if path != "" {
			warnings = append(warnings, "Selenium version could not be determined; using system chromedriver")
			return &ResolvedTool{Name: rt.Name, Path: path, Source: src, Strategy: "unknown"}, warnings, nil
		}
		warnings = append(warnings,
			"Selenium version unknown and chromedriver not found; "+
				"Selenium Manager may handle driver resolution if the project supports it")
		return &ResolvedTool{Name: rt.Name, Path: "", Source: "selenium_manager", Strategy: "unknown"}, warnings, nil

	case "assure_managed":
		if !policy.AllowProvision(rt.Name, "") {
			return nil, nil, fmt.Errorf("provisioning is not permitted by the active tooling policy")
		}
		// Provision returns ErrProvisionNotSupported in MVP — surface it as an actionable error
		_, provErr := Provision(rt.Name, "", "", "")
		return nil, nil, fmt.Errorf("%w", provErr)

	default:
		return nil, nil, nil
	}
}

// resolveDriverPath checks CHROMEDRIVER_PATH env first, then exec.LookPath.
// Returns empty string (no error) if not found anywhere.
// Returns a non-nil error only for policy violations.
func resolveDriverPath(name string, policy ToolingPolicy) (path, source string, err error) {
	// 1. Explicit CHROMEDRIVER_PATH env var
	if cdPath := os.Getenv("CHROMEDRIVER_PATH"); cdPath != "" {
		if _, statErr := os.Stat(cdPath); statErr == nil {
			if !policy.AllowSystemPath(name, cdPath) {
				return "", "", fmt.Errorf("system PATH tools are not permitted by the active tooling policy")
			}
			return cdPath, "system_path", nil
		}
		// CHROMEDRIVER_PATH set but file missing — fall through to LookPath
	}

	// 2. exec.LookPath
	if found, lookErr := exec.LookPath(name); lookErr == nil {
		if !policy.AllowSystemPath(name, found) {
			return "", "", fmt.Errorf("system PATH tools are not permitted by the active tooling policy")
		}
		return found, "system_path", nil
	}

	return "", "", nil
}

// chromePreflight warns if no Chrome browser binary is found on PATH.
func chromePreflight() []string {
	for _, binary := range []string{"google-chrome", "chromium-browser", "chromium"} {
		if _, err := exec.LookPath(binary); err == nil {
			return nil
		}
	}
	return []string{
		"Chrome browser was not found on PATH; Selenium Manager can download the driver but not the browser. " +
			"Ensure Chrome is installed on the runner host.",
	}
}
