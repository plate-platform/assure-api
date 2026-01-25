```mdc
### Advanced Form Handling (Comet Logic)

1. **Smart Input Detection**:
   - **Labels**: Always associate inputs with their `label` text. If an input has no ID, find the `label` with `for` attribute or containment.
   - **Placeholders**: Use as secondary confirmation of field purpose.
   - **Icons**: Search inputs often have a magnifying glass icon; Date inputs have a calendar icon.

2. **Complex Dates & Time**:
   - **React-Datepicker**: These rarely accept direct typing.
     - Action: Click Input -> Wait for `.react-datepicker` -> Click specific Day/Month/Year elements.
   - **Native `<input type="date">`**:
     - Action: Format value as ISO (`YYYY-MM-DD`) and set directly via JS or type numeric sequence without separators if masked.

3. **Shadow DOM**:
   - If an element is within a Shadow Root, you MUST pierce the shadow boundary.
   - Selector format: `host-element >>> internal-element` (if supported) or use JS to traverse `shadowRoot`.

4. **CAPTCHA / Anti-Bot**:
   - **Detection**: Look for `iframe` with `g-recaptcha`, `h-captcha`, or challenges.
   - **Action**: Pause and Alert User. Do not attempt to solve automated CAPTCHAs blindly.

```
