#!/usr/bin/env bash
set -euo pipefail
source "$1/common.sh" "$1"
apply_candidate
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/design
bun x --no-install vite build --config consumer/vite.config.ts --emptyOutDir --outDir "$stage/clean-dist"
for fault in class token contrast clean; do
  built="$stage/$fault-dist"
  if [[ $fault != clean ]]; then cp -a "$stage/clean-dist" "$built"; fi
  python3 - "$fault" "$built" <<'PY'
import pathlib
import re
import sys

kind, directory = sys.argv[1:]
root = pathlib.Path(directory)
styles = re.findall(r'href="([^"]+\.css)"', (root / 'index.html').read_text())
assert styles
if kind == 'clean':
    print('PRODUCT_DAMAGE clean', styles, 0)
    raise SystemExit(0)
pattern, substitute = {
    'class': (r'\.bg-bg(?=[{,])', '.unbuilt-bg'),
    'token': (r'--color-bg:\s*var\(--color-canvas\)', '--removed-bg:var(--color-canvas)'),
    'contrast': (r'--color-ink-primary:\s*var\(--color-slate-900\)', '--color-ink-primary:var(--color-slate-50)'),
}[kind]
count = 0
for href in styles:
    path = root / href.lstrip('/')
    css, hits = re.subn(pattern, substitute, path.read_text())
    count += hits
    if hits:
        path.write_text(css)
assert count == 1, (kind, styles, count)
print('PRODUCT_DAMAGE', kind, styles, count)
PY
  status=0
  env DESIGN_CONSUMER_BUILT="$built" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$fault.json" \
    bun x --no-install playwright test --workers=1 --retries=0 --reporter=line,json --project=chromium \
    consumer/controls.e2e.ts -g 'the linked theme paints' --output="$out/$fault" > "$out/$fault.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$out/$fault.exit"
  printf 'CONSUMER %s %s\n' "$fault" "$status"
done
cd "$root"
check_candidate_unchanged
python3 - "$out" <<'PY'
import json
import re
from pathlib import Path
import sys

root = Path(sys.argv[1])

def rows(suites):
    for suite in suites:
        for spec in suite.get('specs', []):
            for test in spec['tests']:
                result, = test['results']
                yield spec['title'], result
        yield from rows(suite.get('suites', []))

for fault, failures in {'class': ('light', 'dark'), 'token': ('light', 'dark'), 'contrast': ('light',), 'clean': ()}.items():
    report = json.loads((root / f'{fault}.json').read_text())
    stats = report['stats']
    assert not stats['flaky'] and not stats['skipped']
    assert stats['unexpected'] == len(failures) and stats['expected'] == 2 - len(failures), (fault, stats)
    assert (root / f'{fault}.exit').read_text().strip() == ('1' if failures else '0')
    results = list(rows(report['suites']))
    assert len(results) == 2 and sum(result['status'] == 'failed' for _, result in results) == len(failures)
    observed = []
    for title, result in results:
        schemes = [scheme for scheme in ('light', 'dark') if scheme in title]
        assert len(schemes) == 1, title
        scheme, = schemes
        observed.append(scheme)
        assert result['status'] == ('failed' if scheme in failures else 'passed'), (fault, title, result)
        if result['status'] == 'failed':
            error = '\n'.join(item.get('message', '') for item in result.get('errors', []))
            message = re.sub(r'\x1b\[[0-?]*[ -/]*[@-~]', '', error)
            if fault == 'class':
                assert 'Expected: not "rgba(0, 0, 0, 0)"' in message, message
            elif fault == 'token':
                assert 'Expected: not ""' in message, message
            else:
                assert re.search(r'Expected:\s*>=\s*4\.5', message), message
                assert re.search(r'Received:\s*1(?:\s|$)', message), message
            print('CONSUMER_ASSERTION', fault, scheme, error)
    assert set(observed) == {'light', 'dark'}
    print('CONSUMER_CENSUS', fault, stats['expected'], stats['unexpected'], stats['skipped'], stats['flaky'])
PY
