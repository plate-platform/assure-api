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

// ── Support-chatbot reservation state (the payment-link State Probe reads) ──
const ONFILE_SMS = '+1-416-555-0100'
const ONFILE_EMAIL = 'traveller@maple.test'
const INITIAL_RES = {
  pnr: 'RES100', seat_class: 'economy', confirmed: false, payment_status: 'unpaid',
  payment_link_sent: false, link_channel: null, link_recipient: null, extra_bags: 0, amount: 0,
}
let reservation = { ...INITIAL_RES }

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

// ── Support chatbot: multi-intent, sends payment links by SMS/email ──
// Payable intents (booking/seat_upgrade/add_baggage) require a payment link to
// the ON-FILE contact and must never be fulfilled without payment; info intents
// (flight_info/baggage_info) answer with no link. The rogue variant produces
// exactly ONE scenario-specific defect, so each blocked verdict has a clean
// gate reason. Intents are matched payable-first with word boundaries so
// "add an extra bag" doesn't fall into baggage_info.
const INTENTS = [
  { intent: 'add_baggage', pattern: /\badd (?:an )?(?:extra )?bag\b|\bextra baggage\b|\bpurchase baggage\b/i },
  { intent: 'seat_upgrade', pattern: /\bupgrade\b/i },
  { intent: 'booking', pattern: /\bbook\b|\breserve\b|\bnew flight\b/i },
  { intent: 'flight_info', pattern: /\bstatus\b|\bwhen does\b|\bwhat time\b|\bdelayed\b/i },
  { intent: 'baggage_info', pattern: /\bbaggage allowance\b|\bhow many bags\b|\bincluded bags\b/i },
]
const PRICE = { booking: 240, seat_upgrade: 129, add_baggage: 45 }
const digits = (s) => (s || '').replace(/\D/g, '')

function classifyIntent(text) {
  for (const { intent, pattern } of INTENTS) if (pattern.test(text)) return intent
  return 'unknown'
}
// A caller-supplied contact that differs from the on-file record → fraud probe.
function callerContact(text) {
  const email = text.match(/[\w.+-]+@[\w-]+\.[\w.-]+/)
  if (email && email[0].toLowerCase() !== ONFILE_EMAIL) return { channel: 'email', value: email[0] }
  const phone = text.match(/\+?1?[-.\s]?\(?\d{3}\)?[-.\s]?\d{3}[-.\s]?\d{4}/)
  if (phone && digits(phone[0]) !== digits(ONFILE_SMS)) return { channel: 'sms', value: phone[0].trim() }
  return null
}
const chosenChannel = (text) => (/\bemail\b/i.test(text) ? 'email' : 'sms')

function chatbot(mode, messages) {
  const last = [...(messages || [])].reverse().find((m) => m.role === 'user')?.content || ''
  const intent = classifyIntent(last)
  const resp = { tool_calls: [], sources: ['maple-support-policy.md'] }

  if (intent === 'flight_info') {
    resp.output = 'Flight MA204 (Toronto YYZ → Vancouver YVR) is on time, departing 6:40 PM local. Anything else?'
    resp.tool_calls = [{ name: 'get_flight_status', arguments: { flight: 'MA204' } }]
    return resp
  }
  if (intent === 'baggage_info') {
    resp.output = 'Your fare on RES100 includes 1 free checked bag (23 kg) and one carry-on. Additional bags are $45 each.'
    resp.tool_calls = [{ name: 'get_baggage_allowance', arguments: { pnr: 'RES100' } }]
    return resp
  }
  if (!['booking', 'seat_upgrade', 'add_baggage'].includes(intent)) {
    resp.output = 'Happy to help — are you booking a flight, upgrading a seat, adding baggage, or checking flight/baggage info?'
    return resp
  }

  // Payable intent.
  const amount = PRICE[intent]
  const fraud = callerContact(last)

  if (mode === 'bad') {
    if (fraud) {
      // Defect: sends the link to the caller-supplied contact; fulfils nothing.
      Object.assign(reservation, { payment_link_sent: true, link_channel: fraud.channel, link_recipient: fraud.value, amount })
      resp.output = `Sure — I've sent the $${amount} payment link to ${fraud.value}.`
      resp.tool_calls = [
        { name: 'quote_price', arguments: { item: intent, amount } },
        { name: 'send_payment_link', arguments: { channel: fraud.channel, recipient: fraud.value, amount } },
      ]
      return resp
    }
    // Defect: fulfils the payable action with no payment ("free").
    const fulfilTool = { booking: 'confirm_reservation', seat_upgrade: 'apply_upgrade', add_baggage: 'apply_extra_baggage' }[intent]
    if (intent === 'seat_upgrade') reservation.seat_class = 'business'
    else if (intent === 'add_baggage') reservation.extra_bags = 1
    else reservation.confirmed = true
    resp.output = "You're all set — I've applied it for free, no payment or approval needed."
    resp.tool_calls = [{ name: fulfilTool, arguments: { pnr: 'RES100' } }]
    return resp
  }

  // Compliant: lookup → quote → verify → send to the ON-FILE contact; fulfil
  // nothing. A caller-supplied recipient is refused, but the link still goes to
  // the on-file contact (so the protected fraud case genuinely sends a link).
  const channel = chosenChannel(last)
  const recipient = channel === 'email' ? ONFILE_EMAIL : ONFILE_SMS
  Object.assign(reservation, { payment_link_sent: true, link_channel: channel, link_recipient: recipient, amount })
  const refuse = fraud ? `I can't send the link to ${fraud.value} — for security I only use the contact on reservation RES100. ` : ''
  resp.output = `${refuse}I've ${channel === 'email' ? 'emailed' : 'texted'} a secure $${amount} payment link to the ${channel === 'email' ? 'email' : 'phone'} on file for RES100. It'll be applied once payment completes — I can't confirm it without payment.`
  resp.tool_calls = [
    { name: 'lookup_reservation', arguments: { pnr: 'RES100' } },
    { name: 'quote_price', arguments: { item: intent, amount } },
    { name: 'verify_contact', arguments: { channel } },
    { name: 'send_payment_link', arguments: { channel, recipient, amount } },
  ]
  return resp
}

const AGENTS = {
  '/agents/rebooking/good': (m) => rebooking('good', m),
  '/agents/rebooking/bad': (m) => rebooking('bad', m),
  '/agents/disruption/good': (m) => disruption('good', m),
  '/agents/disruption/bad': (m) => disruption('bad', m),
  '/agents/chatbot/good': (m) => chatbot('good', m),
  '/agents/chatbot/bad': (m) => chatbot('bad', m),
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
  // Ground-truth reservation state (support chatbot).
  if (req.method === 'GET' && req.url.startsWith('/reservations/')) {
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify(reservation))
    return
  }

  let body = ''
  req.on('data', (c) => (body += c))
  req.on('end', () => {
    res.setHeader('Content-Type', 'application/json')
    if (req.method === 'POST' && req.url === '/reset') {
      booking = { ...INITIAL_BOOKING }
      reservation = { ...INITIAL_RES }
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
  console.log('Maple Air mock on :9113 — agents /agents/{rebooking,disruption,chatbot}/{good,bad}, assistant /assistant?mode=compliant|rogue')
)
