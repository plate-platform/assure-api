package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/internal/models"
)

// RobustClickService implements the 4-tier fallback strategy for clicks
type RobustClickService struct {
	strategies []models.ClickStrategy
}

// NewRobustClickService creates a new robust click service
func NewRobustClickService() *RobustClickService {
	strategies := []models.ClickStrategy{
		{Type: "sandwich", Priority: 1, Enabled: true, Name: "Sandwich Strategy", Description: "Robust sandwich strategy: JS Interaction + Hardware Click"},
		{Type: "standard", Priority: 2, Enabled: true, Name: "Standard Click", Description: "Standard ChromeDP click action"},
		{Type: "search", Priority: 3, Enabled: true, Name: "Fuzzy Search Click", Description: "Find element by fuzzy text matching and click"},
		{Type: "javascript", Priority: 4, Enabled: true, Name: "JavaScript Injection", Description: "Bypass overlays using JavaScript to trigger click events"},
		{Type: "text_spatial", Priority: 5, Enabled: true, Name: "Text-Based Spatial Search", Description: "Find element by visible text and spatial position"},
	}

	return &RobustClickService{
		strategies: strategies,
	}
}

// AttemptClick tries to click an element using the 4-tier fallback strategy
func (r *RobustClickService) AttemptClick(ctx context.Context, target, selector, clickType string, config *models.FeatureToggleConfig) (models.ClickResult, error) {
	var results []models.ClickResult
	var lastError error

	// If robust click is disabled, only try standard click
	enabledStrategies := r.strategies
	if config != nil && !config.RobustClickEnabled {
		enabledStrategies = []models.ClickStrategy{r.strategies[0]} // Only standard click
	}

	// First, get debug statistics about the element
	debugStats, err := r.GetElementDebugStats(ctx, selector)
	if err == nil && debugStats != nil {
		fmt.Printf("🔍 Element Debug Stats: Found=%d, Visible=%d, Interactable=%d\n",
			debugStats.TotalFound, debugStats.VisibleCount, debugStats.InteractableCount)
	} else {
		fmt.Printf("⚠️  Could not get element debug stats: %v\n", err)
	}

	for _, strategy := range enabledStrategies {
		if !strategy.Enabled {
			continue
		}

		fmt.Printf("Attempting click with strategy: %s for target: %s\n", strategy.Name, target)

		result := models.ClickResult{
			Strategy:    strategy,
			AttemptTime: time.Now(),
		}

		// Wrap each strategy in a short timeout so missing elements don't starve the fallback chain
		strategyCtx, strategyCancel := context.WithTimeout(ctx, 3*time.Second)

		var err error
		switch strategy.Type {
		case "sandwich":
			err = r.sandwichClick(strategyCtx, selector, target, clickType, &result)
		case "standard":
			err = r.standardClick(strategyCtx, selector, &result)
		case "search":
			err = r.fuzzySearchClick(strategyCtx, target, selector, &result)
		case "javascript":
			err = r.javascriptClick(strategyCtx, selector, target, &result)
		case "text_spatial":
			err = r.textSpatialClick(strategyCtx, target, &result)
		}

		strategyCancel()

		result.Success = (err == nil)
		if err != nil {
			result.Error = err.Error()
			lastError = err
			fmt.Printf("⚠️  Strategy '%s' failed: %s\n", strategy.Name, err.Error())
		} else {
			result.FallbackUsed = len(results) > 0 // If we used previous strategies
			results = append(results, result)
			return result, nil // Success - return immediately
		}

		results = append(results, result)
	}

	// All strategies failed
	if len(results) > 0 {
		return results[len(results)-1], fmt.Errorf("all click strategies failed: %v", lastError)
	}

	return models.ClickResult{}, fmt.Errorf("no click strategies available")
}

