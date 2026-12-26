package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func TestRoleStoreDeclarationsPreserveExistingRowsAndCapabilities(t *testing.T) {
	require.Equal(t, rolelease.LeaseBucket, topology.RoleLeaseBucket)
	require.Equal(t, rolelease.SuccessionBucket, topology.RoleSuccessionBucket)
	for _, bucket := range []string{rolelease.LeaseBucket, rolelease.SuccessionBucket} {
		row := rowNamed(t, "KV_"+bucket)
		require.NotNil(t, row.Bucket)
		require.Equal(t, uint8(1), row.Bucket.History)
		require.Zero(t, row.Bucket.TTL)
		require.Equal(t, nats.FileStorage, row.Bucket.Storage)
		require.Equal(t, 3, row.Bucket.Replicas)
		config := row.Config()
		require.True(t, config.DenyDelete)
		require.False(t, config.DenyPurge)
		require.False(t, config.AllowRollup)
		require.True(t, config.AllowDirect)
		require.False(t, config.AllowMsgTTL)
		require.Zero(t, config.SubjectDeleteMarkerTTL)
		require.Equal(t, nats.DiscardNew, config.Discard)
		served, err := row.ServedConfig()
		require.NoError(t, err)
		require.True(t, served.AllowAtomicPublish)
	}
	mailbox := rowNamed(t, native.MailboxStream)
	require.NotNil(t, mailbox.Stream)
	require.Equal(t, []string{"notifications.envoy.mailbox.>"}, mailbox.Stream.Subjects)
	require.Equal(t, nats.LimitsPolicy, mailbox.Stream.Retention)
	require.Equal(t, nats.FileStorage, mailbox.Stream.Storage)
	require.Equal(t, 3, mailbox.Stream.Replicas)
	require.Equal(t, nats.DiscardNew, mailbox.Stream.Discard)
	require.Zero(t, mailbox.Stream.MaxAge)
	require.True(t, mailbox.Stream.AllowMsgTTL)
	require.Equal(t, 72*time.Hour, mailbox.Stream.Duplicates)
	require.Equal(t, &nats.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: "envoy.live.session.>"}, mailbox.Stream.RePublish)
	served, err := mailbox.ServedConfig()
	require.NoError(t, err)
	require.False(t, served.AllowAtomicPublish)
	require.True(t, served.AllowMsgTTL)
	require.Equal(t, 20*time.Minute, rowNamed(t, "KV_envoy_listener").Config().MaxAge)
	require.Equal(t, int64(1<<20), rowNamed(t, "ENVOY_MEASURE").Config().MaxBytes)
	require.Equal(t, 12*time.Hour, rowNamed(t, "ENVOY_CI_COPIES").Config().MaxAge)
}

func TestServedConfigRetainsCopyAndCapacityOverrides(t *testing.T) {
	for _, name := range []string{"KV_envoy_role_leases", "KV_envoy_role_succession", "ENVOY_MAILBOXES"} {
		row := rowNamed(t, name)
		if row.Bucket != nil {
			row.Bucket.Replicas, row.Bucket.MaxBytes = 1, 1<<20
		} else {
			row.Stream.Replicas, row.Stream.MaxBytes = 1, 1<<20
		}
		served, err := row.ServedConfig()
		require.NoError(t, err)
		require.Equal(t, 1, served.Replicas)
		require.Equal(t, int64(1<<20), served.MaxBytes)
		require.Equal(t, 3, rowNamed(t, name).Config().Replicas)
	}
}

func TestTopologyGrantDerivesOnlyDeclaredRoleStores(t *testing.T) {
	grant := natsgrant.Topology()
	for _, stream := range []string{"KV_" + rolelease.LeaseBucket, "KV_" + rolelease.SuccessionBucket, native.MailboxStream} {
		for _, verb := range []string{"INFO", "CREATE", "UPDATE"} {
			require.Contains(t, grant.Publish, "$JS.API.STREAM."+verb+"."+stream)
		}
	}
	for _, subject := range []string{"$KV.envoy_role_leases.stamp", "$KV.envoy_role_succession.checkpoint", "$JS.API.STREAM.INFO.KV_envoy_interests", "$JS.API.STREAM.CREATE.KV_envoy_interests", "$JS.API.STREAM.UPDATE.KV_envoy_interests"} {
		require.NotContains(t, grant.Publish, subject)
	}
	for _, bucket := range bus.CopiedBuckets() {
		require.NotContains(t, grant.Publish, "$JS.API.STREAM.CREATE.KV_"+bucket)
	}
}

func TestCopiedBucketConfigurationIsUnchanged(t *testing.T) {
	for bucket, age := range map[string]time.Duration{
		"envoy_interests":      0,
		"envoy_roles":          0,
		"envoy_sessions":       2 * time.Hour,
		"envoy_known_sessions": 30 * 24 * time.Hour,
		bus.CIStateBucket:      7 * 24 * time.Hour,
	} {
		config, ok := bus.CopiedBucketConfig(bucket, 2)
		require.True(t, ok)
		require.Equal(t, bucket, config.Bucket)
		require.Equal(t, 2, config.Replicas)
		require.Equal(t, nats.FileStorage, config.Storage)
		require.Equal(t, age, config.TTL)
	}
	_, ok := bus.CopiedBucketConfig(rolelease.LeaseBucket, 2)
	require.False(t, ok)
}
