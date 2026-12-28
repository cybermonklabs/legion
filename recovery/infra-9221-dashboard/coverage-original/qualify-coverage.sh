#!/usr/bin/env bash
set -euo pipefail

base=7e3d551c2762eddc58fb9c02969a77d41f10ca1e
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code
[[ $(git write-tree) == db892b81773fd235f178f7ca073e32d3beb0cdea ]]
git apply --index "$RT_INPUTS/candidate-overlay.patch"
mkdir -p /work/out
printf '%s\n' "$base" > /work/out/base.txt
git write-tree > /work/out/clean-tree.txt
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

footer=packages/dispatch/web/src/features/issue-page/slots/foot.tsx
python3 - "$footer" <<'PY'
from pathlib import Path
import sys
p = Path(sys.argv[1])
s = p.read_text()
original = 'tree={readsHeld && namesHeld ? root : undefined}'
assert s.count(original) == 1
p.write_text(s.replace(original, 'tree={undefined}'))
PY

test_source=web/src/features/issue/coverage-reader-orders.test.tsx
run_cases() (
  cd packages/dispatch
  bun run test:web --reporter=junit --reporter-outfile="/work/out/$1.xml" "$test_source"
)

status=0
run_cases missing-footer-tree 2>&1 | tee /work/out/missing-footer-tree.log || status=$?
[[ $status != 0 ]]
python3 - <<'PY'
from xml.etree import ElementTree as ET
cases = ET.parse('/work/out/missing-footer-tree.xml').findall('.//testcase')
failing = sorted(x.get('name') for x in cases if x.find('failure') is not None)
assert len(cases) == 7 and len(failing) == 2 and all('cold outline' in x for x in failing), failing
print('Control: both cold outline cases failed and the other five passed')
PY

git restore --worktree -- "$footer"
git diff --exit-code
run_cases clean 2>&1 | tee /work/out/clean.log
python3 - <<'PY'
from xml.etree import ElementTree as ET
cases = ET.parse('/work/out/clean.xml').findall('.//testcase')
assert len(cases) == 7 and not any(x.find('failure') is not None or x.find('error') is not None or x.find('skipped') is not None for x in cases)
print('Clean: all seven Coverage reader cases passed')
PY
