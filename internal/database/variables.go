package database

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/plate-platform/assure-api/internal/models"
)

// === Environments ===

// ListEnvironments returns all environments for a project.
func (c *SupabaseClient) ListEnvironments(projectID string) ([]models.Environment, error) {
	endpoint := fmt.Sprintf("environments?project_id=eq.%s&order=is_default.desc,name.asc", projectID)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list environments: %s - %s", resp.Status, string(body))
	}

	var envs []models.Environment
	if err := json.NewDecoder(resp.Body).Decode(&envs); err != nil {
		return nil, fmt.Errorf("failed to decode environments: %w", err)
	}
	return envs, nil
}

// CreateEnvironment creates a new environment.
func (c *SupabaseClient) CreateEnvironment(env *models.Environment) error {
	payload := map[string]interface{}{
		"project_id": env.ProjectID,
		"name":       env.Name,
		"is_default": env.IsDefault,
	}

	resp, err := c.makeRequest("POST", "environments", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create environment: %s - %s", resp.Status, string(body))
	}

	var created []models.Environment
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created environment: %w", err)
	}
	if len(created) > 0 {
		*env = created[0]
	}
	return nil
}

// DeleteEnvironment deletes an environment and its variables.
func (c *SupabaseClient) DeleteEnvironment(id string) error {
	resp, err := c.makeDeleteRequest(fmt.Sprintf("environments?id=eq.%s", id))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}

// === Variables ===

// ListVariables returns variables for a project, optionally filtered by environment.
func (c *SupabaseClient) ListVariables(projectID string, environmentID string) ([]models.Variable, error) {
	endpoint := fmt.Sprintf("variables?project_id=eq.%s&order=name.asc", projectID)
	if environmentID != "" {
		// Get globals (no env) + env-specific
		endpoint = fmt.Sprintf("variables?project_id=eq.%s&or=(environment_id.is.null,environment_id.eq.%s)&order=name.asc", projectID, environmentID)
	}

	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list variables: %s - %s", resp.Status, string(body))
	}

	var vars []models.Variable
	if err := json.NewDecoder(resp.Body).Decode(&vars); err != nil {
		return nil, fmt.Errorf("failed to decode variables: %w", err)
	}
	return vars, nil
}

// CreateVariable creates a new variable.
func (c *SupabaseClient) CreateVariable(v *models.Variable) error {
	payload := map[string]interface{}{
		"project_id": v.ProjectID,
		"name":       v.Name,
		"value":      v.Value,
		"var_type":   v.VarType,
		"required":   v.Required,
	}
	if v.EnvironmentID != "" {
		payload["environment_id"] = v.EnvironmentID
	}
	if v.Source != "" {
		payload["source"] = v.Source
	}
	if v.Description != "" {
		payload["description"] = v.Description
	}

	resp, err := c.makeRequest("POST", "variables", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create variable: %s - %s", resp.Status, string(body))
	}

	var created []models.Variable
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created variable: %w", err)
	}
	if len(created) > 0 {
		*v = created[0]
	}
	return nil
}

// UpdateVariable updates an existing variable.
func (c *SupabaseClient) UpdateVariable(id string, v *models.Variable) error {
	payload := map[string]interface{}{}
	if v.Name != "" {
		payload["name"] = v.Name
	}
	if v.Value != "" {
		payload["value"] = v.Value
	}
	if v.VarType != "" {
		payload["var_type"] = v.VarType
	}
	if v.Description != "" {
		payload["description"] = v.Description
	}
	payload["required"] = v.Required

	endpoint := fmt.Sprintf("variables?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to update variable: %s - %s", resp.Status, string(body))
	}
	return nil
}

// DeleteVariable deletes a variable.
func (c *SupabaseClient) DeleteVariable(id string) error {
	resp, err := c.makeDeleteRequest(fmt.Sprintf("variables?id=eq.%s", id))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}

// UpsertVariable creates or updates a variable by project_id + name (+ environment_id).
// PostgREST can't use partial unique indexes with on_conflict, so we check for
// an existing row first and then create or update accordingly.
func (c *SupabaseClient) UpsertVariable(v *models.Variable) error {
	// Build filter to find existing variable with same project + name + env
	filter := fmt.Sprintf("variables?project_id=eq.%s&name=eq.%s", v.ProjectID, v.Name)
	if v.EnvironmentID != "" {
		filter += fmt.Sprintf("&environment_id=eq.%s", v.EnvironmentID)
	} else {
		filter += "&environment_id=is.null"
	}

	resp, err := c.makeRequest("GET", filter, nil)
	if err != nil {
		return fmt.Errorf("failed to check existing variable: %w", err)
	}
	defer resp.Body.Close()

	var existing []models.Variable
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&existing); err != nil {
			return fmt.Errorf("failed to decode existing variables: %w", err)
		}
	}

	if len(existing) > 0 {
		// Update existing variable
		payload := map[string]interface{}{
			"value":    v.Value,
			"var_type": v.VarType,
			"required": v.Required,
			"source":   v.Source,
		}
		if v.Description != "" {
			payload["description"] = v.Description
		}
		endpoint := fmt.Sprintf("variables?id=eq.%s", existing[0].ID)
		uResp, err := c.makeRequest("PATCH", endpoint, payload)
		if err != nil {
			return fmt.Errorf("failed to update variable: %w", err)
		}
		defer uResp.Body.Close()

		if uResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(uResp.Body)
			return fmt.Errorf("failed to update variable: %s - %s", uResp.Status, string(body))
		}
		var updated []models.Variable
		if err := json.NewDecoder(uResp.Body).Decode(&updated); err == nil && len(updated) > 0 {
			*v = updated[0]
		}
		return nil
	}

	// Create new variable
	payload := map[string]interface{}{
		"project_id": v.ProjectID,
		"name":       v.Name,
		"value":      v.Value,
		"var_type":   v.VarType,
		"required":   v.Required,
		"source":     v.Source,
	}
	if v.EnvironmentID != "" {
		payload["environment_id"] = v.EnvironmentID
	}
	if v.Description != "" {
		payload["description"] = v.Description
	}

	cResp, err := c.makeRequest("POST", "variables", payload)
	if err != nil {
		return fmt.Errorf("failed to create variable: %w", err)
	}
	defer cResp.Body.Close()

	if cResp.StatusCode != http.StatusCreated && cResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(cResp.Body)
		return fmt.Errorf("failed to create variable: %s - %s", cResp.Status, string(body))
	}

	var created []models.Variable
	if err := json.NewDecoder(cResp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created variable: %w", err)
	}
	if len(created) > 0 {
		*v = created[0]
	}
	return nil
}

// GetVariablesMap returns a name->value map for a project+environment, with globals as fallback.
// Environment-specific values override global values.
func (c *SupabaseClient) GetVariablesMap(projectID string, environmentID string) (map[string]string, error) {
	vars, err := c.ListVariables(projectID, environmentID)
	if err != nil {
		return nil, err
	}

	result := make(map[string]string)
	// First pass: globals
	for _, v := range vars {
		if v.EnvironmentID == "" {
			result[v.Name] = v.Value
		}
	}
	// Second pass: env-specific overrides
	for _, v := range vars {
		if v.EnvironmentID != "" {
			result[v.Name] = v.Value
		}
	}
	return result, nil
}
