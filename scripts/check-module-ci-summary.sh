#!/usr/bin/env bash
# Required aggregate: only explicitly applicable module results may be green.
set -euo pipefail

summary="${GITHUB_STEP_SUMMARY:?missing job summary destination}"
detect="${CI_DETECT_RESULT:-}"
tests="${CI_TEST_RESULT:-}"
verify="${CI_VERIFY_RESULT:-}"
lint="${CI_LINT_RESULT:-}"
modules_json="${CI_MODULES_JSON:-}"
matrix_json="${CI_MATRIX_JSON:-}"

{
  printf '# Module Test Results\n\n'
  printf '| Job Type | Status |\n|----------|--------|\n'
  printf '| Detection | %s |\n| Tests | %s |\n| Verification | %s |\n| Linting | %s |\n\n' \
    "$detect" "$tests" "$verify" "$lint"
} >> "$summary"

fail() {
  printf '❌ **%s**\n' "$1" >> "$summary"
  printf '%s\n' "$1" >&2
  exit 1
}

[[ "$detect" == success ]] || fail 'Module detection did not succeed; applicability is unknown.'
if ! modules=$(jq -ce -s '
  if length == 1 and (.[0] | type == "array" and
      all(.[]; type == "string" and test("^[A-Za-z0-9][A-Za-z0-9._-]*$")) and
      length == (unique | length))
  then .[0] else empty end
' <<< "$modules_json"); then
  fail 'Module detection output is missing or invalid.'
fi
if ! jq -e -s --argjson expected "$modules" '
  length == 1 and (.[0] | type == "object" and keys == ["module"] and .module == $expected)
' <<< "$matrix_json" >/dev/null; then
  fail 'Module matrix does not exactly match validated module selection.'
fi

printf '**Modules selected:** %s\n\n' "$(jq -r 'join(", ")' <<< "$modules")" >> "$summary"
if [[ "$modules" == '[]' ]]; then
  [[ "$tests" == skipped && "$verify" == skipped && "$lint" == skipped ]] ||
    fail 'Empty module selection requires all module jobs to be skipped.'
  printf '✅ **No modules selected; all module jobs were correctly skipped.**\n' >> "$summary"
else
  [[ "$tests" == success && "$verify" == success && "$lint" == success ]] ||
    fail 'Applicable module tests, verification, and linting must all succeed.'
  printf '✅ **All applicable module checks passed.**\n' >> "$summary"
fi
