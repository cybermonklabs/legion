#!/usr/bin/env bash
set -euo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
cd packages/claude-envoy
bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/agent-stream-work.test.ts -t '^a watched (Claude Code|Codex) fork states its sources'
bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/transcript-sources-codex.test.ts -t '^a Codex pod speaks for the rollout'
bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-thinking-frames.test.ts
bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-conversation-kinds.test.ts
cd ../pi-envoy
bun test --timeout=50000 src/transcript-sources.test.ts -t '^(a read that began before the host wrote the plan|an unreadable chain is searched at three registrations|a session that an import made is read once)'
