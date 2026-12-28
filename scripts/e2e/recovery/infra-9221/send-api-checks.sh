#!/usr/bin/env bash
set -euo pipefail
umask 077

base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
head=7ee0342e02fabb0e044799cbe7aff5ebe27b4968
tree=ec52b5119afb97c0fc838abd4425b720709a5c06
report=/work/send-api-checks
mkdir -p "$report"
[[ $(git rev-parse --verify 'HEAD^{commit}') == "$base" ]]
[[ $(git -C "$RT_SECOND_ROOT" rev-parse --verify 'HEAD^{commit}') == "$head" ]]
git diff --exit-code HEAD
git fetch --no-tags "$RT_SECOND_ROOT" HEAD
git apply --index --binary --whitespace=nowarn "$RT_INPUTS/send-candidate.patch"
[[ $(git write-tree) == "$tree" ]]
capture_commit=$(git -c user.name='Legion Build Service' -c user.email='build-service@example.invalid' \
  commit-tree "$tree" -p "$head" -p "$base" -m 'Private Send recovery caller capture')
git switch --detach "$capture_commit"
git cat-file -p "$capture_commit" | tee "$report/capture-commit.txt"
git diff --exit-code HEAD
sha256sum "$RT_INPUTS/send-candidate.patch" | tee "$report/source.txt"

python3 - <<'PY'
import os
from urllib.parse import urlsplit

url = urlsplit(os.environ['LEGION_TEST_PG_DSN'])
if url.scheme not in ('postgres', 'postgresql') or url.hostname not in ('localhost', '127.0.0.1', '::1'):
    raise SystemExit('expected only the loopback PostgreSQL sidecar')
PY
check=TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit
focused='^(TestWriteReceiptDeadlineFindsAGoneSessionWithoutAnyHostOrSendSweep|TestWriteReceiptLateNativeEvidenceCorrectsExpiryAndIsIdempotent|TestTheHeldRouteTakesACredentialWhereTheAcceptRouteDoes|TestAPersonalOrServiceAccountTokenProvesNoSessionToHeldReports|TestAStopAnswerNamingBothAttemptsOfAMessageWithdrawsBoth|TestRoutesTableAuthCellsMatchHandlers)$'
cd packages/envoy
caller=internal/dispatch/api/testdata/caller_answers_base.json
cp "$caller" "$report/caller-base.json"
control=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -count=1 -json -run "^${check}$" ./internal/dispatch/api/ \
  > "$report/caller-missing-mount-control.jsonl" 2>&1 || control=$?
if [[ $control -ne 1 ]] || ! grep -Fq 'holds no row for ' "$report/caller-missing-mount-control.jsonl"; then
  cat "$report/caller-missing-mount-control.jsonl"
  printf 'old-capture control did not report missing served mounts, exit=%s\n' "$control"
  exit 1
fi
printf 'old capture rejected for missing served mounts, exit=%s\n' "$control"

status=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -count=1 -json -run "$focused" ./internal/dispatch/api/ \
  > "$report/receipt-routes.jsonl" 2>&1 || status=1
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -count=1 -json -run "^${check}$" ./internal/dispatch/api/ \
  -args -capture-caller-answers > "$report/caller-capture.jsonl" 2>&1 || status=1
if ! cmp -s "$caller" "$report/caller-base.json"; then
  cp "$caller" "$report/caller-candidate.json"
  python3 - "$report" "$capture_commit" <<'PY'
from pathlib import Path
import json
import sys

root = Path(sys.argv[1])
base = json.loads((root / 'caller-base.json').read_text())
candidate = json.loads((root / 'caller-candidate.json').read_text())
if candidate['base_commit'] != sys.argv[2] or candidate['callers'] != base['callers']:
    raise SystemExit('caller capture provenance or caller census changed')
fields = ('method', 'pattern', 'hooks', 'issue_create_scope', 'projects')

def by_mount(table):
    mounts = {tuple(row.get(field, '') for field in fields): row['answers'] for row in table['mounts']}
    if not mounts or len(mounts) != len(table['mounts']):
        raise SystemExit('empty or repeated caller mount')
    return mounts

old, new = by_mount(base), by_mount(candidate)
added = sorted(new.keys() - old.keys())
removed = sorted(old.keys() - new.keys())
changed = sorted(key for key in old.keys() & new.keys() if old[key] != new[key])
with (root / 'caller-table-differences.json').open('w') as out:
    json.dump({'added': added, 'removed': removed, 'changed': changed}, out, indent=2)
print(f'caller capture compared {len(old)} old and {len(new)} new mounts: {len(added)} added, {len(removed)} removed, {len(changed)} changed')
PY
else
  printf '%s\n' 'caller capture did not produce a new table'
  status=1
fi
if go run ./cmd/dispatch openapi > "$report/openapi-generate.log" 2>&1; then
  go run ./cmd/dispatch openapi --check > "$report/openapi-check.log" 2>&1 || status=1
  git diff --binary -- '../../packages/contracts' > "$report/openapi-generated.patch"
else
  status=1
fi
printf '%s\n' "$status" > "$report/command-exit.txt"
exit "$status"
