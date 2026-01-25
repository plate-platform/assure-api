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
