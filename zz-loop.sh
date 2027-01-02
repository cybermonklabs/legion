/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-60
(cd packages/contracts && bun run gen:api 2>&1 | tail -1)
for p in contracts envoy-client pi-envoy claude-envoy pi-shared pi-legion dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsgo $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
(cd packages/claude-envoy; bun test --timeout=60000 src/shell-entrypoint-runner.test.ts src/shell-entrypoint-replay.test.ts tests/codex-shared-server.test.ts tests/codex-record-delivery.test.ts > /tmp/t 2>&1; echo "claude $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' /tmp/t | sort | uniq -c | head -20)
(cd packages/pi-envoy; bun test --timeout=60000 extensions/admission-socket.test.ts src/card-wake.test.ts > /tmp/t 2>&1; echo "pi $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' /tmp/t | sort | uniq -c | head -20)
echo ENDCFIN
