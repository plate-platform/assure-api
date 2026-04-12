package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/plate-platform/assure-api/internal/models"
)

func TestIsAPITestCase(t *testing.T) {
	tests := []struct {
		name   string
		steps  []models.TestStep
		expect bool
	}{
		{
			name:   "UI test - no API steps",
			steps:  []models.TestStep{{Action: "click"}, {Action: "fill"}, {Action: "assert"}},
			expect: false,
		},
		{
			name:   "API test - has api_post",
			steps:  []models.TestStep{{Action: "api_post"}, {Action: "assert_api"}},
			expect: true,
		},
		{
			name:   "API test - has api_get",
			steps:  []models.TestStep{{Action: "api_get"}, {Action: "assert_contains"}},
			expect: true,
		},
		{
			name:   "empty steps",
			steps:  []models.TestStep{},
			expect: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tc := &models.TestCase{Steps: tt.steps}
			got := IsAPITestCase(tc)
			if got != tt.expect {
				t.Errorf("IsAPITestCase() = %v, want %v", got, tt.expect)
			}
		})
	}
}

func TestAPIRunnerExecuteGET(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("expected GET, got %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"message": "hello"})
	}))
	defer server.Close()

	runner := NewAPIRunnerService(1000)
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{Type: "api", Action: "api_get", URL: server.URL + "/test"},
			{Type: "assert", Action: "assert_contains", Value: "hello"},
		},
	}

	result, err := runner.ExecuteTestCase(context.Background(), tc, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Status != "passed" {
		t.Errorf("expected passed, got %s", result.Status)
	}
	if result.PassedSteps != 2 {
		t.Errorf("expected 2 passed steps, got %d", result.PassedSteps)
	}
}

func TestAPIRunnerExecutePOST(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Errorf("expected POST, got %s", r.Method)
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]interface{}{"id": 42, "title": "Test Issue"})
	}))
	defer server.Close()

	runner := NewAPIRunnerService(1000)
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{Type: "api", Action: "api_post", URL: server.URL + "/issues", Value: `{"title": "Test Issue"}`},
			{Type: "assert", Action: "assert_api", Description: "Assert POST ok() to be truthy"},
		},
	}

	result, err := runner.ExecuteTestCase(context.Background(), tc, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Status != "passed" {
		t.Errorf("expected passed, got %s. Steps: %+v", result.Status, result.StepResults)
	}
}

func TestAPIRunnerAssertStatusCodeFail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer server.Close()

	runner := NewAPIRunnerService(1000)
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{Type: "api", Action: "api_get", URL: server.URL + "/missing"},
			{Type: "assert", Action: "assert_api", Description: "Assert GET status to be 200", Value: "200"},
		},
	}

	result, err := runner.ExecuteTestCase(context.Background(), tc, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Status != "failed" {
		t.Errorf("expected failed, got %s", result.Status)
	}
}

func TestAPIRunnerResponseCapture(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Custom", "test-value")
		w.WriteHeader(200)
		w.Write([]byte(`{"items": [1, 2, 3]}`))
	}))
	defer server.Close()

	runner := NewAPIRunnerService(1000)
	var capturedSteps []map[string]interface{}
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{Type: "api", Action: "api_get", URL: server.URL + "/items"},
		},
	}

	_, err := runner.ExecuteTestCase(context.Background(), tc, func(step map[string]interface{}) {
		capturedSteps = append(capturedSteps, step)
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(capturedSteps) != 1 {
		t.Fatalf("expected 1 step result, got %d", len(capturedSteps))
	}

	resp, ok := capturedSteps[0]["response"].(map[string]interface{})
	if !ok {
		t.Fatal("expected response in step result")
	}
	if sc, ok := resp["status_code"].(int); !ok || sc != 200 {
		t.Errorf("expected status_code 200, got %v", resp["status_code"])
	}
}

func TestAPIRunnerWithHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(200)
		w.Write([]byte(`{"authenticated": true}`))
	}))
	defer server.Close()

	runner := NewAPIRunnerService(1000)
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{
				Type: "api", Action: "api_get", URL: server.URL + "/protected",
				Metadata: map[string]interface{}{
					"headers": map[string]interface{}{"Authorization": "Bearer test-token"},
				},
			},
			{Type: "assert", Action: "assert_contains", Value: "authenticated"},
		},
	}

	result, err := runner.ExecuteTestCase(context.Background(), tc, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Status != "passed" {
		t.Errorf("expected passed, got %s", result.Status)
	}
}

func TestAPIRunnerSkipsNonAPISteps(t *testing.T) {
	runner := NewAPIRunnerService(1000)
	tc := &models.TestCase{
		Steps: []models.TestStep{
			{Type: "navigate", Action: "navigate", URL: "https://example.com"},
			{Type: "click", Action: "click", Selector: "#btn"},
		},
	}

	var capturedSteps []map[string]interface{}
	result, err := runner.ExecuteTestCase(context.Background(), tc, func(step map[string]interface{}) {
		capturedSteps = append(capturedSteps, step)
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Status != "passed" {
		t.Errorf("expected passed (skipped steps), got %s", result.Status)
	}
	for _, s := range capturedSteps {
		if s["status"] != "skipped" {
			t.Errorf("expected skipped, got %v", s["status"])
		}
	}
}
