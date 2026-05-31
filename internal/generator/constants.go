// Package generator renders an executable on-disk workspace from a project's
// native Assure test cases. It is the canonical projection of native steps
// into a framework-specific test runtime — Playwright TypeScript in MVP.
//
// The generator is invoked from the workspace HTTP handlers. It owns the
// generated workspace directory until the user explicitly detaches it.
package generator

// Centralised identity for the current generator. Used by:
//   - the finalize transaction (recorded on the workspaces row)
//   - staleness detection (drift on any of these means the workspace is stale)
//   - the GET /workspace response (so the frontend never hardcodes constants)
//   - run-time env (browser mode values)
const (
	CurrentGeneratorID = "playwright_ts_v1"
	CurrentFramework   = "playwright"
	CurrentLanguage    = "typescript"

	// Pinned versions emitted in the generated package.json. Bumping these
	// values changes the generator output and should be paired with a new
	// CurrentGeneratorID (e.g. playwright_ts_v2) so existing workspaces are
	// flagged stale.
	PlaywrightVersion = "1.50.0"
	TypeScriptVersion = "5.0.4"
)

// Browser-mode env values consumed by the runner subprocess and the generated
// playwright.config.ts (existing convention — values are "headless" / "visible",
// not "headed").
const (
	BrowserModeHeadless = "headless"
	BrowserModeVisible  = "visible"
)

// Runner env var names. Centralised so the generator and the runner agree on
// the wire contract.
const (
	EnvAssureBaseURL     = "ASSURE_BASE_URL"
	EnvAssureBrowserMode = "ASSURE_BROWSER_MODE"
)
