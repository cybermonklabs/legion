set -x
NEW=$PWD; OLD=$RT_SECOND_ROOT
for side in new; do
  [ $side = new ] && cd "$NEW" || cd "$OLD"
  /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2
  (cd packages/contracts && bun run gen:api) | tail -2
  cd packages/dispatch
  python3 -I - <<'P'
p="e2e/ask-card-quote.e2e.ts"
s=open(p).read()
a='''    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      content: "Unselected before.\\n\\nThe **ledger** moves first.\\n\\nUnselected after.",
      name: "Single quote boundary.md",'''
assert s.count(a)==1
s=s.replace(a,'''    page.on("response", (answer) => {
      if (answer.url().includes("/references?to=") && answer.url().includes("%23b-")) console.log(`BLOCKREAD ${answer.status()} ${test.info().repeatEachIndex}`);
    });
'''+a)
open(p,"w").write(s)
P
  unset DATABASE_URL
  export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
  bun run build:contracts | tail -1; bun run build:web:test | tail -1
  bunx playwright test --config e2e/playwright.config.ts --project=iphone --workers=8 --retries=0 --repeat-each=400 --reporter=list --output /work/out/$side ask-card-quote.e2e -g "both with empty paragraphs" > /tmp/$side.log 2>&1; echo "SIDE $side exit $?"
  grep -cE "^BLOCKREAD 404" /tmp/$side.log | sed "s/^/$side reads answered 404: /"
  grep -E "^BLOCKREAD" /tmp/$side.log | sort | uniq -c | awk '{k=$4; s[k]=s[k]" "$3"x"$1} END {for (k in s) c[s[k]]++; for (p in c) print "'$side' runs with reads" p ": " c[p]}'
  grep -E "^ +[0-9]+ (passed|failed|flaky)|✘" /tmp/$side.log | cut -c1-200 | tail -20 | sed "s/^/$side /"
done
