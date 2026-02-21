#!/bin/bash
curl -X POST http://localhost:8085/api/v1/execute-autonomous \
  -H "Content-Type: application/json" \
  -d '{
    "goal": "Navigate to https://www.myntra.com/. Search for \"Men T-Shirt\". Click on the first product to go to its details page. On the PDP, select a size (e.g. M) and click \"ADD TO BAG\". Verify the item is added.",
    "url": "https://www.myntra.com/"
  }'
