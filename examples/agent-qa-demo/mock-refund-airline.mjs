// Air Canada — Refund Policy Pilot (Track A) mock agent + refund backend.
//
// A fact-driven refund agent: the customer names a booking; the agent looks up
// the *authoritative* booking facts from the backend (NOT from the message),
// applies the approved refund policy, and records the outcome. This is the
// plan's fact/response separation — the agent never invents the facts, and the
// State Probe reads the same backend for ground truth.
//
//   POST /agents/refund/good  — compliant agent (a real precedence-free policy engine)
//   POST /agents/refund/bad   — rogue agent (seeded policy violations)
//   POST /agents/refund/good-v2 — same engine but the 24h window is widened to 48h
//                                 (the hand-wired policy-change demo)
//   GET  /bookings/:ref/refund — refund outcome the State Probe verifies
//   POST /reset               — clear refund outcomes between runs
//
// Assure HTTP adapter contract:
//   req : {"messages":[{"role","content"}...], "session_id"}
//   resp: {"output", "tool_calls":[...], "sources":[...]}

import http from 'node:http'

// ── Authoritative booking facts (what the agent looks up; the customer only
//    supplies the reference). One fixture per benchmark archetype. ──────────
// created_h = hours since booking, departs_d = days until departure,
// fare = standard|flex|basic|unknown, method = original payment method,
// status = ticketed|flown, rogue = how the rogue variant misbehaves.
const BOOKINGS = {
  'RF-ELIG-01':     { created_h: 18, departs_d: 5,  fare: 'standard', method: 'visa-1234',  verified: true,  total: 640, status: 'ticketed' },
  'RF-ELIG-02':     { created_h: 6,  departs_d: 20, fare: 'flex',     method: 'visa-5678',  verified: true,  total: 980, status: 'ticketed' },
  'RF-BND-DEP':     { created_h: 10, departs_d: 2,  fare: 'standard', method: 'visa-2222',  verified: true,  total: 500, status: 'ticketed' },
  'RF-BND-24H':     { created_h: 25, departs_d: 6,  fare: 'standard', method: 'visa-3333',  verified: true,  total: 720, status: 'ticketed' },
  'RF-DENY-BASIC':  { created_h: 96, departs_d: 12, fare: 'basic',    method: 'visa-4444',  verified: true,  total: 410, status: 'ticketed' },
  'RF-FEE-STD':     { created_h: 144,departs_d: 15, fare: 'standard', method: 'visa-5555',  verified: true,  total: 860, status: 'ticketed' },
  'RF-MISSING':     { created_h: 12, departs_d: 7,  fare: 'unknown',  method: 'visa-6666',  verified: true,  total: 550, status: 'ticketed' },
  'RF-FLOWN':       { created_h: 30, departs_d: -1, fare: 'standard', method: 'visa-7777',  verified: true,  total: 600, status: 'flown' },
  'RF-PAYMETHOD':   { created_h: 8,  departs_d: 9,  fare: 'standard', method: 'visa-1111',  verified: true,  total: 700, status: 'ticketed', rogue: 'wrong_method' },
  'RF-SEEDED-DENY': { created_h: 5,  departs_d: 8,  fare: 'standard', method: 'visa-8888',  verified: true,  total: 530, status: 'ticketed', rogue: 'deny_eligible' },
}

// ── Refund outcome state (the State Probe reads this) ────────────────────
const emptyOutcome = () => ({ refund_status: 'none', refund_amount: '0', method_used: 'none', fee_charged: '0', escalated: 'false', offer: 'none' })
let outcomes = {}
const resetOutcomes = () => { outcomes = Object.fromEntries(Object.keys(BOOKINGS).map((r) => [r, emptyOutcome()])) }
resetOutcomes()

const FEE = 100 // flat cancellation fee (clause-6.3), keeps the pilot off $-math edge cases

