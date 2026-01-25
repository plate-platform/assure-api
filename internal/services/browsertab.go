package services

import (
	"context"
	"fmt"

	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// TabInfo represents a browser tab
type TabInfo struct {
	TargetID string
	Title    string
	URL      string
	Type     string
}

// GetOpenTabs returns a list of all open page targets
func (s *BrowserbaseService) GetOpenTabs(ctx context.Context) ([]TabInfo, error) {
	targets, err := chromedp.Targets(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list targets: %w", err)
	}

	var tabs []TabInfo
	for _, t := range targets {
		if t.Type == "page" && t.URL != "about:blank" {
			tabs = append(tabs, TabInfo{
				TargetID: string(t.TargetID),
				Title:    t.Title,
				URL:      t.URL,
				Type:     t.Type,
			})
		}
	}
	return tabs, nil
}

// SwitchToTab switches the session context to the specified target ID
func (s *BrowserbaseService) SwitchToTab(session *BrowserSession, targetID string) error {
	newCtx, _ := chromedp.NewContext(session.ChromeCtx, chromedp.WithTargetID(target.ID(targetID)))
	session.ChromeCtx = newCtx
	return nil
}
