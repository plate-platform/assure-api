package services

import (
	"testing"

	"github.com/plate-platform/assure-api/internal/models"
)

func TestClassifyVarType(t *testing.T) {
	tests := []struct {
		name   string
		expect string
	}{
		{"TOKEN", "secret"},
		{"API_KEY", "secret"},
		{"api_key", "secret"},
		{"GITHUB_TOKEN", "secret"},
		{"password", "secret"},
		{"SECRET_KEY", "secret"},
		{"AUTH_HEADER", "secret"},
		{"BASE_URL", "url"},
		{"ENDPOINT", "url"},
		{"API_HOST", "url"},
		{"baseurl", "url"},
		{"USER", "string"},
		{"REPO", "string"},
		{"PROJECT_NAME", "string"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyVarType(tt.name)
			if got != tt.expect {
				t.Errorf("ClassifyVarType(%q) = %q, want %q", tt.name, got, tt.expect)
			}
		})
	}
}

func TestResolveTemplate(t *testing.T) {
	tests := []struct {
		name        string
		template    string
		vars        map[string]string
		wantResult  string
		wantMissing int
	}{
		{
			name:        "simple replacement",
			template:    "https://api.github.com/repos/${USER}/${REPO}",
			vars:        map[string]string{"USER": "octocat", "REPO": "hello-world"},
			wantResult:  "https://api.github.com/repos/octocat/hello-world",
			wantMissing: 0,
		},
		{
			name:        "partial resolution - missing one var",
			template:    "https://api.github.com/repos/${USER}/${REPO}",
			vars:        map[string]string{"USER": "octocat"},
			wantResult:  "https://api.github.com/repos/octocat/${REPO}",
			wantMissing: 1,
		},
		{
			name:        "no variables in template",
			template:    "https://example.com/api/v1",
			vars:        map[string]string{"USER": "test"},
			wantResult:  "https://example.com/api/v1",
			wantMissing: 0,
		},
		{
			name:        "empty template",
			template:    "",
			vars:        map[string]string{"USER": "test"},
			wantResult:  "",
			wantMissing: 0,
		},
		{
			name:        "all missing",
			template:    "${HOST}/${PATH}",
			vars:        map[string]string{},
			wantResult:  "${HOST}/${PATH}",
			wantMissing: 2,
		},
		{
			name:        "header with token",
			template:    "token ${GITHUB_TOKEN}",
			vars:        map[string]string{"GITHUB_TOKEN": "ghp_abc123"},
			wantResult:  "token ghp_abc123",
			wantMissing: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, missing := ResolveTemplate(tt.template, tt.vars)
			if result != tt.wantResult {
				t.Errorf("ResolveTemplate() result = %q, want %q", result, tt.wantResult)
			}
			if len(missing) != tt.wantMissing {
				t.Errorf("ResolveTemplate() missing = %v (len %d), want len %d", missing, len(missing), tt.wantMissing)
			}
		})
	}
}

func TestDetectVariables(t *testing.T) {
	tests := []struct {
		name      string
		steps     []models.TestStep
		wantNames []string
	}{
		{
			name: "URL with template vars",
			steps: []models.TestStep{
				{URL: "https://api.github.com/repos/${USER}/${REPO}/issues", Action: "api_post"},
			},
			wantNames: []string{"USER", "REPO"},
		},
		{
			name: "header with token var",
			steps: []models.TestStep{
				{
					URL:    "https://api.example.com/data",
					Action: "api_get",
					Metadata: map[string]interface{}{
						"headers": map[string]interface{}{
							"Authorization": "Bearer ${API_TOKEN}",
						},
					},
				},
			},
			wantNames: []string{"API_TOKEN"},
		},
		{
			name: "body with vars",
			steps: []models.TestStep{
				{
					URL:    "https://api.example.com",
					Action: "api_post",
					Value:  `{"user": "${USERNAME}", "email": "${EMAIL}"}`,
				},
			},
			wantNames: []string{"USERNAME", "EMAIL"},
		},
		{
			name: "deduplication across fields",
			steps: []models.TestStep{
				{URL: "https://api.example.com/${USER}", Action: "api_get"},
				{URL: "https://api.example.com/${USER}/repos", Action: "api_get"},
			},
			wantNames: []string{"USER"},
		},
		{
			name: "no variables",
			steps: []models.TestStep{
				{URL: "https://api.example.com/v1/data", Action: "api_get"},
			},
			wantNames: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tc := &models.TestCase{Steps: tt.steps}
			detected := DetectVariables(tc)

			if len(detected) != len(tt.wantNames) {
				t.Fatalf("DetectVariables() found %d vars, want %d. Got: %v", len(detected), len(tt.wantNames), detected)
			}

			for i, want := range tt.wantNames {
				if detected[i].Name != want {
					t.Errorf("detected[%d].Name = %q, want %q", i, detected[i].Name, want)
				}
			}
		})
	}
}

