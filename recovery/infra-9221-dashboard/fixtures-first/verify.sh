#!/usr/bin/env bash
set -euo pipefail

base=da6ecc53074ad65a5073bf09e5de37475cdd27d4
head=1928f7b00ac5846bd75dcdfcb8a6f64de0a7ebc0
tree=aaeae498e5ae219234e8c19dc8c65133114d68a5
mkdir -p /work/out
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code
[[ $(git write-tree) == 5f5b3a6e982ef80c8693d2af4d1dfea566951d4f ]]
git apply --index "$RT_INPUTS/candidate.patch"
[[ $(git write-tree) == "$tree" ]]
printf 'base=%s\nhead=%s\ntree=%s\noverlay_sha256=%s\n' "$base" "$head" "$tree" "$(sha256sum "$RT_INPUTS/candidate.patch" | cut -d' ' -f1)" | tee /work/out/source.txt

/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
[[ $(cat .bazelversion) == 8.9.0 ]]
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s  /work/tmp/bazel\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa | sha256sum -c -
chmod +x /work/tmp/bazel

replace_once() {
  python3 - "$1" "$2" "$3" <<'PY'
from pathlib import Path
import sys
path, old, new = sys.argv[1:]
p = Path(path)
text = p.read_text()
if text.count(old) != 1:
    raise SystemExit(f'{path}: expected one occurrence of {old!r}, read {text.count(old)}')
p.write_text(text.replace(old, new, 1))
PY
}

check_tree() {
  git diff --exit-code
  [[ $(git write-tree) == "$tree" ]]
}

bun_cases() (
  cd packages/dispatch
  local label=$1
  shift
  bun run test:web --reporter=junit --reporter-outfile="/work/out/$label.xml" "$@"
)

assert_cases() {
  python3 - "$@" <<'PY'
from pathlib import Path
import sys
from xml.etree import ElementTree as ET
path, count, *expected_failed = sys.argv[1:]
xml = ET.parse(Path('/work/out') / path)
rows = xml.findall('.//testcase')
assert rows and (count == '-' or len(rows) == int(count)), f'{path}: saw {len(rows)} cases'
assert all(row.find('error') is None and row.find('skipped') is None for row in rows), path
failed = sorted(row.get('name') for row in rows if row.find('failure') is not None)
assert len(failed) == len(expected_failed), (path, failed, expected_failed)
for name in expected_failed:
    assert any(name in row for row in failed), (path, name, failed)
print(f'{path}: {len(rows)} cases, {len(failed)} expected failures: {failed}')
PY
}

controls_failed=0

status=0
footer=packages/dispatch/web/src/features/issue-page/slots/foot.tsx
coverage=web/src/features/issue/coverage-reader-orders.test.tsx
replace_once "$footer" 'tree={readsHeld && namesHeld ? root : undefined}' 'tree={undefined}'
bun_cases missing-footer-tree "$coverage" 2>&1 | tee /work/out/missing-footer-tree.log || status=$?
[[ $status != 0 ]] || controls_failed=1
assert_cases missing-footer-tree.xml 7 'cold outline, foot before row' 'cold outline, row before foot' || controls_failed=1
git restore --worktree -- "$footer"
check_tree

writer=packages/dispatch/web/src/features/issue/issue-field-writes.ts
priority=web/src/features/issue/issue-field-writes.test.tsx
replace_once "$writer" 'current.set(issueKey, held);' 'current.set(issueKey, { ...held, at });'
replace_once "$writer" 'landings.set(name, { at, look: issueLook(field, issue), moment: issue.updated_at });' 'landings.set(name, { at, look: issueLook(field, issue) });'
status=0
bun_cases rollback-control "$priority" 2>&1 | tee /work/out/rollback-control.log || status=$?
[[ $status != 0 ]] || controls_failed=1
assert_cases rollback-control.xml - 'a P0 write stays confirmed' 'a filtered list that drops a row' || controls_failed=1
git restore --worktree -- "$writer"
check_tree

