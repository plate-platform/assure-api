package agents

// ─── Playwright MCP ────────────────────────────────────────────
//
// Captures live DOM/ARIA state from an active chromedp browser session.
// This is a DATA SOURCE for the Healer Agent — it does NOT take any
// action on the browser.  The caller is responsible for providing the
// chromedp context.
//
// In Phase 1 the MCP integration is implemented as a lightweight DOM
// snapshot helper that works inside the existing chromedp session.
// Full Playwright MCP server integration (via stdio/SSE) can be wired
// in Phase 2 by replacing captureARIATree with an MCP tool call.

// MCPSnapshot holds the live browser state captured for a failing step.
type MCPSnapshot struct {
	PageURL           string   `json:"page_url"`
	PageTitle         string   `json:"page_title"`
	DOMSnapshot       string   `json:"dom_snapshot"`       // outer HTML, max MaxDOMBytes
	ARIATree          string   `json:"aria_tree"`          // simplified role/label list
	CandidateLocators []string `json:"candidate_locators"` // gathered via querySelectorAll heuristics
}

// MCPCaptureFunc is the function signature callers must supply when
// they have an active browser session. The bridge will call this
// function before invoking the Healer Agent.
//
// Implementations live in browserbase.go so they can import chromedp
// without creating a circular dependency with the agents package.
type MCPCaptureFunc func(pageURL, originalSelector string, maxDOMBytes int) (*MCPSnapshot, error)
