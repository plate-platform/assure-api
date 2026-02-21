#!/bin/bash
curl -X POST http://localhost:8085/api/v1/execute-autonomous \
  -H "Content-Type: application/json" \
  -d '{
    "goal": "Navigate to https://www.aircanada.com/. Search for one-way flights from YYZ (Toronto) to YVR (Vancouver) for a date 2 weeks from today.",
    "url": "https://www.aircanada.com/",
    "max_steps": 40
  }'
