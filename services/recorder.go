package services

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// RecorderService handles browser action recording.
//
// The current implementation uses client-side JS injection to capture user
// events on a local Chrome session. Plan 03 Phase 2b introduces a seam
// (registry) so a future cloud-recording path can resolve a
// drivers.RecordableSession from the registry (e.g. Browserbase) and use the
// provider's native session-replay instead of JS injection. Existing
// recording flows are unchanged.
type RecorderService struct {
	browserbase *BrowserbaseService
	aiService   *AIService
	db          drivers.Storage
	registry    *drivers.Registry
	recordings  map[string]*RecordingSession
	mu          sync.RWMutex
}

// SetRegistry wires the driver registry post-construction.
func (r *RecorderService) SetRegistry(reg *drivers.Registry) {
	r.registry = reg
}

// RecordingSession represents an active recording session
type RecordingSession struct {
	SessionID string
	ProjectID string
	URL       string
	Events    []RecordedEvent
	EventChan chan RecordedEvent
	StartedAt time.Time
	StopChan  chan struct{}
}

// RecordedEvent represents a recorded browser event
type RecordedEvent struct {
	Type      string                 `json:"type"` // click, input, navigate, scroll
	Timestamp time.Time              `json:"timestamp"`
	Selector  string                 `json:"selector,omitempty"`
	Value     string                 `json:"value,omitempty"`
	URL       string                 `json:"url,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

// NewRecorderService creates a new recorder service
func NewRecorderService(bb *BrowserbaseService, ai *AIService, db drivers.Storage) *RecorderService {
	return &RecorderService{
		browserbase: bb,
		aiService:   ai,
		db:          db,
		recordings:  make(map[string]*RecordingSession),
	}
}

// StartRecording opens a visible Chrome browser, navigates to the URL,
// and injects JS_RECORDER_INIT to capture user clicks/types/selects/keypresses.
// The frontend polls PollRecordedActions to retrieve captured actions.
func (r *RecorderService) StartRecording(ctx context.Context, projectID, url string) (string, string, error) {
	// Always use a local (visible) browser for recording
	session, err := r.browserbase.CreateSessionWithType(ctx, "local")
	if err != nil {
		return "", "", fmt.Errorf("failed to create local browser session: %w", err)
	}

	// Inject the recorder script — persists across navigations
	if err := chromedp.Run(session.ChromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(JS_RECORDER_INIT).Do(ctx)
		return err
	})); err != nil {
		r.browserbase.StopSession(session.ID)
		return "", "", fmt.Errorf("failed to inject recorder script: %w", err)
	}
	fmt.Printf("✓ Recorder script injected for session %s\n", session.ID)

	// Navigate to the starting URL
	if err := chromedp.Run(session.ChromeCtx, chromedp.Navigate(url)); err != nil {
		r.browserbase.StopSession(session.ID)
		return "", "", fmt.Errorf("failed to navigate to %s: %w", url, err)
	}

	// Also evaluate the recorder init on the current page (since AddScriptToEvaluateOnNewDocument
	// only fires on subsequent navigations in some chromedp versions)
	chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_INIT, nil))

	recording := &RecordingSession{
		SessionID: session.ID,
		ProjectID: projectID,
		URL:       url,
		Events:    []RecordedEvent{},
		EventChan: make(chan RecordedEvent, 100),
		StartedAt: time.Now(),
		StopChan:  make(chan struct{}),
	}

	// Add initial navigate event
	recording.Events = append(recording.Events, RecordedEvent{
		Type:      "navigate",
		Timestamp: time.Now(),
		URL:       url,
	})

	r.mu.Lock()
	r.recordings[session.ID] = recording
	r.mu.Unlock()

	fmt.Printf("✓ Recording session started: %s → %s\n", session.ID, url)
	return session.ID, session.LiveViewURL, nil
}

// StartRecordingOnSession injects the recorder script into an existing browser session
// (e.g. one already open from step-by-step replay) so the user can record from the
// current page state without opening a new browser.
func (r *RecorderService) StartRecordingOnSession(ctx context.Context, sessionID, projectID string) error {
	session, found := r.browserbase.GetSession(sessionID)
	if !found || session == nil || session.ChromeCtx == nil {
		return fmt.Errorf("browser session not found or not available: %s", sessionID)
	}

	// Inject the recorder script so it persists across navigations
	if err := chromedp.Run(session.ChromeCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(JS_RECORDER_INIT).Do(ctx)
		return err
	})); err != nil {
		return fmt.Errorf("failed to inject recorder script: %w", err)
	}

	// Also evaluate on the current page immediately
	chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_INIT, nil))

	// Get current page URL
	var currentURL string
	_ = chromedp.Run(session.ChromeCtx, chromedp.Evaluate(`window.location.href`, &currentURL))

	recording := &RecordingSession{
		SessionID:   sessionID,
		ProjectID:   projectID,
		URL:         currentURL,
		Events:      []RecordedEvent{},
		EventChan:   make(chan RecordedEvent, 100),
		StartedAt:   time.Now(),
		StopChan:    make(chan struct{}),
	}

	r.mu.Lock()
	r.recordings[sessionID] = recording
	r.mu.Unlock()

	fmt.Printf("✓ Recording started on existing session: %s (page: %s)\n", sessionID, currentURL)
	return nil
}

// StopRecordingOnly stops the recording on a session but does NOT close the browser session.
// Used when recording was started on an existing replay session that should remain open.
func (r *RecorderService) StopRecordingOnly(sessionID string) ([]models.TestStep, error) {
	r.mu.Lock()
	recording, ok := r.recordings[sessionID]
	if !ok {
		r.mu.Unlock()
		return nil, fmt.Errorf("recording session not found")
	}
	delete(r.recordings, sessionID)
	r.mu.Unlock()

	// Deactivate the recorder in the browser but keep session alive
	session, found := r.browserbase.GetSession(sessionID)
	if found && session != nil && session.ChromeCtx != nil {
		chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_STOP, nil))
		// Final poll to capture any remaining actions
		var raw string
		if err := chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_POLL, &raw)); err == nil {
			var jsActions []struct {
				Action      string `json:"action"`
				Selector    string `json:"selector"`
				Target      string `json:"target"`
				Value       string `json:"value"`
				Description string `json:"description"`
				Timestamp   int64  `json:"timestamp"`
			}
			if json.Unmarshal([]byte(raw), &jsActions) == nil {
				for _, a := range jsActions {
					recording.Events = append(recording.Events, RecordedEvent{
						Type:      a.Action,
						Selector:  a.Selector,
						Value:     a.Value,
						URL:       a.Target,
						Timestamp: time.UnixMilli(a.Timestamp),
						Metadata:  map[string]interface{}{"description": a.Description, "target": a.Target},
					})
				}
			}
		}
	}

	select {
	case <-recording.StopChan:
	default:
		close(recording.StopChan)
	}

	// NOTE: Do NOT stop the browser session — it belongs to the step-by-step replay

	steps := r.eventsToSteps(recording.Events)
	fmt.Printf("✓ Recording stopped (session kept alive): %s — %d steps captured\n", sessionID, len(steps))
	return steps, nil
}

// PollRecordedActions evaluates JS_RECORDER_POLL in the browser to drain the
// captured-actions queue and returns them as RecordedEvent structs.
func (r *RecorderService) PollRecordedActions(sessionID string) ([]RecordedEvent, error) {
	r.mu.RLock()
	recording, ok := r.recordings[sessionID]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("recording session not found: %s", sessionID)
	}

	// Look up the browser session
	session, found := r.browserbase.GetSession(sessionID)
	if !found || session == nil || session.ChromeCtx == nil {
		return nil, fmt.Errorf("browser session not available: %s", sessionID)
	}

	var raw string
	if err := chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_POLL, &raw)); err != nil {
		return nil, fmt.Errorf("failed to poll recorded actions: %w", err)
	}

	var jsActions []struct {
		Action      string `json:"action"`
		Selector    string `json:"selector"`
		Target      string `json:"target"`
		Value       string `json:"value"`
		Description string `json:"description"`
		Timestamp   int64  `json:"timestamp"`
	}
	if err := json.Unmarshal([]byte(raw), &jsActions); err != nil {
		return nil, fmt.Errorf("failed to parse recorded actions: %w", err)
	}

	if len(jsActions) == 0 {
		return nil, nil
	}

	var events []RecordedEvent
	for _, a := range jsActions {
		ev := RecordedEvent{
			Type:      a.Action,
			Selector:  a.Selector,
			Value:     a.Value,
			URL:       a.Target,
			Timestamp: time.UnixMilli(a.Timestamp),
			Metadata: map[string]interface{}{
				"description": a.Description,
				"target":      a.Target,
			},
		}
		events = append(events, ev)
		recording.Events = append(recording.Events, ev)
	}

	fmt.Printf("📹 Polled %d recorded actions from session %s\n", len(events), sessionID)
	return events, nil
}

// StopRecording stops a recording session and returns all recorded steps
func (r *RecorderService) StopRecording(sessionID string) ([]models.TestStep, error) {
	r.mu.Lock()
	recording, ok := r.recordings[sessionID]
	if !ok {
		r.mu.Unlock()
		return nil, fmt.Errorf("recording session not found")
	}
	delete(r.recordings, sessionID)
	r.mu.Unlock()

	// Deactivate the recorder in the browser
	session, found := r.browserbase.GetSession(sessionID)
	if found && session != nil && session.ChromeCtx != nil {
		chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_STOP, nil))
		// Final poll to capture any remaining actions
		var raw string
		if err := chromedp.Run(session.ChromeCtx, chromedp.Evaluate(JS_RECORDER_POLL, &raw)); err == nil {
			var jsActions []struct {
				Action      string `json:"action"`
				Selector    string `json:"selector"`
				Target      string `json:"target"`
				Value       string `json:"value"`
				Description string `json:"description"`
				Timestamp   int64  `json:"timestamp"`
			}
			if json.Unmarshal([]byte(raw), &jsActions) == nil {
				for _, a := range jsActions {
					recording.Events = append(recording.Events, RecordedEvent{
						Type:      a.Action,
						Selector:  a.Selector,
						Value:     a.Value,
						URL:       a.Target,
						Timestamp: time.UnixMilli(a.Timestamp),
						Metadata:  map[string]interface{}{"description": a.Description, "target": a.Target},
					})
				}
			}
		}
	}

	// Signal stop (for any goroutines waiting)
	select {
	case <-recording.StopChan:
	default:
		close(recording.StopChan)
	}

	// Stop browser session
	r.browserbase.StopSession(sessionID)

	// Convert events to test steps
	steps := r.eventsToSteps(recording.Events)
	fmt.Printf("✓ Recording stopped: %s — %d steps captured\n", sessionID, len(steps))
	return steps, nil
}

func (r *RecorderService) eventsToSteps(events []RecordedEvent) []models.TestStep {
	var steps []models.TestStep

	for i, event := range events {
		desc := ""
		if event.Metadata != nil {
			if d, ok := event.Metadata["description"].(string); ok && d != "" {
				desc = d
			}
		}

		step := models.TestStep{
			StepNumber: i + 1,
			Type:       event.Type,
			Action:     event.Type,
			Selector:   event.Selector,
			Value:      event.Value,
		}

		switch event.Type {
		case "navigate":
			step.URL = event.URL
			if desc == "" {
				desc = fmt.Sprintf("Navigate to %s", event.URL)
			}
		case "click":
			if desc == "" {
				desc = fmt.Sprintf("Click on %s", event.Selector)
			}
		case "type":
			step.Type = "type"
			if desc == "" {
				desc = fmt.Sprintf("Type '%s' in %s", event.Value, event.Selector)
			}
		case "select":
			if desc == "" {
				desc = fmt.Sprintf("Select '%s' in %s", event.Value, event.Selector)
			}
		case "press_key":
			if desc == "" {
				desc = fmt.Sprintf("Press %s key", event.Value)
			}
		}

		step.Description = desc
		steps = append(steps, step)
	}

	return steps
}

// GetEventChannel returns the event channel for SSE streaming
func (r *RecorderService) GetEventChannel(sessionID string) (<-chan RecordedEvent, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	recording, ok := r.recordings[sessionID]
	if !ok {
		return nil, fmt.Errorf("recording session not found")
	}

	return recording.EventChan, nil
}

// GetRecording returns a recording session
func (r *RecorderService) GetRecording(sessionID string) (*RecordingSession, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	recording, ok := r.recordings[sessionID]
	return recording, ok
}
