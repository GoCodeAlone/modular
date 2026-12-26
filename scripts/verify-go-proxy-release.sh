#!/usr/bin/env bash
# Read-only verification of a published canonical Modular Go module release.
# Exit 75 means the canonical release exists but proxy visibility is pending.
# No caller may use this receipt to recreate, move or delete a release tag.
set -euo pipefail
umask 077

fail() { printf '%s\n' "$1" >&2; exit 1; }
[[ $# -eq 2 ]] || fail 'expected canonical tag and signed source SHA'
tag=$1
sha=$2
[[ "$sha" =~ ^[0-9a-f]{40}$ && ${#tag} -le 128 ]] || fail 'invalid release identity'
[[ "$tag" =~ ^(modules/[a-z][a-z0-9-]*/)?v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ || "$tag" =~ ^cmd/modcli/v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || fail 'invalid canonical release tag'
repo=GoCodeAlone/modular
version=${tag##*/}
major=${version#v}; major=${major%%.*}
subdir=''
if [[ "$tag" == modules/* || "$tag" == cmd/modcli/* ]]; then subdir=${tag%/*}; fi
module=github.com/GoCodeAlone/modular
manifest=go.mod
proxy_path=github.com/%21go%21code%21alone/modular
if [[ -n "$subdir" ]]; then
    module="$module/$subdir"
    manifest="$subdir/go.mod"
    proxy_path="$proxy_path/$subdir"
fi
if [[ "$major" != 0 && "$major" != 1 ]]; then
    module="$module/v$major"
    proxy_path="$proxy_path/v$major"
fi
ref="refs/tags/$tag"
work=$(mktemp -d)
# The isolated Go module cache belongs only to this verification. Preserve
# the verifier's original exit status (including pending=75), but never
# claim a successful workflow when its owned workspace could not be removed.
cleanup() {
    local rc=$?
    trap - EXIT
    if ! rm -rf -- "$work" 2>/dev/null; then
        printf '%s\n' 'isolated verifier cleanup failed' >&2
        if [[ "$rc" == 0 ]]; then rc=1; fi
    fi
    exit "$rc"
}
trap cleanup EXIT
# Require exactly one JSON object and one occurrence of every member path.
# jq's normal parser chooses the last duplicate member. In its stream, a
# scalar or empty container produces its own path; a nonempty container's
# closing marker identifies its parent path. Count both, including earlier
# wrong-type objects/arrays before a valid scalar. Typed array indices keep
# distinct array elements separate from object member names.
strict_json() {
    jq -se 'length==1 and (.[0]|type=="object")' "$1" >/dev/null 2>&1 &&
        jq --stream -se '[.[] | if length==2 then .[0] elif length==1 then .[0][0:-1] else empty end | select(length>0)] | group_by(.) | all(length==1)' "$1" >/dev/null 2>&1
}
# Bounded authenticated GET only; no raw API errors or credential output.
read_api() {
    local endpoint=$1 output=$2
    (ulimit -f 2048; timeout --kill-after=5s 30s gh api --method GET "$endpoint" > "$output" 2>/dev/null) || fail 'canonical GitHub readback failed'
    [[ $(wc -c < "$output") -le 1048576 ]] || fail 'canonical GitHub response exceeded bound'
    strict_json "$output" || fail 'invalid or duplicate canonical GitHub response'
}
read_api "repos/$repo/git/ref/tags/$tag" "$work/ref.json"
jq -se --arg ref "$ref" --arg sha "$sha" 'length==1 and (.[0] | .ref==$ref and .object.type=="commit" and .object.sha==$sha)' "$work/ref.json" >/dev/null 2>&1 || fail 'canonical tag identity mismatch'
read_api "repos/$repo/git/commits/$sha" "$work/commit.json"
jq -se --arg sha "$sha" 'length==1 and (.[0] | .sha==$sha and .verification.verified==true)' "$work/commit.json" >/dev/null 2>&1 || fail 'canonical source is not verified'
read_api "repos/$repo/releases/tags/$tag" "$work/release.json"
jq -se --arg tag "$tag" 'length==1 and (.[0] | .tag_name==$tag and .draft==false and .prerelease==false and (.id|type=="number" and .>0))' "$work/release.json" >/dev/null 2>&1 || fail 'canonical published release mismatch'
read_api "repos/$repo/contents/$manifest?ref=$sha" "$work/manifest.json"
jq -se --arg manifest "$manifest" 'length==1 and (.[0] | .path==$manifest and .type=="file" and .encoding=="base64" and (.size|type=="number" and .>0 and .<=65536 and floor==.) and (.content|type=="string" and length>0 and length<=90000) and (.sha|type=="string" and test("^[0-9a-f]{40}$")))' "$work/manifest.json" >/dev/null 2>&1 || fail 'invalid tagged module manifest'
# GitHub's contents API may wrap base64 at 60 columns with LF. Accept
# canonical unwrapped or 60-column wrapped alphabet/padding only, and
# round-trip with the byte-safe base64 utility to reject noncanonical pad bits.
jq -e '
    .content as $content |
    ($content|split("\n")) as $lines |
    (if ($lines|length)==1 then true
     else (if $lines[-1]=="" then $lines[0:-1] else $lines end) |
        length>0 and all(.[0:-1][];length==60) and (.[-1]|length>0 and length<=60)
     end) and
    ($content|gsub("\n";"")|length>0 and test("^([A-Za-z0-9+/]{4})*([A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$"))
' "$work/manifest.json" >/dev/null 2>&1 || fail 'invalid tagged module manifest encoding'
encoded=$(jq -jr '.content|gsub("\n";"")' "$work/manifest.json")
printf '%s' "$encoded" | base64 -d > "$work/tagged.mod" 2>/dev/null || fail 'invalid tagged module manifest encoding'
[[ "$(base64 < "$work/tagged.mod" | tr -d '\n')" == "$encoded" ]] || fail 'noncanonical tagged module manifest encoding'
[[ $(wc -c < "$work/tagged.mod") -eq $(jq -r '.size' "$work/manifest.json") ]] || fail 'tagged module manifest size mismatch'
[[ "$(git hash-object --stdin < "$work/tagged.mod")" == "$(jq -r '.sha' "$work/manifest.json")" ]] || fail 'tagged module blob identity mismatch'
# Isolate from inherited alternate manifests, workspaces, private/direct proxy
# fallback, persistent Go config and checksum overrides. Do not use a checkout
# go.sum or an existing module cache as evidence for public availability.
export GOWORK=off GOENV=off GOFLAGS='' GO111MODULE=on GOTOOLCHAIN=local
export GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GOPRIVATE='' GONOPROXY='' GONOSUMDB='' GOINSECURE='' GOAUTH=off
export GOMODCACHE="$work/modcache" GOCACHE="$work/gocache"
timeout --kill-after=5s 20s go mod edit -json "$work/tagged.mod" > "$work/module.json" 2>/dev/null || fail 'tagged go.mod could not be parsed'
if [[ $(wc -c < "$work/module.json") -gt 65536 ]] || ! strict_json "$work/module.json"; then
    fail 'invalid parsed module receipt'
fi
jq -se --arg module "$module" 'length==1 and (.[0].Module.Path==$module)' "$work/module.json" >/dev/null 2>&1 || fail 'tagged module declaration mismatch'
printf 'canonical_release=published tag=%s source=%s\n' "$tag" "$sha"

# The public .info lookup happens only after the canonical release exists.
# Six attempts, <=20s each, 465s total backoff; no redirects or alternate URL.
# Only defined transient status/transport errors are retryable. A successful
# but malformed or wrong-identity response is a hard failure, never a retry.
identity() {
    strict_json "$1" || return 1
    jq -se --arg version "$version" --arg sha "$sha" --arg ref "$ref" --arg subdir "$subdir" --arg url "https://github.com/$repo" \
        'length==1 and (.[0] | .Version==$version and .Origin.VCS=="git" and .Origin.URL==$url and .Origin.Hash==$sha and .Origin.Ref==$ref and (if $subdir=="" then ((.Origin|has("Subdir")|not) or .Origin.Subdir=="") else .Origin.Subdir==$subdir end))' "$1" >/dev/null 2>&1
}

delays=(15 30 60 120 240)
for (( attempt=0; attempt<6; attempt++ )); do
    rc=0
    status=$(curl -q --silent --proto '=https' --tlsv1.2 --connect-timeout 5 --max-time 20 --max-filesize 65536 --max-redirs 0 --output "$work/info.json" --write-out '%{http_code}' "https://proxy.golang.org/$proxy_path/@v/$version.info" 2>/dev/null) || rc=$?
    if [[ "$rc" == 0 && "$status" == 200 ]]; then
        if [[ $(wc -c < "$work/info.json") -gt 65536 ]] || ! identity "$work/info.json"; then
            fail 'public proxy identity mismatch'
        fi
        break
    fi
    if [[ "$rc" == 0 ]]; then
        case "$status" in 404|408|429|5[0-9][0-9]) ;; *) fail 'non-transient public proxy status' ;; esac
    else
        case "$rc" in 6|7|18|28|52|55|56) ;; *) fail 'non-transient public proxy transport failure' ;; esac
    fi
    if [[ "$attempt" == 5 ]]; then
        printf 'proxy_visibility=pending tag=%s source=%s\n' "$tag" "$sha" >&2
        exit 75
    fi
    sleep "${delays[$attempt]}"
done

# An exact public .info alone is not an authenticated module download. Go's
# official checksum database verification on a fresh cache authenticates the
# zip and go.mod. Make only this invocation's owned module cache writable
# so normal cleanup can remove Go's extracted directories. Unknown/authenticity failures fail closed, not blind retry.
(cd "$work"; timeout --kill-after=5s 120s go mod download -modcacherw -json "$module@$version" > "$work/download.json" 2>/dev/null) || fail 'public module checksum verification failed'
[[ $(wc -c < "$work/download.json") -le 65536 ]] || fail 'module download receipt exceeded bound'
strict_json "$work/download.json" || fail 'invalid or duplicate public module download receipt'
jq -se --arg module "$module" --arg version "$version" 'length==1 and (.[0] | .Path==$module and .Version==$version and (.Error//"")=="" and (.Sum|type=="string" and test("^h1:[A-Za-z0-9+/]{43}=$")) and (.GoModSum|type=="string" and test("^h1:[A-Za-z0-9+/]{43}=$")) and (.Info|type=="string") and (.GoMod|type=="string"))' "$work/download.json" >/dev/null 2>&1 || fail 'invalid public module checksum receipt'
info=$(jq -r '.Info' "$work/download.json")
gomod=$(jq -r '.GoMod' "$work/download.json")
[[ "$info" == "$GOMODCACHE/"* && "$gomod" == "$GOMODCACHE/"* ]] || fail 'module receipt escaped isolated cache'
[[ -f "$info" && -f "$gomod" ]] || fail 'missing downloaded module metadata'
cache_root=$(realpath "$GOMODCACHE") || fail 'invalid isolated cache path'
info=$(realpath "$info") || fail 'invalid downloaded info path'
gomod=$(realpath "$gomod") || fail 'invalid downloaded manifest path'
[[ "$info" == "$cache_root/"* && "$gomod" == "$cache_root/"* ]] || fail 'module receipt escaped isolated cache'
[[ $(wc -c < "$info") -le 65536 && $(wc -c < "$gomod") -le 65536 ]] || fail 'invalid downloaded module metadata'
if ! identity "$info" || ! cmp -s "$work/tagged.mod" "$gomod"; then
    fail 'downloaded module did not match canonical source'
fi
printf 'proxy_visibility=verified module=%s version=%s source=%s sum=%s gomod_sum=%s\n' "$module" "$version" "$sha" "$(jq -r '.Sum' "$work/download.json")" "$(jq -r '.GoModSum' "$work/download.json")"
