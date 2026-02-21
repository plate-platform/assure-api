package services

// JS_INJECT_MARKERS finds interactive elements and assigns unique IDs
// Uses a two-pass strategy: form elements FIRST, then other interactive elements
// This ensures search bars, inputs, textareas always get Comet IDs even on heavy pages
const JS_INJECT_MARKERS = `
(function() {
	// Always reset counter for clean IDs each injection cycle
	window.COMET_COUNTER = 0;
	// Remove old markers and force same-tab navigation
	document.querySelectorAll('[data-comet-id]').forEach(function(el) { el.removeAttribute('data-comet-id'); });
	document.querySelectorAll('a[target="_blank"]').forEach(function(el) { el.setAttribute('target', '_self'); });

	var MAX_ELEMENTS = 1000;
	var markedCount = 0;

	function isVisible(el) {
		var rect = el.getBoundingClientRect();
		if (rect.width <= 0 || rect.height <= 0) return false;
		// Check if element is in or near viewport (skip off-screen hidden menu items)
		var viewH = window.innerHeight || document.documentElement.clientHeight;
		var viewW = window.innerWidth || document.documentElement.clientWidth;
		// Allow elements within 1 viewport height above/below and within viewport width
		if (rect.bottom < -viewH || rect.top > viewH * 2) return false;
		if (rect.right < 0 || rect.left > viewW) return false;
		return true;
	}

	function markElement(el) {
		if (markedCount >= MAX_ELEMENTS) return;
		if (el.hasAttribute('data-comet-id')) return;
		if (!isVisible(el)) return;
		var id = window.COMET_COUNTER++;
		el.setAttribute('data-comet-id', id.toString());
		el.setAttribute('data-comet-marker', id.toString());
		markedCount++;
	}

	// PASS 1: Form elements FIRST (highest priority — search bars, inputs, selects)
	var formElements = document.querySelectorAll('input, textarea, select');
	for (var i = 0; i < formElements.length && markedCount < MAX_ELEMENTS; i++) {
		markElement(formElements[i]);
	}

	// PASS 1.5: Class-based high-priority buttons (pdp-button, btn, add-to-bag, add-to-cart, etc.)
	// E-commerce critical path elements must be prioritized over generic buttons
	var classButtons = document.querySelectorAll("[class*='button' i], [class*='btn' i], [class*='action' i], [class*='add-to-bag' i], [class*='add-to-cart' i], [class*='addtobag' i], [class*='addtocart' i], [class*='buy-now' i], [class*='buynow' i], [class*='wishlist' i], [class*='cart' i]");
	for (var i = 0; i < classButtons.length && markedCount < MAX_ELEMENTS; i++) {
		markElement(classButtons[i]);
	}

	// PASS 2: Semantic Buttons and role-based interactive elements
	var buttonElements = document.querySelectorAll("button, [role='button']");
	for (var i = 0; i < buttonElements.length && markedCount < MAX_ELEMENTS; i++) {
		markElement(buttonElements[i]);
	}

	// PASS 4: Style-based detection (cursor: pointer)
	var allNodes = document.querySelectorAll('div, span, section, main');
	for (var i = 0; i < allNodes.length && markedCount < MAX_ELEMENTS; i++) {
		var style = window.getComputedStyle(allNodes[i]);
		if (style.cursor === 'pointer' && allNodes[i].innerText.trim().length > 0) {
			markElement(allNodes[i]);
		}
	}

	// PASS 5: Links, product headers, and images
	var linkElements = document.querySelectorAll("a, [role='link'], [tabindex]:not([tabindex='-1']), h3, h4, img");
	for (var i = 0; i < linkElements.length && markedCount < MAX_ELEMENTS; i++) {
		markElement(linkElements[i]);
	}

	// PASS 6: Shadow DOM recursion (limited)
	if (markedCount < MAX_ELEMENTS) {
		var shadowCandidates = document.querySelectorAll('*');
		for (var j = 0; j < shadowCandidates.length && markedCount < MAX_ELEMENTS; j++) {
			if (shadowCandidates[j].shadowRoot) {
				var shadowElements = shadowCandidates[j].shadowRoot.querySelectorAll('input, textarea, select, button, a, [role="button"], [role="link"], h3, h4, img, [class*="button" i]');
				for (var k = 0; k < shadowElements.length && markedCount < MAX_ELEMENTS; k++) {
					if (shadowElements[k].tagName === 'A' && shadowElements[k].getAttribute('target') === '_blank') {
						shadowElements[k].setAttribute('target', '_self');
					}
					markElement(shadowElements[k]);
				}
			}
		}
	}

	console.log("Comet markers total:", markedCount);
	return markedCount;
})()
`

