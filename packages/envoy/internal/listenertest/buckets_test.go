//go:build unix

package listenertest_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestEachOpenerMakesItsBucketAsTheListenerDoes(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := bustest.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	const ciTTL = 7 * 24 * time.Hour
	const sessionMaxAge = 72 * time.Hour
	listenertest.OpenCIStore(t, conn, cistore.WithTTL(ciTTL))
	listenertest.OpenRoleRegistry(t, conn)
	listenertest.OpenSessionRegistry(t, conn, session.WithSessionMaxAge(sessionMaxAge))

	for _, row := range []struct {
		bucket string
		maxAge time.Duration
	}{
		{bus.CIStateBucket, ciTTL},
		{bus.InterestBucket, 0},
		{bus.RoleClaimBucket, 0},
		{bus.SessionBucket, sessionMaxAge},
	} {
		t.Run(row.bucket, func(t *testing.T) {
			info, err := js.StreamInfo("KV_"+row.bucket, testnats.MaxWait(t))
			require.NoError(t, err)
			require.Equal(t, []string{"$KV." + row.bucket + ".>"}, info.Config.Subjects)
			require.Equal(t, row.maxAge, info.Config.MaxAge)
			require.Equal(t, natsgo.FileStorage, info.Config.Storage)
			require.Equal(t, 1, info.Config.Replicas)
		})
	}
}
