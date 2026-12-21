#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel)
out=/work/repair-proof
mkdir -p "$out"
printf 'REPAIR_PARENT=%s\n' "$(git rev-parse HEAD^)"
run_case() { # name regex
  local rc=0
  (cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 25m -run "$2" ./internal/dispatch/api) > "$out/$1.log" 2>&1 || rc=$?
  printf 'CASE %s exit=%s\n' "$1" "$rc"
  printf '%s\n' "$rc" > "$out/$1.exit"
}
filters='^TestEachV2IssueFilterReadsOnlyItsOwnRows$'
atcut='^TestNoListingTextAtACutReadsMoreThanMains$'
run_case filters-head "$filters"
run_case atcut-head "$atcut"
git apply zz-tester-controls/descendants-project-scan.patch && run_case filters-project-scan "$filters"
git -C "$root" checkout -q -- packages/envoy
git apply zz-tester-controls/atcut-lateral-reads-more.patch && run_case atcut-reads-more "$atcut"
git -C "$root" checkout -q -- packages/envoy
python3 - "$out" <<'PY'
from pathlib import Path
import re, sys
out = Path(sys.argv[1])
def log(n): return (out / f'{n}.log').read_text()
def code(n): return (out / f'{n}.exit').read_text().strip()
bad = []
for n, want in [('filters-head', '0'), ('atcut-head', '0'), ('filters-project-scan', '1'), ('atcut-reads-more', '1')]:
    if code(n) != want: bad.append(f'{n} exit {code(n)}, want {want}')
for n in ('filters-head', 'atcut-head'):
    if '--- SKIP' in log(n) or '[build failed]' in log(n): bad.append(f'{n} skipped or did not build')
fp = log('filters-project-scan')
for plan in ('custom', 'generic'):
    if not any(f'[{plan} ' in l and 'part=unclassified' in l and 'cte="candidates" alias="i2"' in l and 'read=939]' in l for l in fp.splitlines()):
        bad.append(f'no {plan} 939-row candidates scan in the project-scan failure')
paged = ['the page of one project', 'the page of every project', 'the page of one project in the board order', 'the page of every project in the board order']
unpaged = ['the unpaged listing of one project', 'the unpaged listing of every project', 'the unpaged listing of one project in the board order', 'the unpaged listing of every project in the board order']
for n in ('atcut-head', 'atcut-reads-more'):
    text = log(n)
    for u in unpaged:
        if re.search(re.escape(u) + r': \d+ rows, ', text): bad.append(f'{n}: unpaged row was read: {u}')
    for p in paged:
        if not re.search(r'issue_list_as_of_plan_test\.go:\d+: ' + re.escape(p) + r': \d+ rows, ', text): bad.append(f'{n}: paged row not read: {p}')
rm = log('atcut-reads-more')
for p in paged:
    m = re.search(r'issue_list_as_of_plan_test\.go:\d+: ' + re.escape(p) + r' read (\d+) shared blocks at the cut, want at most (\d+)', rm)
    if not m: bad.append(f'reads-more: no bound failure for {p}')
    else: print(f'BOUND_FAIL {p}: read {m.group(1)}, want at most {m.group(2)}')
for p in paged:
    m = re.search(r'issue_list_as_of_plan_test\.go:\d+: ' + re.escape(p) + r': (\d+) rows, (\d+) shared blocks, main\'s text (\d+)', log('atcut-head'))
    if m: print(f'HEAD_READ {p}: {m.group(1)} rows, {m.group(2)} blocks, main {m.group(3)}')
if re.search(r"at the cut answered \d+ rows\n", rm): bad.append('reads-more changed the answers')
if bad:
    print('REPAIR_PROOF_FAIL'); print('\n'.join(bad)); sys.exit(1)
print('REPAIR_PROOF_PASS')
PY
