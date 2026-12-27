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
import os, pathlib, shutil, subprocess, sys, textwrap
root, tmp = map(pathlib.Path, sys.argv[1:])
workflow = (root / '.github/workflows/release-all.yml').read_text()
block = textwrap.dedent(workflow.split('      - name: Detect core changes\n', 1)[1].split('        run: |\n', 1)[1].split('      - name: Detect module changes', 1)[0])
repo = tmp / 'pin-test'; repo.mkdir(); (repo / 'modules/auth').mkdir(parents=True)
helper = root/'scripts/detect-root-release-changes.sh'
if helper.exists():
    (repo/'scripts').mkdir(); shutil.copyfile(helper, repo/'scripts'/helper.name)
def git(*args): subprocess.run(['git', *args], cwd=repo, check=True, capture_output=True)
git('init', '-q'); git('config', 'user.email', 'test@example.invalid'); git('config', 'user.name', 'test'); (repo/'go.mod').write_text('module example.invalid/core\n'); pin = repo/'modules/auth/go.mod'; pin.write_text('module example.invalid/auth\nrequire github.com/GoCodeAlone/modular v1.2.2\n'); git('add', '.'); git('commit', '-qm', 'tagged core'); git('tag', 'v1.2.3')
for version, expected in [('v1.2.2', 'false'), ('v1.2.3', 'true')]:
    pin.write_text('module example.invalid/auth\nrequire github.com/GoCodeAlone/modular ' + version + '\n'); out = tmp/'core-output'; out.write_text(''); proc = subprocess.run(['bash','-c',block], cwd=repo, env={**os.environ,'GITHUB_OUTPUT':str(out)}, capture_output=True, text=True); assert proc.returncode == 0, proc.stderr; assert 'core_changed=false' in out.read_text().splitlines(); assert 'core_pins_current='+expected in out.read_text().splitlines(); assert 'latest_core_tag=v1.2.3' in out.read_text().splitlines()
# Exercise the actual core-detection block for independent Go module boundaries.
# Each case commits to an isolated Git history; no synthetic release is created.
cases = [
    ('CLI-only', {'cmd/modcli/go.mod':'module example.invalid/cli\n', 'cmd/modcli/main.go':'package main\n'}, {'cmd/modcli/main.go':'package main\n// changed\n'}, False),
    ('nested module manifest', {'tools/sdk/go.mod':'module example.invalid/sdk\n', 'tools/sdk/sdk.go':'package sdk\n'}, {'tools/sdk/go.mod':'module example.invalid/sdk\ngo 1.26\n'}, False),
    ('nested module source', {'tools/sdk/go.mod':'module example.invalid/sdk\n', 'tools/sdk/sdk.go':'package sdk\n'}, {'tools/sdk/sdk.go':'package sdk\n// changed\n'}, False),
    ('modules source', {'modules/cache/go.mod':'module example.invalid/cache\n', 'modules/cache/cache.go':'package cache\n'}, {'modules/cache/cache.go':'package cache\n// changed\n'}, False),
    ('root manifest', {}, {'go.mod':'module example.invalid/core\ngo 1.26\n'}, True),
    ('root package', {'internal/service/service.go':'package service\n'}, {'internal/service/service.go':'package service\n// changed\n'}, True),
    ('mixed root and CLI', {'cmd/modcli/go.mod':'module example.invalid/cli\n', 'cmd/modcli/main.go':'package main\n', 'core.go':'package core\n'}, {'cmd/modcli/main.go':'package main\n// changed\n', 'core.go':'package core\n// changed\n'}, True),
    ('test docs and lock only', {'core_test.go':'package core\n', 'README.md':'old\n', 'go.sum':'old\n'}, {'core_test.go':'package core\n// changed\n', 'README.md':'new\n', 'go.sum':'new\n'}, False),
    ('new wholly nested module', {}, {'tools/new/go.mod':'module example.invalid/new\n', 'tools/new/new.go':'package newmodule\n'}, False),
    ('removed wholly nested module', {'tools/old/go.mod':'module example.invalid/old\n', 'tools/old/old.go':'package old\n'}, {'tools/old/go.mod':None, 'tools/old/old.go':None}, False),
    ('new boundary removes root package', {'tools/sdk/sdk.go':'package sdk\n'}, {'tools/sdk/go.mod':'module example.invalid/sdk\n'}, True),
    ('removed boundary restores root package', {'tools/sdk/go.mod':'module example.invalid/sdk\n', 'tools/sdk/sdk.go':'package sdk\n'}, {'tools/sdk/go.mod':None}, True),
]
failures = []
for index, (name, initial, changed, expected) in enumerate(cases):
    case = tmp / ('boundary-' + str(index)); case.mkdir()
    def case_git(*args): subprocess.run(['git', *args], cwd=case, check=True, capture_output=True)
    def put(files):
        for path, value in files.items():
            dst = case / path
            if value is None: dst.unlink()
            else: dst.parent.mkdir(parents=True, exist_ok=True); dst.write_text(value)
    case_git('init', '-q'); case_git('config', 'user.email', 'test@example.invalid'); case_git('config', 'user.name', 'test')
    put({'go.mod':'module example.invalid/core\n', 'core.go':'package core\n', **initial})
    helper = root/'scripts/detect-root-release-changes.sh'
    if helper.exists():
        (case/'scripts').mkdir(); shutil.copyfile(helper, case/'scripts'/helper.name)
    case_git('add', '.'); case_git('commit', '-qm', 'initial'); case_git('tag', 'v1.2.3')
    put(changed); case_git('add', '-A'); case_git('commit', '-qm', 'change')
    out = tmp/'boundary-output'; out.write_text('')
    proc = subprocess.run(['bash','-c',block], cwd=case, env={**os.environ,'GITHUB_OUTPUT':str(out)}, capture_output=True, text=True)
    result = 'core_changed=' + ('true' if expected else 'false')
    if proc.returncode or result not in out.read_text().splitlines(): failures.append((name, result, out.read_text(), proc.stderr))
    else: print('PASS root boundary: ' + name)
