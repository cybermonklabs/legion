//go:build natslive

package privatelist

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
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
	seq, err := kvpublish.Update(testnats.Context(h.t), h.admin, syncedSubject, []byte(writtenAt),
		testnats.LastSequence(h.t, h.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey))
	require.NoError(h.t, err)
	return seq
}

func (h hub) read() (visible.PrivateList, error) { return h.readBy(h.admin) }

func (h hub) readBy(conn *nats.Conn) (visible.PrivateList, error) {
	h.t.Helper()
	got, err := read(testnats.Context(h.t), bus.JetStreamAPI{Requests: conn}, time.Now, func(string, bus.StreamValue) {})
	return got.PrivateList, err
}

func (h hub) writes(url string, says bus.ProjectPrivacy) bus.PrivateProjectsSync {
	h.t.Helper()
	writer, err := bus.ConnectPrivateProjects([]string{url}, bus.WithName("private-projects-writer"),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	require.NoError(h.t, err)
	defer writer.Close()
	synced, err := writer.Sync(testnats.Context(h.t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		return map[string]bus.ProjectPrivacy{"PRJ": says}, nil
	})
	require.NoError(h.t, err)
	return synced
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
		require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: projects}, got)
	}
	project := h.hide("PRJ", "123 preparing")
	h.hide(bus.PrivateProjectsSyncedKey, writtenAt)
	requireList(ErrProvenance)
	h.finishList()
	requireList(nil, "PRJ")

	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.admin, prefix+"PRJ", project))
	requireList(nil)

	h.hide("PRJ", "124 committed")
	require.NoError(t, kvpublish.Remove(testnats.Context(t), h.admin, prefix+"PRJ"))
	requireList(ErrProvenance)

	project = h.hide("PRJ", "x")
	requireList(nil, "PRJ")
	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.admin, prefix+"PRJ", project))
	_, err := kvpublish.UpdateHeaders(testnats.Context(t), h.admin, stream, syncedSubject, []byte(writtenAt), map[string][]string{"Other": {"1"}}, h.finishList())
	require.NoError(t, err)
	requireList(ErrProvenance)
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
	for _, step := range []struct {
		revision int64
		state    string
		stored   string
		projects []string
	}{
		{123, "preparing", "123 preparing", []string{"PRJ"}},
		{124, "committed", "124 committed", []string{"PRJ"}},
		{125, "cancelled", "", nil},
	} {
		synced := h.writes(h.cluster.URLs()[0], bus.ProjectPrivacy{Explained: true, Newest: step.revision, NewestState: step.state})
		require.True(t, synced.Compared, step.state)
		value, err := js.GetLastMsg(stream, prefix+"PRJ")
		require.NoError(t, err, step.state)
		require.Equal(t, step.stored, string(value.Data), step.state)
		got, err := h.read()
		require.NoError(t, err, step.state)
		require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: step.projects}, got, step.state)
	}
}

func TestAPassOfTheWriterGivesTheListAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key, state string
		projects         []string
	}{
		{"a_private_project", "PRJ", "committed", []string{"PRJ"}},
		{"an_old_deletion", "PRJ", "cancelled", nil},
		{"the_completion_marker", bus.PrivateProjectsSyncedKey, "committed", []string{"PRJ"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.createList("private-a")
			url := h.cluster.URLs()[0]
			says := bus.ProjectPrivacy{Explained: true, Newest: 1, NewestState: "committed"}
			h.writes(url, says)
			if row.state == "cancelled" {
				says.Newest, says.NewestState = 2, row.state
				h.writes(url, says)
			}
			js, err := h.admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			newest := func() uint64 {
				message, err := js.GetLastMsg(stream, prefix+row.key)
				if err != nil {
					return 0
				}
				return message.Sequence
			}
			damaged := newest()
			require.NotZero(t, damaged)
			unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
			unread.FailWhere(func(asked bustest.StoredRead) bool {
				return asked.Seq == damaged || asked.Subject == prefix+row.key && newest() == damaged
			})
			conn := testnats.Connect(t, unread.URL())
			t.Cleanup(conn.Close)
			got, err := h.readBy(conn)
			require.ErrorIs(t, err, bus.ErrUnreadableSubject)
			require.Equal(t, visible.PrivateList{}, got)
			h.writes(unread.URL(), says)
			got, err = h.readBy(conn)
			require.NoError(t, err)
			require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: row.projects}, got)
		})
	}
}
