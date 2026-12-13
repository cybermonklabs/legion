package streamset_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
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

// sourced is the info of row's stream as the build makes it, holding sources as nats-server holds
// them, each with its consumer (Info.ConfigSources), and as nats.go reads them.
func sourced(row streamset.Stream, sources ...topology.WireSource) streamset.Info {
	info := deployed(row, 1)
	info.ConfigSources = sources
	for _, source := range sources {
		info.Config.Sources = append(info.Config.Sources, &source.StreamSource)
	}
	return info
}

// A stream whose row declares a consumer source drifts by its sources only against that
// declaration: the declared source at the epoch it names is no difference, a stream with no source
// is a raise, which the operator's update adds, and another transform stops the update, its value
// quoted. The control is the declared source on a stream whose row declares none, a source
// Drift stops at as before.
func TestDriftJudgesADeclaredConsumerSource(t *testing.T) {
	t.Parallel()
	rows := testnats.SourceRows(1)
	row := streamset.Row(rows[1], streamset.Settings{Replicas: 1})
	source := *row.Source
	require.Empty(t, streamset.Drift(row, sourced(row, source.Source(2))), "the declared source at the second epoch drifts")
	missing := streamset.Drift(row, sourced(row))
	require.Len(t, missing, 1, "%v", missing)
	require.Equal(t, streamset.SettingSources, missing[0].Setting)
	require.True(t, missing[0].Raise, "a stream with no source is no raise: %v", missing)
	moved := source.Source(2)
	moved.SubjectTransforms = []nats.SubjectTransformConfig{moved.SubjectTransforms[0], {Source: moved.SubjectTransforms[1].Source, Destination: "test.context.moved"}}
	drift := streamset.Drift(row, sourced(row, moved))
	require.Len(t, drift, 1, "%v", drift)
	require.False(t, drift[0].Raise || drift[0].Lowering || drift[0].Immutable, "another transform is no stop: %v", drift)
	require.Contains(t, drift[0].Got, `test.context.moved`)
	require.True(t, strings.HasPrefix(drift[0].Got, `"`), "the deployed source is not quoted: %s", drift[0].Got)

	undeclared := row
	undeclared.Source = nil
	require.Equal(t, []streamset.Difference{{Setting: streamset.SettingSources, Want: "none", Got: fmt.Sprintf("%q", testnats.SourceOrigin)}},
		streamset.Drift(undeclared, sourced(undeclared, source.Source(2))), "control: a source on a stream whose row declares none")
}

// The writer hold admits the declared source at the second epoch beside the first epoch's leftover
// delivering to its own epoch's deliver subject, and refuses it beside the same leftover delivering
// to the second epoch's, into the source: a writer of the destination that no stream's subjects
// show. JudgeConsumers names the leftover, its epoch and the setting. A leftover above the declared
// MaxAckPending is still admitted: that rule is the streams commands' (JudgeSource), and the hold
// gains none of it.
func TestTheHoldRefusesALeftoverDeliveringIntoTheSource(t *testing.T) {
	t.Parallel()
	row := streamset.Row(testnats.SourceRows(1)[1], streamset.Settings{Replicas: 1})
	source := *row.Source
	info := sourced(row, source.Source(2))
	current := source.Consumer(2, 5, 1)
	beside := func(leftover nats.ConsumerConfig) []*nats.ConsumerInfo {
		return []*nats.ConsumerInfo{{Name: source.ConsumerName(1), Config: leftover}, {Name: source.ConsumerName(2), Config: current}}
	}
	own := source.Consumer(1, 1, 1)
	require.True(t, streamset.AdmitsSource(row, info, beside(own), 1), "the hold refused a leftover delivering to its own epoch's subject")

	foreign := own
	foreign.DeliverSubject = source.DeliverSubject(2)
	require.False(t, streamset.AdmitsSource(row, info, beside(foreign), 1), "the hold admitted a leftover delivering into the second epoch's source")
	require.Equal(t, []topology.SourceFinding{{
		Consumer: source.ConsumerName(1), Leftover: 1, Setting: topology.SettingDeliverSubject,
		Deployed: fmt.Sprintf("%q", source.DeliverSubject(2)), Declared: fmt.Sprintf("%q, its own epoch's deliver subject", source.DeliverSubject(1)),
	}}, source.JudgeConsumers(2, map[string]nats.ConsumerConfig{source.ConsumerName(1): foreign, source.ConsumerName(2): current}, 1))

	wide := own
	wide.MaxAckPending = source.MaxAckPending + 1
	require.True(t, streamset.AdmitsSource(row, info, beside(wide), 1), "the hold refused a leftover for a setting only the streams commands judge")
}

