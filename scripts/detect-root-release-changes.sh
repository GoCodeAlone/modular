#!/usr/bin/env bash
set -euo pipefail

# Compare the root module's tracked release inputs at two revisions. Nested
# modules have independent version histories, even outside modules/ (modcli,
# tools, etc.). Inspect each revision's boundaries so moving existing source
# into or out of a nested module also changes the root inventory.
[[ $# -eq 2 ]] || { echo 'usage: detect-root-release-changes.sh BASE_OR_EMPTY HEAD' >&2; exit 2; }
base=$1
head=$2
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

inventory() {
    local ref=$1 output=$2 tree entry path mode dir nested
    local boundaries=()
    : > "$output"
    [[ -n "$ref" ]] || return 0
    tree=$(git rev-parse --verify --end-of-options "${ref}^{tree}")
    git ls-tree -r -z "$tree" > "$work/tree"

    while IFS= read -r -d '' entry; do
        path=${entry#*$'\t'}
        if [[ "$path" == */go.mod ]]; then
            mode=${entry%% *}
            case "$mode" in
                100644|100755) boundaries+=("${path%/go.mod}") ;;
                *) echo 'non-regular nested go.mod; cannot classify root ownership' >&2; return 2 ;;
            esac
        fi
    done < "$work/tree"

    while IFS= read -r -d '' entry; do
        path=${entry#*$'\t'}
        case "$path" in
            modules/*|examples/*|.github/*|*_test.go) continue ;;
            go.mod|*.go) ;;
            *) continue ;;
        esac
        nested=false
        for dir in "${boundaries[@]-}"; do
            if [[ -n "$dir" && "$path" == "$dir/"* ]]; then
                nested=true
                break
            fi
        done
        [[ "$nested" == false ]] || continue
        # Preserve mode, object identity and full NUL-delimited path. Git's
        # recursive tree order is deterministic; no filename quoting/splitting.
        printf '%s\0' "$entry" >> "$output"
    done < "$work/tree"
}

inventory "$base" "$work/base"
inventory "$head" "$work/head"
if cmp -s "$work/base" "$work/head"; then
    printf 'false\n'
else
    rc=$?
    [[ "$rc" == 1 ]] || exit "$rc"
    printf 'true\n'
fi
