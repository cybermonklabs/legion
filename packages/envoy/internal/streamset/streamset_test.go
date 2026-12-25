package streamset_test

import (
	"cmp"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/topology"
)

// deployed is stream as the build makes it, at replicas copies: the info a deployment that has
// never drifted answers.
func deployed(stream streamset.Stream, replicas int) streamset.Info {
	config := stream.Config
	config.Replicas = replicas
	return streamset.Info{StreamInfo: nats.StreamInfo{Config: config}}
}

// mergeState is the declared merge-state bucket, the one bucket the topology table does not declare.
func mergeState(t *testing.T, settings streamset.Settings) streamset.Stream {
	t.Helper()
	stream, ok := streamset.Find(streamset.Declared(settings), "KV_"+bus.MergeStateBucket)
	require.True(t, ok)
	require.Nil(t, stream.Row)
	return stream
}

// A bucket the table does not declare is held to the deployment's copies: at fewer, Drift reports
// num_replicas, naming the two counts, so check fails naming the stream; at the count, or above it,
// it reports nothing.
func TestABucketOutsideTheTableIsHeldToTheDeploymentsCopies(t *testing.T) {
	t.Parallel()
	stream := mergeState(t, streamset.Settings{Replicas: 3})
	require.Empty(t, streamset.Drift(stream, deployed(stream, 3)), "the stream as the build makes it drifts")
	require.Empty(t, streamset.Drift(stream, deployed(stream, 5)), "copies above the count drift")
	require.Equal(t, []streamset.Difference{{Setting: "num_replicas", Want: "3", Got: "1", Raise: true}},
		streamset.Drift(stream, deployed(stream, 1)), "a stream at one copy of three is not reported")
}

// A setting through which the server writes with no client is reported with its value quoted,
// since a client holding the stream's STREAM.UPDATE chooses that value: a republish whose
// destination holds a newline and an escape reads as one quoted string, not as a second line. The
// control is the same drift read with its value printed raw, which would hold the newline.
func TestADriftedServerWriteIsReportedQuoted(t *testing.T) {
	t.Parallel()
	stream := mergeState(t, streamset.Settings{})
	info := deployed(stream, 1)
	info.Config.RePublish = &nats.RePublish{Source: ">", Destination: "out\n\x1b[2J"}
	var got string
	for _, d := range streamset.Drift(stream, info) {
		if d.Setting == streamset.SettingRePublish {
			got = d.Got
		}
	}
	require.Equal(t, `"> -> out\n\x1b[2J"`, got)
	require.NotContains(t, got, "\n")
}

// Each row is declared with the table's configuration of it, its stamps, copies and byte limit among
// it, at another count of copies only where a server that keeps fewer asks for it.
func TestDeclaredTakesEachRowsConfigurationFromTheTable(t *testing.T) {
	t.Parallel()
	for _, replicas := range []int{0, 1, 3} {
		declared := streamset.Declared(streamset.Settings{Replicas: replicas})
		for _, row := range topology.Declared() {
			stream, ok := streamset.Find(declared, row.Name())
			require.True(t, ok, "the topology row %s is not declared", row.Name())
			want := row.Config()
			want.Replicas = cmp.Or(replicas, want.Replicas)
			require.Equal(t, want, stream.Config)
			require.Equal(t, want, stream.Row.Config())
			require.Equal(t, row.Name() != streamset.MeasureStream, stream.Protected, row.Name())
			require.Equal(t, row.Copied, stream.Copied, row.Name())
			for i, consumer := range row.Consumers {
				if consumer.Config.Replicas > 0 {
					consumer.Config.Replicas = cmp.Or(replicas, consumer.Config.Replicas)
				}
				require.Equal(t, consumer, stream.Row.Consumers[i], row.Name())
			}
		}
	}
}

// Every row of the topology table is declared under its own name, the intake's body store among
// them: an object store, declared as its OBJ_ stream with the configuration the table gives it
// (topology.Store.Config) at the deployment's copies, protected, with no bucket. It fails when
// Declared drops a row, or reads an object store's row as a bucket's, which panics.
func TestDeclaredHoldsEveryTopologyRowTheObjectStoreAmongThem(t *testing.T) {
	t.Parallel()
	declared := streamset.Declared(streamset.Settings{Replicas: 3})
	for _, row := range topology.Declared() {
		stream, ok := streamset.Find(declared, row.Name())
		require.True(t, ok, "the topology row %s is not declared", row.Name())
		require.NotNil(t, stream.Row, "%s is declared without its topology row", row.Name())
	}
	bodies, ok := streamset.Find(declared, "OBJ_"+topology.IntakeBodiesBucket)
	require.True(t, ok, "the intake's body store is not declared")
	require.True(t, bodies.Protected)
	require.Nil(t, bodies.Bucket)
	require.NotNil(t, bodies.Row.Object)
	require.Equal(t, bodies.Row.Config(), bodies.Config)
	require.Equal(t, 3, bodies.Config.Replicas)
	require.Equal(t, []string{"$O." + topology.IntakeBodiesBucket + ".C.>", "$O." + topology.IntakeBodiesBucket + ".M.>"}, bodies.Config.Subjects)
}

// ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL declares per-message TTL on the notification stream alone: with
// the setting on or off, every other stream allows it exactly where its row does.
func TestTheMessageTTLSettingDeclaresTheNotificationStreamAlone(t *testing.T) {
	t.Parallel()
	rows := map[string]bool{}
	for _, row := range topology.Declared() {
		rows[row.Name()] = row.Config().AllowMsgTTL
	}
	for _, allowed := range []bool{false, true} {
		checked := 0
		for _, stream := range streamset.Declared(streamset.Settings{NotificationsAllowMsgTTL: allowed}) {
			if stream.Transient {
				continue
			}
			checked++
			want := rows[stream.Name]
			if stream.Name == bus.Stream {
				want = allowed
			}
			require.Equal(t, want, stream.Config.AllowMsgTTL, "%s's declaration with the setting %t", stream.Name, allowed)
		}
		require.Greater(t, checked, 1, "the declared set holds no stream but the notification stream")
	}
}

// The declared set names each stream once, holds every stream the writer hold protects but the
// session consumers' records, whose row the table keeps beside its declared ones
// (topology.SessionConsumersInput), and every bucket the listener and Dispatch open, and changes no
// row of the table it is given. The break it catches is a bucket declared both by its row and by a
// list of this package's own, whose second declaration an update would apply over the first.
func TestDeclaredNamesEachStreamOnce(t *testing.T) {
	t.Parallel()
	table := topology.Declared()
	declared := streamset.DeclaredFrom(table, streamset.Settings{Replicas: 1, SessionMaxAge: time.Hour, NotificationsAllowMsgTTL: true})
	seen := map[string]int{}
	for _, stream := range declared {
		seen[stream.Name]++
	}
	for name, times := range seen {
		require.Equal(t, 1, times, "%s is declared %d times", name, times)
	}
	for _, name := range streamset.HoldStreams() {
		if name != "KV_"+bus.SessionConsumersBucket {
			require.Contains(t, seen, name)
		}
	}
	for _, bucket := range append(bus.ListenerBuckets(), bus.WebhookRedeliveryBucket) {
		require.Contains(t, seen, "KV_"+bucket)
	}
	for i, row := range topology.Declared() {
		require.Equal(t, row.Config(), table[i].Config(), "declaring under other settings changed the row of %s", row.Name())
	}
}
