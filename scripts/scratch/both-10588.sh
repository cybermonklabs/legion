set -eu
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
unset DATABASE_URL
out=/work/out/rec; mkdir -p "$out"
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/install.log" 2>&1
cd packages/dispatch
bun run typecheck >"$out/types.log" 2>&1 && echo "types: 0" || { echo "types: $?"; tail -30 "$out/types.log"; }
case $1 in
record)
  DISPATCH_E2E_STUB_RECORDINGS="$out/recordings" bun run e2e:stub:record --workers=6 --retries=1 >"$out/record.log" 2>&1 && echo "record: 0" || echo "record: $?"
  tail -40 "$out/record.log"; find "$out/recordings" -name '*.har' | wc -l
  DISPATCH_E2E_STUB_RECORDINGS="$out/recordings" DISPATCH_E2E_STUB_ONLY=1 bun run e2e:stub --workers=6 --retries=0 >"$out/replay.log" 2>&1 && echo "replay: 0" || echo "replay: $?"
  tail -50 "$out/replay.log" ;;
replay)
  for workers in 6 3; do DISPATCH_E2E_STUB_ONLY=1 bun run e2e:stub --workers=$workers --retries=0 >"$out/replay-$workers.log" 2>&1 && echo "replay $workers: 0" || echo "replay $workers: $?"; tail -30 "$out/replay-$workers.log"; done ;;
esac
