#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
cat > "$tmp/bin/gh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_RECEIPT"
case "$1 $2" in
  'pr list') printf '%s' "${MOCK_EXISTING:-}" ;;
  'pr create') printf '%s\n' 'https://example.invalid/pull/1' ;;
  *) exit 99 ;;
esac
MOCK
chmod +x "$tmp/bin/gh"
export PATH="$tmp/bin:$PATH" GH_RECEIPT="$tmp/gh.log" GITHUB_OUTPUT="$tmp/output"
git init -q --bare "$tmp/remote.git"
git init -q -b main "$tmp/source"
cd "$tmp/source"
git config user.email test@example.invalid
git config user.name test
printf 'base\n' > source.txt
git add source.txt; git commit -qm base; git remote add origin "$tmp/remote.git"; git push -q origin main
base=$(git rev-parse HEAD)
: > "$GITHUB_OUTPUT"
bash "$root/scripts/propose-reviewed-release-pr.sh" auto/bump-modules-v1.2.3 'test bump' 'test body'
grep -Fx 'review_required=false' "$GITHUB_OUTPUT"
! git ls-remote --exit-code --heads origin refs/heads/auto/bump-modules-v1.2.3 >/dev/null
printf 'new\n' >> source.txt; : > "$GITHUB_OUTPUT"
bash "$root/scripts/propose-reviewed-release-pr.sh" auto/bump-modules-v1.2.3 'test bump' 'test body'
grep -Fx 'review_required=true' "$GITHUB_OUTPUT"
grep -Fx 'created=true' "$GITHUB_OUTPUT"
branch=$(git rev-parse HEAD)
[[ $(git ls-remote origin refs/heads/main | cut -f1) == "$base" ]]
[[ $(git ls-remote origin refs/heads/auto/bump-modules-v1.2.3 | cut -f1) == "$branch" ]]
git checkout -q main
printf 'different\n' >> source.txt; : > "$GITHUB_OUTPUT"
MOCK_EXISTING=https://example.invalid/pull/1 bash "$root/scripts/propose-reviewed-release-pr.sh" auto/bump-modules-v1.2.3 'test bump' 'test body'
grep -Fx 'review_required=true' "$GITHUB_OUTPUT"
grep -Fx 'created=false' "$GITHUB_OUTPUT"
[[ $(git ls-remote origin refs/heads/auto/bump-modules-v1.2.3 | cut -f1) == "$branch" ]]
# A branch without a matching open PR is not overwritten or merged.
if bash "$root/scripts/propose-reviewed-release-pr.sh" auto/bump-modules-v1.2.3 'orphan' 'test body'; then exit 1; fi
[[ $(git ls-remote origin refs/heads/auto/bump-modules-v1.2.3 | cut -f1) == "$branch" ]]
[[ $(git ls-remote origin refs/heads/main | cut -f1) == "$base" ]]
[[ $(grep -c '^pr create ' "$GH_RECEIPT") == 1 ]]
! grep -Eq '^pr (merge|review) ' "$GH_RECEIPT"
# Check the actual orchestrator's fail-closed prerequisite edges.
cd "$root"
grep -Fq "needs.core-cleanup.outputs.review_required == 'false'" .github/workflows/release-all.yml
grep -Fq "needs.post-release-bump.outputs.review_required == 'false'" .github/workflows/release-all.yml
grep -Fq "needs.detect.outputs.core_pins_current == 'true'" .github/workflows/release-all.yml
! grep -Eq 'gh pr (merge|review)|git push.*--force' .github/workflows/{auto-bump-modules,release-all}.yml
# Execute the actual orchestrator core-detection shell block against an
# isolated Git tag and stale/current module pin, not a simulated condition.
python3 - "$root" "$tmp" <<'PYTEST'
import os, pathlib, subprocess, sys, textwrap
root, tmp = map(pathlib.Path, sys.argv[1:])
workflow = (root / '.github/workflows/release-all.yml').read_text()
block = textwrap.dedent(workflow.split('      - name: Detect core changes\n', 1)[1].split('        run: |\n', 1)[1].split('      - name: Detect module changes', 1)[0])
repo = tmp / 'pin-test'; repo.mkdir(); (repo / 'modules/auth').mkdir(parents=True)
def git(*args): subprocess.run(['git', *args], cwd=repo, check=True, capture_output=True)
git('init', '-q'); git('config', 'user.email', 'test@example.invalid'); git('config', 'user.name', 'test'); (repo/'go.mod').write_text('module example.invalid/core\n'); pin = repo/'modules/auth/go.mod'; pin.write_text('module example.invalid/auth\nrequire github.com/GoCodeAlone/modular v1.2.2\n'); git('add', '.'); git('commit', '-qm', 'tagged core'); git('tag', 'v1.2.3')
for version, expected in [('v1.2.2', 'false'), ('v1.2.3', 'true')]:
    pin.write_text('module example.invalid/auth\nrequire github.com/GoCodeAlone/modular ' + version + '\n'); out = tmp/'core-output'; out.write_text(''); proc = subprocess.run(['bash','-c',block], cwd=repo, env={**os.environ,'GITHUB_OUTPUT':str(out)}, capture_output=True, text=True); assert proc.returncode == 0, proc.stderr; assert 'core_changed=false' in out.read_text().splitlines(); assert 'core_pins_current='+expected in out.read_text().splitlines(); assert 'latest_core_tag=v1.2.3' in out.read_text().splitlines()
