import os
from pathlib import Path

source = Path(os.environ['MUTE_ORIGINAL_CALLER_DRIVER'])
driver = source.read_text()
changes = {
    '806d7d46032c7eaaf5e3f8586ded923c7217d26f': 'cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649',
    'c0dab4b263fc5c37096edabdd98b959eba63fc91': 'f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a',
    '5405ab129600a57d181b817617f355d3ae094b3e': '806d7d46032c7eaaf5e3f8586ded923c7217d26f',
    '2fcb78f7a697ab11a6b841c5b9f77b8d709caddc': 'd9a8040c67e03d302c1708da78c58fb7deea8205',
    'published=%s': 'first_parent=%s',
    '"GET /api/v2/me/marks/{kind}/{id}",': '"GET /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/marks",',
    '== 16 ]]': '== 18 ]]',
    '-ge 6 ]]': '== 17 ]]',
}
import re

pattern = re.compile('|'.join(re.escape(old) for old in changes))
for old in changes:
    if old not in driver:
        raise ValueError(f'missing expected original text: {old}')
driver = pattern.sub(lambda match: changes[match[0]], driver)
anchor = 'status=0\n'
assert driver.count(anchor) == 1
census = '''status=0
census_rc=0
"${db[@]}" go -C packages/envoy test ./internal/dispatch/store -run '^TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema$' -count=1 -timeout=10m -v | tee "$out/reader-census.log" || census_rc=$?
printf 'MUTE_READER_CENSUS exit=%d\\n' "$census_rc"
if (( census_rc != 0 )) || ! grep -Fq -- '--- PASS: TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema (' "$out/reader-census.log"; then status=1; fi
'''
driver = driver.replace(anchor, census)
first = driver.index('for route in GET_/api/v2/me/inbox/dismissed')
last = driver.index('if grep -E', first)
coverage = '''check_route_receipts() {
  local lines=$1 part method path
  while read -r part method path; do
    grep -Fq -- "--- PASS: $part/${method}_$path (" <<< "$lines" || return 1
  done < <(sed -nE 's/^.*MUTE_LANE (Test[^ ]+) ([^ ]+) ([^ ]+)$/\\1 \\2 \\3/p' "$out/lanes.log")
}
parts=$(<"$out/parts.log")
control=$(sed '/--- PASS: Test[^ /]*OnPublicWrites[0-9]*\\/POST_\\/api\\/v2\\/me\\/inbox\\/mute (/d' "$out/parts.log")
if [[ "$control" == "$parts" ]] || check_route_receipts "$control"; then
  echo 'Route receipt omission control did not fail'; status=1
else
  echo 'Route receipt omission control failed as expected'
fi
if check_route_receipts "$parts"; then
  echo 'MUTE_ROUTE_RECEIPTS pairs=18'
else
  echo 'MUTE_ROUTE_RECEIPTS missing a selected route/project verdict'; status=1
fi
'''
driver = driver[:first] + coverage + driver[last:]
Path(__file__).with_name('callers-and-reader.sh').write_text(driver)
