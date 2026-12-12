package main

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testnatsstream"
)

// -ci-evidence makes the CI evidence bucket before natsd serves: its row (cistore.EvidenceBucketConfig)
// with only the copies and the byte limit reduced, which the listener's readiness comparison takes
// (cistore.EvidenceBucketReady), and logs "ci evidence provisioned", the line e2e-local.sh waits
// for. A start again on the same store finds the bucket as it is, and a start without the flag, as
// e2e-refill.sh's starts are, makes none. -ci-evidence-at makes the same bucket on a server already
// running, as packages/daemon's tests need, and serves nothing.
func TestTheCIEvidenceFlagProvisionsABucketTheReadinessComparisonTakes(t *testing.T) {
	dir := t.TempDir()
	store, logFile := filepath.Join(dir, "store"), filepath.Join(dir, "nats.log")
	evidence := func(srv *natsserver.Server) (jetstream.StreamConfig, error) {
		conn, err := nats.Connect(srv.ClientURL())
		require.NoError(t, err)
		defer conn.Close()
		js, err := jetstream.New(conn)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stream, err := js.Stream(ctx, "KV_"+cievidence.EvidenceBucketName)
		if err != nil {
			return jetstream.StreamConfig{}, err
		}
		return stream.CachedInfo().Config, nil
	}
	// stop shuts srv down and then releases the claim on its address, as run does.
	stop := func(srv *natsserver.Server, release func()) {
		srv.Shutdown()
		srv.WaitForShutdown()
		release()
	}

	srv, release, err := start([]string{"-p", "-1", "-store_dir", store, "-l", logFile, "-ci-evidence"}, nil)
	require.NoError(t, err)
	text, err := os.ReadFile(logFile)
	require.NoError(t, err)
	require.Contains(t, string(text), ciEvidenceProvisionedLine)
	config, err := evidence(srv)
	require.NoError(t, err, "the started server holds no CI evidence bucket")
	require.NoError(t, cistore.EvidenceBucketReady(config))
	require.Equal(t, 1, config.Replicas)
	require.Equal(t, int64(ciEvidenceTestBytes), config.MaxBytes)
	stop(srv, release)

	again, release, err := start([]string{"-p", "-1", "-store_dir", store, "-ci-evidence"}, nil)
	require.NoError(t, err, "a start on a store that holds the bucket refused it")
	_, err = evidence(again)
	require.NoError(t, err)
	stop(again, release)

	without, releaseWithout, err := start([]string{"-p", "-1", "-store_dir", filepath.Join(dir, "without")}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { stop(without, releaseWithout) })
	_, err = evidence(without)
	require.ErrorIs(t, err, jetstream.ErrStreamNotFound, "a start without -ci-evidence made the bucket")

	none, _, err := start([]string{"-ci-evidence-at", without.ClientURL()}, nil)
	require.NoError(t, err)
	require.Nil(t, none, "-ci-evidence-at started a server")
	config, err = evidence(without)
	require.NoError(t, err, "-ci-evidence-at made no CI evidence bucket")
	require.NoError(t, cistore.EvidenceBucketReady(config))
}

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

	t.Run("ready with CI evidence too", func(t *testing.T) {
		proc := cmdtest.Start(t, "natsd with both stores", exec.Command(binary,
			"-p", "-1", "-sd", t.TempDir(), "-envoy-stream", "-ci-evidence"))
		proc.WaitForOutput(t, provisioned)
		proc.WaitForOutput(t, ciEvidenceProvisionedLine)
		output := proc.Output.String()
		address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(output)
		require.Len(t, address, 2, "natsd output:\n%s", output)
		conn := testnats.Connect(t, "nats://"+address[1])
		js, err := jetstream.New(conn)
		require.NoError(t, err)
		_, err = js.Stream(testnats.Context(t), bus.Stream)
		require.NoError(t, err)
		evidence, err := js.Stream(testnats.Context(t), "KV_"+cievidence.EvidenceBucketName)
		require.NoError(t, err)
		require.NoError(t, cistore.EvidenceBucketReady(evidence.CachedInfo().Config))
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
		requireNatsdClaimReleased(t, output)
	})

	for _, line := range []string{"Listening for client connections on", ciEvidenceProvisionedLine} {
		t.Run("signal after "+line, func(t *testing.T) {
			proc := cmdtest.Start(t, "natsd stopped by a signal", exec.Command(binary,
				"-p", "-1", "-sd", t.TempDir(), "-envoy-stream", "-ci-evidence"))
			proc.WaitForOutput(t, line)
			require.NoError(t, proc.Cmd.Process.Signal(syscall.SIGTERM))
			proc.WaitExit(t, "SIGTERM")
			output := proc.Output.String()
			require.Equal(t, 0, proc.Cmd.ProcessState.ExitCode(), "%s", output)
			requireNatsdClaimReleased(t, output)
		})
	}
}

func TestNatsdStartupReturnsWithoutAServer(t *testing.T) {
	for _, row := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "version", args: []string{"-v"}},
		{name: "invalid flag", args: []string{"-not-a-natsd-flag"}, wantErr: "not-a-natsd-flag"},
		{name: "evidence behind callout", args: []string{"-ci-evidence", "-callout-keys", t.TempDir()}, wantErr: "-ci-evidence beside -callout-keys"},
		{name: "external evidence beside stream", args: []string{"-ci-evidence-at", "nats://unused", "-envoy-stream"}, wantErr: "-ci-evidence-at"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := append([]string{"-p", "-1", "-sd", t.TempDir()}, row.args...)
			srv, release, err := start(args, nil)
			if srv != nil {
				t.Cleanup(func() {
					srv.Shutdown()
					srv.WaitForShutdown()
					release()
				})
			}
			if row.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, row.wantErr)
			}
			require.Nil(t, srv)
			require.Nil(t, release)
		})
	}
}

func TestNatsdProvisioningFailureStopsTheServerAndReleasesItsClaim(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "nats.log")
	srv, release, err := start([]string{
		"-p", "-1", "-sd", t.TempDir(), "-l", logFile, "-envoy-stream", "-auth", "test-token",
	}, nil)
	if srv != nil {
		t.Cleanup(func() {
			srv.Shutdown()
			srv.WaitForShutdown()
			release()
		})
	}
	require.ErrorContains(t, err, "Authorization Violation")
	require.Nil(t, srv)
	require.Nil(t, release)
	output, err := os.ReadFile(logFile)
	require.NoError(t, err)
	requireNatsdClaimReleased(t, string(output))
	address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(string(output))
	require.Len(t, address, 2, "natsd output:\n%s", output)
	conn, err := nats.Connect("nats://"+address[1], nats.NoReconnect(), nats.Name(t.Name()))
	if conn != nil {
		conn.Close()
	}
	require.Error(t, err, "the failed start left its server listening")
}

func requireNatsdClaimReleased(t *testing.T, output string) {
	t.Helper()
	address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+):[0-9]+`).FindStringSubmatch(output)
	require.Len(t, address, 2, "natsd output:\n%s", output)
	_, err := os.Stat(filepath.Join(testport.ClaimDir(), address[1]))
	require.ErrorIs(t, err, os.ErrNotExist, "natsd left its address claimed")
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
