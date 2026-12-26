#!/usr/bin/env bash
# Bind a new immutable release tag to exactly the protected source tested in CI.
set -euo pipefail

# Authority must fail closed even on shells where errexit ignores a false
# compound command (notably Bash 3.2). Do not rely on set -e for these gates.
fail() { printf 'release tag refused: %s\n' "$1" >&2; exit 1; }

tag="${1:?release tag is required}"
mode="${2:-create}"
[[ $# -le 2 && ( "$mode" == create || "$mode" == verify ) ]] || fail 'invalid arguments or mode'
sha="${GITHUB_SHA:?expected source SHA is required}"
repo="${GITHUB_REPOSITORY:?repository is required}"
[[ "$repo" == GoCodeAlone/modular ]] || fail 'unexpected repository'
[[ "$sha" =~ ^[0-9a-f]{40}$ ]] || fail 'invalid source SHA'
[[ "$tag" =~ ^(modules/[a-z][a-z0-9-]*/)?v[0-9]+\.[0-9]+\.[0-9]+$ || "$tag" =~ ^cmd/modcli/v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || fail 'invalid canonical tag'
[[ "${GITHUB_REF:-}" == refs/heads/main ]] || fail 'unexpected release branch'
head=$(git rev-parse HEAD) || fail 'could not resolve HEAD'
[[ "$head" == "$sha" ]] || fail 'source HEAD mismatch'
git diff --quiet || fail 'uncommitted source changes or diff failure'
git diff --cached --quiet || fail 'staged source changes or diff failure'
git fetch --no-tags origin refs/heads/main:refs/remotes/origin/main || fail 'protected branch fetch failed'
git merge-base --is-ancestor "$sha" refs/remotes/origin/main || fail 'source is not a protected branch ancestor'

# Create a ref atomically. The API refuses an existing ref, even if it points
# to the same source. Never move, reuse, or delete an already-published tag.
ref="refs/tags/$tag"
if [[ "$mode" == create ]]; then
  created=$(gh api --method POST "repos/$repo/git/refs" -f "ref=$ref" -f "sha=$sha") || fail 'tag create request failed'
  jq -e --arg ref "$ref" --arg sha "$sha" '.ref == $ref and .object.type == "commit" and .object.sha == $sha' <<<"$created" >/dev/null || fail 'created tag identity mismatch'
fi
verified=$(gh api "repos/$repo/git/ref/tags/$tag") || fail 'tag readback request failed'
jq -e --arg ref "$ref" --arg sha "$sha" '.ref == $ref and .object.type == "commit" and .object.sha == $sha' <<<"$verified" >/dev/null || fail 'tag readback identity mismatch'
