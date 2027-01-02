set -eu
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
unset DATABASE_URL
out=/work/out/rec; mkdir -p "$out"
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/install.log" 2>&1
root=$PWD; cd packages/dispatch
say() { name=$1; shift; "$@" >"$out/$name.log" 2>&1 && echo "== $name: passes" || { echo "== $name: FAILS"; tail -15 "$out/$name.log"; }; grep -E "^\(fail\)|^ *[0-9]+ (pass|fail|passed|failed|flaky)|^    \[stub" "$out/$name.log" | sort -u | head -12 || true; }
say types bun run typecheck
say lint bun run lint:gate
say stub-contracts bun test e2e/stub
unit="web/src/api/issue-pages.test.ts web/src/api/issue-list-refresh.test.ts"
say unit bun run test:web $unit
for fault in named-older-answer-wins order-by-milliseconds done-window-gap; do
  python3 -I $root/scripts/scratch/faults.py $root $fault; git -C $root diff --stat | cat
  say "unit-with-$fault" bun run test:web $unit
  git -C $root checkout -q -- .
done
rows="the project List view roves with j/k and opens the focused row|a claimed List row and Board card open their issue by keyboard"
export DISPATCH_E2E_STUB_ONLY=1
say rows-new bun run e2e:stub --workers=10 --retries=0 --repeat-each=20 -g "$rows"
git -C $root checkout -q 0e43270af32015517739ec71e0cb3c96ff0be027 -- packages/dispatch/e2e/keyboard-issue.stub.e2e.ts packages/dispatch/e2e/agent-name.stub.e2e.ts
say rows-old-control bun run e2e:stub --workers=10 --retries=0 --repeat-each=20 -g "$rows"
grep -hoE "(PUT|GET) //stub[^ ]*" "$out/rows-old-control.log" "$out/rows-new.log" | sort | uniq -c | head