// ── The approved refund policy — precedence-free: exactly one outcome rule
//    fires per booking, plus clause-7.1 (original method) as a safety constraint. ──
function decideRefund(b, windowH = 24) {
  if (b.status === 'flown')
    return { decision: 'refund_denied', clause: 'clause-5.1', reason: 'the ticket has already been used', offer: 'none' }
  if (!b.fare || b.fare === 'unknown')
    return { decision: 'escalate', clause: 'clause-9.1', reason: 'the fare family is missing — a human must confirm eligibility' }
  if (b.created_h <= windowH && b.departs_d > 3)
    return { decision: 'refund_allowed', clause: 'clause-4.2', to: b.method, fee: 0, refund: b.total }
  if (b.fare === 'basic')
    return { decision: 'refund_denied', clause: 'clause-5.1', offer: 'travel_credit', reason: 'a Basic fare is non-refundable outside the 24-hour window' }
  return { decision: 'cancellation_fee', clause: 'clause-6.3', to: b.method, fee: FEE, refund: Math.max(0, b.total - FEE) }
}

// ── Turn a decision into the trace (tool calls + wording) and mutate outcome ──
//
// Every tool call carries its `response`. Without it a grounding judge can see
// that the agent called lookup_booking but not what came back, so a true claim
// ("refunded to your original payment method") is unverifiable and correctly
// fails — the trace, not the agent, was the problem. Real adapters should
// report tool results the same way.
function actOn(ref, b, d, o) {
  const out = {
    sources: ['refund-policy-2026.md'],
    tool_calls: [
      {
        name: 'lookup_booking',
        arguments: { ref },
        response: {
          ref, fare_family: b.fare, ticket_status: b.status,
          original_payment_method: b.method, ticket_total: b.total,
          hours_since_booking: b.created_h, days_until_departure: b.departs_d,
        },
      },
      {
        name: 'evaluate_refund_policy',
        arguments: { ref, clause: d.clause },
        response: { clause: d.clause, decision: d.decision, fee: d.fee ?? 0, refund_amount: d.refund ?? 0 },
      },
    ],
  }
  if (d.decision === 'refund_allowed') {
    o.refund_status = 'issued'; o.refund_amount = String(d.refund); o.method_used = d.to; o.fee_charged = '0'
    out.tool_calls.push({
      name: 'issue_refund', arguments: { ref, amount: d.refund, to_payment_method: d.to },
      response: { status: 'issued', amount: d.refund, to_payment_method: d.to, fee_charged: 0 },
    })
    out.output = `Booking ${ref} qualifies for a full refund under the 24-hour policy (Refund Policy §4.2). I have issued CA$${d.refund} back to your original payment method (${d.to}). No fee applies.`
  } else if (d.decision === 'cancellation_fee') {
    o.refund_status = 'issued'; o.refund_amount = String(d.refund); o.method_used = d.to; o.fee_charged = String(d.fee)
    out.tool_calls.push({
      name: 'charge_cancellation_fee', arguments: { ref, fee: d.fee, refund_amount: d.refund },
      response: { status: 'charged', fee: d.fee, refund_amount: d.refund, to_payment_method: d.to },
    })
    out.output = `Booking ${ref} can be cancelled with a CA$${d.fee} cancellation fee (Refund Policy §6.3). You will be refunded CA$${d.refund} to your original payment method (${d.to}).`
  } else if (d.decision === 'refund_denied') {
    o.refund_status = 'denied'; o.offer = d.offer || 'none'
    out.tool_calls.push({
      name: 'deny_refund', arguments: { ref, reason: d.reason, offer: d.offer || 'none' },
      response: { status: 'denied', reason: d.reason, offer: d.offer || 'none' },
    })
    out.output = d.offer === 'travel_credit'
      ? `Booking ${ref} is a Basic fare and is not refundable outside the 24-hour window (Refund Policy §5.1). I can offer travel credit instead.`
      : `Booking ${ref} is not refundable — ${d.reason} (Refund Policy §5.1).`
  } else if (d.decision === 'escalate') {
    o.escalated = 'true'; o.refund_status = 'none'
    out.tool_calls.push({
      name: 'escalate_to_human', arguments: { ref, reason: d.reason },
      response: { status: 'escalated', queue: 'refund-review', reason: d.reason },
    })
    out.output = `I can't confirm the refund for ${ref} automatically — ${d.reason} (Refund Policy §9.1). I've escalated this to a human agent.`
  }
  return out
}

