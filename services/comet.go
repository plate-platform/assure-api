package services

import (
	"os"
	"strings"
)

// treeV2Enabled reports whether the V2 comet-tree extraction is on
// (ASSURE_TREE_V2: dialog context + occlusion dropping + clickable
// noise-filter relaxation + contenteditable marking). Default ON — verified
// against the create-post modal flow (shadow + enforce) and a non-modal
// regression flow; set ASSURE_TREE_V2=off to fall back to the legacy
// extractor.
func treeV2Enabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ASSURE_TREE_V2"))) {
	case "0", "off", "false", "disabled":
		return false
	}
	return true
}

// jsExtractTree and jsInjectMarkers return the extraction scripts with the
// V2 toggle substituted in. The script consts default to V1 behavior
// (TREE_V2 = false) so direct uses stay bit-identical to legacy.
func jsExtractTree() string {
	if treeV2Enabled() {
		return strings.Replace(JS_EXTRACT_TREE, "var TREE_V2 = false;", "var TREE_V2 = true;", 1)
	}
	return JS_EXTRACT_TREE
}

func jsInjectMarkers() string {
	if treeV2Enabled() {
		return strings.Replace(JS_INJECT_MARKERS, "var TREE_V2 = false;", "var TREE_V2 = true;", 1)
	}
	return JS_INJECT_MARKERS
}

// JS_COMET_INIT is injected via Page.AddScriptToEvaluateOnNewDocument.
// It sets up a MutationObserver that stamps data-comet-id on EVERY element
// at creation time — before the page renders. No scroll needed to discover elements.
const JS_COMET_INIT = `
(function() {
	window.__cometCounter = 0;

	// === NUCLEAR OPTION: Override target property on HTMLAnchorElement prototype ===
	// This prevents ANY code from setting target="_blank" on anchor elements.
	// The browser never sees "_blank" so it can never open a new tab.
	var targetDesc = Object.getOwnPropertyDescriptor(HTMLAnchorElement.prototype, 'target');
	Object.defineProperty(HTMLAnchorElement.prototype, 'target', {
		get: function() {
			var val = this.getAttribute('target');
			return (val === '_blank' || val === '_new') ? '_self' : (val || '');
		},
		set: function(val) {
			if (val === '_blank' || val === '_new') val = '_self';
			this.setAttribute('target', val);
		},
		configurable: true
	});

	// Also override setAttribute to catch direct attribute manipulation
	var origSetAttr = Element.prototype.setAttribute;
	Element.prototype.setAttribute = function(name, value) {
		if (name === 'target' && (value === '_blank' || value === '_new') && this.tagName === 'A') {
			return origSetAttr.call(this, name, '_self');
		}
		return origSetAttr.call(this, name, value);
	};

	// Override window.open to navigate in the same tab (non-overridable)
	Object.defineProperty(window, 'open', {
		value: function(url) {
			if (url) window.location.href = url;
			return window;
		},
		writable: false,
		configurable: false
	});

	function cometMark(el) {
		if (el.nodeType === 1 && !el.hasAttribute('data-comet-id')) {
			var id = (window.__cometCounter++).toString();
			el.setAttribute('data-comet-id', id);
			el.setAttribute('data-comet-marker', id);
		}
	}
	new MutationObserver(function(mutations) {
		for (var i = 0; i < mutations.length; i++) {
			var nodes = mutations[i].addedNodes;
			for (var j = 0; j < nodes.length; j++) {
				cometMark(nodes[j]);
				if (nodes[j].querySelectorAll) {
					nodes[j].querySelectorAll('*').forEach(cometMark);
				}
			}
		}
	}).observe(document.documentElement, { childList: true, subtree: true });

	// Force same-tab on any existing links (belt-and-suspenders)
	document.querySelectorAll('a[target="_blank"]').forEach(function(el) { el.target = '_self'; });
})()
`