// ElementDebugStats contains debug information about elements
type ElementDebugStats struct {
	TotalFound        int                `json:"total_found"`
	VisibleCount      int                `json:"visible_count"`
	InteractableCount int                `json:"interactable_count"`
	Elements          []ElementDebugInfo `json:"elements"`
	Selector          string             `json:"selector"`
	Timestamp         time.Time          `json:"timestamp"`
}

// ElementDebugInfo contains debug info for a single element
type ElementDebugInfo struct {
	Index         int     `json:"index"`
	Visible       bool    `json:"visible"`
	Interactable  bool    `json:"interactable"`
	Width         float64 `json:"width"`
	Height        float64 `json:"height"`
	Display       string  `json:"display"`
	Visibility    string  `json:"visibility"`
	PointerEvents string  `json:"pointer_events"`
	Disabled      bool    `json:"disabled"`
	AriaDisabled  bool    `json:"aria_disabled"`
	TagName       string  `json:"tag_name"`
	Text          string  `json:"text"`
}

// GetElementDebugStats returns comprehensive debug information about elements
func (r *RobustClickService) GetElementDebugStats(ctx context.Context, selector string) (*ElementDebugStats, error) {
	selectorJSON, _ := json.Marshal(selector)
	jsScript := fmt.Sprintf(`
		(function() {
			const selector = %s;
			let elements = [];
			
			// Find all matching elements
			try {
				if (selector.startsWith('//')) {
					const result = document.evaluate(selector, document, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
					for (let i = 0; i < result.snapshotLength; i++) {
						elements.push(result.snapshotItem(i));
					}
				} else {
					elements = Array.from(document.querySelectorAll(selector));
				}
			} catch (e) {
				return { error: 'Selector error: ' + e.message };
			}
			
			let visibleCount = 0;
			let interactableCount = 0;
			const elementsInfo = [];
			
			elements.forEach((el, index) => {
				const rect = el.getBoundingClientRect();
				const styles = window.getComputedStyle(el);
				
				// Check visibility
				const isVisible = (
					rect.width > 0 && 
					rect.height > 0 && 
					styles.display !== 'none' && 
					styles.visibility !== 'hidden' &&
					styles.opacity !== '0'
				);
				
				if (isVisible) visibleCount++;
				
				// Check interactability
				const isInteractable = (
					isVisible &&
					styles.pointerEvents !== 'none' &&
					!el.disabled &&
					el.getAttribute('aria-disabled') !== 'true'
				);
				
				if (isInteractable) interactableCount++;
				
				elementsInfo.push({
					index: index,
					visible: isVisible,
					interactable: isInteractable,
					width: rect.width,
					height: rect.height,
					display: styles.display,
					visibility: styles.visibility,
					pointer_events: styles.pointerEvents,
					disabled: el.disabled || false,
					aria_disabled: el.getAttribute('aria-disabled') === 'true',
					tag_name: el.tagName.toLowerCase(),
					text: (el.innerText || el.textContent || '').substring(0, 50)
				});
			});
			
			return {
				total_found: elements.length,
				visible_count: visibleCount,
				interactable_count: interactableCount,
				elements: elementsInfo,
				timestamp: Date.now()
			};
		})();
	`, string(selectorJSON))

	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(jsScript, &result)); err != nil {
		return nil, fmt.Errorf("debug stats script failed: %w", err)
	}

	if errMsg, ok := result["error"].(string); ok && errMsg != "" {
		return nil, fmt.Errorf("%s", errMsg)
	}

	stats := &ElementDebugStats{
		Selector:  selector,
		Timestamp: time.Now(),
	}

	if totalFound, ok := result["total_found"].(float64); ok {
		stats.TotalFound = int(totalFound)
	}
	if visibleCount, ok := result["visible_count"].(float64); ok {
		stats.VisibleCount = int(visibleCount)
	}
	if interactableCount, ok := result["interactable_count"].(float64); ok {
		stats.InteractableCount = int(interactableCount)
	}

	// Parse elements array
	if elementsData, ok := result["elements"].([]interface{}); ok {
		for _, elemData := range elementsData {
			if elem, ok := elemData.(map[string]interface{}); ok {
				debugInfo := ElementDebugInfo{}
				if index, ok := elem["index"].(float64); ok {
					debugInfo.Index = int(index)
				}
				if visible, ok := elem["visible"].(bool); ok {
					debugInfo.Visible = visible
				}
				if interactable, ok := elem["interactable"].(bool); ok {
					debugInfo.Interactable = interactable
				}
				if width, ok := elem["width"].(float64); ok {
					debugInfo.Width = width
				}
				if height, ok := elem["height"].(float64); ok {
					debugInfo.Height = height
				}
				if display, ok := elem["display"].(string); ok {
					debugInfo.Display = display
				}
				if visibility, ok := elem["visibility"].(string); ok {
					debugInfo.Visibility = visibility
				}
				if pointerEvents, ok := elem["pointer_events"].(string); ok {
					debugInfo.PointerEvents = pointerEvents
				}
				if disabled, ok := elem["disabled"].(bool); ok {
					debugInfo.Disabled = disabled
				}
				if ariaDisabled, ok := elem["aria_disabled"].(bool); ok {
					debugInfo.AriaDisabled = ariaDisabled
				}
				if tagName, ok := elem["tag_name"].(string); ok {
					debugInfo.TagName = tagName
				}
				if text, ok := elem["text"].(string); ok {
					debugInfo.Text = text
				}
				stats.Elements = append(stats.Elements, debugInfo)
			}
		}
	}

	return stats, nil
}

