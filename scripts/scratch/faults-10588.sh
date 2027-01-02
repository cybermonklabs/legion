set -eu
mkdir -p /work/out
/work/bin/rt-npm-cache bun install --frozen-lockfile >/work/out/install.log 2>&1
root=$PWD
cd packages/dispatch
bun run build:contracts >/work/out/contracts.log 2>&1 || { tail -20 /work/out/contracts.log; exit 1; }
tests="web/src/api/issue-pages.test.ts web/src/api/issue-list-refresh.test.ts web/src/features/project/issues-table-data.test.ts"
run() { bun run test:web $tests >/work/out/$1.log 2>&1 && echo "== $1: all pass" || echo "== $1: fails"; grep -E "^\(fail\)|^ *[0-9]+ (pass|fail)" /work/out/$1.log | sort -u || true; }
run none
for fault in named-older-answer-wins order-by-milliseconds done-window-gap; do
  python3 -I $root/scripts/scratch/faults.py $root $fault
  git -C $root diff --stat | cat
  run $fault
  git -C $root checkout -q -- .
done
