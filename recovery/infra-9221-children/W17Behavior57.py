import base64
import gzip
import hashlib
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(os.environ['W17_REPO'])
HERE = Path(__file__).resolve().parent
BASE = 'c79f2488ff48d575321f69686e5c37c912b968bc'
APP = '342856706d3d5af0a20b5b51b926c70f50884946'
TREE = '66ae6f9f948050f548fba9864533343792374aec'
KUBECONFIG = os.environ['W17_BUILD_KUBECONFIG']
MANAGER = os.environ['W17_BUILD_MANAGER']
RUNNER = os.environ['W17_BUILD_RUNNER']
OUT = '/work/w17-behavior57'


def seal(before, after, paths=()):
    patch = subprocess.check_output(['git', 'diff', '--binary', before, after, '--', *paths], cwd=ROOT)
    assert patch, 'no revision delta'
    blob = base64.b64encode(gzip.compress(patch, mtime=0)).decode()
    return blob, hashlib.sha256(patch).hexdigest()


blob, digest = seal(BASE, TREE)
legacy = 'packages/dispatch/web/src/api/issue-child-branch.ts'
old_blob, old_digest = seal(TREE, APP, [legacy])
script = f'''set -euo pipefail
out={OUT}
mkdir -p "$out/bin"
printf '%s\\n' {BASE} {APP} {TREE} {digest} {old_digest} > "$out/source.txt"
printf %s '{blob}' | base64 -d | gzip -d > "$out/candidate.patch"
printf '%s  %s\\n' '{digest}' "$out/candidate.patch" | sha256sum -c
printf %s '{old_blob}' | base64 -d | gzip -d > "$out/redundant-reads-control.patch"
printf '%s  %s\\n' '{old_digest}' "$out/redundant-reads-control.patch" | sha256sum -c
[[ $(git rev-parse HEAD) == {BASE} ]]
git read-tree HEAD
git apply --cached "$out/candidate.patch"
git diff --cached --no-renames --diff-filter=D --name-only -z HEAD | xargs -0 -r rm --
git diff --cached --no-renames --diff-filter=AMT --name-only -z HEAD | git checkout-index -f -u -z --stdin
[[ $(git write-tree) == {TREE} ]]
git diff --quiet
export LEGION_BASE_SHA={BASE} LEGION_BASE_KIND=pull-request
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
  local here="$out/$phase"
  mkdir "$here"
  bazel test --config=ci --keep_going --nocache_test_results --nozip_undeclared_test_outputs \\
    --test_timeout=60,300,900,3300 --test_output=errors --build_event_json_file="$here/bep.json" \\
    "$@" 2>&1 | tee "$here/command.log" || code=$?
  printf '%s\\n' "$code" > "$here/exit"
  for label in "$@"; do
    [[ $label == //*:* ]] || continue
    local path=${{label#//}}
    path=${{path%:*}}/${{path##*:}}
    [[ -d $logs/$path ]] || continue
    mkdir -p "$here/$path"
    cp -LR "$logs/$path/." "$here/$path/"
  done
  return "$code"
}}
api=//packages/envoy/internal/dispatch/api:api_test
unit=//packages/dispatch:bun_test_web_main_api
focus=//packages/dispatch:e2e_full_shard_1077
prior=//packages/dispatch:e2e_cross_build_previous_transport
select_cases='^Test(LiveRemovalNamesOnlyVisibleAncestorsOfTheFormerParent|ChildRemovalReplaysAndRereadsAfterAccessChanges)$'

# Dropping ancestor enrichment in the live SQL SELECT leaves the two browser/API wire
# cases runnable and simulates how a current frame can reach the reader without its chain.
python3 - <<'PY'
from pathlib import Path
f = Path('packages/envoy/internal/dispatch/api/events.go')
s = f.read_text()
start = s.index('var liveEventSelect =')
end = s.index('const eventSelect =', start)
f.write_text(s[:start] + 'var liveEventSelect = eventSelect\\n\\n' + s[end:])
PY
red=0
run red_api "--test_arg=-test.run=$select_cases" "$api" || red=$?
git restore --worktree packages/envoy/internal/dispatch/api/events.go
printf '%s\\n' "$red" > "$out/red-api-status"

git apply "$out/redundant-reads-control.patch"
red=0
run red_unit "$unit" || red=$?
git restore --worktree {legacy}
printf '%s\\n' "$red" > "$out/red-unit-status"

# A reparented child gaining focus on mount is the negative control for the hand-off.
python3 - <<'PY'
from pathlib import Path
f = Path('packages/dispatch/web/src/features/issue/ChildRows.tsx')
s = f.read_text()
needle = '              to={{buildIssuePath({{ key: child.key, kind: "issue" }})}}'
assert s.count(needle) == 1
new = '\\n              ref={{(element) => {{ if (child.title === "Moving branch") element?.focus(); }}}}'
f.write_text(s.replace(needle, needle + new))
PY
red=0
run red_focus "$focus" || red=$?
git restore --worktree packages/dispatch/web/src/features/issue/ChildRows.tsx
printf '%s\\n' "$red" > "$out/red-focus-status"
git diff --quiet
[[ $(git write-tree) == {TREE} ]]

status=0
case_filter='^Test(QueuedChildEventsAreRereadAfterAccessRevocation|EventPayloadsAreServedAsStoredForEveryEventKind|AnAccessChangeLosesNoPublicFrame|SocketReplayRefusesResetBetweenChecks|AnEventCommittedDuringTheCatchUpIsSentOnce|LiveRemovalNamesOnlyVisibleAncestorsOfTheFormerParent|ChildRemovalReplaysAndRereadsAfterAccessChanges)$'
run fixed_api "--test_arg=-test.run=$case_filter" "$api" || status=$?
run fixed_web "$unit" "$focus" "$prior" \\
  //packages/dispatch:typecheck_app //packages/dispatch:typecheck_test //packages/dispatch:typecheck_e2e \\
  //packages/dispatch:e2e_visual || status=$?
exit "$status"
'''

