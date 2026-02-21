## Myntra - Product Card Click

### Why It Fails
Product cards have multiple overlapping elements:
- Background image div
- Overlay div (hover state)  
- Product info div
- Quick add button (appears on hover)

### CORRECT Click Strategy
Target the product IMAGE or NAME link, not the card wrapper.

SELECTOR CANDIDATES:
- .product-base a  (product link)
- [data-refreshid] a
- .results-base li:first-child a
- article:first-child a

COORDINATE FALLBACK for first product:
- Grid layout: first product center ≈ x=200, y=380
- List layout: first product center ≈ x=400, y=250

IMPORTANT: 
- Click the ANCHOR TAG inside the card, not the card div itself
- If selector fails, use coordinates at center of product image
- After click, ALWAYS wait 3000ms for product page to load

### Add to Bag Flow
MANDATORY SEQUENCE:
1. Search → Enter → wait 3000ms
2. Click product card (anchor, not wrapper) → wait 3000ms  
3. Check for size selector → select size → wait 500ms
4. Check for popup → close if present → wait 500ms
5. Click ADD TO BAG → wait 1000ms
6. Verify: look for "Added to bag" toast OR "GO TO BAG" button
