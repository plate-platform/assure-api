package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// cdpURLContextKey is the context key used to pass the CDP WebSocket endpoint
// URL through the step execution context so PlaywrightNodeAdapter can connect
// to the same browser session that chromedp is already using.
type cdpURLContextKey struct{}

// PlaywrightNodeAdapter implements FrameworkRuntimeAdapter by running
// framework_runtime_required steps via a Node.js subprocess that connects
// to the existing CDP session via chromium.connectOverCDP().
//
// Prerequisites: Node.js and @playwright/test must be installed and on PATH
// in the Assure server environment.
type PlaywrightNodeAdapter struct {
	nodeCmd string // path to node binary; defaults to "node"
}

// NewPlaywrightNodeAdapter creates a PlaywrightNodeAdapter. The CDP endpoint
// URL is read per-execution from the context (injected by the execution
// functions via cdpURLContextKey{}).
func NewPlaywrightNodeAdapter() *PlaywrightNodeAdapter {
	return &PlaywrightNodeAdapter{nodeCmd: "node"}
}

func (a *PlaywrightNodeAdapter) Supports(framework, capability string) bool {
	// repo_runtime_required steps (e.g. checkNumberOfTodosInLocalStorage) require
	// the full Playwright CLI with a cloned repo — this adapter can't run them.
	// They are skipped gracefully by the framework_runtime_required case in executeStep.
	// These capabilities require either the full Playwright CLI with a cloned repo
	// or a runtime context this adapter can't reconstruct. Skip them gracefully.
	switch capability {
	case "repo_runtime_required", "complex_assertion", "context_dependent":
		return false
	}
	return framework == "playwright"
}

func (a *PlaywrightNodeAdapter) Execute(ctx context.Context, step models.TestStep) error {
	rawSrc, _ := step.Metadata["raw_source"].(string)
	if rawSrc == "" {
		return fmt.Errorf("playwright_adapter: no raw_source in step metadata (capability=%s)", step.Metadata["capability"])
	}

	// Read the CDP URL injected by the execution function via context.
	cdpURL, _ := ctx.Value(cdpURLContextKey{}).(string)
	if cdpURL == "" {
		return fmt.Errorf("playwright_adapter: no CDP endpoint URL in context — cannot connect to browser session")
	}

	script, err := buildPlaywrightScript(cdpURL, rawSrc)
	if err != nil {
		return fmt.Errorf("playwright_adapter: failed to build script: %w", err)
	}

	cmd := exec.CommandContext(ctx, a.nodeCmd, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("playwright_adapter: step failed\nSource: %s\nOutput: %s", rawSrc, strings.TrimSpace(string(out)))
	}
	return nil
}

// buildPlaywrightScript wraps rawSrc in a minimal Playwright harness that:
//  1. Connects to the existing browser via CDP (no new browser launch)
//  2. Gets the first page from the first context
//  3. Executes rawSrc as an async block receiving (page, context, browser)
//  4. Disconnects (does NOT close the browser — chromedp still owns it)
//  5. Exits 0 on success, 1 on error
func buildPlaywrightScript(cdpURL, rawSrc string) (string, error) {
	cdpURLJSON, err := json.Marshal(cdpURL)
	if err != nil {
		return "", err
	}
	rawSrcJSON, err := json.Marshal(rawSrc)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`
const { chromium } = require('@playwright/test');
(async () => {
  const browser = await chromium.connectOverCDP(%s);
  const ctx = browser.contexts()[0];
  const page = ctx ? ctx.pages()[0] : null;
  if (!page) {
    console.error('playwright_adapter: no active page in CDP session');
    process.exit(1);
  }
  const rawSrc = %s;
  try {
    // Execute rawSrc as an async block with page, context, browser in scope.
    const fn = new Function('page', 'context', 'browser',
      '"use strict";\nreturn (async () => {\n' + rawSrc + '\n})()');
    await fn(page, ctx, browser);
  } catch (e) {
    console.error(e.message || String(e));
    process.exit(1);
  } finally {
    // Disconnect only — chromedp still owns and manages the browser process.
    await browser.close();
  }
})();
`, string(cdpURLJSON), string(rawSrcJSON)), nil
}
