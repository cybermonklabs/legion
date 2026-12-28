#!/usr/bin/env bash
set -euo pipefail
source "$1/common.sh" "$1"
apply_candidate
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
env -u DISPATCH_TEST_HOOKS DISPATCH_BUILD="$candidate" bun run build:web -- --outDir "$stage/clean-dist"
shopt -s nullglob
pg=(/usr/lib/postgresql/*/bin)
(( ${#pg[@]} > 0 ))
test -x "${pg[-1]}/postgres"
for arm in notice font labels title values; do
  cp -a "$stage/clean-dist" "$stage/$arm-dist"
done
python3 - "$stage" <<'PY'
from pathlib import Path
import re
import sys
stage = Path(sys.argv[1])
notice_file = stage / 'notice-dist/THIRD_PARTY_NOTICES.txt'
notice = notice_file.read_bytes()
inter = re.compile(rb'^Inter@4\.1\nLicense: OFL-1\.1\n', re.M)
assert len(inter.findall(notice)) == 1 and b'SIL OPEN FONT LICENSE Version 1.1' in notice
changed, count = inter.subn(b'', notice)
assert count == 1 and not inter.search(changed)
notice_file.write_bytes(changed)
page = stage / 'font-dist/index.html'
html = page.read_text()
assert html.count('</head>') == 1
fault = '''<script>
if (location.pathname === "/priorities") {
  const style = document.createElement("style");
  style.textContent = "main h1, main h1 * { font-family: system-ui !important }";
  document.head.appendChild(style);
}
</script>'''
page.write_text(html.replace('</head>', fault+'\n</head>'))
for arm, selector, family in (
    ('labels', 'main button[aria-label^="Copy session ID "]', 'monospace'),
    ('title', 'main button[aria-label^="Copy session title "]', 'monospace'),
    ('values', 'main [data-agent-row] [data-copy-status="failed"] code', '"Dispatch Inter"'),
):
    target = stage / f'{arm}-dist/index.html'
    fault = f'<style>{selector} {{ font-family: {family} !important }}</style>'
    target.write_text(html.replace('</head>', fault+'\n</head>'))
print('TYPEFACE_CONTROLS missing Inter notice, old /priorities heading, both Agents labels, Agents copy values')
PY
sha256sum "$stage"/{clean,notice,font,labels,title,values}-dist/{THIRD_PARTY_NOTICES.txt,index.html} | tee "$out/served-files.sha256"

run_case() {
  local arm=$1 status=0
  env DISPATCH_E2E_REAL_BROKER=0 DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_PG_BIN="${pg[-1]}" \
    DATABASE_URL="${LEGION_TEST_PG_DSN:?}" DISPATCH_E2E_WEB_DIST="$stage/$arm-dist" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$arm.json" bun x --no-install playwright test \
    --config e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json \
    --project=chromium e2e/shell.e2e.ts -g 'shared Inter, monospace and notices' \
    --output="$out/$arm-results" > "$out/$arm.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$out/$arm.exit"
  printf 'TYPEFACE_EXIT %s %s\n' "$arm" "$status"
}

run_case notice
run_case font
run_case labels
run_case title
run_case values
run_case clean
cd "$root"
check_candidate_unchanged
python3 - "$out" packages/dispatch/web/src/route-data.ts <<'PY' | tee "$out/census.txt"
import json
import pathlib
import re
import sys
out = pathlib.Path(sys.argv[1])
ansi = re.compile(r'\x1b\[[0-?]*[ -/]*[@-~]')
route_data = pathlib.Path(sys.argv[2]).read_text()
expected_routes = re.findall(r'\bid: "([^"]+)"', route_data)
assert len(expected_routes) == len(set(expected_routes)) == 21

def read_case(arm):
    status = int((out / (arm + '.exit')).read_text())
    raw_log = (out / (arm + '.log')).read_text(errors='replace')
    log = ansi.sub('', raw_log)
    path = out / (arm + '.json')
    print('TYPEFACE_STATUS', arm, status, path.is_file(), flush=True)
    assert path.is_file(), (arm, 'No Playwright result')
    report = json.loads(path.read_text())
    print('TYPEFACE_CASE', arm, status, report['stats'], flush=True)
    return status, report['stats'], log

notice_status, notice, notice_log = read_case('notice')
font_status, font, font_log = read_case('font')
labels_status, labels, labels_log = read_case('labels')
title_status, title, title_log = read_case('title')
values_status, values, values_log = read_case('values')
clean_status, clean, clean_log = read_case('clean')
assert notice_status == font_status == labels_status == title_status == values_status == 1
for control in (notice, font, labels, title, values):
    assert control['unexpected'] == 1 and not any(control[k] for k in ('expected', 'skipped', 'flaky')), control
assert re.search(r'^\s*>?\s*\d+\s*\|\s*expect\(interNotice\(text\)\)\.toBe\(true\);', notice_log, re.M), 'The live notice assertion did not fail'
assert re.search(r'Expected:\s+true', notice_log) and re.search(r'Received:\s+false', notice_log)
assert 'system-ui' in font_log and 'priorities' in font_log, 'The named route did not record the old face'
assert re.search(r'^\s*>?\s*\d+\s*\|\s*expect\(actual\.wrong, route\.id\)\.toEqual\(\[\]\);', font_log, re.M), 'The real route font assertion did not fail'
for label, log in (('ID', labels_log), ('title', title_log)):
    assert f'Error: Agents {label} label uses Inter' in log and 'monospace' in log, label
assert 'Error: Agents ID copy value uses monospace' in values_log and 'Dispatch Inter' in values_log
assert clean_status == 0 and clean['expected'] == 1 and not any(clean[k] for k in ('unexpected', 'skipped', 'flaky')), clean
assert clean_log.count('W9_AGENTS_FONTS Inter labels monospace values') == 1
results = [(route, json.loads(detail)) for route, detail in re.findall(r'W9_TYPEFACE ([a-z-]+) (\{[^\r\n]*\})', clean_log)]
assert [route for route, _ in results] == expected_routes, [route for route, _ in results]
assert all(obs['count'] > 0 and obs['html'] == obs['body'] == 'Dispatch Inter' and not obs['wrong'] for _, obs in results)
assert sum(obs['monospace'] for _, obs in results) > 0, 'No visible code text was examined'
for route, obs in results:
    print('TYPEFACE_ROUTE', route, obs['count'], obs['monospace'])
print('TYPEFACE_TOTAL', len(results), sum(x['count'] for _, x in results), sum(x['monospace'] for _, x in results))
PY
