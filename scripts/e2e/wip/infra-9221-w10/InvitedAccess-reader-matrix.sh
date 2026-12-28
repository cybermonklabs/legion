
set -euo pipefail
python3 - <<'PY'
from urllib.parse import urlparse
import os
url = urlparse(os.environ['DISPATCH_TEST_DATABASE_URL'])
assert url.hostname in {'localhost', '127.0.0.1', '::1'}, url.hostname
print('MATRIX_DISPOSABLE_DATABASE', url.hostname)
PY
matrix_log="$RUNNER_TEMP/invited-access-matrix.jsonl"
result=0
CGO_ENABLED=1 GOFLAGS=-race go test -C packages/envoy -race -tags testhooks -count=1 -p 1 -parallel 2 -timeout 8m -json \
  -run '^(TestPasskeyInvitationProjectReaders|TestPasskeyInvitationFollowsTheLastListing)$' \
  ./cmd/dispatch ./internal/dispatch/access >"$matrix_log" 2>&1 || result=$?
cat "$matrix_log"
python3 - "$matrix_log" "$result" <<'PY'
from collections import Counter
from pathlib import Path
import json
import sys

path, result = sys.argv[1:]
def evidence(text):
    events = []
    for line in text.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    return events

rows = evidence(Path(path).read_text())
root = 'TestPasskeyInvitationProjectReaders'
listing = 'TestPasskeyInvitationFollowsTheLastListing'
expected = {root, listing}
expected.update(root+'/'+part for part in [
    'administrator', 'full-member', 'limited-member', 'personal-token', 'broker-session', 'shared-agent',
    'named-project-without-a-grant', 'named-project-without-a-grant/restricted-broker-public',
    'named-project-without-a-grant/ci-results-private', 'direct', 'group-only',
])
expected.update(listing+'/'+part for part in ['unlist_group', 'remove_person', 'delete_group'])

def require_selected(events):
    ran = Counter(event['Test'] for event in events if event.get('Action') == 'run' and 'Test' in event)
    assert ran == Counter(expected), f'missing or duplicate matrix cases: {sorted(expected - set(ran))}, {ran}'

removed_reader = root + '/shared-agent'
if any(event.get('Action') == 'run' and event.get('Test') == removed_reader for event in rows):
    omitted = [event for event in rows if event.get('Test') != removed_reader]
    try:
        require_selected(omitted)
    except AssertionError:
        print('MATRIX_SELECTION_REJECTED_MISSING_READER')
    else:
        raise SystemExit('matrix checker did not detect a missing reader')
require_selected(rows)
failed = [(event.get('Test', event.get('Package')), event['Action']) for event in rows if event.get('Action') in {'fail', 'skip'}]
assert not failed and result == '0', (result, failed)
passed = Counter(event['Test'] for event in rows if event.get('Action') == 'pass' and 'Test' in event)
assert passed == Counter(expected), (passed, expected)
seconds = sum(event.get('Elapsed', 0) for event in rows if event.get('Action') == 'pass' and event.get('Test') in {root, listing})
print('MATRIX_PASS', len(passed), 'tests with the race detector', seconds, 'seconds')
PY
reader_git diff-files --quiet
reader_git diff --cached --check
printf 'FINAL_MATRIX_TREE=%s\n' "$(reader_git write-tree)"
test "$(sha256sum "$shared_index")" = "$shared_index_sum"
