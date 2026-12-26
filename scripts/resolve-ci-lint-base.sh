#!/usr/bin/env bash
# Resolve the immutable GitHub event baseline; never substitute a mutable branch.
# stdout is restricted to GitHub step-output assignments.
set -euo pipefail

event="${CI_EVENT_NAME:-}"
base="${CI_EVENT_BASE_SHA:-}"
case "$event" in
  workflow_dispatch)
    if [[ -n "$base" ]]; then
      echo 'Manual CI dispatch must use the documented full lint mode' >&2
      exit 1
    fi
    printf 'mode=full\nbase=\nargs=\n'
    exit 0
    ;;
  pull_request|push)
    ;;
  *)
    echo 'Unsupported CI event for baseline resolution' >&2
    exit 1
    ;;
esac

if [[ ! "$base" =~ ^[0-9a-f]{40}$ || "$base" == 0000000000000000000000000000000000000000 ]]; then
  echo 'CI event baseline must be a nonzero full commit SHA' >&2
  exit 1
fi
if [[ "$(git cat-file -t "$base" 2>/dev/null || true)" != commit ]]; then
  echo 'CI event baseline commit is unavailable; check full checkout history' >&2
  exit 1
fi
head="$(git rev-parse --verify HEAD)"
if [[ "$head" == "$base" ]]; then
  echo 'CI event baseline equals HEAD; refusing a vacuous lint diff' >&2
  exit 1
fi
if ! git merge-base --is-ancestor "$base" "$head"; then
  echo 'CI event baseline is not an ancestor of the checked-out commit' >&2
  exit 1
fi

printf 'mode=diff\nbase=%s\nargs=--new-from-rev=%s\n' "$base" "$base"
