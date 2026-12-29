#!/usr/bin/env bash
set -euo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
cd packages/claude-envoy
UPDATE_CLAUDE_FRAMES=1 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-thinking-frames.test.ts
UPDATE_CODEX_FRAMES=1 bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-conversation-kinds.test.ts
bunx --no-install biome format --write tests/fixtures/claude/thinking-summaries.frames.json tests/fixtures/codex/conversation-kinds.frames.json
mkdir -p /work/out/source-work-frames
cp tests/fixtures/claude/thinking-summaries.frames.json /work/out/source-work-frames/thinking-summaries.frames.json
cp tests/fixtures/codex/conversation-kinds.frames.json /work/out/source-work-frames/conversation-kinds.frames.json
cd "$root"
git diff --binary -- packages/claude-envoy/tests/fixtures/claude/thinking-summaries.frames.json packages/claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json > /work/out/source-work-frames/generated.patch