func TestResolveStepVariables(t *testing.T) {
	step := &models.TestStep{
		URL:    "https://api.github.com/repos/${USER}/${REPO}/issues",
		Action: "api_post",
		Value:  `{"title": "${ISSUE_TITLE}"}`,
		Metadata: map[string]interface{}{
			"headers": map[string]interface{}{
				"Authorization": "token ${GITHUB_TOKEN}",
			},
		},
	}

	vars := map[string]string{
		"USER":         "octocat",
		"REPO":         "hello-world",
		"GITHUB_TOKEN": "ghp_abc123",
	}

	resolved, missing := ResolveStepVariables(step, vars)

	// URL should be fully resolved
	wantURL := "https://api.github.com/repos/octocat/hello-world/issues"
	if resolved.URL != wantURL {
		t.Errorf("URL = %q, want %q", resolved.URL, wantURL)
	}

	// Header should be resolved
	if hdrs, ok := resolved.Metadata["headers"].(map[string]interface{}); ok {
		if auth, ok := hdrs["Authorization"].(string); ok {
			if auth != "token ghp_abc123" {
				t.Errorf("Authorization header = %q, want %q", auth, "token ghp_abc123")
			}
		} else {
			t.Error("Authorization header not found or not string")
		}
	} else {
		t.Error("headers not found in metadata")
	}

	// ISSUE_TITLE should be missing
	if len(missing) != 1 || missing[0] != "ISSUE_TITLE" {
		t.Errorf("missing = %v, want [ISSUE_TITLE]", missing)
	}
}

func TestValidateTestCaseVariables(t *testing.T) {
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{
				URL:    "https://api.github.com/repos/${USER}/${REPO}/issues",
				Action: "api_post",
				Value:  `{"title": "test"}`,
				Metadata: map[string]interface{}{
					"headers": map[string]interface{}{
						"Authorization": "token ${GITHUB_TOKEN}",
					},
				},
			},
		},
	}

	t.Run("all vars present", func(t *testing.T) {
		vars := map[string]string{
			"USER":         "octocat",
			"REPO":         "hello-world",
			"GITHUB_TOKEN": "ghp_abc123",
		}
		result := ValidateTestCaseVariables(tc, vars)
		if !result.Valid {
			t.Errorf("expected valid, got invalid with missing: %v", result.MissingVars)
		}
		if len(result.MissingVars) != 0 {
			t.Errorf("expected 0 missing, got %v", result.MissingVars)
		}
		// GITHUB_TOKEN should be masked in resolvedVars
		if val, ok := result.ResolvedVars["GITHUB_TOKEN"]; ok {
			if val == "ghp_abc123" {
				t.Error("secret should be masked, got plain value")
			}
		}
	})

	t.Run("missing vars", func(t *testing.T) {
		vars := map[string]string{
			"USER": "octocat",
		}
		result := ValidateTestCaseVariables(tc, vars)
		if result.Valid {
			t.Error("expected invalid, got valid")
		}
		if len(result.MissingVars) != 2 {
			t.Errorf("expected 2 missing vars, got %d: %v", len(result.MissingVars), result.MissingVars)
		}
	})

	t.Run("no vars needed", func(t *testing.T) {
		tcSimple := &models.TestCase{
			Steps: []models.TestStep{
				{URL: "https://example.com/api/v1", Action: "api_get"},
			},
		}
		result := ValidateTestCaseVariables(tcSimple, map[string]string{})
		if !result.Valid {
			t.Errorf("expected valid for no-var test, got invalid: %v", result.MissingVars)
		}
	})
}

