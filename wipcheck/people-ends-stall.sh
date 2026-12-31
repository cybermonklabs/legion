#!/usr/bin/env bash
# people-ends-stall.sh BASE: a first sign-in whose end cannot be read for a second, on the tree and then on BASE
set -uo pipefail
F=packages/envoy/cmd/cipherd
try() {
  cat > $F/stall_ends_test.go <<'G'
//go:build unix

package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func stallTheEnds(t *testing.T, databaseURL string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(context.Background(), `begin; lock table nats_ended in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(time.Second)
		_ = conn.Close(context.Background())
	}()
}
G
  python3 - <<'X'
p='packages/envoy/cmd/cipherd/session_paths_live_test.go'
s=open(p).read()
a='	var conn *nats.Conn\n	testwait.WithinPolling('; assert s.count(a)==1
s=s.replace(a,'	stallTheEnds(t, p.databaseURL)\n'+a)
b='t.Fatalf("%s was refused at the hub: %v", p.name, err)'; assert s.count(b)==1
s=s.replace(b,'t.Fatalf("%s was refused at the hub: %v; decisions %v", p.name, err, scrapeMetric(t, p.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total"))')
open(p,'w').write(s)
X
  echo "STALL_HEAD $1 $(git rev-parse HEAD)"
  go -C packages/envoy test -tags testhooks -count=1 -v -timeout 5m -run 'TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds/a-changed-path/tcp' ./cmd/cipherd 2>&1 | grep -E '^\s*--- |^ok|^FAIL|was refused at the hub|signs in again|\.go:[0-9]+:[0-9]+:' | cut -c1-900
  echo "STALL_EXIT $1 ${PIPESTATUS[0]}"
}
try tree
git cat-file -e "$1^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$1"
git checkout -q -f --detach "$1" || { echo STALL_NO_BASE; exit 1; }
try base
