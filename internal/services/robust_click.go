package services

import (
	"context"
	"fmt"
	"strings"
	"time"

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
		{Type: "standard", Priority: 1, Enabled: true, Name: "Standard Click", Description: "Standard ChromeDP click action"},
		{Type: "search", Priority: 2, Enabled: true, Name: "Fuzzy Search Click", Description: "Find element by fuzzy text matching and click"},
		{Type: "javascript", Priority: 3, Enabled: true, Name: "JavaScript Injection", Description: "Bypass overlays using JavaScript to trigger click events"},
		{Type: "text_spatial", Priority: 4, Enabled: true, Name: "Text-Based Spatial Search", Description: "Find element by visible text and spatial position"},
	}

	return &RobustClickService{
		strategies: strategies,
	}
}

// AttemptClick tries to click an element using the 4-tier fallback strategy
func (r *RobustClickService) AttemptClick(ctx context.Context, target, selector string, config *models.FeatureToggleConfig) (models.ClickResult, error) {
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

		var err error
		switch strategy.Type {
		case "standard":
			err = r.standardClick(ctx, selector, &result)
		case "search":
			err = r.fuzzySearchClick(ctx, target, selector, &result)
		case "javascript":
			err = r.javascriptClick(ctx, selector, target, &result)
		case "text_spatial":
			err = r.textSpatialClick(ctx, target, &result)
		}

		result.Success = (err == nil)
		if err != nil {
			result.Error = err.Error()
			lastError = err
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
	TotalFound        int                       `json:"total_found"`
	VisibleCount      int                       `json:"visible_count"`
	InteractableCount int                       `json:"interactable_count"`
	Elements          []ElementDebugInfo        `json:"elements"`
	Selector          string                    `json:"selector"`
	Timestamp         time.Time                 `json:"timestamp"`
}

// ElementDebugInfo contains debug info for a single element
type ElementDebugInfo struct {
	Index          int     `json:"index"`
	Visible        bool    `json:"visible"`
	Interactable   bool    `json:"interactable"`
	Width          float64 `json:"width"`
	Height         float64 `json:"height"`
	Display        string  `json:"display"`
	Visibility     string  `json:"visibility"`
	PointerEvents  string  `json:"pointer_events"`
	Disabled       bool    `json:"disabled"`
	AriaDisabled   bool    `json:"aria_disabled"`
	TagName        string  `json:"tag_name"`
	Text           string  `json:"text"`
}

// GetElementDebugStats returns comprehensive debug information about elements
func (r *RobustClickService) GetElementDebugStats(ctx context.Context, selector string) (*ElementDebugStats, error) {
	jsScript := fmt.Sprintf(`
		(function() {
			const selector = '%s';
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
	`, selector)
	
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
	Found          int     `json:"found"`
	Visible        bool    `json:"visible"`
	Interactable   bool    `json:"interactable"`
	Width          float64 `json:"width"`
	Height         float64 `json:"height"`
	Display        string  `json:"display"`
	Visibility     string  `json:"visibility"`
	PointerEvents  string  `json:"pointer_events"`
	Disabled       bool    `json:"disabled"`
	AriaDisabled   bool    `json:"aria_disabled"`
	VisibleCount   int     `json:"visible_count"`
	InteractableCount int  `json:"interactable_count"`
}

// validateElementInteractability performs comprehensive element validation
func (r *RobustClickService) validateElementInteractability(ctx context.Context, selector string) (*ElementValidationResult, error) {
	// JavaScript to comprehensively validate element
	jsScript := fmt.Sprintf(`
		(function() {
			const selector = '%s';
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
	`, selector)
	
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
				const text = node.innerText || node.textContent || '';
				if (text.toLowerCase().includes(targetText.toLowerCase())) {
					const rect = node.getBoundingClientRect();
					if (rect.width > 0 && rect.height > 0) {
						elements.push({
							element: node,
							text: text.trim(),
							rect: rect,
							visible: rect.top >= 0 && rect.left >= 0 && 
									rect.bottom <= window.innerHeight && 
									rect.right <= window.innerWidth
						});
					}
				}
			}
			
			// Sort by visibility and size (prefer visible, larger elements)
			elements.sort((a, b) => {
				if (a.visible && !b.visible) return -1;
				if (!a.visible && b.visible) return 1;
				return (b.rect.width * b.rect.height) - (a.rect.width * a.rect.height);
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