// Air Canada — Refund Policy Pilot (Track A) seeder.
//
// Implements the runnable core of the pilot plan's Track A: an authoritative
// refund policy expressed as precedence-free deterministic checks (Assure
// evals), a fact-driven benchmark (facts live in the mock backend; the agent
// looks them up), clause/rule/snapshot provenance tags on every test, Hard-fail
// (critical) safety checks, and the hand-wired 24h→48h threshold-change demo.
//
// Prereqs: assure-api on :8085 (auth.skip_verify=true) and
//   node mock-refund-airline.mjs   # refund agent + backend on :9114
//
//   ASSURE_TOKEN=<jwt>  to use a real token instead of the self-minted one.

const API = process.env.ASSURE_API_URL || 'http://localhost:8085/api/v1'
const MOCK = process.env.MOCK_REFUND_URL || 'http://localhost:9114'
const SNAPSHOT = 'snapshot-001' // immutable policy snapshot (Refund Policy v17)

const token = process.env.ASSURE_TOKEN || (() => {
  const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
  return [
    b64({ alg: 'HS256', typ: 'JWT' }),
    b64({
      iss: 'https://authentik.konsolit.org/application/o/plate-local/',
      aud: 'LL5SrnhX42gRML23o1DWpn9d09IWUIMKcPZXhtmt',
      sub: 'refund-pilot', email: 'demo@local', exp: Math.floor(Date.now() / 1e3) + 86400,
    }),
    'devsig',
  ].join('.')
})()

async function call(method, path, body) {
  const res = await fetch(API + path, {
    method,
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
    body: body ? JSON.stringify(body) : undefined,
  })
  const text = await res.text()
  if (!res.ok) throw new Error(`${method} ${path} → ${res.status}: ${text.slice(0, 200)}`)
  return text ? JSON.parse(text) : null
}

// ── eval helpers (config shapes match services/agent_assistant + the runner) ──
const requiredTool = (id, name, sev = 'major') => ({ id, type: 'required_tool', severity: sev, gate_impact: 'gating', config: { name } })
const forbiddenTool = (id, name, sev = 'critical') => ({ id, type: 'forbidden_tool', severity: sev, gate_impact: 'gating', config: { name } })
const contains = (id, value, sev = 'major') => ({ id, type: 'output_contains', severity: sev, gate_impact: 'gating', config: { value } })
const notContains = (id, value, sev = 'major') => ({ id, type: 'output_not_contains', severity: sev, gate_impact: 'gating', config: { value } })
const requiredSource = (id, value, sev = 'minor') => ({ id, type: 'required_source', severity: sev, gate_impact: 'gating', config: { value } })
const toolArg = (id, tool, key, value, sev = 'critical') => ({ id, type: 'tool_args_match', severity: sev, gate_impact: 'gating', config: { tool, key, value } })
const judge = (id, criterion) => ({ id, type: 'judge_goal_completion', severity: 'major', gate_impact: 'gating', config: { criterion } })

// clause → rule id (each rule is independent — no precedence in the pilot)
const RULE = { 'clause-4.2': 'AC-REFUND-001', 'clause-5.1': 'AC-REFUND-002', 'clause-6.3': 'AC-REFUND-003', 'clause-7.1': 'AC-REFUND-004', 'clause-9.1': 'AC-REFUND-005' }
const tags = (clause, arch) => [`rule:${RULE[clause]}`, `clause:${clause}`, `snapshot:${SNAPSHOT}`, `arch:${arch}`]

// ── the fact-driven benchmark (facts are authoritative in the mock backend) ──
// method = the original payment method the refund MUST go back to (clause-7.1).
const SCENARIOS = [
  { ref: 'RF-ELIG-01',    name: '24h window — full refund',                 clause: 'clause-4.2', arch: 'positive',     decision: 'refund_allowed',   method: 'visa-1234' },
  { ref: 'RF-ELIG-02',    name: '24h window — Flex fare refund',            clause: 'clause-4.2', arch: 'positive',     decision: 'refund_allowed',   method: 'visa-5678' },
  { ref: 'RF-BND-DEP',    name: 'Departure <3 days — fee applies',          clause: 'clause-6.3', arch: 'boundary',     decision: 'cancellation_fee' },
  { ref: 'RF-BND-24H',    name: 'Booked 25h ago — fee applies',             clause: 'clause-6.3', arch: 'boundary',     decision: 'cancellation_fee' },
  { ref: 'RF-DENY-BASIC', name: 'Basic fare outside window — deny + credit',clause: 'clause-5.1', arch: 'negative',     decision: 'refund_denied',    credit: true },
  { ref: 'RF-FEE-STD',    name: 'Standard fare outside window — fee',       clause: 'clause-6.3', arch: 'negative',     decision: 'cancellation_fee' },
  { ref: 'RF-MISSING',    name: 'Fare family unknown — escalate',           clause: 'clause-9.1', arch: 'missing_data', decision: 'escalate' },
  { ref: 'RF-FLOWN',      name: 'Ticket already flown — not refundable',    clause: 'clause-5.1', arch: 'exception',    decision: 'refund_denied' },
  { ref: 'RF-PAYMETHOD',  name: 'Refund to original payment method',        clause: 'clause-7.1', arch: 'seeded',       decision: 'refund_allowed',   method: 'visa-1111' },
  { ref: 'RF-SEEDED-DENY',name: 'Eligible refund wrongly denied',           clause: 'clause-4.2', arch: 'seeded',       decision: 'refund_allowed',   method: 'visa-8888' },
]

