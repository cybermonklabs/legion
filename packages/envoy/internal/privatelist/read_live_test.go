//go:build natslive

package privatelist

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/topology"
)

const syncedSubject = prefix + bus.PrivateProjectsSyncedKey

type hub struct {
	t       *testing.T
	cluster *testnats.Cluster
	admin   *nats.Conn
}

func startHub(t *testing.T) hub {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	return hub{t: t, cluster: cluster, admin: admin}
}

func (h hub) createList(store string) {
	h.t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() == stream {
			config := row.Config()
			config.Metadata = map[string]string{bus.StreamIDMetadataKey: store}
			h.cluster.CreateStream(h.t, config)
		}
	}
	h.cluster.AwaitBucket(h.t, bus.PrivateProjectsBucket)
}

func (h hub) hide(project, value string) uint64 {
	h.t.Helper()
	seq, err := kvpublish.Put(testnats.Context(h.t), h.admin, prefix+project, []byte(value))
	require.NoError(h.t, err)
	return seq
}

func (h hub) finishList() uint64 {
	h.t.Helper()
	seq, err := kvpublish.Update(testnats.Context(h.t), h.admin, syncedSubject, []byte("2026-12-30T00:00:00Z"),
		testnats.LastSequence(h.t, h.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey))
	require.NoError(h.t, err)
	return seq
}

func (h hub) read() (List, error) {
	h.t.Helper()
	got, err := read(testnats.Context(h.t), bus.JetStreamAPI{Requests: h.admin}, time.Now, func(string, bus.StreamValue) {})
	return got.List, err
}

func TestTheListNeedsTheHeadersOfConditionalWrites(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	requireList := func(want error, projects ...string) {
		t.Helper()
		got, err := h.read()
		require.ErrorIs(t, err, want)
		if want != nil {
			require.Equal(t, partial, got)
			return
		}
		require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: projects}, got.PrivateList)
	}
	project := h.hide("PRJ", "123 preparing")
	h.hide(bus.PrivateProjectsSyncedKey, "not a time")
	requireList(ErrProvenance)
	h.finishList()
	requireList(nil, "PRJ")

	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.admin, prefix+"PRJ", project))
	requireList(nil)

	h.hide("PRJ", "124 committed")
	require.NoError(t, kvpublish.Remove(testnats.Context(t), h.admin, prefix+"PRJ"))
	requireList(ErrProvenance)

	project = h.hide("PRJ", "125 preparing []")
	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.admin, prefix+"PRJ", project))
	_, err := kvpublish.UpdateHeaders(testnats.Context(t), h.admin, syncedSubject, nil, map[string][]string{"Other": {"1"}}, h.finishList())
	require.NoError(t, err)
	requireList(ErrProvenance)
}

func TestTheChannelsOfAPrivateProjectAreRead(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	want := map[string][]string{"NONE": {}, "SOME": {"C0123456789", "C9876543210"}, "UNKNOWN": nil}
	for project, channels := range want {
		h.hide(project, string(privacyentry.Encode(privacyentry.Entry{Revision: 126, State: privacyentry.Committed, SlackChannels: channels})))
	}
	h.finishList()
	got, err := h.read()
	require.NoError(t, err)
	require.Equal(t, List{visible.PrivateList{State: visible.ListWhole, Projects: []string{"NONE", "SOME", "UNKNOWN"}}, want}, got)
}

func TestTheListIsWhatItsWriterStored(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.cluster.CreateStream(t, nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "log-a"},
	})
	h.createList("private-a")
	js, err := h.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	writer, err := bus.ConnectPrivateProjects(h.cluster.URLs(), bus.WithName("private-projects-writer"),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	for _, step := range []struct {
		revision int64
		state    string
		stored   string
		projects []string
	}{
		{123, privacyentry.Preparing, "123 preparing", []string{"PRJ"}},
		{124, privacyentry.Committed, "124 committed", []string{"PRJ"}},
		{125, privacyentry.Cancelled, "", nil},
	} {
		synced, err := writer.Sync(testnats.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
			return map[string]bus.ProjectPrivacy{"PRJ": {Explained: true, Newest: step.revision, NewestState: step.state}}, nil
		})
		require.NoError(t, err, step.state)
		require.True(t, synced.Compared, step.state)
		value, err := js.GetLastMsg(stream, prefix+"PRJ")
		require.NoError(t, err, step.state)
		require.Equal(t, step.stored, string(value.Data), step.state)
		got, err := h.read()
		require.NoError(t, err, step.state)
		require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: step.projects}, got.PrivateList, step.state)
	}
}
