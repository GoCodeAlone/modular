#!/usr/bin/env bash
set -euo pipefail

checker="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-module-ci-summary.sh"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT

check() {
  local name="$1" expected="$2" detect="$3" modules="$4" matrix="$5" tests="$6" verify="$7" lint="$8"
  local summary="$tmp/$name.md" output="$tmp/$name.out" status=0
  GITHUB_STEP_SUMMARY="$summary" CI_DETECT_RESULT="$detect" CI_MODULES_JSON="$modules" CI_MATRIX_JSON="$matrix" \
    CI_TEST_RESULT="$tests" CI_VERIFY_RESULT="$verify" CI_LINT_RESULT="$lint" \
    bash "$checker" >"$output" 2>&1 || status=$?
  if [[ "$expected" == pass ]]; then
    [[ "$status" == 0 ]] || { cat "$output" >&2; echo "Unexpected failure: $name" >&2; exit 1; }
    grep -Fq '✅' "$summary"
    if [[ "$modules" == '[]' ]]; then
      grep -Fq 'correctly skipped' "$summary"
    else
      grep -Fq 'All applicable module checks passed' "$summary"
    fi
  else
    [[ "$status" != 0 ]] || { echo "False green: $name" >&2; exit 1; }
    grep -Fq '❌' "$summary"
  fi
  printf '%s: %s (exit %s)\n' "$name" "$expected" "$status"
}

selected='["auth","cache"]'
matrix='{"module":["auth","cache"]}'
empty='[]'
empty_matrix='{"module":[]}'

check all-pass pass success "$selected" "$matrix" success success success
check empty-selection pass success "$empty" "$empty_matrix" skipped skipped skipped
check detect-fail fail failure "$empty" "$empty_matrix" skipped skipped skipped
check detect-skipped fail skipped "$empty" "$empty_matrix" skipped skipped skipped
check detect-cancelled fail cancelled "$empty" "$empty_matrix" skipped skipped skipped
check test-fail fail success "$selected" "$matrix" failure success success
check verify-fail fail success "$selected" "$matrix" success failure success
check lint-fail fail success "$selected" "$matrix" success success failure
check applicable-skipped fail success "$selected" "$matrix" success skipped success
check applicable-cancelled fail success "$selected" "$matrix" success success cancelled
check empty-but-fail fail success "$empty" "$empty_matrix" skipped failure skipped
check empty-but-success fail success "$empty" "$empty_matrix" success skipped skipped
check malformed-selection fail success 'not-json' "$matrix" success success success
check duplicate-selection fail success '["auth","auth"]' '{"module":["auth","auth"]}' success success success
check missing-selection fail success '' "$empty_matrix" skipped skipped skipped
check missing-matrix fail success "$empty" '' skipped skipped skipped
check mismatch-matrix fail success "$empty" "$matrix" skipped skipped skipped
check unknown-result fail success "$selected" "$matrix" success success ''
echo 'Module CI summary fixtures passed.'
