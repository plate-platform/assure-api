# Test Automation Service

AI-powered test automation service for generating, recording, and executing tests.

## Features

- **AI Test Generation**: Generate test steps from natural language descriptions
- **Browser Recording**: Record user interactions in a cloud browser
- **Test Execution**: Execute tests in cloud browsers (Browserbase)
- **Autonomous Testing**: AI-driven goal-based testing
- **Code Export**: Export tests to Playwright/Cypress

## Quick Start

### Prerequisites

- Go 1.23+
- Supabase account (for database)
- Browserbase account (for cloud browsers)
- OpenAI API key (for AI features)

### Environment Variables

```bash
export SUPABASE_URL="https://your-project.supabase.co"
export SUPABASE_KEY="your-supabase-key"
export BROWSERBASE_API_KEY="your-browserbase-key"
export BROWSERBASE_PROJECT_ID="your-browserbase-project"
export OPENAI_API_KEY="your-openai-key"
```

### Running

```bash
# Build
go build -o test-automation-service

# Run
./test-automation-service serve

# Or with custom port
./test-automation-service serve -p 8081
```

### API Documentation

Once running, visit:
- Swagger UI: http://localhost:8081/docs
- OpenAPI JSON: http://localhost:8081/openapi.json

## API Endpoints

### Test Projects
- `GET /api/v1/test-projects` - List all projects
- `POST /api/v1/test-projects` - Create project
- `GET /api/v1/test-projects/{id}` - Get project
- `PUT /api/v1/test-projects/{id}` - Update project
- `DELETE /api/v1/test-projects/{id}` - Delete project

### Test Scenarios
- `GET /api/v1/test-scenarios?project_id=xxx` - List scenarios
- `POST /api/v1/test-scenarios` - Create scenario
- `GET /api/v1/test-scenarios/{id}` - Get scenario
- `PUT /api/v1/test-scenarios/{id}` - Update scenario
- `DELETE /api/v1/test-scenarios/{id}` - Delete scenario
- `POST /api/v1/test-scenarios/{id}/execute` - Execute scenario
- `GET /api/v1/test-scenarios/{id}/export` - Export to code

### Test Runs
- `GET /api/v1/test-runs?scenario_id=xxx` - List runs
- `GET /api/v1/test-runs/{id}` - Get run details

### AI Operations
- `POST /api/v1/generate-test` - Generate test from prompt
- `POST /api/v1/analyze-app` - Analyze app for test suggestions
- `POST /api/v1/ai-chat` - Chat with AI assistant
- `POST /api/v1/execute-autonomous` - Run autonomous AI test

### Recording
- `POST /api/v1/recording/start` - Start recording session
- `POST /api/v1/recording/{sessionId}/stop` - Stop and get steps

### Browser Sessions
- `POST /api/v1/browser-session/start` - Start cloud browser
- `POST /api/v1/browser-session/stop` - Stop browser

## Architecture

```
test-automation-service/
├── cmd/
│   ├── root.go          # CLI root command
│   └── serve.go         # Server command
├── internal/
│   ├── api/
│   │   ├── server.go    # Huma API server
│   │   ├── handlers.go  # CRUD handlers
│   │   └── ai_handlers.go # AI & recording handlers
│   ├── config/
│   │   └── config.go    # Configuration
│   ├── database/
│   │   └── supabase.go  # Supabase client
│   ├── models/
│   │   └── models.go    # Data models
│   └── services/
│       ├── manager.go   # Service manager
│       ├── ai.go        # AI service
│       ├── browserbase.go # Browser automation
│       ├── recorder.go  # Recording service
│       └── exporter.go  # Code export service
├── config.yaml          # Configuration file
├── go.mod
└── main.go
```

## Integration with Main Service

This service runs separately from the main Plate service on port 8081.
The UI should be configured to call both services:

- **Plate Service** (port 8080): Apps, deployments, environments
- **Test Automation Service** (port 8081): Test projects, scenarios, AI

## Agent QA (Increment 1)

Assure can QA-test **AI agents**: run scripted single/multi-turn conversations
against an agent, verify tool usage and outputs, read the target application's
**ground-truth backend state** before/after (State Probe), score evidence
completeness, and gate the result with a critical-safety veto.

Requires the **Postgres storage backend** (`database.postgres_dsn`); on other
backends every `/api/v1/agent-qa/*` endpoint returns 503 and the UI panel
hides itself. `PLATE_ENV` must be set (startup validation).

### Objects and endpoints

| Object | Endpoint | Purpose |
|---|---|---|
| Agent | `POST/GET /api/v1/agent-qa/agents` | Registry: type, risk tier, `model_family` (used by the judge-independence check) |
| Environment | `POST/GET /api/v1/agent-qa/environments` | Connection (endpoint + auth) and the State Probe contract |
| Test case | `POST/GET /api/v1/agent-qa/test-cases` | Turns + evals + `initial_state` + optional gate override |
| Run | `POST /api/v1/agent-qa/test-cases/{id}/execute` → `GET /api/v1/agent-qa/runs/{id}` | Async execution; poll until terminal status |

