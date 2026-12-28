import base64
import gzip
import hashlib
import os
from pathlib import Path
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = Path(os.environ['W17_REPO'])
KUBECONFIG = os.environ['W17_BUILD_KUBECONFIG']
MANAGER = os.environ['W17_BUILD_MANAGER']
RUNNER = os.environ['W17_BUILD_RUNNER']
OUT = '/work/w17-transport57'

mode, base, tree = sys.argv[1:]
assert mode in ('preflight', 'submit')
assert all(len(ref) == 40 and set(ref) <= set('0123456789abcdef') for ref in (base, tree))
patch = subprocess.check_output(['git', 'diff', '--binary', base, tree], cwd=ROOT)
assert patch, 'candidate delta is empty'
digest = hashlib.sha256(patch).hexdigest()
blob = base64.b64encode(gzip.compress(patch, mtime=0)).decode()
script = f'''set -euo pipefail
out={OUT}
mkdir -p "$out/bin"
printf '%s\\n' '{base}' '{tree}' '{digest}' > "$out/source.txt"
printf %s '{blob}' | base64 -d | gzip -d > "$out/candidate.patch"
printf '%s  %s\\n' '{digest}' "$out/candidate.patch" | sha256sum -c
[[ $(git rev-parse HEAD) == {base} ]]
git read-tree HEAD
git apply --cached "$out/candidate.patch"
git diff --cached --no-renames --diff-filter=D --name-only -z HEAD | xargs -0 -r rm --
git diff --cached --no-renames --diff-filter=AMT --name-only -z HEAD | git checkout-index -f -u -z --stdin
[[ $(git write-tree) == {tree} ]]
git diff --quiet
export LEGION_BASE_SHA={base} LEGION_BASE_KIND=pull-request
export CI_TOOLS_MANIFEST="$GITHUB_WORKSPACE/.github/ci-tools.yaml"
source "$GITHUB_WORKSPACE/.github/scripts/ci-tools.sh"
ci_tools_fetch bazel "$out/bin/bazel"
chmod 755 "$out/bin/bazel"
export PATH="$out/bin:$PATH"
bash .github/actions/setup-bazel/home-rc.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

logs=$(bazel info --config=ci bazel-testlogs)
run() {{
  local phase=$1 code=0
  shift
  mkdir "$out/$phase"
  bazel test --config=ci --keep_going --nocache_test_results --nozip_undeclared_test_outputs \\
    --test_output=errors --test_timeout=60,300,900,3300 --build_event_json_file="$out/$phase/bep.json" \\
    "$@" 2>&1 | tee "$out/$phase/command.log" || code=$?
  printf '%s\\n' "$code" > "$out/$phase/exit"
  for label in "$@"; do
    local target=${{label##*:}}
    local path="packages/dispatch/$target"
    if [[ -d "$logs/$path" ]]; then
      mkdir -p "$out/$phase/$target"
      cp -LR "$logs/$path/." "$out/$phase/$target/"
    fi
  done
  return "$code"
}}
launcher=packages/dispatch/e2e/multiprocess-run.sh
spec=packages/dispatch/e2e/cross-build.multiprocess.e2e.ts
python3 - "$launcher" "$spec" <<'PY'
from pathlib import Path
import sys
launcher, spec = map(Path, sys.argv[1:])
text = launcher.read_text()
old = '      --project=chromium --output "$output" "$2"\\n'
new = '      --project=chromium --output "$output" --grep "Dispatch B removals refresh" e2e/cross-build.multiprocess.e2e.ts\\n'
assert text.count(old) == 1
launcher.write_text(text.replace(old, new))
text = spec.read_text()
old = '    if (previousRelease !== undefined) {{\\n      expect(binaryB, "the prior release supplies a distinct server binary").toBeDefined();\\n    }}'
new = '    expect(binaryB, "the prior release supplies a distinct server binary").toBeDefined();'
assert text.count(old) == 1
spec.write_text(text.replace(old, new))
PY
git diff -- "$launcher" "$spec" > "$out/current-server-control.patch"
current=//packages/dispatch:e2e_multiprocess_dashboard_1
red=0
run red_current "$current" || red=$?
git restore --worktree "$spec"
fixed=0
run fixed_current "$current" || fixed=$?
git restore --worktree "$launcher"
git diff --quiet
[[ $(git write-tree) == {tree} ]]
prior=0
run prior //packages/dispatch:e2e_cross_build_previous_transport //packages/dispatch:typecheck_e2e || prior=$?
python3 - "$out" "$red" "$fixed" "$prior" <<'PY'
from pathlib import Path
import sys
from xml.etree import ElementTree as X
root = Path(sys.argv[1])
assert sys.argv[2:] == ['3', '0', '0'], sys.argv[2:]
def cases(phase, target):
    return list(X.parse(root / phase / target / 'test.xml').getroot().iter('testcase'))
for phase in ('red_current', 'fixed_current'):
    current = cases(phase, 'e2e_multiprocess_dashboard_1')
    assert len(current) == 2
    assert all('Dispatch B removals refresh' in row.attrib['name'] for row in current)
    for row in current:
        failures = [item for item in row if item.tag in {{'failure', 'error', 'skipped'}}]
        if phase == 'red_current':
            assert len(failures) == 1 and 'the prior release supplies a distinct server binary' in X.tostring(failures[0], encoding='unicode')
        else:
            assert not failures
previous = cases('prior', 'e2e_cross_build_previous_transport')
assert len(previous) == 4
assert sum('Dispatch B removals refresh' in row.attrib['name'] for row in previous) == 2
assert sum('works against the server' in row.attrib['name'] for row in previous) == 2
assert all(not any(item.tag in {{'failure', 'error', 'skipped'}} for item in row) for row in previous)
print('Two Dashboard cases passed with the current server and failed at the old binary requirement in the control. The earlier server passed both removal cases and both retained transport cases.')
PY
'''
assert len(script.encode()) < 126_000, len(script.encode())
name = f'W17Transport57Retry-{tree[:8]}'
worker = HERE / f'{name}.worker.sh'
log = HERE / f'{name}-{mode}.log'
assert not log.exists(), log
if mode == 'preflight':
    assert not worker.exists(), worker
    worker.write_text(script)
