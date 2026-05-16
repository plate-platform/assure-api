package drivers

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// ErrUnsupported is returned by AIProvider methods when the underlying model
// cannot satisfy the request (e.g. text-only model asked to analyze an image).
var ErrUnsupported = errors.New("drivers: operation not supported by provider")

// ErrNotFound is returned when a registry lookup misses.
var ErrNotFound = errors.New("drivers: not registered")

// Registry holds the BrowserDriver and AIProvider instances composed at server
// startup. The OSS binary registers only "local" browser and no AI providers;
// the enterprise binary registers Browserbase + OpenAI/Anthropic/Gemini on top
// of the same registry.
//
// All methods are safe for concurrent use.
type Registry struct {
	mu       sync.RWMutex
	browsers map[string]BrowserDriver
	ai       map[string]AIProvider
	// defaultBrowser is consulted by Browser("") — first registered wins
	// unless explicitly overridden via SetDefaultBrowser.
	defaultBrowser string
	defaultAI      string
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{
		browsers: make(map[string]BrowserDriver),
		ai:       make(map[string]AIProvider),
	}
}

// RegisterBrowser adds a BrowserDriver. The first driver registered becomes
// the default; later registrations do not displace it unless SetDefaultBrowser
// is called explicitly. Re-registering the same name panics — callers should
// register exactly once per process.
func (r *Registry) RegisterBrowser(d BrowserDriver) {
	if d == nil {
		panic("drivers: RegisterBrowser called with nil driver")
	}
	name := d.Name()
	if name == "" {
		panic("drivers: BrowserDriver.Name() returned empty string")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.browsers[name]; exists {
		panic(fmt.Sprintf("drivers: BrowserDriver %q already registered", name))
	}
	r.browsers[name] = d
	if r.defaultBrowser == "" {
		r.defaultBrowser = name
	}
}

// RegisterAI adds an AIProvider. Same semantics as RegisterBrowser.
func (r *Registry) RegisterAI(p AIProvider) {
	if p == nil {
		panic("drivers: RegisterAI called with nil provider")
	}
	name := p.Name()
	if name == "" {
		panic("drivers: AIProvider.Name() returned empty string")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.ai[name]; exists {
		panic(fmt.Sprintf("drivers: AIProvider %q already registered", name))
	}
	r.ai[name] = p
	if r.defaultAI == "" {
		r.defaultAI = name
	}
}

// Browser returns the named driver, or the default when name is empty.
// Returns ErrNotFound if no driver matches.
func (r *Registry) Browser(name string) (BrowserDriver, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if name == "" {
		name = r.defaultBrowser
	}
	d, ok := r.browsers[name]
	if !ok {
		return nil, fmt.Errorf("%w: browser %q", ErrNotFound, name)
	}
	return d, nil
}

// AI returns the named provider, or the default when name is empty.
func (r *Registry) AI(name string) (AIProvider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if name == "" {
		name = r.defaultAI
	}
	p, ok := r.ai[name]
	if !ok {
		return nil, fmt.Errorf("%w: ai provider %q", ErrNotFound, name)
	}
	return p, nil
}

// Browsers returns all registered browser drivers, ordered by name.
func (r *Registry) Browsers() []BrowserDriver {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.browsers))
	for n := range r.browsers {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]BrowserDriver, 0, len(names))
	for _, n := range names {
		out = append(out, r.browsers[n])
	}
	return out
}

// AIProviders returns all registered AI providers, ordered by name.
func (r *Registry) AIProviders() []AIProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.ai))
	for n := range r.ai {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]AIProvider, 0, len(names))
	for _, n := range names {
		out = append(out, r.ai[n])
	}
	return out
}

// HasAI reports whether any AI provider is registered. The OSS binary returns
// false; this gates AI-driven features and the /api/v1/ai/* routes.
func (r *Registry) HasAI() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.ai) > 0
}

// SetDefaultBrowser overrides which driver Browser("") returns. The named
// driver must already be registered.
func (r *Registry) SetDefaultBrowser(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.browsers[name]; !ok {
		return fmt.Errorf("%w: browser %q", ErrNotFound, name)
	}
	r.defaultBrowser = name
	return nil
}

// SetDefaultAI overrides which provider AI("") returns.
func (r *Registry) SetDefaultAI(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.ai[name]; !ok {
		return fmt.Errorf("%w: ai provider %q", ErrNotFound, name)
	}
	r.defaultAI = name
	return nil
}