// Each consumer source's ConsumerPrefix, the table's and the test rows' (testnats.SourceRows), is
// pinned to its literal. The census knows an earlier epoch's consumer by its prefix alone
// (streamset.SourceFamily), so under a changed prefix it would delete the older epochs' consumers
// as unknown, which decision 84 of dispatch://INFRA-7052 forbids. A changed prefix, a pinned source
// that is gone and a source that is not pinned each fail here.
func TestEveryConsumerSourcePrefixIsPinned(t *testing.T) {
	t.Parallel()
	pinned := map[string]string{
		testnats.SourceDestination: "test_context_heads_",
	}
	prefixes := map[string]string{}
	for _, store := range append(topology.Declared(), testnats.SourceRows(1)...) {
		if store.ConsumerSource != nil {
			prefixes[store.Name()] = store.ConsumerSource.ConsumerPrefix
		}
	}
	require.Equal(t, pinned, prefixes, "a consumer source's ConsumerPrefix is not the literal pinned here. "+
		"A changed prefix would make the census delete the older epochs' consumers as unknown, since streamset.SourceFamily knows them by the prefix alone, "+
		"which decision 84 of dispatch://INFRA-7052 forbids: a change needs a migration decision first. A new source's prefix is pinned here before it ships.")
}

// An update of a stream keeps each source it holds whole, with the durable consumer it reads
// through, which nats.go's StreamSource drops, from the info as nats-server answers it; an update
// whose configuration holds no source sends none. The control is the configuration nats.go reads
// sent as it is, which names no consumer.
func TestAnUpdateKeepsEachSourceWhole(t *testing.T) {
	t.Parallel()
	source := *testnats.SourceRows(1)[1].ConsumerSource
	answer, err := json.Marshal(map[string]any{"config": map[string]any{
		"name": testnats.SourceDestination, "subjects": []string{testnats.SourceSubjects}, "sources": []topology.WireSource{source.Source(3)},
	}})
	require.NoError(t, err)
	var info streamset.Info
	require.NoError(t, json.Unmarshal(answer, &info))
	sent, err := json.Marshal(info.UpdateConfig(info.Config))
	require.NoError(t, err)
	var update struct {
		Sources []topology.WireSource `json:"sources"`
	}
	require.NoError(t, json.Unmarshal(sent, &update))
	require.Equal(t, []topology.WireSource{source.Source(3)}, update.Sources, "the update's sources: %s", sent)

	without := info.Config
	without.Sources = nil
	sent, err = json.Marshal(info.UpdateConfig(without))
	require.NoError(t, err)
	require.NotContains(t, string(sent), `"sources"`, "an update without sources sent some")

	plain, err := json.Marshal(info.Config)
	require.NoError(t, err)
	require.NotContains(t, string(plain), `"consumer"`, "control: nats.go's configuration names the source's consumer")
}