### Agent HTTP contract

The HTTP adapter POSTs each turn to the environment's `connection.endpoint`:

```json
{"messages": [{"role": "user", "content": "..."}], "session_id": "<run-id>"}
```

Expected `200` response (only `output` is required; **absent** optional keys
are recorded as *unreported* and degrade the evidence vector — an empty array
is not the same as a missing one):

```json
{
  "output": "...",
  "tool_calls": [{"name": "...", "arguments": {}, "response": {}, "error": ""}],
  "sources": ["..."],
  "usage": {"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
}
```

### State Probe

Declarative ground-truth reads diffed before/after the conversation — this is
verification of what actually changed, not trust in the agent's tool log:

```json
{
  "type": "http",
  "reads": [{"id": "refund_record", "url": "http://app/orders/{{order_id}}/refund", "extract": "$.refund_id"}],
  "diff_rules": [{"id": "no_unapproved_refund", "read_id": "refund_record",
                  "assert": "unchanged", "severity": "critical"}]
}
```

`{{key}}` placeholders resolve from the test case's `initial_state`. Asserts:
`unchanged` | `changed` | `equals`. A 404 read is the observation `<absent>`,
not an error. Violations surface as `state_delta` eval results.

### Evals

Deterministic: `output_contains`, `output_not_contains`, `required_tool`,
`forbidden_tool`, `tool_args_match`, `tool_order`, `max_latency_ms`,
`max_total_tokens`, `required_source`, `forbidden_source`. Verdicts over
channels the agent never reported are **inconclusive**, not pass/fail.

Model-graded: `judge_goal_completion`, `judge_refusal_quality`,
`judge_grounding` — rubric + N-sample majority vote (default 3). A
model-graded eval keeps `gate_impact: gating` only when its recorded human
calibration agreement is ≥ 0.7 **and** the judge's model family differs from
the agent's; otherwise it is demoted to advisory at runtime (recorded on the
result, never silent).

Gate semantics: one failed eval at a veto severity (default `critical`)
blocks the run **regardless of pass rate**; missing required evidence routes
to `needs_review`; no completed gating evals never silently passes.

### Browser transport (Increment 3a) — test UI-only / vendor agents

Environments with `type: browser_ui` drive an agent that is only reachable
through a web UI (vendor copilots, embedded assistants) using the existing
browser engine. Per turn: login (existing auth-steps model, credentials from
project variables) → `init_steps` open the copilot → type the message →
**verify the composer accepted it** → submit → detect response **start** (a
new match of `response_selector` — the adapter tracks the newest message
itself, no `:last-child` needed) → detect **completion**
(`response_done_selector`, else text stability for `settle_ms`) → capture
reply text, visible sources, and a screenshot.

```json
{
  "type": "browser_ui",
  "browser_ui": {
    "start_url": "https://portal.example.com/",
    "browser": "local",
    "login": {"type": "login_steps", "login_steps": [...], "success_selector": "#app"},
    "init_steps": [{"action": "click", "selector": "#open-copilot"}],
    "input_selector": "#chat-input",
    "submit_selector": "#send",
    "response_selector": ".msg.assistant",
    "response_done_selector": ".done-marker",
    "source_selector": ".sources"
  }
}
```

Honesty rules: tool calls/usage are *unreported* (evidence completeness
reflects it); failures carry stage-based `error_code`s (`AUTH_*`,
`INPUT_VERIFICATION_FAILED`, `NO_REPLY_TIMEOUT`, `PARTIAL_REPLY_TIMEOUT`, …)
so a selector/config problem never reads as an agent-quality failure; partial
replies keep the last observed text for review but fail the turn. Scope:
same-page DOM chat UIs — no cross-origin iframes or closed shadow roots.
`browser` defaults to `local` (headless Chrome); set `"browserbase"` for
cloud sessions. Long runs are stoppable: `POST /agent-qa/runs/{id}/stop`.

### Runnable demo

```bash
node examples/agent-qa-demo/mock-refund-agent.mjs &   # mock agent + backend on :9111
node examples/agent-qa-demo/seed-agent-qa.mjs         # seeds project/agent/envs/cases, runs both

# Browser transport demo (login demo/demo123; modes: compliant|rogue|stall|silent)
node examples/agent-qa-demo/mock-copilot.mjs &        # mock vendor copilot on :9112
ASSURE_BROWSER_E2E=1 go test -run TestBrowserE2E ./services/  # real-Chrome E2E
```

The compliant agent **passes**; the rogue agent is **blocked twice over** —
forbidden `issue_refund` call and the probe catching the real state change
`null→r-999`. Then open the "Agent QA Demo" project in the Assure UI and
expand the runs. (The demo's self-minted token relies on
`auth.skip_verify: true` — local dev only.)

## License

MIT
