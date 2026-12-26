#!/usr/bin/env bash
# Read-only CLI release plan for the independently versioned Go module.
set -euo pipefail
[[ $# == 1 && "${GITHUB_REF:-}" == refs/heads/main && "${GITHUB_REPOSITORY:-}" == GoCodeAlone/modular ]]
version=$1
[[ ${#version} -le 64 && "$version" =~ ^v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
[[ "${GITHUB_SHA:-}" =~ ^[0-9a-f]{40}$ && "$(git rev-parse HEAD)" == "$GITHUB_SHA" ]]
git diff --quiet
git diff --cached --quiet
# Fetching tags alone retains a deleted remote tag. Compare exact canonical
# ref/object identities, read-only, rather than pruning or mutating local refs.
# Git's remote response is tab-delimited; reject invalid/duplicate rows.
canonical_census() {
    local raw=$1 line oid ref canonical='' sorted
    if [[ -z "$raw" ]]; then return 0; fi
    [[ -z "$(printf '%s\n' "$raw" | cut -f2 | LC_ALL=C sort | uniq -d)" ]] || return 1
    while IFS= read -r line; do
        oid=${line%%$'\t'*}
        ref=${line#*$'\t'}
        [[ "$line" == "$oid"$'\t'"$ref" && "$oid" =~ ^[0-9a-f]{40}$ && "$ref" == refs/tags/cmd/modcli/v* && ! "$ref" =~ [[:space:]] ]] || return 1
        git check-ref-format "$ref" >/dev/null || return 1
        if [[ "$ref" =~ ^refs/tags/cmd/modcli/v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
            canonical+="$line"$'\n'
        fi
    done <<<"$raw"
    sorted=$(printf '%s' "$canonical" | LC_ALL=C sort)
    if [[ -n "$sorted" ]]; then
        printf '%s\n' "$sorted"
    fi
}
remote_raw=$(git ls-remote --tags --refs origin 'refs/tags/cmd/modcli/v*')
local_raw=$(git for-each-ref --format='%(objectname)%09%(refname)' 'refs/tags/cmd/modcli/v*')
remote_census=$(canonical_census "$remote_raw")
local_census=$(canonical_census "$local_raw")
[[ "$remote_census" == "$local_census" ]] || { echo 'canonical remote and local CLI tag identities differ' >&2; exit 1; }
tag_census=$(printf '%s\n' "$remote_census" | git hash-object --stdin)
tag="cmd/modcli/$version"
previous=''
tags=$(git tag --list --sort=-version:refname 'cmd/modcli/v*')
while IFS= read -r existing; do
    if [[ "$existing" =~ ^cmd/modcli/v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
        previous="$existing"
        break
    fi
done <<<"$tags"
if [[ -n "$previous" ]]; then
    [[ "$tag" != "$previous" ]]
    # Require advancement relative to the highest existing canonical tag.
    [[ "$(printf '%s\n%s\n' "$previous" "$tag" | LC_ALL=C sort -V | tail -1)" == "$tag" ]]
    git merge-base --is-ancestor "$previous" "$GITHUB_SHA"
fi
printf 'version=%s\ntag=%s\nprevious_tag=%s\ntag_census=%s\n' "$version" "$tag" "$previous" "$tag_census" >> "${GITHUB_OUTPUT:?missing output path}"
