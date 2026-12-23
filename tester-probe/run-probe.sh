#!/usr/bin/env bash
# run-probe.sh <commit> <pr number> <label>: the tester's throwaway live probe of #12476's history
# read past GitHub's cap, at <commit>, in the scratch clone. Reads GitHub only; writes no Dispatch
# state. Prints the probe's report and compares the commit set it read with git's.
set -u
C=$1; N=$2; L=$3
D=$TMPDIR/tester-i8661; S=$D/src; O=$D/out; mkdir -p "$O"
cd "$S" && git -c advice.detachedHead=false checkout -q "$C" || exit 2
cp "$D/probe/zz_tester_live_probe_test.go" packages/envoy/internal/dispatch/delivery/
token=$(cd / && gh auth token) || exit 2
cd packages/envoy && TESTER_LIVE_PROBE_TOKEN=$token TESTER_LIVE_PROBE_PR=$N TESTER_LIVE_PROBE_OUT=$O/$L GOWORK=off GOMAXPROCS=2 \
  go test -count=1 -v -run '^TestTesterLiveProbeOfAHistoryPastGitHubsCap$' ./internal/dispatch/delivery/ > "$O/$L.gotest.log" 2>&1
echo "go test exit=$?" >> "$O/$L.gotest.log"
rm -f internal/dispatch/delivery/zz_tester_live_probe_test.go
grep -E '^\s*PROBE|^(--- |ok|FAIL|go test exit)' "$O/$L.gotest.log" | sed 's/^ *//'
