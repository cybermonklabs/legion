set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2
(cd packages/contracts && bun run gen:api) | tail -2
cd packages/dispatch
(bun run build:contracts && bun run build:web:test) | tail -2
F=e2e/shell.stub.e2e.ts
run() { DISPATCH_E2E_STUB_ONLY=1 bun run e2e:stub --workers=6 --retries=0 --reporter=list "$@"; }
run --repeat-each=5 shell.stub; echo "SHELL file exit $?"
cp $F /tmp/shell.keep
python3 -I - <<'P'
p='e2e/shell.stub.e2e.ts'; s=open(p).read()
a='  expect(counts).toEqual({ documents: 2, entryRequests: 2 });\n'
i=s.index('test("a page whose entry chunk is missing once reloads'); j=s.index(a,i)
s=s[:j]+'  await sleep(2_000);\n'+s[j:]
open(p,'w').write(s)
P
git diff --stat
run --repeat-each=5 shell.stub -g "entry chunk is missing once reloads"; echo "SHELL late-read exit $?"
python3 -I - <<'P'
p='e2e/shell.stub.e2e.ts'; s=open(p).read()
e='''  {
    project: "stub",
    request: "GET //stub/api/v2/issues/CORE-3/subscribers?limit=200&offset=0&sort=session_id",
    row: "a page whose entry chunk is missing once reloads and renders the app",
  },
'''
assert s.count(e)==1; open(p,'w').write(s.replace(e,''))
P
run --repeat-each=5 shell.stub -g "entry chunk is missing once reloads"; echo "SHELL control exit $?"
cp /tmp/shell.keep $F; git status --short | head
