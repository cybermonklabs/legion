#!/usr/bin/env bash
# Runs the tests that .measure/tests.tsv lists by package, on the Job's PostgreSQL, and prints one line for each test.
# A listed test that gives no result fails the run: go test reports a package as passed when a name matches nothing. A
# test that stands behind the build tag multiprocess or twobuild gets that tag. The api tests send the default logger to
# a file of TEST_UNDECLARED_OUTPUTS_DIR, so each run gets a directory of its own and prints its warnings as LOGGED.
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
  tags=
  for tag in multiprocess twobuild; do
    files=$(grep -lE "^//go:build .*\b$tag\b" "$package"/*_test.go 2>/dev/null) || continue
    grep -qE "^func ($names)\(" $files && tags=${tags:+$tags,}$tag
  done
  export TEST_UNDECLARED_OUTPUTS_DIR=$log.d
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR"
  go test -json -count=1 ${tags:+-tags "$tags"} -timeout "${limit:-55m}" ${skip:+-skip "$skip"} -parallel "${LISTED_PARALLEL:-6}" -run "^($names)\$" "$package" >"$log" 2>"$log.err" || status=1
  # A panic ends the whole test program, so the tests it left without a result run again without the ones that have one.
  for round in 1 2 3 4 5 6; do
    grep -qE '"Output":"panic: ' "$log" && ! grep -q 'panic: test timed out' "$log" || break
    go test ${tags:+-tags "$tags"} -list "^($names)\$" "$package" 2>/dev/null >"$log.names" || break
    python3 - "$log" "$log.names" "${skip:-}" >"$log.rest" <<'PY'
import json, re, sys
log, names, skip = sys.argv[1:]
done = set()
for line in open(log, errors='replace'):
    try: event = json.loads(line)
    except ValueError: continue
    if event.get('Test') and event.get('Action') in ('pass', 'fail', 'skip'): done.add(event['Test'])
rest = [n for n in open(names).read().split() if re.fullmatch(r'Test\w+', n) and n not in done and not (skip and re.search(skip, n))]
for i in range(0, len(rest), 1200): print('|'.join(rest[i:i + 1200]))
PY
    [ -s "$log.rest" ] || break
    echo "ROUND $round of $package: $(tr '|' '\n' <"$log.rest" | wc -l) tests had no result after a panic"
    sed -i 's/"Output":"panic: /"Output":"seen panic: /' "$log"
    while IFS= read -r rest; do
      go test -json -count=1 ${tags:+-tags "$tags"} -timeout "${limit:-55m}" -parallel "${LISTED_PARALLEL:-6}" -run "^($rest)\$" "$package" >>"$log" 2>>"$log.err" </dev/null || status=1
    done <"$log.rest"
  done
  python3 - "$log" "$package" "$names" "$work/counts" <<'PY' || status=1
import json, sys
log, package, names, counts = sys.argv[1:]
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
listed = list(filter(None, names.split('|')))
actions = [result.get(name, ('missing', 0))[0] for name in listed]
with open(counts, 'a') as f: f.write(''.join(action + '\n' for action in actions))
for name in listed:
    action, seconds = result.get(name, ('missing', 0))
    print(f'TEST\t{action}\t{package}\t{name}\t{seconds}')
failed = [t for t in result if result[t][0] == 'fail' and not any(o.startswith(t + '/') and result[o][0] == 'fail' for o in result)]
for test in failed[:1000]:
    text = [l for l in ''.join(output.get(test, [])).splitlines() if not l.startswith(('=== ', '--- ')) and 'level=INFO' not in l and 'cloned from' not in l]
    print(f'== FAILED {package} {test}'); shown = text
    print('\n'.join(l[:900] for l in shown))
if not result: print(f'== NOTHING RAN in {package}'); print(''.join(build)[-6000:])
from collections import Counter
import re
warned = Counter(re.sub(r'time=\S+|\d{4}/\d\d/\d\d \d\d:\d\d:\d\d', '', l).strip() for l in ''.join([o for v in output.values() for o in v] + build).splitlines() if 'level=WARN' in l or 'level=ERROR' in l or ' WARN ' in l or ' ERROR ' in l)
print('\n'.join(f'WARNED {n} {l[:900]}' for l, n in warned.most_common(40)))
extra = [l for l in ''.join(build).splitlines() if 'storetest: FAIL' in l or 'panic' in l or l.startswith(('FAIL: ', '\t'))]
print('\n'.join('PACKAGE ' + l[:500] for l in extra[:60]))
sys.exit('missing' in actions or not actions)
PY
  find "$TEST_UNDECLARED_OUTPUTS_DIR" -name '*-default-logger-*.log' -exec grep -hE '(^| )(WARN|ERROR) ' {} + |
    sed -E 's/^[0-9/]+ [0-9:.]+ //; s/[0-9a-f]{8}-[0-9a-f-]{27}/<id>/g' | sort | uniq -c | sort -rn | head -40 | cut -c1-900 | sed 's/^ */LOGGED /'
done <"$root/${LISTED_TESTS:-.measure/tests.tsv}"
count() { grep -cx "$1" "$work/counts"; }
echo ran >>"$LEGION_E2E_CASE_RECEIPTS"
echo "LISTED passed $(count pass) failed $(count fail) skipped $(count skip) missing $(count missing), exit $status"
exit "$status"
