```mdc
### Intelligent Navigation & Flow Control

1. **Dynamic Content Loading (SPA)**:
   - **Rule**: "Done" is not when the click returns, but when the page *settles*.
   - **Indicators**:
     - Progress Bars (`nprogress`, `loading-bar`).
     - Skeleton Screens (gray pulse elements).
     - Spinner Icons (`fa-spin`, `loading`).
   - **Action**: After navigation, wait for these indicators to disappear before interacting.

2. **Tab Management**:
   - **Behavior**: `target="_blank"` links open new tabs.
   - **Rule**: The agent stays on the *original* tab by default.
   - **Action**: If a click opens a new tab, strictly execute `switch_tab(new_tab_index)` immediately to follow the user flow.

3. **Popups & Overlays**:
   - **Interruption**: Modals (newsletter, cookies) block interaction.
   - **Strategy**:
     - Detect `z-index` overlays covering the viewport.
     - Look for "Close", "X", "No Thanks", "Accept All".
     - Dismiss *before* attempting the core task.

4. **Hrefs**:
   - `mailto:` links: Do not click. Copy the email address instead.
   - `tel:` links: Do not click. Extract phone number.

```