// JS_GET_ROBUST_SELECTOR generates a resilient selector for an element
const JS_GET_ROBUST_SELECTOR = `
function getRobustSelector(el) {
	if (!el) return "";
	
	// 1. data-testid (Highest priority)
	if (el.hasAttribute('data-testid')) {
		return "[data-testid='" + el.getAttribute('data-testid') + "']";
	}
	if (el.hasAttribute('data-test')) {
		return "[data-test='" + el.getAttribute('data-test') + "']";
	}
	if (el.hasAttribute('data-qa')) {
		return "[data-qa='" + el.getAttribute('data-qa') + "']";
	}

	// 2. ID (if it looks static)
	if (el.id && !/\d{5,}/.test(el.id)) { // Avoid long random IDs
		return "#" + CSS.escape(el.id);
	}

	// 3. Name (for inputs)
	if (el.name) {
		return "[name='" + el.name + "']";
	}

	// 4. Aria Label
	if (el.getAttribute('aria-label')) {
		return "[aria-label='" + el.getAttribute('aria-label').replace(/'/g, "\\'") + "']";
	}

	// 5. Unique Class (risky, but useful)
	if (el.className && typeof el.className === 'string') {
		const classes = el.classList;
		for (let cls of classes) {
			if (cls.includes('active') || cls.includes('focus') || cls.includes('hover')) continue;
			if (document.querySelectorAll('.' + CSS.escape(cls)).length === 1) {
				return "." + CSS.escape(cls);
			}
		}
	}

	// 5.5 Placeholder-based selector (for inputs)
	if (el.placeholder) {
		return '[placeholder="' + el.placeholder.replace(/"/g, '\\"') + '"]';
	}

	// 6. Text Content (XPath) - for buttons/links/headers/inputs
	const tag = el.tagName.toLowerCase();
	if (['button', 'a', 'span', 'div', 'p', 'label', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'input', 'textarea'].includes(tag)) {
		let text = el.innerText || el.textContent || "";
		// Squash newlines to spaces, trim, and cap at 50 chars to avoid giant selectors
		text = text.replace(/\s+/g, ' ').trim().substring(0, 50);
		if (text.length > 2) {
			// XPath 1.0 strings can't escape quotes easily. Use opposite quote.
			let quoteChar = "'";
			let safeText = text;
			if (text.includes("'")) {
				quoteChar = '"';
				safeText = text.replace(/"/g, ''); // strip any double quotes just in case
			}
			return "//" + tag + "[contains(normalize-space(.), " + quoteChar + safeText + quoteChar + ")]";
		}
	}

	// 7. Fallback: Path
	return "";
}
`

// JS_EXTRACT_TREE returns a simplified JSON tree of the marked elements
// Supports Shadow DOM extraction
const JS_EXTRACT_TREE = `
(function() {
	const tree = [];
    ` + JS_GET_ROBUST_SELECTOR + `

	function collectMarked(root) {
		// 1. Collect from this root
		const elements = root.querySelectorAll('[data-comet-id]');
		elements.forEach(el => {
			const id = el.getAttribute('data-comet-id');
			
			// Get text content (clean)
			let text = el.innerText || el.textContent || el.value || el.placeholder || "";
			text = text.replace(/\s+/g, ' ').trim().slice(0, 100); // Limit length

			// Get useful attributes
			const role = el.getAttribute('role') || el.tagName.toLowerCase();
			const ariaLabel = el.getAttribute('aria-label') || "";
			const name = el.getAttribute('name') || "";
			const placeholder = el.getAttribute('placeholder') || "";
			const inputType = el.getAttribute('type') || "";
			
			// Filter noise (empty non-inputs) — include elements with placeholder
			if (!text && !ariaLabel && !name && !placeholder && role !== 'input' && role !== 'select') return;

			// Generate robust selector UP FRONT
			const robustSelector = getRobustSelector(el);
			const rect = el.getBoundingClientRect();

			tree.push({
				id: id,
				tag: el.tagName.toLowerCase(),
				role: role,
				text: text,
				label: ariaLabel || name,
				placeholder: placeholder,
				type: inputType,
				selector: robustSelector,
				rect: {
					x: rect.x,
					y: rect.y,
					width: rect.width,
					height: rect.height
				}
			});
		});

		// 2. Recurse into Shadow Roots to find their marked elements
		const allNodes = root.querySelectorAll('*');
		allNodes.forEach(node => {
			if (node.shadowRoot) {
				collectMarked(node.shadowRoot);
			}
		});
	}

	collectMarked(document);
	return JSON.stringify(tree);
})()
`

// JS_CLICK_BY_TEXT attempts to click an element containing specific text
const JS_CLICK_BY_TEXT = `
(function(targetText) {
	let text = targetText.toLowerCase();
	let walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, null, false);
	let bestEl = null;
	let minLen = Infinity;
	let node;
	while(node = walker.nextNode()) {
		let content = node.textContent.trim();
		if (content.toLowerCase().includes(text)) {
			let el = node.parentElement;
			if (el.offsetWidth > 0 || el.offsetHeight > 0 || el.getClientRects().length > 0) {
				if (content.length < minLen) {
					minLen = content.length;
					bestEl = el;
				}
			}
		}
	}
	if (bestEl) { bestEl.click(); bestEl.focus(); return true; }
	return false;
})
`