else:
    assert worker.read_text() == script
    manifest = HERE / f'{name}-preflight.job.json'
    checked = subprocess.check_output(
        ['kubectl', '--context', MANAGER, '-n', os.environ['W17_BUILD_NAMESPACE'], 'create', '--dry-run=server', '-f', str(manifest), '-o', 'jsonpath={.spec.managedBy}'],
        env={**os.environ, 'KUBECONFIG': KUBECONFIG}, text=True, timeout=45,
    )
    assert checked == 'kueue.x-k8s.io/multikueue', checked
    print(f'Admission manager: {checked}', flush=True)
args = [
    'bash', RUNNER, '--ref', base, '--owner', os.environ['W17_BUILD_OWNER'], '--project', os.environ['W17_BUILD_PROJECT'], '--namespace', os.environ['W17_BUILD_NAMESPACE'],
    '--class', os.environ['W17_BUILD_CLASS'], '--one-shot', '--cpus', '16', '--mem', '64Gi', '--work-disk', '130Gi',
    '--shm', '8Gi', '--deadline', '3300', '--expect-secs', '1800', '--artifacts', OUT,
    '--title', 'INFRA-9221 W17 earlier and current Dispatch transport', '--out', str(log),
]
if mode == 'preflight':
    args.append('--dry-run')
clean_env = {k: v for k, v in os.environ.items() if k not in {'UV_PROJECT_ENVIRONMENT', 'VIRTUAL_ENV', 'PYTHONPATH', 'DOCKER_CONFIG'}}
sys.exit(subprocess.run(args + ['--sh', script], cwd=ROOT, env=clean_env).returncode)
