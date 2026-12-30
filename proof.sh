#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"
export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export PATH="$W:$PATH" TESTNATS_SERVER_2_15_4=$W/nats-server
cd packages/envoy; export GOFLAGS=-mod=readonly; go mod download 2>/dev/null
D=internal/cipher/natscallout; PK=$(sed -n 's/^package //p' $D/level_hub_test.go | head -1)
cat > $D/zz_control_test.go <<GO
package $PK

import (
	"net/url"
	"os"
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
	t.Logf("freed %s, client %s, wait %s", raw, conn.Status(), conn.Opts.ReconnectWait)
	other := exec.Command("nats-server", "-a", "127.0.0.1", "-p", u.Port())
	other.Stdout, other.Stderr = os.Stdout, os.Stderr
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
	t.Logf("freed %s, client %s, wait %s", raw, conn.Status(), conn.Opts.ReconnectWait)
	other := exec.Command("nats-server", "-a", "127.0.0.1", "-p", u.Port())
	other.Stdout, other.Stderr = os.Stdout, os.Stderr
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
for r in Control Repair; do echo "== $r"; timeout 100 /tmp/lvl.test -test.run "^TestZZ$r" -test.count=3 -test.v -test.timeout 90s > /tmp/one 2>&1; echo "exit $?"; grep -vE '^\s*$' /tmp/one | cut -c1-220 | head -60; done; echo "== end"
