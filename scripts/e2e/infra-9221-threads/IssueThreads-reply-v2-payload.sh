set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 7e3d551c2762eddc58fb9c02969a77d41f10ca1e
git update-index --refresh
stage() {
  git apply --index "$RT_INPUTS/$1.patch"
  actual=$(git write-tree)
  printf '%s\t%s\n' "$1" "$actual" | tee -a "$out/trees.tsv"
  test "$actual" = "$2"
}
stage threads-alone cc55e66da0412773e830f224b8b42d29e6fe21e1
stage add-plan 466f054d04c1117dc7f660db5564806ba2fd8e97
stage join 065892c180d670f6bef777f7ef76eb15e73bd700
stage fix 7f781710d3b965b7e1c44101b184faf044d7cc30
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
fixture=packages/dispatch/e2e/issue-threads-unloaded-reply.d57.e2e.ts
cp "$RT_INPUTS/probe.e2e.ts" "$fixture"
cp "$fixture" "$out/probe.e2e.ts"
composer=packages/dispatch/web/src/features/conversation/MentionComposer.tsx
python3 - "$composer" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
text = path.read_text()
needle = 'listed?.get(reply.id) ?? (listedComplete ? "gone" : "standing");'
assert text.count(needle) == 1
path.write_text(text.replace(needle, 'listed === undefined ? "standing" : (listed.get(reply.id) ?? "gone");'))
PY
git diff -- "$composer" | tee "$out/reply-control.diff"
web() {
  (cd packages/dispatch && bun run build:web:test) > "$out/build-$1.log" 2>&1 || { cat "$out/build-$1.log"; return 1; }
}
play() {
  (cd packages/dispatch && env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$1.json" bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=line,json --output "$out/$1-outputs" e2e/issue-threads-unloaded-reply.d57.e2e.ts) 2>&1 | tee "$out/$1.log"
}
web wrong-reply
red=0
play wrong-reply || red=$?
printf '%s\n' "$red" > "$out/wrong-reply.exit"
git checkout-index -f -- "$composer"
git diff --exit-code -- "$composer"
test "$(git write-tree)" = 7f781710d3b965b7e1c44101b184faf044d7cc30
web fixed-reply
green=0
play fixed-reply || green=$?
printf '%s\n' "$green" > "$out/fixed-reply.exit"
stage reply-unit-wait ee3c6b3356c83bb4cab1e02cb8a6f8ef298e1d59
unit=0
(cd packages/dispatch && bun run test:web web/src/features/conversation/draft-matrix.docked.test.tsx web/src/app-sign-out.test.tsx web/src/__tests__/event-feed.test.ts -t 'reloading a reply to a comment on page two|reloading a reply while messages fail|switching accounts drops|open issue restores its Waiting') 2>&1 | tee "$out/units.log" || unit=$?
printf '%s\n' "$unit" > "$out/units.exit"
python3 - "$out" <<'PY'
import json, re, sys
from pathlib import Path
out = Path(sys.argv[1])
for name, expected, unexpected in [('wrong-reply', 0, 1), ('fixed-reply', 1, 0)]:
    stats = json.loads((out / f'{name}.json').read_text())['stats']
    print(name, stats)
    assert (stats['expected'], stats['unexpected']) == (expected, unexpected)
    assert stats['skipped'] == 0 and stats['flaky'] == 0
red = (out / 'wrong-reply.log').read_text()
assert 'an unloaded parent must not offer Use it here' in red and 'Received: 1' in red
assert (out / 'wrong-reply.exit').read_text().strip() == '1'
assert (out / 'fixed-reply.exit').read_text().strip() == '0'
assert (out / 'units.exit').read_text().strip() == '0'
assert len(re.findall(r'^\(pass\) ', (out / 'units.log').read_text(), re.M)) == 4
PY