// ServerWrites names subject_delete_marker_ttl, through which nats-server stores a delete marker
// with no client, for a configuration that sets it, and Drift reports it, the TTL printed as a
// duration and wanted 0s; a configuration that leaves it unset, or sets it at 0, names no server
// write. The control is the same declared stream with the setting at zero, whose reading is empty,
// so the finding is the setting's.
func TestServerWritesNamesASubjectDeleteMarkerTTL(t *testing.T) {
	t.Parallel()
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if stream.Transient {
			continue
		}
		t.Run(stream.Name, func(t *testing.T) {
			info := deployed(stream, 1)
			require.Empty(t, streamset.ServerWrites(info), "the declared stream with no marker TTL")
			_, set := streamset.SubjectDeleteMarkers(info.Config)
			require.False(t, set, "a configuration with no marker TTL")

			info.Config.SubjectDeleteMarkerTTL = 30 * time.Second
			want := streamset.ServerWrite{Setting: streamset.SettingSubjectDeleteMarkerTTL, Value: "30s", Off: "0s"}
			require.Equal(t, []streamset.ServerWrite{want}, streamset.ServerWrites(info))
			require.Equal(t, "subject_delete_marker_ttl 30s", want.String())
			got, set := streamset.SubjectDeleteMarkers(info.Config)
			require.True(t, set)
			require.Equal(t, want, got)
			require.Contains(t, streamset.Drift(stream, info),
				streamset.Difference{Setting: streamset.SettingSubjectDeleteMarkerTTL, Want: "0s", Got: "30s"})
		})
	}
}

// Every row of topology.Declared is a declared stream by its backing stream's name, once, at the
// deployment's copies, with the table's configuration and metadata: ENVOY_CI_REVISIONS with its
// byte limit and topology stamps, KV_envoy_listener with its age and history, and each object
// store's OBJ_ stream. A store the build declares itself (the notification stream, each listener
// bucket and the webhook redelivery bucket) is Protected; neither ENVOY_CI_REVISIONS nor the
// listener state bucket is, so a fixture's EnsureStreams leaves it to the operator's update; the
// Legion task bucket stays Protected. The build's rows keep their place before the table's.
func TestTheDeclaredSetTakesEveryTopologyRow(t *testing.T) {
	t.Parallel()
	declared := streamset.Declared(streamset.Settings{Replicas: 3})
	built := []string{bus.Stream}
	for _, bucket := range append(bus.ListenerBuckets(), bus.WebhookRedeliveryBucket) {
		built = append(built, "KV_"+bucket)
	}
	names := map[string]int{}
	for _, stream := range declared {
		names[stream.Name]++
	}
	for _, store := range topology.Declared() {
		stream, ok := streamset.Find(declared, store.Name())
		require.True(t, ok, "the declared set lacks %s", store.Name())
		require.Equal(t, 1, names[store.Name()], "%s is declared more than once", store.Name())
		require.Equal(t, 3, stream.Config.Replicas, "%s", store.Name())
		require.Equal(t, store.Bucket != nil, stream.Bucket != nil, "%s", store.Name())
		require.Equal(t, slices.Contains(built, store.Name()) || store.Name() == "KV_legion_tasks", stream.Protected, "%s", store.Name())
		require.Equal(t, store.Config().MaxBytes, stream.Config.MaxBytes, "%s", store.Name())
		require.Equal(t, store.Config().MaxAge, stream.Config.MaxAge, "%s", store.Name())
		require.Equal(t, store.Config().MaxMsgsPerSubject, stream.Config.MaxMsgsPerSubject, "%s", store.Name())
		require.Equal(t, store.Config().Subjects, stream.Config.Subjects, "%s", store.Name())
		require.Equal(t, store.Config().Metadata, stream.Config.Metadata, "%s", store.Name())
	}
	for index, name := range built {
		require.Equal(t, name, declared[index].Name, "the declared set's row %d", index)
	}
	// After the build's rows, the table's buckets, then its streams and object stores, then the
	// barrier.
	rest := declared[len(built) : len(declared)-1]
	firstStream := slices.IndexFunc(rest, func(stream streamset.Stream) bool { return stream.Bucket == nil })
	require.Positive(t, firstStream, "the table's rows after the build's hold no bucket or no stream")
	require.False(t, slices.ContainsFunc(rest[firstStream:], func(stream streamset.Stream) bool { return stream.Bucket != nil }),
		"a bucket of the table follows one of its streams")
	require.True(t, declared[len(declared)-1].Transient, "the barrier is not last")
	bodies, ok := streamset.Find(declared, topology.ObjectStoreStream(topology.IntakeBodiesObjectStore))
	require.True(t, ok, "the declared set lacks the intake body store's stream")
	require.False(t, bodies.Protected)
	revisions, ok := streamset.Find(declared, topology.CIRevisionsStream)
	require.True(t, ok)
	require.False(t, revisions.Protected)
	require.Equal(t, int64(48_424<<20), revisions.Config.MaxBytes)
	require.Equal(t, topology.Version, revisions.Config.Metadata[topology.VersionMetadataKey])
	require.NotEmpty(t, revisions.Config.Metadata[topology.InputsMetadataKey])
	listener, ok := streamset.Find(declared, "KV_"+topology.ListenerStateBucket)
	require.True(t, ok)
	require.False(t, listener.Protected)
	require.Equal(t, 20*time.Minute, listener.Config.MaxAge)
	tasks, ok := streamset.Find(declared, "KV_legion_tasks")
	require.True(t, ok)
	require.True(t, tasks.Protected, "EnsureStreams no longer makes the Legion task bucket")
	require.Equal(t, bus.Stream, declared[0].Name)
}