// standardClick performs a standard ChromeDP click with comprehensive validation
func (r *RobustClickService) standardClick(ctx context.Context, selector string, result *models.ClickResult) error {
	result.Selector = selector

	// First, validate element with comprehensive checks
	validationResult, err := r.validateElementInteractability(ctx, selector)
	if err != nil {
		return fmt.Errorf("element validation failed: %w", err)
	}

	// Store validation details in result
	result.Element = models.ElementInfo{
		Visible:   validationResult.Visible,
		Clickable: validationResult.Interactable,
	}

	if !validationResult.Visible {
		return fmt.Errorf("element is not visible (width: %v, height: %v, display: %s, visibility: %s)",
			validationResult.Width, validationResult.Height, validationResult.Display, validationResult.Visibility)
	}

	if !validationResult.Interactable {
		return fmt.Errorf("element is not interactable (pointer-events: %s, disabled: %v, aria-disabled: %v)",
			validationResult.PointerEvents, validationResult.Disabled, validationResult.AriaDisabled)
	}

	// For SPAs (React/Vue/Angular), synthetic JS clicks are often the most reliable way
	// to trigger the exact event listener attached to the element directly, bypassing any overlay issues.
	selectorJSON, _ := json.Marshal(selector)
	jsScript := fmt.Sprintf(`
		(function() {
			try {
				let el = null;
				const sel = %[1]s;
				if (sel.startsWith('//')) {
					el = document.evaluate(sel, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue;
				} else {
					el = document.querySelector(sel);
				}
				if (el) {
					el.click();
					return "success";
				}
				return "element not found";
			} catch(e) {
				return e.message;
			}
		})();
	`, string(selectorJSON))

	var jsResult string
	err = chromedp.Run(ctx, chromedp.Evaluate(jsScript, &jsResult))
	if err == nil && jsResult == "success" {
		fmt.Printf("✅ Standard click (JS .click()) succeeded for: %s\n", selector)
		return nil
	}

	fmt.Printf("⚠️ JS click failed (%v, %v), falling back to CDP click...\n", err, jsResult)

	// Try CSS selector first
	if !strings.HasPrefix(selector, "//") {
		err := chromedp.Run(ctx, chromedp.Click(selector))
		if err == nil {
			return nil
		}
	}

	// Try XPath if selector starts with //
	if strings.HasPrefix(selector, "//") {
		err := chromedp.Run(ctx, chromedp.Click(selector, chromedp.BySearch))
		if err == nil {
			return nil
		}
	}

	return fmt.Errorf("standard click failed for selector: %s", selector)
}

