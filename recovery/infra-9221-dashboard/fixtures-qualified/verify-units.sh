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

replace_once() {
  python3 - "$1" "$2" "$3" <<'PY'
from pathlib import Path
import sys
file, old, new = sys.argv[1:]
p = Path(file)
text = p.read_text()
assert text.count(old) == 1, (file, old, text.count(old))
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

src=packages/dispatch/web/src
coverage=web/src/features/issue/coverage-reader-orders.test.tsx
footer=$src/features/issue-page/slots/foot.tsx
dashboard=$src/features/dashboard/DashboardTab.tsx
outline=$src/features/issue-page/useIssueTree.ts
queries=$src/api/queries.ts
refresh=$src/api/event-refresh.ts
writer=$src/features/issue/issue-field-writes.ts
preview=$src/features/refs/RefPreview.tsx
reference=$src/features/refs/reference-target.ts
hover=web/src/features/refs/RefPreview.test.tsx
ref_target=web/src/features/refs/reference-target.test.ts
priority=web/src/features/issue/issue-field-writes.test.tsx

replace_once "$footer" 'tree={readsHeld && namesHeld ? root : undefined}' 'tree={undefined}'
run_cases missing-footer-tree "$coverage"
restore "$footer"
replace_once "$dashboard" 'const newPage = page === "new";' 'const newPage = page === "today";'
run_cases inverted-dashboard "$coverage"
restore "$dashboard"
replace_once "$outline" '{ ...issueCoverageQuery(key), ...EVENT_FRESH }' '{ ...issueCoverageQuery(key, false), ...EVENT_FRESH }'
run_cases plain-outline "$coverage"
restore "$outline"
replace_once "$queries" 'queryKey: trees ? ["issue", key, "coverage"] : ["issue", key, "coverage", "plain"],' 'queryKey: ["issue", key, "coverage"],'
run_cases shared-coverage-key "$coverage"
restore "$queries"
replace_once "$refresh" $'      { queryKey: ["issue", key, "coverage"] },\n      { queryKey: ["issue", key, "results"] }\n    );\n    if (event.type === "artifact.version")' $'      { exact: true, queryKey: ["issue", key, "coverage"] },\n      { queryKey: ["issue", key, "results"] }\n    );\n    if (event.type === "artifact.version")'
run_cases exact-coverage-refresh "$coverage"
restore "$refresh"

replace_once "$writer" $'  if (theirs !== undefined) return false;\n  if (mine !== undefined) return true;\n' ''
run_cases order-control "$priority"
restore "$writer"

hover_pattern='the hover card of an issue the page holds whole draws its title at once'
replace_once "$preview" $'    ...heldIssueQuery(queryClient, key),\n    ...REFERENCE_READ,' $'    ...heldIssueQuery(queryClient, key),\n    ...REFERENCE_READ,\n    refetchOnMount: false,'
replace_once "$reference" $'        .prefetchQuery(query)\n        .then(() => warmText(primarySpec(queryClient.getQueryData(query.queryKey)), undefined));' $'        .prefetchQuery({ ...query, staleTime: Number.POSITIVE_INFINITY })\n        .then(() => warmText(primarySpec(queryClient.getQueryData(query.queryKey)), undefined));'
run_cases zero-hover --test-name-pattern "$hover_pattern" "$hover"
restore "$preview" "$reference"
replace_once "$reference" '      const query = heldIssueQuery(queryClient, route.key);' $'      const query = heldIssueQuery(queryClient, route.key);\n      void queryClient.prefetchQuery({ ...query, queryKey: [...query.queryKey, "second"] });'
run_cases two-hover --test-name-pattern "$hover_pattern" "$hover"
restore "$reference"

run_cases clean-coverage "$coverage"
run_cases clean-priority "$priority"
run_cases clean-refs "$hover" "$ref_target"

units=0
python3 - <<'PY' || units=$?
from pathlib import Path
from xml.etree import ElementTree as ET

root = Path('/work/out')
def rows(label):
    entries = ET.parse(root / f'{label}.xml').findall('.//testcase')
    cases = [case for case in entries if case.find('skipped') is None]
    assert cases, f'{label}: no exercised tests'
    failures = [case for case in cases if any(case.find(kind) is not None for kind in ('failure', 'error'))]
    status = int((root / f'{label}.status').read_text())
    assert bool(status) == bool(failures), (label, status, len(failures))
    print(f'{label}: {len(cases) - len(failures)} passed, {len(failures)} failed, {len(entries) - len(cases)} filtered')
    return cases, failures

def failed_names(failures):
    return [case.get('name', '') for case in failures]

cases, failures = rows('missing-footer-tree')
assert len(cases) == 7 and len(failures) == 2, failed_names(failures)
for order in ('row before foot', 'foot before row'):
    [case] = [case for case in failures if f'cold outline, {order}' in case.get('name', '')]
    assert 'My note on version 2' in ''.join(case.itertext()), case.get('name')

for label, fragments in {
    'inverted-dashboard': ('Today draws only plain', 'Dashboard first', 'outline first', 'plain Coverage is fresh', 'plain Coverage is in flight'),
    'plain-outline': ('foot before row', 'row before foot', 'Dashboard first', 'outline first', 'plain Coverage is fresh', 'plain Coverage is in flight'),
    'shared-coverage-key': ('Today draws only plain', 'plain Coverage is fresh', 'plain Coverage is in flight'),
    'exact-coverage-refresh': ('Today draws only plain', 'plain Coverage is fresh', 'plain Coverage is in flight'),
}.items():
    cases, failures = rows(label)
    names = failed_names(failures)
    assert len(cases) == 7 and len(failures) == len(fragments) and all(any(fragment in name for name in names) for fragment in fragments), (label, names)

cases, failures = rows('order-control')
assert sum('when the reads finish' in case.get('name', '') for case in cases) == 6
assert sum('when the reads finish' in name for name in failed_names(failures)) == 4, failed_names(failures)
for label in ('zero-hover', 'two-hover'):
    cases, failures = rows(label)
    assert len(cases) == len(failures) == 1
    assert 'refresh the shape the page holds exactly once' in ''.join(failures[0].itertext())

cases, failures = rows('clean-coverage')
assert len(cases) == 7 and not failures
cases, failures = rows('clean-priority')
assert sum('when the reads finish' in case.get('name', '') for case in cases) == 6 and not failures
cases, failures = rows('clean-refs')
assert len(cases) > 2 and not failures
PY

[[ $(cat .bazelversion) == 8.9.0 ]]
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s  /work/tmp/bazel\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa | sha256sum -c -
chmod +x /work/tmp/bazel
result=0
env LEGION_BASE_SHA="$base" CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx2048m test --config=ci --nocache_test_results --local_resources=cpu=4 --test_output=errors --build_event_json_file=/work/out/typecheck.bep.json --nobuild_event_json_file_path_conversion //packages/dispatch:typecheck_test || result=$?
printf '%s\n' "$result" > /work/out/typecheck.status
[[ $units == 0 && $result == 0 ]]