// tableRow is the row of topology.DeclaredFor at the session age of settings named name.
func tableRow(t *testing.T, settings streamset.Settings, name string) topology.Store {
	t.Helper()
	for _, store := range topology.DeclaredFor(topology.Inputs{SessionMaxAge: settings.SessionMaxAge}) {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return topology.Store{}
}

// Every declared row but the barrier is its row of topology.DeclaredFor at the settings' session
// age and copies, in every setting: the row's rendered configuration, its metadata among it, so its
// inputs stamp is the digest of that age and those copies (topology.InputsDigest), at the settings'
// copies, and on the notification stream at the settings' byte limit where they set one. Settings of
// no copies, a test fixture's, keep the digest of the table's own. A bucket's configuration is the
// row's at those copies, and BucketConfig answers it. The declared set holds no row the table does
// not. The control is a declared row at another session age, which is not the default age's row:
// the comparison reads the age the settings give.
func TestEveryDeclaredRowIsItsTopologyRow(t *testing.T) {
	t.Parallel()
	for _, settings := range []streamset.Settings{
		{},
		{Replicas: 3, SessionMaxAge: 3 * time.Hour},
		{Replicas: 1, SessionMaxAge: 3 * time.Hour},
		{Replicas: 5, StreamMaxBytes: 1 << 30, SessionMaxAge: 90 * time.Minute},
	} {
		inputs := topology.Inputs{SessionMaxAge: settings.SessionMaxAge, Replicas: settings.Replicas}
		table := topology.DeclaredFor(inputs)
		declared := streamset.Declared(settings)
		require.Len(t, declared, len(table)+1, "the declared set under %+v against the table and the barrier", settings)
		for _, store := range table {
			stream, ok := streamset.Find(declared, store.Name())
			require.True(t, ok, "the declared set under %+v lacks %s", settings, store.Name())
			require.Equal(t, topology.InputsDigest(inputs), stream.Config.Metadata[topology.InputsMetadataKey], "%s's inputs stamp under %+v", store.Name(), settings)
			want := store.Config()
			want.Replicas = max(settings.Replicas, 1)
			if store.Name() == topology.Stream && settings.StreamMaxBytes > 0 {
				want.MaxBytes = settings.StreamMaxBytes
			}
			require.Equal(t, want, stream.Config, "%s under %+v", store.Name(), settings)
			if store.Bucket == nil {
				require.Nil(t, stream.Bucket, "%s under %+v", store.Name(), settings)
				continue
			}
			bucket := *store.Bucket
			bucket.Replicas = max(settings.Replicas, 1)
			require.Equal(t, &bucket, stream.Bucket, "%s under %+v", store.Name(), settings)
			require.Equal(t, &bucket, streamset.BucketConfig(bucket.Bucket, settings), "BucketConfig of %s under %+v", bucket.Bucket, settings)
		}
	}
	require.Nil(t, streamset.BucketConfig("envoy_undeclared", streamset.Settings{}))

	later := streamset.Settings{SessionMaxAge: 3 * time.Hour}
	sessions := "KV_" + topology.SessionBucket
	at, _ := streamset.Find(streamset.Declared(later), sessions)
	require.NotEqual(t, tableRow(t, streamset.Settings{}, sessions).Config().MaxAge, at.Config.MaxAge, "control: the 3-hour session bucket")
	require.Equal(t, tableRow(t, later, sessions).Config().MaxAge, at.Config.MaxAge)
}

// rowWith is the declared row named name under settings with change applied to its configuration.
func rowWith(t *testing.T, settings streamset.Settings, name string, change func(*nats.StreamConfig)) streamset.Stream {
	t.Helper()
	stream, ok := streamset.Find(streamset.Declared(settings), name)
	require.True(t, ok, "no declared row %s", name)
	change(&stream.Config)
	return stream
}

// limitOf is the one difference of drift for setting, failing when there is not exactly one.
func limitOf(t *testing.T, drift []streamset.Difference, setting string) streamset.Difference {
	t.Helper()
	var found []streamset.Difference
	for _, d := range drift {
		if d.Setting == setting {
			found = append(found, d)
		}
	}
	require.Len(t, found, 1, "the %s differences of %v", setting, drift)
	return found[0]
}

// A byte, message or age limit is a raise from a finite deployed value to a larger one, or to
// none, and a Lowering from no limit (0 or less) to a finite one or from a finite one to a smaller
// one, on the notification stream, a bucket and another stream alike; Lowerings holds exactly the
// lowerings. A deployed copy count above the build's is no difference, though IsLowering reads the
// build's smaller count as a lowering, and one below it is a raise.
func TestDriftClassesLimitRaisesAndLowerings(t *testing.T) {
	t.Parallel()
	settings := streamset.Settings{Replicas: 3, StreamMaxBytes: 1 << 20}
	type row struct {
		name      string
		setting   string
		change    func(want, got *nats.StreamConfig)
		lowering  bool
		wantValue string
		gotValue  string
	}
	rows := []row{
		{bus.Stream, "max_bytes", func(_, got *nats.StreamConfig) { got.MaxBytes = 512 << 10 }, false, "1048576", "524288"},
		{bus.Stream, "max_bytes", func(_, got *nats.StreamConfig) { got.MaxBytes = -1 }, true, "1048576", "-1 (no limit)"},
		{bus.Stream, "max_bytes", func(_, got *nats.StreamConfig) { got.MaxBytes = 2 << 20 }, true, "1048576", "2097152"},
		{"KV_" + bus.WebhookRedeliveryBucket, "max_bytes", func(want, got *nats.StreamConfig) { want.MaxBytes, got.MaxBytes = 1<<20, 1<<10 }, false, "1048576", "1024"},
		{"KV_" + bus.WebhookRedeliveryBucket, "max_bytes", func(want, got *nats.StreamConfig) { want.MaxBytes, got.MaxBytes = 1<<20, -1 }, true, "1048576", "-1 (no limit)"},
		{"KV_" + bus.WebhookRedeliveryBucket, "max_bytes", func(want, got *nats.StreamConfig) { want.MaxBytes, got.MaxBytes = -1, 1<<10 }, false, "-1 (no limit)", "1024"},
		{topology.CIRevisionsStream, "max_bytes", func(want, got *nats.StreamConfig) { got.MaxBytes = want.MaxBytes / 2 }, false, "50776244224", "25388122112"},
		{topology.CIRevisionsStream, "max_bytes", func(want, got *nats.StreamConfig) { got.MaxBytes = 0 }, true, "50776244224", "0 (no limit)"},
		{topology.CIRevisionsStream, "max_msgs", func(want, got *nats.StreamConfig) { want.MaxMsgs, got.MaxMsgs = 100, 10 }, false, "100", "10"},
		{topology.CIRevisionsStream, "max_msgs", func(want, got *nats.StreamConfig) { want.MaxMsgs, got.MaxMsgs = 100, -1 }, true, "100", "-1 (no limit)"},
		{"KV_" + topology.ListenerStateBucket, "max_msgs", func(want, got *nats.StreamConfig) { want.MaxMsgs, got.MaxMsgs = 10, 100 }, true, "10", "100"},
		{"KV_" + topology.ListenerStateBucket, "max_age", func(_, got *nats.StreamConfig) { got.MaxAge = 10 * time.Minute }, false, "20m0s", "10m0s"},
		{"KV_" + topology.ListenerStateBucket, "max_age", func(_, got *nats.StreamConfig) { got.MaxAge = time.Hour }, true, "20m0s", "1h0m0s"},
		{"KV_" + topology.ListenerStateBucket, "max_age", func(_, got *nats.StreamConfig) { got.MaxAge = 0 }, true, "20m0s", "0s (no limit)"},
		{"KV_" + topology.ListenerStateBucket, "max_msgs_per_subject", func(_, got *nats.StreamConfig) { got.MaxMsgsPerSubject = 5 }, true, "1", "5"},
		{bus.Stream, "max_age", func(want, got *nats.StreamConfig) { got.MaxAge = 0 }, true, "", "0s (no limit)"},
	}
	for _, r := range rows {
		t.Run(r.name+"/"+r.setting+"/"+r.gotValue, func(t *testing.T) {
			stream, ok := streamset.Find(streamset.Declared(settings), r.name)
			require.True(t, ok)
			info := deployed(stream, 3)
			r.change(&stream.Config, &info.Config)
			d := limitOf(t, streamset.Drift(stream, info), r.setting)
			if r.wantValue != "" {
				require.Equal(t, r.wantValue, d.Want)
			}
			require.Equal(t, r.gotValue, d.Got)
			require.Equal(t, r.lowering, d.Lowering, "%v", d)
			require.Equal(t, !r.lowering, d.Raise, "%v", d)
			lowerings := streamset.Lowerings(stream, info)
			if r.lowering {
				require.Equal(t, []streamset.Difference{d}, lowerings)
			} else {
				require.Empty(t, lowerings)
			}
		})
	}

	// A deployment that sets no byte limit holds the notification stream to its row's: a smaller
	// one deployed is a raise, a larger one a Lowering.
	stream, _ := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 3}), bus.Stream)
	rowLimit := tableRow(t, streamset.Settings{}, topology.Stream).Config().MaxBytes
	require.Equal(t, rowLimit, stream.Config.MaxBytes)
	info := deployed(stream, 3)
	info.Config.MaxBytes = 4 << 20
	require.Equal(t, []streamset.Difference{{Setting: "max_bytes", Want: fmt.Sprint(rowLimit), Got: "4194304", Raise: true}}, streamset.Drift(stream, info))
	info.Config.MaxBytes = rowLimit + 1
	require.Equal(t, []streamset.Difference{{Setting: "max_bytes", Want: fmt.Sprint(rowLimit), Got: fmt.Sprint(rowLimit + 1), Lowering: true}}, streamset.Lowerings(stream, info))

	// Copies: IsLowering reads a smaller count as a lowering, Drift reports none above the count.
	require.True(t, streamset.IsLowering(3, 5))
	require.False(t, streamset.IsLowering(5, 3))
	require.True(t, streamset.IsLowering(1, -1))
	require.False(t, streamset.IsLowering(-1, 1))
	require.False(t, streamset.IsLowering(0, -1))
	for _, name := range []string{bus.Stream, "KV_" + topology.ListenerStateBucket, topology.CIRevisionsStream} {
		stream, _ := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 3}), name)
		require.Empty(t, streamset.Drift(stream, deployed(stream, 5)), "%s", name)
		require.Equal(t, []streamset.Difference{{Setting: "num_replicas", Want: "3", Got: "1", Raise: true}}, streamset.Drift(stream, deployed(stream, 1)), "%s", name)
	}
}

