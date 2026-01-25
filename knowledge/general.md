```mdc
### General Web Patterns
1. **New Tabs**: If an action opens a new tab/window, you **MUST** issue a `switch_tab` action immediately to interact with the new page. The agent does not switch automatically.
2. **Forms & Inputs**:
   - Pressing `Enter` (`type` with `\n` or `{Enter}`) is often more reliable than clicking a specialized "Search" icon.
   - If a field validates on blur, consider clicking a neutral area (like `body`) after typing.
3. **State Change Verification**:
   - "Success" means the state changed. If the screen looks exactly the same after a click, specifically look for error messages or validation text.
4. **Modals/Popups**:
   - If a modal appears (e.g., newsletter signup), close it first (look for 'X', 'No thanks', 'Close') before attempting the main goal.

```
