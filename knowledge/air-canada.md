# Air Canada - Complete Booking Flow Rules

## CRITICAL: Element Selection Policy
The site has an unstable Comet Tree (IDs sometimes point to header search or logo).
- **MANDATORY**: Use the specific CSS IDs provided below as your PRIMARY selector.
- **DO NOT** use elements in the header area (Logo, Site Search, Menu) for flight inputs.
- **IGNORE** Comet IDs 0-50 for flight search actions.

## RULE 10: Stuck State Recovery — "From" field open with placeholder

IF the screenshot shows:
- "From" field tooltip open with text "Enter the city name, airport code, province or country/region"
- No text typed yet in the field
- Round-trip still shown (One-way not applied)

This means a previous step clicked the From field but didn't type. DO NOT click the field again.
**IMMEDIATE RECOVERY BATCH:**
```json
[
  {"action": "press_key", "value": "Escape", "selector": "body", "description": "Close open From field dropdown"},
  {"action": "click", "selector": "#bkmgFlights-trip-selector_tripTypeBtn", "description": "Open Trip Type dropdown"},
  {"action": "click", "selector": "[data-comet-id='121']", "description": "Select One-way"},
  {"action": "press_key", "value": "Escape", "selector": "body", "description": "Dismiss trip type dropdown"},
  {"action": "type", "selector": "[id*='flightsOriginLocation'][id*='LocationContainer']", "value": "Toronto", "description": "Type Toronto"},
  {"action": "wait", "value": "1500"},
  {"action": "click", "selector": "#flightsOriginLocationSearchResult0", "description": "Select Toronto suggestion"}
]
```

## RULE 9: Post-Option-Click Dropdown Dismissal (MANDATORY)

After clicking any dropdown option (e.g., "One-way", "Round Trip"), Air Canada's trip-type selector
does NOT automatically close. The system will auto-send Escape after option clicks when a listbox
is still open — but if the AI is generating the batch manually, it MUST include this action:

```json
{"action": "press_key", "value": "Escape", "selector": "body", "description": "Dismiss trip type dropdown"}
```

This step must immediately follow ANY trip-type option click in the batch.
Without it, the dropdown stays open, intercepts subsequent clicks, and causes repeated failures.

## RULE 1: Calendar State Detection (HIGHEST PRIORITY)

IF the screenshot shows a calendar overlay:
- The date picker is ALREADY OPEN.
- **IMMEDIATE ACTION**: Click the target date tile (Selector: `[aria-label*='March 6, 2026']`).
- Do NOT click the date field again.

## RULE 2: Date Calculation
March 6, 2026 is 2 weeks from today (Feb 20).

## RULE 3: Date Selection (MANDATORY SEQUENCE)

1. IF calendar CLOSED: Click `[data-comet-id='138']` or `#bkmgFlights-travelDates_1`
2. IF calendar OPEN: Click `[aria-label*='March 6, 2026']`
   Coordinate fallback: `[921, 539]`

## RULE 4: Departing From / Arriving To Fields

### CORRECT SELECTORS
- **OUTER container**: `[id*="flightsOriginLocation"][id*="LocationContainer"]` (Departing) / `[id*="flightsDestinationLocation"][id*="LocationContainer"]` (Arriving)
- **INNER input**: `[id="flightsOriginLocation"]` / `[id="flightsDestinationLocation"]` (Hidden, Visible=0)
- **CLEAR button**: `[id*="flightsOrigin"] [aria-label*="lear"]` (Departing) / `[id*="flightsDestination"] [aria-label*="lear"]` (Arriving)

### MANDATORY SEQUENCE for Autocomplete
You MUST return these actions in a SINGLE decision (batched) to ensure reliability.

**DO NOT include a separate "clear" click step.** The × clear button only appears AFTER the field
has focus and contains text. Clicking it on an empty/unfocused field always fails (Found=0).
The system clears the field automatically before typing. Go straight to `type`.