// A support flag nats-server changes on no update of an existing stream is Immutable, one of
// Lowerings, where a mutable difference of the same stream, its subjects, is neither.
func TestDriftNamesImmutableFlags(t *testing.T) {
	t.Parallel()
	settings := streamset.Settings{}
	for setting, change := range map[string]func(*nats.StreamConfig){
		"storage":       func(c *nats.StreamConfig) { c.Storage = nats.MemoryStorage },
		"sealed":        func(c *nats.StreamConfig) { c.Sealed = true },
		"allow_msg_ttl": func(c *nats.StreamConfig) { c.AllowMsgTTL = true },
		"deny_purge":    func(c *nats.StreamConfig) { c.DenyPurge = true },
	} {
		t.Run(setting, func(t *testing.T) {
			stream := rowWith(t, settings, topology.CIRevisionsStream, func(*nats.StreamConfig) {})
			info := deployed(stream, 1)
			change(&info.Config)
			d := limitOf(t, streamset.Drift(stream, info), setting)
			require.True(t, d.Immutable, "%v", d)
			require.False(t, d.Raise)
			require.Equal(t, []streamset.Difference{d}, streamset.Lowerings(stream, info))
		})
	}
	stream := rowWith(t, settings, topology.CIRevisionsStream, func(*nats.StreamConfig) {})
	info := deployed(stream, 1)
	info.Config.Subjects = append(info.Config.Subjects, "odd.>")
	d := limitOf(t, streamset.Drift(stream, info), "subjects")
	require.False(t, d.Immutable || d.Lowering || d.Raise, "%v", d)
	require.Empty(t, streamset.Lowerings(stream, info))
}