assert not failures, failures
# Direct helper fail-closed controls: no tag means first meaningful release;
# unknown revision or nonregular module boundary may not produce a Boolean.
if helper.exists():
    proc = subprocess.run(['bash', str(helper), '', 'HEAD'], cwd=case, capture_output=True, text=True)
    assert proc.returncode == 0 and proc.stdout.strip() == 'true', proc.stderr
    proc = subprocess.run(['bash', str(helper), 'does-not-exist', 'HEAD'], cwd=case, capture_output=True, text=True)
    assert proc.returncode != 0 and not proc.stdout, proc.stdout
    (case/'tools/bad').mkdir(); (case/'tools/bad/go.mod').symlink_to('../../go.mod')
    case_git('add', '-A'); case_git('commit', '-qm', 'nonregular boundary')
    proc = subprocess.run(['bash', str(helper), 'v1.2.3', 'HEAD'], cwd=case, capture_output=True, text=True)
    assert proc.returncode != 0 and not proc.stdout, proc.stdout
    print('PASS first-release and fail-closed boundary controls')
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
assert bump.count('CORE: ${{ steps.ver.outputs.core_version }}') == 2
print('PASS 12 exact version-shell inputs, including metacharacters/newlines')
# Actual source guard must retain intentionally supported historical docs.
assert 'Update documentation version references' not in bump
assert "find . -name '*.md'" not in bump
doc_guard = textwrap.dedent(bump.split('      - name: Preserve reviewed documentation version claims\n',1)[1].split('        run: |\n',1)[1].split('      - name: Propose dependency update PR',1)[0])
for mode, expected in [('clean', True), ('module-only', True), ('tracked-doc', False), ('staged-doc', False), ('untracked-doc', False), ('deleted-doc', False)]:
    case = tmp / ('doc-guard-' + mode); case.mkdir()
    def git_doc(*args): subprocess.run(['git', *args], cwd=case, check=True, capture_output=True)
    git_doc('init','-q'); git_doc('config','user.email','test@example.invalid'); git_doc('config','user.name','test')
    git_doc('config','commit.gpgsign','false')
    doc = case/'cmd/modcli/README.md'; doc.parent.mkdir(parents=True)
    historical = 'New standalone modules use github.com/GoCodeAlone/modular v1.15.1.\n'
    doc.write_text(historical)
    mod = case/'go.mod'; mod.write_text('module example.invalid/test\n')
    git_doc('add','.'); git_doc('commit','-qm','initial')
    if mode == 'module-only': mod.write_text('module example.invalid/test\n// changed\n')
    elif mode in ('tracked-doc','staged-doc'):
        doc.write_text(historical.replace('v1.15.1','v1.16.0'))
        if mode == 'staged-doc': git_doc('add',str(doc.relative_to(case)))
    elif mode == 'untracked-doc': (case/'new.md').write_text('unexpected')
    elif mode == 'deleted-doc': doc.unlink()
    pre = {x.relative_to(case):x.read_bytes() for x in case.rglob('*.md')}
    proc = subprocess.run(['bash','-c',doc_guard], cwd=case, capture_output=True, text=True)
    assert (proc.returncode == 0) == expected, (mode, proc.stderr)
    assert {x.relative_to(case):x.read_bytes() for x in case.rglob('*.md')} == pre
    print('PASS docs preservation: '+mode)
PYTEST
printf 'PASS: no-op, proposed, existing review, orphan refusal; reviewed prerequisite gates and main preservation\n'
