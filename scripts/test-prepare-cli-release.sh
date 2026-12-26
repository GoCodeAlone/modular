#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
cd "$fixture"
git init -q
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit --allow-empty -qm baseline
git tag cmd/modcli/v1.0.4
git tag cli-v99.0.0
git tag modcli/v99.0.0
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit --allow-empty -qm successor
remote="$fixture/origin.git"
git init -q --bare "$remote"
git remote add origin "$remote"
git push -q origin HEAD:refs/heads/main
git push -q origin --tags
export GITHUB_REF=refs/heads/main GITHUB_REPOSITORY=GoCodeAlone/modular
export GITHUB_SHA
GITHUB_SHA=$(git rev-parse HEAD)
export GITHUB_OUTPUT="$fixture/output"
expected_census=$(printf '%s\trefs/tags/cmd/modcli/v1.0.4\n' "$(git rev-parse refs/tags/cmd/modcli/v1.0.4)" | git hash-object --stdin)
count=0
run_case() {
    local version=$1 expected=$2 rc=0
    : > "$GITHUB_OUTPUT"
    bash "$root/scripts/prepare-cli-release.sh" "$version" || rc=$?
    if [[ "$expected" == success ]]; then
        [[ "$rc" == 0 ]]
        [[ $(cat "$GITHUB_OUTPUT") == "$(printf 'version=%s\ntag=cmd/modcli/%s\nprevious_tag=cmd/modcli/v1.0.4\ntag_census=%s' "$version" "$version" "$expected_census")" ]]
    else
        [[ "$rc" != 0 && ! -s "$GITHUB_OUTPUT" ]]
    fi
    [[ $(git tag --list | wc -l | tr -d ' ') == 3 ]]
    count=$((count+1))
}
# A deleted remote predecessor while the local tag remains must not pass.
git --git-dir="$remote" update-ref -d refs/tags/cmd/modcli/v1.0.4
run_case v1.1.0 fail
git push -q origin refs/tags/cmd/modcli/v1.0.4
# Divergent ref object, remote-only stable ref, local-only stable ref.
git --git-dir="$remote" update-ref refs/tags/cmd/modcli/v1.0.4 "$GITHUB_SHA"
run_case v1.1.0 fail
git --git-dir="$remote" update-ref refs/tags/cmd/modcli/v1.0.4 "$(git rev-parse refs/tags/cmd/modcli/v1.0.4)"
git --git-dir="$remote" update-ref refs/tags/cmd/modcli/v1.0.5 "$GITHUB_SHA"
run_case v1.1.0 fail
git --git-dir="$remote" update-ref -d refs/tags/cmd/modcli/v1.0.5
git tag cmd/modcli/v1.0.5
: > "$GITHUB_OUTPUT"
if bash "$root/scripts/prepare-cli-release.sh" v1.1.0; then exit 1; fi
[[ ! -s "$GITHUB_OUTPUT" ]]
git tag -d cmd/modcli/v1.0.5 >/dev/null
# Use a mocked ls-remote only for impossible malformed/duplicate server rows.
export REAL_GIT
REAL_GIT=$(command -v git)
mkdir "$fixture/mock-bin"
cat > "$fixture/mock-bin/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == ls-remote && -n "${REMOTE_CASE:-}" ]]; then
    raw=$("$REAL_GIT" "$@")
    case "$REMOTE_CASE" in
        duplicate) printf '%s\n%s\n' "$raw" "$raw" ;;
        malformed) printf '%s\ninvalid-row\n' "$raw" ;;
        failed) exit 1 ;;
    esac
else
    exec "$REAL_GIT" "$@"
fi
GIT
chmod +x "$fixture/mock-bin/git"
for case in duplicate malformed failed; do
    REMOTE_CASE="$case" PATH="$fixture/mock-bin:$PATH" run_case v1.1.0 fail
