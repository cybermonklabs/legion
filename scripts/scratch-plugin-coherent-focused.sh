#!/usr/bin/env bash
set -euo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
(
  cd packages/pi-shared
  bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline src/agent-stream-sources.test.ts src/agent-stream-work.test.ts
)
(
  cd packages/claude-envoy
  bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/agent-stream-work.test.ts
  bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/transcript-sources.test.ts -t datasync
  bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/agent-stream-control.test.ts -t 'a message that is let go as its session moves'
)