func TestMaskSecret(t *testing.T) {
	tests := []struct {
		input  string
		expect string
	}{
		{"ghp_abc123xyz", "gh****yz"},
		{"ab", "****"},
		{"abcd", "****"},
		{"abcde", "ab****de"},
		{"", "****"},
	}
	for _, tt := range tests {
		got := maskSecret(tt.input)
		if got != tt.expect {
			t.Errorf("maskSecret(%q) = %q, want %q", tt.input, got, tt.expect)
		}
	}
}

// === Classification Pipeline Tests ===

func TestClassifyImportVariables_BasicSecretDetection(t *testing.T) {
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{
			{
				Name: "Create Issue",
				Steps: []models.TestStep{
					{
						URL:    "https://api.github.com/repos/${USER}/${REPO}/issues",
						Action: "api_post",
						Metadata: map[string]interface{}{
							"headers": map[string]interface{}{
								"Authorization": "Bearer ${API_TOKEN}",
							},
						},
					},
				},
			},
		},
		Owner: "octocat",
		Repo:  "hello-world",
	}

	result := ClassifyImportVariables(input)

	// API_TOKEN should be a secret (name contains TOKEN + depended on by Authorization header)
	if len(result.Secrets) == 0 {
		t.Fatal("expected at least 1 secret, got 0")
	}
	foundToken := false
	for _, s := range result.Secrets {
		if s.Name == "API_TOKEN" {
			foundToken = true
			if s.VarType != "secret" {
				t.Errorf("API_TOKEN var_type = %q, want 'secret'", s.VarType)
			}
		}
	}
	if !foundToken {
		t.Errorf("API_TOKEN not found in secrets: %+v", result.Secrets)
	}

	// USER and REPO should be runtime variables
	foundUser, foundRepo := false, false
	for _, rv := range result.RuntimeVariables {
		if rv.Name == "USER" {
			foundUser = true
			if rv.Default != "octocat" {
				t.Errorf("USER default = %q, want 'octocat'", rv.Default)
			}
		}
		if rv.Name == "REPO" {
			foundRepo = true
			if rv.Default != "hello-world" {
				t.Errorf("REPO default = %q, want 'hello-world'", rv.Default)
			}
		}
	}
	if !foundUser {
		t.Error("USER not found in runtime_variables")
	}
	if !foundRepo {
		t.Error("REPO not found in runtime_variables")
	}

	// Authorization should be a derived header, NOT in secrets or runtime variables
	for _, s := range result.Secrets {
		if s.Name == "Authorization" {
			t.Error("Authorization should NOT be in secrets (it's a derived header)")
		}
	}
	for _, rv := range result.RuntimeVariables {
		if rv.Name == "Authorization" {
			t.Error("Authorization should NOT be in runtime_variables (it's a derived header)")
		}
	}

	// Derived headers should contain Authorization
	if len(result.DerivedHeaders) == 0 {
		t.Fatal("expected at least 1 derived header, got 0")
	}
	found := false
	for _, dh := range result.DerivedHeaders {
		if dh.Name == "Authorization" {
			found = true
			if dh.Scheme != "Bearer" {
				t.Errorf("Authorization scheme = %q, want 'Bearer'", dh.Scheme)
			}
			if dh.DependsOn != "API_TOKEN" {
				t.Errorf("Authorization depends_on = %q, want 'API_TOKEN'", dh.DependsOn)
			}
		}
	}
	if !found {
		t.Errorf("Authorization not found in derived_headers: %+v", result.DerivedHeaders)
	}
}

