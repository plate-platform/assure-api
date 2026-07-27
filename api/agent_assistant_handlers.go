package api

// "Ask Assure" QA assistant endpoints. The chat endpoint answers + returns
// server-validated test proposals; the forced-draft endpoint is the security
// boundary that turns a (user-confirmed) proposal into a status=draft test.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/plate-platform/assure-api/models"
	"github.com/plate-platform/assure-api/services"
)

const (
	assistantMaxMessages = 24
	assistantMaxCharsMsg  = 8000
	assistantCreatedBy    = "assistant" // server-assigned provenance (v1; wire real auth later)
)

// ─── capability ──────────────────────────────────────────────────

type AssistantCapabilityOutput struct {
	Body struct {
		Available bool `json:"available"`
	}
}

// AssistantCapability lets the UI hide the entry point when the assistant can't
// run (Anthropic/model not configured) instead of emitting blind errors.
func (s *Server) AssistantCapability(ctx context.Context, _ *struct{}) (*AssistantCapabilityOutput, error) {
	out := &AssistantCapabilityOutput{}
	if qa, err := s.agentQA(); err == nil {
		out.Body.Available = qa.svc.AssistantAvailable()
	}
	return out, nil
}

// ─── chat ─────────────────────────────────────────────────────────

type AssistantMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type AssistantInput struct {
	Body struct {
		ProjectID          string             `json:"project_id"`
		FocusAgentID       string             `json:"focus_agent_id"`
		FocusEnvironmentID string             `json:"focus_environment_id,omitempty"`
		Messages           []AssistantMessage `json:"messages"`
	}
}

type AssistantProposal struct {
	OriginProposalID string                  `json:"origin_proposal_id"`
	SourceIndex      int                     `json:"source_index"`
	Valid            bool                    `json:"valid"`
	Errors           []string                `json:"errors,omitempty"`
	Proposal         *services.ProposedTest  `json:"proposal,omitempty"`
}

type AssistantOutput struct {
	Body struct {
		ResponseID    string              `json:"response_id"`
		ReplyMarkdown string              `json:"reply_markdown"`
		Proposals     []AssistantProposal `json:"proposals"`
	}
}

func (s *Server) AssistAgentQA(ctx context.Context, input *AssistantInput) (*AssistantOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	b := input.Body
	if b.ProjectID == "" || b.FocusAgentID == "" {
		return nil, huma.Error422UnprocessableEntity("project_id and focus_agent_id are required")
	}
	// Message-boundary validation: only user/assistant roles, bounded size.
	if len(b.Messages) == 0 {
		return nil, huma.Error422UnprocessableEntity("messages required")
	}
	if len(b.Messages) > assistantMaxMessages {
		b.Messages = b.Messages[len(b.Messages)-assistantMaxMessages:]
	}
	var history []services.AgentMessage
	for _, m := range b.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, huma.Error422UnprocessableEntity("messages may only have role user or assistant")
		}
		if len(m.Content) > assistantMaxCharsMsg {
			return nil, huma.Error422UnprocessableEntity("a message exceeds the size limit")
		}
		history = append(history, services.AgentMessage{Role: m.Role, Content: m.Content})
	}

	contextJSON, err := s.buildAssistantContext(b.ProjectID, b.FocusAgentID, b.FocusEnvironmentID)
	if err != nil {
		return nil, err
	}

	reply, err := qa.svc.Assist(ctx, contextJSON, history)
	if err != nil {
		return nil, huma.Error503ServiceUnavailable("assistant unavailable", err)
	}

	cleaned, blocks := services.ExtractAssureTestBlocks(reply)
	out := &AssistantOutput{}
	out.Body.ResponseID = uuid.NewString()
	out.Body.ReplyMarkdown = cleaned
	for i, raw := range blocks {
		p := AssistantProposal{OriginProposalID: fmt.Sprintf("%s-%d", out.Body.ResponseID, i), SourceIndex: i}
		var pt services.ProposedTest
		if jerr := json.Unmarshal([]byte(raw), &pt); jerr != nil {
			p.Valid = false
			p.Errors = []string{"the proposal was not valid JSON"}
		} else if errs := services.ValidateProposal(&pt); len(errs) > 0 {
			p.Valid = false
			p.Errors = errs
			p.Proposal = &pt
		} else {
			p.Valid = true
			p.Proposal = &pt
		}
		out.Body.Proposals = append(out.Body.Proposals, p)
	}
	return out, nil
}

