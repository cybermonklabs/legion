package main

import (
	"context"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestNatsdProvisionsTheEnvoyStream(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "natsd")
	const provisioned = "natsd: provisioned " + bus.Stream

	t.Run("ready with the same stream as Provision", func(t *testing.T) {
		_, url := testnats.Start(t)
		want, err := testnatsstream.Provision([]string{url}, testnatsstream.Settings{
			Replicas: 1, Environment: testnats.SeedOnly(""),
		})
		require.NoError(t, err)

		proc := cmdtest.Start(t, "natsd", exec.Command(binary, "-p", "-1", "-sd", t.TempDir(), "-envoy-stream"))
		proc.WaitForOutput(t, provisioned)
		output := proc.Output.String()
		address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(output)
		require.Len(t, address, 2, "natsd output:\n%s", output)
		conn := testnats.Connect(t, "nats://"+address[1])
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		// Read once, with no wait for the stream to appear: the line promised it already exists.
		info, err := js.StreamInfo(bus.Stream)
		require.NoError(t, err)
		got := info.Config
		require.NotEmpty(t, got.Metadata[bus.StreamIDMetadataKey])
		for _, metadata := range []map[string]string{want.Metadata, got.Metadata} {
			maps.DeleteFunc(metadata, func(key, _ string) bool {
				return key == bus.StreamIDMetadataKey || strings.HasPrefix(key, "_nats.")
			})
		}
		require.Equal(t, want, got)
	})

	t.Run("refuses callout keys", func(t *testing.T) {
		proc := cmdtest.Start(t, "natsd with conflicting flags", exec.Command(binary,
			"-p", "-1", "-sd", t.TempDir(), "-envoy-stream", "-callout-keys", t.TempDir()))
		proc.WaitExit(t, "the conflicting flags")
		output := proc.Output.String()
		require.Equal(t, 1, proc.Cmd.ProcessState.ExitCode(), "%s", output)
		require.Contains(t, output, "-envoy-stream")
		require.Contains(t, output, "-callout-keys")
		require.NotContains(t, output, "Starting nats-server")
	})

	t.Run("a failed provision never reports success", func(t *testing.T) {
		proc := cmdtest.Start(t, "natsd whose bus requires a token", exec.Command(binary,
			"-p", "-1", "-sd", t.TempDir(), "-envoy-stream", "-auth", "test-token"))
		proc.WaitExit(t, "the provisioning client was refused")
		output := proc.Output.String()
		require.Equal(t, 1, proc.Cmd.ProcessState.ExitCode(), "%s", output)
		require.Contains(t, output, "natsd: provision "+bus.Stream+":")
		require.Contains(t, output, "Authorization Violation")
		require.NotContains(t, output, provisioned)
	})
}

// -callout-keys makes the auth callout's three keys once, writes each seed readable by its owner
// alone and the server's configuration beside them, and a restart on the same directory keeps the
// keys a running broker already read.
func TestCalloutKeysAreMadeOnceAndKeptAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	config, err := calloutConfig(dir)
	require.NoError(t, err)
	seeds := map[string]nkeys.PrefixByte{
		"service.seed": nkeys.PrefixByteUser,
		"issuer.seed":  nkeys.PrefixByteAccount,
		"xkey.seed":    nkeys.PrefixByteCurve,
	}
	first := map[string]string{}
	for name, prefix := range seeds {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		got, _, err := nkeys.DecodeSeed(raw)
		require.NoError(t, err, name)
		require.Equal(t, prefix, got, name)
		first[name] = string(raw)
	}
	text, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Contains(t, string(text), "auth_callout")

	again, err := calloutConfig(dir)
	require.NoError(t, err)
	require.Equal(t, config, again)
	for name := range seeds {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, first[name], string(raw), "%s changed across a restart", name)
	}

	require.NoError(t, os.Remove(filepath.Join(dir, "issuer.seed")))
	_, err = calloutConfig(dir)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "issuer.seed"), "the refusal names the missing seed: %v", err)
}