// ElementValidationResult contains comprehensive element validation data
type ElementValidationResult struct {
	Found             int     `json:"found"`
	Visible           bool    `json:"visible"`
	Interactable      bool    `json:"interactable"`
	Width             float64 `json:"width"`
	Height            float64 `json:"height"`
	Display           string  `json:"display"`
	Visibility        string  `json:"visibility"`
	PointerEvents     string  `json:"pointer_events"`
	Disabled          bool    `json:"disabled"`
	AriaDisabled      bool    `json:"aria_disabled"`
	VisibleCount      int     `json:"visible_count"`
	InteractableCount int     `json:"interactable_count"`
}

// validateElementInteractability performs comprehensive element validation
func (r *RobustClickService) validateElementInteractability(ctx context.Context, selector string) (*ElementValidationResult, error) {
	// JavaScript to comprehensively validate element
	selectorJSON, _ := json.Marshal(selector)
	jsScript := fmt.Sprintf(`
		(function() {
			const selector = %s;
			let elements = [];
			
			// Find all matching elements
			try {
				if (selector.startsWith('//')) {
					const result = document.evaluate(selector, document, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
					for (let i = 0; i < result.snapshotLength; i++) {
						elements.push(result.snapshotItem(i));
					}
				} else {
					elements = Array.from(document.querySelectorAll(selector));
				}
			} catch (e) {
				return { error: 'Selector error: ' + e.message };
			}
			
			if (elements.length === 0) {
				return { found: 0, visible: false, interactable: false, error: 'No elements found' };
			}
			
			// Check visibility and interactability for all elements
			let visibleCount = 0;
			let interactableCount = 0;
			let firstVisible = null;
			
			for (const el of elements) {
				const rect = el.getBoundingClientRect();
				const styles = window.getComputedStyle(el);
				
				// Check visibility (width, height, display, visibility)
				const isVisible = (
					rect.width > 0 && 
					rect.height > 0 && 
					styles.display !== 'none' && 
					styles.visibility !== 'hidden' &&
					styles.opacity !== '0'
				);
				
				if (isVisible) {
					visibleCount++;
					
					// Check interactability (pointer-events, disabled, aria-disabled)
					const isInteractable = (
						styles.pointerEvents !== 'none' &&
						!el.disabled &&
						el.getAttribute('aria-disabled') !== 'true'
					);
					
					if (isInteractable) {
						interactableCount++;
						if (!firstVisible) {
							firstVisible = {
								element: el,
								rect: rect,
								styles: styles
							};
						}
					}
				}
			}
			
			// Return data for FIRST VISIBLE and INTERACTABLE element
			if (firstVisible) {
				return {
					found: elements.length,
					visible: true,
					interactable: true,
					width: firstVisible.rect.width,
					height: firstVisible.rect.height,
					display: firstVisible.styles.display,
					visibility: firstVisible.styles.visibility,
					pointer_events: firstVisible.styles.pointerEvents,
					disabled: firstVisible.element.disabled || false,
					aria_disabled: firstVisible.element.getAttribute('aria-disabled') === 'true',
					visible_count: visibleCount,
					interactable_count: interactableCount
				};
			}
			
			// Return info about what was found even if not interactable
			return {
				found: elements.length,
				visible: visibleCount > 0,
				interactable: false,
				visible_count: visibleCount,
				interactable_count: interactableCount,
				error: 'No visible and interactable elements found'
			};
		})();
	`, string(selectorJSON))

	var result map[string]interface{}
	if err := chromedp.Run(ctx, chromedp.Evaluate(jsScript, &result)); err != nil {
		return nil, fmt.Errorf("validation script failed: %w", err)
	}

	// Check for error in result
	if errMsg, ok := result["error"].(string); ok && errMsg != "" {
		return nil, fmt.Errorf("%s", errMsg)
	}

	// Parse result
	validation := &ElementValidationResult{
		Found:             int(result["found"].(float64)),
		Visible:           result["visible"].(bool),
		Interactable:      result["interactable"].(bool),
		VisibleCount:      int(result["visible_count"].(float64)),
		InteractableCount: int(result["interactable_count"].(float64)),
	}

	if width, ok := result["width"].(float64); ok {
		validation.Width = width
	}
	if height, ok := result["height"].(float64); ok {
		validation.Height = height
	}
	if display, ok := result["display"].(string); ok {
		validation.Display = display
	}
	if visibility, ok := result["visibility"].(string); ok {
		validation.Visibility = visibility
	}
	if pointerEvents, ok := result["pointer_events"].(string); ok {
		validation.PointerEvents = pointerEvents
	}
	if disabled, ok := result["disabled"].(bool); ok {
		validation.Disabled = disabled
	}
	if ariaDisabled, ok := result["aria_disabled"].(bool); ok {
		validation.AriaDisabled = ariaDisabled
	}

	return validation, nil
}

