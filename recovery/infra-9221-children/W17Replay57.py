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
TREE = '5eb65b7d2a7569ac79a482d5caf46e3c24ea3dba'
KUBECONFIG = os.environ['W17_BUILD_KUBECONFIG']
MANAGER = os.environ['W17_BUILD_MANAGER']
RUNNER = os.environ['W17_BUILD_RUNNER']
OUT = '/work/w17-replay57-record'
RUN = 'W17Replay57RealClosure'

patch = subprocess.check_output(['git', 'diff', '--binary', BASE, TREE], cwd=ROOT)
assert patch, 'no revision delta'
patch_blob = base64.b64encode(gzip.compress(patch, mtime=0)).decode()
source = f'{BASE}\n{TREE}\n{hashlib.sha256(patch).hexdigest()}\n'
script = f'''set -euo pipefail
out={OUT}
mkdir -p "$out/bin"
cat > "$out/source.txt" <<'SOURCE'
{source}SOURCE
printf %s '{patch_blob}' | base64 -d | gzip -d > "$out/candidate.patch"
printf '%s  %s\\n' '{hashlib.sha256(patch).hexdigest()}' "$out/candidate.patch" | sha256sum -c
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

shard=//packages/dispatch:e2e_full_shard_3004
run_shard() {{
  local phase=$1 code=0
  mkdir "$out/$phase"
  bazel test --config=ci --nocache_test_results --test_output=errors \\
    --build_event_json_file="$out/$phase/bep.json" "$shard" 2>&1 | tee "$out/$phase/command.log" || code=$?
  printf '%s\\n' "$code" > "$out/$phase/exit"
  local logs
  logs=$(bazel info --config=ci bazel-testlogs)
  if [[ -d "$logs/packages/dispatch/e2e_full_shard_3004" ]]; then
    cp -LR "$logs/packages/dispatch/e2e_full_shard_3004/." "$out/$phase/"
  fi
  return "$code"
}}
printf '%s\\n' 'red control: 20261228T180838Z-c79f2488ff48-e421 generation 1798481601383114; 53 passed and the one header row failed on two exact tree requests' > "$out/red-receipt.txt"

# Use the real shard toolchain and harness to record this same stub scenario.
# The capture uses only disposable instrumentation in the build worker.
python3 - <<'PY'
from pathlib import Path
f = Path('packages/dispatch/BUILD.bazel')
s = f.read_text()
groups = '_BROWSER_GROUPS_RUN = [group for group in _BROWSER_GROUPS if group["specs"]]'
assert s.count(groups) == 1
s = s.replace(groups, """_BROWSER_GROUPS_RUN = [
    (group | {{"mode": "real", "specs": ["e2e/issue-header-layout.stub.e2e.ts"], "workers": 1}})
    if group["number"] == 3004 else group
    for group in _BROWSER_GROUPS
    if group["specs"]
]""")
start = s.index('        name = "e2e_full_shard_%d"')
end = s.index('    for group in _BROWSER_GROUPS_RUN', start)
part = s[start:end]
needle = '        env_inherit = [\\n'
assert part.count(needle) == 1
part = part.replace(needle, needle + '            "DISPATCH_E2E_STUB_RECORD",\\n            "DISPATCH_E2E_STUB_RECORDINGS",\\n')
f.write_text(s[:start] + part + s[end:])
f = Path('packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh')
s = f.read_text()
needle = 'projects=${{stack_projects[*]}}'
assert s.count(needle) == 1
s = s.replace(needle, needle + '\\nif [[ ${{DISPATCH_E2E_STUB_RECORD:-}} == 1 ]]; then projects="--project=stub"; fi')
f.write_text(s)
PY
bazel build --config=ci //packages/dispatch:e2e_stub_3004_closure
closure="$(bazel info --config=ci bazel-bin)/packages/dispatch/e2e_stub_3004_closure/packages/dispatch/e2e"
[[ -f "$closure/fake-envoy.ts" && -f "$closure/issue-header-layout.stub.e2e.ts" ]]
printf '%s\\n' 'real closure includes fake Envoy and the exact header scenario' > "$out/closure-check.txt"
mkdir -p "$out/fresh"
record=0
DISPATCH_E2E_STUB_RECORD=1 DISPATCH_E2E_STUB_RECORDINGS="$out/fresh" run_shard record || record=$?
git restore --worktree packages/dispatch/BUILD.bazel packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh
((record == 0))
python3 - "$out" <<'PY'
import json
from pathlib import Path
import subprocess
import sys
from urllib.parse import parse_qs, urlsplit
out = Path(sys.argv[1])
folder = Path('stub/issue-header-layout')
name = 'every-issue-tab-lies-inside-the-tab-list-and-the-viewport-and-opens-its-panel-at-360-and-1280-px.har'
source = out / 'fresh' / folder / name
rows = json.loads(source.read_text())['log']['entries']
match = []
for row in rows:
    url = urlsplit(row['request']['url'])
    if row['request']['method'] == 'GET' and url.path == '/api/v2/issues/CORE-1/tree' and parse_qs(url.query) == {{'branch': ['CORE-1'], 'kind': ['issue']}}:
        match.append(row)
assert rows and match and all(row['response']['status'] == 200 for row in match), (len(rows), len(match))
(out / 'recording-count.txt').write_text(f'entries={{len(rows)}} branch_200={{len(match)}}\\n')
old = Path('packages/dispatch/e2e/__recordings__') / folder / name
# Preserve every existing response and add only the recorded endpoint.
data = json.loads(old.read_text())
existing = data['log']['entries']
assert all('/api/v2/issues/CORE-1/tree' not in row['request']['url'] for row in existing)
existing.append(match[0])
(out / 'tree-entry.json').write_text(json.dumps(match[0], ensure_ascii=False, indent=2) + '\\n')
old.write_text(json.dumps(data, ensure_ascii=False, indent=2) + '\\n')
patch = subprocess.check_output(['git', 'diff', '--binary', '--', str(old)])
assert patch
(out / 'recorded-route.patch').write_bytes(patch)
subprocess.run(['git', 'add', '--', str(old)], check=True)
(out / 'recorded-tree.txt').write_bytes(subprocess.check_output(['git', 'write-tree']))
PY
run_shard green
bazel test --config=ci --nocache_test_results --test_output=errors \\
  --build_event_json_file="$out/additional-bep.json" \\
  //packages/dispatch:e2e_full_shard_3002 //packages/dispatch:e2e_full_shard_3003 \\
  //packages/dispatch:stub_recordings_test //packages/dispatch:e2e_visual \\
  //packages/dispatch:bun_test_web_main_api
'''