func TestClassifyImportVariables_ConfigEnvVars(t *testing.T) {
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{
			{
				Name: "Simple test",
				Steps: []models.TestStep{
					{URL: "https://api.example.com/v1", Action: "api_get"},
				},
			},
		},
		ConfigEnvVars: []string{"GITHUB_TOKEN", "BASE_URL"},
	}

	result := ClassifyImportVariables(input)

	// GITHUB_TOKEN from config should be classified as secret
	foundSecret := false
	for _, s := range result.Secrets {
		if s.Name == "GITHUB_TOKEN" {
			foundSecret = true
		}
	}
	if !foundSecret {
		t.Errorf("GITHUB_TOKEN not in secrets, secrets=%+v, runtime=%+v", result.Secrets, result.RuntimeVariables)
	}

	// BASE_URL from config should be classified as runtime variable (url type)
	foundURL := false
	for _, rv := range result.RuntimeVariables {
		if rv.Name == "BASE_URL" {
			foundURL = true
			if rv.VarType != "url" {
				t.Errorf("BASE_URL var_type = %q, want 'url'", rv.VarType)
			}
		}
	}
	if !foundURL {
		t.Errorf("BASE_URL not in runtime_variables: %+v", result.RuntimeVariables)
	}
}

func TestClassifyImportVariables_SmartDetection(t *testing.T) {
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{
			{
				Name:  "GitHub API test",
				Steps: []models.TestStep{{URL: "/repos/test", Action: "api_get"}},
			},
		},
		BaseURL: "https://api.github.com",
	}

	result := ClassifyImportVariables(input)

	// Smart detection should suggest GITHUB_TOKEN
	found := false
	for _, s := range result.Secrets {
		if s.Name == "GITHUB_TOKEN" {
			found = true
		}
	}
	if !found {
		t.Errorf("GITHUB_TOKEN not detected via smart detection for api.github.com, secrets=%+v, runtime=%+v",
			result.Secrets, result.RuntimeVariables)
	}
}

func TestClassifyImportVariables_FullHeaderVariable(t *testing.T) {
	// Edge case: Authorization: ${AUTH_HEADER} — full header variable, not derivable
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{
			{
				Name: "Auth test",
				Steps: []models.TestStep{
					{
						URL:    "https://api.example.com/data",
						Action: "api_get",
						Metadata: map[string]interface{}{
							"headers": map[string]interface{}{
								"Authorization": "${AUTH_HEADER}",
							},
						},
					},
				},
			},
		},
	}

	result := ClassifyImportVariables(input)

	// AUTH_HEADER should be exposed as a secret (contains AUTH)
	found := false
	for _, s := range result.Secrets {
		if s.Name == "AUTH_HEADER" {
			found = true
		}
	}
	if !found {
		t.Errorf("AUTH_HEADER not in secrets: %+v", result.Secrets)
	}

	// Authorization should NOT be a derived header (it's a full var reference)
	for _, dh := range result.DerivedHeaders {
		if dh.Name == "Authorization" {
			t.Error("Authorization should NOT be a derived header when value is ${AUTH_HEADER}")
		}
	}
}

func TestClassifyImportVariables_MultipleAuthSchemes(t *testing.T) {
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{
			{
				Name: "Basic Auth test",
				Steps: []models.TestStep{
					{
						URL:    "https://api.example.com/data",
						Action: "api_get",
						Metadata: map[string]interface{}{
							"headers": map[string]interface{}{
								"Authorization": "Basic ${TOKEN}",
							},
						},
					},
				},
			},
		},
	}

	result := ClassifyImportVariables(input)

	if len(result.DerivedHeaders) == 0 {
		t.Fatal("expected derived header for Basic auth")
	}
	dh := result.DerivedHeaders[0]
	if dh.Scheme != "Basic" {
		t.Errorf("scheme = %q, want 'Basic'", dh.Scheme)
	}
	if dh.DependsOn != "TOKEN" {
		t.Errorf("depends_on = %q, want 'TOKEN'", dh.DependsOn)
	}
}