preview=packages/dispatch/web/src/features/refs/RefPreview.tsx
hover=web/src/features/refs/RefPreview.test.tsx
status=0
replace_once "$preview" $'    ...heldIssueQuery(queryClient, key),\n    ...REFERENCE_READ,' $'    ...heldIssueQuery(queryClient, key),\n    ...REFERENCE_READ,\n    refetchOnMount: false,'
bun_cases hover-control "$hover" --test-name-pattern 'the hover card of an issue the page holds whole draws its title at once' 2>&1 | tee /work/out/hover-control.log || status=$?
[[ $status != 0 ]] || controls_failed=1
assert_cases hover-control.xml 1 'the hover card of an issue the page holds whole draws its title at once' || controls_failed=1
git restore --worktree -- "$preview"
check_tree

bz() { env LEGION_BASE_SHA="$base" CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx3072m "$@"; }
runset() {
  local label=$1 result=0 logroot target path
  shift
  mkdir -p "/work/out/$label"
  bz test --config=ci --keep_going --nocache_test_results --jobs=64 --local_resources=cpu=8 --test_output=errors --nozip_undeclared_test_outputs --build_event_json_file="/work/out/$label/bep.json" --nobuild_event_json_file_path_conversion "$@" || result=$?
  echo "$label status=$result" | tee "/work/out/$label/status"
  logroot=$(bz info --config=ci bazel-testlogs)
  for target in "$@"; do
    path=${target#//}
    path=${path/:/\/}
    if [[ -d "$logroot/$path" ]]; then cp -aL "$logroot/$path" "/work/out/$label/"; fi
  done
  return "$result"
}

path2059=//packages/dispatch:e2e_full_shard_2059
path2060=//packages/dispatch:e2e_full_shard_2060
dashboard=packages/dispatch/web/src/features/dashboard/DashboardTab.tsx
thread=packages/dispatch/web/src/features/issue-page/threads/ThreadRecord.tsx
spec=packages/dispatch/e2e/issue-page-dashboard.e2e.ts
replace_once "$dashboard" '...issueQuery(issueKey, newPage)' '...issueQuery(issueKey)'
replace_once "$dashboard" 'fullIssue: newPage, trees: newPage' 'fullIssue: false, trees: newPage'
replace_once "$thread" 'data-thread-record={record.id}' 'data-thread-record="wrong-thread-record"'
status=0
runset browser-control "$path2059" "$path2060" || status=$?
[[ $status == 3 ]] || controls_failed=1
assert_cases browser-control/e2e_full_shard_2059/test.xml 8 'pressing Dashboard from Spec' || controls_failed=1
python3 - <<'PY' || controls_failed=1
from pathlib import Path
from xml.etree import ElementTree as ET
p = Path('/work/out/browser-control/e2e_full_shard_2060/test.xml')
rows = ET.parse(p).findall('.//testcase')
matching = [row for row in rows if "a thread item's link opens the thread" in row.get('name', '')]
assert len(rows) == 8 and len(matching) == 1, (len(rows), len(matching))
failure = matching[0].find('failure')
assert failure is not None and "does not open the thread's record" in ''.join(failure.itertext()), p
print('The thread link reached Threads but its exact-record assertion detected the wrong record.')
PY
git restore --worktree -- "$dashboard" "$thread"
check_tree

replace_once "$spec" 'await phase(browser, seedDashboardThreadIssue, async (page, seed) => {' 'await phase(browser, seeded, async (page, seed) => {'
status=0
runset old-fixture "$path2060" || status=$?
[[ $status == 0 || $status == 3 ]] || controls_failed=1
git restore --worktree -- "$spec"
check_tree

bun_cases clean-coverage "$coverage" 2>&1 | tee /work/out/clean-coverage.log
assert_cases clean-coverage.xml 7
runset exact "$path2059" "$path2060" \
  //packages/dispatch:e2e_multiprocess_dashboard_16 \
  //packages/dispatch:route_budget_test \
  //packages/dispatch:typecheck_app //packages/dispatch:typecheck_test //packages/dispatch:typecheck_e2e \
  //packages/dispatch:bun_test_web_main_api //packages/dispatch:bun_test_web_main_features_dashboard \
  //packages/dispatch:bun_test_web_main_features_issue //packages/dispatch:bun_test_web_main_features_refs
assert_cases exact/e2e_full_shard_2059/test.xml 8
assert_cases exact/e2e_full_shard_2060/test.xml 8
assert_cases exact/e2e_multiprocess_dashboard_16/test.xml 7
check_tree
printf 'controls_failed=%s\n' "$controls_failed" | tee /work/out/controls-status.txt
[[ $controls_failed == 0 ]]
