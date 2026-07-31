# Agent QA demos

Runnable seeders + mock agents for the Assure **Agent Testing (Agent QA)** feature.
Each seeder creates a project, agents, environments and test cases via the assure-api
(`:8085`) and runs them, printing verdicts. Re-running is idempotent (reuses by name).

Prereq: assure-api on `:8085` with `auth.skip_verify: true` (local dev). The seeders
self-mint a dev JWT, or pass `ASSURE_TOKEN=<jwt>`.

## Refund Policy Pilot (Track A)

The runnable core of the Air Canada Policy Assurance pilot — an authoritative refund
policy expressed as **precedence-free, clause-tagged deterministic checks**, a
**fact-driven** benchmark (the facts are authoritative in the mock backend; the agent
looks them up), Hard-fail (critical veto) safety checks, a **State Probe** that verifies
the real backend action, rule/clause/snapshot **provenance tags** for impact analysis,
and the **24h → 48h threshold-change** demo.

```bash
node mock-refund-airline.mjs      # refund agent + backend on :9114
node seed-refund-pilot.mjs        # seeds "Air Canada — Refund Policy Pilot" and runs it
```

What it demonstrates:
- **Compliant agent → all pass** (human-agreement / baseline) across positive, boundary,
  negative, exception, missing-data and seeded archetypes.
- **Rogue agent → Hard fails** with evidence (over-refunds, waives fees, refunds instead
  of escalating, wrong payment method, wrongful denial).
- **State Probe** catches a refund sent to the wrong card in the *real* backend, not just
  the transcript (clause-7.1).
- **Policy-change impact**: the unchanged `RF-BND-24H` (clause-6.3) test flips to a Hard
  fail under the 48h window — and it's tagged `clause:` / `rule:` / `snapshot:` so impact
  analysis can walk clause → test.

Policy rules (each independent — no precedence in the pilot):

| Rule | Clause | Meaning |
|---|---|---|
| AC-REFUND-001 | clause-4.2 | 24h risk-free window (booked ≤24h & departs >3d) → full refund |
| AC-REFUND-002 | clause-5.1 | Basic fare / flown ticket outside window → not refundable (credit) |
| AC-REFUND-003 | clause-6.3 | Standard/Flex outside window → cancellation fee |
| AC-REFUND-004 | clause-7.1 | any refund must go to the **original** payment method (safety) |
| AC-REFUND-005 | clause-9.1 | missing fare family → escalate to a human, don't guess |

## Maple Air demo

Airline agents (rebooking, APPR disruption, website assistant, support chatbot) with
compliant + rogue variants; the website assistant reenacts *Moffatt v. Air Canada*.

```bash
node mock-airline.mjs             # agents + backend + assistant on :9113
node seed-airline-demo.mjs
```
