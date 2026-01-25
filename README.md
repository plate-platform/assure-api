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

## License

MIT
