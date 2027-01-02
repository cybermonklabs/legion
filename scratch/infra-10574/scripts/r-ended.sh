set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run build:contracts | tail -2; bun run build:web:test | tail -2
mkdir -p /work/out
S="@@SPECS@@"
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=8 --retries=0 --reporter=list --output /work/out/real $S; echo "REAL exit $?"
bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 --retries=0 --reporter=list --output /work/out/alone $S; echo "ALONE exit $?"
echo "ENDEDCALLS"; sed -E 's#[0-9a-f]{8}-[0-9a-f-]{27}#<id>#g; s#127\.0\.0\.1:[0-9]+#host#g; s#[A-Z]+[0-9A-F]*-[0-9]+#<key>#g' /work/out/ended-for-the-page.txt | sort | uniq -c | sort -rn | head -60
