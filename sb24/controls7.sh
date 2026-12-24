#!/usr/bin/env bash
set -u
ws=/legion/workspaces/cybermonklabs/legion/infra-8862
pkg=$ws/packages/daemon/internal/daemon
d=/legion/scratch/tmp/sb24/ctl7
rm -rf "$d"; mkdir -p "$d"
export GOFLAGS=-p=2 LEGION_TEST_NATS_URL=nats://127.0.0.1:14322 LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:18322
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"

summary() { grep -E -- '^\s*--- (FAIL|PASS)|_test.go:[0-9]+:|panic|^(ok|FAIL)\s|build failed' "$1" | cut -c1-300 | head -24; }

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

hold='^TestPodUpdateACacheHoldDecidesNothingUntilItClears$'
mutate decidefirst podupdate.go "$hold" \
  $'\tallHeads := clock.needsAllHeads(pod)\n\tif hold.holds() {' $'\tallHeads := clock.needsAllHeads(pod)\n\ts.logPodReplacementDecision(ctx, replace, told, clock)\n\tif hold.holds() {'
mutate slowbounds podupdate.go '^(TestPodUpdateADecisionComesWithinTwoMinutesOfTheCacheClearing)$' \
  'bound := s.plan.orphanSweep / 6' 'bound := s.plan.orphanSweep' \
  'podUpdateCacheTimer, s.plan.orphanSweep/4,' 'podUpdateCacheTimer, s.plan.orphanSweep,'
mutate probedecides podupdate.go '^TestPodUpdateAProbeUnderAColdCacheKeepsThePodItsReadCannotClear$' \
  $'\tstarted := time.Now().UTC()\n\tif hold.wait != nil {' $'\tstarted := time.Now().UTC()\n\ts.logPodReplacementDecision(ctx, replace, told, clock)\n\tif hold.wait != nil {'
mutate errorclean podupdate.go '^TestPodUpdateAProbeUnderAColdCacheKeepsThePodItsReadCannotClear$' \
  $'\t\t\tread.origin = replace.origin\n\t\t\toutcome := "cache-wait"' $'\t\t\tread.origin, read.err = replace.origin, nil\n\t\t\toutcome := "cache-wait"'
mutate nocancel podupdate.go '^TestPodUpdateAProbeThatSeesTheCacheReadyDropsItsReadAndTheNextWalkDecidesAtOnce$' \
  'if hold = s.replacementCache(ctx, replace); hold.holds() {' 'if s.replacementCache(ctx, replace); true {'
mutate norewalk podupdatescheduling.go '^TestPodUpdateAProbeThatSeesTheCacheReadyDropsItsReadAndTheNextWalkDecidesAtOnce$' \
  $'\t\tif again {\n\t\t\taskForWalk(rewalk)\n\t\t}' $'\t\t_ = again'
mutate nojoin podupdatescheduling.go '^TestPodUpdateARoleStartedInTheRoundsPodIsAskedWithinTwoMinutes$' \
  's.postRoundOpen(issue, joiningClaims(group, round),' 's.postRoundOpen(issue, nil,'
mutate membersend podupdate.go '^TestPodUpdateAJoinNeverReopensAnEndedRound$' \
  'if c := m.View().Claim; c.Issue == issue && c.State != supervise.StateRetired {' 'if c := m.View().Claim; c.Issue == issue && c.State != supervise.StateRetired && memberOf(c, round) {'
echo CONTROLS_DONE
