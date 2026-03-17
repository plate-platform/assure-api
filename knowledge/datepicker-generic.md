# Generic Datepicker Rules — WIDGET CONVENTION

## CRITICAL: How to select dates in any calendar/datepicker

When you need to select a date in a calendar popup, **DO NOT** try to click individual day cells
using `aria-label` selectors. The executor has a built-in datepicker handler that navigates months
and selects days automatically.

## MANDATORY: Use the `metadata` field

For **any** date selection action, you MUST return a `click` action on the **date field container**
(the element that opens the calendar), with the target date encoded in `metadata`:

```json
{
  "action": "click",
  "target": "Select departure date February 28, 2026",
  "selector": "[data-comet-id='128']",
  "selector_type": "css",
  "description": "Select departure date Feb 28, 2026",
  "metadata": {
    "widget": "datepicker",
    "date": "2026-02-28"
  }
}
```

### Rules:
1. **`metadata.widget`** MUST be `"datepicker"` — this tells the executor to use the calendar handler.
2. **`metadata.date`** MUST be in `YYYY-MM-DD` format (e.g., `"2026-02-28"`).
3. **`selector`** should point to the date field container or trigger button — NOT an individual day cell.
4. The executor will:
   - Click the field to open the calendar
   - Automatically navigate to the correct month/year using Next/Previous buttons
   - Click the correct day cell
5. **DO NOT** emit separate steps for "open calendar", "navigate to month", "click day".
   A single `click` with `metadata.widget="datepicker"` handles everything.
6. **DO NOT** use `aria-label` selectors for specific dates (e.g., `[aria-label*='February 28, 2026']`).
   These are fragile and depend on exact formatting. Use the widget convention instead.

### When the goal does NOT specify a date
If no date is given in the goal, omit `metadata.date` and let the executor keep whatever date is pre-filled.

### Identifying date fields
Date fields are typically:
- Elements with labels like "Departure date", "Return date", "Check-in", "Check-out"
- Input fields near calendar icons
- Elements that, when clicked, open a calendar/date picker overlay
