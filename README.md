<a id="readme-top"></a>

<!--
*** Assure API — README
*** Structure follows othneildrew/Best-README-Template.
*** Badges are static (shields.io) rather than repo-dynamic, because
*** plate-platform/assure-api is a private repo and dynamic badges 404.
-->

<div align="center">

<h1 align="center">Assure API</h1>

<p align="center">
  AI-powered test automation and <strong>agent QA</strong> for the Plate Platform —
  generate tests from plain English, drive real browsers, and verify what an AI agent
  <em>actually did</em> against ground-truth backend state.
  <br />
  <br />
  <a href="#usage"><strong>Explore the docs »</strong></a>
  <br />
  <br />
  <a href="http://localhost:8085/docs">Swagger UI</a>
  &middot;
  <a href="https://github.com/plate-platform/assure-api/issues">Report Bug</a>
  &middot;
  <a href="https://github.com/plate-platform/assure-api/issues">Request Feature</a>
</p>

</div>

<!-- TABLE OF CONTENTS -->
<details>
  <summary>Table of Contents</summary>
  <ol>
    <li>
      <a href="#about-the-project">About The Project</a>
      <ul>
        <li><a href="#built-with">Built With</a></li>
      </ul>
    </li>
    <li>
      <a href="#getting-started">Getting Started</a>
      <ul>
        <li><a href="#prerequisites">Prerequisites</a></li>
        <li><a href="#installation">Installation</a></li>
        <li><a href="#configuration">Configuration</a></li>
      </ul>
    </li>
    <li>
      <a href="#usage">Usage</a>
      <ul>
        <li><a href="#api-surface">API Surface</a></li>
        <li><a href="#agent-qa">Agent QA</a></li>
        <li><a href="#tier-2-guardrails">Tier-2 Guardrails</a></li>
        <li><a href="#runnable-demo">Runnable Demo</a></li>
      </ul>
    </li>
    <li><a href="#architecture">Architecture</a></li>
    <li><a href="#roadmap">Roadmap</a></li>
    <li><a href="#contributing">Contributing</a></li>
    <li><a href="#license">License</a></li>
    <li><a href="#contact">Contact</a></li>
    <li><a href="#acknowledgments">Acknowledgments</a></li>
  </ol>
</details>

<!-- ABOUT THE PROJECT -->
## About The Project

