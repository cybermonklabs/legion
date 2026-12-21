#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
out=/work/repair-proof
mkdir -p "$out"
re='^TestEachV2IssueFilterReadsOnlyItsOwnRows$'
printf 'REPAIR_PARENT=%s\n' "$(git rev-parse HEAD^)"
run_case() {
  local name=$1 rc=0
  (cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 20m -run "$re" ./internal/dispatch/api) > "$out/$name.log" 2>&1 || rc=$?
  printf 'CASE %s exit=%s\n' "$name" "$rc"
  printf '%s\n' "$rc" > "$out/$name.exit"
  return 0
}
run_case head
[ "$(cat "$out/head.exit")" = 0 ] || { cat "$out/head.log"; exit 1; }
git apply --check zz-tester-controls/descendants-project-scan.patch
git apply zz-tester-controls/descendants-project-scan.patch
run_case project-scan
[ "$(cat "$out/project-scan.exit")" = 1 ] || { cat "$out/project-scan.log"; exit 1; }
python3 - "$out" <<'PY'
from pathlib import Path
import re, sys
out=Path(sys.argv[1])
head=(out/'head.log').read_text()
control=(out/'project-scan.log').read_text()
if '[build failed]' in control or '--- FAIL: TestEachV2IssueFilterReadsOnlyItsOwnRows' not in control:
    raise SystemExit('control did not reach the named test')
if '--- SKIP' in head or '--- PASS: TestEachV2IssueFilterReadsOnlyItsOwnRows' not in head:
    raise SystemExit('head did not execute and pass the named test')
for plan in ('custom','generic'):
    lines=[s for s in control.splitlines() if f'[{plan} ' in s and 'part=unclassified' in s and 'cte="candidates" alias="i2"' in s and 'read=939]' in s]
    if not lines:
        raise SystemExit(f'no {plan} outer project scan of 939 rows in the control failure')
    print('OUTER_PROJECT_SCAN',lines[0].strip())
print('REPAIR_PROOF_PASS: head passes; identical production mutation fails for the outer project scan under both plans')
PY
