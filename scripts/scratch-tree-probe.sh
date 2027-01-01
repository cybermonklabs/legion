#!/usr/bin/env bash
set -uo pipefail
repeats=${1:-40}
controls=${2:-5}
modes=${3:-main main-scroll fixed fixed-scroll}
root=$(pwd)
out=${RUNNER_TEMP:-/tmp}/tree-probe
mkdir -p "$out"
date -u +"probe start %FT%TZ"
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/install.log" 2>&1 || { tail -40 "$out/install.log"; exit 70; }
cd "$root/packages/dispatch" || exit 70
bun run build:contracts >"$out/contracts.log" 2>&1 || { tail -40 "$out/contracts.log"; exit 70; }
bun run build:web:test >"$out/web.log" 2>&1 || { tail -40 "$out/web.log"; exit 70; }
bunx playwright install chromium >"$out/browsers.log" 2>&1 || tail -20 "$out/browsers.log"
export DATABASE_URL=${LEGION_E2E_PG_DSN:?no LEGION_E2E_PG_DSN: the run has no PostgreSQL sidecar}
export TREE_PROBE_OUT=$out/probe.jsonl
: >"$TREE_PROBE_OUT"
for mode in $modes; do
  n=$repeats
  case $mode in *-scroll) n=$controls ;; esac
  date -u +"mode $mode x$n start %FT%TZ"
  TREE_PROBE=$mode bunx playwright test --config e2e/playwright.config.ts --project=chromium \
    e2e/conversation-tree-ask.e2e.ts -g "tree-ask-define at 390 px" \
    --repeat-each="$n" --retries=0 --workers=1 --reporter=line >"$out/$mode.log" 2>&1
  status=$?
  echo "mode $mode exit $status: $(grep -cE '"ok":true' <(grep "\"probe\":\"$mode\"" "$TREE_PROBE_OUT")) ok, $(grep -cE '"ok":false' <(grep "\"probe\":\"$mode\"" "$TREE_PROBE_OUT")) not ok of $n"
  grep -E "passed|failed|flaky|Error:" "$out/$mode.log" | tail -8
done
echo "=== probe rows"
cat "$TREE_PROBE_OUT"
date -u +"probe end %FT%TZ"
