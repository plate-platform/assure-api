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

func (s *Server) HumaGetFeatures(ctx context.Context, input *struct{}) (*FeaturesResponse, error) {
	resp := &FeaturesResponse{}
	resp.Body.Service = "assure"
	resp.Body.Tier = "oss"
	resp.Body.Version = "1.0.0"
	resp.Body.Features = map[string]bool{
		"test_runner":    true,
		"playwright":     true,
		"cloud_browser":  false,
		"ai_generation":  false,
		"self_healing":   false,
	}
	resp.Body.Providers = []string{"local"}
	return resp, nil
}