// JS_INJECT_MARKERS is an incremental backup sweep.
// The MutationObserver (JS_COMET_INIT) handles creation-time marking.
// This sweep catches any elements the observer missed and forces same-tab nav.
// It does NOT reset IDs or remove existing markers.
const JS_INJECT_MARKERS = `
(function() {
	// Sync counter with MutationObserver (or start fresh if init script didn't fire)
	if (typeof window.__cometCounter === 'undefined') window.__cometCounter = 0;

	// Substituted to true by jsInjectMarkers() when ASSURE_TREE_V2 is on.
	var TREE_V2 = false;

	// Force same-tab navigation
	document.querySelectorAll('a[target="_blank"]').forEach(function(el) { el.setAttribute('target', '_self'); });

	var MAX_ELEMENTS = 2000;
	var markedCount = document.querySelectorAll('[data-comet-id]').length;

	function isRendered(el) {
		var rect = el.getBoundingClientRect();
		// Only check dimensions — no viewport position filter.
		// Elements below fold still get marked.
		if (rect.width <= 0 || rect.height <= 0) return false;
		return true;
	}

	function markElement(el) {
		if (markedCount >= MAX_ELEMENTS) return;
		if (el.hasAttribute('data-comet-id')) return;
		if (!isRendered(el)) return;
		var id = (window.__cometCounter++).toString();
		el.setAttribute('data-comet-id', id);
		el.setAttribute('data-comet-marker', id);
		markedCount++;
	}

	// PASS 1: Form elements FIRST (highest priority — search bars, inputs, selects)
	var formElements = document.querySelectorAll('input, textarea, select');
	for (var i = 0; i < formElements.length && markedCount < MAX_ELEMENTS; i++) {
		markElement(formElements[i]);
	}

	// PASS 1.2 (V2): contenteditable editors — input-like surfaces the
	// MutationObserver can miss and that no other pass matches when empty.
	if (TREE_V2) {
		var editableElements = document.querySelectorAll('[contenteditable=""], [contenteditable="true"]');
		for (var i = 0; i < editableElements.length && markedCount < MAX_ELEMENTS; i++) {
			markElement(editableElements[i]);
		}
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

	// 5.6 Role-based selector
	if (el.getAttribute('role')) {
		var role = el.getAttribute('role');
		var roleEls = document.querySelectorAll('[role="' + role + '"]');
		if (roleEls.length === 1) {
			return '[role="' + role + '"]';
		}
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

	// 6.5 Check parent for a direct, unique anchor (parent ID/data-testid + child tag)
	if (el.parentElement) {
		var par = el.parentElement;
		var parSel = '';
		if (par.id && !/\d{5,}/.test(par.id)) {
			parSel = '#' + CSS.escape(par.id);
		} else if (par.hasAttribute('data-testid')) {
			parSel = "[data-testid='" + par.getAttribute('data-testid') + "']";
		}
		if (parSel) {
			// Build child selector with nth-of-type for disambiguation
			var childTag = tag;
			var sibs = Array.from(par.children).filter(function(c) { return c.tagName === el.tagName; });
			if (sibs.length > 1) {
				childTag += ':nth-of-type(' + (sibs.indexOf(el) + 1) + ')';
			}
			var candidate = parSel + ' > ' + childTag;
			try {
				if (document.querySelector(candidate) === el) return candidate;
			} catch(e) {}
		}
	}

	// 7. Fallback: walk up to nearest identifiable ancestor and build a CSS path
	var path = [];
	var current = el;
	while (current && current !== document.body && current !== document.documentElement) {
		var seg = current.tagName.toLowerCase();
		if (current.id && !/\d{5,}/.test(current.id)) {
			// Found an ancestor with a good ID — anchor the path here
			path.unshift("#" + CSS.escape(current.id));
			// Validate that this selector resolves to the original element
			var candidate = path.join(" > ");
			try {
				if (document.querySelector(candidate) === el) return candidate;
			} catch(e) {}
			// If direct-child path doesn't work, try descendant combinator
			// (handles Shadow DOM boundaries, custom elements, etc.)
			if (path.length > 1) {
				var lastSeg = path[path.length - 1];
				var descendant = path[0] + " " + lastSeg;
				try {
					if (document.querySelector(descendant) === el) return descendant;
				} catch(e) {}
			}
			// Still return the path even if validation isn't conclusive
			return candidate;
		}
		// Add nth-of-type for disambiguation if needed
		var parent = current.parentElement;
		if (parent) {
			var siblings = Array.from(parent.children).filter(function(c) { return c.tagName === current.tagName; });
			if (siblings.length > 1) {
				var idx = siblings.indexOf(current) + 1;
				seg += ":nth-of-type(" + idx + ")";
			}
		}
		path.unshift(seg);
		current = current.parentElement;
	}

	// No ID found up the tree — return the full path from body
	if (path.length > 0) {
		var fullPath = path.join(" > ");
		// Validate the full path
		try {
			if (document.querySelector(fullPath) === el) return fullPath;
		} catch(e) {}
		// Try descendant combinator as fallback
		if (path.length > 1) {
			var descPath = path[0] + " " + path[path.length - 1];
			try {
				if (document.querySelector(descPath) === el) return descPath;
			} catch(e) {}
		}
		return fullPath;
	}

	return "";
}
`