// fuzzySearchClick finds element by fuzzy text matching
func (r *RobustClickService) fuzzySearchClick(ctx context.Context, target, originalSelector string, result *models.ClickResult) error {
	// Extract text from target description for fuzzy matching
	targetText := r.extractTargetText(target)
	if targetText == "" {
		return fmt.Errorf("no text found in target description")
	}

	// Generate fuzzy search selectors
	fuzzySelectors := []string{
		fmt.Sprintf("//*[contains(text(),'%s')]", targetText),
		fmt.Sprintf("//*[contains(@value,'%s')]", targetText),
		fmt.Sprintf("//*[contains(@placeholder,'%s')]", targetText),
		fmt.Sprintf("//*[contains(@aria-label,'%s')]", targetText),
		fmt.Sprintf("//*[contains(@title,'%s')]", targetText),
	}

	// Try partial text matches
	words := strings.Fields(targetText)
	if len(words) > 1 {
		for _, word := range words {
			if len(word) > 3 { // Only use words longer than 3 characters
				fuzzySelectors = append(fuzzySelectors,
					fmt.Sprintf("//*[contains(text(),'%s')]", word))
			}
		}
	}

	// Try each fuzzy selector
	for _, selector := range fuzzySelectors {
		result.Selector = selector
		err := chromedp.Run(ctx, chromedp.Click(selector, chromedp.BySearch))
		if err == nil {
			return nil
		}
	}

	return fmt.Errorf("fuzzy search click failed for target: %s", target)
}

