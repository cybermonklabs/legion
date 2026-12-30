#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export PATH="$W:$PATH" TESTNATS_SERVER_2_15_4=$W/nats-server; cd packages/envoy; D=internal/cipher/natscallout
grep -c 'the hub to see its connection"' $D/level_hub_test.go
cat > $D/zz_two_test.go <<'G'
package natscallout

import (
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

type lateEnd struct {
	net.Conn
	by time.Duration
}

func (c lateEnd) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		time.Sleep(c.by)
	}
	return n, err
}

type lateDialer time.Duration

func (d lateDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return lateEnd{conn, time.Duration(d)}, nil
}

func two(t *testing.T, callback, end time.Duration, repaired bool) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub := newNATSHub(1, clock.Real())
	conn, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond), nats.SetCustomDialer(lateDialer(end)), following(hub), func(o *nats.Options) error {
		first := o.ConnectedCB
		o.ConnectedCB = func(c *nats.Conn) { time.Sleep(callback); first(c) }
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

const late = 400 * time.Millisecond

func TestZZOldNeither(t *testing.T)   { two(t, 0, 0, false) }
func TestZZOldCallback(t *testing.T)  { two(t, late, 0, false) }
func TestZZOldEnd(t *testing.T)       { two(t, 0, late, false) }
func TestZZOldBoth(t *testing.T)      { two(t, late, late, false) }
func TestZZRepairedBoth(t *testing.T) { two(t, late, late, true) }
G
go test -race -vet=off -tags testhooks -c -o /tmp/lvl.test ./$D && echo "built with race"; LOGIN=$(sed -n '/^LOGIN = \[/,/^\]/p' $D/BUILD.bazel | grep -oE '"Test[^"]+"' | tr -d '"' | paste -sd'|'); cd $D
for r in OldNeither OldCallback OldEnd OldBoth RepairedBoth; do timeout 300 /tmp/lvl.test -test.run "^TestZZ$r\$" -test.count=40 -test.parallel=8 -test.v > /tmp/two.$r 2>&1; echo "$r: pass $(grep -c -- '--- PASS' /tmp/two.$r) fail $(grep -c -- '--- FAIL' /tmp/two.$r) of 40"; grep -ohE 'STATE .*|panic.*|gave up.*' /tmp/two.$r | sort | uniq -c | sort -rn | head -3; done
echo "== the group at this head, 12 at a time, 25 rounds"; for i in $(seq 12); do ( for n in $(seq 25); do /tmp/lvl.test -test.run "^($LOGIN)\$" -test.parallel=4 > /tmp/g.$i.$n 2>&1; done ) & done; wait; echo "group runs $(ls /tmp/g.* | wc -l), failed $(grep -lE '^FAIL' /tmp/g.* | wc -l)"; grep -hE -- '^--- FAIL' /tmp/g.* | sed -E 's/ \(.*//' | sort | uniq -c | sort -rn | head -8; echo "the repaired test passed in $(grep -lE -- '^PASS' /tmp/g.* | wc -l) runs"; echo "== end"