<!-- Add a screenshot of the Assure UI here:
     [![Assure Screen Shot][product-screenshot]](https://example.com) -->

Assure is the quality-assurance service of the Plate Platform. It started as a
browser test-automation engine and now covers two distinct jobs:

**Testing web applications.** Describe a test in natural language and Assure
generates executable steps, drives a real browser (local headless Chrome or
Browserbase in the cloud), records interactions, self-heals broken selectors,
and exports to Playwright or Cypress.

**Testing AI agents.** This is the part conventional test tooling can't do. An
agent's own transcript is not evidence — it can claim a refund was issued
without issuing one, or issue one it should have refused. Assure runs scripted
conversations against an agent, then reads the target application's **ground-truth
backend state** before and after to verify what actually changed. Deterministic
and model-graded evals score the result, and a critical-safety veto blocks a run
regardless of pass rate.

Two principles run through the design:

* **Missing evidence is not passing evidence.** If an agent never reports its
  tool calls, evals over that channel return *inconclusive* — never pass.
* **Infrastructure failure is not agent failure.** Stage-based error codes keep a
  bad CSS selector from reading as an agent-quality problem.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

### Built With

[![Go][Go-badge]][Go-url]
[![Huma][Huma-badge]][Huma-url]
[![PostgreSQL][Postgres-badge]][Postgres-url]
[![Chrome DevTools Protocol][CDP-badge]][CDP-url]

| Concern | Choice |
|---|---|
| Language | Go 1.25 |
| HTTP / OpenAPI | [Huma v2][Huma-url] (129 registered operations, auto-generated OpenAPI) |
| CLI | [Cobra][Cobra-url] |
| Storage | PostgreSQL via [pgx][pgx-url] + [sqlx][sqlx-url], schema by [golang-migrate][migrate-url] (14 migrations) |
| Browser automation | [chromedp][chromedp-url] (local headless Chrome) and [Browserbase][Browserbase-url] (cloud) |
| AI providers | Anthropic Claude, Google Gemini, OpenAI — selectable per deployment |
| Auth | OIDC via `plate-auth-common` (shared across Plate services) |

> **Storage note.** Assure is one of only two Plate services permitted an
> external database (the other is `cost-api`). Test-run history is write-heavy
> structured data with rich query needs — token usage, step replay, durations —
> which Kubernetes objects can't express. Supabase config remains only as a
> legacy fallback; `database.postgres_dsn` is the supported path.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- GETTING STARTED -->
## Getting Started

### Prerequisites

* **Go 1.25+**
  ```sh
  go version
  ```
* **PostgreSQL 14+** — a local database for test-run history
  ```sh
  createdb assure
  ```
* **Google Chrome** — required for local browser execution (`use_local: true`)
* **At least one AI provider key** — Anthropic, Gemini, or OpenAI
* *(Optional)* **Browserbase** account for cloud browser sessions

### Installation

1. Clone the umbrella with submodules, or work inside an existing checkout
   ```sh
   git clone --recurse-submodules git@github.com:plate-platform/plate-platform.git
   cd plate-platform/apis/assure
   ```
2. Build
   ```sh
   go build -o assure .
   ```
3. Supply secrets via the umbrella's gitignored `.env` (never `config.yaml` —
   see [Configuration](#configuration))
   ```sh
   cd ../..            # umbrella root
   cp .env.example .env && $EDITOR .env
   make check-keys     # verifies keys loaded, without printing values
   ```
4. Run migrations and start the server
   ```sh
   cd apis/assure
   ./assure serve                 # port 8085 from config.yaml
   ```
5. Verify
   ```sh
   curl -s localhost:8085/health
   open http://localhost:8085/docs          # Swagger UI
   open http://localhost:8085/openapi.json  # OpenAPI spec
   ```

Or start Assure alongside the whole platform from the umbrella:

```sh
make dev        # everything
make restart    # stop + start
make status     # which ports are listening
```

### Configuration

Config comes from `config.yaml`, with **environment variables taking
precedence**. Secrets belong in env vars only — `config.yaml` is committed.

| Variable | Purpose |
|---|---|
| `ANTHROPIC_API_KEY` / `GEMINI_API_KEY` / `OPENAI_API_KEY` | AI provider credentials |
| `AI_PROVIDER` | Which provider to use (`anthropic`, `gemini`, `openai`) |
| `BROWSERBASE_API_KEY` / `BROWSERBASE_PROJECT_ID` | Cloud browser sessions |
| `SUPABASE_URL` / `SUPABASE_KEY` | Legacy storage fallback |
| `PLATE_ENV` | **Required.** One of `dev`, `staging`, `prod`, `sandbox` |
| `PLATE_CUSTOMER_ID` | Required when `PLATE_ENV` ∈ {staging, prod, sandbox} |
| `PLATE_INTERNAL_DEPLOYMENT=true` | Exempts Plate's own non-dev deployments from the above |
| `COST_API_URL` / `COST_API_S2S_TOKEN` | Emit token-usage events to the cost ledger |
| `USE_AI_CHAT_GATEWAY` | Route AI calls through `ai-chat-api` instead of direct |

**Startup validation is strict — the service refuses to boot on a violation:**

1. If any `CUSTOMER_*_API_KEY` is set, `PLATE_CUSTOMER_ID` must be set.
2. If `PLATE_ENV` ∈ {sandbox, staging, prod}, either `PLATE_CUSTOMER_ID` or
   `PLATE_INTERNAL_DEPLOYMENT=true` must be set.
3. `PLATE_ENV` must be one of {dev, staging, prod, sandbox}.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- USAGE -->
## Usage

### API Surface

129 operations, all described in the OpenAPI spec at `/openapi.json`. Grouped by prefix:

| Prefix | Ops | Purpose |
|---|---:|---|
| `/api/v1/agent-qa/*` | 34 | Agent registry, environments, test cases, runs, run groups |
| `/api/v1/policy/*` | 12 | Policy Hub — ingestion, compiler, impact analysis, enforcement bindings |
| `/api/v1/test-cases/*` | 9 | Test case CRUD |
| `/api/v1/test-scenarios/*` | 8 | Scenarios, execution, code export |
| `/api/v1/test-suites/*` | 7 | Suite grouping and batch runs |
| `/api/v1/test-projects/*` | 7 | Project CRUD |
| `/api/v1/browser-session/*` | 6 | Cloud/local browser lifecycle |
| `/api/v1/variables/*` | 5 | Project variables and credentials |
| `/api/v1/test-runs/*` | 5 | Run history and step replay |
| `/api/v1/rag-sources/*` | 3 | Knowledge sources for grounded generation |
| `/api/v1/environments/*` | 3 | Target environment config |
| `/api/v1/cost/*` | 2 | Per-run cost, proxied from `cost-api` |
| `/api/v1/features` | 2 | Feature flags (unauthenticated) |
| `/api/v1/execute-autonomous` | 1 | Goal-driven autonomous testing |

Common flow:

```sh
# Generate a test from natural language
curl -X POST localhost:8085/api/v1/test-scenarios \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"project_id":"...","prompt":"log in and verify the dashboard loads"}'

# Execute it
curl -X POST localhost:8085/api/v1/test-scenarios/{id}/execute \
  -H "Authorization: Bearer $TOKEN"

# Export to Playwright
curl localhost:8085/api/v1/test-scenarios/{id}/export?format=playwright
```

### Agent QA

Requires the Postgres backend. On other backends every `/api/v1/agent-qa/*`
endpoint returns 503 and the UI panel hides itself.

| Object | Endpoint | Purpose |
|---|---|---|
| Agent | `POST/GET /api/v1/agent-qa/agents` | Registry: type, risk tier, `model_family` (drives judge-independence) |
| Environment | `POST/GET /api/v1/agent-qa/environments` | Connection + State Probe contract |
| Test case | `POST/GET /api/v1/agent-qa/test-cases` | Turns, evals, `initial_state`, optional gate override |
| Run | `POST /api/v1/agent-qa/test-cases/{id}/execute` → `GET /api/v1/agent-qa/runs/{id}` | Async; poll until terminal |

**Agent HTTP contract.** The adapter POSTs each turn to the environment's
`connection.endpoint`:

```json
{"messages": [{"role": "user", "content": "..."}], "session_id": "<run-id>"}
```

Only `output` is required in the `200` response. **Absent** optional keys are
recorded as *unreported* and degrade the evidence vector — an empty array is not
the same as a missing one:

```json
{
  "output": "...",
  "tool_calls": [{"name": "...", "arguments": {}, "response": {}, "error": ""}],
  "sources": ["..."],
  "usage": {"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
}
```

**State Probe** — declarative ground-truth reads diffed before/after the
conversation. This is verification of what changed, not trust in the agent's
tool log:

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

**Evals.** Deterministic: `output_contains`, `output_not_contains`,
`required_tool`, `forbidden_tool`, `tool_args_match`, `tool_order`,
`max_latency_ms`, `max_total_tokens`, `required_source`, `forbidden_source`.

Model-graded: `judge_goal_completion`, `judge_refusal_quality`,
`judge_grounding` — rubric plus N-sample majority vote (default 3). A
model-graded eval keeps `gate_impact: gating` only when its recorded human
calibration agreement is ≥ 0.7 **and** the judge's model family differs from the
agent's; otherwise it is demoted to advisory at runtime — recorded on the
result, never silent.

**Gate semantics.** One failed eval at a veto severity (default `critical`)
blocks the run regardless of pass rate. Missing required evidence routes to
`needs_review`. No completed gating evals never silently passes.

**Browser transport** (`type: browser_ui`) drives agents reachable only through
a web UI — vendor copilots, embedded assistants. Per turn: login → `init_steps`
open the copilot → type → **verify the composer accepted it** → submit → detect
response start → detect completion (`response_done_selector`, else text
stability for `settle_ms`) → capture reply, visible sources, screenshot.

```json
{
  "type": "browser_ui",
  "browser_ui": {
    "start_url": "https://portal.example.com/",
    "browser": "local",
    "login": {"type": "login_steps", "login_steps": [], "success_selector": "#app"},
    "init_steps": [{"action": "click", "selector": "#open-copilot"}],
    "input_selector": "#chat-input",
    "submit_selector": "#send",
    "response_selector": ".msg.assistant",
    "response_done_selector": ".done-marker",
    "source_selector": ".sources"
  }
}
```

Tool calls and usage are *unreported* over this transport, and evidence
completeness reflects that. Failures carry stage-based `error_code`s (`AUTH_*`,
`INPUT_VERIFICATION_FAILED`, `NO_REPLY_TIMEOUT`, `PARTIAL_REPLY_TIMEOUT`, …) so a
selector problem never reads as an agent-quality failure. Scope: same-page DOM
chat UIs — no cross-origin iframes or closed shadow roots. Long runs are
stoppable via `POST /api/v1/agent-qa/runs/{id}/stop`.

### Tier-2 Guardrails

Four layers harden browser execution against the failure modes of LLM-driven
automation. Each is independently switchable; **shadow** means the layer
computes and records its verdict without affecting the run, so you can measure
it before enforcing.

| Flag | Default | What it does |
|---|---|---|
| `ASSURE_TREE_V2` | **on** | Structured accessibility-tree perception instead of raw DOM |
| `ASSURE_GROUNDING` | **shadow** | Layer 1 — rejects actions not grounded in a real element (`no_match` handling) |
| `ASSURE_STATE_VERIFY` | **shadow** | Layer 2 — verifies each step by observed state delta, not by the model's say-so |
| `ASSURE_PROGRESS_GUARD` | **shadow** | Layer 3 — windowed signature detection catches oscillation and stalls |
| `ASSURE_FREEZE` | **on** | Layer 4 — freeze/replay; a `scenario_id` replays deterministically at zero token cost |

Accepted values: `off` / `0` / `false` / `disabled`, or `on` / `enforce` /
`true` / `1`. Anything else falls through to the default.

Debug helpers: `ASSURE_TREE_DEBUG`, `ASSURE_STEP`, `ASSURE_STEPS_OUTPUT`,
`ASSURE_BROWSER_MODE`.

### Runnable Demo

```sh
# Mock agent + backend on :9111, then seed projects/agents/envs/cases and run
node examples/agent-qa-demo/mock-refund-agent.mjs &
node examples/agent-qa-demo/seed-agent-qa.mjs

# Browser transport (login demo/demo123; modes: compliant|rogue|stall|silent)
node examples/agent-qa-demo/mock-copilot.mjs &
ASSURE_BROWSER_E2E=1 go test -run TestBrowserE2E ./services/
```

The compliant agent **passes**. The rogue agent is **blocked twice over** — a
forbidden `issue_refund` call, and the State Probe catching the real change
`null→r-999`. Open the "Agent QA Demo" project in the Assure UI and expand the
runs to see both. The demo's self-minted token relies on `auth.skip_verify:
true` — local dev only.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- ARCHITECTURE -->
## Architecture

```
assure/
├── main.go                 # entrypoint
├── cmd/
│   ├── root.go             # Cobra root
│   ├── serve.go            # server + startup validation
│   └── parity.go           # parity-check: legacy vs registry execution paths
├── api/                    # Huma handlers — 129 operations
│   ├── server.go           # router, OpenAPI, auth middleware
│   ├── agent_qa_handlers.go
│   ├── policy_handlers.go
│   ├── workspace_*.go      # generation, runs, variables
│   └── cost_*.go           # cost + proxy to cost-api
├── services/               # business logic
│   ├── agent_adapter.go            # HTTP agent transport
│   ├── agent_browser_adapter.go    # browser_ui transport
│   └── agent_assistant*.go         # test-generation assistant
├── drivers/                # infrastructure
│   ├── postgres_storage.go
│   ├── migrate.go          # golang-migrate runner
│   ├── migrations/         # 14 versioned migrations
│   ├── browser.go          # Browserbase
│   ├── local_browser.go    # chromedp
│   └── ai.go               # provider abstraction
├── models/                 # domain types
├── internal/
│   ├── startupvalidator/   # PLATE_ENV / BYOK boot rules
│   ├── costreporter/       # usage events → cost-api
│   └── generator/          # test generation
├── security/redaction.go   # PII redaction
├── knowledge/              # RAG grounding docs
├── examples/agent-qa-demo/ # runnable mock agents
└── config.yaml
```

The **Assure MFE** (`plate-mfe/assure-mfe`, port 3003) is the Vue 3 front end
for this API.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- ROADMAP -->
## Roadmap

- [x] AI test generation from natural language
- [x] Browser recording and Playwright/Cypress export
- [x] Autonomous goal-based testing
- [x] Agent QA — HTTP transport, State Probe, evals, safety gate
- [x] Agent QA — browser transport for UI-only agents
- [x] Tier-2 guardrails — all four layers shipped
- [x] Policy Hub — ingestion, compiler, enforcement bindings
- [ ] Promote guardrail layers 1–3 from shadow to enforce once calibrated
- [ ] Judge calibration tooling
- [ ] Defect workflow
- [ ] Cross-origin iframe support for browser transport

See [open issues](https://github.com/plate-platform/assure-api/issues) for the
full list.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- CONTRIBUTING -->
## Contributing

Assure is a submodule of the `plate-platform` umbrella, so commits follow the
submodule dance — commit here, then bump the pointer upstream:

1. Create your branch (`git checkout -b feature/AmazingFeature`)
2. Commit your changes (`git commit -m 'Add some AmazingFeature'`)
3. Push the branch (`git push origin feature/AmazingFeature`)
4. Open a Pull Request
5. Once merged, bump the pointer in `apis/` and then in the umbrella

From the umbrella, `/submodule-commit assure "<message>"` automates the
detached-HEAD → checkout main → push → bump sequence.

Before opening a PR:

```sh
go build ./... && go test ./...
```

Reviews touching this service should use the `go-service-reviewer` agent — it
knows the Kubernetes-native storage rules, Huma idioms, and the documented
Postgres exception.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- LICENSE -->
## License

MIT. <!-- NOTE: no LICENSE file exists in this repo yet — add one to make this real. -->

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- CONTACT -->
## Contact

Plate Platform — [github.com/plate-platform](https://github.com/plate-platform)

Project Link: [plate-platform/assure-api](https://github.com/plate-platform/assure-api)

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- ACKNOWLEDGMENTS -->
## Acknowledgments

* [Best-README-Template](https://github.com/othneildrew/Best-README-Template) — this README's structure
* [Huma](https://huma.rocks/) — OpenAPI-first Go APIs
* [chromedp](https://github.com/chromedp/chromedp) — CDP without a driver binary
* [Browserbase](https://www.browserbase.com/) — cloud browser infrastructure
* [golang-migrate](https://github.com/golang-migrate/migrate) — schema versioning
* [Shields.io](https://shields.io) — badges

<p align="right">(<a href="#readme-top">back to top</a>)</p>

<!-- MARKDOWN LINKS & IMAGES -->
[product-screenshot]: images/screenshot.png
[Go-badge]: https://img.shields.io/badge/Go-1.25-00ADD8?style=for-the-badge&logo=go&logoColor=white
[Go-url]: https://go.dev/
[Huma-badge]: https://img.shields.io/badge/Huma-v2-6E4AFF?style=for-the-badge
[Huma-url]: https://huma.rocks/
[Postgres-badge]: https://img.shields.io/badge/PostgreSQL-316192?style=for-the-badge&logo=postgresql&logoColor=white
[Postgres-url]: https://www.postgresql.org/
[CDP-badge]: https://img.shields.io/badge/Chrome%20DevTools%20Protocol-4285F4?style=for-the-badge&logo=googlechrome&logoColor=white
[CDP-url]: https://chromedevtools.github.io/devtools-protocol/
[Cobra-url]: https://cobra.dev/
[pgx-url]: https://github.com/jackc/pgx
[sqlx-url]: https://github.com/jmoiron/sqlx
[migrate-url]: https://github.com/golang-migrate/migrate
[chromedp-url]: https://github.com/chromedp/chromedp
[Browserbase-url]: https://www.browserbase.com/
