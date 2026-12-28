
set -euo pipefail
probe='TestEveryMountedKeyedRouteHasAReplaySecuritySource'
red="$RUNNER_TEMP/invited-access-replay-red.log"
status=0
go test -C packages/envoy -tags testhooks -count=1 -p 1 -timeout 8m -v -run "^${probe}$" ./internal/dispatch/api >"$red" 2>&1 || status=$?
cat "$red"
python3 - "$red" "$status" <<'PY'
import json
from pathlib import Path
import re
import sys

text = Path(sys.argv[1]).read_text()
assert sys.argv[2] == '1' and '[build failed]' not in text
assert re.findall(r'(?m)^--- FAIL: (\S+)', text) == ['TestEveryMountedKeyedRouteHasAReplaySecuritySource']
rows = [json.loads(line) for line in re.findall(r'KEYED_REPLAY_SOURCE_MISSING (\{[^\n]+\})', text)]
assert sorted(row['method']+' '+row['pattern'] for row in rows) == [
    'DELETE /api/v2/members/{email}/passkey-set', 'POST /api/v2/members/{email}/passkey-links',
], rows
print('KEYED_REPLAY_CONTROL_FOUND_BOTH_PASSKEY_ROUTES', len(rows))
PY
printf %s CENSUS_PATCH_BYTES | base64 -d | gzip -d >"$reader_index_dir/replay-census.patch"
printf '%s  %s\n' "$replay_digest" "$reader_index_dir/replay-census.patch" | sha256sum -c -
reader_git apply --index "$reader_index_dir/replay-census.patch"
[[ $(reader_git write-tree) == "$replay_tree" ]]
printf 'REPLAY_CENSUS_TREE=%s\n' "$replay_tree"
green="$RUNNER_TEMP/invited-access-replay-green.log"
go test -C packages/envoy -tags testhooks -count=1 -p 1 -timeout 8m -v \
  -run "^(${probe}|TestTheKeyedReplayInventoryReportsARouteLeftOut)$" ./internal/dispatch/api | tee "$green"
python3 - "$green" <<'PY'
from pathlib import Path
import re
import sys

text = Path(sys.argv[1]).read_text()
roots = re.findall(r'(?m)^--- PASS: (\S+)\s+\(', text)
assert sorted(roots) == ['TestEveryMountedKeyedRouteHasAReplaySecuritySource', 'TestTheKeyedReplayInventoryReportsARouteLeftOut']
for method, resource in [('POST', 'passkey-links'), ('DELETE', 'passkey-set')]:
    assert len(re.findall(rf'(?m)^\s*keyed_replay_source_inventory_test\.go:\d+: {method} /api/v2/members/\{{email\}}/{resource}: The administrator is checked before replay', text)) == 1
print('KEYED_REPLAY_CENSUS_PASS_BOTH_PASSKEY_ROUTES')
PY
reader_git diff-files --quiet
reader_git diff --cached --check
[[ $(reader_git write-tree) == "$replay_tree" ]]
test "$(sha256sum "$shared_index")" = "$shared_index_sum"
