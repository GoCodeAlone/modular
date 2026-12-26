#!/usr/bin/env bash
# Offline fixture: no GitHub API or real git operations are performed.
set -euo pipefail
repo_dir="$(cd "$(dirname "$0")/.." && pwd -P)"
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
export SHA=0123456789abcdef0123456789abcdef01234567
export GITHUB_SHA="$SHA" GITHUB_REPOSITORY=GoCodeAlone/modular GITHUB_REF=refs/heads/main
export CALLS="$fixture/calls"
mkdir "$fixture/bin"
cat > "$fixture/bin/git" <<'GIT'
#!/usr/bin/env bash
case "$*" in
  'rev-parse HEAD') if [[ "$CASE" == head_mismatch ]]; then echo bad; else echo "$SHA"; fi ;;
  'diff --quiet') [[ "$CASE" != dirty ]] ;;
  'diff --cached --quiet') [[ "$CASE" != staged ]] ;;
  'fetch --no-tags origin refs/heads/main:refs/remotes/origin/main') [[ "$CASE" != fetch_error ]] ;;
  "merge-base --is-ancestor $SHA refs/remotes/origin/main") [[ "$CASE" != unprotected ]] ;;
  *) exit 98 ;;
esac
GIT
cat > "$fixture/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CALLS"
if [[ "$1 $2 ${3:-}" == 'api --method POST' ]]; then
  [[ "$4" == repos/GoCodeAlone/modular/git/refs && "$5" == -f && "$6" == "ref=refs/tags/$TAG" && "$7" == -f && "$8" == "sha=$SHA" ]]
  [[ "$CASE" != existing && "$CASE" != api_error ]] || exit 22
  value="$SHA"; [[ "$CASE" != wrong_create ]] || value=wrong
elif [[ "$1 $2" == "api repos/GoCodeAlone/modular/git/ref/tags/$TAG" ]]; then
  value="$SHA"; [[ "$CASE" != wrong_readback ]] || value=wrong
  [[ "$CASE" != read_error ]] || exit 22
else
  exit 99
fi
printf '{"ref":"refs/tags/%s","object":{"type":"commit","sha":"%s"}}\n' "$TAG" "$value"
GH
chmod +x "$fixture/bin/"{git,gh}
export PATH="$fixture/bin:$PATH"
count=0
run_case() {
  export CASE="$1" TAG="$2"
  expected="$3"; calls="$4"; mode="${5:-create}"; : > "$CALLS"
  set +e
  bash "$repo_dir/scripts/create-release-tag.sh" "$TAG" "$mode"
  result=$?
  set -e
  if [[ "$expected" == success ]]; then [[ "$result" == 0 ]]; else [[ "$result" != 0 ]]; fi
  [[ "$(wc -l < "$CALLS" | tr -d ' ')" == "$calls" ]]
  count=$((count + 1))
}
run_case success v1.13.7 success 2
run_case success modules/eventbus/v2.12.2 success 2
run_case success cmd/modcli/v1.1.0 success 2
run_case success cmd/modcli/v1.1.0 success 1 verify
run_case success cmd/modcli/v2.0.0 fail 0
run_case success cli-v1.1.0 fail 0
run_case success modcli/v1.1.0 fail 0
for case in head_mismatch dirty staged fetch_error unprotected; do run_case "$case" v1.13.7 fail 0; done
for case in existing api_error wrong_create; do run_case "$case" v1.13.7 fail 1; done
for case in wrong_readback read_error; do run_case "$case" v1.13.7 fail 2; done
run_case success v1.13.7 success 1 verify
run_case wrong_readback v1.13.7 fail 1 verify
run_case read_error v1.13.7 fail 1 verify
run_case success v1.13.7 fail 0 unknown
run_case success v1.13.7-rc fail 0
GITHUB_REF=refs/heads/test run_case success v1.13.7 fail 0
GITHUB_REPOSITORY=other/repo run_case success v1.13.7 fail 0
printf 'PASS %s offline source-binding cases\n' "$count"
