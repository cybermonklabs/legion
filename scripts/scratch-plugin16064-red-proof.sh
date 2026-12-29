#!/usr/bin/env bash
set -euo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
cd packages/claude-envoy
log="$RUNNER_TEMP/equal-start-red.log"
set +e
bun test --timeout=60000 --preload @legion/test-fixtures/our-deadline tests/transcript-sources.test.ts -t 'an equal start syncs an entry' > "$log" 2>&1
status=$?
set -e
cat "$log"
if [ "$status" -eq 0 ]; then
  echo 'Equal-start negative control failed: the pre-repair implementation passed.' >&2
  exit 1
fi
if ! grep -q 'Expected: false' "$log" || ! grep -q 'Received: true' "$log"; then
  echo 'Equal-start proof failed before the expected early transcript-write assertion.' >&2
  exit 1
fi
printf 'EQUAL_START_EARLY_WORDS_OBSERVED exit=%s\n' "$status"
bun test --timeout=60000 --preload @legion/test-fixtures/our-deadline tests/agent-stream-control.test.ts -t 'a message that is let go as its session moves'