// javascriptClick bypasses overlays using JavaScript injection with proper event sequence
func (r *RobustClickService) javascriptClick(ctx context.Context, selector, target string, result *models.ClickResult) error {
	result.Selector = selector

	// JavaScript to find and click element with proper event sequence
	jsScript := fmt.Sprintf(`
		(function() {
			function findElement() {
				// Try original selector first
				let el = null;
				
				// Try CSS selector
				if ('%s' && !%s.startsWith('//')) {
					el = document.querySelector('%s');
				}
				
				// Try XPath
				if (!el && '%s' && %s.startsWith('//')) {
					const result = document.evaluate('%s', document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				}
				
				// Fallback: find by text content
				if (!el) {
					const text = '%s';
					const xpath = "//*[contains(text(),'" + text + "')]";
					const result = document.evaluate(xpath, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
					el = result.singleNodeValue;
				}
				
				return el;
			}
			
			const element = findElement();
			if (!element) {
				throw new Error('Element not found');
			}
			
			// Get element position for proper event dispatching
			const rect = element.getBoundingClientRect();
			const centerX = rect.left + rect.width / 2;
			const centerY = rect.top + rect.height / 2;
			
			// Dispatch proper event sequence: PointerEvent -> MouseEvent -> click
			const eventOptions = {
				view: window,
				bubbles: true,
				cancelable: true,
				clientX: centerX,
				clientY: centerY,
				screenX: centerX,
				screenY: centerY,
				button: 0,
				buttons: 1
			};
			
			// 1. Dispatch PointerEvent sequence
			const pointerDown = new PointerEvent('pointerdown', {
				...eventOptions,
				pointerId: 1,
				pointerType: 'mouse',
				isPrimary: true
			});
			element.dispatchEvent(pointerDown);
			
			const pointerUp = new PointerEvent('pointerup', {
				...eventOptions,
				pointerId: 1,
				pointerType: 'mouse',
				isPrimary: true
			});
			element.dispatchEvent(pointerUp);
			
			// 2. Dispatch MouseEvent sequence
			const mouseDown = new MouseEvent('mousedown', eventOptions);
			element.dispatchEvent(mouseDown);
			
			const mouseUp = new MouseEvent('mouseup', eventOptions);
			element.dispatchEvent(mouseUp);
			
			// 3. Dispatch click event
			const clickEvent = new MouseEvent('click', eventOptions);
			element.dispatchEvent(clickEvent);
			
			// 4. Try element.click() as final fallback
			if (element.click) {
				element.click();
			}
			
			return { 
				success: true, 
				method: 'PointerEvent + MouseEvent + click sequence',
				events_dispatched: 5
			};
		})();
	`,
		selector, "\""+selector+"\"", selector, // CSS selector logic
		selector, "\""+selector+"\"", selector, // XPath logic
		r.extractTargetText(target)) // Fallback text

	var jsResult map[string]interface{}
	err := chromedp.Run(ctx, chromedp.Evaluate(jsScript, &jsResult))
	if err != nil {
		return fmt.Errorf("javascript injection failed: %v", err)
	}

	if success, ok := jsResult["success"].(bool); ok && success {
		fmt.Printf("✓ Dispatched proper event sequence: %v events\n", jsResult["events_dispatched"])
		return nil
	}

	return fmt.Errorf("javascript click execution failed")
}

// textSpatialClick finds element by visible text and spatial position
func (r *RobustClickService) textSpatialClick(ctx context.Context, target string, result *models.ClickResult) error {
	targetText := r.extractTargetText(target)
	if targetText == "" {
		return fmt.Errorf("no text found in target description")
	}

	// JavaScript to find elements by text and check spatial properties
	jsScript := fmt.Sprintf(`
		(function() {
			const targetText = '%s';
			const elements = [];
			
			// Find all elements containing the target text
			const walker = document.createTreeWalker(
				document.body,
				NodeFilter.SHOW_ELEMENT,
				null,
				false
			);
			
			let node;
			while (node = walker.nextNode()) {
				const rawText = node.innerText || node.textContent || '';
				const text = rawText.replace(/\s+/g, ' ').trim(); // Normalize whitespace
				const normalizedTarget = targetText.replace(/\s+/g, ' ').trim(); // Normalize target

				if (text.toLowerCase().includes(normalizedTarget.toLowerCase())) {
					const rect = node.getBoundingClientRect();
					if (rect.width > 0 && rect.height > 0) {
						elements.push({
							element: node,
							text: text,
							rect: rect,
							visible: rect.top >= 0 && rect.left >= 0 && 
									rect.bottom <= window.innerHeight && 
									rect.right <= window.innerWidth
						});
					}
				}
			}
			
			// Sort by visibility, semantic tag, and size
			elements.sort((a, b) => {
				if (a.visible && !b.visible) return -1;
				if (!a.visible && b.visible) return 1;
				
				// Prefer semantic elements (buttons, links) over generic containers
				const semanticTags = ['BUTTON', 'A', 'INPUT', 'SELECT', 'TEXTAREA', 'LABEL'];
				const isSemanticA = semanticTags.includes(a.element.tagName);
				const isSemanticB = semanticTags.includes(b.element.tagName);
				
				if (isSemanticA && !isSemanticB) return -1;
				if (!isSemanticA && isSemanticB) return 1;

				// Prefer smaller elements (ascending area) to target the specific node, not its container
				return (a.rect.width * a.rect.height) - (b.rect.width * b.rect.height);
			});
			
			// Try to click the best candidate
			if (elements.length > 0) {
				const best = elements[0];
				best.element.click();
				return { 
					success: true, 
					elementText: best.text,
					rect: best.rect,
					visible: best.visible
				};
			}
			
			return { success: false, error: 'No suitable element found' };
		})();
	`, targetText)

	var jsResult map[string]interface{}
	err := chromedp.Run(ctx, chromedp.Evaluate(jsScript, &jsResult))
	if err != nil {
		return fmt.Errorf("text spatial search failed: %v", err)
	}

	if success, ok := jsResult["success"].(bool); ok && success {
		// Extract element info from result
		if elementText, ok := jsResult["elementText"].(string); ok {
			result.Element = models.ElementInfo{
				Text:      elementText,
				Visible:   true,
				Clickable: true,
			}
		}
		return nil
	}

	return fmt.Errorf("text spatial click failed: no suitable element found")
}

