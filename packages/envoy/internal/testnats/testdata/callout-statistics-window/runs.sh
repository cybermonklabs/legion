#!/usr/bin/env bash
# runs.sh OUT N: runs, N times each in processes of their own (all at once, pinned to 48 CPUs):
# the committed forced-window test at the head; the callout row with the forced window and main's
# create (no check); the callout row with the forced window and the head's check. Writes each
# run's log to OUT and a tally of each test's verdicts to OUT/tally.txt.
set -u
out=$1 n=$2
w=/tmp/session-race.udeJgB/callout/window
mkdir -p "$out"
cd /mnt/nvme/sami/worktrees/legion/fix-callout-peer-placement/packages/envoy/internal/testnats || exit 99
callout=TestTheCalloutClusterSendsUnknownClientsToTheServiceFromEveryMember
window=TestAThreeCopyCreateAfterAMembersStatisticsWentMissingIsPlacedOnlyOnceAwaitReadyHasSeenThemBack
go_run() { # label bin test
  seq 1 "$n" | xargs -P "$n" -I{} sh -c 'taskset -c 188-235 "$1" -test.run "^$2\$" -test.count=1 -test.timeout=5m -test.v >"$3/$4.{}.log" 2>&1' _ "$2" "$3" "$out" "$1"
}
go_run window-head "$w/head.test" "$window"
go_run callout-forced-main "$w/forced-main.test" "$callout"
go_run callout-forced-head "$w/forced-fixed.test" "$callout"
{
  for label in window-head callout-forced-main callout-forced-head; do
    for verdict in PASS FAIL; do
      awk -v l="$label" -v v="--- $verdict: " 'index($0, v) {sub(/^ +/, ""); split($0, f, " "); n[f[3]]++} END {for (k in n) printf "%s %s %s: %d\n", l, v, k, n[k]}' "$out/$label".*.log
    done
    awk -v l="$label" 'index($0, "no suitable peers for placement") && /_test\.go:[0-9]+: / {sub(/^ +/, ""); n[$0]++} END {for (k in n) printf "%s refusal line x%d: %s\n", l, n[k], k}' "$out/$label".*.log
  done
} | sort >"$out/tally.txt"
cat "$out/tally.txt"
