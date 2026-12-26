# Scheduler state authority migration

The in-memory queue is not persisted authority: a job remains pending until a
worker atomically claims it. Polling and cron callbacks use the same dispatch
path. A full queue leaves remaining due jobs pending for a later scan.

| Current state | Legal scheduler transitions |
| --- | --- |
| pending | pending (explicit rebind), running, cancelled |
| running | completed, failed, cancelled, pending (next recurring occurrence) |
| failed | pending (explicit rebind) |
| completed / cancelled | terminal; schedule a new job for new work |

A running claim carries an attempt ID and revision; only the matching current
claim may finalize. Cancellation signals a local running callback through its
context and is not overwritten by a late result. Callbacks must honor context
and use idempotent external side effects: cancellation is not rollback and
this scheduler does not promise distributed exactly-once execution. Another
scheduler sharing an atomic store can cancel authoritative state but cannot
forcibly interrupt a callback in a different process.

Before invoking a callback with an atomic store, the scheduler reads back the
exact running revision and attempt after history recording and start-event
emission. Observed cancellation prevents callback entry; the matching
cancelled history may close without replacing the cancellation. Unproved
admission leaves the open attempt for explicit reconciliation, without
automatic recurrence or replay. This is a readback fence, not an atomic
transaction with external callback side effects: cancellation after that
last check can still race callback entry. The start event records the existing
claim/history milestone, not proof of callback entry.

Existing `JobStore` implementations still compile. The scheduler now calls
`GetPendingJobs` rather than the legacy mutating `GetDueJobs` to dispatch;
direct callers of `GetDueJobs` retain its old claim behavior. Legacy stores
are supported under a single scheduler owning all state mutations; they
cannot guarantee correctness across separate schedulers or external writers.
Implement `AtomicJobStore` to provide revision compare-and-swap and atomic
job/execution finalization, with non-reused revisions even after recreation.
The built-in memory store implements both. Atomic finalization refuses
mismatched completed/failed outcome pairs, requires the exact next occurrence
for recurring work returning to pending, and closes cancelled history only
after cancellation has acquired authority. A rejected pair changes neither
job revision nor execution history. The unconditional low-level
`UpdateJob` is retained for trusted legacy callers, not for competing workers.

The optional JSON fields `revision`, `attemptId`, and `lastError` are additive;
old persisted records remain readable. A deserialized function is nil; it
can no longer report successful work. Recovered running attempts are failed
with an unknown-outcome explanation, not silently replayed. Pending recovered
jobs can be rebound using `SchedulerModule.ResumeJob` before their due time.
Explicit retries of failed/uncertain work require a real callback and an
application decision about idempotency. Fetch the current job before rebind;
a nonzero stale revision is refused. Completed/cancelled jobs cannot resume.
A scheduler module cannot start a replacement generation during PreStop,
presave, or while old callbacks are still draining. Concurrent Stop returns
an explicit shutdown-in-progress error; after a timeout, retry Stop to
complete the same generation. A lost finalization acknowledgement is
confirmed only from matching authoritative job and execution readback; an
ambiguous result never permits rewriting terminal execution history.
An unproved claim or finalization may leave a running attempt unresolved.
This is deliberately fail-closed: the scheduler does not replay the callback
or guess a terminal outcome. Durable operator-visible reconciliation of such
attempts (including interrupted acknowledgements, age and alerts, conditional
recovery, and explicit idempotent replay decisions) remains a separate
qualification stage. This change does not guarantee that every uncertain
attempt is automatically resolved.

Workflow's `scheduler.modular` adapter should qualify this release with the
same lifecycle fixtures (native module construction, configured YAML module,
registered SDK service): saturation, competing dispatch paths, cancellation,
panic, persisted missing callback, explicit rebind and shutdown timeout.
The upstream correction does not change Workflow's distinct native FSM, nor
claim transaction durability for custom stores lacking the atomic contract.