done
run_case v1.1.0 success
run_case v1.0.4 fail
run_case v1.0.3 fail
run_case v1.01.0 fail
run_case v2.0.0 fail
run_case v1.1.0-rc fail
run_case 1.1.0 fail
run_case 'v1.1.0; echo unsafe' fail
GITHUB_REF=refs/heads/untrusted run_case v1.1.0 fail
GITHUB_SHA=0000000000000000000000000000000000000000 run_case v1.1.0 fail
GITHUB_REPOSITORY=other/repo run_case v1.1.0 fail
workflow="$root/.github/workflows/cli-release.yml"
grep -Fxq '    needs: [prepare, test, build]' "$workflow"
grep -Fxq '      contents: write' "$workflow"
grep -Fxq '  contents: read' "$workflow"
grep -Fxq "    if: github.ref == 'refs/heads/main'" "$workflow"
grep -Fq 'TestGenerateModuleCompiles' "$workflow"
grep -Fq 'go test ./... -json -race -count=1' "$workflow"
grep -Fq 'go mod edit -json cmd/modcli/go.mod' "$workflow"
grep -Fq 'verification.verified==true' "$workflow"
grep -Fq 'git fetch --tags --no-recurse-submodules origin' "$workflow"
# shellcheck disable=SC2016
grep -Fq 'cmp -s "$plan"' "$workflow"
# shellcheck disable=SC2016
grep -Fq 'scripts/cli-release-artifact.sh record "$native" "$EXPECTED_GOOS" "$EXPECTED_GOARCH" "$GITHUB_SHA" "$RELEASE_VERSION"' "$workflow"
# shellcheck disable=SC2016
grep -Fq 'scripts/cli-release-artifact.sh verify-set "$artifacts" "$GITHUB_SHA" "$RELEASE_VERSION"' "$workflow"
if grep -Eq '^  push:|git (tag|push)|cli-v\*|releaseType|GITHUB_REF#refs/tags' "$workflow"; then exit 1; fi
package_line=$(grep -n 'Check and package artifacts before creating tag' "$workflow" | cut -d: -f1)
# Literal shell source assertions; do not expand RELEASE_TAG in this test.
# shellcheck disable=SC2016
tag_line=$(grep -n 'bash scripts/create-release-tag.sh "\$RELEASE_TAG"$' "$workflow" | cut -d: -f1)
# shellcheck disable=SC2016
release_line=$(grep -n 'gh release create "\$RELEASE_TAG" --verify-tag' "$workflow" | cut -d: -f1)
asset_line=$(grep -n 'Verify canonical published asset custody' "$workflow" | cut -d: -f1)
proxy_line=$(grep -n 'bash scripts/verify-go-proxy-release.sh' "$workflow" | cut -d: -f1)
[[ "$package_line" -lt "$tag_line" && "$tag_line" -lt "$release_line" && "$release_line" -lt "$asset_line" && "$asset_line" -lt "$proxy_line" ]]
# Execute the actual workflow jq gates on synthetic receipts, without any
# download, publish or dependency build. Missing/skip/fail/duplicate runs and
# absent marker must never qualify for release.
test_filter=$(awk -F"'" '/jq -se.*TestGenerateModuleCompiles/{print $2}' "$workflow")
asset_filter=$(awk -F"'" '/gh api.*releases\/tags.*jq -e/{print $2}' "$workflow")
[[ -n "$test_filter" && -n "$asset_filter" ]]
package=github.com/GoCodeAlone/modular/cmd/modcli/cmd
receipt=$(jq -nc --arg package "$package" '[{Package:$package,Test:"TestGenerateModuleCompiles",Action:"run"},{Package:$package,Test:"TestGenerateModuleCompiles",Action:"output",Output:"standalone generated module passed tidy, test and build with published"},{Package:$package,Test:"TestGenerateModuleCompiles",Action:"pass"}]')
jq -e "$test_filter" <<<"$receipt" >/dev/null
for mutation in 'del(.[2])' '.[2].Action="skip"' '.[2].Action="fail"' '.[1].Output="unqualified"' '. += [.[0]]' '. += [.[2]]'; do
    if jq "$mutation" <<<"$receipt" | jq -e "$test_filter" >/dev/null; then exit 1; fi
done
expected='[{"name":"checksums.txt","digest":"sha256:checksum","size":10},{"name":"modcli-darwin-arm64.tar.gz","digest":"sha256:darwin","size":20},{"name":"modcli-linux-amd64.tar.gz","digest":"sha256:linux","size":30},{"name":"modcli-windows-amd64.exe.zip","digest":"sha256:windows","size":40}]'
tag=cmd/modcli/v1.1.0
receipt=$(jq -nc --arg tag "$tag" --argjson assets "$expected" '{tag_name:$tag,draft:false,prerelease:false,assets:$assets}')
jq -e --arg tag "$tag" --argjson expected "$expected" "$asset_filter" <<<"$receipt" >/dev/null
for mutation in '.draft=true' '.prerelease=true' '.tag_name="wrong"' 'del(.assets[0])' '.assets += [.assets[0]]' '.assets[0].digest="wrong"' '.assets[0].size=0'; do
    if jq "$mutation" <<<"$receipt" | jq -e --arg tag "$tag" --argjson expected "$expected" "$asset_filter" >/dev/null; then exit 1; fi
done
printf 'PASS 15 exact workflow receipt fixture cases\n'
# Initial and fresh preparation both succeed for v1.2.0, but a new
# predecessor must change the receipt and refuse the final cmp. Aliases do
# not affect preparation.
GITHUB_OUTPUT="$fixture/first-plan" bash "$root/scripts/prepare-cli-release.sh" v1.2.0
git tag cmd/modcli/v1.1.0
git push -q origin refs/tags/cmd/modcli/v1.1.0
GITHUB_OUTPUT="$fixture/final-plan" bash "$root/scripts/prepare-cli-release.sh" v1.2.0
if cmp -s "$fixture/first-plan" "$fixture/final-plan"; then exit 1; fi
grep -Fxq 'previous_tag=cmd/modcli/v1.1.0' "$fixture/final-plan"
# Tag census also rejects deletion of a non-predecessor stable ref even
# when the highest predecessor is unchanged. Simulate a refreshed checkout.
git --git-dir="$remote" update-ref -d refs/tags/cmd/modcli/v1.0.4
git tag -d cmd/modcli/v1.0.4 >/dev/null
GITHUB_OUTPUT="$fixture/deleted-plan" bash "$root/scripts/prepare-cli-release.sh" v1.2.0
grep -Fxq 'previous_tag=cmd/modcli/v1.1.0' "$fixture/deleted-plan"
if cmp -s "$fixture/final-plan" "$fixture/deleted-plan"; then exit 1; fi
printf 'PASS changed non-predecessor census refusal\n'
printf 'PASS changed predecessor receipt refusal\n'
printf 'PASS %s offline CLI preparation cases\n' "$count"
