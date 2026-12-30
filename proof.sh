#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"
export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export PATH="$W:$PATH" TESTNATS_SERVER_2_15_4=$W/nats-server
cd packages/envoy; export GOFLAGS=-mod=readonly; go mod download 2>/dev/null
D=internal/cipher/natscallout; PK=$(sed -n 's/^package //p' $D/level_hub_test.go | head -1)
cat > $D/zz_control_test.go <<GO
package $PK

import (
	"net/url"
	"os/exec"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

func TestZZControlAnotherServerTakesTheFreedPort(t *testing.T) {
	server, raw := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub, conn := hubOver(t, 1, func(*nats.Msg) {}, raw, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	server.Stop(t)
	testwait.Until(t, "the hub to see its connection lost", func() (bool, bool) {
		_, connected, _ := hub.Connection()
		return connected, !connected
	})
	u, err := url.Parse(raw)
	require.NoError(t, err)
	other := exec.Command("nats-server", "-a", "127.0.0.1", "-p", u.Port())
	require.NoError(t, other.Start())
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	testwait.Until(t, "the client to reach the other server", func() (bool, bool) { return true, conn.IsConnected() })
	sub.Leave()
	require.Zero(t, conn.NumSubscriptions())
}

func TestZZRepairLeavesTheOtherServerAlone(t *testing.T) {
	server, raw := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub, conn := hubOver(t, 1, func(*nats.Msg) {}, raw, nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour))
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	server.Stop(t)
	testwait.Until(t, "the hub to see its connection lost", func() (bool, bool) {
		_, connected, _ := hub.Connection()
		return connected, !connected
	})
	u, err := url.Parse(raw)
	require.NoError(t, err)
	other := exec.Command("nats-server", "-a", "127.0.0.1", "-p", u.Port())
	require.NoError(t, other.Start())
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	probe := testwait.Until(t, "the other server to answer", func() (*nats.Conn, bool) {
		c, err := nats.Connect(raw)
		return c, err == nil
	})
	defer probe.Close()
	time.Sleep(time.Second)
	require.False(t, conn.IsConnected())
	sub.Leave()
	require.Zero(t, conn.NumSubscriptions())
}
GO
which nats-server
go test -race -vet=off -tags testhooks -c -o /tmp/lvl.test ./$D && echo "built main with race"
LOGIN=$(sed -n '/^LOGIN = \[/,/^\]/p' $D/BUILD.bazel | grep -oE '"Test[^"]+"' | tr -d '"' | paste -sd'|')
cd $D; echo "group of $(echo "$LOGIN" | tr '|' '\n' | wc -l) tests"
/tmp/lvl.test -test.run '^TestZZControl' -test.count=20 > /tmp/ctl 2>&1; echo "control: fails $(grep -c -- '--- FAIL' /tmp/ctl) of 20"; grep -hE "zz_control_test.go:[0-9]+:|Error: |executable" /tmp/ctl | sed -E 's/^\s+//' | sort | uniq -c | sort -rn | head -5
/tmp/lvl.test -test.run '^TestZZRepair' -test.count=20 -test.v > /tmp/rep 2>&1; echo "repair: passes $(grep -c -- '--- PASS' /tmp/rep) fails $(grep -c -- '--- FAIL' /tmp/rep) of 20"
for i in $(seq 1 12); do ( for n in $(seq 1 25); do /tmp/lvl.test -test.run "^($LOGIN)\$" -test.parallel=4 > "/tmp/g.$i.$n" 2>&1 || true; done ) & done; wait
echo "group runs $(ls /tmp/g.* | wc -l), failed $(grep -lE '^FAIL' /tmp/g.* | wc -l)"; grep -hE -- '^--- FAIL' /tmp/g.* | sed -E 's/ \(.*//' | sort | uniq -c | sort -rn | head
grep -hE -A3 "level_hub_test.go:[0-9]+:" /tmp/g.* | grep -E "level_hub_test.go|Error: " | sed -E 's/^\s+//' | sort | uniq -c | sort -rn | head -8
cd ../../..; echo "== the tests of the other commits"; go test -vet=off -count=1 ./natsgrant ./consumernames ./listenerwire/... ./natslevel 2>&1 | grep -aE "^(ok|FAIL|---)" | cut -c1-160; (cd infra && go test -vet=off -count=1 ./core ./gcp 2>&1) | grep -aE "^(ok|FAIL|---)" | cut -c1-160; echo "== vet"; go vet ./internal/cipher/natscallout ./natsgrant 2>&1 | tail -3; echo "== end"
