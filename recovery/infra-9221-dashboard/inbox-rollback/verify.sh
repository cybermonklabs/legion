#!/usr/bin/env bash
set -euo pipefail
base=da6ecc53074ad65a5073bf09e5de37475cdd27d4
head=e9f962918e922b34250e9445e80cab99398799f7
tree=e35a4e91d237d2312e1c2b1d17a90ecc0c625184
mkdir -p /work/out
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code
[[ $(git write-tree) == 5f5b3a6e982ef80c8693d2af4d1dfea566951d4f ]]
git apply --index "$RT_INPUTS/candidate.patch"
[[ $(git write-tree) == "$tree" ]]
printf 'base=%s\nhead=%s\ntree=%s\n' "$base" "$head" "$tree" | tee /work/out/source.txt
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

replace_once() {
  python3 - "$1" "$2" "$3" <<'PY'
from pathlib import Path
import sys
path, old, new = sys.argv[1:]
p = Path(path)
text = p.read_text()
assert text.count(old) == 1, (path, old, text.count(old))
p.write_text(text.replace(old, new, 1))
PY
}

restore() {
  git restore --worktree -- "$@"
  git diff --exit-code
  [[ $(git write-tree) == "$tree" ]]
}

run_cases() {
  local label=$1 status=0
  shift
  (cd packages/dispatch && bun run test:web --reporter=junit --reporter-outfile="/work/out/$label.xml" "$@") 2>&1 | tee "/work/out/$label.log" || status=$?
  printf '%s\n' "$status" > "/work/out/$label.status"
}

footer=packages/dispatch/web/src/features/issue-page/slots/foot.tsx
coverage=web/src/features/issue/coverage-reader-orders.test.tsx
writer=packages/dispatch/web/src/features/issue/issue-field-writes.ts
priority=web/src/features/issue/issue-field-writes.test.tsx
inbox_pattern='a refused Inbox pick restores the newer Inbox answer'

git apply "$RT_INPUTS/before-inbox-ordering.patch"
run_cases inbox-baseline --test-name-pattern "$inbox_pattern" "$priority"
restore "$writer"

replace_once "$writer" 'return { ...newest, receivedAt: Math.min(held.receivedAt, answer.receivedAt) };' 'return newest;'
run_cases repeated-receipt-control --test-name-pattern "$inbox_pattern" "$priority"
restore "$writer"

replace_once "$writer" 'current.set(issueKey, next !== undefined && hasMoment(next) ? newestVersion(held, next) : held);' 'current.set(issueKey, next !== undefined && hasMoment(next) ? newestVersion(held, next) : { ...held, receivedAt });'
run_cases dropped-receipt-control --test-name-pattern "$inbox_pattern" "$priority"
restore "$writer"

replace_once "$footer" 'tree={readsHeld && namesHeld ? root : undefined}' 'tree={undefined}'
run_cases missing-footer-tree "$coverage"
restore "$footer"

replace_once "$writer" 'untimestamped.at > timestamped.receivedAt' 'untimestamped.at > timestamped.at'
run_cases order-control "$priority"
restore "$writer"

run_cases clean "$coverage" "$priority"
run_cases clean-refs web/src/features/refs/RefPreview.test.tsx web/src/features/refs/reference-target.test.ts
run_cases clean-event-components web/src/api/event-compatibility.test.ts web/src/features/issue/useIssueComponents.test.tsx

case_status=0
python3 - <<'PY' || case_status=$?
from pathlib import Path
from xml.etree import ElementTree as ET

root = Path('/work/out')
def rows(label):
    entries = ET.parse(root / f'{label}.xml').findall('.//testcase')
    cases = [row for row in entries if row.find('skipped') is None]
    assert cases, f'{label}: no executed cases'
    failures = [case for case in cases if any(case.find(kind) is not None for kind in ('failure', 'error'))]
    status = int((root / f'{label}.status').read_text())
    assert bool(status) == bool(failures), (label, status, len(failures))
    print(f'{label}: {len(cases) - len(failures)} passed, {len(failures)} failed')
    return cases, failures

def inbox_failure(row, previous):
    witness = ''.join(row.itertext())
    assert 'Expected: "P3"' in witness and f'Received: "P{previous}"' in witness, row.get('name')

cases, failures = rows('inbox-baseline')
assert len(cases) == len(failures) == 4
for case in failures:
    inbox_failure(case, 0 if 'confirmed write' in case.get('name', '') else 2)

for label, title in [('repeated-receipt-control', 'repeated detail read'), ('dropped-receipt-control', 'filtered list read')]:
    cases, failures = rows(label)
    assert len(cases) == 4 and len(failures) == 1 and title in failures[0].get('name', ''), label
    inbox_failure(failures[0], 2)

cases, failures = rows('missing-footer-tree')
assert len(cases) == 7 and len(failures) == 2
for order in ('row before foot', 'foot before row'):
    [case] = [case for case in failures if f'cold outline, {order}' in case.get('name', '')]
    assert 'My note on version 2' in ''.join(case.itertext()), f'wrong failure for {order}'

cases, failures = rows('order-control')
assert len(cases) == 84
assert sum('when the reads finish' in case.get('name', '') for case in cases) == 6
assert sum('when the reads finish' in case.get('name', '') for case in failures) == 6
for case in failures:
    if 'when the reads finish' in case.get('name', ''):
        assert 'P0' in ''.join(case.itertext())

cases, failures = rows('clean')
assert len(cases) == 91 and not failures
assert sum('when the reads finish' in case.get('name', '') for case in cases) == 6
assert sum('a refused Inbox pick restores the newer Inbox answer' in case.get('name', '') for case in cases) == 4
for label, count in [('clean-refs', 82), ('clean-event-components', 37)]:
    cases, failures = rows(label)
    assert len(cases) == count and not failures, label
PY
printf '%s\n' "$case_status" > /work/out/unit-proof.status

[[ $(cat .bazelversion) == 8.9.0 ]]
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s  /work/tmp/bazel\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa | sha256sum -c -
chmod +x /work/tmp/bazel
bz() { env LEGION_BASE_SHA="$base" CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx3072m "$@"; }
targets=(e2e_full_shard_2059 e2e_full_shard_2060 e2e_multiprocess_dashboard_16 route_budget_test typecheck_app typecheck_test typecheck_e2e bun_test_web_inbox)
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
import re
from pathlib import Path
from xml.etree import ElementTree as ET

base = Path('/work/out')
group = 'e2e_multiprocess_dashboard_16'
runner = (base / group / 'test.log').read_text()
[group_count] = re.findall(r'^Running ([1-9][0-9]*) tests using [1-9][0-9]* workers?, shard 16 of 28$', runner, re.M)
for target, title, count in (
    ('e2e_full_shard_2059', 'pressing Dashboard from Spec', 8),
    ('e2e_full_shard_2060', "a thread item's link opens the thread", 8),
    (group, 'remote-text in task-form-unchecked-quote', int(group_count)),
):
    source = base / target / 'test.xml'
    rows = ET.parse(source).findall('.//testcase')
    assert len(rows) == count, (target, len(rows), count)
    assert not any(row.find(outcome) is not None for row in rows for outcome in ('failure', 'error', 'skipped')), target
    [row] = [row for row in rows if title in row.get('name', '')]
    print(f'{target}: {len(rows)} passed, exact case {title!r} took {row.get("time")} s')
PY
[[ $(git write-tree) == "$tree" ]]
git diff --exit-code
[[ $status == 0 && $case_status == 0 ]]
