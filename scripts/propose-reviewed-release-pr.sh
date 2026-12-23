#!/usr/bin/env bash
# Release automation proposes changes; only normal independently reviewed PRs
# can change main. Reuse an open proposal without changing its reviewed head.
set -euo pipefail
branch=${1:?branch required}
title=${2:?title required}
body=${3:?body required}
: "${GITHUB_OUTPUT:?GITHUB_OUTPUT required}"
git check-ref-format --branch "$branch" >/dev/null
existing=$(gh pr list --head "$branch" --base main --state open --json url --jq '.[0].url // empty')
if [[ -n "$existing" ]]; then
  printf 'review_required=true\ncreated=false\npr_url=%s\n' "$existing" >> "$GITHUB_OUTPUT"
  exit 0
fi
git add -A
if git diff --cached --quiet; then
  printf 'review_required=false\ncreated=false\n' >> "$GITHUB_OUTPUT"
  exit 0
fi
# Never overwrite a prior proposal branch or force-push. An orphan branch
# needs normal review/recovery; do not guess that its contents are ours.
if git ls-remote --exit-code --heads origin "refs/heads/$branch" >/dev/null; then
  echo 'Existing remote proposal branch has no open PR; review before retrying.' >&2
  exit 1
else
  rc=$?
  [[ "$rc" == 2 ]] || exit "$rc"
fi
git config user.name 'github-actions'
git config user.email 'github-actions@users.noreply.github.com'
git checkout -b "$branch"
git commit -m "$title"
git push origin "$branch"
url=$(gh pr create --title "$title" --body "$body Independent review and all normal checks must pass before merge." --head "$branch" --base main --draft=false)
printf 'review_required=true\ncreated=true\npr_url=%s\n' "$url" >> "$GITHUB_OUTPUT"