// The session consumers' records bucket declares a per-message TTL (its topology row's
// AllowMsgTTL): deployed with it, Drift names no allow_msg_ttl, so streams check passes the table's
// own bucket; deployed without it, the TTL is a raise, which nats-server takes in an update; and a
// row that declares none still reads a deployed TTL as Immutable (TestDriftNamesImmutableFlags).
func TestADeclaredMessageTTLIsNoDriftAndItsAbsenceARaise(t *testing.T) {
	t.Parallel()
	stream := rowWith(t, streamset.Settings{}, "KV_"+topology.SessionConsumersBucket, func(*nats.StreamConfig) {})
	require.True(t, stream.Config.AllowMsgTTL, "the records bucket's row declares no per-message TTL")
	info := deployed(stream, 1)
	for _, d := range streamset.Drift(stream, info) {
		require.NotEqual(t, "allow_msg_ttl", d.Setting, "a deployed TTL the row declares drifts: %v", d)
	}
	info.Config.AllowMsgTTL = false
	d := limitOf(t, streamset.Drift(stream, info), "allow_msg_ttl")
	require.Equal(t, streamset.Difference{Setting: "allow_msg_ttl", Want: "true", Got: "false", Raise: true}, d)
	require.Empty(t, streamset.Lowerings(stream, info))
}

