#!/usr/bin/env bash
# Runs the tests that .measure/tests.tsv lists by package, on the Job's PostgreSQL, and prints one line for each test.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL LEGION_TEST_PG_DSN=$DATABASE_URL
work=$(mktemp -d "$TMPDIR/listed.XXXXXX"); status=0; part=0
cd "$root/packages/envoy" || exit 1
while IFS=$'\t' read -r package names limit skip; do
  [ -n "$package" ] || continue
  log=$work/$(tr / _ <<<"${package#./}")-$((++part)).json
  go test -json -count=1 -timeout "${limit:-55m}" ${skip:+-skip "$skip"} -parallel "${LISTED_PARALLEL:-6}" -run "^($names)\$" "$package" >"$log" 2>"$log.err" || status=1
  python3 - "$log" "$package" "$names" <<'PY'
import json, sys
log, package, names = sys.argv[1:]
result, output, build = {}, {}, []
for line in open(log, errors='replace'):
    try: event = json.loads(line)
    except ValueError: build.append(line); continue
    test = event.get('Test')
    if not test:
        if event.get('Action') in ('build-output', 'output') : build.append(event.get('Output', ''))
        continue
    if event['Action'] == 'output': output.setdefault(test, []).append(event['Output'])
    elif event['Action'] in ('pass', 'fail', 'skip'): result[test] = (event['Action'], event.get('Elapsed', 0))
if not names.startswith('Test'): names = '|'.join(sorted(t for t in result if '/' not in t))
for name in filter(None, names.split('|')):
    action, seconds = result.get(name, ('missing', 0))
    print(f'TEST\t{action}\t{package}\t{name}\t{seconds}')
failed = [t for t in result if result[t][0] == 'fail' and not any(o.startswith(t + '/') and result[o][0] == 'fail' for o in result)]
for test in failed[:80]:
    text = [l for l in ''.join(output.get(test, [])).splitlines() if not l.startswith(('=== ', '--- ')) and 'level=INFO' not in l and 'cloned from' not in l]
    print(f'== FAILED {package} {test}'); shown = text
    print('\n'.join(l[:900] for l in shown))
if not result: print(f'== NOTHING RAN in {package}'); print(''.join(build)[-6000:])
from collections import Counter
import re
warned = Counter(re.sub(r'time=\S+|\d{4}/\d\d/\d\d \d\d:\d\d:\d\d', '', l).strip() for l in ''.join([o for v in output.values() for o in v] + build).splitlines() if 'level=WARN' in l or 'level=ERROR' in l or ' WARN ' in l or ' ERROR ' in l)
print('\n'.join(f'WARNED {n} {l[:900]}' for l, n in warned.most_common(40)))
extra = [l for l in ''.join(build).splitlines() if 'storetest: FAIL' in l or 'panic' in l]
print('\n'.join('PACKAGE ' + l[:500] for l in extra[:60]))
PY
done <"$root/${LISTED_TESTS:-.measure/tests.tsv}"
echo ran >>"$LEGION_E2E_CASE_RECEIPTS"
exit "$status"