assert len(script.encode()) < 126_000, len(script.encode())
mode = sys.argv[1]
assert mode in ('preflight', 'submit')
script_file = HERE / f'{RUN}.worker.sh'
if mode == 'preflight':
    assert not script_file.exists(), script_file
    script_file.write_text(script)
else:
    assert script_file.read_text() == script
    manifest = HERE / f'{RUN}-preflight.job.json'
    assert manifest.is_file()
    kubectl = ['kubectl', '--context', MANAGER, '-n', os.environ['W17_BUILD_NAMESPACE'], 'create', '--dry-run=server', '-f', str(manifest), '-o', 'jsonpath={.spec.managedBy}']
    checked = subprocess.check_output(kubectl, env={**os.environ, 'KUBECONFIG': KUBECONFIG}, text=True, timeout=45)
    assert checked == 'kueue.x-k8s.io/multikueue', checked
    print(f'Admission manager: {checked}', flush=True)
log = HERE / f'{RUN}-{mode}.log'
assert not log.exists(), log
args = ['bash', RUNNER, '--ref', BASE, '--owner', os.environ['W17_BUILD_OWNER'], '--project', os.environ['W17_BUILD_PROJECT'], '--namespace', os.environ['W17_BUILD_NAMESPACE'], '--class', os.environ['W17_BUILD_CLASS'], '--one-shot', '--cpus', '16', '--mem', '64Gi', '--work-disk', '130Gi', '--shm', '8Gi', '--deadline', '3300', '--expect-secs', '1800', '--artifacts', OUT, '--title', 'INFRA-9221 W17 full shard 3004 and real recording on restored source', '--out', str(log)]
if mode == 'preflight':
    args.append('--dry-run')
clean_env = {k: v for k, v in os.environ.items() if k not in {'UV_PROJECT_ENVIRONMENT', 'VIRTUAL_ENV', 'PYTHONPATH', 'DOCKER_CONFIG'}}
sys.exit(subprocess.run(args + ['--sh', script], cwd=ROOT, env=clean_env).returncode)