func TestCoreOnlyModeAndExistingJetStreamMode(t *testing.T) {
	t.Run("core pubsub without JetStream", func(t *testing.T) {
		srv, stop := startCommandServer(t, "-core-only")
		nc := commandClient(t, srv)
		defer stop()
		defer nc.Close()
		sub, err := nc.SubscribeSync("core.message")
		require.NoError(t, err)
		require.NoError(t, nc.FlushWithContext(testwait.Context(t)))
		require.NoError(t, nc.Publish("core.message", []byte("core payload")))
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		require.Equal(t, "core payload", string(msg.Data))
		js, err := nc.JetStream()
		require.NoError(t, err)
		_, err = js.AccountInfo(natsgo.Context(testwait.Context(t)))
		require.ErrorIs(t, err, natsgo.ErrJetStreamNotEnabled)
	})

	t.Run("default JetStream persists across restart", func(t *testing.T) {
		store := filepath.Join(t.TempDir(), "store")
		srv, stop := startCommandServer(t, "-store_dir", store)
		nc := commandClient(t, srv)
		js, err := nc.JetStream()
		require.NoError(t, err)
		_, err = js.AddStream(&natsgo.StreamConfig{
			Name:     "PERSISTED",
			Subjects: []string{"persisted.message"},
			Storage:  natsgo.FileStorage,
		}, natsgo.Context(testwait.Context(t)))
		require.NoError(t, err)
		ack, err := js.Publish("persisted.message", []byte("kept payload"), natsgo.Context(testwait.Context(t)))
		require.NoError(t, err)
		nc.Close()
		stop()

		restarted, stopAgain := startCommandServer(t, "-store_dir", store)
		again := commandClient(t, restarted)
		defer stopAgain()
		defer again.Close()
		js, err = again.JetStream()
		require.NoError(t, err)
		msg, err := js.GetMsg("PERSISTED", ack.Sequence, natsgo.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.Equal(t, "kept payload", string(msg.Data))
	})

	t.Run("owned claim directory", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("address ownership records are Linux-only")
		}
		dir := filepath.Join(t.TempDir(), "claims")
		srv, stop := startCommandServer(t, "-claim-dir", dir)
		host := srv.Addr().(*net.TCPAddr).IP.String()
		record := filepath.Join(dir, host)
		raw, err := os.ReadFile(record)
		require.NoError(t, err)
		require.Equal(t, strconv.Itoa(os.Getpid())+"\n", string(raw))
		info, err := os.Stat(dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
		stop()
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Empty(t, entries)
	})
}

func TestCoreOnlyRefusesCalloutKeys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	err := runWithContext(context.Background(), []string{"-core-only", "-callout-keys", dir}, nil)
	require.ErrorContains(t, err, "-core-only cannot be combined with -callout-keys")
	_, err = os.Stat(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCoreOnlyRefusesEnvoyStream(t *testing.T) {
	err := runWithContext(context.Background(), []string{"-core-only", "-envoy-stream"}, nil)
	require.ErrorContains(t, err, "-envoy-stream cannot be used with -core-only")
}

func startCommandServer(t *testing.T, args ...string) (*natsserver.Server, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	ready := make(chan *natsserver.Server, 1)
	done := make(chan error, 1)
	// Port -1 asks nats-server to bind an ephemeral port. Claims and stores are owned by this
	// test, including for the core-only server, so no start reads the shared claim directory.
	base := []string{"-p", "-1", "-store_dir", filepath.Join(t.TempDir(), "store"), "-claim-dir", filepath.Join(t.TempDir(), "claims")}
	go func() {
		done <- runWithContext(ctx, append(base, args...), func(srv *natsserver.Server) { ready <- srv })
		close(ready)
	}()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cancel()
			require.NoError(t, testwait.Receive(t, "natsd shutdown and claim release", done))
		}
	}
	t.Cleanup(stop)
	srv := testwait.Receive(t, "natsd accepts connections", ready)
	if srv == nil {
		stop()
		t.Fatal("natsd stopped before it accepted connections")
	}
	return srv, stop
}

func commandClient(t *testing.T, srv *natsserver.Server) *natsgo.Conn {
	t.Helper()
	nc, err := natsgo.Connect(srv.ClientURL(), natsgo.NoReconnect(), natsgo.Name(t.Name()))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}
