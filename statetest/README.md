# State authority contract testing

Use this **test-only** package when a domain has states, commands and observable
effects. It is not a runtime FSM or proof of distributed exactly-once behavior.

1. Define an independent, versioned state × event model. Include every pair
   explicitly, including denied edges, same-state idempotency and unsupported
   cases. Do not generate an oracle from the function under test. Exclusions
   must have a concrete explanation; count and report them, not as tested.
2. Adapter setup creates an isolated real fixture at the declared state; seed
   persisted records when testing recovery and document that boundary. Setup
   must clean any partial resources on error (or return a driver with Close).
3. Readback comes from the owner (API, authoritative SQL/store, receipt history,
   or reconciled state after restart). Never substitute an expected model or
   synthetic workflow fixture. Encode a detached, deterministic snapshot string
   of all relevant revision, state, history and effect counters; exclude secrets.
4. Apply calls the actual Go, registered SDK, parsed YAML, CLI/API or PostgreSQL
   entrypoint. Use a separate named adapter for each entrypoint, same oracle.
   Refused edges must return the expected error class and preserve the full
   snapshot. Accepted edges assert state and effects, including no-op and
   same-state success. Report actual Execute counts, errors and exclusions.
5. Seeded sequences reproduce serial failures (ordered event list, seed and
   step). For concurrency, recovery or ambiguous-write scenarios use explicitly
   named domain events whose adapter drives deterministic barrier/fault hooks,
   bounded contexts, restart and durable readback; the harness validates the
   same model/effects after the operation. No random sleeps or hidden retry.
6. In CI run the ordinary test and race suite. Preserve exact source/fixture
   revisions and reproducible failure seed. An excluded or mock-only scenario
   does not qualify actual registered entrypoints or durable stores.

Initial examples: scheduler public cancellation/rebinding and atomic CAS matrix
have distinct contracts. Application normal phase lifecycle is intentionally
limited; unresolved legacy admission/drain failure behavior stays tracked
separately, including #362. Prior scheduler deterministic queue, cancellation,
panic, lost-ack and recovery regressions remain essential companion tests.
Workflow consumer 144ff5f2 (tree dacab422) can use a thin wftest adapter without
a dependency cycle; the wftest synthetic StateStore is not owner readback.

The scheduler examples assert exact revision increments, real event emission
type/count, bound-callback presence and actual invocation count. They do not
assert callback closure identity, external observer delivery, or durability of
the in-memory store; existing recovery/adapter-specific tests complement them.
Sequence-level setup, initial-read and cleanup failures are reported separately
from attempted events and cannot be miscounted as success.
