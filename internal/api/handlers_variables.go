package api

import (
	"context"
	"fmt"

	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/services"
)

// === Environments ===

type ListEnvironmentsInput struct {
	ProjectID string `query:"project_id" doc:"Project ID to list environments for" required:"true"`
}
type ListEnvironmentsOutput struct {
	Body []models.Environment `json:"body"`
}

func (s *Server) ListEnvironments(ctx context.Context, input *ListEnvironmentsInput) (*ListEnvironmentsOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	envs, err := s.services.DB.ListEnvironments(input.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("failed to list environments: %w", err)
	}
	return &ListEnvironmentsOutput{Body: envs}, nil
}

type CreateEnvironmentInput struct {
	Body struct {
		ProjectID string `json:"project_id" required:"true"`
		Name      string `json:"name" required:"true"`
		IsDefault bool   `json:"is_default"`
	}
}
type CreateEnvironmentOutput struct {
	Body models.Environment `json:"body"`
}

func (s *Server) CreateEnvironment(ctx context.Context, input *CreateEnvironmentInput) (*CreateEnvironmentOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	env := &models.Environment{
		ProjectID: input.Body.ProjectID,
		Name:      input.Body.Name,
		IsDefault: input.Body.IsDefault,
	}
	if err := s.services.DB.CreateEnvironment(env); err != nil {
		return nil, fmt.Errorf("failed to create environment: %w", err)
	}
	return &CreateEnvironmentOutput{Body: *env}, nil
}

type DeleteEnvironmentInput struct {
	ID string `path:"id" doc:"Environment ID"`
}

func (s *Server) DeleteEnvironment(ctx context.Context, input *DeleteEnvironmentInput) (*struct{}, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	if err := s.services.DB.DeleteEnvironment(input.ID); err != nil {
		return nil, fmt.Errorf("failed to delete environment: %w", err)
	}
	return nil, nil
}

// === Variables ===

type ListVariablesInput struct {
	ProjectID     string `query:"project_id" doc:"Project ID" required:"true"`
	EnvironmentID string `query:"environment_id,omitempty" doc:"Optional environment ID to include env-specific vars"`
}
type ListVariablesOutput struct {
	Body []models.Variable `json:"body"`
}

func (s *Server) ListVariables(ctx context.Context, input *ListVariablesInput) (*ListVariablesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	vars, err := s.services.DB.ListVariables(input.ProjectID, input.EnvironmentID)
	if err != nil {
		return nil, fmt.Errorf("failed to list variables: %w", err)
	}
	// Mask secret values
	for i := range vars {
		if vars[i].VarType == "secret" && vars[i].Value != "" {
			vars[i].Value = maskSecretValue(vars[i].Value)
		}
	}
	return &ListVariablesOutput{Body: vars}, nil
}

type CreateVariableInput struct {
	Body struct {
		ProjectID     string `json:"project_id" required:"true"`
		EnvironmentID string `json:"environment_id,omitempty"`
		Name          string `json:"name" required:"true"`
		Value         string `json:"value"`
		VarType       string `json:"var_type"` // string, secret, url
		Required      bool   `json:"required"`
		Source        string `json:"source,omitempty"`
		Description   string `json:"description,omitempty"`
	}
}
type CreateVariableOutput struct {
	Body models.Variable `json:"body"`
}

func (s *Server) CreateVariable(ctx context.Context, input *CreateVariableInput) (*CreateVariableOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	varType := input.Body.VarType
	if varType == "" {
		varType = "string"
	}
	source := input.Body.Source
	if source == "" {
		source = "manual"
	}
	v := &models.Variable{
		ProjectID:     input.Body.ProjectID,
		EnvironmentID: input.Body.EnvironmentID,
		Name:          input.Body.Name,
		Value:         input.Body.Value,
		VarType:       varType,
		Required:      input.Body.Required,
		Source:        source,
		Description:   input.Body.Description,
	}
	if err := s.services.DB.CreateVariable(v); err != nil {
		return nil, fmt.Errorf("failed to create variable: %w", err)
	}
	// Mask secret in response
	if v.VarType == "secret" {
		v.Value = maskSecretValue(v.Value)
	}
	return &CreateVariableOutput{Body: *v}, nil
}

type UpdateVariableInput struct {
	ID   string `path:"id" doc:"Variable ID"`
	Body struct {
		Name        string `json:"name,omitempty"`
		Value       string `json:"value,omitempty"`
		VarType     string `json:"var_type,omitempty"`
		Required    bool   `json:"required"`
		Description string `json:"description,omitempty"`
	}
}

