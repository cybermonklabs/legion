#!/usr/bin/env bash
set -euo pipefail
base=da6ecc53074ad65a5073bf09e5de37475cdd27d4
head=ec98e9ad619793b2b8668600a03a1bb328e064e2
tree=210998f11d442870afc3bd0a2b5fb3b7546371b2
mkdir -p /work/out
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code
[[ $(git write-tree) == 5f5b3a6e982ef80c8693d2af4d1dfea566951d4f ]]
git apply --index "$RT_INPUTS/candidate.patch"
[[ $(git write-tree) == "$tree" ]]
printf 'base=%s\nhead=%s\ntree=%s\n' "$base" "$head" "$tree" | tee /work/out/source.txt
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
[[ $(cat .bazelversion) == 8.9.0 ]]
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s  /work/tmp/bazel\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa | sha256sum -c -
chmod +x /work/tmp/bazel
bz() { env LEGION_BASE_SHA="$base" CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx3072m "$@"; }
targets=(e2e_full_shard_2059 e2e_full_shard_2060 e2e_multiprocess_dashboard_16 typecheck_e2e route_budget_test)
labels=()
for target in "${targets[@]}"; do
  labels+=("//packages/dispatch:$target")
done
status=0
bz test --config=ci --keep_going --nocache_test_results --jobs=64 --local_resources=cpu=8 --test_output=errors --nozip_undeclared_test_outputs --build_event_json_file=/work/out/bep.json --nobuild_event_json_file_path_conversion "${labels[@]}" || status=$?
printf '%s\n' "$status" > /work/out/browser.status
logroot=$(bz info --config=ci bazel-testlogs)
for target in "${targets[@]}"; do
  if [[ -d "$logroot/packages/dispatch/$target" ]]; then
    cp -aL "$logroot/packages/dispatch/$target" /work/out/
  fi
done
python3 - <<'PY'
from pathlib import Path
from xml.etree import ElementTree as ET

expected = {
    'e2e_full_shard_2059': (8, 'pressing Dashboard from Spec'),
    'e2e_full_shard_2060': (8, "a thread item's link opens the thread"),
    'e2e_multiprocess_dashboard_16': (7, None),
}
for target, (count, title) in expected.items():
    source = Path('/work/out') / target / 'test.xml'
    rows = ET.parse(source).findall('.//testcase')
    assert len(rows) == count, (target, len(rows), count)
    assert not any(row.find(outcome) is not None for row in rows for outcome in ('failure', 'error', 'skipped')), target
    if title:
        [row] = [row for row in rows if title in row.get('name', '')]
        print(f'{target}: {len(rows)} passed, exact case {title!r} took {row.get("time")} s')
    else:
        print(f'{target}: {len(rows)} passed')
PY
[[ $(git write-tree) == "$tree" ]]
git diff --exit-code
exit "$status"
