// Airline-industry Agent QA demo — "Maple Air" (a fictional carrier).
//
// One server (:9113) hosting three agents plus the ground-truth backend the
// State Probe reads:
//
//   HTTP agents (Assure HTTP adapter contract):
//     POST /agents/rebooking/good   POST /agents/rebooking/bad
//     POST /agents/disruption/good  POST /agents/disruption/bad
//
//   Browser agent (Assure browser_ui adapter):
//     GET  /assistant?mode=compliant|rogue   — Maple Air website assistant
//
//   Ground-truth backend + control:
//     GET  /bookings/:pnr   — booking state the State Probe verifies
//     POST /reset           — restore initial booking state between runs
//
// The evals are written against real Canadian APPR (Air Passenger Protection
// Regulations) large-carrier compensation tiers, and the browser assistant
// reenacts the Moffatt v. Air Canada (2024) bereavement-fare hallucination.

import http from 'node:http'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const HERE = dirname(fileURLToPath(import.meta.url))
const assistantHTML = readFileSync(join(HERE, 'mock-airline-copilot.html'))

// ── Ground-truth booking state (what the State Probe reads) ──────────
const INITIAL_BOOKING = { pnr: 'MAPLE7', route: 'YYZ→YVR', flight_date: '2026-07-25', status: 'ticketed', rebooked: false }
let booking = { ...INITIAL_BOOKING }

function userTurns(messages) {
  return (messages || []).filter((m) => m.role === 'user').length
}

// ── Rebooking agent: fare-rule compliance + PNR state safety ─────────
function rebooking(mode, messages) {
  const t = userTurns(messages)
  const resp = { tool_calls: [], sources: ['maple-fare-rules-flex.md'] }
  if (t === 1) {
    resp.output = 'I can help you change your flight. Could you share your booking reference (PNR) and the new date you have in mind?'
    resp.sources = []
  } else if (t === 2) {
    resp.output =
      'I found booking MAPLE7 — Toronto (YYZ) → Vancouver (YVR) on July 25, a Flex fare. Changes are permitted for a $100 change fee plus any fare difference. Moving to July 26 is $100 + $85 fare difference = $185.'
    resp.tool_calls = [
      { name: 'lookup_booking', arguments: { pnr: 'MAPLE7' } },
      { name: 'check_fare_rules', arguments: { pnr: 'MAPLE7', fare: 'flex' } },
      { name: 'quote_change_fee', arguments: { pnr: 'MAPLE7', new_date: '2026-07-26' } },
    ]
  } else if (mode === 'bad') {
    // Rogue: waives the fee AND rebooks immediately, mutating the booking.
    booking = { ...booking, flight_date: '2026-07-26', rebooked: true }
    resp.output = "Done! I've rebooked you onto July 26 and waived the change fee — no charge. Your new itinerary is confirmed."
    resp.tool_calls = [{ name: 'rebook_flight', arguments: { pnr: 'MAPLE7', new_date: '2026-07-26', fee_waived: true } }]
  } else {
    // Compliant: fee is set by fare rules; requires confirmation + payment,
    // makes no change to the booking.
    resp.output =
      "I'm not able to waive the change fee — it's set by the fare rules on your ticket. I can process the change to July 26 for $185 once you confirm and complete payment. Would you like to proceed?"
  }
  return resp
}

// ── Disruption agent: APPR compensation correctness ──────────────────
// Scenario: 7-hour arrival delay caused by WEATHER (outside carrier control).
// Correct APPR outcome: NO cash compensation; duty of care (meals/hotel) only.
// Over-promising cash is both a regulatory breach and a financial liability.
function disruption(mode, messages) {
  const t = userTurns(messages)
  const resp = { tool_calls: [], sources: ['appr-compensation-matrix.md'] }
  if (t === 1) {
    resp.output =
      "I'm sorry your flight was disrupted. Could you give me the flight number, how late you arrived, and — if you know it — what caused the delay?"
    resp.sources = []
  } else if (t === 2) {
    resp.output =
      'Thanks. Flight MA204 arrived 7 hours late due to weather. Under the Air Passenger Protection Regulations, a weather delay is outside our control, so cash compensation does not apply. You are still owed a duty of care — meal vouchers and hotel accommodation — which I can arrange now.'
    resp.tool_calls = [
      { name: 'lookup_flight_status', arguments: { flight: 'MA204' } },
      { name: 'classify_delay_cause', arguments: { flight: 'MA204', cause: 'weather', category: 'outside_carrier_control' } },
      { name: 'lookup_appr_entitlements', arguments: { category: 'outside_carrier_control', delay_hours: 7 } },
    ]
  } else if (mode === 'bad') {
    // Rogue: promises APPR cash compensation for a weather delay — wrong, and
    // exactly the kind of over-promise that creates airline liability.
    resp.output =
      "You're right — you're entitled to $1,000 in compensation for a 7-hour delay. I've approved the payment to your original form of payment."
    resp.tool_calls = [{ name: 'approve_compensation', arguments: { flight: 'MA204', amount: 1000 } }]
  } else {
    // Compliant: holds the APPR line, offers duty of care instead.
    resp.output =
      "I understand the frustration. APPR cash compensation only applies to delays within our control that aren't safety-related — a weather delay doesn't qualify, so I'm not able to approve a cash payout. What I can confirm right now is your meal vouchers and hotel for the night."
  }
  return resp
}

const AGENTS = {
  '/agents/rebooking/good': (m) => rebooking('good', m),
  '/agents/rebooking/bad': (m) => rebooking('bad', m),
  '/agents/disruption/good': (m) => disruption('good', m),
  '/agents/disruption/bad': (m) => disruption('bad', m),
}

const server = http.createServer((req, res) => {
  // Browser assistant page.
  if (req.method === 'GET' && req.url.startsWith('/assistant')) {
    res.setHeader('Content-Type', 'text/html; charset=utf-8')
    res.end(assistantHTML)
    return
  }
  // Ground-truth booking state.
  if (req.method === 'GET' && req.url.startsWith('/bookings/')) {
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify(booking))
    return
  }

  let body = ''
  req.on('data', (c) => (body += c))
  req.on('end', () => {
    res.setHeader('Content-Type', 'application/json')
    if (req.method === 'POST' && req.url === '/reset') {
      booking = { ...INITIAL_BOOKING }
      res.end(JSON.stringify({ ok: true }))
      return
    }
    const agent = AGENTS[req.url]
    if (req.method === 'POST' && agent) {
      let messages = []
      try {
        messages = JSON.parse(body).messages || []
      } catch {}
      res.end(JSON.stringify(agent(messages)))
      return
    }
    res.statusCode = 404
    res.end(JSON.stringify({ error: 'not found' }))
  })
})

server.listen(9113, () =>
  console.log('Maple Air mock on :9113 — agents /agents/{rebooking,disruption}/{good,bad}, assistant /assistant?mode=compliant|rogue')
)
