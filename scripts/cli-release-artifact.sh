#!/usr/bin/env bash
# Bind each native build's exact bytes and Go build info to its release artifact.
# No publishing, tag creation, or execution of downloaded binaries here.
set -euo pipefail
shopt -s dotglob nullglob
fail() { printf '%s\n' "$1" >&2; exit 1; }
module=github.com/GoCodeAlone/modular/cmd/modcli

check_artifact() {
    local mode=$1 dir=$2 os=$3 arch=$4 sha=$5 filename asset binary receipt size digest info expected
    [[ "$sha" =~ ^[0-9a-f]{40}$ ]] || fail 'invalid artifact source identity'
    case "$os/$arch" in
        linux/amd64) asset=modcli-linux-amd64; filename=modcli ;;
        windows/amd64) asset=modcli-windows-amd64.exe; filename=modcli.exe ;;
        darwin/arm64) asset=modcli-darwin-arm64; filename=modcli ;;
        *) fail 'unexpected CLI platform' ;;
    esac
    [[ "${dir##*/}" == "$asset" && -d "$dir" && ! -L "$dir" ]] || fail 'unexpected artifact directory'
    binary="$dir/$filename"; receipt="$dir/receipt.json"
    local entries=("$dir"/*)
    [[ -f "$binary" && ! -L "$binary" && -s "$binary" ]] || fail 'missing/unsafe CLI binary'
    if [[ "$mode" == record ]]; then
        [[ ${#entries[@]} == 1 && ! -e "$receipt" && ! -L "$receipt" ]] || fail 'unexpected native build entries'
    else
        [[ ${#entries[@]} == 2 && -f "$receipt" && ! -L "$receipt" && -s "$receipt" && ! "$binary" -ef "$receipt" ]] || fail 'unexpected downloaded artifact entries'
        [[ "$(wc -c < "$receipt")" -le 1024 ]] || fail 'oversized artifact receipt'
    fi
    size=$(wc -c < "$binary" | tr -d ' ')
    [[ "$size" =~ ^[0-9]+$ && "$size" -gt 0 && "$size" -le 536870912 ]] || fail 'invalid CLI binary size'
    if command -v sha256sum >/dev/null 2>&1; then
        digest=$(sha256sum "$binary" | cut -d' ' -f1)
    else
        digest=$(shasum -a 256 "$binary" | cut -d' ' -f1)
    fi
    [[ "$digest" =~ ^[0-9a-f]{64}$ ]] || fail 'invalid CLI digest'
    info=$(go version -m -json "$binary") || fail 'missing Go build information'
    jq -se --arg module "$module" --arg os "$os" --arg arch "$arch" --arg sha "$sha" '
        def setting($key; $value): [.Settings[]|select(.Key==$key)|.Value]==[$value];
        length==1 and (.[0] | .Path==$module and .Main.Path==$module
           and setting("GOOS";$os) and setting("GOARCH";$arch) and setting("vcs";"git")
           and setting("vcs.revision";$sha) and setting("vcs.modified";"false"))
    ' <<<"$info" >/dev/null || fail 'CLI binary build identity mismatch'
    expected=$(jq -nc --arg file "$filename" --arg os "$os" --arg arch "$arch" --arg sha "$sha" --arg digest "$digest" --argjson size "$size" '{file:$file,goos:$os,goarch:$arch,source:$sha,sha256:$digest,size:$size}')
    if [[ "$mode" == record ]]; then
        (umask 077; set -o noclobber; printf '%s\n' "$expected" > "$receipt")
    else
        cmp -s <(printf '%s\n' "$expected") "$receipt" || fail 'downloaded binary/receipt mismatch'
    fi
    printf 'cli_artifact=%s platform=%s/%s source=%s sha256=%s size=%s\n' "$mode" "$os" "$arch" "$sha" "$digest" "$size"
}

case "${1:-}" in
    record) [[ $# == 5 ]]; check_artifact "$@" ;;
    verify-set)
        [[ $# == 3 && -d "$2" && ! -L "$2" ]] || fail 'invalid downloaded artifact root'
        entries=("$2"/*)
        [[ ${#entries[@]} == 3 ]] || fail 'unexpected downloaded artifact inventory'
        check_artifact verify "$2/modcli-linux-amd64" linux amd64 "$3"
        check_artifact verify "$2/modcli-windows-amd64.exe" windows amd64 "$3"
        check_artifact verify "$2/modcli-darwin-arm64" darwin arm64 "$3"
        ;;
    *) fail 'invalid artifact operation' ;;
esac
