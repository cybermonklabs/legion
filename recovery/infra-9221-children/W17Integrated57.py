import base64
import gzip
import hashlib
import os
from pathlib import Path
import shlex
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = Path(os.environ['W17_REPO'])
KUBECONFIG = os.environ['W17_BUILD_KUBECONFIG']
MANAGER = os.environ['W17_BUILD_MANAGER']
RUNNER = os.environ['W17_BUILD_RUNNER']

mode, suite, base, tree, *extra_cases = sys.argv[1:]
assert mode in ('preflight', 'submit')
assert suite in ('api', 'baseline_lint_retry', 'browser', 'dashboard', 'fault', 'parent_probe', 'quality', 'reread_fault')
assert all(len(ref) == 40 and set(ref) <= set('0123456789abcdef') for ref in (base, tree))
patch = subprocess.check_output(['git', 'diff', '--binary', base, tree], cwd=ROOT)
assert patch, 'candidate delta is empty'
digest = hashlib.sha256(patch).hexdigest()
blob = base64.b64encode(gzip.compress(patch, mtime=0)).decode()
out = f'/work/w17-integrated57-{suite}'
script = f'''set -euo pipefail
out={out}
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
    --test_timeout=60,300,900,3300 --local_test_jobs=4 --test_output=errors \\
    --build_event_json_file="$out/$phase/bep.json" "$@" 2>&1 | tee "$out/$phase/command.log" || code=$?
  printf '%s\\n' "$code" > "$out/$phase/exit"
  for label in "$@"; do
    [[ $label == //*:* ]] || continue
    local path=${{label#//}}
    path=${{path%:*}}/${{path##*:}}
    if [[ -d "$logs/$path" ]]; then
      mkdir -p "$out/$phase/$path"
      cp -LR "$logs/$path/." "$out/$phase/$path/"
    fi
  done
  return "$code"
}}
status=0
'''

