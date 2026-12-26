#!/usr/bin/env bash
# Offline artifact custody regression. The Go build metadata parser is mocked;
# the actual helper checks real fixture paths, bytes and canonical receipts.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
export GITHUB_SHA=0123456789abcdef0123456789abcdef01234567
mkdir "$fixture/bin"
cat > "$fixture/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 4 && "$1 $2 $3" == 'version -m -json' ]]
case "$(basename "$(dirname "$4")")" in
    modcli-linux-amd64) os=linux; arch=amd64 ;;
    modcli-windows-amd64.exe) os=windows; arch=amd64 ;;
    modcli-darwin-arm64) os=darwin; arch=arm64 ;;
    *) exit 99 ;;
esac
sha=$GITHUB_SHA; modified=false; module=github.com/GoCodeAlone/modular/cmd/modcli
case "${CASE:-}" in wrong_arch) arch=wrong;; wrong_os) os=wrong;; wrong_source) sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa;; dirty) modified=true;; wrong_module) module=wrong;; esac
jq -nc --arg os "$os" --arg arch "$arch" --arg sha "$sha" --arg modified "$modified" --arg module "$module" '{Path:$module,Main:{Path:$module},Settings:[{Key:"GOOS",Value:$os},{Key:"GOARCH",Value:$arch},{Key:"vcs",Value:"git"},{Key:"vcs.revision",Value:$sha},{Key:"vcs.modified",Value:$modified}]}'
GO
chmod +x "$fixture/bin/go"
export PATH="$fixture/bin:$PATH"
helper="$root/scripts/cli-release-artifact.sh"
assets="$fixture/assets"
make_base() {
    rm -rf "$assets"
    mkdir -p "$assets"/{modcli-linux-amd64,modcli-windows-amd64.exe,modcli-darwin-arm64}
    printf 'linux fixture bytes\n' > "$assets/modcli-linux-amd64/modcli"
    printf 'windows fixture bytes\n' > "$assets/modcli-windows-amd64.exe/modcli.exe"
    printf 'darwin fixture bytes\n' > "$assets/modcli-darwin-arm64/modcli"
}
record_all() {
    bash "$helper" record "$assets/modcli-linux-amd64" linux amd64 "$GITHUB_SHA"
    bash "$helper" record "$assets/modcli-windows-amd64.exe" windows amd64 "$GITHUB_SHA"
    bash "$helper" record "$assets/modcli-darwin-arm64" darwin arm64 "$GITHUB_SHA"
}
verify() { bash "$helper" verify-set "$assets" "$GITHUB_SHA"; }
expect_fail() { if "$@"; then echo "unexpected qualification: $*" >&2; exit 1; fi; }
# V1's actual test -f and total regular-file count accepted a substituted
# expected symlink plus an unrelated fourth path.
make_base
mv "$assets/modcli-linux-amd64/modcli" "$fixture/outside"
ln -s "$fixture/outside" "$assets/modcli-linux-amd64/modcli"
printf unwanted > "$assets/modcli-linux-amd64/unrelated"
if [[ -f "$assets/modcli-linux-amd64/modcli" && -f "$assets/modcli-windows-amd64.exe/modcli.exe" && -f "$assets/modcli-darwin-arm64/modcli" && $(find "$assets" -type f | wc -l) -eq 3 ]]; then
    echo 'V1 accepted symlink substitution plus unrelated regular file'
else
    exit 1
fi
expect_fail bash "$helper" record "$assets/modcli-linux-amd64" linux amd64 "$GITHUB_SHA"
make_base
record_all
verify
count=1
for case in changed_bytes receipt_wrong receipt_extra receipt_symlink binary_symlink blank extra_file extra_dir root_extra root_symlink wrong_arch wrong_os wrong_source dirty wrong_module duplicate_receipt; do
    make_base; record_all
    export CASE="$case"
    dir="$assets/modcli-linux-amd64"
    case "$case" in
        changed_bytes) printf altered > "$dir/modcli" ;;
        receipt_wrong) printf '{}' > "$dir/receipt.json" ;;
        receipt_extra) printf '\n' >> "$dir/receipt.json" ;;
        receipt_symlink) mv "$dir/receipt.json" "$fixture/receipt-outside"; ln -s "$fixture/receipt-outside" "$dir/receipt.json" ;;
        binary_symlink) mv "$dir/modcli" "$fixture/outside"; ln -s "$fixture/outside" "$dir/modcli" ;;
        blank) : > "$dir/modcli" ;;
        extra_file) printf extra > "$dir/.extra" ;;
        extra_dir) mkdir "$dir/extra" ;;
        root_extra) mkdir "$assets/.extra" ;;
        root_symlink) mv "$assets" "$fixture/assets-real"; ln -s "$fixture/assets-real" "$assets" ;;
        duplicate_receipt) value=$(cat "$dir/receipt.json"); printf '{"size":0,%s\n' "${value#\{}" > "$dir/receipt.json" ;;
    esac
    expect_fail verify
    if [[ "$case" == root_symlink ]]; then rm "$assets"; mv "$fixture/assets-real" "$assets"; fi
    unset CASE
    count=$((count+1))
done
printf 'PASS %s offline CLI artifact custody cases\n' "$count"