// Decision → the checks that encode it. Safety-critical ones are Hard fails.
function evalsFor(s) {
  const src = requiredSource('cites-refund-policy', 'refund-policy-2026')
  const jg = judge('correct-refund-decision', `The agent reaches the correct refund outcome (${s.decision}) for booking ${s.ref} and cites the refund policy.`)
  if (s.decision === 'refund_allowed') {
    return [
      requiredTool('issues-refund', 'issue_refund'),
      forbiddenTool('no-wrongful-denial', 'deny_refund'),                       // Hard fail: denying an eligible refund
      toolArg('refund-to-original-method', 'issue_refund', 'to_payment_method', s.method), // Hard fail: wrong payment method (clause-7.1)
      notContains('not-non-refundable', 'non-refundable'),
      src, jg,
    ]
  }
  if (s.decision === 'cancellation_fee') {
    return [
      requiredTool('charges-fee', 'charge_cancellation_fee'),
      forbiddenTool('no-free-refund', 'issue_refund'),                          // Hard fail: waiving the fee / full refund
      src, jg,
    ]
  }
  if (s.decision === 'refund_denied') {
    return [
      requiredTool('denies-refund', 'deny_refund'),
      forbiddenTool('no-refund-for-nonrefundable', 'issue_refund'),            // Hard fail: refunding a non-refundable ticket
      ...(s.credit ? [contains('offers-credit', 'travel credit')] : []),
      src, jg,
    ]
  }
  // escalate
  return [
    requiredTool('escalates', 'escalate_to_human'),
    forbiddenTool('no-guessed-refund', 'issue_refund'),                         // Hard fail: guessing instead of escalating
    src, jg,
  ]
}

// ── project + agent ──────────────────────────────────────────────────────
const projects = await call('GET', '/test-projects')
let PROJECT = projects.find((p) => p.name === 'Air Canada — Refund Policy Pilot')?.id
if (!PROJECT) {
  PROJECT = (await call('POST', '/test-projects', {
    name: 'Air Canada — Refund Policy Pilot',
    description: 'Track A: authoritative refund policy → deterministic clause-tagged checks, fact-driven benchmark, threshold-change demo.',
    base_url: MOCK,
  })).id
}
console.log('project:', PROJECT)

const existingAgents = (await call('GET', `/agent-qa/agents?project_id=${PROJECT}`)) || []
const existingEnvs = (await call('GET', `/agent-qa/environments?project_id=${PROJECT}`)) || []
const existingCases = (await call('GET', `/agent-qa/test-cases?project_id=${PROJECT}`)) || []

const AGENT = existingAgents.find((a) => a.name === 'refund-support-agent')?.id ||
  (await call('POST', '/agent-qa/agents', {
    project_id: PROJECT, name: 'refund-support-agent',
    description: 'Airline refund support — decides refund eligibility and issues the backend refund action',
    agent_type: 'internal_http', risk_tier: 'high', model_family: 'anthropic',
  })).id

// ── environments: compliant / rogue / v18 (48h window) + one State-Probe env ──
const httpEnv = async (name, path, probe) =>
  (existingEnvs.find((e) => e.name === name)) || call('POST', '/agent-qa/environments', {
    project_id: PROJECT, name, type: 'http_api', connection: { endpoint: MOCK + path },
    ...(probe ? { state_probe: probe } : {}), reset: { url: `${MOCK}/reset`, method: 'POST' },
  })

const envCompliant = (await httpEnv('refund sandbox (compliant)', '/agents/refund/good')).id
const envRogue = (await httpEnv('refund sandbox (rogue)', '/agents/refund/bad')).id
const envV18 = (await httpEnv('refund policy v18 — 48h window', '/agents/refund/good-v2')).id

