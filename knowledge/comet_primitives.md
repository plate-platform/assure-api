```mdc
### Comet Primitive Actions
These low-level actions form the foundation of robust automation.

1. **`click(element_id)`**:
   - **Pre-condition**: Element must be visible and enabled.
   - **Execution**: Scroll into view -> Wait for stability (no animation) -> Dispatch click event.
   - **Post-condition**: Verify UI change (URL update, Modal open, Class change).
   - **Fallback**: If standard click fails, try JavaScript dispatch: `element.dispatchEvent(new MouseEvent('click', {bubbles: true}))`.

2. **`fill(field_id, value)`**:
   - **Input Types**:
     - `text/email/password`: Click field -> Clear existing -> Type character-by-character -> dispatch 'input'/'change' events.
     - `date`: Prefer setting `valueAsDate` in JS if strictly validated, otherwise type `YYYY-MM-DD`.
     - `file`: Use `setFile` primitive, do not try to click file inputs.
   - **Validation**: Trigger blur (`element.blur()`) after typing to fire validation logic.

3. **`select(dropdown_id, option)`**:
   - **Standard `<select>`**: Find `<option>` by text or value -> Set selected -> Dispatch 'change'.
   - **Custom Div-Select**: Click trigger -> Wait for dropdown options -> Click specific option element.

```
