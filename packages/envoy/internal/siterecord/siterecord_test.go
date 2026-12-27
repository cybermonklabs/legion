//go:build !storeaudit

package siterecord_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/siterecord"
)

type legacyContext struct{ nats.JetStreamContext }

type jetStream struct{ jetstream.JetStream }

// TestTheDefaultHooksReturnTheirHandle holds the production build to its no-op hook contract.
func TestTheDefaultHooksReturnTheirHandle(t *testing.T) {
	sites := filepath.Join(t.TempDir(), "sites.jsonl")
	t.Setenv("ENVOY_STOREAUDIT_SITES", sites)
	conn := &nats.Conn{}
	legacy := &legacyContext{}
	require.Same(t, legacy, siterecord.JetStream(legacy, conn, nil))
	streams := &jetStream{}
	require.Same(t, streams, siterecord.JetStreamNew(streams))
	given := []nats.JSOpt{nats.ClientTrace{}}
	traced := siterecord.LegacyTrace(conn, given)
	require.Len(t, traced, 1)
	require.Same(t, &given[0], &traced[0])
	require.Nil(t, siterecord.TypedTrace(conn, nil))
	ctx := context.Background()
	allocations := testing.AllocsPerRun(10, func() {
		recorded := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS")
		recorded.Published()
		recorded.Answered()
		recorded.Returned(errors.ErrUnsupported)
		recorded.Dropped()
		siterecord.Denied(conn)
		siterecord.Spawn().Adopt()()
	})
	require.Zero(t, allocations, "the default hooks allocated")
	_, err := os.Stat(sites)
	require.ErrorIs(t, err, fs.ErrNotExist, "the default hooks wrote %s", sites)
}
