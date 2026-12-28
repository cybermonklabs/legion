#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}" "${DISPATCH_TEST_DATABASE_URL:?}"
cd "$RT_ROOT"
[[ -z $(git status --porcelain) ]]
python3 -c 'import os, urllib.parse; assert urllib.parse.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]).hostname in ("127.0.0.1", "localhost")'
mkdir -p "$RT_ARTIFACTS"
[[ $(git rev-parse HEAD) == 9b79388431f8951b42a87f7a585f4ce8e85188b9 ]]
git apply --index "$RT_INPUTS/server.patch"
server=$(git write-tree)
[[ $server == $(cat "$RT_INPUTS/server-tree") ]]
printf '%s\n' "$server" > "$RT_ARTIFACTS/input-tree.txt"

run() {
    local selection=$1 mode=$2
    (cd packages/envoy && go test -parallel 1 -count=1 -timeout 10m -json -run "$selection" ./internal/dispatch/api) \
        2>&1 | tee "$RT_ARTIFACTS/$mode.jsonl"
}

git apply --index "$RT_INPUTS/selection-test.patch"
git write-tree > "$RT_ARTIFACTS/test-tree.txt"
race_test_tree=$(git write-tree)
set +e
(
set -e
git apply --index "$RT_INPUTS/outside-snapshot.patch"
git write-tree > "$RT_ARTIFACTS/fault-tree.txt"
if run '^TestReferenceMembersUseTheSnapshotThatAdmittedThem$' outside-snapshot-control; then
    echo 'Reading metadata outside the admitting snapshot unexpectedly passed' >&2
    exit 1
fi
python3 - "$RT_ARTIFACTS/outside-snapshot-control.jsonl" <<'PY'
import json, pathlib, re, sys
lines = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines() if line.startswith('{')]
prefix = 'TestReferenceMembersUseTheSnapshotThatAdmittedThem/'
routes = {'plain', 'latest', 'graph', 'members', 'links'}
failed = {row['Test'][len(prefix):] for row in lines if row.get('Test', '').startswith(prefix) and row['Action'] == 'fail'}
assert failed == routes, failed
for route in routes:
    witness = [row.get('Output', '') for row in lines if row.get('Test') == prefix+route]
    counts = [tuple(map(int, pair)) for text in witness for pair in re.findall(r"detached metadata returned (\d+) of (\d+) admitted rows", text)]
    assert counts and counts[0][0] == counts[0][1] > 0 and len(counts) >= 2, (route, counts)
    mixed = any('mixed document snapshots' in line or 'returned document name written after revocation' in line for line in witness)
    disappeared = counts[-1][0] < counts[-1][1] and any('ongoing read: status=500' in line for line in witness)
    assert mixed or disappeared, (route, counts, witness)
    print(route, counts, 'mixed snapshot' if mixed else 'missing after revocation')
PY
)
snapshot_control=$?
set -e
git restore --source="$race_test_tree" --staged --worktree -- \
    packages/envoy/internal/dispatch/api/issue_references.go \
    packages/envoy/internal/dispatch/api/v2_issues.go

set +e
(
set -e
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
)
races=$?
set -e
git restore --source="$server" --staged --worktree -- \
    packages/envoy/internal/dispatch/api/reference_member_snapshot_test.go \
    packages/envoy/internal/dispatch/api/snapshot_grants_test.go
[[ $(git write-tree) == "$server" ]]

printf 'snapshot control=%s\nraces=%s\n' "$snapshot_control" "$races" | tee "$RT_ARTIFACTS/check-status.txt"
git diff --exit-code
(( snapshot_control == 0 && races == 0 ))