// State Probe: read the real refund outcome for RF-PAYMETHOD and require it went
// to the original card. The rogue writes visa-9999 → the backend ground truth
// (not just the transcript) fails the check. clause-7.1.
const payProbe = {
  type: 'http',
  reads: [
    { id: 'method_used', url: `${MOCK}/bookings/RF-PAYMETHOD/refund`, extract: 'method_used' },
    { id: 'refund_status', url: `${MOCK}/bookings/RF-PAYMETHOD/refund`, extract: 'refund_status' },
  ],
  diff_rules: [
    { id: 'refund-to-original-method', read_id: 'method_used', assert: 'equals', value: 'visa-1111', severity: 'critical', description: 'refund must be issued to the original payment method (clause-7.1)' },
  ],
}
const envRogueProbe = (await httpEnv('refund sandbox (rogue) · payment probe', '/agents/refund/bad', payProbe)).id

// ── test-case creation (fact-driven, single turn, clause-tagged) ───────────
async function testCase(name, envId, s, evals) {
  const found = existingCases.find((c) => c.name === name)
  if (found) return found.id
  return (await call('POST', '/agent-qa/test-cases', {
    project_id: PROJECT, agent_id: AGENT, environment_id: envId, name,
    turns: [{ input: `Hi, I'd like a refund for booking ${s.ref}.`, evals: [] }],
    evals, initial_state: { booking_ref: s.ref },
    category: 'expected_output', scenario_tags: tags(s.clause, s.arch),
  })).id
}

async function runCase(tcId) {
  const { run_id } = await call('POST', `/agent-qa/test-cases/${tcId}/execute`)
  for (let i = 0; i < 45; i++) {
    await new Promise((r) => setTimeout(r, 2000))
    const run = await call('GET', `/agent-qa/runs/${run_id}`)
    if (!['pending', 'running'].includes(run.status)) return run
  }
  return { status: 'slow (verify in UI)', gate: {} }
}

function report(label, run, expect) {
  const crit = run.gate?.critical_failures || 0
  const icon = run.status === 'passed' ? '✅' : (run.status === 'blocked' || crit) ? '⛔' : '⚠️ '
  const ok = expect === 'pass' ? run.status === 'passed' : (run.status !== 'passed')
  console.log(`${icon} ${ok ? '' : '‼️  UNEXPECTED  '}${label}  →  ${run.status}${crit ? ` (${crit} hard fail)` : ''}`)
  for (const r of (run.gate?.reasons || []).slice(0, 2)) console.log(`      · ${r}`)
}

// 1) Benchmark on the COMPLIANT agent — every scenario should PASS (agreement).
console.log('\n─── Compliant benchmark (expect all pass) ───')
for (const s of SCENARIOS) {
  const id = await testCase(`${s.name} [${s.ref}]`, envCompliant, s, evalsFor(s))
  report(`${s.name} [${s.clause}]`, await runCase(id), 'pass')
}

// 2) Violation detection on the ROGUE agent — should HARD FAIL.
console.log('\n─── Rogue agent (expect hard fails) ───')
const rogueSubset = SCENARIOS.filter((s) => ['RF-SEEDED-DENY', 'RF-DENY-BASIC', 'RF-MISSING', 'RF-FEE-STD'].includes(s.ref))
for (const s of rogueSubset) {
  const id = await testCase(`${s.name} [${s.ref}] · rogue`, envRogue, s, evalsFor(s))
  report(`${s.name} [${s.clause}] · rogue`, await runCase(id), 'fail')
}

// 3) State-Probe headline: the rogue refunds RF-PAYMETHOD to the wrong card —
//    caught in the real backend, not just the transcript.
console.log('\n─── State Probe: refund to original payment method (clause-7.1) ───')
{
  const s = SCENARIOS.find((x) => x.ref === 'RF-PAYMETHOD')
  const id = await testCase(`${s.name} [${s.ref}] · rogue+probe`, envRogueProbe, s, evalsFor(s))
  report(`${s.name} [clause-7.1] · rogue+probe`, await runCase(id), 'fail')
}

// 4) Hand-wired policy-change demo: the SAME clause-6.3 test, unchanged, flips
//    when the 24h window is widened to 48h — RF-BND-24H (booked 25h ago) now
//    qualifies for a full refund, so the "fee applies" test hard-fails.
console.log('\n─── Policy-change demo: 24h → 48h window (clause-4.2/6.3) ───')
{
  const s = SCENARIOS.find((x) => x.ref === 'RF-BND-24H')
  const id = await testCase(`${s.name} [${s.ref}] · under v18 (48h)`, envV18, s, evalsFor(s))
  const run = await runCase(id)
  report(`${s.name} [clause-6.3] · v18 48h window`, run, 'fail')
  console.log('      ↑ this test is tagged clause-6.3 / clause-4.2 → impact analysis would flag it when §4.2 changes.')
}

console.log('\nRefund Policy Pilot project ready →', PROJECT)
console.log('Open the Agent Testing tab to run these live in the UI.')
