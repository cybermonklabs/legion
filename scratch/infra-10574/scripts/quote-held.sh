set -x
NEW=$PWD; OLD=$RT_SECOND_ROOT
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
for side in old new; do
  [ $side = new ] && cd "$NEW" || cd "$OLD"
  /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2
  (cd packages/contracts && bun run gen:api) | tail -2
  cd packages/dispatch
  bun run build:contracts | tail -1; bun run build:web:test | tail -1
  cp e2e/ask-card-quote.e2e.ts /tmp/plain.ts
  python3 -I - <<'P'
import re
p="e2e/ask-card-quote.e2e.ts"
s=open(p).read()
i=s.index('test(`a live project quote from a single block anchors at the editor boundary')
head,t=s[:i],s[i:]
t=t.replace('''    await seedProject();
''','''    await seedProject();
    let forced = 0;
    let after = 0;
    const waiting: (() => void)[] = [];
    let holding = true;
    await page.routeWebSocket((url) => url.pathname === "/ws/live", (route) => {
      const server = route.connectToServer();
      route.onMessage((message) => server.send(message));
      server.onMessage((message) => {
        if (holding && /references\.published|artifact\./.test(String(message))) waiting.push(() => route.send(message));
        else route.send(message);
      });
    });
    await page.route((url) => url.pathname.endsWith("/references") && url.search.includes("%23b-"), async (route) => {
      if (forced === 0) {
        forced += 1;
        await route.fulfill({ json: { code: "NOT_FOUND", error: "no such block" }, status: 404 });
        return;
      }
      after += 1;
      await route.continue();
    });
''',1)
a='''    const stored = await response.json();
    expect(stored.body).toBe(quote + reply);
'''
assert t.count(a)>=1
t=t.replace(a,a+'''    await expect(form).toHaveCount(0);
    await expect.poll(() => waiting.length).toBeGreaterThan(0);
    console.log(`HELD forced=${forced} after=${after} messages=${waiting.length}`);
    holding = false;
    for (const send of waiting) send();
''',1)
open(p,"w").write(head+t)
P
  grep -n "liveSocketUrl" -A6 web/src/api/live-socket.ts | head -12
  bunx playwright test --config e2e/playwright.config.ts --project=iphone --workers=6 --retries=0 --repeat-each=20 --reporter=list --output /work/out/$side ask-card-quote.e2e -g "single block anchors at the editor boundary .both with empty paragraphs" > /tmp/$side.log 2>&1; echo "HELDSIDE $side exit $?"
  grep -aE "^HELD" /tmp/$side.log | sort | uniq -c | sed "s/^/$side /"
  grep -aE "^ +[0-9]+ (passed|failed|flaky)|Error:" /tmp/$side.log | sort | uniq -c | cut -c1-220 | sed "s/^/$side /"
  cp /tmp/plain.ts e2e/ask-card-quote.e2e.ts
done
