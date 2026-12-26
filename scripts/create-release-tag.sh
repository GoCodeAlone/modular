#!/usr/bin/env bash
# Bind a new immutable release tag to exactly the protected source tested in CI.
set -euo pipefail

tag="${1:?release tag is required}"
mode="${2:-create}"
[[ $# -le 2 && ( "$mode" == create || "$mode" == verify ) ]]
sha="${GITHUB_SHA:?expected source SHA is required}"
repo="${GITHUB_REPOSITORY:?repository is required}"
[[ "$repo" == GoCodeAlone/modular ]]
[[ "$sha" =~ ^[0-9a-f]{40}$ ]]
[[ "$tag" =~ ^(modules/[a-z][a-z0-9-]*/)?v[0-9]+\.[0-9]+\.[0-9]+$ || "$tag" =~ ^cmd/modcli/v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
[[ "${GITHUB_REF:-}" == refs/heads/main ]]
[[ "$(git rev-parse HEAD)" == "$sha" ]]
git diff --quiet
git diff --cached --quiet
git fetch --no-tags origin refs/heads/main:refs/remotes/origin/main
git merge-base --is-ancestor "$sha" refs/remotes/origin/main

# Create a ref atomically. The API refuses an existing ref, even if it points
# to the same source. Never move, reuse, or delete an already-published tag.
ref="refs/tags/$tag"
if [[ "$mode" == create ]]; then
  created=$(gh api --method POST "repos/$repo/git/refs" -f "ref=$ref" -f "sha=$sha")
  jq -e --arg ref "$ref" --arg sha "$sha" '.ref == $ref and .object.type == "commit" and .object.sha == $sha' <<<"$created" >/dev/null
fi
verified=$(gh api "repos/$repo/git/ref/tags/$tag")
jq -e --arg ref "$ref" --arg sha "$sha" '.ref == $ref and .object.type == "commit" and .object.sha == $sha' <<<"$verified" >/dev/null
