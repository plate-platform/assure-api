package importer

import (
	"fmt"
	"time"
)

// PipelineStageResult holds timing and outcome for a single pipeline stage.
type PipelineStageResult struct {
	Name     string         `json:"name"`
	Duration time.Duration  `json:"duration_ms"`
	Status   string         `json:"status"` // "success", "warning", "error", "skipped"
	Error    string         `json:"error,omitempty"`
	Metrics  map[string]int `json:"metrics,omitempty"` // key counts from this stage
}

// PipelineTrace records the full execution trace of an import pipeline run.
type PipelineTrace struct {
	StartTime     time.Time             `json:"start_time"`
	EndTime       time.Time             `json:"end_time"`
	TotalDuration time.Duration         `json:"total_duration_ms"`
	Stages        []PipelineStageResult `json:"stages"`
	Version       string                `json:"version"`
	RepoURL       string                `json:"repo_url,omitempty"`
}

// PipelineVersion is the current import pipeline version.
// Bump this when the pipeline logic changes significantly.
const PipelineVersion = "2.0.0"

// stageTimer is a utility for timing pipeline stages.
type stageTimer struct {
	name  string
	start time.Time
}

func startStage(name string) *stageTimer {
	fmt.Printf("[pipeline] %s...\n", name)
	return &stageTimer{name: name, start: time.Now()}
}

func (st *stageTimer) success(metrics map[string]int) PipelineStageResult {
	d := time.Since(st.start)
	fmt.Printf("[pipeline]   → completed in %dms\n", d.Milliseconds())
	return PipelineStageResult{
		Name:     st.name,
		Duration: d,
		Status:   "success",
		Metrics:  metrics,
	}
}

func (st *stageTimer) warning(msg string, metrics map[string]int) PipelineStageResult {
	d := time.Since(st.start)
	return PipelineStageResult{
		Name:     st.name,
		Duration: d,
		Status:   "warning",
		Error:    msg,
		Metrics:  metrics,
	}
}

func (st *stageTimer) failed(err error) PipelineStageResult {
	d := time.Since(st.start)
	return PipelineStageResult{
		Name:     st.name,
		Duration: d,
		Status:   "error",
		Error:    err.Error(),
	}
}

func (st *stageTimer) skipped(reason string) PipelineStageResult {
	return PipelineStageResult{
		Name:     st.name,
		Duration: 0,
		Status:   "skipped",
		Error:    reason,
	}
}
