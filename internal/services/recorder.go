package services

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/internal/database"
	"github.com/plate-platform/assure-api/internal/models"
)

// RecorderService handles browser action recording
type RecorderService struct {
	browserbase *BrowserbaseService
	aiService   *AIService
	db          *database.SupabaseClient
	recordings  map[string]*RecordingSession
	mu          sync.RWMutex
}

// RecordingSession represents an active recording session
type RecordingSession struct {
	SessionID   string
	ProjectID   string
	URL         string
	Events      []RecordedEvent
	EventChan   chan RecordedEvent
	StartedAt   time.Time
	StopChan    chan struct{}
}

// RecordedEvent represents a recorded browser event
type RecordedEvent struct {
	Type      string                 `json:"type"`      // click, input, navigate, scroll
	Timestamp time.Time              `json:"timestamp"`
	Selector  string                 `json:"selector,omitempty"`
	Value     string                 `json:"value,omitempty"`
	URL       string                 `json:"url,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

// NewRecorderService creates a new recorder service
func NewRecorderService(bb *BrowserbaseService, ai *AIService, db *database.SupabaseClient) *RecorderService {
	return &RecorderService{
		browserbase: bb,
		aiService:   ai,
		db:          db,
		recordings:  make(map[string]*RecordingSession),
	}
}

// StartRecording starts a new recording session
func (r *RecorderService) StartRecording(ctx context.Context, projectID, url string) (string, string, error) {
	// Create browser session
	session, err := r.browserbase.CreateSession(ctx)
	if err != nil {
		return "", "", fmt.Errorf("failed to create browser session: %w", err)
	}

	// Connect to browser
	if err := r.browserbase.ConnectToSession(ctx, session); err != nil {
		r.browserbase.StopSession(session.ID)
		return "", "", fmt.Errorf("failed to connect to browser: %w", err)
	}

	// Navigate to URL
	if err := chromedp.Run(session.ChromeCtx, chromedp.Navigate(url)); err != nil {
		r.browserbase.StopSession(session.ID)
		return "", "", fmt.Errorf("failed to navigate: %w", err)
	}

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

	// Start listening for events (simplified - in production would use CDP events)
	go r.listenForEvents(session, recording)

	return session.ID, session.LiveViewURL, nil
}

func (r *RecorderService) listenForEvents(session *BrowserSession, recording *RecordingSession) {
	// Enable page lifecycle events
	chromedp.Run(session.ChromeCtx, page.Enable())

	// In a full implementation, we would:
	// 1. Inject a JavaScript snippet to capture DOM events
	// 2. Use CDP to listen for network/navigation events
	// 3. Process and store events

	<-recording.StopChan
}

// StopRecording stops a recording session and returns recorded steps
func (r *RecorderService) StopRecording(sessionID string) ([]models.TestStep, error) {
	r.mu.Lock()
	recording, ok := r.recordings[sessionID]
	if !ok {
		r.mu.Unlock()
		return nil, fmt.Errorf("recording session not found")
	}
	delete(r.recordings, sessionID)
	r.mu.Unlock()

	// Signal stop
	close(recording.StopChan)

	// Stop browser session
	r.browserbase.StopSession(sessionID)

	// Convert events to test steps
	steps := r.eventsToSteps(recording.Events)

	return steps, nil
}

func (r *RecorderService) eventsToSteps(events []RecordedEvent) []models.TestStep {
	var steps []models.TestStep

	for _, event := range events {
		step := models.TestStep{
			Type: event.Type,
		}

		switch event.Type {
		case "navigate":
			step.URL = event.URL
			step.Description = fmt.Sprintf("Navigate to %s", event.URL)
		case "click":
			step.Selector = event.Selector
			step.Description = fmt.Sprintf("Click on %s", event.Selector)
		case "input", "fill":
			step.Type = "fill"
			step.Selector = event.Selector
			step.Value = event.Value
			step.Description = fmt.Sprintf("Enter '%s' in %s", event.Value, event.Selector)
		}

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