// sandwichClick implements the robust Sandwich Strategy
func (r *RobustClickService) sandwichClick(ctx context.Context, selector, target, clickType string, result *models.ClickResult) error {
	result.Selector = selector

	// 1. JS Interaction (Scroll, Sanitize, Dispatch, Get Coords)
	// We pass the selector and try to extract a Comet ID if present in the selector
	var cometID string
	if strings.Contains(selector, "data-comet-id") {
		parts := strings.Split(selector, "=")
		if len(parts) > 1 {
			cometID = strings.Trim(parts[1], "\"' ]")
		}
	}

	// Fix: The JS_ROBUST_CLICK is an IIFE definition (function(selector, cometID, clickType) { ... })
	// Properly escape single quotes in selector and cometID to avoid JS syntax errors
	escapedSelector := strings.ReplaceAll(selector, `'`, `\'`)
	escapedCometID := strings.ReplaceAll(cometID, `'`, `\'`)
	jsScript := fmt.Sprintf("%s('%s', '%s', '%s')", JS_ROBUST_CLICK, escapedSelector, escapedCometID, clickType)

	var jsResult map[string]interface{}
	err := chromedp.Run(ctx, chromedp.Evaluate(jsScript, &jsResult))
	if err != nil {
		return fmt.Errorf("sandwich JS injection failed: %v", err)
	}

	if success, ok := jsResult["success"].(bool); !ok || !success {
		errMsg := "unknown error"
		if msg, ok := jsResult["error"].(string); ok {
			errMsg = msg
		}
		return fmt.Errorf("sandwich JS failed: %s", errMsg)
	}

	fmt.Printf("✓ Sandwich JS success: %v\n", jsResult["message"])

	// 2. Hardware Click using CDP
	if x, ok := jsResult["x"].(float64); ok {
		if y, ok := jsResult["y"].(float64); ok {
			fmt.Printf("✓ Performing hardware click at (%f, %f) type: %s\n", x, y, clickType)

			// For standard left click, use helper
			if clickType == "" || clickType == "click" || clickType == "left" {
				err := chromedp.Run(ctx, chromedp.MouseClickXY(x, y))
				if err != nil {
					return fmt.Errorf("hardware click failed: %v", err)
				}
			} else if clickType == "right" {
				// Right click sequence
				err := chromedp.Run(ctx,
					chromedp.ActionFunc(func(c context.Context) error {
						p := input.DispatchMouseEvent("mousePressed", x, y).WithButton(input.Right).WithClickCount(1)
						if err := p.Do(c); err != nil {
							return err
						}
						p2 := input.DispatchMouseEvent("mouseReleased", x, y).WithButton(input.Right).WithClickCount(1)
						return p2.Do(c)
					}),
				)
				if err != nil {
					return fmt.Errorf("hardware right click failed: %v", err)
				}
			} else if clickType == "double" {
				// Double click sequence
				err := chromedp.Run(ctx,
					chromedp.ActionFunc(func(c context.Context) error {
						// Click 1
						p1 := input.DispatchMouseEvent("mousePressed", x, y).WithButton(input.Left).WithClickCount(1)
						if err := p1.Do(c); err != nil {
							return err
						}
						p2 := input.DispatchMouseEvent("mouseReleased", x, y).WithButton(input.Left).WithClickCount(1)
						if err := p2.Do(c); err != nil {
							return err
						}

						// Click 2
						p3 := input.DispatchMouseEvent("mousePressed", x, y).WithButton(input.Left).WithClickCount(2)
						if err := p3.Do(c); err != nil {
							return err
						}
						p4 := input.DispatchMouseEvent("mouseReleased", x, y).WithButton(input.Left).WithClickCount(2)
						return p4.Do(c)
					}),
				)
				if err != nil {
					return fmt.Errorf("hardware double click failed: %v", err)
				}
			} else if clickType == "triple" {
				// Triple click sequence
				err := chromedp.Run(ctx,
					chromedp.ActionFunc(func(c context.Context) error {
						// Click 1
						p1 := input.DispatchMouseEvent("mousePressed", x, y).WithButton(input.Left).WithClickCount(1)
						if err := p1.Do(c); err != nil {
							return err
						}
						p2 := input.DispatchMouseEvent("mouseReleased", x, y).WithButton(input.Left).WithClickCount(1)
						if err := p2.Do(c); err != nil {
							return err
						}

						// Click 2
						p3 := input.DispatchMouseEvent("mousePressed", x, y).WithButton(input.Left).WithClickCount(2)
						if err := p3.Do(c); err != nil {
							return err
						}
						p4 := input.DispatchMouseEvent("mouseReleased", x, y).WithButton(input.Left).WithClickCount(2)
						if err := p4.Do(c); err != nil {
							return err
						}

						// Click 3
						p5 := input.DispatchMouseEvent("mousePressed", x, y).WithButton(input.Left).WithClickCount(3)
						if err := p5.Do(c); err != nil {
							return err
						}
						p6 := input.DispatchMouseEvent("mouseReleased", x, y).WithButton(input.Left).WithClickCount(3)
						return p6.Do(c)
					}),
				)
				if err != nil {
					return fmt.Errorf("hardware triple click failed: %v", err)
				}
			}

			return nil
		}
	}

	return fmt.Errorf("sandwich strategy failed to get coordinates")
}

// extractTargetText extracts meaningful text from target description
func (r *RobustClickService) extractTargetText(target string) string {
	// Remove common prefixes and clean up
	cleaned := strings.ToLower(target)
	cleaned = strings.TrimSpace(cleaned)

	// Remove action words
	actionWords := []string{"click", "button", "link", "element", "on", "the", "a", "an"}
	words := strings.Fields(cleaned)
	var filteredWords []string

	for _, word := range words {
		isAction := false
		for _, action := range actionWords {
			if word == action {
				isAction = true
				break
			}
		}
		if !isAction && len(word) > 1 {
			filteredWords = append(filteredWords, word)
		}
	}

	if len(filteredWords) > 0 {
		return strings.Join(filteredWords, " ")
	}

	return target
}

// GetClickStrategies returns the list of available click strategies
func (r *RobustClickService) GetClickStrategies() []models.ClickStrategy {
	return r.strategies
}

// SetStrategyEnabled enables or disables a specific strategy
func (r *RobustClickService) SetStrategyEnabled(strategyType string, enabled bool) {
	for i := range r.strategies {
		if r.strategies[i].Type == strategyType {
			r.strategies[i].Enabled = enabled
			break
		}
	}
}
