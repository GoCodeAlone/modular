# CI lint baseline custody

The GitHub CI workflows share `scripts/resolve-ci-lint-base.sh` to resolve
the exact immutable event commit before invoking golangci-lint or detecting
changed modules.

| Event | Baseline |
| --- | --- |
| Pull request | Event's `pull_request.base.sha`, which must be an ancestor of the checked-out PR merge commit |
| Push to main | Event's `before` commit, which must be an ancestor of the checked-out push |
| Manual module dispatch | Full, unfiltered lint |

Root and per-module lint jobs fetch full history, then reject absent, malformed,
zero, non-commit, non-ancestor, or HEAD-equal event baselines. The explicit
`--new-from-rev=<sha>` option is passed only after validation. No mutable
local or remote main branch, or silent full/empty diff fallback, is used.
A force push whose old commit is not an ancestor is deliberately refused;
use an explicitly full qualification rather than accepting an unverified
comparison. The module detector reuses the same event baseline and retains
the existing all-modules behavior on main pushes and manual dispatch.

The CI-specific lint config no longer has implicit diff filtering. In a
local checkout, running the pinned linter with `-c .golangci.github.yml`
qualifies the entire specified package scope. For a verified review range,
supply its exact baseline with `--new-from-rev`. The separate developer
configuration and all enabled lint rules are unchanged.

Run `bash scripts/test-resolve-ci-lint-base.sh` for bounded offline Git
fixtures, including the original missing-main shallow PR and vacuous push
diff failures, normal detached PR and push, manual full mode, and invalid
baseline rejection. This resolver requires only Git and Bash, before a Go
toolchain or WFCTL is installed; it is a candidate for a future reusable
CI event-baseline contract, not an alternative workflow implementation.

## Aggregate module result

The module summary is a fail-closed gate, not just informational output.
Detection must succeed and emit a valid module array matching the matrix.
For nonempty selections, tests, verification and lint must all succeed.
An exact empty selection accepts only the three expected skipped jobs;
unexpected skips, failure, cancellation, missing or inconsistent detection
outputs fail the summary. This is independent of whether branch protection
currently requires the summary check. Run
`bash scripts/test-check-module-ci-summary.sh` for synthetic result cases.