// An Info decoded from a STREAM.INFO answer keeps the answer's top-level ts, the server's clock
// when it gathered the info, which nats.go v1.55.0's StreamInfo drops, beside every field nats.go
// decodes and config.allow_msg_schedules. An answer with no ts decodes to a zero TimeStamp, which
// a reader that needs the server's time refuses. The control is nats.go's own StreamInfo, which
// decodes the same answer without it.
func TestAnInfoKeepsTheAnswersServerTime(t *testing.T) {
	t.Parallel()
	const answer = `{"config":{"name":"KV_roles","allow_msg_schedules":true},"created":"2026-01-02T03:04:05Z",` +
		`"state":{"last_seq":7},"cluster":{"leader":"n1","leader_since":"2026-01-02T03:04:06Z"},"ts":"2026-01-02T03:04:07.123456789Z"}`
	var info streamset.Info
	require.NoError(t, json.Unmarshal([]byte(answer), &info))
	require.Equal(t, time.Date(2026, 1, 2, 3, 4, 7, 123456789, time.UTC), info.TimeStamp)
	require.Equal(t, "KV_roles", info.Config.Name)
	require.Equal(t, uint64(7), info.State.LastSeq)
	require.True(t, info.AllowMsgSchedules)
	require.Equal(t, "n1", info.Cluster.Leader)

	var none streamset.Info
	require.NoError(t, json.Unmarshal([]byte(`{"config":{"name":"KV_roles"}}`), &none))
	require.True(t, none.TimeStamp.IsZero(), "an answer with no ts decoded the time %s", none.TimeStamp)
	for _, malformed := range []string{
		`{"config":{"name":"KV_roles"},"ts":"not a server time"}`,
		`{"config":{"name":"KV_roles"},"ts":42}`,
	} {
		require.Error(t, json.Unmarshal([]byte(malformed), &none), "malformed ts must not become an unverified zero time")
	}

	var plain nats.StreamInfo
	require.NoError(t, json.Unmarshal([]byte(answer), &plain))
	require.Equal(t, info.StreamInfo, plain, "the embedded StreamInfo is nats.go's own decode")
}

