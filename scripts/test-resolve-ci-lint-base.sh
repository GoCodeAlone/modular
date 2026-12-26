#!/usr/bin/env bash
set -euo pipefail

resolver="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/resolve-ci-lint-base.sh"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT

git init -q -b main "$tmp/origin"
git -C "$tmp/origin" config user.name "CI fixture"
git -C "$tmp/origin" config user.email "ci-fixture@example.invalid"
git -C "$tmp/origin" config commit.gpgsign false
printf '%s\n' initial > "$tmp/origin/initial"
git -C "$tmp/origin" add initial
git -C "$tmp/origin" commit -qm initial
initial="$(git -C "$tmp/origin" rev-parse HEAD)"
printf '%s\n' base > "$tmp/origin/base"
git -C "$tmp/origin" add base
git -C "$tmp/origin" commit -qm base
base="$(git -C "$tmp/origin" rev-parse HEAD)"
git -C "$tmp/origin" checkout -qb feature "$initial"
printf '%s\n' feature > "$tmp/origin/feature"
git -C "$tmp/origin" add feature
git -C "$tmp/origin" commit -qm feature
feature="$(git -C "$tmp/origin" rev-parse HEAD)"
git -C "$tmp/origin" checkout -qb pr-merge "$base"
git -C "$tmp/origin" merge -q --no-ff feature -m 'PR merge fixture'
git -C "$tmp/origin" checkout -q main

git clone -q --depth=1 --branch pr-merge "file://$tmp/origin" "$tmp/shallow"
git -C "$tmp/shallow" checkout -q --detach HEAD
if git -C "$tmp/shallow" merge-base main HEAD >"$tmp/old-base.out" 2>"$tmp/old-base.err"; then
  echo 'Expected original shallow detached PR lookup to fail' >&2
  exit 1
fi
printf 'Legacy shallow detached PR error: %s\n' "$(cat "$tmp/old-base.err")"
legacy_push="$(git -C "$tmp/origin" merge-base main HEAD)"
[[ "$legacy_push" == "$base" ]]
[[ -z "$(git -C "$tmp/origin" diff --name-only "$legacy_push" HEAD)" ]]
[[ "$(git -C "$tmp/origin" diff --name-only "$initial" HEAD)" == base ]]
echo 'Legacy main push incorrectly produces zero diff despite a changed file'

if [[ "${1:-}" == --legacy-repro ]]; then
  exit 0
fi

run_resolver() {
  local repo="$1" event="$2" sha="$3"
  (cd "$repo" && CI_EVENT_NAME="$event" CI_EVENT_BASE_SHA="$sha" bash "$resolver")
}

expect_failure() {
  if run_resolver "$1" "$2" "$3" >"$tmp/rejected.out" 2>"$tmp/rejected.err"; then
    echo 'Expected baseline resolution to fail' >&2
    exit 1
  fi
  [[ ! -s "$tmp/rejected.out" ]]
}

assert_diff() {
  local output="$1" sha="$2"
  [[ "$output" == "$(printf 'mode=diff\nbase=%s\nargs=--new-from-rev=%s' "$sha" "$sha")" ]]
}

expect_failure "$tmp/shallow" pull_request "$base"
git clone -q --branch pr-merge "file://$tmp/origin" "$tmp/full"
git -C "$tmp/full" checkout -q --detach HEAD
if git -C "$tmp/full" show-ref --verify --quiet refs/heads/main; then
  echo 'Fixture unexpectedly has a local main branch' >&2
  exit 1
fi
assert_diff "$(run_resolver "$tmp/full" pull_request "$base")" "$base"
[[ "$(git -C "$tmp/full" diff --name-only "$base" HEAD)" == feature ]]
git -C "$tmp/full" update-ref refs/remotes/origin/main "$feature"
assert_diff "$(run_resolver "$tmp/full" pull_request "$base")" "$base"
assert_diff "$(run_resolver "$tmp/origin" push "$initial")" "$initial"
[[ "$(run_resolver "$tmp/full" workflow_dispatch '')" == "$(printf 'mode=full\nbase=\nargs=')" ]]

expect_failure "$tmp/full" pull_request ''
expect_failure "$tmp/full" pull_request 0000000000000000000000000000000000000000
expect_failure "$tmp/full" pull_request "${base:0:12}"
expect_failure "$tmp/full" pull_request "$(git -C "$tmp/full" rev-parse HEAD)"
expect_failure "$tmp/origin" push "$feature"
expect_failure "$tmp/origin" push ffffffffffffffffffffffffffffffffffffffff
expect_failure "$tmp/full" workflow_dispatch "$base"
expect_failure "$tmp/full" unsupported "$base"
git -C "$tmp/origin" tag -a fixture-tag -m fixture "$initial"
expect_failure "$tmp/origin" push "$(git -C "$tmp/origin" rev-parse fixture-tag)"
echo 'CI baseline synthetic fixtures passed: detached PR, main push, explicit full dispatch, invalid/zero/non-ancestor/mutable ref refusal'
