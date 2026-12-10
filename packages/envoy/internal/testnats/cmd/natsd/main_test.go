package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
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
