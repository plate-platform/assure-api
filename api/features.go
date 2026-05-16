package api

import "context"

type FeaturesResponse struct {
	Body struct {
		Service   string          `json:"service"`
		Tier      string          `json:"tier"`
		Version   string          `json:"version"`
		Features  map[string]bool `json:"features"`
		Providers []string        `json:"providers"`
	}
}

// HumaGetFeatures reports which capabilities the running binary advertises.
// Plan 03 Phase 2b switched this from hard-coded flags to live state derived
// from the drivers.Registry so an enterprise binary that has registered cloud
// browser + AI providers correctly surfaces those features.
func (s *Server) HumaGetFeatures(ctx context.Context, input *struct{}) (*FeaturesResponse, error) {
	resp := &FeaturesResponse{}
	resp.Body.Service = "assure"
	resp.Body.Version = "1.0.0"

	cloudBrowser := false
	hasRecording := false
	providers := []string{}
	hasAI := false

	if s.services != nil && s.services.Drivers != nil {
		for _, b := range s.services.Drivers.Browsers() {
			providers = append(providers, b.Name())
			caps := b.Capabilities()
			if b.Name() != "local" {
				cloudBrowser = true
			}
			if caps.SupportsRecording {
				hasRecording = true
			}
		}
		for _, p := range s.services.Drivers.AIProviders() {
			providers = append(providers, p.Name())
		}
		hasAI = s.services.Drivers.HasAI()
	} else {
		// Fallback for early bootstrap or test harnesses that haven't built
		// the registry yet — match the pre-Phase-2b shape.
		providers = []string{"local"}
	}

	// Tier inference: any cloud driver or AI provider means an enterprise-
	// flavoured binary. OSS-only registers just the local browser.
	tier := "oss"
	if cloudBrowser || hasAI {
		tier = "enterprise"
	}
	resp.Body.Tier = tier
	resp.Body.Features = map[string]bool{
		"test_runner":   true,
		"playwright":    true,
		"cloud_browser": cloudBrowser,
		"ai_generation": hasAI,
		"self_healing":  hasAI, // self-healing depends on AI today
		"recording":     hasRecording,
	}
	resp.Body.Providers = providers
	return resp, nil
}
