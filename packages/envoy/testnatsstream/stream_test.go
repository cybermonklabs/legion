//go:build unix

package testnatsstream_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/testnkeys"
)

func TestProvisionMakesTheListenersStreamAndLeavesNoClient(t *testing.T) {
	t.Parallel()
	seed, user := testnkeys.User(t)
	env := testnats.SeedOnly(seed)
	server, url := testnats.StartNkeyAuthorizedServer(t, user)
	initial := server.Connections(t) // StartNkeyAuthorizedServer itself connects to check readiness.
	seen := make(map[uint64]bool, len(initial))
	for _, conn := range initial {
		seen[conn.Cid] = true
	}
	const replicas, maxBytes = 1, 8 << 20
	got, err := testnatsstream.Provision([]string{url}, testnatsstream.Settings{
		Replicas: replicas, MaxBytes: maxBytes, Environment: env,
	})
	require.NoError(t, err)
	testwait.Eventually(t, "the provisioning client to close its connection", func() bool {
		closed := 0
		for _, conn := range server.Connections(t) {
			if !seen[conn.Cid] {
				if conn.Stop == nil {
					return false
				}
				closed++
			}
		}
		return closed == 1
	})

	// cmd/listener's listenerStreamOptions, against another empty server. Its owning connect
	// must make the same configuration, apart from each new stream's independent identity.
	_, listenerURL := testnats.Start(t)
	listener, err := bus.ConnectOwningStream([]string{listenerURL},
		bus.WithReplicas(replicas), bus.WithStreamMaxBytes(maxBytes),
		bus.WithKeptBuckets(bus.ListenerBuckets()...), bus.WithSilentCutDetection(),
		bus.WithEnvironment(testnats.SeedOnly("")))
	require.NoError(t, err)
	t.Cleanup(listener.Close)
	info, err := listener.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	require.NoError(t, err)
	want := info.Config
	require.NotEmpty(t, got.Metadata[bus.StreamIDMetadataKey])
	require.NotEqual(t, want.Metadata[bus.StreamIDMetadataKey], got.Metadata[bus.StreamIDMetadataKey])
	for _, metadata := range []map[string]string{want.Metadata, got.Metadata} {
		maps.DeleteFunc(metadata, func(key, _ string) bool {
			return key == bus.StreamIDMetadataKey || strings.HasPrefix(key, "_nats.")
		})
	}
	require.Equal(t, want, got)
}
