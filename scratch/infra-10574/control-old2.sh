set -x
OLD=$RT_SECOND_ROOT
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
SPECS=$(cd packages/dispatch/e2e && for f in *.e2e.ts; do case $f in *.stub.e2e.ts) ;; *) cmp -s "$f" "$OLD/packages/dispatch/e2e/$f" || echo "$f";; esac; done | tr '\n' ' ')
echo "SPECS $SPECS"
cp -a "$OLD/packages/dispatch/e2e/." packages/dispatch/e2e/; git status --short packages/dispatch/e2e | grep -vc __recordings__
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run build:contracts | tail -2; bun run build:web:test | tail -2
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=6 --retries=0 --reporter=list --output /work/out/old $SPECS; echo "REAL-OLD exit $?"