// buildAssistantContext returns an untrusted, allowlisted JSON blob: the focused
// agent first (with its tools), other agents as names, environments by name+type.
func (s *Server) buildAssistantContext(projectID, focusAgentID, focusEnvID string) (string, error) {
	qa, _ := s.agentQA()
	agents, err := qa.svc.Store().ListQAAgents(projectID)
	if err != nil {
		return "", huma.Error500InternalServerError("load agents", err)
	}
	envs, _ := qa.svc.Store().ListAgentEnvironments(projectID)

	type toolT struct {
		Name string `json:"name"`
	}
	type selT struct {
		Agent       string   `json:"agent"`
		Description string   `json:"description,omitempty"`
		Tools       []toolT  `json:"tools"`
		Environment string   `json:"environment,omitempty"`
	}
	type envT struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	ctxObj := struct {
		CurrentSelection selT     `json:"current_selection"`
		OtherAgents      []string `json:"other_agents,omitempty"`
		Environments     []envT   `json:"environments"`
	}{}

	found := false
	for _, a := range agents {
		if a.ID == focusAgentID {
			found = true
			ctxObj.CurrentSelection.Agent = a.Name
			ctxObj.CurrentSelection.Description = trunc(a.Description, 400)
			for _, t := range a.Tools {
				ctxObj.CurrentSelection.Tools = append(ctxObj.CurrentSelection.Tools, toolT{Name: t})
			}
		} else {
			ctxObj.OtherAgents = append(ctxObj.OtherAgents, a.Name)
		}
	}
	if !found {
		return "", huma.Error422UnprocessableEntity("focus_agent_id is not in this project")
	}
	for _, e := range envs {
		if focusEnvID != "" && e.ID == focusEnvID {
			ctxObj.CurrentSelection.Environment = e.Name
		}
		ctxObj.Environments = append(ctxObj.Environments, envT{Name: e.Name, Type: e.Type})
	}
	blob, _ := json.MarshalIndent(ctxObj, "", "  ")
	return string(blob), nil
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ─── forced-draft create (the security boundary) ──────────────────

type CreateDraftInput struct {
	Body struct {
		ProjectID               string                 `json:"project_id"`
		AgentID                 string                 `json:"agent_id"`
		EnvironmentID           string                 `json:"environment_id"`
		OriginProposalReference string                 `json:"origin_proposal_reference,omitempty"`
		IdempotencyKey          string                 `json:"idempotency_key,omitempty"`
		Proposal                *services.ProposedTest `json:"proposal"`
	}
}

// CreateDraftTestCase turns a user-confirmed proposal into a status=draft test.
// It NEVER trusts client-supplied status/provenance and re-validates everything.
func (s *Server) CreateDraftTestCase(ctx context.Context, input *CreateDraftInput) (*AgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	b := input.Body
	if b.ProjectID == "" || b.AgentID == "" || b.EnvironmentID == "" || b.Proposal == nil {
		return nil, huma.Error422UnprocessableEntity("project_id, agent_id, environment_id and proposal are required")
	}
	if errs := services.ValidateProposal(b.Proposal); len(errs) > 0 {
		return nil, huma.Error422UnprocessableEntity("invalid proposal: " + strings.Join(errs, "; "))
	}
	// Tenancy: agent + environment must belong to the project.
	if !s.agentInProject(b.AgentID, b.ProjectID) {
		return nil, huma.Error422UnprocessableEntity("agent does not belong to this project")
	}
	if !s.envInProject(b.EnvironmentID, b.ProjectID) {
		return nil, huma.Error422UnprocessableEntity("environment does not belong to this project")
	}

	p := b.Proposal
	tc := models.AgentTestCase{
		ProjectID:        b.ProjectID,
		AgentID:          b.AgentID,
		EnvironmentID:    b.EnvironmentID,
		Name:             p.Name,
		Status:           models.AgentTestCaseDraft, // FORCED — never from the client
		GenerationSource: "assistant",
		Evals:            services.ProposalToEvals(p),
	}
	switch p.Mode {
	case "scripted":
		for _, t := range p.Turns {
			tc.Turns = append(tc.Turns, models.AgentTurn{Input: t})
		}
	case "simulated":
		mt := p.MaxTurns
		if mt <= 0 {
			mt = 5
		}
		tc.Simulation = &models.ConversationSimulation{Persona: p.Persona, MaxTurns: mt}
	case "manual":
		tc.Interactive = true
		if p.MaxTurns > 1 {
			tc.MaxTurns = p.MaxTurns
		} else {
			tc.MaxTurns = 6
		}
	}
	if err := qa.svc.Store().CreateAgentTestCase(&tc); err != nil {
		return nil, mapAgentQAErr(err)
	}
	created, _ := qa.svc.Store().GetAgentTestCase(tc.ID)
	return &AgentTestCaseOutput{Body: *created}, nil
}

func (s *Server) agentInProject(agentID, projectID string) bool {
	qa, err := s.agentQA()
	if err != nil {
		return false
	}
	agents, _ := qa.svc.Store().ListQAAgents(projectID)
	for _, a := range agents {
		if a.ID == agentID {
			return true
		}
	}
	return false
}

func (s *Server) envInProject(envID, projectID string) bool {
	qa, err := s.agentQA()
	if err != nil {
		return false
	}
	envs, _ := qa.svc.Store().ListAgentEnvironments(projectID)
	for _, e := range envs {
		if e.ID == envID {
			return true
		}
	}
	return false
}