# Assert the actual YAML resume route can only propose, not release.
resume = workflow.split('  resume-core-bump:\n', 1)[1].split('  # Case 1:', 1)[0]
assert "needs.detect.outputs.core_changed == 'false'" in resume
assert "needs.detect.outputs.core_pins_current == 'false'" in resume
assert "needs.detect.outputs.latest_core_tag != ''" in resume
assert "needs.ensure-core.result == 'success'" in resume
assert 'uses: ./.github/workflows/auto-bump-modules.yml' in resume
assert 'coreVersion: ${{ needs.detect.outputs.latest_core_tag }}' in resume
assert 'module-release.yml' not in resume
print('PASS actual no-core-change detector and reviewed resume route')

# Run the exact environment-bound input validation shell. No unsafe input can
# become a shell command, environment-file newline, or version/path expression.
bump = (root / '.github/workflows/auto-bump-modules.yml').read_text()
ver = textwrap.dedent(bump.split('      - name: Determine version\n', 1)[1].split('        run: |\n', 1)[1].split('      - name: Update module go.mod files', 1)[0])
marker = tmp / 'unexpected-execution'
for value, expected in [('v1.2.3', 'v1.2.3'), ('1.2.3', 'v1.2.3'), ('v0.0.0', 'v0.0.0'), ('v2.10.1', 'v2.10.1'), ('', None), ('v01.2.3', None), ('v1.2.3-rc.1', None), ('v1.2.3+meta', None), ('v1.2.3\nforged=true', None), ('v1.2.3; touch '+str(marker), None), ("v1.2.3'; touch "+str(marker)+"; #", None), ('$(touch '+str(marker)+')', None)]:
    out = tmp/'version-output'; out.write_text('')
    proc = subprocess.run(['bash','-c',ver], env={**os.environ,'CORE_INPUT':value,'GITHUB_OUTPUT':str(out)}, capture_output=True, text=True)
    assert (proc.returncode == 0) == (expected is not None), (value, proc.stderr)
    assert out.read_text() == ('core_version='+expected+'\n' if expected else ''), value
    assert not marker.exists(), value
assert "CORE_INPUT: ${{ inputs.coreVersion || github.event.inputs.coreVersion }}" in bump
assert 'CORE=${{' not in bump
assert bump.count('CORE: ${{ steps.ver.outputs.core_version }}') == 3
print('PASS 12 exact version-shell inputs, including metacharacters/newlines')
PYTEST
printf 'PASS: no-op, proposed, existing review, orphan refusal; reviewed prerequisite gates and main preservation\n'
