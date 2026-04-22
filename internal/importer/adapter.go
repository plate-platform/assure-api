package importer

import "fmt"

// AdapterCapabilities describes what an adapter can do natively vs. via fallback.
// FallbackRuntimeCmd is derived by adapter.Scan() from what it finds in the repo
// (build tool, package manager scripts) — it is never hardcoded on the adapter.
type AdapterCapabilities struct {
	NativeDOMReplay          bool
	FixtureLifecycle         bool
	NetworkMockSupport       bool
	MultiContextSupport      bool
	FallbackRuntimeSupported bool
	FallbackRuntimeCmd       string // e.g. "npx playwright test", "mvn test", "pytest"
	PageObjectResolution     bool
	WaitStrategyAwareness    bool
}

// FrameworkAdapter abstracts all framework-specific behavior behind a single interface.
// Core pipeline code (workflow_builder, result_builder) must not contain any
// framework-specific logic — all of it lives here behind adapters.
type FrameworkAdapter interface {
	// Name returns the stable framework identifier used in FileIndex.Framework.
	Name() string
	// Version returns the adapter version string stamped on TestWorkflow.AdapterVersion.
	Version() string

	// Detect returns a confidence score (0.0–1.0) for whether this adapter matches
	// the given repository. Returning (0, false) means this adapter does not match.
	Detect(repoDir string) (confidence float64, detected bool)

	// Scan discovers all test files, detects the build tool, and returns a FileIndex
	// with Framework, AdapterVersion, and Language populated. AdapterCapabilities is
	// also set here — including FallbackRuntimeCmd derived from what Scan finds.
	Scan(repoDir string) (*FileIndex, AdapterCapabilities, []string)

	// NetworkRouteActions returns a map of step action names → human-readable labels
	// for network interception patterns. These become framework_runtime_pattern deps.
	NetworkRouteActions() map[string]string

	// FrameworkRuntimeActions returns a map of step action names → labels for API calls
	// that require the framework CLI to execute (multi-context, evaluate, etc.).
	FrameworkRuntimeActions() map[string]string

	// IsBrowserBuiltin returns true when the method name is a built-in framework API
	// (not a test fixture that needs external resolution).
	IsBrowserBuiltin(methodName string) bool
}

// registeredAdapters is the ordered list of adapters available for detection.
// Add new adapters here; detection runs in order and the highest-confidence match wins.
var registeredAdapters = []FrameworkAdapter{
	&PlaywrightAdapter{},
	&SeleniumAdapter{},
}

// selectAdapter returns the best matching adapter for the repository.
//
// If hint is non-empty, the named adapter is returned directly (explicit user override).
// Returns an error if the hint names an adapter that is not registered.
//
// If hint is empty, every registered adapter runs Detect(repoDir). The one with the
// highest confidence wins. Returns an error if no adapter matches — there is no silent
// default to any framework; an unrecognised repository must be explicit via FrameworkHint.
func selectAdapter(repoDir string, hint string) (FrameworkAdapter, error) {
	if hint != "" {
		for _, a := range registeredAdapters {
			if a.Name() == hint {
				return a, nil
			}
		}
		return nil, fmt.Errorf("unknown framework hint %q: supported adapters are playwright, selenium", hint)
	}

	var best FrameworkAdapter
	var bestConf float64
	for _, a := range registeredAdapters {
		conf, ok := a.Detect(repoDir)
		if ok && conf > bestConf {
			best, bestConf = a, conf
		}
	}
	if best == nil {
		return nil, fmt.Errorf(
			"no test framework detected in %s — set ImportConfig.FrameworkHint to one of: playwright, selenium",
			repoDir,
		)
	}
	return best, nil
}
