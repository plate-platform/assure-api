package services

// JS_INJECT_MARKERS finds interactive elements and assigns unique IDs
// Supports Shadow DOM and Re-scanning (handling dynamic content)
const JS_INJECT_MARKERS = `
(function() {
	// Initialize global counter if not exists to ensure stable IDs across re-scans
	if (!window.COMET_COUNTER) window.COMET_COUNTER = 1;

	const interactiveQuery = "a, button, input, textarea, select, [role='button'], [role='link'], [tabindex]:not([tabindex='-1'])";

	function isVisible(el) {
		const rect = el.getBoundingClientRect();
		return rect.width > 0 && rect.height > 0 && 
			   window.getComputedStyle(el).visibility !== 'hidden' &&
			   window.getComputedStyle(el).display !== 'none';
	}

	function processNode(root) {
		// 1. Identify interactive elements in this root
		const elements = root.querySelectorAll(interactiveQuery);
		
		elements.forEach(el => {
			if (!isVisible(el)) return;
			// Skip if already marked (preserve existing IDs)
			if (el.hasAttribute('data-comet-id')) return;

			const id = window.COMET_COUNTER++;
			el.setAttribute('data-comet-id', id.toString());
			el.setAttribute('data-comet-marker', id.toString()); 
		});

		// 2. Deep recursion into Shadow Roots
		const allNodes = root.querySelectorAll('*');
		allNodes.forEach(node => {
			if (node.shadowRoot) {
				processNode(node.shadowRoot);
			}
		});
	}

	processNode(document);
	
	console.log("Comet markers total:", window.COMET_COUNTER - 1);
	return window.COMET_COUNTER - 1;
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

	// 6. Text Content (XPath) - for buttons/links/headers
	const tag = el.tagName.toLowerCase();
	if (['button', 'a', 'span', 'div', 'p', 'label', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6'].includes(tag)) {
		const text = el.innerText.trim();
		if (text && text.length < 150) {
			// Check if text is unique
			const safeText = text.replace(/'/g, "\\'");
			return "//" + tag + "[contains(text(), '" + safeText + "')]";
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
			
			// Filter noise (empty non-inputs)
			if (!text && !ariaLabel && !name && role !== 'input' && role !== 'select') return;

			// Generate robust selector UP FRONT
			const robustSelector = getRobustSelector(el);

			tree.push({
				id: id,
				tag: el.tagName.toLowerCase(),
				role: role,
				text: text,
				label: ariaLabel || name,
				selector: robustSelector // Add selector to tree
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