1. **Type City**: 
   - Action: `type` on `[id*="flightsOriginLocation"][id*="LocationContainer"]` (Departing) or `[id*="flightsDestinationLocation"][id*="LocationContainer"]` (Arriving)
   - **DO NOT** type airport codes like "YYZ". Type "Toronto" or "Vancouver".
   - Action: `wait` value `1500` (Wait for dropdown)

2. **Select Suggestion**:
   - Action: `click` on `#flightsOriginLocationSearchResult0` (Departing) or `#flightsDestinationLocationSearchResult0` (Arriving)
   - **CRITICAL**: These end in numbers (0,1). Do NOT resolve to Comet IDs.
   - Action: `wait` value `500`

## RULE 5: Autocomplete Suggestion Selectors - CRITICAL

Selectors like `#flightsOriginLocationSearchResult0` and `#flightsDestinationLocationSearchResult0` must be used as raw CSS.

### Coordinate Fallbacks (Last Resort)
- **Departure first suggestion**: `[403, 510]`
- **Destination first suggestion**: `[700, 570]`

### Dependency Rule
If the Destination container is hidden (`Found=0`), it means Departure was NOT properly confirmed.
Do NOT retry Destination; go back and re-confirm Departure by clicking the suggestion again.

### Repeated Value Rule
If the field shows a city name repeated twice (e.g., "TorontoToronto"), clear the field completely (even if not explicitly told) and retype the single city name. This is caused by a retry without clearing.

## RULE 6: Full Booking Flow Sequence (EXACT BATCH)

Recommended Batch for AI:
```json
[
  {"action": "click", "selector": "#bkmgFlights-trip-selector_tripTypeBtn", "description": "Open Trip Type dropdown"},
  {"action": "click", "selector": "[data-comet-id='121']", "description": "Select One-way"},
  {"action": "press_key", "value": "Escape", "selector": "body", "description": "Dismiss trip type dropdown"},
  {"action": "type", "selector": "[id*='flightsOriginLocation'][id*='LocationContainer']", "value": "Toronto", "description": "Type Toronto in Departing field"},
  {"action": "wait", "value": "1500"},
  {"action": "click", "selector": "#flightsOriginLocationSearchResult0", "description": "Select Toronto suggestion"},
  {"action": "wait", "value": "500"},
  {"action": "type", "selector": "[id*='flightsDestinationLocation'][id*='LocationContainer']", "value": "Vancouver", "description": "Type Vancouver in Arriving field"},
  {"action": "wait", "value": "1500"},
  {"action": "click", "selector": "#flightsDestinationLocationSearchResult0", "description": "Select Vancouver suggestion"},
  {"action": "wait", "value": "500"},
  {"action": "click", "selector": "#bkmgFlights-travelDates_1", "description": "Open Calendar"},
  {"action": "click", "selector": "[aria-label*='March 6, 2026']", "description": "Select March 6 date"},
  {"action": "click", "selector": ".container__find-btn", "description": "Click Search"}
]
```

## RULE 7: Search Verification
Only click Search when:
✓ Departing says "Toronto YYZ"
✓ Arriving says "Vancouver YVR"
✓ Calendar is CLOSED (date selected)
✓ Trip Type is "One-way"

## RULE 8: Pre-Type Field State — MANDATORY

The system automatically clears the field before typing. You do NOT need to click the × button as a separate step.

**Why**: The × clear button only renders AFTER the field has focus AND contains text.
Clicking it on an empty or unfocused field always returns Found=0 and wastes retries.

The correct approach:
1. Simply emit a `type` action on the container selector.
2. The system will: focus the field → read current value → clear if non-empty → type the new value.
3. If a "CityCity" duplication appears despite this, it means a previous retry didn't clear. In that case, the system's internal retry logic handles it — do NOT add extra clear clicks to the batch.

The × button (`[aria-label*="lear"]`) should ONLY be used if the field is visibly stuck showing
old text AND the `type` action has already failed. Even then, only click it AFTER focusing the field first.
