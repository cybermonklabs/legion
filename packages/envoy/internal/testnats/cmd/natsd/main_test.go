package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestNatsdProvisionsThePrivateProjectsBucket(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "natsd")
	proc := cmdtest.Start(t, "natsd", exec.Command(binary, "-p", "-1", "-sd", t.TempDir(), "-envoy-stream", "-private-projects"))
	proc.WaitForOutput(t, "natsd: provisioned KV_envoy_private_projects")
	address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(proc.Output.String())
	require.Len(t, address, 2)
	conn := testnats.Connect(t, "nats://"+address[1])
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	info, err := js.StreamInfo("KV_envoy_private_projects")
	require.NoError(t, err)
	require.Equal(t, 1, info.Config.Replicas)
	require.Equal(t, int64(1), info.Config.MaxMsgsPerSubject)
	require.Zero(t, info.Config.MaxAge)
}

// If this test fails because it is brittle, delete it.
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

	t.Run("ClickHouse's durable stands before the stream is reported", func(t *testing.T) {
		proc := cmdtest.Start(t, "natsd", exec.Command(binary, "-p", "-1", "-sd", t.TempDir(), "-envoy-stream", "-clickhouse-durable"))
		proc.WaitForOutput(t, provisioned)
		address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(proc.Output.String())
		require.Len(t, address, 2)
		conn := testnats.Connect(t, "nats://"+address[1])
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		info, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
		require.NoError(t, err)
		require.Equal(t, bus.ClickHouseFilters(), info.Config.FilterSubjects)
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

// If this test fails because it is brittle, delete it.
func TestCalloutKeysAreMadeOnceAndKeptAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	config, err := calloutConfig(dir, "")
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

	again, err := calloutConfig(dir, "")
	require.NoError(t, err)
	require.Equal(t, config, again)
	for name := range seeds {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, first[name], string(raw), "%s changed across a restart", name)
	}

	require.NoError(t, os.Remove(filepath.Join(dir, "issuer.seed")))
	_, err = calloutConfig(dir, "")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "issuer.seed"), "the refusal names the missing seed: %v", err)
}

func TestNatsdAdmitsItsStaticUserWithNoCallout(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "natsd")
	keys := t.TempDir()
	seedFile := filepath.Join(keys, "user.seed")
	proc := cmdtest.Start(t, "natsd", exec.Command(binary, "-p", "-1", "-sd", t.TempDir(), "-callout-keys", keys, "-callout-static-seed", seedFile))
	proc.WaitForOutput(t, "Server is ready")
	address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(proc.Output.String())
	require.Len(t, address, 2)
	url := "nats://" + address[1]

	info, err := os.Stat(seedFile)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	seed, err := os.ReadFile(seedFile)
	require.NoError(t, err)

	// The server ends a silent callout and an unfinished sign-in by the same limit, and says which of
	// the two ended first. The client waits longer than that limit, or it hears neither.
	_, err = nats.Connect(url, nats.Timeout(10*time.Second), nats.NoReconnect())
	require.Error(t, err, "the control: nobody answers the callout, so no other client is admitted")
	require.Regexp(t, `(?i)authorization violation|authentication timeout`, err.Error())
	conn, err := testnats.ConnectSeed(t, url, string(seed))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.NoError(t, bustest.Provision(conn, 1))
	answers, err := conn.SubscribeSync("notifications.envoy.deliver.a-session")
	require.NoError(t, err)
	require.NoError(t, conn.Publish("notifications.envoy.deliver.a-session", []byte("a frame")))
	_, err = answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)

	config, err := calloutConfig(keys, seedFile)
	require.NoError(t, err)
	text, err := os.ReadFile(config)
	require.NoError(t, err)
	kept, err := os.ReadFile(seedFile)
	require.NoError(t, err)
	require.Equal(t, string(seed), string(kept), "the seed changed across a restart")
	pair, err := nkeys.FromSeed(seed)
	require.NoError(t, err)
	public, err := pair.PublicKey()
	require.NoError(t, err)
	require.Contains(t, string(text), public)
}

func TestNatsdRefusesAStaticSeedThatItCannotUse(t *testing.T) {
	t.Parallel()
	require.ErrorContains(t, run([]string{"-p", "-1", "-sd", t.TempDir(), "-callout-static-seed", filepath.Join(t.TempDir(), "user.seed")}),
		"-callout-static-seed needs -callout-keys")

	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	seed, err := account.Seed()
	require.NoError(t, err)
	seedFile := filepath.Join(t.TempDir(), "account.seed")
	require.NoError(t, os.WriteFile(seedFile, seed, 0o600))
	_, err = calloutConfig(t.TempDir(), seedFile)
	require.ErrorContains(t, err, "holds no user's seed")
	require.NotContains(t, err.Error(), string(seed))
}
