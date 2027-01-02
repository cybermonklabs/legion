set -x
NEW=$PWD; OLD=$RT_SECOND_ROOT
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
for d in "$NEW" "$OLD"; do
  cd "$d"
  /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2
  (cd packages/contracts && bun run gen:api) | tail -2
  (cd packages/dispatch && bun run build:contracts && bun run build:web:test) | tail -2
done
for turn in 1 2 3; do
  for side in old new; do
    [ $side = new ] && cd "$NEW/packages/dispatch" || cd "$OLD/packages/dispatch"
    bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=3 --retries=0 --repeat-each=2 --reporter=list --output /work/out/$side$turn issue-page-i.e2e -g "lands on Dashboard with its question waiting|keys of a row's editor move its caret" > /tmp/$side$turn.log 2>&1; echo "SPEED $side $turn exit $?"
    grep -aE "[✓✘] +[0-9]+ \[chromium\]" /tmp/$side$turn.log | sed -E "s/^ +([✓✘]).*issue-page-i.e2e.ts:([0-9]+).*\(([^()]*)\)\$/TIME $side $turn \1 \2 \3/"
  done
done
