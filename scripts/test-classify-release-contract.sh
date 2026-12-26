#!/usr/bin/env bash
set -euo pipefail

classifier="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/classify-release-contract.sh"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT

# The actual CLI fixture uses minimal real API contracts and compares them
# through the production command. CI builds modcli from this exact checkout.
if [[ $# == 1 ]]; then
  modcli=$1
  cat > "$tmp/old.json" <<'JSON'
{"package_name":"fixture","functions":[{"name":"Existing","package":"fixture"}]}
JSON
  cat > "$tmp/add.json" <<'JSON'
{"package_name":"fixture","functions":[{"name":"Existing","package":"fixture"},{"name":"Added","package":"fixture"}]}
JSON
  cat > "$tmp/break.json" <<'JSON'
{"package_name":"fixture"}
JSON
  for case in same add break; do
    case "$case" in
      same) input=old; expected=$'none\t0\t0\t0' ;;
      add) input=add; expected=$'minor\t0\t1\t0' ;;
      break) input=break; expected=$'major\t1\t0\t0' ;;
    esac
    output=$(bash "$classifier" "$modcli" "$tmp/old.json" "$tmp/$input.json" "$tmp/$case.diff.json" "$tmp/$case.md")
    [[ "$output" == "$expected" ]] || { echo "Actual CLI classification differs: $case ($output)" >&2; exit 1; }
    echo "actual CLI $case: $output"
  done
  exit 0
fi
[[ $# == 0 ]]

# Stub only the child compare process, not the classifier. In particular
# emit the normal nonempty "Contract diff saved" line that caused the bug.
cat > "$tmp/modcli" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 7 && $1 == contract && $2 == compare && $5 == -o ]]
case "$7" in
  --format=json)
    printf 'json\n' >> "$CALLS"
    if [[ "$PAYLOAD" != missing ]]; then printf '%s\n' "$PAYLOAD" > "$6"; fi
    echo "Contract diff saved to $6"
    exit "$COMPARE_STATUS" ;;
  --format=markdown)
    printf 'markdown\n' >> "$CALLS"
    if [[ "$MARKDOWN_STATUS" != 2 ]]; then
      printf '# API Contract Diff: fixture\n' > "$6"
    fi
    echo "Contract diff saved to $6"
    exit "$MARKDOWN_STATUS" ;;
  *) exit 90 ;;
esac
SH
chmod 0700 "$tmp/modcli"
printf '{}\n' > "$tmp/old.json"; printf '{}\n' > "$tmp/new.json"

none='{"package_name":"fixture","summary":{"total_breaking_changes":0,"total_additions":0,"total_modifications":0,"has_breaking_changes":false}}'
added='{"package_name":"fixture","added_items":[{}],"summary":{"total_breaking_changes":0,"total_additions":1,"total_modifications":0,"has_breaking_changes":false}}'
modified='{"package_name":"fixture","modified_items":[{}],"summary":{"total_breaking_changes":0,"total_additions":0,"total_modifications":1,"has_breaking_changes":false}}'
breaking='{"package_name":"fixture","breaking_changes":[{}],"added_items":[{}],"summary":{"total_breaking_changes":1,"total_additions":1,"total_modifications":0,"has_breaking_changes":true}}'

check() {
  local name=$1 payload=$2 compare=$3 render=$4 expected=$5 calls_expected=$6
  local status=0 output
  local calls="$tmp/$name.calls" json="$tmp/$name.json" md="$tmp/$name.md"
  : > "$calls"
  output="$(PAYLOAD="$payload" COMPARE_STATUS="$compare" MARKDOWN_STATUS="$render" CALLS="$calls" \
    bash "$classifier" "$tmp/modcli" "$tmp/old.json" "$tmp/new.json" "$json" "$md" 2>"$tmp/$name.err")" || status=$?
  if [[ "$expected" == fail ]]; then
    [[ "$status" != 0 && -z "$output" ]] || { echo "False classification: $name ($output)" >&2; exit 1; }
  else
    [[ "$status" == 0 && "$output" == "$expected" ]] || { cat "$tmp/$name.err" >&2; echo "Unexpected classification: $name ($output)" >&2; exit 1; }
  fi
  [[ "$(cat "$calls")" == "$calls_expected" ]] || { echo "Unexpected comparator invocation: $name" >&2; exit 1; }
  printf '%s: exit %s\n' "$name" "$status"
}
both=$'json\nmarkdown'
check unchanged "$none" 0 0 $'none\t0\t0\t0' "$both"
check additions "$added" 0 0 $'minor\t0\t1\t0' "$both"
check documentation-only "$modified" 0 0 $'none\t0\t0\t1' "$both"
check breaking "$breaking" 1 1 $'major\t1\t1\t0' "$both"
check missing-output missing 0 0 fail json
check bad-json '{' 0 0 fail json
check multiple-json "$none$none" 0 0 fail json
check wrong-case '{"package_name":"fixture","Summary":{"TotalBreakingChanges":0,"TotalAdditions":0,"TotalModifications":0}}' 0 0 fail json
check omitted-count '{"package_name":"fixture","summary":{"total_additions":0,"total_modifications":0,"has_breaking_changes":false}}' 0 0 fail json
check fractional-count "${none/total_additions\":0/total_additions\":0.5}" 0 0 fail json
check negative-count "${none/total_additions\":0/total_additions\":-1}" 0 0 fail json
check string-count "${none/total_additions\":0/total_additions\":\"0\"}" 0 0 fail json
check wrong-array-count "${added/total_additions\":1/total_additions\":0}" 0 0 fail json
check contradictory-flag "${breaking/has_breaking_changes\":true/has_breaking_changes\":false}" 1 1 fail json
check unknown-error "$none" 1 0 fail json
check breaking-zero-status "$breaking" 0 0 fail json
check unexpected-exit "$breaking" 9 1 fail json
check render-failure "$none" 0 2 fail "$both"
check render-inconsistent "$breaking" 1 0 fail "$both"

# A stale structured receipt must not turn a later process failure into a
# valid release proposal; refuse before invoking the comparator at all.
printf '%s\n' "$none" > "$tmp/stale.json"
: > "$tmp/stale.calls"
status=0
PAYLOAD="$none" COMPARE_STATUS=0 MARKDOWN_STATUS=0 CALLS="$tmp/stale.calls" \
  bash "$classifier" "$tmp/modcli" "$tmp/old.json" "$tmp/new.json" "$tmp/stale.json" "$tmp/stale.md" > "$tmp/stale.out" 2>&1 || status=$?
[[ "$status" != 0 && ! -s "$tmp/stale.calls" ]]
echo 'stale-output: refused before comparison'
echo 'Release classifier fixtures passed.'