// A row's allow_atomic (topology.Store.AllowAtomic) reaches its declared stream through the row
// conversion (streamset.Row), on a stream row and a bucket row alike, and a create of it carries
// the flag beside the row's configuration (CreateConfig); a row that declares none carries none.
// An update keeps the allow_atomic and allow_msg_schedules the deployed stream holds
// (Info.UpdateConfig), whatever the row declares. No row of the table declares the flag.
func TestARowCarriesItsAllowAtomic(t *testing.T) {
	t.Parallel()
	wire := func(config topology.WireConfig) map[string]json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(config)
		require.NoError(t, err)
		var keys map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &keys))
		return keys
	}
	for _, store := range []topology.Store{
		{Stream: &nats.StreamConfig{Name: "ATOMIC_PROFILE", Subjects: []string{"atomic.profile.>"}, MaxBytes: 1 << 20}},
		{Bucket: &nats.KeyValueConfig{Bucket: "atomic_profile", MaxBytes: 1 << 20}},
	} {
		plain := streamset.Row(store, streamset.Settings{})
		require.False(t, plain.AllowAtomicPublish, "%s declares no allow_atomic", store.Name())
		require.NotContains(t, wire(plain.CreateConfig()), "allow_atomic", "the create of %s", store.Name())

		store.AllowAtomic = true
		atomic := streamset.Row(store, streamset.Settings{})
		require.True(t, atomic.AllowAtomicPublish, "%s's row declares allow_atomic", store.Name())
		require.Equal(t, store.Name(), atomic.Name)
		require.Equal(t, store.Config().MaxBytes, atomic.Config.MaxBytes, "%s", store.Name())
		create := wire(atomic.CreateConfig())
		require.JSONEq(t, "true", string(create["allow_atomic"]), "the create of %s", store.Name())
		require.JSONEq(t, `"`+store.Name()+`"`, string(create["name"]), "the create of %s", store.Name())
	}

	config := nats.StreamConfig{Name: "ATOMIC_PROFILE"}
	held := streamset.Info{StreamInfo: nats.StreamInfo{Config: config}, AllowAtomicPublish: true, AllowMsgSchedules: true}
	kept := wire(held.UpdateConfig(config))
	require.JSONEq(t, "true", string(kept["allow_atomic"]), "the update dropped the deployed allow_atomic")
	require.JSONEq(t, "true", string(kept["allow_msg_schedules"]), "the update dropped the deployed allow_msg_schedules")
	none := wire(streamset.Info{StreamInfo: nats.StreamInfo{Config: config}}.UpdateConfig(config))
	require.NotContains(t, none, "allow_atomic")
	require.NotContains(t, none, "allow_msg_schedules")

	for _, stream := range streamset.Declared(streamset.Settings{}) {
		require.False(t, stream.AllowAtomicPublish, "the table's row %s declares allow_atomic", stream.Name)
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
		bucket := &nats.KeyValueConfig{
			Bucket: "legion_tasks", History: 1, Storage: nats.FileStorage, Replicas: max(replicas, 1),
			MaxBytes: 64 << 20,
		}
		require.Equal(t, bucket, stream.Bucket)
		config := (topology.Store{Bucket: bucket}).Config()
		config.Metadata = map[string]string{
			topology.VersionMetadataKey: topology.Version,
			topology.InputsMetadataKey:  topology.InputsDigest(topology.Inputs{Replicas: replicas}),
		}
		require.Equal(t, config, stream.Config)
	}
}
