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
OUT = '/work/w17-visibility57'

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

api=//packages/envoy/internal/dispatch/api:api_test
api_logs=packages/envoy/internal/dispatch/api/api_test
logs=$(bazel info --config=ci bazel-testlogs)
run() {{
  local phase=$1 filter=$2 code=0
  mkdir "$out/$phase"
  bazel test --config=ci --nocache_test_results --test_output=all \\
    --test_timeout=60,300,900,3300 --build_event_json_file="$out/$phase/bep.json" \\
    "--test_arg=-test.run=$filter" "$api" 2>&1 | tee "$out/$phase/command.log" || code=$?
  printf '%s\\n' "$code" > "$out/$phase/exit"
  if [[ -d "$logs/$api_logs" ]]; then cp -LR "$logs/$api_logs/." "$out/$phase/"; fi
  return "$code"
}}
checked='^Test(LiveRemovalNamesOnlyVisibleAncestorsOfTheFormerParent|ChildRemovalReplaysAndRereadsAfterAccessChanges)$'
source=packages/envoy/internal/dispatch/api/event_visibility.go
python3 - "$source" <<'PY'
from pathlib import Path
import sys
f = Path(sys.argv[1])
s = f.read_text()
before = 'project, valid := contracts.IssueProject(key)\\n\\t\\t\\t\\treturn !valid || !slices.Contains(viewer.Sees, project)'
after = '_, valid := contracts.IssueProject(key)\\n\\t\\t\\t\\treturn !valid'
assert s.count(before) == 1
f.write_text(s.replace(before, after))
PY
git diff -- "$source" > "$out/visibility-control.patch"
red=0
run red "$checked" || red=$?
git restore --worktree "$source"
git diff --quiet
[[ $(git write-tree) == {tree} ]]
validation=0
python3 - "$out/red/test.log" "$red" <<'PY' || validation=$?
from pathlib import Path
import re
import sys
assert sys.argv[2] == '3', sys.argv[2]
s = Path(sys.argv[1]).read_text()
assert len(re.findall(r'private_project_rig_test.go:70: removal = .*Ancestors:\\[PRIV-1 BRK-1\\]', s)) == 2
assert 'private_project_rig_test.go:65: removal =' not in s
assert 'before revocation, got' not in s
for phase in ('replay', 'reread'):
    assert f'--- FAIL: TestChildRemovalReplaysAndRereadsAfterAccessChanges/{{phase}} ' in s
assert len(re.findall(r'removal must name .*only the current visible ancestor .*"ancestors":\\["PRIV-1",', s)) == 2
print('Both API versions caught a private ancestor, and signed replay and queued reread each caught it after revocation.')
PY
printf '%s\\n' "$validation" > "$out/control-validation-exit"
fixed='^Test(QueuedChildEventsAreRereadAfterAccessRevocation|EventPayloadsAreServedAsStoredForEveryEventKind|AnAccessChangeLosesNoPublicFrame|SocketReplayRefusesResetBetweenChecks|AnEventCommittedDuringTheCatchUpIsSentOnce|LiveRemovalNamesOnlyVisibleAncestorsOfTheFormerParent|ChildRemovalReplaysAndRereadsAfterAccessChanges)$'
run fixed "$fixed"
exit "$validation"
'''
assert len(script.encode()) < 126_000, len(script.encode())
name = f'W17Visibility57-{tree[:8]}'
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
    '--title', 'INFRA-9221 W17 controlled former-parent visibility', '--out', str(log),
]
if mode == 'preflight':
    args.append('--dry-run')
clean_env = {k: v for k, v in os.environ.items() if k not in {'UV_PROJECT_ENVIRONMENT', 'VIRTUAL_ENV', 'PYTHONPATH', 'DOCKER_CONFIG'}}
sys.exit(subprocess.run(args + ['--sh', script], cwd=ROOT, env=clean_env).returncode)
