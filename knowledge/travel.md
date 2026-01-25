```mdc
### Travel & Booking Rules
1. **Date Pickers**:
   - Date inputs are often read-only. You must click them to open the calendar widget.
   - Return Date must always be *after* Departure Date.
   - If typing dates manually, use specific formats like `MM/DD/YYYY` or `YYYY-MM-DD` and press Enter.
2. **Passenger Selection**:
   - Defaults to 1 Adult. Look for "+" or "Add" buttons to increase count.
3. **Search Results**:
   - "Select Flight" often acts as a toggle. Click once to select, click again to deselect.
   - Watch for loading overlays (spinners) after clicking "Search". Use `wait` steps if necessary.

```
