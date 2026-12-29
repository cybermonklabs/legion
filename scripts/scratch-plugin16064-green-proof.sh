#!/usr/bin/env bash
set -euo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
cd packages/claude-envoy
bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/transcript-sources.test.ts -t 'equal start syncs|a start waits for its|a source-file datasync failure'
bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/agent-stream-control.test.ts -t 'a message that is let go as its session moves'
