set -eu
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
unset DATABASE_URL
out=/work/out/rec
mkdir -p "$out"
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/install.log" 2>&1
cd packages/dispatch
if [ "$1" = replay ]; then
  for workers in 6 3; do
    DISPATCH_E2E_STUB_ONLY=1 bun run e2e:stub --workers=$workers --retries=0 >"$out/replay-$workers.log" 2>&1 && echo "replay $workers: 0" || echo "replay $workers: $?"
    tail -30 "$out/replay-$workers.log"
  done
  exit 0
fi
export DISPATCH_E2E_STUB_RECORDINGS="$out/recordings"
for turn in $(seq 1 12); do
  bun run e2e:stub:record --workers=1 --retries=0 -g "a fresh open starts on an empty query" >"$out/record-$turn.log" 2>&1 && echo "record $turn: 0" || echo "record $turn: $?"
  if grep -rql "q=astrolabe" "$out/recordings"; then echo "turn $turn holds the search"; break; fi
done
