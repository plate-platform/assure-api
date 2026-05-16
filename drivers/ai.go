package drivers

import (
	"context"

	"github.com/plate-platform/assure-api/models"
)

// AIProvider is the unified surface for LLM-backed features (test generation,
// vision analysis, selector healing). Enterprise registers one impl per
// vendor (OpenAI / Anthropic / Gemini); OSS ships none by default.
//
// Methods return ErrUnsupported when the underlying model can't satisfy the
// call (e.g. text-only model receiving AnalyzeScreenshot) so callers can fall
// back gracefully.
type AIProvider interface {
	Name() string
	Capabilities() AICapabilities

	// GenerateTestSteps produces a sequence of TestSteps from a natural-language
	// prompt. Screenshot may be nil for vision-less generation.
	GenerateTestSteps(ctx context.Context, req GenerateRequest) ([]models.TestStep, *models.TokenUsage, error)

	// AnalyzeScreenshot returns a structured analysis of a screenshot under the
	// given prompt (e.g. "is this the login page?").
	AnalyzeScreenshot(ctx context.Context, img []byte, prompt string) (*Analysis, error)

	// SuggestSelector proposes a replacement selector when one has broken.
	// Used by the self-healing failure handler.
	SuggestSelector(ctx context.Context, req HealRequest) (string, float64, error)

	// Chat is a generic single-turn assistant call. message is the user
	// utterance; context is optional grounding text. Plan 03 Carry-over 2.
	Chat(ctx context.Context, message, context string) (string, error)

	// GenerateTestTitle produces a short human-readable title for a list of
	// steps. Used by the "Generate test" flow to label the result before save.
	GenerateTestTitle(ctx context.Context, steps []models.TestStep) (string, error)

	// AnalyzeApp inspects a page (URL + screenshot + sanitized HTML) and
	// returns a list of suggested test-case descriptions the user could
	// generate from. Returns ErrUnsupported when the provider cannot reason
	// about a page (e.g. text-only model with no HTML provided).
	AnalyzeApp(ctx context.Context, url string, screenshot []byte, htmlContent string) ([]string, error)

	// ─── Autonomous-execution methods — Plan 03 tail ─────────────────
	//
	// These power the agentic test-execution loop that today lives in
	// services.BrowserbaseService.ExecuteAutonomously. They are on the
	// interface so the eventual registry-driven autonomous runner can
	// resolve them from any registered provider. Enterprise impls that
	// can't economically support a method may return ErrUnsupported —
	// callers must handle that path (e.g. fall back to a deterministic
	// strategy or skip the step).

	// VerifyGoalCompletion uses vision to decide whether the user's goal was
	// actually achieved given the final screenshot and step history.
	VerifyGoalCompletion(ctx context.Context, goal string, executedSteps []models.TestStep, screenshot []byte) (bool, string, error)

	// VerifyStepCompletion compares before/after screenshots against the
	// intended action to confirm a step succeeded.
	VerifyStepCompletion(ctx context.Context, stepDescription, action, beforeURL, afterURL string, beforeScreenshot, afterScreenshot []byte) (bool, string, error)

	// SelfHealStep proposes one or more replacement TestSteps when an existing
	// step failed. The returned slice may include prerequisite actions
	// (scroll, close-popup) before the healed step itself.
	SelfHealStep(ctx context.Context, failedStep *models.TestStep, errorMsg, pageHTML string, screenshot []byte) ([]models.TestStep, error)

	// GenerateTestSummary produces a human-readable summary of a run from its
	// step log + final status + final screenshot.
	GenerateTestSummary(ctx context.Context, stepsLog, status string, screenshot []byte) (string, error)

	// DecideNextAction returns the next AgentAction the autonomous loop
	// should take given the goal, current page state, screenshot, and
	// previous actions. The bool return reports whether the goal is judged
	// complete.
	DecideNextAction(ctx context.Context, goal, currentState string, screenshot []byte, previousActions []models.AgentAction) (*models.AgentAction, bool, error)

	// GenerateCoordinates returns center pixel coordinates {x, y} for a target
	// element described in natural language, derived from the screenshot.
	// Used by coordinate-fallback strategies when selector-based dispatch
	// fails.
	GenerateCoordinates(ctx context.Context, target, description string, screenshot []byte) ([]int, error)

	// DecideNextActionWithCometTree is the richer agentic loop primitive: it
	// receives a JSON-serialized Comet element tree (clickable elements with
	// stable IDs), an open-tabs snapshot, and an optional current page URL,
	// and returns a list of TestSteps to execute next plus a "done" flag.
	//
	// The legacy services.AIService impl applies e-commerce-specific element
	// prioritization heuristics (add-to-cart > size selectors > forms >
	// popup-close > product cards > nav). Enterprise providers ship a simpler
	// implementation that folds the tree into the prompt context — the
	// heuristics live in the legacy code path until they migrate.
	DecideNextActionWithCometTree(ctx context.Context, req CometDecisionRequest) ([]models.TestStep, bool, *models.TokenUsage, error)
}

// CometDecisionRequest carries the agentic-loop context.
type CometDecisionRequest struct {
	Goal           string
	Screenshot     []byte
	ExecutedSteps  []models.TestStep
	CometTreeJSON  string // serialised slice of {tag, text, id, ...}
	OpenTabsJSON   string // serialised slice of {id, url, title}
	CurrentURL     string // optional
}

// AICapabilities advertises the provider's modality and pricing posture.
type AICapabilities struct {
	SupportsVision bool
	SupportsRAG    bool
	MaxTokens      int
	CostPerCall    float64 // approximate USD per call, for cost aggregation
}

// GenerateRequest carries the prompt plus optional grounding context.
type GenerateRequest struct {
	Prompt     string
	BaseURL    string
	Screenshot []byte
	// PageHTML is a sanitized snapshot of the current page DOM, optional.
	PageHTML string
	// RAGContext is supplied by an enterprise RAG knowledge base, if present.
	RAGContext []string
}

// HealRequest carries the failing step and context for selector suggestion.
type HealRequest struct {
	FailedStep  *models.TestStep
	ErrorMsg    string
	PageHTML    string
	Screenshot  []byte
	Intent      string // human-readable description of what the step should do
}

// Analysis is the structured result of AnalyzeScreenshot.
type Analysis struct {
	Summary      string
	Matched      bool    // for yes/no prompts
	Confidence   float64 // 0–1
	Observations []string
	TokenUsage   *models.TokenUsage
}
