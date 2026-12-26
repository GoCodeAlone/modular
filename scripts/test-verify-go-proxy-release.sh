#!/usr/bin/env bash
# Offline exact helper regression: all external commands are fixture doubles.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
export SHA=0123456789abcdef0123456789abcdef01234567
export BAD_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export CALLS="$fixture/calls" ATTEMPTS="$fixture/attempts"
mkdir "$fixture/bin"
cat > "$fixture/bin/timeout" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == --kill-after=5s ]] || exit 91
shift
case "$1 $2" in '30s gh'|'20s go'|'120s go') ;; *) exit 91;; esac
shift
exec "$@"
MOCK
cat > "$fixture/bin/gh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 4 && $1 == api && $2 == --method && $3 == GET ]] || exit 92
printf 'gh %s\n' "$4" >> "$CALLS"
case "$4" in
    "repos/GoCodeAlone/modular/git/ref/tags/$TAG")
        value=$SHA; [[ $CASE != wrong_ref ]] || value=$BAD_SHA
        json=$(jq -nc --arg tag "refs/tags/$TAG" --arg sha "$value" '{ref:$tag,object:{type:"commit",sha:$sha}}')
        if [[ $CASE == duplicate_git_ref ]]; then
            printf '{"ref":{"x":"wrong"},%s\n' "${json#\{}"
        elif [[ $CASE == rich_response ]]; then
            printf '%s\n' "$json" | jq '.unknown={"arr":[{"same":1},{"same":2}],"empty":{},"nested":{"same":3}}'
        else printf '%s\n' "$json"; fi ;;
    "repos/GoCodeAlone/modular/git/commits/$SHA")
        signed=true; [[ $CASE != unsigned ]] || signed=false
        jq -n --arg sha "$SHA" --argjson signed "$signed" '{sha:$sha,verification:{verified:$signed}}' ;;
    "repos/GoCodeAlone/modular/releases/tags/$TAG")
        draft=false; [[ $CASE != draft ]] || draft=true
        json=$(jq -nc --arg tag "$TAG" --argjson draft "$draft" '{id:17,tag_name:$tag,draft:$draft,prerelease:false}')
        if [[ $CASE == duplicate_release_draft ]]; then printf '{"draft":[true],%s\n' "${json#\{}"; else printf '%s\n' "$json"; fi ;;
    "repos/GoCodeAlone/modular/contents/$MANIFEST?ref=$SHA")
        mod=$MODULE; [[ $CASE != wrong_manifest_module ]] || mod=example.invalid/wrong
        content=$(printf 'module %s\n\ngo 1.26\n' "$mod" | base64 | tr -d '\n')
        size=$(printf 'module %s\n\ngo 1.26\n' "$mod" | wc -c | tr -d ' ')
        blob=$(printf 'module %s\n\ngo 1.26\n' "$mod" | git hash-object --stdin)
        path=$MANIFEST; [[ $CASE != wrong_manifest_path ]] || path=other/go.mod
        case "$CASE" in
            wrapped_manifest) content=$(printf '%s' "$content" | fold -w60)$'\n' ;;
            wrapped_no_final_lf) content=$(printf '%s' "$content" | fold -w60) ;;
            wrong_wrap) content=$(printf '%s' "$content" | fold -w56)$'\n' ;;
            internal_blank) content=$(printf '%s' "$content" | fold -w60 | sed '1G')$'\n' ;;
            invalid_space) content="$content " ;;
            invalid_cr) content=$(printf '%s' "$content" | fold -w60)$'\r\n' ;;
            invalid_padding) content="$content=" ;;
            noncanonical_bits) content="${content%o=}p=" ;;
            wrong_manifest_blob) blob=$BAD_SHA ;;
            missing_manifest_blob) blob='' ;;
        esac
        jq -n --arg path "$path" --arg content "$content" --arg sha "$blob" --argjson size "$size" '{path:$path,type:"file",encoding:"base64",content:$content,size:$size,sha:$sha}' ;;
    *) exit 93;;
