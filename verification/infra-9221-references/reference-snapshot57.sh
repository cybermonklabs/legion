#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}" "${DISPATCH_TEST_DATABASE_URL:?}"
cd "$RT_ROOT"
[[ -z $(git status --porcelain) ]]
python3 -c 'import os, urllib.parse; assert urllib.parse.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]).hostname in ("127.0.0.1", "localhost")'
mkdir -p "$RT_ARTIFACTS"
[[ $(git rev-parse HEAD) == 5aceb73bc8d377b0256ef7cd1bc32d6431463f4e ]]
git apply --index "$RT_INPUTS/server.patch"
server=$(git write-tree)
[[ $server == b9c09bfc70f2127a6324e7e4b8e6079fac07cda4 ]]
printf '%s\n' "$server" > "$RT_ARTIFACTS/input-tree.txt"

run() {
    local selection=$1 mode=$2
    (cd packages/envoy && go test -parallel 1 -count=1 -timeout 10m -json -run "$selection" ./internal/dispatch/api) \
        2>&1 | tee "$RT_ARTIFACTS/$mode.jsonl"
}

git apply --index "$RT_INPUTS/selection-test.patch"
git write-tree > "$RT_ARTIFACTS/test-tree.txt"
git apply --index "$RT_INPUTS/outside-snapshot.patch"
git write-tree > "$RT_ARTIFACTS/fault-tree.txt"
if run '^TestReferenceMembersUseTheSnapshotThatAdmittedThem$' outside-snapshot-control; then
    echo 'Reading metadata outside the admitting snapshot unexpectedly passed' >&2
    exit 1
fi
python3 - "$RT_ARTIFACTS/outside-snapshot-control.jsonl" <<'PY'
import json, pathlib, sys
lines = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines() if line.startswith('{')]
prefix = 'TestReferenceMembersUseTheSnapshotThatAdmittedThem/'
routes = {'plain', 'latest', 'graph', 'members', 'links'}
failed = {row['Test'][len(prefix):] for row in lines if row.get('Test', '').startswith(prefix) and row['Action'] == 'fail'}
assert failed == routes, failed
for route in routes:
    witness = [row.get('Output', '') for row in lines if row.get('Test') == prefix+route]
    assert any('mixed document snapshots' in line or 'returned document name written after revocation' in line
               or 'ongoing read:' in line for line in witness), (route, witness)
PY
git apply --reverse --index "$RT_INPUTS/outside-snapshot.patch"
run '^(TestRawReferencesRecheckMembershipDespiteAnExplicitGrant|TestReferenceSnapshotsRecheckTheirTargets|TestReferenceMembersUseTheSnapshotThatAdmittedThem|TestTheIssueReferencesReadRunsWithJITOffAndTheGenericPlan)$' races
python3 - "$RT_ARTIFACTS/races.jsonl" <<'PY'
import json, pathlib, sys
lines = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines() if line.startswith('{')]
passed = {row.get('Test', '') for row in lines if row.get('Action') == 'pass'}
assert not any(row.get('Action') in ('skip', 'fail') for row in lines)
expected = {
    'TestRawReferencesRecheckMembershipDespiteAnExplicitGrant': {'v1', 'v2'},
    'TestReferenceSnapshotsRecheckTheirTargets': {
        'plain', 'graph', 'counts', 'in', 'out', 'links', 'linked_from', 'members', 'document-v1', 'document-v2',
    },
    'TestReferenceMembersUseTheSnapshotThatAdmittedThem': {'plain', 'latest', 'graph', 'members', 'links'},
}
for test, cases in expected.items():
    actual = {name[len(test)+1:] for name in passed if name.startswith(test + '/')}
    assert actual == cases, (test, actual, cases)
    print(test, len(actual))
assert 'TestTheIssueReferencesReadRunsWithJITOffAndTheGenericPlan' in passed
PY

inventory=packages/envoy/internal/dispatch/api/testdata/text-read-costs.json
cp "$inventory" "$RT_ARTIFACTS/inventory.json"
python3 - "$inventory" <<'PY'
import json, pathlib, sys
path = pathlib.Path(sys.argv[1])
budget = json.loads(path.read_text())
total = sum(len(phases) for phases in budget.values())
assert len(budget) == 310 and total == 718, (len(budget), total)
phase = budget['GET /api/v1/issues/{key}/references']['cold']
phase['statements'] += 1
path.write_text(json.dumps(budget) + '\n')
PY
if run '^TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart[1-4]$' budget-control; then
    echo 'The changed reference budget passed unexpectedly' >&2
    exit 1
fi
grep -Eq 'GET /api/v1/issues/\{key\}/references cold: [0-9]+ statements and [0-9]+ round trips, the budget holds' "$RT_ARTIFACTS/budget-control.jsonl"
cp "$RT_ARTIFACTS/inventory.json" "$inventory"
run '^(TestScopedReadInventoryAndCostBudgetMatchParts|TestEachTextReadKeepsItsStatementsAndRoundTrips.*Part[1-4])$' budget
python3 - "$RT_ARTIFACTS/budget.jsonl" <<'PY'
import json, pathlib, sys
events = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines() if line.startswith('{')]
assert not any(row.get('Action') in ('skip', 'fail') for row in events)
passed = {row['Test'] for row in events if row.get('Action') == 'pass' and '/' not in row.get('Test', '/') }
assert 'TestScopedReadInventoryAndCostBudgetMatchParts' in passed
assert len(passed) == 17, passed
print('16 budget partitions and the inventory check passed on 718 registered phases')
PY
git diff --exit-code