func TestClassifyImportVariables_TestDataClassification(t *testing.T) {
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{},
		DetectedData: &models.TestDataDetectionResult{
			Items: []models.DetectedTestData{
				{Name: "email", Value: "test@example.com", Category: "test_input", Usage: "page_fill", Confidence: "high"},
				{Name: "title", Value: "Feature request", Category: "test_input", Usage: "request_body", Confidence: "high"},
				{Name: "API_KEY", Category: "runtime_config", Usage: "env_var", Confidence: "high", Resolved: false},
			},
		},
	}

	result := ClassifyImportVariables(input)

	// email and title should be test data
	if len(result.TestData) < 2 {
		t.Fatalf("expected at least 2 test data items, got %d: %+v", len(result.TestData), result.TestData)
	}
	tdNames := map[string]string{}
	for _, td := range result.TestData {
		tdNames[td.Name] = td.Default
	}
	if tdNames["email"] != "test@example.com" {
		t.Errorf("test data 'email' default = %q, want 'test@example.com'", tdNames["email"])
	}
	if tdNames["title"] != "Feature request" {
		t.Errorf("test data 'title' default = %q, want 'Feature request'", tdNames["title"])
	}

	// API_KEY should be a secret (name contains KEY)
	found := false
	for _, s := range result.Secrets {
		if s.Name == "API_KEY" {
			found = true
		}
	}
	if !found {
		t.Errorf("API_KEY not in secrets (promoted from env_var): %+v", result.Secrets)
	}
}

func TestClassifyImportVariables_NoDuplicates(t *testing.T) {
	input := &ClassifyImportVariablesInput{
		TestCases: []TestCaseRef{
			{
				Name:  "Test 1",
				Steps: []models.TestStep{{URL: "https://api.example.com/${USER}", Action: "api_get"}},
			},
			{
				Name:  "Test 2",
				Steps: []models.TestStep{{URL: "https://api.example.com/${USER}/repos", Action: "api_get"}},
			},
		},
		ConfigEnvVars: []string{"USER"}, // Also in config
	}

	result := ClassifyImportVariables(input)

	// USER should appear exactly once
	count := 0
	for _, rv := range result.RuntimeVariables {
		if rv.Name == "USER" {
			count++
		}
	}
	for _, s := range result.Secrets {
		if s.Name == "USER" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("USER appeared %d times, want exactly 1", count)
	}
}

func TestFlattenClassifiedVariables(t *testing.T) {
	cv := &models.ClassifiedVariables{
		Secrets: []models.VariableDetection{
			{Name: "TOKEN", VarType: "secret"},
		},
		RuntimeVariables: []models.VariableDetection{
			{Name: "USER", VarType: "string"},
			{Name: "REPO", VarType: "string"},
		},
	}

	flat := FlattenClassifiedVariables(cv)
	if len(flat) != 3 {
		t.Fatalf("FlattenClassifiedVariables() = %d items, want 3", len(flat))
	}
	if flat[0].Name != "TOKEN" || flat[1].Name != "USER" || flat[2].Name != "REPO" {
		t.Errorf("unexpected order: %v", flat)
	}
}

func TestDetectSmartVariables(t *testing.T) {
	tests := []struct {
		baseURL string
		want    []string
	}{
		{"https://api.github.com", []string{"GITHUB_TOKEN"}},
		{"https://api.stripe.com/v1", []string{"STRIPE_API_KEY"}},
		{"https://api.openai.com/v1", []string{"OPENAI_API_KEY"}},
		{"https://example.com", nil},
		{"", nil},
	}
	for _, tt := range tests {
		got := detectSmartVariables(tt.baseURL)
		if len(got) != len(tt.want) {
			t.Errorf("detectSmartVariables(%q) = %v, want %v", tt.baseURL, got, tt.want)
			continue
		}
		for i := range tt.want {
			if got[i] != tt.want[i] {
				t.Errorf("detectSmartVariables(%q)[%d] = %q, want %q", tt.baseURL, i, got[i], tt.want[i])
			}
		}
	}
}

func TestIsSecret(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"API_TOKEN", true},
		{"GITHUB_TOKEN", true},
		{"SECRET_KEY", true},
		{"PASSWORD", true},
		{"AUTH_HEADER", true},
		{"USER", false},
		{"REPO", false},
		{"BASE_URL", false},
	}
	for _, tt := range tests {
		got := isSecret(tt.name)
		if got != tt.want {
			t.Errorf("isSecret(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}