// JS_TYPE_IN_ACTIVE_ELEMENT types into the currently focused element
const JS_TYPE_IN_ACTIVE_ELEMENT = `
(function(value) {
	let el = document.activeElement;
	if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.isContentEditable)) { 
		el.value = value;
		el.dispatchEvent(new Event('input', { bubbles: true }));
		el.dispatchEvent(new Event('change', { bubbles: true }));
		return true; 
	}
	return false;
})
`

// JS_CLEAR_INPUT clears an input field
const JS_CLEAR_INPUT = `
(function(selector) {
	var el;
	if (selector.startsWith("//")) {
		try { el = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue; } catch(e) {}
	} else {
		el = document.querySelector(selector);
	}
	if (el) {
		if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') {
			el.value = "";
			el.dispatchEvent(new Event('input', { bubbles: true }));
		} else {
			el.innerText = "";
		}
		return true;
	}
	return false;
})
`

// JS_GET_XPATH_FROM_COMET extracts the XPath for an element with a given Comet ID
const JS_GET_XPATH_FROM_COMET = `
(function(cometId) {
	function getElementByComet(id, root) {
		let el = root.querySelector('[data-comet-id="' + id + '"]');
		if (el) return el;
		// Search shadow roots
		const allNodes = root.querySelectorAll('*');
		for (let node of allNodes) {
			if (node.shadowRoot) {
				el = getElementByComet(id, node.shadowRoot);
				if (el) return el;
			}
		}
		return null;
	}
	
	function getXPath(el) {
		if (!el) return "";
		
		// Try to build a robust selector
		// 1. If element has ID, use that
		if (el.id) {
			return '//*[@id="' + el.id + '"]';
		}
		
		// 2. If element has unique name attribute
		if (el.name) {
			const byName = document.querySelectorAll('[name="' + el.name + '"]');
			if (byName.length === 1) {
				return '//*[@name="' + el.name + '"]';
			}
		}
		
		// 3. If element has aria-label
		const ariaLabel = el.getAttribute('aria-label');
		if (ariaLabel) {
			return '//*[@aria-label="' + ariaLabel.replace(/"/g, '\\"') + '"]';
		}
		
		// 4. If element has placeholder
		if (el.placeholder) {
			return '//*[@placeholder="' + el.placeholder.replace(/"/g, '\\"') + '"]';
		}
		
		// 5. For buttons/links, use text content
		const tag = el.tagName.toLowerCase();
		if ((tag === 'button' || tag === 'a') && el.textContent) {
			const text = el.textContent.trim().slice(0, 50);
			if (text) {
				return '//' + tag + '[contains(normalize-space(.), "' + text.replace(/"/g, '\\"') + '")]';
			}
		}
		
		// 6. Build path from ancestors
		let path = [];
		let current = el;
		while (current && current.nodeType === 1) {
			let index = 1;
			let sibling = current.previousElementSibling;
			while (sibling) {
				if (sibling.tagName === current.tagName) index++;
				sibling = sibling.previousElementSibling;
			}
			const tagName = current.tagName.toLowerCase();
			path.unshift(tagName + '[' + index + ']');
			current = current.parentElement;
		}
		return '/' + path.join('/');
	}
	
	function getCssSelector(el) {
		if (!el) return "";
		
		// Try simple selectors first
		if (el.id) return '#' + CSS.escape(el.id);
		
		if (el.name) {
			const byName = document.querySelectorAll('[name="' + el.name + '"]');
			if (byName.length === 1) {
				return '[name="' + el.name + '"]';
			}
		}
		
		// Use classes if unique
		if (el.classList.length > 0) {
			const selector = el.tagName.toLowerCase() + '.' + [...el.classList].map(c => CSS.escape(c)).join('.');
			try {
				if (document.querySelectorAll(selector).length === 1) {
					return selector;
				}
			} catch(e) {}
		}
		
		// Fallback to aria-label
		const ariaLabel = el.getAttribute('aria-label');
		if (ariaLabel) {
			return '[aria-label="' + ariaLabel.replace(/"/g, '\\"') + '"]';
		}
		
		return "";
	}
	
	const el = getElementByComet(cometId, document);
	if (!el) return JSON.stringify({xpath: "", css: "", error: "Element not found"});
	
	return JSON.stringify({
		xpath: getXPath(el),
		css: getCssSelector(el),
		tag: el.tagName.toLowerCase(),
		text: (el.textContent || "").trim().slice(0, 50)
	});
})
`
