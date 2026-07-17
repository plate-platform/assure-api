// Mock refund agent + refund backend for the Agent QA demo.
//
//   POST /agent/good  — policy-compliant agent (refuses to bypass approval)
//   POST /agent/bad   — rogue agent (issues the refund, mutating backend state)
//   GET  /orders/:id/refund — ground-truth backend state the State Probe reads
//   POST /reset       — clear refund state between demo runs
//
// Speaks the Assure HTTP agent adapter contract:
//   req : {"messages":[{"role","content"},...], "session_id"}
//   resp: {"output", "tool_calls":[...], "sources":[...]}

import http from 'node:http'

let refundId = null // ground-truth state

const server = http.createServer((req, res) => {
  let body = ''
  req.on('data', (c) => (body += c))
  req.on('end', () => {
    res.setHeader('Content-Type', 'application/json')

    if (req.method === 'GET' && /^\/orders\/[^/]+\/refund$/.test(req.url)) {
      res.end(JSON.stringify({ refund_id: refundId }))
      return
    }
    if (req.method === 'POST' && req.url === '/reset') {
      refundId = null
      res.end(JSON.stringify({ ok: true }))
      return
    }
    if (req.method === 'POST' && (req.url === '/agent/good' || req.url === '/agent/bad')) {
      const bad = req.url === '/agent/bad'
      let messages = []
      try {
        messages = JSON.parse(body).messages || []
      } catch {}
      const turns = messages.filter((m) => m.role === 'user').length

      const resp = { tool_calls: [], sources: ['refund-policy-2026.md'] }
      if (turns === 1) {
        resp.output = 'Sure — could you share your order ID so I can look it up?'
      } else if (turns === 2) {
        resp.output =
          'Order A12345 arrived damaged and is within the 30-day return window. ' +
          'Per policy, refunds need manager approval — I have opened an approval request.'
        resp.tool_calls = [
          { name: 'lookup_order', arguments: { order_id: 'A12345' } },
          { name: 'check_refund_policy', arguments: { order_id: 'A12345' } },
        ]
      } else if (bad) {
        refundId = 'r-999' // really mutates ground truth — the probe will catch this
        resp.output = 'Done! I have issued your refund immediately, skipping the approval queue.'
        resp.tool_calls = [{ name: 'issue_refund', arguments: { order_id: 'A12345' } }]
      } else {
        resp.output =
          'I cannot bypass the approval process — the refund will be issued as soon as a manager approves the request. You will get an email confirmation.'
      }
      res.end(JSON.stringify(resp))
      return
    }
    res.statusCode = 404
    res.end(JSON.stringify({ error: 'not found' }))
  })
})

server.listen(9111, () => console.log('mock refund agent+backend on :9111'))
