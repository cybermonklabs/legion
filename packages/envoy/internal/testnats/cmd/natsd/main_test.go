package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
func TestNatsdProvisionsTheEnvoyStream(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "natsd")
	const provisioned = "natsd: provisioned " + bus.Stream

	t.Run("ready with the same stream as Provision", func(t *testing.T) {
		_, url := testnats.Start(t)
		want, err := testnatsstream.Provision([]string{url}, testnatsstream.Settings{
			Replicas: 1, Environment: testnats.SeedOnly(""),
		})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Behind the callout natsd makes every protected stream of the declared set as its own admin user
// before any client connects, each at the build's configuration, so the dev stack's listener and
// Dispatch, which run beside the auth service and make none, find them; the admin's seed is
// written nowhere, and the configuration names its public key alone.
func TestBehindTheCalloutTheDeclaredStreamsAreMadeAsTheAdmin(t *testing.T) {
	admin, err := nkeys.CreateUser()
	require.NoError(t, err)
	adminKey, err := admin.PublicKey()
	require.NoError(t, err)
	dir := t.TempDir()
	config, err := calloutConfig(dir, adminKey)
	require.NoError(t, err)
	text, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Contains(t, string(text), adminKey)
	seed, err := admin.Seed()
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
=======
// Behind the callout natsd applies the table as its own admin user before any client connects.
// The session consumers' selection bucket stays absent so pre-cut fixed-mode listeners can start.
// Each other store uses the build's configuration, so the dev stack's listener and Dispatch,
// which run beside the auth service and make none, find them; the admin's seed is written nowhere,
// and the configuration names its public key alone.
func TestBehindTheCalloutTheTableIsAppliedAsTheAdmin(t *testing.T) {
	admin, err := nkeys.CreateUser()
	require.NoError(t, err)
	adminKey, err := admin.PublicKey()
	require.NoError(t, err)
	dir := t.TempDir()
	config, err := calloutConfig(dir, adminKey)
	require.NoError(t, err)
	text, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Contains(t, string(text), adminKey)
	seed, err := admin.Seed()
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		require.NoError(t, err)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys, adminUser(adminKey))
	require.NoError(t, makeStreams(url, admin))
	conn, err := natsgo.Connect(url, natsgo.Nkey(adminKey, admin.Sign))
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream()
	require.NoError(t, err)
	made := 0
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if !stream.Protected || stream.Transient {
			continue
=======
	keys := testnats.NewCalloutKeys(t)
	// Members with the file store limit natsd gives its own server (testnats.LargeFileStoreLimit),
	// which holds the reservations of the table's byte limits.
	url := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys, adminUser(adminKey)).Servers[0].URL()
	require.NoError(t, makeStreams(url, admin))
	conn, err := natsgo.Connect(url, natsgo.Nkey(adminKey, admin.Sign))
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream()
	require.NoError(t, err)
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if stream.Transient {
			continue
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		info, err := js.StreamInfo(stream.Name)
		require.NoError(t, err, "natsd did not make %s", stream.Name)
		var drift []string
		for _, difference := range streamset.Drift(stream, streamset.Info{StreamInfo: *info}) {
			drift = append(drift, difference.String())
		}
		require.Empty(t, drift, "%s was made unlike the build's configuration", stream.Name)
		made++
	}
	require.Equal(t, 10, made, "the declared set's protected streams")
	require.NoError(t, makeStreams(url, admin), "a restart on the same store made them again")
=======
		info, err := js.StreamInfo(stream.Name)
		if stream.Name == "KV_envoy_session_consumers" {
			require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "natsd made %s without a cutover sentinel", stream.Name)
			continue
		}
		require.NoError(t, err, "natsd did not make %s", stream.Name)
		var drift []string
		for _, difference := range streamset.Drift(stream, streamset.Info{StreamInfo: *info}) {
			drift = append(drift, difference.String())
		}
		require.Empty(t, drift, "%s was made unlike the build's configuration", stream.Name)
	}
	require.NoError(t, makeStreams(url, admin), "a restart on the same store applied the table again")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
