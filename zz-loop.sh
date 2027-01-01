[ -d node_modules ] || bun install --frozen-lockfile 2>&1 | tail -2
bunx biome check --diagnostic-level=warn packages/claude-envoy/src/claude-record-delivery.ts packages/claude-envoy/tests/saved-answer.test.ts 2>&1 | tail -30
bunx biome check --write packages/claude-envoy/src/claude-record-delivery.ts packages/claude-envoy/tests/saved-answer.test.ts > /dev/null 2>&1
ls packages/contracts/dist >/dev/null 2>&1 || (cd packages/contracts && bun run build 2>&1 | tail -3)
(cd packages/claude-envoy && bun run typecheck 2>&1 | tail -15; echo "types $?")
(cd packages/claude-envoy && bun test > /tmp/b.txt 2>&1; echo "bun exit $?"; grep -E '^\(fail\)|^ *[0-9]+ (pass|fail)' /tmp/b.txt | head -60)
echo DIFF; git diff -- packages/claude-envoy | gzip -c | base64 -w 1000; echo DIFFEND