func (s *Server) UpdateVariable(ctx context.Context, input *UpdateVariableInput) (*struct{}, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	v := &models.Variable{
		Name:        input.Body.Name,
		Value:       input.Body.Value,
		VarType:     input.Body.VarType,
		Required:    input.Body.Required,
		Description: input.Body.Description,
	}
	if err := s.services.DB.UpdateVariable(input.ID, v); err != nil {
		return nil, fmt.Errorf("failed to update variable: %w", err)
	}
	return nil, nil
}

type DeleteVariableInput struct {
	ID string `path:"id" doc:"Variable ID"`
}

func (s *Server) DeleteVariable(ctx context.Context, input *DeleteVariableInput) (*struct{}, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	if err := s.services.DB.DeleteVariable(input.ID); err != nil {
		return nil, fmt.Errorf("failed to delete variable: %w", err)
	}
	return nil, nil
}

// === Validate Variables ===

type ValidateTestCaseVariablesInput struct {
	ID            string `path:"id" doc:"Test Case ID"`
	EnvironmentID string `query:"environment_id,omitempty" doc:"Optional environment ID"`
}
type ValidateTestCaseVariablesOutput struct {
	Body models.VariableValidationResult `json:"body"`
}

func (s *Server) ValidateTestCaseVariables(ctx context.Context, input *ValidateTestCaseVariablesInput) (*ValidateTestCaseVariablesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	// Fetch the test case
	tc, err := s.services.DB.GetTestCase(input.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get test case: %w", err)
	}

	// Get the project ID through the suite
	suite, err := s.services.DB.GetTestSuite(tc.SuiteID)
	if err != nil {
		return nil, fmt.Errorf("failed to get test suite: %w", err)
	}

	// Get variables map for this project + environment
	variables, err := s.services.DB.GetVariablesMap(suite.ProjectID, input.EnvironmentID)
	if err != nil {
		return nil, fmt.Errorf("failed to get variables: %w", err)
	}

	result := services.ValidateTestCaseVariables(tc, variables)
	return &ValidateTestCaseVariablesOutput{Body: result}, nil
}

// === Detect Variables ===

type DetectTestCaseVariablesInput struct {
	ID string `path:"id" doc:"Test Case ID"`
}
type DetectTestCaseVariablesOutput struct {
	Body struct {
		Variables []models.VariableDetection `json:"variables"`
		Count     int                        `json:"count"`
	}
}

func (s *Server) DetectTestCaseVariables(ctx context.Context, input *DetectTestCaseVariablesInput) (*DetectTestCaseVariablesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	tc, err := s.services.DB.GetTestCase(input.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get test case: %w", err)
	}

	detected := services.DetectVariables(tc)
	return &DetectTestCaseVariablesOutput{
		Body: struct {
			Variables []models.VariableDetection `json:"variables"`
			Count     int                        `json:"count"`
		}{
			Variables: detected,
			Count:     len(detected),
		},
	}, nil
}

// === Bulk Set Variables ===

type BulkSetVariablesInput struct {
	Body struct {
		ProjectID     string            `json:"project_id" required:"true"`
		EnvironmentID string            `json:"environment_id,omitempty"`
		Variables     map[string]string `json:"variables" required:"true"`
	}
}
type BulkSetVariablesOutput struct {
	Body struct {
		Created int `json:"created"`
		Updated int `json:"updated"`
	}
}

func (s *Server) BulkSetVariables(ctx context.Context, input *BulkSetVariablesInput) (*BulkSetVariablesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	created := 0
	for name, value := range input.Body.Variables {
		v := &models.Variable{
			ProjectID:     input.Body.ProjectID,
			EnvironmentID: input.Body.EnvironmentID,
			Name:          name,
			Value:         value,
			VarType:       services.ClassifyVarType(name),
			Required:      true,
			Source:        "manual",
		}
		if err := s.services.DB.UpsertVariable(v); err != nil {
			return nil, fmt.Errorf("failed to set variable %s: %w", name, err)
		}
		created++
	}

	return &BulkSetVariablesOutput{
		Body: struct {
			Created int `json:"created"`
			Updated int `json:"updated"`
		}{Created: created},
	}, nil
}

func maskSecretValue(val string) string {
	if len(val) <= 4 {
		return "****"
	}
	return val[:2] + "****" + val[len(val)-2:]
}
