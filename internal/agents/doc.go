// Package agents — DEPRECATED, Plan 03 Phase 2f.
//
// The 10 files in this package (generator, planner, healer, confidence,
// bridge, mcp, schema, provenance, telemetry, client) implement the AI
// autonomous-testing loop on top of services.AIService. They are commercial
// surface and moved in spirit to the enterprise overlay:
//
//	plate-platform-enterprise/apis/assure-enterprise/internal/
//	  drivers/{openai,anthropic,gemini}  — fresh AIProvider impls
//	  healers/ai_selector_healer.go      — replaces agents/healer.go
//
// New code MUST resolve AI providers through drivers.Registry; do not extend
// these files. Kept for one release so the legacy services.BrowserbaseService
// execution path keeps working (it imports agents.MCPCaptureFunc /
// ProjectAgentCfg). Final removal lands with Plan 03 Phase 2b's deferred
// local-browser extraction.
package agents
