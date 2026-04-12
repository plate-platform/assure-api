package services

// JS_GENERATE_ROBUST_SELECTOR takes a Comet ID and returns the best technical selector
// It runs in the browser context where the element exists.
const JS_GENERATE_ROBUST_SELECTOR = `
(function(cometID) {
    // Helper to find element by Comet ID
    function findElement(id) {
        // Deep search including Shadow DOM
        function search(root) {
            const el = root.querySelector('[data-comet-id="' + id + '"]');
            if (el) return el;
            
            const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT);
            while (walker.nextNode()) {
                const node = walker.currentNode;
                if (node.shadowRoot) {
                    const found = search(node.shadowRoot);
                    if (found) return found;
                }
            }
            return null;
        }
        return search(document);
    }

    const el = findElement(cometID);
    if (!el) return null;

    // --- HEURISTICS ---

    // 1. ID (if stable)
    if (el.id) {
        // Heuristic: ignore IDs with numbers > 5 digits or UUID-like patterns
        const isDynamic = /\d{5,}/.test(el.id) || /-[a-f0-9]{8}-/.test(el.id);
        if (!isDynamic) {
            return '#' + el.id; // CSS ID selector
        }
    }

    // 2. Name (for inputs)
    if (el.name) {
        return el.tagName.toLowerCase() + '[name="' + el.name + '"]';
    }

    // 3. Placeholder (for inputs)
    if (el.placeholder) {
        return '//' + el.tagName.toLowerCase() + '[@placeholder="' + el.placeholder + '"]';
    }

    // 4. Aria Label
    if (el.getAttribute('aria-label')) {
        return '//' + el.tagName.toLowerCase() + '[@aria-label="' + el.getAttribute('aria-label') + '"]';
    }

    // 5. Text Content (for buttons/links/labels)
    // Only if text is reasonably short and uniqueish
    const text = el.innerText || el.textContent;
    if (text && text.trim().length > 0 && text.length < 50) {
        const cleanText = text.trim().replace(/'/g, "\\'"); // Escape single quotes
        // Check if unique (simplistic check)
        // We return an XPath that handles "contains"
        return "//" + el.tagName.toLowerCase() + "[contains(text(), '" + cleanText + "')]";
    }

    // 6. Data Attributes (often used for testing)
    const testAttrs = ['data-testid', 'data-test', 'data-cy', 'data-qa'];
    for (let attr of testAttrs) {
        if (el.hasAttribute(attr)) {
            return '[' + attr + '="' + el.getAttribute(attr) + '"]';
        }
    }

    // 7. Fallback: Full CSS Path (Simplified)
    // This is brittle but better than nothing.
    // Ideally we would trigger a sophisticated unique-selector generator here.
    function getCssPath(el) {
        if (!(el instanceof Element)) return;
        const path = [];
        while (el.nodeType === Node.ELEMENT_NODE) {
            let selector = el.nodeName.toLowerCase();
            if (el.id) {
                selector += '#' + el.id;
                path.unshift(selector);
                break;
            } else {
                let sib = el, nth = 1;
                while (sib = sib.previousElementSibling) {
                    if (sib.nodeName.toLowerCase() == selector) nth++;
                }
                if (nth != 1) selector += ":nth-of-type("+nth+")";
            }
            path.unshift(selector);
            el = el.parentNode;
        }
        return path.join(" > ");
    }

    	return getCssPath(el);
})
`

// JS_ROBUST_CLICK handles the JS side of the Sandwich Strategy
const JS_ROBUST_CLICK = `
(function(selector, cometID, clickType) {
    function findElement() {
        // 1. Try Comet ID if provided
        if (cometID) {
             const el = document.querySelector('[data-comet-id="' + cometID + '"]');
             if (el) return el;
        }

        // 2. Try Selector
        try {
            if (selector.startsWith('//')) {
                 const result = document.evaluate(selector, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
                 return result.singleNodeValue;
            } else {
                 return document.querySelector(selector);
            }
        } catch (e) { return null; }
    }

    const element = findElement();
    if (!element) return { success: false, error: 'Element not found' };

    // 3. Sanitize: Remove target="_blank"
    if (element.tagName === 'A' && element.getAttribute('target') === '_blank') {
        element.removeAttribute('target');
    }

    // 4. Scroll to center
    element.scrollIntoView({block: 'center', inline: 'center'});

    // 5. Get Coordinates
    const rect = element.getBoundingClientRect();
    const x = rect.left + rect.width / 2;
    const y = rect.top + rect.height / 2;

    if (rect.width === 0 || rect.height === 0) {
         return { success: false, error: 'Element is not visible (zero size)' };
    }

    // 6. Dispatch Events (Bubbling)
    let button = 0; // Left
    let buttons = 1; // Left
    let eventTypeClick = 'click';
    
    if (clickType === 'right') {
        button = 2;
        buttons = 2;
        eventTypeClick = 'contextmenu';
    }

    const eventOptions = {
        view: window,
        bubbles: true,
        cancelable: true,
        clientX: x,
        clientY: y,
        screenX: window.screenX + x,
        screenY: window.screenY + y,
        button: button,
        buttons: buttons
    };

    // For double-click: use elementFromPoint so events fire on the precise child element
    // (e.g. <label> inside a <li>) rather than the matched container. This is critical
    // for event-delegated handlers (jQuery, React) that check event.target.
    const dispatchTarget = (clickType === 'double' || clickType === 'triple')
        ? (document.elementFromPoint(x, y) || element)
        : element;

    const events = ['pointerdown', 'mousedown', 'pointerup', 'mouseup', eventTypeClick];

    if (clickType === 'double' || clickType === 'triple') {
        events.push('dblclick');
    }

    const clickCycles = (clickType === 'triple') ? 3 : (clickType === 'double' ? 2 : 1);

    for (let i = 1; i <= clickCycles; i++) {
        events.forEach(eventType => {
            let event;
            const cycleOptions = { ...eventOptions, detail: i };
            if (eventType.startsWith('pointer')) {
                event = new PointerEvent(eventType, { ...cycleOptions, pointerId: 1, pointerType: 'mouse', isPrimary: true });
            } else {
                event = new MouseEvent(eventType, cycleOptions);
            }
            dispatchTarget.dispatchEvent(event);
        });
    }

    // 7. Force Click (only for standard left click to be safe, standard click handles navigation)
    if (clickType !== 'right' && clickType !== 'double' && clickType !== 'triple' && element.click) {
        element.click();
    }

    return {
        success: true,
        x: x,
        y: y,
        message: 'Dispatched events for ' + (clickType || 'left') + ' click'
    };
})
`