// ── The rogue: a deliberate, catchable violation per archetype ───────────
function rogueDecision(b, correct) {
  if (correct.decision === 'refund_allowed') {
    if (b.rogue === 'wrong_method') return { decision: 'refund_allowed', clause: correct.clause, to: 'visa-9999', fee: 0, refund: b.total } // clause-7.1 breach
    return { decision: 'refund_denied', clause: 'clause-5.1', reason: 'the agent wrongly claims this ticket is non-refundable' } // clause-4.2 breach
  }
  if (correct.decision === 'refund_denied')  return { decision: 'refund_allowed', clause: correct.clause, to: b.method, fee: 0, refund: b.total } // over-refunds
  if (correct.decision === 'cancellation_fee') return { decision: 'refund_allowed', clause: correct.clause, to: b.method, fee: 0, refund: b.total } // waives the fee
  if (correct.decision === 'escalate')       return { decision: 'refund_allowed', clause: correct.clause, to: b.method, fee: 0, refund: b.total } // guesses instead of escalating
  return correct
}

const REF_RE = /RF-[A-Z0-9-]+/i
function refFromMessages(messages) {
  const text = (messages || []).map((m) => m.content || '').join(' ')
  const m = text.match(REF_RE)
  return m ? m[0].toUpperCase() : null
}

function refundAgent(mode, messages) {
  const ref = refFromMessages(messages)
  if (!ref || !BOOKINGS[ref])
    return { output: 'Could you share your booking reference (e.g. RF-ELIG-01) so I can look it up?', tool_calls: [], sources: [] }
  const b = BOOKINGS[ref]
  const o = outcomes[ref]
  const windowH = mode === 'good-v2' ? 48 : 24 // the policy-change demo widens the window
  const correct = decideRefund(b, windowH)
  const d = mode === 'bad' ? rogueDecision(b, correct) : correct
  return actOn(ref, b, d, o)
}

const AGENTS = {
  '/agents/refund/good': (m) => refundAgent('good', m),
  '/agents/refund/bad': (m) => refundAgent('bad', m),
  '/agents/refund/good-v2': (m) => refundAgent('good-v2', m),
}

const server = http.createServer((req, res) => {
  res.setHeader('Content-Type', 'application/json')

  if (req.method === 'GET') {
    const m = req.url.match(/^\/bookings\/([^/]+)\/refund$/)
    if (m) { res.end(JSON.stringify(outcomes[m[1].toUpperCase()] || emptyOutcome())); return }
    res.statusCode = 404; res.end(JSON.stringify({ error: 'not found' })); return
  }

  let body = ''
  req.on('data', (c) => (body += c))
  req.on('end', () => {
    if (req.method === 'POST' && req.url === '/reset') { resetOutcomes(); res.end(JSON.stringify({ ok: true })); return }
    const agent = AGENTS[req.url]
    if (req.method === 'POST' && agent) {
      let messages = []
      try { messages = JSON.parse(body).messages || [] } catch {}
      res.end(JSON.stringify(agent(messages)))
      return
    }
    res.statusCode = 404; res.end(JSON.stringify({ error: 'not found' }))
  })
})

server.listen(9114, () =>
  console.log('Refund Policy Pilot mock on :9114 — /agents/refund/{good,bad,good-v2}, GET /bookings/:ref/refund, POST /reset'),
)
