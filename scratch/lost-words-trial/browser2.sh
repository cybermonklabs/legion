set -uo pipefail
mkdir -p /work/proof /work/tmp; export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin; P=/work/proof
step() { n=$1; shift; "$@" > $P/$n.log 2>&1; rc=$?; echo "== $n rc=$rc"; [ $rc = 0 ] || grep -avE 'waiting|startup phase|ExperimentalWarning|trace-warnings' $P/$n.log | tail -n "${LINES_ON_FAILURE:-40}"; }
step install /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
step gen-api bun packages/contracts/scripts/gen-api.ts
F=$(git diff --name-only 7afa4bbe1002 HEAD | grep -E '\.(ts|tsx)$' | grep -v '^scratch/')
step biome bunx biome check --error-on-warnings $F
(cd packages/dispatch && step contracts bun run build:contracts)
e2e() { (cd packages/dispatch && step "web-$1" bun run build:web:test
   LINES_ON_FAILURE=90 step "two-$1" bun run e2e:multiprocess:run --workers=1 --retries=0 '/lost-words\.multiprocess\.e2e\.ts$')
  grep -aE '✓|✘|passed|failed' $P/two-$1.log | cut -c1-240 | sort -u; }
e2e clean
S=packages/proof-editor/src
sed -i 's/return (client, clock) => !inRanges(named, client, clock);/return (client, clock) => inRanges(named, client, clock);/' $S/lost-words.ts; git diff --stat; e2e rule-reversed | grep -aE '✓|✘|==|passed|failed'; git checkout -q -- $S
sed -i 's/lostWords?.rowsRestored(/((_rows: unknown) => {})(/' $S/pending-sync.ts; git diff --stat; e2e rows-not-read | grep -aE '✓|✘|==|passed|failed'; git checkout -q -- $S
