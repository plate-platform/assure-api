```mdc
### E-commerce Rules
1. **Product Selection Flow**:
   - Never assume "Add to Cart" works directly from a listing page unless explicitly designed that way (e.g. quick add).
   - Default safe flow: Click Product -> Select Options (Size/Color) -> Add to Cart.
2. **Size Selection**:
   - Always look for size selectors *before* clicking add to cart.
   - Common selectors: `[aria-label="Size"]`, `.size-swatch`, text content "S", "M", "L".
3. **Cart Verification**:
   - Verify cart addition by checking the "Cart Count" badge or a success toast message.
   - If the cart count didn't increment, the action failed.
4. **Checkout**:
   - "Guest Checkout" is usually hidden behind a small link or button when asked to login. Look for "Continue as Guest".
5. **Search**:
   - Prefer typing the query and pressing 'Enter' (`\n`) to submit the search. This is more reliable than clicking suggestions.
   - If you must click a suggestion, ensure it is from the active search dropdown (check for `role="listbox"` or interaction classes) and not a generic navigation link.

```