esac
MOCK
cat > "$fixture/bin/info" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
hash=$SHA; ref="refs/tags/$TAG"; version=$VERSION; subdir=$SUBDIR
case "$CASE" in wrong_origin) hash=$BAD_SHA;; wrong_proxy_ref) ref=refs/tags/wrong;; wrong_version) version=v9.9.9;; wrong_subdir) subdir=wrong;; esac
json=$(jq -n --arg hash "$hash" --arg ref "$ref" --arg version "$version" --arg subdir "$subdir" '{Version:$version,Origin:({VCS:"git",URL:"https://github.com/GoCodeAlone/modular",Hash:$hash,Ref:$ref} + (if $subdir=="" then {} else {Subdir:$subdir} end))}')
if [[ $CASE == rich_response ]]; then printf '%s\n' "$json" | jq '.Origin.unknown={"arr":[{"same":1},{"same":2}],"empty":[],"nested":{"same":3}}'; else printf '%s\n' "$json"; fi
MOCK
cat > "$fixture/bin/curl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == -q ]] || exit 94
args="$*"
[[ "$args" == *"--proto =https"* && "$args" == *"--connect-timeout 5"* && "$args" == *"--max-time 20"* && "$args" == *"--max-filesize 65536"* && "$args" == *"--max-redirs 0"* && "$args" != *--location* ]] || exit 94
out=''; url=''
while [[ $# -gt 0 ]]; do
    case "$1" in --output) out=$2; shift 2;; https://*) url=$1; shift;; *) shift;; esac
done
[[ "$url" == "https://proxy.golang.org/$PROXY_PATH/@v/$VERSION.info" && -n "$out" ]] || exit 94
printf 'curl\n' >> "$CALLS"
n=$(cat "$ATTEMPTS"); n=$((n+1)); echo "$n" > "$ATTEMPTS"
case "$CASE" in
    pending|cleanup_pending) printf 404; exit 0;;
    transient_404) if [[ $n == 1 ]]; then printf 404; exit 0; fi;;
    transient_429) if [[ $n == 1 ]]; then printf 429; exit 0; fi;;
    transient_503) if [[ $n == 1 ]]; then printf 503; exit 0; fi;;
    transient_timeout) if [[ $n == 1 ]]; then printf 000; exit 28; fi;;
    redirect) printf 302; exit 0;;
    forbidden) printf 403; exit 0;;
    tls_fail) printf 000; exit 60;;
    malformed) printf '{' > "$out"; printf 200; exit 0;;
    multiple) info > "$out"; info >> "$out"; printf 200; exit 0;;
    duplicate_version) value=$(info); printf '{"Version":"wrong",%s' "${value#\{}" > "$out"; printf 200; exit 0;;
    duplicate_version_object) value=$(info); printf '{"Version":{"x":"wrong"},%s' "${value#\{}" > "$out"; printf 200; exit 0;;
    duplicate_version_array) value=$(info); printf '{"Version":["wrong"],%s' "${value#\{}" > "$out"; printf 200; exit 0;;
    duplicate_origin) value=$(info); printf '{"Origin":{"Hash":"wrong"},%s' "${value#\{}" > "$out"; printf 200; exit 0;;
    duplicate_hash_object) value=$(info | jq -c .); printf '%s' "${value/\"Hash\":/\"Hash\":{\"x\":\"wrong\"},\"Hash\":}" > "$out"; printf 200; exit 0;;
