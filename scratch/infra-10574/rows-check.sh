set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run build:contracts | tail -2; bun run build:web:test | tail -2
run() { bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=4 --retries=0 --reporter=list --output "/work/out/$1" -g "$2" issue-page-threads issue-threads-tab refresh-freshness margin.e2e; echo "CHECK $1 exit $?"; }
NONE='a first load of the Threads tab reads one page|citing 25 documents reads no issue detail|sends no read per row'
run fixed "addresses of a comment on Outline text open its thread|a late Outline position read restores|a late text comment position answer keeps|$NONE"
python3 -I - <<'P'
import re
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,a,s.count(a)); open(p,'w').write(s.replace(a,b))
ask='for (const path of paths) await fetch(path);'
sub('e2e/issue-threads-tab.e2e.ts','    const threadReads = traffic.requests\n','    await page.evaluate(async (paths) => { '+ask+' }, [`/api/v2/comments/${crypto.randomUUID()}`, `/api/v2/issues/${key}/comment-threads?before=x`]);\n    const threadReads = traffic.requests\n')
sub('e2e/refresh-freshness.e2e.ts','    const unrelated = gets.filter(\n','    await page.evaluate(async (paths) => { '+ask+' }, [`/api/v2/issues/${issue.key}/comment-threads`]);\n    const unrelated = gets.filter(\n')
sub('e2e/issue-page-threads.e2e.ts','''    expect(
      threadReads(
        reads.requests,
        new Set((await allPages(key))[0]?''','''    await cold.evaluate(async (paths) => { '''+ask+''' }, [`/api/v2/comments/${(await allPages(key))[0]?.rows[0]?.threadId}`]);
    expect(
      threadReads(
        reads.requests,
        new Set((await allPages(key))[0]?''')
P
git diff --stat
run control "$NONE"