assert len(script.encode()) < 126_000, len(script.encode())
mode = sys.argv[1]
assert mode in ('preflight', 'submit')
script_file = HERE / 'W17Behavior57.worker.sh'
if mode == 'preflight':
    script_file.write_text(script)
else:
    assert script_file.read_text() == script
    manifest = HERE / 'W17Behavior57-preflight.job.json'
    checked = subprocess.check_output(['kubectl', '--context', MANAGER, '-n', os.environ['W17_BUILD_NAMESPACE'], 'create', '--dry-run=server', '-f', str(manifest), '-o', 'jsonpath={.spec.managedBy}'], env={**os.environ, 'KUBECONFIG': KUBECONFIG}, text=True, timeout=45)
    assert checked == 'kueue.x-k8s.io/multikueue', checked
    print(f'Admission manager: {checked}', flush=True)
log = HERE / f'W17Behavior57-{mode}.log'
assert not log.exists(), log
args = ['bash', RUNNER, '--ref', BASE, '--owner', os.environ['W17_BUILD_OWNER'], '--project', os.environ['W17_BUILD_PROJECT'], '--namespace', os.environ['W17_BUILD_NAMESPACE'], '--class', os.environ['W17_BUILD_CLASS'], '--cpus', '16', '--mem', '64Gi', '--work-disk', '130Gi', '--shm', '8Gi', '--deadline', '4200', '--expect-secs', '2400', '--artifacts', OUT, '--title', 'INFRA-9221 W17 controlled focus, queue and compatibility', '--out', str(log)]
if mode == 'preflight':
    args.append('--dry-run')
clean_env = {k: v for k, v in os.environ.items() if k not in {'UV_PROJECT_ENVIRONMENT', 'VIRTUAL_ENV', 'PYTHONPATH', 'DOCKER_CONFIG'}}
sys.exit(subprocess.run(args + ['--sh', script], cwd=ROOT, env=clean_env).returncode)
