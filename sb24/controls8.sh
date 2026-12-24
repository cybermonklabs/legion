#!/usr/bin/env bash
set -u
ws=/legion/workspaces/cybermonklabs/legion/infra-8862
pkg=$ws/packages/daemon/internal/daemon
d=/legion/scratch/tmp/sb24/ctl8
rm -rf "$d"; mkdir -p "$d"
export GOFLAGS=-p=2 GOGC=40 LEGION_TEST_NATS_URL=nats://127.0.0.1:14322 LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:18322
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"

summary() { grep -E -- '^\s*--- (FAIL|PASS)|_test.go:[0-9]+:|panic:|^(ok|FAIL)\s|build failed' "$1" | cut -c1-300 | head -24; }

mutate() {
  name=$1; file=$2; rows=$3; shift 3
  mkdir -p "$d/$name"
  if ! python3 - "$pkg/$file" "$d/$name/$file" "$@" <<'EOF'
import sys, pathlib
s = pathlib.Path(sys.argv[1]).read_text()
pairs = sys.argv[3:]
for old, new in zip(pairs[::2], pairs[1::2]):
    n = s.count(old)
    if n != 1:
        sys.exit(f'anchor count {n}: {old[:70]!r}')
    s = s.replace(old, new)
pathlib.Path(sys.argv[2]).write_text(s)
EOF
  then echo "mutant $name not applied"; return; fi
  printf '{"Replace":{"%s":"%s"}}' "$pkg/$file" "$d/$name/$file" > "$d/$name/overlay.json"
  echo "== mutant: $name"
  go -C "$ws/packages/daemon" test -overlay "$d/$name/overlay.json" ./internal/daemon -count=1 -timeout 20m -run "$rows" -v > "$d/$name.log" 2>&1
  echo "exit=$?"; summary "$d/$name.log"
}

timing='^TestPodUpdateADecisionComesWithinTwoMinutesOfTheCacheClearing$'
mutate stalerecheck podupdate.go "$timing/^through_a_probe_whose_read_ends_after_the_cache_clears\$" \
  $'\t\t\tif hold = s.replacementCache(ctx, replace); !hold.holds() {\n\t\t\t\ts.logPodOperation(replace, started, "", "cancelled", nil)\n\t\t\t\treturn true\n\t\t\t}\n\t\t\ts.logCacheHold(replace, hold)' \
  $'\t\t\ts.logCacheHold(replace, hold)'
mutate unconditionalwalk podupdate.go '^TestPodUpdateAProbeWhoseReadEndsUnderAColdCacheAsksForNoWalk$' \
  $'s.logPodOperation(replace, started, "", "cache-wait", nil)\n\t\t\treturn false' \
  $'s.logPodOperation(replace, started, "", "cache-wait", nil)\n\t\t\treturn true'
mutate nowalkask podupdate.go '^TestPodUpdateARoleStartedInTheRoundsPodIsAskedWithinTwoMinutes$' \
  $'\t\tif open := openPodRound(group); open != "" {\n\t\t\ts.askOpenRound(ctx, issue, s.noticeGroup(group), open, clock)\n\t\t}\n' '' \
  $'\t\t\ts.askOpenRound(ctx, issue, told, open, clock)\n\t\t}\n\t\treturn nil' $'\t\t}\n\t\treturn nil' \
  $'\t\t\ts.askOpenRound(ctx, issue, told, open, clock)\n\t\t\treturn replace' $'\t\t\treturn replace'
mutate keptalways podupdate.go '^TestPodUpdateAProbeWhoseKeepIsNotRecordedLeavesTheRoundOpen$' \
  $'func podKeptOutcome(err error) string {\n\tif err != nil {' $'func podKeptOutcome(err error) string {\n\tif false {'
mutate noctxline podupdate.go '^TestPodUpdateAProbeWhoseContextEndsLogsItsOperation$' \
  $'\t\t\twatch.Stop()\n\t\t\ts.logPodOperation(replace, started, "", "error", ctx.Err())\n' $'\t\t\twatch.Stop()\n' \
  $'\t\t\tif ctx.Err() != nil {\n\t\t\t\ts.logPodOperation(replace, started, "", "error", ctx.Err())\n' $'\t\t\tif ctx.Err() != nil {\n'
mutate tellatstart podupdate.go '^TestPodUpdateAProbeTellsTheControllerOnceTheBoundPassesUnderItsHold$' \
  $'\t\t\ttellOnce(hold, fresh)\n\t\t\ts.logPodOperation(replace, started, "", "cache-wait", nil)' $'\t\t\ts.logPodOperation(replace, started, "", "cache-wait", nil)' \
  $'\t\t\ttellOnce(hold, fresh)\n\t\t}\n\t}\n}' $'\t\t\t_ = fresh\n\t\t}\n\t}\n}'
mutate livebound30 podupdate.go "$timing" \
  'bound := s.plan.orphanSweep / 6' 'bound := s.plan.orphanSweep / 2'
mutate sharedread podupdate.go '^TestPodUpdateAProbesCacheWatchReadsTheStoreWhileItsReadHoldsAConnection$' \
  'reading, cancel := context.WithCancel(pg.Worker(ctx, pg.ClassSupervise))' $'reading, cancel := context.WithCancel(ctx)\n\t_ = pg.ClassSupervise'
echo CONTROLS_DONE
