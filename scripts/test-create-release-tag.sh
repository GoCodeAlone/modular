#!/usr/bin/env bash
# Offline fixture: no GitHub API or real git operations are performed.
set -euo pipefail
repo_dir="$(cd "$(dirname "$0")/.." && pwd -P)"
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
die() { printf 'tag source-binding fixture: %s\n' "$1" >&2; exit 1; }
# Choose an exact interpreter for the helper; the fixture assertions and
# stubs also fail explicitly on Bash 3.2 rather than relying on errexit.
helper_shell="${TAG_TEST_SHELL:-$(command -v bash)}"
[[ "$helper_shell" == /* && -x "$helper_shell" ]] || die 'invalid helper interpreter'
command -v jq >/dev/null || die 'jq is required'
export SHA=0123456789abcdef0123456789abcdef01234567
export GITHUB_SHA="$SHA" GITHUB_REPOSITORY=GoCodeAlone/modular GITHUB_REF=refs/heads/main
export CALLS="$fixture/calls" GIT_CALLS="$fixture/git-calls"
mkdir "$fixture/bin"
cat > "$fixture/bin/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GIT_CALLS"
case "$*" in
  'rev-parse HEAD')
    if [[ "$CASE" == head_error ]]; then exit 98; fi
    if [[ "$CASE" == head_mismatch ]]; then echo bad; else echo "$SHA"; fi ;;
  'diff --quiet') [[ "$CASE" != dirty ]] || exit 98 ;;
  'diff --cached --quiet') [[ "$CASE" != staged ]] || exit 98 ;;
  'fetch --no-tags origin refs/heads/main:refs/remotes/origin/main') [[ "$CASE" != fetch_error ]] || exit 98 ;;
  "merge-base --is-ancestor $SHA refs/remotes/origin/main") [[ "$CASE" != unprotected ]] || exit 98 ;;
  *) exit 98 ;;
esac
GIT
cat > "$fixture/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CALLS"
if [[ "$1 $2 ${3:-}" == 'api --method POST' ]]; then
  [[ "$4" == repos/GoCodeAlone/modular/git/refs && "$5" == -f && "$6" == "ref=refs/tags/$TAG" && "$7" == -f && "$8" == "sha=$SHA" ]] || exit 99
  [[ "$CASE" != existing && "$CASE" != api_error ]] || exit 22
  value="$SHA"; [[ "$CASE" != wrong_create ]] || value=wrong
  if [[ "$CASE" == malformed_create ]]; then printf 'not-json\n'; exit 0; fi
elif [[ "$1 $2" == "api repos/GoCodeAlone/modular/git/ref/tags/$TAG" ]]; then
  value="$SHA"; [[ "$CASE" != wrong_readback ]] || value=wrong
  [[ "$CASE" != read_error ]] || exit 22
  if [[ "$CASE" == malformed_readback ]]; then printf 'not-json\n'; exit 0; fi
else
  exit 99
fi
printf '{"ref":"refs/tags/%s","object":{"type":"commit","sha":"%s"}}\n' "$TAG" "$value"
GH
chmod +x "$fixture/bin/"{git,gh}
export PATH="$fixture/bin:$PATH"
printf '%s\n' 'rev-parse HEAD' 'diff --quiet' 'diff --cached --quiet' \
  'fetch --no-tags origin refs/heads/main:refs/remotes/origin/main' \
  "merge-base --is-ancestor $SHA refs/remotes/origin/main" > "$fixture/expected-git"
count=0
run_case() {
  local expected="$3" git_count="$4" gh_count="$5" mode="${6:-create}" result
  export CASE="$1" TAG="$2"
  shift 5
  if [[ $# == 0 ]]; then set -- create; fi
  : > "$CALLS"
  : > "$GIT_CALLS"
  set +e
  "$helper_shell" --noprofile --norc "$repo_dir/scripts/create-release-tag.sh" "$TAG" "$@"
  result=$?
  set -e
  if [[ "$expected" == success ]]; then
    [[ "$result" == 0 ]] || die "$CASE/$TAG expected success, got $result"
  else
    [[ "$result" != 0 ]] || die "$CASE/$TAG unexpectedly passed"
  fi
  if [[ "$git_count" == 0 ]]; then
    : > "$fixture/expected-prefix"
  else
    head -n "$git_count" "$fixture/expected-git" > "$fixture/expected-prefix"
  fi
  cmp "$fixture/expected-prefix" "$GIT_CALLS" || die "$CASE/$TAG unexpected Git calls"
  : > "$fixture/expected-gh"
  if [[ "$mode" == create && "$gh_count" -gt 0 ]]; then
    printf '%s\n' "api --method POST repos/GoCodeAlone/modular/git/refs -f ref=refs/tags/$TAG -f sha=$SHA" >> "$fixture/expected-gh"
  fi
  if [[ "$gh_count" == 2 || ( "$mode" == verify && "$gh_count" == 1 ) ]]; then
    printf '%s\n' "api repos/GoCodeAlone/modular/git/ref/tags/$TAG" >> "$fixture/expected-gh"
  fi
  cmp "$fixture/expected-gh" "$CALLS" || die "$CASE/$TAG unexpected provider calls"
  count=$((count + 1))
}
run_case success v1.13.7 success 5 2
run_case success modules/eventbus/v2.12.2 success 5 2
run_case success cmd/modcli/v1.1.0 success 5 2
run_case success cmd/modcli/v1.1.0 success 5 1 verify
run_case success cmd/modcli/v2.0.0 fail 0 0
run_case success cli-v1.1.0 fail 0 0
run_case success modcli/v1.1.0 fail 0 0
run_case head_mismatch v1.13.7 fail 1 0
run_case head_error v1.13.7 fail 1 0
run_case dirty v1.13.7 fail 2 0
run_case staged v1.13.7 fail 3 0
run_case fetch_error v1.13.7 fail 4 0
run_case unprotected v1.13.7 fail 5 0
for case in existing api_error wrong_create malformed_create; do run_case "$case" v1.13.7 fail 5 1; done
for case in wrong_readback read_error malformed_readback; do run_case "$case" v1.13.7 fail 5 2; done
run_case success v1.13.7 success 5 1 verify
run_case wrong_readback v1.13.7 fail 5 1 verify
run_case read_error v1.13.7 fail 5 1 verify
run_case malformed_readback v1.13.7 fail 5 1 verify
run_case success v1.13.7 fail 0 0 unknown
run_case success v1.13.7 fail 0 0 create extra
run_case success '' fail 0 0
run_case success v1.13.7-rc fail 0 0
GITHUB_REF=refs/heads/test run_case success v1.13.7 fail 0 0
GITHUB_REF=refs/heads/release/v2 run_case success v2.0.1 fail 0 0
GITHUB_REPOSITORY=other/repo run_case success v1.13.7 fail 0 0
GITHUB_SHA=bad run_case success v1.13.7 fail 0 0
GITHUB_SHA=0000000000000000000000000000000000000000 run_case success v1.13.7 fail 1 0
printf 'PASS %s offline source-binding cases (%s)\n' "$count" "$("$helper_shell" --version | head -n1)"