if suite == 'api':
    cases = [
        'TestEventPayloadsAreServedAsStoredForEveryEventKind',
        'TestAnAccessChangeLosesNoPublicFrame',
        'TestSocketReplayRefusesResetBetweenChecks',
        'TestAnEventCommittedDuringTheCatchUpIsSentOnce',
        'TestLiveRemovalNamesOnlyVisibleAncestorsOfTheFormerParent',
        'TestChildRemovalReplaysAndRereadsAfterAccessChanges',
        'TestQueuedChildEventsAreRereadAfterAccessRevocation',
        'TestSocketChildEventsRespectTheChildsProject',
        'TestIssueTreeCarriesNodeDisplayTreesOnlyUnderTheHeader',
        'TestTheVisualShotReadsWriteOnlyTheirCaches',
        'TestGlobalChildEventsConcealPrivateParent',
    ] + extra_cases
    assert len(cases) == len(set(cases)) and all(name.isalnum() for name in cases)
    names = '^(' + '|'.join(cases) + ')$'
    script += f'''run named --test_arg=-test.run={shlex.quote(names)} //packages/envoy/internal/dispatch/api:api_test || status=$?
run train_shards //packages/envoy/internal/dispatch/api:api_test_shard_17 \\
  //packages/envoy/internal/dispatch/api:api_test_shard_32 \\
  //packages/envoy/internal/dispatch/api:api_test_shard_34 \\
  //packages/envoy/internal/dispatch/api:api_test_shard_40 || status=$?
'''
if suite == 'browser':
    assert not extra_cases
    script += '''python3 - "$out/stub-scope.txt" <<'PY'
import ast
from pathlib import Path
import sys
package = Path("packages/dispatch")
config = ast.parse((package / "browser-groups.bzl").read_text())
names = {"BROWSER_STUB_GROUPS", "BROWSER_SPLIT_SPECS"}
values = {}
for node in config.body:
    if isinstance(node, ast.Assign) and isinstance(node.targets[0], ast.Name):
        name = node.targets[0].id
        if name in names:
            values[name] = ast.literal_eval(node.value)
assert values.keys() == names
numbers = list(range(3001, 3001 + len(values["BROWSER_STUB_GROUPS"])))
for spec, split in values["BROWSER_SPLIT_SPECS"].items():
    if spec.endswith(".stub.e2e.ts") and (package / spec).is_file():
        numbers.extend(split["shards"])
assert len(numbers) == len(set(numbers))
Path(sys.argv[1]).write_text("".join(f"//packages/dispatch:e2e_full_shard_{n}\\n" for n in sorted(numbers)))
PY
mapfile -t stub < "$out/stub-scope.txt"
for required in 3001 3002 3003 3004; do
  grep -Fxq "//packages/dispatch:e2e_full_shard_$required" "$out/stub-scope.txt"
done
run stubs "${stub[@]}" //packages/dispatch:stub_recordings_test || status=$?
run browser //packages/dispatch:e2e_full_shard_1077 //packages/dispatch:e2e_full_shard_1018 \\
  //packages/dispatch:e2e_visual //packages/dispatch:e2e_cross_build_previous_transport || status=$?
'''
if suite == 'dashboard':
    assert not extra_cases
    spec = subprocess.check_output(['git', 'show', f'{tree}:packages/dispatch/BUILD.bazel'], cwd=ROOT, text=True)
    [declaration] = [line for line in spec.splitlines() if line.startswith('_MULTIPROCESS_DASHBOARD_SHARDS = ')]
    count = int(declaration.split(' = ')[1])
    assert count > 0
    targets = [f'//packages/dispatch:e2e_multiprocess_dashboard_{i}' for i in range(1, count + 1)]
    script += 'printf \'%s\\n\' ' + ' '.join(targets) + ' > "$out/dashboard-scope.txt"\n'
    script += '''mapfile -t dashboard < "$out/dashboard-scope.txt"
run dashboard "${dashboard[@]}" || status=$?
python3 - "$out" <<'PY'
from pathlib import Path
import sys
from xml.etree import ElementTree as X
out = Path(sys.argv[1])
rows = []
for target in (out / "dashboard-scope.txt").read_text().splitlines():
    label = target.split(":")[1]
    result = out / "dashboard/packages/dispatch" / label / "test.xml"
    cases = list(X.parse(result).iter("testcase"))
    assert cases, label
    rows.extend((label, row) for row in cases if "Dispatch B removals refresh" in row.attrib["name"])
assert len(rows) == 2, [(label, row.attrib) for label, row in rows]
assert {page for _, row in rows for page in ("current", "new") if f"on the {page} page" in row.attrib["name"]} == {"current", "new"}
for label, row in rows:
    assert not any(child.tag in {"failure", "error", "skipped"} for child in row), (label, row.attrib)
    print(label, row.attrib["name"])
PY
'''
if suite == 'fault':
    [previous] = extra_cases
    assert len(previous) == 40 and set(previous) <= set('0123456789abcdef')
    sources = [
        'packages/envoy/internal/dispatch/api/events.go',
        'packages/envoy/internal/dispatch/api/event_visibility.go',
    ]
    fault = subprocess.check_output(['git', 'diff', '--binary', tree, previous, '--', *sources], cwd=ROOT)
    assert fault.count(b'diff --git ') == len(sources)
    encoded = base64.b64encode(gzip.compress(fault, mtime=0)).decode()
    script += f'''printf %s '{encoded}' | base64 -d | gzip -d > "$out/empty-removal-control.patch"
git apply "$out/empty-removal-control.patch"
api_red=0
run api_control '--test_arg=-test.run=^TestSignedChildRemovalMarksAnEmptyVisibleAncestorList$' //packages/envoy/internal/dispatch/api:api_test || api_red=$?
browser_red=0
run browser_control //packages/dispatch:e2e_full_shard_1077 || browser_red=$?
git restore --worktree {' '.join(sources)}
git diff --quiet
[[ $(git write-tree) == {tree} ]]
git write-tree > "$out/control-restored-tree.txt"
[[ $api_red == 3 && $browser_red == 3 ]]
python3 - "$out" <<'PY'
from pathlib import Path
import re
import sys
from xml.etree import ElementTree as X
out = Path(sys.argv[1])
api = out / "api_control/packages/envoy/internal/dispatch/api/api_test/test.xml"
web = out / "browser_control/packages/dispatch/e2e_full_shard_1077/test.xml"
signed = [row for row in X.parse(api).iter("testcase") if "/" in row.attrib["name"]]
assert len(signed) == 2
assert {{r.attrib["name"].rsplit("/", 1)[1] for r in signed}} == {{"root", "all_ancestors_hidden"}}
for row in signed:
    failure = row.find("failure")
    assert failure is not None, row.attrib
    assert "explicit empty ancestor list" in X.tostring(failure, encoding="unicode"), row.attrib
browser = [row for row in X.parse(web).iter("testcase") if "makes no reads for unrelated removals" in row.attrib["name"]]
assert len(browser) == 4
for row in browser:
    failure = row.find("failure")
    assert failure is not None, row.attrib
    text = X.tostring(failure, encoding="unicode")
    assert (
        "both removals leave the open tree" in text
        or "unrelated removals make no branch or issue-detail requests" in text
    ), row.attrib
    parents = set(re.findall(r'"parent": "(CORE-[0-9]+)"', text))
    requested = set(re.findall(r'/api/v[12]/issues/(CORE-[0-9]+)', text))
    assert len(parents) == 2 and parents <= requested, (row.attrib, parents, requested)
    print(row.attrib["name"], "former parents read:", ", ".join(sorted(parents)))
print("Signed live and browser controls detected both missing empty ancestry signals.")
PY
'''
if suite == 'parent_probe':
    assert not extra_cases
    script += f'''source=packages/dispatch/web/src/api/event-refresh.ts
python3 - "$source" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
before = 'else if (!created && (moved("parent") || moved("components") || moved("repo")))'
after = 'else if (!created && (moved("components") || moved("repo")))'
assert source.count(before) == 1
path.write_text(source.replace(before, after))
PY
git diff --binary -- "$source" > "$out/parent-read-probe.patch"
run parent_probe //packages/dispatch:e2e_full_shard_1077 || status=$?
git restore --worktree "$source"
git diff --quiet
git write-tree > "$out/probe-restored-tree.txt"
[[ $(cat "$out/probe-restored-tree.txt") == {tree} ]]
'''
if suite == 'reread_fault':
    assert not extra_cases
    script += f'''source=packages/envoy/internal/dispatch/api/live_events.go
python3 - "$source" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
live = 'rows, err := d.server.readEventRows(withHeldViewer(d.ctx, *model.ServerViewer), model.Actor{{}}, liveEventSelect+'
assert source.count(live) == 1
path.write_text(source.replace(live, live.replace('liveEventSelect', 'eventSelect')))
PY
git diff --binary -- "$source" > "$out/reread-control.patch"
red=0
run reread_control '--test_arg=-test.run=^TestSocketChildEventsRespectTheChildsProject$' //packages/envoy/internal/dispatch/api:api_test || red=$?
git restore --worktree "$source"
git diff --quiet
git write-tree > "$out/control-restored-tree.txt"
[[ $(cat "$out/control-restored-tree.txt") == {tree} && $red == 3 ]]
python3 - "$out/reread_control/packages/envoy/internal/dispatch/api/api_test/test.xml" <<'PY'
import sys
from xml.etree import ElementTree as X
name = "TestSocketChildEventsRespectTheChildsProject"
rows = list(X.parse(sys.argv[1]).iter("testcase"))
cases = {{row.attrib["name"]: row for row in rows}}
assert len(rows) == 4 and set(cases) == {{name, name + "/live", name + "/replay", name + "/reread"}}
for transport in ("live", "replay"):
    assert not any(e.tag in {{"failure", "error", "skipped"}} for e in cases[name + "/" + transport])
failure = cases[name + "/reread"].find("failure")
assert failure is not None
assert "reread changed the visible child.removed marker" in X.tostring(failure, encoding="unicode")
print("Only the queued reread lost its live projection. Both signed delivery modes remained green.")
PY
'''
if suite == 'baseline_lint_retry':
    assert not extra_cases
    script += '''baseline=$(mktemp -d "${TMPDIR:?}/w17-lint-main.XXXXXXXX")
git worktree add --detach "$baseline" "$LEGION_BASE_SHA"
(
  cd "$baseline"
  [[ $(git rev-parse HEAD) == "$LEGION_BASE_SHA" ]]
  git diff --quiet HEAD
  git rev-parse HEAD > "$out/main-source.txt"
  /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
  git diff --quiet HEAD
  lint=0
  bun run --cwd packages/dispatch lint 2>&1 | tee "$out/main-lint.log" || lint=$?
  printf '%s\\n' "$lint" > "$out/main-lint.exit"
  exit "$lint"
) || status=$?
git diff --quiet
'''
if suite == 'quality':
    assert not extra_cases
    script += '''run quality //packages/dispatch:bun_test_web_main_api //packages/dispatch:typecheck_app \\
  //packages/dispatch:typecheck_e2e //packages/dispatch:typecheck_test \\
  //packages/dispatch:check_slow_rows_test || status=$?
scoped=0
(cd packages/dispatch && bunx --no-install biome check --max-diagnostics=none \\
    e2e/children-rows.e2e.ts e2e/cross-build.multiprocess.e2e.ts) 2>&1 | tee "$out/scoped-lint.log" || scoped=$?
printf '%s\\n' "$scoped" > "$out/scoped-lint.exit"
lint=0
bun run --cwd packages/dispatch lint 2>&1 | tee "$out/lint.log" || lint=$?
printf '%s\\n' "$lint" > "$out/lint.exit"
gazelle=0
bazel run //:gazelle 2>&1 | tee "$out/gazelle.log" || gazelle=$?
printf '%s\\n' "$gazelle" > "$out/gazelle.exit"
git diff --binary > "$out/gazelle.patch"
if (( lint != 0 )) && [[ ! -s "$out/gazelle.patch" ]]; then
  git restore --source=HEAD --worktree -- .
  git diff --quiet HEAD
  baseline=0
  bun run --cwd packages/dispatch lint 2>&1 | tee "$out/main-lint.log" || baseline=$?
  printf '%s\\n' "$baseline" > "$out/main-lint.exit"
  git restore --worktree -- .
  git diff --quiet
fi
((lint == 0 && scoped == 0 && gazelle == 0)) && test ! -s "$out/gazelle.patch" || status=1
'''
script += 'exit "$status"\n'

assert len(script.encode()) < 126_000, len(script.encode())
name = f'W17Integrated57-{suite}-{tree[:8]}'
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
    '--class', os.environ['W17_BUILD_CLASS'], '--one-shot', '--cpus', '16', '--mem', '64Gi', '--work-disk', '180Gi',
    '--shm', '16Gi', '--deadline', '4200', '--expect-secs', '2400', '--artifacts', out,
    '--title', f'INFRA-9221 W17 integrated {suite} verification', '--out', str(log),
]
if mode == 'preflight':
    args.append('--dry-run')
clean_env = {k: v for k, v in os.environ.items() if k not in {'UV_PROJECT_ENVIRONMENT', 'VIRTUAL_ENV', 'PYTHONPATH', 'DOCKER_CONFIG'}}
sys.exit(subprocess.run(args + ['--sh', script], cwd=ROOT, env=clean_env).returncode)