esac
info > "$out"; printf 200
MOCK
cat > "$fixture/bin/go" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ $GOWORK == off && $GOENV == off && -z $GOFLAGS && $GO111MODULE == on && $GOTOOLCHAIN == local && $GOPROXY == https://proxy.golang.org && $GOSUMDB == sum.golang.org && -z $GOPRIVATE && -z $GONOPROXY && -z $GONOSUMDB && -z $GOINSECURE && $GOAUTH == off ]] || exit 95
[[ $1 == mod ]] || exit 95
case "$2" in
    edit)
        [[ $3 == -json && -f $4 ]] || exit 95
        printf 'go-edit\n' >> "$CALLS"
        module=$(awk '$1=="module"{print $2}' "$4")
        jq -n --arg module "$module" '{Module:{Path:$module}}' ;;
    download)
        [[ $3 == -modcacherw && $4 == -json && $5 == "$MODULE@$VERSION" ]] || exit 95
        [[ ! -e "$GOMODCACHE" ]] || exit 95
        printf 'go-download\n' >> "$CALLS"
        [[ $CASE != sumdb_failure ]] || exit 95
        mkdir -p "$GOMODCACHE"
        info > "$GOMODCACHE/module.info"
        if [[ $CASE == downloaded_duplicate_version_object ]]; then
            value=$(info); printf '{"Version":{"x":"wrong"},%s' "${value#\{}" > "$GOMODCACHE/module.info"
        fi
        if [[ $CASE == downloaded_duplicate_hash_array ]]; then
            value=$(info | jq -c .); printf '%s' "${value/\"Hash\":/\"Hash\":[\"wrong\"],\"Hash\":}" > "$GOMODCACHE/module.info"
        fi
        printf 'module %s\n\ngo 1.26\n' "$MODULE" > "$GOMODCACHE/module.mod"
        [[ $CASE != wrong_download_mod ]] || echo '// modified' >> "$GOMODCACHE/module.mod"
        if [[ $CASE == escaped_download_path ]]; then
            mv "$GOMODCACHE/module.mod" "$(dirname "$GOMODCACHE")/outside.mod"
            ln -s "$(dirname "$GOMODCACHE")/outside.mod" "$GOMODCACHE/module.mod"
        fi
        value=$VERSION; [[ $CASE != wrong_download_version ]] || value=v9.9.9
        sum=h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
        [[ $CASE != missing_sum ]] || sum=''
        json=$(jq -nc --arg module "$MODULE" --arg version "$value" --arg sum "$sum" --arg info "$GOMODCACHE/module.info" --arg gomod "$GOMODCACHE/module.mod" '{Path:$module,Version:$version,Sum:$sum,GoModSum:$sum,Info:$info,GoMod:$gomod}')
        if [[ $CASE == duplicate_download_version ]]; then printf '{"Version":{"x":"wrong"},%s\n' "${json#\{}"; else printf '%s\n' "$json"; fi ;;
    *) exit 95;;
