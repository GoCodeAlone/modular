#!/usr/bin/env bash
# Shared core/module release contract classification. Only the structured
# modcli diff is authority; ordinary stdout and Markdown are not.
set -euo pipefail

if [[ $# != 5 ]]; then
  echo 'usage: classify-release-contract.sh MODCLI OLD NEW DIFF_JSON DIFF_MD' >&2
  exit 2
fi
modcli=$1 old=$2 new=$3 json=$4 markdown=$5
[[ -x "$modcli" && -s "$old" && -f "$old" && ! -L "$old" && -s "$new" && -f "$new" && ! -L "$new" &&
   "$json" != "$markdown" && ! -e "$json" && ! -L "$json" && ! -e "$markdown" && ! -L "$markdown" ]] || {
  echo 'Contract classification inputs or fresh output paths invalid' >&2
  exit 1
}
command -v jq >/dev/null || { echo 'jq required for contract classification' >&2; exit 1; }

compare_status=0
"$modcli" contract compare "$old" "$new" -o "$json" --format=json >/dev/null 2>&1 || compare_status=$?
[[ "$compare_status" == 0 || "$compare_status" == 1 ]] || {
  echo 'Contract comparison failed unexpectedly' >&2
  exit 1
}
[[ -s "$json" && -f "$json" && ! -L "$json" ]] || {
  echo 'Contract comparison did not produce structured evidence' >&2
  exit 1
}

# modcli emits snake_case fields and omits empty item arrays. Check counts
# against the actual arrays and the exit-status convention: code 1 is only
# accepted as an authoritative breaking result with matching positive count.
if ! result="$(jq -ers --argjson status "$compare_status" '
  def count_items($key):
    if has($key) then
      .[$key] | if type == "array" and all(.[]; type == "object") then length
                else error("invalid item array") end
    else 0 end;
  def whole: type == "number" and . >= 0 and . == floor;
  if length != 1 or (.[0] | type) != "object"
  then error("expected one structured contract diff") else .[0] end
  | if (.package_name | type) != "string" or (.package_name | length) == 0 or
       (.summary | type) != "object" then error("missing diff identity/summary") else . end
  | .summary as $s
  | [$s.total_breaking_changes, $s.total_additions, $s.total_modifications] as $n
  | if (all($n[]; whole) | not) or ($s.has_breaking_changes | type) != "boolean"
       or $n != [count_items("breaking_changes"), count_items("added_items"), count_items("modified_items")]
       or $s.has_breaking_changes != ($n[0] > 0)
       or $status != (if $n[0] > 0 then 1 else 0 end)
    then error("inconsistent contract evidence") else
      [(if $n[0] > 0 then "major" elif $n[1] > 0 then "minor" else "none" end), $n[]] | @tsv
    end
' "$json" 2>/dev/null)"; then
  echo 'Contract comparison evidence malformed or inconsistent with process result' >&2
  exit 1
fi

# Generate human-readable evidence separately, only from the same inputs.
# A rendering failure is not a release classification.
markdown_status=0
"$modcli" contract compare "$old" "$new" -o "$markdown" --format=markdown >/dev/null 2>&1 || markdown_status=$?
[[ "$markdown_status" == "$compare_status" && -s "$markdown" && -f "$markdown" && ! -L "$markdown" ]] &&
  grep -q '^# API Contract Diff:' "$markdown" || {
  echo 'Contract Markdown rendering failed' >&2
  exit 1
}
printf '%s\n' "$result"
