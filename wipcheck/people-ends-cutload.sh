#!/usr/bin/env bash
# people-ends-cutload.sh [BASE]: the two cut tests three times beside busy processors, on the tree or on BASE; a refused sign-in names the broker's decisions
set -uo pipefail
if [ -n "${1:-}" ]; then
  git cat-file -e "$1^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$1"
  git checkout -q --detach "$1" || { echo CUTLOAD_NO_BASE; exit 1; }
fi
echo "CUTLOAD_HEAD $(git rev-parse HEAD)"
sed -i 's|t.Fatalf("%s was refused at the hub: %v", p.name, err)|t.Fatalf("%s was refused at the hub: %v; decisions %v", p.name, err, scrapeMetric(t, p.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total"))|' packages/envoy/cmd/cipherd/session_paths_live_test.go
go -C packages/envoy test -tags testhooks -c -o /tmp/cut.test ./cmd/cipherd || exit 1
pids=(); for _ in $(seq "${BURNERS:-24}"); do (while :; do :; done) & pids+=($!); done
(cd packages/envoy/cmd/cipherd && /tmp/cut.test -test.count=3 -test.timeout 15m -test.run 'TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut' 2>&1) | grep -E '^\s*--- FAIL|^(ok|FAIL|PASS)|was refused at the hub|signs in again|_test\.go:[0-9]+: .*(want|gave up)' | cut -c1-900
rc=${PIPESTATUS[0]}; kill "${pids[@]}"; echo "CUTLOAD_EXIT $rc"; exit "$rc"
