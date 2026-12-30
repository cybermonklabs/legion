#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export PATH="$W:$PATH" TESTNATS_SERVER_2_15_4=$W/nats-server; cd packages/envoy; D=internal/cipher/natscallout
python3 - <<'P'
p='internal/cipher/natscallout/level_hub_test.go'; s=open(p).read()
a='nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour))\n'; assert s.count(a)==1; s=s.replace(a,'nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))\n')
a='	sub.Leave()\n	require.Zero(t, conn.NumSubscriptions())\n'; assert s.count(a)==1
s=s.replace(a,'	hub.mu.Lock(); up := hub.up; hub.mu.Unlock(); before := conn.Status()\n	sub.Leave()\n	require.Zero(t, conn.NumSubscriptions(), "STATE hub up %t, client %s before the leave and %s after it, reconnects %d", up, before, conn.Status(), conn.Stats().Reconnects)\n')
open(p,'w').write(s)
P
cat > $D/zz_late_test.go <<'G'
package natscallout

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

func late(t *testing.T, wait time.Duration, repaired bool) {
	server, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub := newNATSHub(1, clock.Real())
	conn, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(wait), following(hub), func(o *nats.Options) error {
		first := o.ConnectedCB
		o.ConnectedCB = func(c *nats.Conn) { time.Sleep(200 * time.Millisecond); first(c) }
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	hub.start(func() (*nats.Conn, error) { return conn, nil }, func(*nats.Msg) {})
	testwait.Receive(t, "the hub to take its connection", hub.dialled)
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	if repaired {
		testwait.Until(t, "the hub to see its connection", func() (bool, bool) { _, c, _ := hub.Connection(); return c, c })
	}
	server.Stop(t)
	testwait.Until(t, "the hub to see its connection lost", func() (bool, bool) { _, c, _ := hub.Connection(); return c, !c })
	hub.mu.Lock()
	up := hub.up
	hub.mu.Unlock()
	before := conn.Status()
	sub.Leave()
	if n := conn.NumSubscriptions(); n != 0 {
		t.Errorf("STATE %d left, hub up %t, client %s before and %s after, reconnects %d", n, up, before, conn.Status(), conn.Stats().Reconnects)
	}
}

func TestZZLateShort(t *testing.T)    { late(t, 10*time.Millisecond, false) }
func TestZZLateHour(t *testing.T)     { late(t, time.Hour, false) }
func TestZZLateRepaired(t *testing.T) { late(t, 10*time.Millisecond, true) }
G
go test -race -vet=off -tags testhooks -c -o /tmp/lvl.test ./$D && echo "built with race"; LOGIN=$(sed -n '/^LOGIN = \[/,/^\]/p' $D/BUILD.bazel | grep -oE '"Test[^"]+"' | tr -d '"' | paste -sd'|'); cd $D
for r in Short Hour Repaired; do timeout 400 /tmp/lvl.test -test.run "^TestZZLate$r\$" -test.count=200 -test.v > /tmp/late.$r 2>&1; echo "late callback, $r: pass $(grep -c -- '--- PASS' /tmp/late.$r) fail $(grep -c -- '--- FAIL' /tmp/late.$r) of 200"; grep -ohE 'STATE .*' /tmp/late.$r | sort | uniq -c | sort -rn | head -4; done
echo "== the unchanged test alone, 64 processes on 16 CPUs"; for i in $(seq 64); do ( for n in 1 2 3; do /tmp/lvl.test -test.run '^TestLoginLevelLoopLeavesAQueueWhileItsConnectionIsLost$' -test.count=60 > /tmp/s.$i.$n 2>&1; done ) & done; wait; echo "fails $(cat /tmp/s.* | grep -c -- '--- FAIL') of $((64*3*60))"; cat /tmp/s.* | grep -ohE 'STATE .*' | sort | uniq -c | sort -rn | head -6
echo "== the unchanged group, 40 at a time"; for i in $(seq 40); do ( for n in $(seq 10); do /tmp/lvl.test -test.run "^($LOGIN)\$" -test.parallel=8 > /tmp/g.$i.$n 2>&1; done ) & done; wait; echo "group runs $(ls /tmp/g.* | wc -l), failed $(grep -lE '^FAIL' /tmp/g.* | wc -l)"; grep -hE -- '^--- FAIL' /tmp/g.* | sed -E 's/ \(.*//' | sort | uniq -c | sort -rn | head -8; cat /tmp/g.* | grep -ohE 'STATE .*' | sort | uniq -c | sort -rn | head -6; echo "== end"
