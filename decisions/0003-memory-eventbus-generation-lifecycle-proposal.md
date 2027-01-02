# 3. Proposed memory eventbus generation lifecycle

Date: 2026-12-26
Status: Proposed for a future explicitly versioned eventbus major; not adopted in v2
Context: workspace #386, historical ADR 0001, characterization #184 and desired contract draft #189

## Scope and compatibility

ADR 0001 remains the accepted historical v2 contract. This proposal closes its
accepted late-sender accounting hole in the standard memory engine only. The
existing registered module/router and other brokers are not changed. Their
lifecycle qualification (#385 separately) and consumer migration must precede
Workflow adoption. A major version or separately approved compatibility path is
required before merging/releasing this behavior; this is not a published v3,
module-path/tag change, or an authorization to change existing v2 semantics.

## Proposed owner contract

- A generation is stopped, running, or draining. Admission of publishers and
  subscriptions, callback claims and the first Stop transition are linearized.
  Parent cancellation also closes admission. One shutdown completion joins
  admitted publishers, listeners, workers and the retention timer. Each Stop
  caller waits on that same completion with its own deadline; timeout does not
  certify cleanup or allow a competing Start. Fresh Start follows confirmed
  quiescence only, and requires fresh subscriptions. Old handles cannot cancel
  unrelated or successor registrations; old event history is not replayed.
- Each admitted publish snapshots eligible copies. Caller, generation or
  subscription cancellation interrupts blocking delivery and returns an error,
  possibly after partial fanout; do not blindly replay every recipient. Reject a
  pre-canceled/non-running request before history or delivery effects. Read caller-owned
  event topic/time before reservation and recheck the observed generation; the
  retained history uses its captured timestamp rather than invoking caller code
  from retention. Healthy
  no-subscriber publish and intentional configured drop/timeout-full behavior
  remain best-effort success; history/stats are cumulative as before.
- Sender reservations end before the owning listener drains its retired queue.
  Worker callbacks recheck the exact generation and subscription before claim;
  previously claimed callbacks may finish. Queued, canceled or abandoned copies
  are counted once at confirmed quiescence, not silently carried across restart.
  The delivered counter denotes attempted handler processing (including failure),
  not successful business effects, durable delivery, or exactly-once execution.
  Cancel/Unsubscribe retires registration; existing short Unsubscribe wait does
  not prove an already executing callback stopped. Observer emission remains
  separate from delivery/cleanup authority. Explicit last-topic Cancel emits
  deletion at actual retirement; a subsequent Unsubscribe does not duplicate
  it. Natural Stop does not emit an explicit unsubscribe notification.

## Qualification

The exact public draft #189 compiled and executed the desired test-only baseline:
four of fifteen state cells and nine top-level desired tests failed as expected;
configured loss controls and six existing issue #112 tests passed. Preserve the
same cases, confirm actual RED-to-GREEN/revert proof, full race/module/lint/BDD
checks and the registered module/router lifecycle before adoption. The retained
timer callback uses the same generation owner as public Start, with a private
barrier-wrapped cleanup operation in its deterministic regression fixture. No
claim of corrected runtime behavior without actual tests. Keep historical
characterization separate; do not reinterpret it as the desired contract.
