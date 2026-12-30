#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; cd packages/envoy; T=internal/cipher/natscallout/level_hub_test.go
python3 - <<'P'
p='internal/cipher/natscallout/level_hub_test.go'; s=open(p).read()
a='	sub.Leave()\n	require.Zero(t, conn.NumSubscriptions())\n'; assert s.count(a)==1
s=s.replace(a,'	sub.Leave()\n	require.Zero(t, conn.NumSubscriptions(), "stopped %s, now %s %s, server %s, reconnects %d", url, conn.Status(), conn.ConnectedUrl(), conn.ConnectedServerId(), conn.Stats().Reconnects)\n')
open(p,'w').write(s)
P
go test -vet=off -c -o $TMPDIR/a.test ./internal/cipher/natscallout || exit 2
sed -i 's/func(\*nats.Msg) {}, url, nats.MaxReconnects(-1), nats.ReconnectWait(10\*time.Millisecond))/func(*nats.Msg) {}, url, nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour))/' $T; git diff --stat -- $T | tail -1
go test -vet=off -c -o $TMPDIR/b.test ./internal/cipher/natscallout || exit 2
W=$(mktemp -d); go build -o $W/nats-server github.com/nats-io/nats-server/v2; export TESTNATS_SERVER_2_15_4=$W/nats-server
cat > $TMPDIR/force_test.go <<'G'
package natscallout

import (
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/stretchr/testify/require"
	"github.com/sjawhar/envoy/internal/testwait"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

func forced(t *testing.T, wait time.Duration) {
	server, raw := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub, conn := hubOver(t, 1, func(*nats.Msg) {}, raw, nats.MaxReconnects(-1), nats.ReconnectWait(wait))
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	server.Stop(t)
	u, err := url.Parse(raw)
	require.NoError(t, err)
	addr, err := net.ResolveTCPAddr("tcp", u.Host)
	require.NoError(t, err)
	other, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: addr.Port, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	go other.Start()
	defer other.Shutdown()
	time.Sleep(wait % time.Second)
	testwait.Until(t, "the hub to see its connection lost", func() (bool, bool) { _, c, _ := hub.Connection(); return c, !c || time.Now().UnixNano()%7 == 0 })
	sub.Leave()
	if n := conn.NumSubscriptions(); n != 0 {
		t.Errorf("%d subscriptions left, now %s", n, conn.Status())
	}
}

func TestForcedShort(t *testing.T) { for range 40 { t.Run("", func(t *testing.T) { forced(t, 10*time.Millisecond) }) } }
func TestForcedLong(t *testing.T)  { for range 40 { t.Run("", func(t *testing.T) { forced(t, time.Hour) }) } }
G
cp $TMPDIR/force_test.go internal/cipher/natscallout/force_test.go
echo "== forced: another server takes the port"; go test -vet=off -count=1 -timeout 600s ./internal/cipher/natscallout -run 'TestForced' -v 2>&1 | grep -aE '^--- |^(ok|FAIL)|subscriptions left' | sort | uniq -c | cut -c1-200 | head; rm internal/cipher/natscallout/force_test.go
R='^(TestLoginLevel|TestLoginSize)'
for w in a b a b; do echo "== $w: the whole group, 60 times"; (cd internal/cipher/natscallout && BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" timeout 900 $TMPDIR/$w.test -test.run "$R" -test.count=60 -test.parallel 64 -test.timeout 850s 2>&1) > $TMPDIR/$w.log; grep -aE '^--- FAIL|^(ok|PASS|FAIL|panic)' $TMPDIR/$w.log | sort | uniq -c | head -8; grep -aE 'Messages:.*stopped|stopped nats' -A1 $TMPDIR/$w.log | cut -c1-260 | head -6; done; echo "== end"
