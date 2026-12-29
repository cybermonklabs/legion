#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
root="$PWD"
proof=$(mktemp -d "$RUNNER_TEMP/launcher-timing-proof.XXXXXX")
printf 'PROOF_HEAD=%s\n' "$(git rev-parse HEAD)"
python3 - "$root" "$proof" <<'PY'
import json
from pathlib import Path
import sys
root, out = map(Path, sys.argv[1:])
source = root / 'packages/daemon/internal/ompsessions/keeper_sources.go'
text = source.read_text()
before = 'case whole && local.Comparison == KeeperTranscriptCovered && bytes.HasPrefix(known, list):'
assert text.count(before) == 1
changed = out / 'keeper_sources.go'
changed.write_text(text.replace(before, 'case whole && bytes.HasPrefix(known, list):', 1))
(out / 'overlay.json').write_text(json.dumps({'Replace': {str(source): str(changed)}}))
PY
set +e
env -u LEGION_TEST_KEEPER_ORDER_STATES go -C "$root/packages/daemon" test ./internal/launcher -vet=off -overlay "$proof/overlay.json" -count=1 -v -timeout=3m -run '^TestNoOrderOfEventsLosesASavedLine$/^a_whole_source_list_through_a_transcript_rewrite_without_takeover$' >"$proof/control.log" 2>&1
status=$?
set -e
cat "$proof/control.log"
python3 - "$proof/control.log" "$status" <<'PY'
from pathlib import Path
import sys
text = Path(sys.argv[1]).read_text()
assert sys.argv[2] == '1', text
assert 'a saved whole source list omits a session whose words the saved transcript holds' in text, text
assert '--- FAIL: TestNoOrderOfEventsLosesASavedLine' in text, text
assert '--- SKIP:' not in text and 'panic:' not in text and 'no tests to run' not in text, text
print('LAUNCHER_NARROW_SHORT_LIST_CONTROL_OBSERVED')
PY
env -u LEGION_TEST_KEEPER_ORDER_STATES go -C "$root/packages/daemon" test ./internal/launcher -vet=off -count=1 -v -timeout=5m -run '^(TestNoOrderOfEventsLosesASavedLine|TestTheKeeperWalkSeesMissingSourceEvidence|TestTheKeeperWalkSeesALoss)$'
LEGION_TEST_KEEPER_ORDER_STATES=20000 go -C "$root/packages/daemon" test ./internal/launcher -vet=off -count=1 -v -timeout=8m -run '^TestNoOrderOfEventsLosesASavedLine$/^a_whole_source_list_through_(append_cut_lost_answer_and_takeover|a_transcript_rewrite)$'
printf 'LAUNCHER_DEFAULT_AND_WIDE_ORDERS_PASSED\n'
