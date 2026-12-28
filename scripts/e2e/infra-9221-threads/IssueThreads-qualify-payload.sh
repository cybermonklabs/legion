set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 0fa3b18050b1199c3abb74728908f4188643a37a
git update-index --refresh
git apply --index "$RT_INPUTS/qualified.patch"
actual=$(git write-tree)
printf 'qualified\t%s\n' "$actual" | tee "$out/trees.tsv"
test "$actual" = 5b6c3c03e18c761f6c4e76db5d6b3f9765ba820b
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
unit=0
(cd packages/dispatch && bun run test:web web/src/features/issue-page/threads/ThreadsView.live.test.tsx web/src/features/issue-page/threads/ThreadsView.addresses.test.tsx web/src/features/issue-page/threads/ThreadsView.test.tsx web/src/features/issue-page/threads/ThreadRecord.test.tsx web/src/features/conversation/draft-matrix.docked.test.tsx web/src/app-sign-out.test.tsx web/src/__tests__/event-feed.test.ts) > "$out/units.log" 2>&1 || unit=$?
printf 'units\t%d\n' "$unit" | tee "$out/exit.tsv"
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s\n' 'bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  /work/tmp/bazel' | sha256sum -c -
chmod +x /work/tmp/bazel
bazel=0
env LEGION_BASE_SHA=0fa3b18050b1199c3abb74728908f4188643a37a CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx3072m test --config=ci --keep_going --nocache_test_results --jobs=8 --local_resources=cpu=8 --test_output=errors --build_event_json_file="$out/combined.bep.json" --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --local_test_jobs=2 //packages/dispatch:e2e_visual //packages/dispatch:route_budget_test //packages/dispatch:typecheck_app //packages/dispatch:typecheck_e2e //packages/dispatch:typecheck_test || bazel=$?
printf 'bazel\t%d\n' "$bazel" | tee -a "$out/exit.tsv"
python3 - "$out" <<'PY'
import json, re, shutil, sys
from pathlib import Path
from urllib.parse import unquote, urlsplit
out = Path(sys.argv[1]); statuses = {}
for line in (out / 'combined.bep.json').open():
    event = json.loads(line)
    if 'testResult' not in event:
        continue
    label = event['id']['testResult']['label']; result = event['testResult']
    statuses[label] = result['status']
    dest = out / label.split(':')[-1]; dest.mkdir(parents=True, exist_ok=True)
    for output in result['testActionOutput']:
        file = Path(unquote(urlsplit(output.get('uri', '')).path))
        if output['name'] in ('test.log', 'test.xml') and file.is_file():
            shutil.copyfile(file, dest / output['name'])
            if output['name'] == 'test.log' and (file.parent / 'test.outputs').is_dir():
                shutil.copytree(file.parent / 'test.outputs', dest / 'test.outputs', dirs_exist_ok=True)
print('qualified targets', statuses)
(out / 'combined.json').write_text(json.dumps(statuses, indent=2) + '\n')
units = (out / 'units.log').read_text().splitlines()
for line in units:
    if re.search(r'^\((fail)\)|^\d+ pass|^ \d+ (pass|fail)|Show the next 20 stays focused', line):
        print(line)
expected = {'//packages/dispatch:' + name for name in ('e2e_visual', 'route_budget_test', 'typecheck_app', 'typecheck_e2e', 'typecheck_test')}
assert set(statuses) == expected and all(result == 'PASSED' for result in statuses.values())
assert dict(line.split('\t') for line in (out / 'exit.tsv').read_text().splitlines()) == {'units': '0', 'bazel': '0'}
assert any(line.startswith('(pass)') and 'Show the next 20 stays focused' in line for line in units)
PY
