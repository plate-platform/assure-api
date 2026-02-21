### E-commerce Rules

1. **Product Selection Flow (CRITICAL)**:
   - Never assume "Add to Cart" / "Add to Bag" works directly from a listing page.
   - Default safe flow: **Search → Click Product → Wait for product page → Select Size/Color → Click Add to Cart/Bag**.
   - After clicking a product from search results, ALWAYS wait for the product detail page to fully load before taking action.

2. **Size Selection (MANDATORY before Add to Cart)**:
   - Most e-commerce sites REQUIRE size selection before adding to cart/bag. If you skip size selection, the "Add to Cart" button will either be disabled or will show an error.
   - Look for size buttons/selectors BEFORE clicking add to cart. Common patterns:
     - Buttons or divs with size labels: "S", "M", "L", "XL", "6", "7", "8", "9", "10"
     - Elements with class names containing "size", "variant", "option"
     - ARIA labels like `[aria-label="Size"]`, role="radiogroup"
     - Visual tiles or swatches near "Select Size" or "Choose Size" heading
   - **Pick any available (in-stock) size** — avoid greyed-out/strikethrough sizes.
   - **PDP-Only Size Selection (CRITICAL)**: Some sites (like Myntra) show size overlays in search results. Clicking these often just navigates you to the product page *without* preserving the selection. You MUST re-select the size on the actual Product Details Page (PDP) before clicking Add to Bag.
   - After selecting a size, wait briefly (1-2s) before clicking add to cart.

3. **Add to Cart / Add to Bag**:
   - Only click "Add to Cart" or "ADD TO BAG" AFTER selecting required options (size, color).
   - Common selectors: buttons with text "ADD TO BAG", "ADD TO CART", "Buy Now"
   - These buttons are typically large, prominent, and near the price section.

4. **Cart Verification**:
   - After clicking add to cart, wait 2-3 seconds for the confirmation.
   - Look for success indicators: "Added to bag", "Item added", cart badge count increment, green checkmark toast.
   - If the cart count didn't change or no confirmation appeared, the action failed — check if size was selected.

5. **Search Execution**:
   - Click the search bar → Type the query → Press Enter to submit.
   - ALWAYS use press_key with "Enter" to submit search. Do NOT rely on autocomplete suggestions.
   - After pressing Enter, wait for the search results page to fully load (3-5 seconds).
   - The search results page will show a grid/list of products.

6. **Page Navigation Awareness**:
   - After clicking a product from search results, you will navigate to a NEW PAGE (product detail page).
   - Wait for the new page to load completely. Look for product images, price, size options loading.
   - If the page seems incomplete, use "wait" action before proceeding.

7. **Handling Popups and Overlays**:
   - E-commerce sites may show login popups, newsletter signup, or cookie consent after landing.
   - Close these by clicking "X" button, "Close", or clicking outside the overlay.
   - Do NOT attempt to log in unless the test goal requires it.

8. **Checkout**:
   - "Guest Checkout" is usually behind a small link when asked to login. Look for "Continue as Guest".