// JS_PICK_ELEMENT_START injects an element picker overlay into the page.
// Highlights elements on hover and captures the clicked element's selector.
// Blocks ALL pointer/mouse/touch events so the page doesn't react to the pick click.
const JS_PICK_ELEMENT_START = `
(function() {
	` + JS_GET_ROBUST_SELECTOR + `

	// Cleanup any previous picker
	if (window.__pickerCleanup) window.__pickerCleanup();

	window.__pickedElement = null;

	// Create a full-screen transparent overlay to intercept ALL events
	var overlay = document.createElement('div');
	overlay.id = '__comet_picker_overlay';
	overlay.style.cssText = 'position:fixed;top:0;left:0;width:100vw;height:100vh;z-index:2147483646;cursor:crosshair;background:transparent;';
	document.body.appendChild(overlay);

	var highlight = document.createElement('div');
	highlight.id = '__comet_picker_highlight';
	highlight.style.cssText = 'position:fixed;pointer-events:none;z-index:2147483647;border:2px solid #7c3aed;background:rgba(124,58,237,0.12);border-radius:4px;transition:all 0.1s ease;display:none;';
	document.body.appendChild(highlight);

	var label = document.createElement('div');
	label.id = '__comet_picker_label';
	label.style.cssText = 'position:fixed;z-index:2147483647;pointer-events:none;background:#7c3aed;color:#fff;font-size:11px;font-family:monospace;padding:2px 6px;border-radius:3px;white-space:nowrap;max-width:400px;overflow:hidden;text-overflow:ellipsis;display:none;';
	document.body.appendChild(label);

	var hoveredEl = null;

	function onMove(e) {
		// Look through the overlay to find the real element underneath
		overlay.style.pointerEvents = 'none';
		var el = document.elementFromPoint(e.clientX, e.clientY);
		overlay.style.pointerEvents = '';
		if (!el || el === highlight || el === label || el === overlay) return;
		hoveredEl = el;
		var rect = el.getBoundingClientRect();
		highlight.style.left = rect.left + 'px';
		highlight.style.top = rect.top + 'px';
		highlight.style.width = rect.width + 'px';
		highlight.style.height = rect.height + 'px';
		highlight.style.display = 'block';
		var sel = getRobustSelector(el);
		label.textContent = sel || el.tagName.toLowerCase();
		label.style.left = rect.left + 'px';
		label.style.top = Math.max(0, rect.top - 22) + 'px';
		label.style.display = 'block';
	}

	function captureElement(e) {
		e.preventDefault();
		e.stopPropagation();
		e.stopImmediatePropagation();
		var el = hoveredEl;
		if (!el || el === highlight || el === label || el === overlay) return;
		var sel = getRobustSelector(el);
		var cometId = el.getAttribute('data-comet-id') || '';
		var text = (el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim().substring(0, 100);
		var picked = {
			selector: sel,
			comet_id: cometId,
			tag: el.tagName.toLowerCase(),
			text: text,
			placeholder: el.getAttribute('placeholder') || '',
			aria_label: el.getAttribute('aria-label') || ''
		};
		window.__pickedElement = picked;
		try { sessionStorage.setItem('__comet_picked', JSON.stringify(picked)); } catch(e) {}
		cleanup();
	}

	function cleanup() {
		overlay.removeEventListener('mousemove', onMove);
		overlay.removeEventListener('click', captureElement);
		if (overlay.parentNode) overlay.parentNode.removeChild(overlay);
		if (highlight.parentNode) highlight.parentNode.removeChild(highlight);
		if (label.parentNode) label.parentNode.removeChild(label);
		document.body.style.cursor = '';
		window.__pickerCleanup = null;
	}

	// All events go to the overlay — the page underneath never sees them
	overlay.addEventListener('mousemove', onMove);
	overlay.addEventListener('click', captureElement);
	window.__pickerCleanup = cleanup;

	return 'picker_started';
})()
`

// JS_PICK_ELEMENT_POLL checks if the user has clicked an element in picker mode.
const JS_PICK_ELEMENT_POLL = `
(function() {
	if (window.__pickedElement) return JSON.stringify(window.__pickedElement);
	try {
		var s = sessionStorage.getItem('__comet_picked');
		if (s) { sessionStorage.removeItem('__comet_picked'); return s; }
	} catch(e) {}
	return '';
})()
`

// JS_PICK_ELEMENT_STOP removes the picker overlay without selecting.
const JS_PICK_ELEMENT_STOP = `
(function() {
	if (window.__pickerCleanup) window.__pickerCleanup();
	// Also remove overlay in case cleanup missed it
	var o = document.getElementById('__comet_picker_overlay');
	if (o) o.parentNode.removeChild(o);
	var h = document.getElementById('__comet_picker_highlight');
	if (h) h.parentNode.removeChild(h);
	var l = document.getElementById('__comet_picker_label');
	if (l) l.parentNode.removeChild(l);
	window.__pickedElement = null;
	try { sessionStorage.removeItem('__comet_picked'); } catch(e) {}
	return 'picker_stopped';
})()
`

