set -uo pipefail
mkdir -p /work/rows; fail=0
step() { local n=$1; shift; "$@" >"/work/rows/$n.log" 2>&1; local c=$?; echo "== $n exit $c"; [ $c = 0 ] || { fail=1; grep -E '^\(fail\)|^--- FAIL|error|✖|×' "/work/rows/$n.log" | head -40; tail -25 "/work/rows/$n.log"; }; }
step install /work/bin/rt-npm-cache bun install --frozen-lockfile
step typecheck bun run --cwd packages/proof-editor typecheck
step gencheck bun run --cwd packages/envoy/internal/dispatch/pmdoc/gen check
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/proof-editor/src/mark-edge-spaces.ts packages/proof-editor/src/proof-mark-writer.ts packages/proof-editor/src/typed-block-fence.ts packages/proof-editor/src/hard-break-before-html.ts packages/proof-editor/src/lib-remark-directive-plugin.ts packages/proof-editor/tests/mark-edge-spaces.test.ts packages/proof-editor/tests/typed-block-fence.test.ts packages/proof-editor/tests/linked-image.test.ts packages/proof-editor/tests/span-escape.test.ts packages/proof-editor/tests/whole-text-input.test.ts
step uncomment go -C tools/uncomment test ./...
step gotests go -C packages/envoy test -tags testhooks ./internal/dispatch/pmdoc/...
step suite bun run --cwd packages/proof-editor test
grep -E '^ *[0-9]+ (pass|fail|skip)|^Ran ' /work/rows/suite.log | tail -4
step dispatchtypes bun run --cwd packages/dispatch typecheck
step dispatchsuite bun run --cwd packages/dispatch test
grep -E '^ *[0-9]+ (pass|fail|skip)|^Ran |Tests |Test Files' /work/rows/dispatchsuite.log | tail -6
exit $fail
