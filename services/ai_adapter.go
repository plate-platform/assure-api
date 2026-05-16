package services

// Plan 03 Phase 2b — AI provider adapters.
//
// The current *AIService internally dispatches to OpenAI/Anthropic/Gemini
// based on AIConfig.Provider. Phase 2b exposes each configured backend as a
// distinct drivers.AIProvider so the registry can advertise availability per
// vendor and Phase 2f can swap the wrapped impl for a vendor-native one
// without touching call sites.
//
// All three adapters share the same underlying *AIService — they just report a
// different Name(). This is intentional: when Phase 2f moves the SDK calls
// into per-vendor packages, the adapters become independent.

import (
	"context"
	"strings"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// AIProviderAdapter wraps *AIService for one configured vendor.
type AIProviderAdapter struct {
	ai       *AIService
	provider string // "openai" | "anthropic" | "gemini"
}

// NewOpenAIProvider constructs an OpenAI-flavoured adapter. Caller must
// confirm cfg.AI.OpenAI.APIKey is set before registering.
func NewOpenAIProvider(ai *AIService) *AIProviderAdapter {
	return &AIProviderAdapter{ai: ai, provider: "openai"}
}

// NewAnthropicProvider constructs an Anthropic adapter.
func NewAnthropicProvider(ai *AIService) *AIProviderAdapter {
	return &AIProviderAdapter{ai: ai, provider: "anthropic"}
}

// NewGeminiProvider constructs a Gemini adapter.
func NewGeminiProvider(ai *AIService) *AIProviderAdapter {
	return &AIProviderAdapter{ai: ai, provider: "gemini"}
}

// Compile-time check.
var _ drivers.AIProvider = (*AIProviderAdapter)(nil)

func (a *AIProviderAdapter) Name() string { return a.provider }

func (a *AIProviderAdapter) Capabilities() drivers.AICapabilities {
	// All three current vendors support vision via the underlying AIService;
	// MaxTokens is provider-specific and best read from the model config when
	// callers need it. RAG support is provided by enterprise code (Plan 03
	// Phase 2f) — we report false here.
	return drivers.AICapabilities{
		SupportsVision: true,
		SupportsRAG:    false,
		MaxTokens:      0,
	}
}

func (a *AIProviderAdapter) GenerateTestSteps(ctx context.Context, req drivers.GenerateRequest) ([]models.TestStep, *models.TokenUsage, error) {
	// AIService.GenerateTestSteps doesn't surface TokenUsage today. When Phase
	// 2f introduces native vendor impls they should populate it. For now we
	// return nil and let cost aggregation read from per-call sidechannels.
	prompt := req.Prompt
	if len(req.RAGContext) > 0 {
		prompt = "Context:\n" + strings.Join(req.RAGContext, "\n") + "\n\n" + prompt
	}
	steps, err := a.ai.GenerateTestSteps(ctx, prompt, req.BaseURL, req.Screenshot)
	if err != nil {
		return nil, nil, err
	}
	return steps, nil, nil
}

// AnalyzeScreenshot is not exposed by the shared *AIService. Enterprise vendor
// impls in Plan 03 Phase 2f will provide native vision routing; until then the
// adapter reports ErrUnsupported so callers can degrade gracefully.
func (a *AIProviderAdapter) AnalyzeScreenshot(ctx context.Context, img []byte, prompt string) (*drivers.Analysis, error) {
	return nil, drivers.ErrUnsupported
}

// SuggestSelector adapts AIService.SelfHealStep — that method returns a list
// of healed steps; we surface the first step's selector along with a
// confidence drawn from the step metadata when present.
func (a *AIProviderAdapter) SuggestSelector(ctx context.Context, req drivers.HealRequest) (string, float64, error) {
	if req.FailedStep == nil {
		return "", 0, drivers.ErrUnsupported
	}
	steps, err := a.ai.SelfHealStep(ctx, req.FailedStep, req.ErrorMsg, req.PageHTML, req.Screenshot)
	if err != nil {
		return "", 0, err
	}
	if len(steps) == 0 {
		return "", 0, drivers.ErrUnsupported
	}
	selector := steps[0].Selector
	confidence := 0.0
	if steps[0].Healing != nil {
		confidence = steps[0].Healing.Confidence
	}
	return selector, confidence, nil
}

// Chat — Plan 03 Carry-over 2. Delegates to the legacy *AIService.Chat.
func (a *AIProviderAdapter) Chat(ctx context.Context, message, context string) (string, error) {
	if a.ai == nil {
		return "", drivers.ErrUnsupported
	}
	return a.ai.Chat(ctx, message, context)
}

// GenerateTestTitle — Plan 03 Carry-over 2.
func (a *AIProviderAdapter) GenerateTestTitle(ctx context.Context, steps []models.TestStep) (string, error) {
	if a.ai == nil {
		return "", drivers.ErrUnsupported
	}
	return a.ai.GenerateTestTitle(ctx, steps)
}

// AnalyzeApp — Plan 03 Carry-over 2.
func (a *AIProviderAdapter) AnalyzeApp(ctx context.Context, url string, screenshot []byte, htmlContent string) ([]string, error) {
	if a.ai == nil {
		return nil, drivers.ErrUnsupported
	}
	return a.ai.AnalyzeApp(ctx, url, screenshot, htmlContent)
}

// ─── Autonomous-execution methods (Plan 03 tail) ────────────────────
//
// All delegate verbatim to the legacy *AIService. When the registry-driven
// autonomous runner lands, these are the entry points it'll use; the
// enterprise providers reimplement them natively against their vendor APIs.

func (a *AIProviderAdapter) VerifyGoalCompletion(ctx context.Context, goal string, executedSteps []models.TestStep, screenshot []byte) (bool, string, error) {
	if a.ai == nil {
		return false, "", drivers.ErrUnsupported
	}
	return a.ai.VerifyGoalCompletion(ctx, goal, executedSteps, screenshot)
}

func (a *AIProviderAdapter) VerifyStepCompletion(ctx context.Context, stepDescription, action, beforeURL, afterURL string, beforeScreenshot, afterScreenshot []byte) (bool, string, error) {
	if a.ai == nil {
		return false, "", drivers.ErrUnsupported
	}
	return a.ai.VerifyStepCompletion(ctx, stepDescription, action, beforeURL, afterURL, beforeScreenshot, afterScreenshot)
}

func (a *AIProviderAdapter) SelfHealStep(ctx context.Context, failedStep *models.TestStep, errorMsg, pageHTML string, screenshot []byte) ([]models.TestStep, error) {
	if a.ai == nil {
		return nil, drivers.ErrUnsupported
	}
	return a.ai.SelfHealStep(ctx, failedStep, errorMsg, pageHTML, screenshot)
}

func (a *AIProviderAdapter) GenerateTestSummary(ctx context.Context, stepsLog, status string, screenshot []byte) (string, error) {
	if a.ai == nil {
		return "", drivers.ErrUnsupported
	}
	return a.ai.GenerateTestSummary(ctx, stepsLog, status, screenshot)
}

func (a *AIProviderAdapter) DecideNextAction(ctx context.Context, goal, currentState string, screenshot []byte, previousActions []models.AgentAction) (*models.AgentAction, bool, error) {
	if a.ai == nil {
		return nil, false, drivers.ErrUnsupported
	}
	return a.ai.DecideNextAction(ctx, goal, currentState, screenshot, previousActions)
}

func (a *AIProviderAdapter) GenerateCoordinates(ctx context.Context, target, description string, screenshot []byte) ([]int, error) {
	if a.ai == nil {
		return nil, drivers.ErrUnsupported
	}
	return a.ai.GenerateCoordinates(ctx, target, description, screenshot)
}

// DecideNextActionWithCometTree delegates to the legacy AIService impl which
// carries the e-commerce-tuned element prioritization heuristics.
func (a *AIProviderAdapter) DecideNextActionWithCometTree(ctx context.Context, req drivers.CometDecisionRequest) ([]models.TestStep, bool, *models.TokenUsage, error) {
	if a.ai == nil {
		return nil, false, nil, drivers.ErrUnsupported
	}
	if req.CurrentURL != "" {
		return a.ai.DecideNextActionWithCometTree(ctx, req.Goal, req.Screenshot, req.ExecutedSteps, req.CometTreeJSON, req.OpenTabsJSON, req.CurrentURL)
	}
	return a.ai.DecideNextActionWithCometTree(ctx, req.Goal, req.Screenshot, req.ExecutedSteps, req.CometTreeJSON, req.OpenTabsJSON)
}