esac
MOCK
cat > "$fixture/bin/sleep" <<'MOCK'
#!/usr/bin/env bash
printf 'sleep %s\n' "$1" >> "$CALLS"
MOCK
# Only intercept the verifier's owned workspace cleanup; the fixture's own
# trap uses a different argument list. Simulate cleanup command failure after
# physically removing the tiny fixture directory so tests do not leak files.
export REAL_RM
REAL_RM=$(command -v rm)
cat > "$fixture/bin/rm" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [[ $# == 3 && $1 == -rf && $2 == -- && ( $CASE == cleanup_verified || $CASE == cleanup_pending ) ]]; then
    "$REAL_RM" "$@"
    printf 'cleanup-failed\n' >> "$CALLS"
    exit 1
fi
exec "$REAL_RM" "$@"
MOCK
chmod +x "$fixture/bin/"*
export PATH="$fixture/bin:$PATH"
count=0
run_case() {
    export CASE=$1 TAG=$2
    expected=$3 expected_curl=$4 expected_download=$5 expected_sleep=$6
    export VERSION=${TAG##*/} SUBDIR='' MODULE=github.com/GoCodeAlone/modular MANIFEST=go.mod PROXY_PATH=github.com/%21go%21code%21alone/modular
    if [[ "$TAG" == modules/* || "$TAG" == cmd/modcli/* ]]; then
        SUBDIR=${TAG%/*}; MODULE="$MODULE/$SUBDIR"; MANIFEST="$SUBDIR/go.mod"; PROXY_PATH="$PROXY_PATH/$SUBDIR"
    fi
    major=${VERSION#v}; major=${major%%.*}
    if [[ "$major" != 0 && "$major" != 1 ]]; then MODULE="$MODULE/v$major"; PROXY_PATH="$PROXY_PATH/v$major"; fi
    : > "$CALLS"; echo 0 > "$ATTEMPTS"
    rc=0; bash "$root/scripts/verify-go-proxy-release.sh" "$TAG" "$SHA" > "$fixture/result" 2>&1 || rc=$?
    [[ $rc == "$expected" ]] || { cat "$fixture/result"; echo "unexpected exit $rc for $CASE" >&2; exit 1; }
    [[ $(grep -c '^curl$' "$CALLS" || true) == "$expected_curl" ]]
    [[ $(grep -c '^go-download$' "$CALLS" || true) == "$expected_download" ]]
    [[ $(grep -c '^sleep ' "$CALLS" || true) == "$expected_sleep" ]]
    if [[ $expected == 0 || $CASE == cleanup_verified ]]; then grep -q '^proxy_visibility=verified ' "$fixture/result"; elif grep -q '^proxy_visibility=verified ' "$fixture/result"; then exit 1; fi
    if [[ $expected == 75 ]]; then
        grep -q '^canonical_release=published ' "$fixture/result"; grep -q '^proxy_visibility=pending ' "$fixture/result"
        [[ $(grep '^sleep ' "$CALLS" | tr '\n' ' ') == 'sleep 15 sleep 30 sleep 60 sleep 120 sleep 240 ' ]]
    fi
    if [[ $CASE == cleanup_verified || $CASE == cleanup_pending ]]; then
        grep -q '^isolated verifier cleanup failed$' "$fixture/result"
        grep -q '^cleanup-failed$' "$CALLS"
    fi
    count=$((count+1)); printf 'PASS %s (%s)\n' "$CASE" "$TAG"
}
run_case success v1.15.1 0 1 1 0
run_case success modules/auth/v1.24.1 0 1 1 0
run_case success cmd/modcli/v1.1.0 0 1 1 0
run_case wrong_manifest_module cmd/modcli/v1.1.0 1 0 0 0
run_case wrong_subdir cmd/modcli/v1.1.0 1 1 0 0
run_case pending cmd/modcli/v1.1.0 75 6 0 5
run_case invalid cmd/modcli/v2.0.0 1 0 0 0
[[ ! -s "$CALLS" ]]
run_case invalid modcli/v1.1.0 1 0 0 0
[[ ! -s "$CALLS" ]]
run_case success modules/reverseproxy/v2.13.2 0 1 1 0
run_case cleanup_verified modules/reverseproxy/v2.13.2 1 1 1 0
run_case cleanup_pending modules/reverseproxy/v2.13.2 75 6 0 5
run_case wrapped_manifest modules/reverseproxy/v2.13.2 0 1 1 0
run_case wrapped_no_final_lf modules/reverseproxy/v2.13.2 0 1 1 0
for case in wrong_wrap internal_blank invalid_space invalid_cr invalid_padding noncanonical_bits wrong_manifest_blob missing_manifest_blob; do run_case "$case" modules/reverseproxy/v2.13.2 1 0 0 0; done
run_case rich_response modules/reverseproxy/v2.13.2 0 1 1 0
for case in transient_404 transient_429 transient_503 transient_timeout; do run_case "$case" modules/reverseproxy/v2.13.2 0 2 1 1; done
run_case pending modules/reverseproxy/v2.13.2 75 6 0 5
for case in wrong_ref duplicate_git_ref unsigned draft duplicate_release_draft wrong_manifest_module wrong_manifest_path; do run_case "$case" modules/reverseproxy/v2.13.2 1 0 0 0; done
for case in redirect forbidden tls_fail malformed multiple duplicate_version duplicate_version_object duplicate_version_array duplicate_origin duplicate_hash_object wrong_origin wrong_proxy_ref wrong_version wrong_subdir; do run_case "$case" modules/reverseproxy/v2.13.2 1 1 0 0; done
for case in sumdb_failure wrong_download_mod escaped_download_path wrong_download_version missing_sum downloaded_duplicate_version_object downloaded_duplicate_hash_array duplicate_download_version; do run_case "$case" modules/reverseproxy/v2.13.2 1 1 1 0; done
run_case invalid modules/reverseproxy/v2.13.2-rc 1 0 0 0
[[ ! -s "$CALLS" ]]
run_case invalid 'modules/reverseproxy/v2.13.2?redirect' 1 0 0 0
[[ ! -s "$CALLS" ]]
# Verify source-level integration stays read-only and avoids false-green announce.
for file in release module-release release-all cli-release; do grep -q 'scripts/verify-go-proxy-release.sh' "$root/.github/workflows/$file.yml"; done
if grep -q 'go list -m' "$root/.github/workflows/module-release.yml"; then exit 1; fi
if grep -q 'go list -m.*|| echo' "$root/.github/workflows/release-all.yml"; then exit 1; fi
verify="$root/.github/workflows/verify-go-proxy-release.yml"
grep -q 'contents: read' "$verify"; grep -q 'timeout-minutes: 20' "$verify"
grep -Fq 'if: github.ref == '\''refs/heads/main'\''' "$verify"
if grep -Eq 'contents: write|gh release|git push|create-release-tag.sh' "$verify"; then exit 1; fi
printf 'PASS %s offline published-release verifier cases\n' "$count"