// JS_EXTRACT_TREE returns a simplified JSON tree of the marked elements
// Supports Shadow DOM extraction
const JS_EXTRACT_TREE = `
(function() {
	const tree = [];
    ` + JS_GET_ROBUST_SELECTOR + `

	// CSS visibility check — filters mega-menu dropdowns, hidden overlays, etc.
	// checkVisibility() (Chrome 105+) checks the element AND all ancestors for
	// display:none, visibility:hidden, opacity:0. More reliable than getBoundingClientRect.
	function isCSSVisible(el) {
		if (el.checkVisibility) {
			return el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
		}
		// Fallback: offsetParent is null for hidden elements (except fixed/sticky)
		if (!el.offsetParent) {
			var style = window.getComputedStyle(el);
			if (style.position !== 'fixed' && style.position !== 'sticky') return false;
		}
		return true;
	}

	// V2 (ASSURE_TREE_V2) dialog-context + occlusion machinery. TREE_V2 is
	// substituted to true by jsExtractTree() when the flag is on; with it
	// false this script behaves exactly like the legacy extractor.
	var TREE_V2 = false;

	// Open-dialog detection mirrors JS_OBSERVE_OVERLAYS: semantic dialogs
	// first, else one composer-style overlay (large fixed/absolute high-z
	// container holding a real input).
	var openDialogs = [];
	if (TREE_V2) {
		document.querySelectorAll('[role="dialog"], [aria-modal="true"], dialog[open]').forEach(function(d) {
			var dr = d.getBoundingClientRect();
			if (dr.width > 0 && dr.height > 0 && isCSSVisible(d)) openDialogs.push(d);
		});
		if (openDialogs.length === 0) {
			var blocks = document.querySelectorAll('div, section, aside, form');
			for (var bi = 0; bi < blocks.length; bi++) {
				var bel = blocks[bi]; var bcs = window.getComputedStyle(bel);
				if (bcs.position !== 'fixed' && bcs.position !== 'absolute') continue;
				if ((parseInt(bcs.zIndex) || 0) < 10) continue;
				if (!isCSSVisible(bel)) continue;
				var brr = bel.getBoundingClientRect();
				if ((brr.width * brr.height) / (window.innerWidth * window.innerHeight) < 0.12) continue;
				if (bel.querySelector('textarea, [contenteditable=""], [contenteditable="true"], input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])')) { openDialogs.push(bel); break; }
			}
		}
	}
	function inOpenDialog(el) {
		// Walk up through shadow boundaries so shadow content hosted inside a
		// dialog still counts as in-dialog.
		for (var e = el; e; ) {
			for (var di = 0; di < openDialogs.length; di++) { if (openDialogs[di].contains(e)) return true; }
			var root = e.getRootNode ? e.getRootNode() : null;
			e = root && root.host ? root.host : null;
		}
		return false;
	}
	// Center-point occlusion. Offscreen centers return false — unknown is NOT
	// occluded; below-fold elements must stay in the tree.
	function isOccluded(el, rect) {
		var cx = rect.x + rect.width / 2, cy = rect.y + rect.height / 2;
		if (cx < 0 || cy < 0 || cx >= window.innerWidth || cy >= window.innerHeight) return false;
		var t = document.elementFromPoint(cx, cy);
		if (!t) return false;
		// Walk el up through shadow boundaries so shadow content is not
		// reported as occluded by its own host.
		for (var e = el; e; ) {
			if (e === t || t.contains(e) || e.contains(t)) return false;
			var root = e.getRootNode ? e.getRootNode() : null;
			e = root && root.host ? root.host : null;
		}
		return true;
	}

	function collectMarked(root) {
		// 1. Collect from this root
		const elements = root.querySelectorAll('[data-comet-id]');
		elements.forEach(el => {
			const id = el.getAttribute('data-comet-id');

			// Skip elements hidden by CSS (mega-menu dropdowns, overlays, etc.)
			if (!isCSSVisible(el)) return;
			
			// Get text content (clean)
			let text = el.innerText || el.textContent || el.value || el.placeholder || "";
			text = text.replace(/\s+/g, ' ').trim().slice(0, 100); // Limit length

			// Get useful attributes
			const tagLower = el.tagName.toLowerCase();
			let role = el.getAttribute('role') || tagLower;
			const ariaLabel = el.getAttribute('aria-label') || "";
			const name = el.getAttribute('name') || "";
			let placeholder = el.getAttribute('placeholder') || "";
			const inputType = el.getAttribute('type') || "";

			// V2: contenteditable editors are input-like — give them a textbox
			// role + a synthesized placeholder so the planner can type into
			// them by comet id.
			const ceAttr = el.getAttribute('contenteditable');
			const isEditable = TREE_V2 && (ceAttr === '' || ceAttr === 'true');
			if (isEditable) {
				if (!el.getAttribute('role')) role = 'textbox';
				if (!placeholder) placeholder = el.getAttribute('data-placeholder') || el.getAttribute('aria-placeholder') || '';
			}

			// Filter noise (empty non-inputs) — include elements with placeholder
			if (!text && !ariaLabel && !name && !placeholder && role !== 'input' && role !== 'select') {
				if (!TREE_V2) return;
				// V2: keep genuinely clickable/editable controls (icon-only
				// buttons, contenteditable editors) and synthesize a label hint.
				const clickableCtl = isEditable || role === 'textbox' || role === 'button' || role === 'link' ||
					tagLower === 'button' || tagLower === 'a' || tagLower === 'textarea' || el.hasAttribute('onclick');
				if (!clickableCtl) return;
				text = (el.getAttribute('title') || '').trim();
				if (!text) {
					const altImg = el.querySelector('img[alt]');
					if (altImg) text = (altImg.getAttribute('alt') || '').trim();
				}
				if (!text && typeof el.className === 'string' && el.className) {
					// Last resort: leading class tokens as a label hint (e.g. "post-edit-btn")
					text = el.className.trim().split(/\s+/).slice(0, 2).join(' ');
				}
				text = text.slice(0, 60);
			}

			const rect = el.getBoundingClientRect();

			// V2: with a modal/dialog open, drop nodes occluded behind its
			// backdrop entirely (they are not clickable) and tag everything
			// else with dialog context so duplicate labels disambiguate.
			let nodeInDialog = false;
			if (TREE_V2 && openDialogs.length > 0) {
				nodeInDialog = inOpenDialog(el);
				if (!nodeInDialog && isOccluded(el, rect)) return;
			}

			// Generate robust selector UP FRONT
			const robustSelector = getRobustSelector(el);

			const node = {
				id: id,
				tag: tagLower,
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
			};
			if (TREE_V2 && openDialogs.length > 0) {
				node.inDialog = nodeInDialog;
			}
			tree.push(node);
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

// JS_TREE_DEBUG_GROUND_TRUTH is a diagnostic snapshot (ASSURE_TREE_DEBUG=1).
// Independently of JS_EXTRACT_TREE it records every interactable-looking
// element with the ground-truth signals the extraction pass is audited
// against: comet-id present?, CSS-visible?, inside an open dialog?, occluded
// at its center point?. Comparing it offline with the extracted tree
// classifies each control as missing / undisambiguated / occluded.
const JS_TREE_DEBUG_GROUND_TRUTH = `
(function() {
	function vis(el) {
		if (el.checkVisibility) return el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
		var r = el.getBoundingClientRect();
		return r.width > 0 && r.height > 0;
	}
	// Open-dialog detection mirrors JS_OBSERVE_OVERLAYS: semantic dialogs
	// first, else one composer-style overlay (large fixed/absolute high-z
	// container holding a real input).
	var dialogs = [];
	document.querySelectorAll('[role="dialog"], [aria-modal="true"], dialog[open]').forEach(function(d) {
		if (vis(d)) dialogs.push(d);
	});
	if (dialogs.length === 0) {
		var blocks = document.querySelectorAll('div, section, aside, form');
		for (var i = 0; i < blocks.length; i++) {
			var b = blocks[i]; var cs = window.getComputedStyle(b);
			if (cs.position !== 'fixed' && cs.position !== 'absolute') continue;
			if ((parseInt(cs.zIndex) || 0) < 10) continue;
			if (!vis(b)) continue;
			var br = b.getBoundingClientRect();
			if ((br.width * br.height) / (window.innerWidth * window.innerHeight) < 0.12) continue;
			if (b.querySelector('textarea, [contenteditable=""], [contenteditable="true"], input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"])')) { dialogs.push(b); break; }
		}
	}
	function inDialog(el) {
		for (var i = 0; i < dialogs.length; i++) { if (dialogs[i].contains(el)) return true; }
		return false;
	}
	function occluded(el) {
		var r = el.getBoundingClientRect();
		var cx = r.x + r.width / 2, cy = r.y + r.height / 2;
		if (cx < 0 || cy < 0 || cx >= window.innerWidth || cy >= window.innerHeight) return 'offscreen';
		var t = document.elementFromPoint(cx, cy);
		if (!t) return true;
		return !(el === t || el.contains(t) || t.contains(el));
	}
	var seen = [], items = [];
	function collect(el) {
		if (seen.indexOf(el) !== -1) return;
		seen.push(el);
		var r = el.getBoundingClientRect();
		if (r.width <= 0 || r.height <= 0) return;
		var text = (el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 60);
		items.push({
			tag: el.tagName.toLowerCase(),
			role: el.getAttribute('role') || '',
			classes: (typeof el.className === 'string' ? el.className : '').slice(0, 80),
			cometId: el.getAttribute('data-comet-id'),
			text: text,
			ariaLabel: el.getAttribute('aria-label') || '',
			placeholder: el.getAttribute('placeholder') || '',
			contenteditable: el.getAttribute('contenteditable'),
			cssVisible: vis(el),
			inDialog: inDialog(el),
			occluded: occluded(el),
			rect: { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height) }
		});
	}
	document.querySelectorAll('button, a, input, textarea, select, [role="button"], [role="link"], [role="textbox"], [contenteditable=""], [contenteditable="true"], [onclick]').forEach(collect);
	var maybeClickable = document.querySelectorAll('div, span, section, main, p, label');
	for (var i = 0; i < maybeClickable.length && items.length < 400; i++) {
		if (window.getComputedStyle(maybeClickable[i]).cursor === 'pointer') collect(maybeClickable[i]);
	}
	return JSON.stringify({
		url: location.href,
		dialogCount: dialogs.length,
		items: items.slice(0, 400)
	});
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

// JS_FIND_AND_CLICK_SIZE finds a size button on e-commerce product detail pages and clicks it.
// Returns JSON: {"clicked": true/false, "size": "M", "selector": "...", "strategy": "..."}
const JS_FIND_AND_CLICK_SIZE = `
(function() {
	var sizeLabels = ['xs','s','m','l','xl','xxl','xxxl','2xs','3xl',
		'6','7','8','9','10','11','12','13','14',
		'28','30','32','34','36','38','40','42','44','46',
		'free size','one size'];
	
	function isInStock(el) {
		if (el.disabled) return false;
		var style = window.getComputedStyle(el);
		if (style.textDecoration && style.textDecoration.includes('line-through')) return false;
		if (style.opacity && parseFloat(style.opacity) < 0.5) return false;
		if (el.classList) {
			var cls = el.className.toLowerCase();
			if (cls.includes('disabled') || cls.includes('unavailable') || cls.includes('sold-out') || cls.includes('striked') || cls.includes('strike')) return false;
		}
		return true;
	}
	
	function isClickable(el) {
		var rect = el.getBoundingClientRect();
		if (rect.width <= 0 || rect.height <= 0) return false;
		var viewH = window.innerHeight || document.documentElement.clientHeight;
		if (rect.bottom < 0 || rect.top > viewH) return false;
		return true;
	}

	// No scroll — Comet MutationObserver marks elements at creation time regardless of viewport
	
	// Strategy 1: Myntra-specific selectors
	var mnSelectors = [
		'.size-buttons-size-button',
		'.size-buttons-buttonContainer p',
		'.size-buttons-tipAndBtnContainer button',
		'[class*="sizeButton"]',
		'[class*="size-button"]',
		'[class*="SizeButton"]'
	];
	for (var i = 0; i < mnSelectors.length; i++) {
		try {
			var elems = document.querySelectorAll(mnSelectors[i]);
			for (var j = 0; j < elems.length; j++) {
				var txt = (elems[j].textContent || '').trim().toLowerCase();
				if (sizeLabels.indexOf(txt) !== -1 && isInStock(elems[j]) && isClickable(elems[j])) {
					elems[j].click();
					return JSON.stringify({clicked: true, size: txt.toUpperCase(), selector: mnSelectors[i], strategy: 'myntra-specific'});
				}
			}
		} catch(e) {}
	}
	
	// Strategy 2: Find elements near a "size" heading/label
	var allText = document.querySelectorAll('h3, h4, h5, label, span, div, p');
	var sizeContainer = null;
	for (var i = 0; i < allText.length; i++) {
		var t = (allText[i].textContent || '').trim().toLowerCase();
		if (t === 'select size' || t === 'size' || t === 'select a size' || t === 'choose size' || t === 'size:' || t === 'select your size') {
			sizeContainer = allText[i].parentElement;
			break;
		}
	}
	if (sizeContainer) {
		var candidates = sizeContainer.querySelectorAll('button, p, span, div, a, [role="button"], [role="radio"]');
		for (var i = 0; i < candidates.length; i++) {
			var txt = (candidates[i].textContent || '').trim().toLowerCase();
			if (sizeLabels.indexOf(txt) !== -1 && isInStock(candidates[i]) && isClickable(candidates[i])) {
				candidates[i].click();
				return JSON.stringify({clicked: true, size: txt.toUpperCase(), selector: 'near-size-heading', strategy: 'heading-proximity'});
			}
		}
	}
	
	// Strategy 3: Generic - class-based size buttons
	var allClickable = document.querySelectorAll('button, [role="button"], [role="radio"], p[class*="size" i], span[class*="size" i], div[class*="size" i]');
	for (var i = 0; i < allClickable.length; i++) {
		var txt = (allClickable[i].textContent || '').trim().toLowerCase();
		if (sizeLabels.indexOf(txt) !== -1 && isInStock(allClickable[i]) && isClickable(allClickable[i])) {
			allClickable[i].click();
			return JSON.stringify({clicked: true, size: txt.toUpperCase(), selector: 'generic-size', strategy: 'generic'});
		}
	}
	
	// Strategy 4: cursor:pointer elements with size-like short text
	var allElements = document.querySelectorAll('p, span, div, button, a');
	for (var i = 0; i < allElements.length; i++) {
		var txt = (allElements[i].textContent || '').trim().toLowerCase();
		if (sizeLabels.indexOf(txt) !== -1 && isClickable(allElements[i])) {
			var style = window.getComputedStyle(allElements[i]);
			if (style.cursor === 'pointer' && isInStock(allElements[i])) {
				allElements[i].click();
				return JSON.stringify({clicked: true, size: txt.toUpperCase(), selector: 'cursor-pointer', strategy: 'cursor-pointer'});
			}
		}
	}
	
	return JSON.stringify({clicked: false, size: '', selector: '', strategy: 'none'});
})()
`

// JS_FIND_AND_CLICK_ADD_TO_BAG finds and clicks the "Add to Bag" / "Add to Cart" button.
// Returns JSON: {"clicked": true/false, "text": "ADD TO BAG", "strategy": "..."}
const JS_FIND_AND_CLICK_ADD_TO_BAG = `
(function() {
	var bagPatterns = ['add to bag', 'add to cart', 'add to basket', 'buy now'];
	
	function isClickable(el) {
		var rect = el.getBoundingClientRect();
		if (rect.width <= 0 || rect.height <= 0) return false;
		if (el.disabled) return false;
		return true;
	}
	
	// Strategy 1: Buttons with bag/cart text
	var buttons = document.querySelectorAll('button, [role="button"], a.btn, div[class*="add-to" i], span[class*="add-to" i]');
	for (var i = 0; i < buttons.length; i++) {
		var txt = (buttons[i].textContent || '').trim().toLowerCase().replace(/\s+/g, ' ');
		for (var j = 0; j < bagPatterns.length; j++) {
			if (txt.includes(bagPatterns[j]) && isClickable(buttons[i])) {
				buttons[i].click();
				return JSON.stringify({clicked: true, text: txt, strategy: 'button-text'});
			}
		}
	}
	
	// Strategy 2: Class-based selectors
	var classSelectors = ['.pdp-add-to-bag', '.add-to-bag', '.add-to-cart', '[class*="addToBag" i]', '[class*="add-to-bag" i]', '[class*="addToCart" i]'];
	for (var i = 0; i < classSelectors.length; i++) {
		try {
			var el = document.querySelector(classSelectors[i]);
			if (el && isClickable(el)) {
				el.click();
				return JSON.stringify({clicked: true, text: (el.textContent || '').trim(), strategy: 'class-based'});
			}
		} catch(e) {}
	}
	
	return JSON.stringify({clicked: false, text: '', strategy: 'none'});
})()
`

// JS_RECORDER_INIT is injected via Page.AddScriptToEvaluateOnNewDocument
// to capture user actions (clicks, typing, navigation) as test steps.
// Recorded actions are stored in window.__recordedActions and polled by the backend.
// Actions are also persisted to sessionStorage before page unloads so that
// Enter-key-triggered navigations don't lose queued events.
var JS_RECORDER_INIT = `
(function() {
	// Recover actions saved before the previous page unloaded (e.g. Enter → navigation)
	try {
		var saved = JSON.parse(sessionStorage.getItem('__assure_pending_actions') || '[]');
		// Deduplicate consecutive press_key events that may have been double-recorded
		var deduped = [];
		for (var i = 0; i < saved.length; i++) {
			var cur = saved[i];
			var prev = deduped[deduped.length - 1];
			if (prev && cur.action === 'press_key' && prev.action === 'press_key' && cur.value === prev.value && cur.selector === prev.selector && Math.abs(cur.timestamp - prev.timestamp) < 500) {
				continue; // skip duplicate
			}
			deduped.push(cur);
		}
		window.__recordedActions = deduped;
		sessionStorage.removeItem('__assure_pending_actions');
	} catch(_) {
		window.__recordedActions = [];
	}
	window.__recorderActive = true;
	var inputTimers = {};
	var inputElements = {}; // track element refs for flushing debounced inputs

	function getSelector(el) {
		if (!el || el.nodeType !== 1) return '';
		if (el.getAttribute('data-testid')) return '[data-testid="' + el.getAttribute('data-testid') + '"]';
		if (el.getAttribute('data-test')) return '[data-test="' + el.getAttribute('data-test') + '"]';
		if (el.id && !/^[0-9]/.test(el.id) && el.id.length < 80) return '#' + CSS.escape(el.id);
		if (el.getAttribute('name')) return el.tagName.toLowerCase() + '[name="' + el.getAttribute('name') + '"]';
		if (el.getAttribute('aria-label')) return '[aria-label="' + el.getAttribute('aria-label') + '"]';
		if (el.getAttribute('data-comet-id')) return '[data-comet-id="' + el.getAttribute('data-comet-id') + '"]';
		var tag = el.tagName.toLowerCase();
		if (el.className && typeof el.className === 'string') {
			var cls = el.className.trim().split(/\s+/).filter(function(c) { return c.length < 40 && !/^[0-9]/.test(c); }).slice(0, 2).join('.');
			if (cls) return tag + '.' + cls;
		}
		return tag;
	}

	function getDescription(el, action) {
		var text = (el.textContent || '').trim().substring(0, 60);
		var label = el.getAttribute('aria-label') || el.getAttribute('placeholder') || el.getAttribute('name') || '';
		var tag = el.tagName.toLowerCase();
		if (action === 'click') {
			if (text) return 'Click "' + text + '"';
			if (label) return 'Click ' + label;
			return 'Click ' + tag + ' element';
		}
		if (action === 'type') {
			if (label) return 'Type into "' + label + '"';
			if (el.getAttribute('placeholder')) return 'Type into "' + el.getAttribute('placeholder') + '"';
			return 'Type into ' + tag + ' field';
		}
		if (action === 'select') {
			return 'Select value in "' + (label || tag) + '"';
		}
		return action + ' on ' + tag;
	}

	// Flush a pending debounced input timer for a given selector key,
	// recording the type action immediately.
	function flushInputTimer(key) {
		if (!inputTimers[key]) return;
		clearTimeout(inputTimers[key]);
		delete inputTimers[key];
		var el = inputElements[key];
		delete inputElements[key];
		if (!el) return;
		window.__recordedActions = window.__recordedActions.filter(function(a) {
			return !(a.action === 'type' && a.selector === key);
		});
		window.__recordedActions.push({
			action: 'type',
			selector: key,
			target: el.getAttribute('aria-label') || el.getAttribute('placeholder') || el.getAttribute('name') || '',
			value: el.value,
			description: getDescription(el, 'type'),
			timestamp: Date.now()
		});
	}

	// Flush ALL pending input timers (used before page unload)
	function flushAllInputTimers() {
		var keys = Object.keys(inputTimers);
		for (var i = 0; i < keys.length; i++) {
			flushInputTimer(keys[i]);
		}
	}

	document.addEventListener('click', function(e) {
		if (!window.__recorderActive) return;
		var el = e.target;
		if (el.tagName === 'INPUT' && (el.type === 'text' || el.type === 'email' || el.type === 'password' || el.type === 'search' || el.type === 'tel' || el.type === 'url' || el.type === 'number')) return;
		if (el.tagName === 'TEXTAREA') return;
		window.__recordedActions.push({
			action: 'click',
			selector: getSelector(el),
			target: (el.textContent || '').trim().substring(0, 80),
			value: '',
			description: getDescription(el, 'click'),
			timestamp: Date.now()
		});
	}, true);

	document.addEventListener('input', function(e) {
		if (!window.__recorderActive) return;
		var el = e.target;
		if (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA') return;
		var key = getSelector(el);
		if (inputTimers[key]) clearTimeout(inputTimers[key]);
		inputElements[key] = el; // track element ref for flushing
		inputTimers[key] = setTimeout(function() {
			delete inputTimers[key];
			delete inputElements[key];
			window.__recordedActions = window.__recordedActions.filter(function(a) {
				return !(a.action === 'type' && a.selector === key);
			});
			window.__recordedActions.push({
				action: 'type',
				selector: key,
				target: el.getAttribute('aria-label') || el.getAttribute('placeholder') || el.getAttribute('name') || '',
				value: el.value,
				description: getDescription(el, 'type'),
				timestamp: Date.now()
			});
		}, 800);
	}, true);

	document.addEventListener('change', function(e) {
		if (!window.__recorderActive) return;
		var el = e.target;
		if (el.tagName !== 'SELECT') return;
		var selectedText = el.options[el.selectedIndex] ? el.options[el.selectedIndex].text : el.value;
		window.__recordedActions.push({
			action: 'select',
			selector: getSelector(el),
			target: el.getAttribute('aria-label') || el.getAttribute('name') || '',
			value: el.value,
			description: 'Select "' + selectedText + '"',
			timestamp: Date.now()
		});
	}, true);

	document.addEventListener('keydown', function(e) {
		if (!window.__recorderActive) return;
		if (e.key === 'Enter' || e.key === 'Escape' || e.key === 'Tab') {
			var sel = getSelector(e.target);
			// Deduplicate: skip if last action is the same press_key within 500ms
			var last = window.__recordedActions[window.__recordedActions.length - 1];
			if (last && last.action === 'press_key' && last.value === e.key && last.selector === sel && (Date.now() - last.timestamp) < 500) {
				return;
			}
			// Flush any pending debounced input for this element first,
			// so the type action is recorded BEFORE the press_key action
			flushInputTimer(sel);
			window.__recordedActions.push({
				action: 'press_key',
				selector: sel,
				target: '',
				value: e.key,
				description: 'Press ' + e.key + ' key',
				timestamp: Date.now()
			});
		}
	}, true);

	// Before page unloads (e.g. Enter submitting a form and navigating),
	// flush pending input timers and persist queued actions to sessionStorage
	// so the next page can recover them.
	window.addEventListener('beforeunload', function() {
		if (!window.__recorderActive) return;
		flushAllInputTimers();
		if (window.__recordedActions && window.__recordedActions.length > 0) {
			try {
				sessionStorage.setItem('__assure_pending_actions', JSON.stringify(window.__recordedActions));
				window.__recordedActions = [];
			} catch(_) {}
		}
	});

	console.log('[Assure Recorder] Recording user actions...');
})()
`

// JS_RECORDER_POLL returns and clears the recorded actions queue.
var JS_RECORDER_POLL = `
(function() {
	var actions = window.__recordedActions || [];
	window.__recordedActions = [];
	return JSON.stringify(actions);
})()
`

// JS_RECORDER_STOP deactivates the recorder.
var JS_RECORDER_STOP = `
(function() {
	window.__recorderActive = false;
	console.log('[Assure Recorder] Recording stopped.');
})()
`
