package streamset_test

import (
	"testing"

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
	if stream.Name == bus.Stream {
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: "an-id"}
	}
	return streamset.Info{StreamInfo: nats.StreamInfo{Config: config}}
}

// Every declared stream with a configuration, ENVOY_MEASURE among them now that the operator makes
// it, is held to the deployment's copies: at fewer, Drift reports num_replicas, naming the two
// counts, so check fails naming the stream; at the count, or above it, it reports nothing.
func TestEveryDeclaredStreamIsHeldToTheDeploymentsCopies(t *testing.T) {
	streams := streamset.Declared(streamset.Settings{Replicas: 3})
	measured := 0
	for _, stream := range streams {
		if stream.Transient {
			continue
		}
		t.Run(stream.Name, func(t *testing.T) {
			require.Empty(t, streamset.Drift(stream, deployed(stream, 3)), "the stream as the build makes it drifts")
			require.Empty(t, streamset.Drift(stream, deployed(stream, 5)), "copies above the count drift")
			require.Equal(t, []streamset.Difference{{Setting: "num_replicas", Want: "3", Got: "1", Raise: true}},
				streamset.Drift(stream, deployed(stream, 1)), "a stream at one copy of three is not reported")
		})
		if stream.Name == streamset.MeasureStream {
			measured++
		}
	}
	require.Equal(t, 1, measured, "the declared set holds no ENVOY_MEASURE, so its row above read nothing")
}

// A setting through which the server writes with no client is reported with its value quoted,
// since a client holding the stream's STREAM.UPDATE chooses that value: a republish whose
// destination holds a newline and an escape reads as one quoted string, not as a second line. The
// control is the same drift read with its value printed raw, which would hold the newline.
func TestADriftedServerWriteIsReportedQuoted(t *testing.T) {
	t.Parallel()
	stream, ok := streamset.Find(streamset.Declared(streamset.Settings{}), streamset.MeasureStream)
	require.True(t, ok)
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

// A source or a mirror is read with its filter, its subject transforms and its external API prefix, so
// two settings that name the same stream and differ in one of these are two writes.
func TestAServerWriteTellsSourcesOfOneNameApart(t *testing.T) {
	t.Parallel()
	details := map[string]nats.StreamSource{
		"":                                   {Name: "ORIGIN"},
		"ORIGIN (filter a.>)":                {Name: "ORIGIN", FilterSubject: "a.>"},
		"ORIGIN (transform a.> -> b.>)":      {Name: "ORIGIN", SubjectTransforms: []nats.SubjectTransformConfig{{Source: "a.>", Destination: "b.>"}}},
		"ORIGIN (external $JS.other.API)":    {Name: "ORIGIN", External: &nats.ExternalStream{APIPrefix: "$JS.other.API"}},
		"ORIGIN (filter a.>; external $X.Y)": {Name: "ORIGIN", FilterSubject: "a.>", External: &nats.ExternalStream{APIPrefix: "$X.Y"}},
	}
	for detail, source := range details {
		for setting, config := range map[string]nats.StreamConfig{
			streamset.SettingSources: {Sources: []*nats.StreamSource{&source, nil}},
			streamset.SettingMirror:  {Mirror: &source},
		} {
			writes := streamset.ServerWrites(streamset.Info{StreamInfo: nats.StreamInfo{Config: config}})
			require.Equal(t, []streamset.ServerWrite{{Setting: setting, Value: "ORIGIN", Detail: detail, Off: "none"}}, writes)
		}
	}
}

// The active task declaration remains a file-backed bucket with one revision, no age limit and
// the deployment's replicas.
func TestDeclaredTaskBucketKeepsItsConfiguration(t *testing.T) {
	t.Parallel()
	for _, replicas := range []int{0, 1, 3} {
		stream, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: replicas}), "KV_legion_tasks")
		require.True(t, ok)
		require.True(t, stream.Protected)
		require.False(t, stream.Copied)
		require.False(t, stream.Transient)
		require.Equal(t, &nats.KeyValueConfig{
			Bucket: "legion_tasks", History: 1, Storage: nats.FileStorage, Replicas: max(replicas, 1),
		}, stream.Bucket)
		require.Equal(t, streamset.BucketStreamConfig(stream.Bucket), stream.Config)
	}
}

// Every row of the topology table is declared under its own name, once and as its row, a listener's
// bucket the table declares too among them, and so is the intake's body store: an object store,
// declared as its OBJ_ stream with the configuration the table gives it
// (topology.Store.Config) at the deployment's copies, protected, with no bucket. It fails when
// Declared drops a row, declares a bucket of the table a second time without its row, or reads an
// object store's row as a bucket's, which panics.
func TestDeclaredHoldsEveryTopologyRowTheObjectStoreAmongThem(t *testing.T) {
	t.Parallel()
	declared := streamset.Declared(streamset.Settings{Replicas: 3})
	named := map[string]int{}
	for _, stream := range declared {
		named[stream.Name]++
	}
	for _, row := range topology.Declared() {
		stream, ok := streamset.Find(declared, row.Name())
		require.True(t, ok, "the topology row %s is not declared", row.Name())
		require.NotNil(t, stream.Row, "%s is declared without its topology row", row.Name())
		require.Equal(t, 1, named[row.Name()], "%s is declared more than once", row.Name())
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

// ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL declares per-message TTL on the notification stream alone. With
// the setting on, a deployed notification stream that allows TTL does not drift, and one that does
// not is a raise the operator's update makes good; with it off, a notification stream that allows
// TTL drifts, a difference the update cannot undo. Of the other streams, fan-out's rows store allows
// TTL under either setting, by its row, and every other one that does drifts.
func TestOnlyTheNotificationStreamAllowsMessageTTLAndOnlyUnderTheSetting(t *testing.T) {
	t.Parallel()
	ttlDrift := func(stream streamset.Stream, allows bool) []streamset.Difference {
		info := deployed(stream, 1)
		info.Config.AllowMsgTTL = allows
		var found []streamset.Difference
		for _, difference := range streamset.Drift(stream, info) {
			if difference.Setting == "allow_msg_ttl" {
				found = append(found, difference)
			}
		}
		return found
	}
	refused := []streamset.Difference{{Setting: "allow_msg_ttl", Want: "false", Got: "true"}}
	for _, allowed := range []bool{false, true} {
		declared := streamset.Declared(streamset.Settings{NotificationsAllowMsgTTL: allowed})
		checked := 0
		for _, stream := range declared {
			if stream.Transient {
				continue
			}
			checked++
			allows := stream.Name == "KV_envoy_fanout" || allowed && stream.Name == bus.Stream
			require.Equal(t, allows, stream.Config.AllowMsgTTL, "%s's declaration with the setting %t", stream.Name, allowed)
			if allows {
				require.Empty(t, ttlDrift(stream, true), "%s allowing TTL drifts with the setting %t", stream.Name, allowed)
			} else {
				require.Equal(t, refused, ttlDrift(stream, true), "%s allowing TTL with the setting %t", stream.Name, allowed)
			}
		}
		require.Greater(t, checked, 1, "the declared set holds no stream but the notification stream")
		notifications, ok := streamset.Find(declared, bus.Stream)
		require.True(t, ok)
		if allowed {
			require.Equal(t, []streamset.Difference{{Setting: "allow_msg_ttl", Want: "true", Got: "false", Raise: true}}, ttlDrift(notifications, false),
				"a notification stream without TTL under the setting is not a raise")
		} else {
			require.Empty(t, ttlDrift(notifications, false), "a notification stream without TTL drifts with the setting off")
		}
	}
}
