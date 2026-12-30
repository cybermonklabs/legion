//go:build natslive

package markstore_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/topology"
)

const (
	stream = "KV_" + native.MarksBucket
	owner  = "theorem-session"
	first  = "11111111111111111111111111111111"
	second = "22222222222222222222222222222222"
)

var owners = marks.Owners{owner: {}}

type rig struct {
	conn  *nats.Conn
	js    nats.JetStreamContext
	store *markstore.Store
}

func open(t *testing.T, url, identity string, maxBytes int64) rig {
	t.Helper()
	conn := testnats.Connect(t, url, nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	js, err := conn.JetStream()
	require.NoError(t, err)
	r := rig{conn: conn, js: js, store: over(t, conn)}
	r.make(t, identity, maxBytes)
	return r
}

func over(t *testing.T, conn *nats.Conn) *markstore.Store {
	t.Helper()
	store, err := markstore.New(conn, "markstore_test", nil)
	require.NoError(t, err)
	return store
}

func completeKey(t *testing.T) string {
	t.Helper()
	key, err := native.CompleteKey(owner)
	require.NoError(t, err)
	return key
}

func (r rig) make(t *testing.T, identity string, maxBytes int64) {
	t.Helper()
	row, err := topology.SessionMarks(identity, 1)
	require.NoError(t, err)
	settings := *row.Stream
	if maxBytes > 0 {
		settings.MaxBytes = maxBytes
	}
	if err := r.js.DeleteStream(stream); err != nil {
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	}
	_, err = r.js.AddStream(&settings)
	require.NoError(t, err)
}

func (r rig) read(t *testing.T, session string) markstore.Reading {
	t.Helper()
	reading, err := r.store.Read(testwait.Context(t), owner, session)
	require.NoError(t, err)
	return reading
}

func (r rig) standing(t *testing.T, session string) (marks.Standing, native.Mark) {
	t.Helper()
	return r.read(t, session).Judge(owners)
}

func endsAs(id string) native.Mark {
	return native.Mark{State: native.MarkStateEnded, ID: id, At: time.Now(), Reason: native.MarkEndResumed}
}

func standsAs(id string) native.Mark {
	return native.Mark{State: native.MarkStateStands, ID: id, At: time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC), Host: "host", Title: "title"}
}

func (r rig) lifetime(t *testing.T, session string) string {
	t.Helper()
	key, err := native.MarkKey(owner, session)
	require.NoError(t, err)
	stored, err := r.js.GetLastMsg(stream, "$KV."+native.MarksBucket+"."+key)
	require.NoError(t, err)
	return stored.Header.Get("Nats-TTL")
}

func (r rig) set(t *testing.T, session, id string) uint64 {
	t.Helper()
	revision, err := r.store.Set(testwait.Context(t), r.read(t, session), standsAs(id))
	require.NoError(t, err)
	return revision
}

func (r rig) complete(t *testing.T) {
	t.Helper()
	_, err := r.store.SetOwnerGone(testwait.Context(t), r.read(t, ""))
	require.NoError(t, err)
}

func TestTheStoreOnThreeServers(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	r := open(t, cluster.URL(), "identity-a", 0)

	t.Run("a write is refused once its key has changed", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		r.complete(t)
		empty := r.read(t, "ses_a")
		_, err := r.store.Set(ctx, empty, standsAs(first))
		require.NoError(t, err)
		_, err = r.store.Set(ctx, empty, standsAs(second))
		require.ErrorIs(t, err, markstore.ErrChanged, "a first write over a mark that has come since")

		held := r.read(t, "ses_a")
		r.set(t, "ses_a", second)
		_, err = r.store.End(ctx, held, native.MarkEndResumed, time.Now())
		require.ErrorIs(t, err, markstore.ErrChanged, "an end of the mark before")
		_, err = r.store.Set(ctx, held, standsAs(first))
		require.ErrorIs(t, err, markstore.ErrChanged, "a mark over one that has changed since")
		standing, mark := r.standing(t, "ses_a")
		require.Equal(t, marks.Stands, standing)
		require.Equal(t, second, mark.ID)
	})

	t.Run("an end stays until its owner has written its own over it", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		r.complete(t)
		r.set(t, "ses_a", first)
		_, err := r.store.End(ctx, r.read(t, "ses_a"), native.MarkEndOperator, time.Now())
		require.NoError(t, err)
		standing, mark := r.standing(t, "ses_a")
		require.Equal(t, marks.Ended, standing)
		require.Equal(t, native.MarkEndOperator, mark.Reason)
		require.Equal(t, first, mark.ID)
		require.Empty(t, r.lifetime(t, "ses_a"))
		_, err = r.store.End(ctx, r.read(t, "ses_b"), native.MarkEndSession, time.Now())
		require.ErrorIs(t, err, markstore.ErrNoMark)
		_, err = r.store.End(ctx, r.read(t, "ses_b"), native.MarkEndOperator, time.Now())
		require.NoError(t, err)
		standing, mark = r.standing(t, "ses_b")
		require.Equal(t, marks.Ended, standing)
		require.Equal(t, native.UndecodableMarkID, mark.ID, "the servers can have lost the mark that the operator means")
	})

	t.Run("each reading says when the store took the entry", func(t *testing.T) { readingsSayWhen(t, r) })

	t.Run("a full store refuses a mark", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 20_000)
		filler := strings.Repeat("x", 1_000)
		for i := range 40 {
			if _, err := r.js.Publish(fmt.Sprintf("$KV.%s.filler.%d", native.MarksBucket, i), []byte(filler)); err != nil {
				break
			}
		}
		var err error
		for i := range 10 {
			mark := standsAs(first)
			mark.Title = strings.Repeat("t", native.MarkTitleMaxBytes)
			if _, err = r.store.Set(ctx, r.read(t, fmt.Sprintf("ses_%d", i)), mark); err != nil {
				break
			}
		}
		var outage *markstore.Outage
		require.ErrorAs(t, err, &outage)
	})

	t.Run("in a new store a missing mark is unknown until its owner is back", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		r.complete(t)
		r.set(t, "ses_a", first)
		news, err := r.store.Since(ctx, markstore.Position{})
		require.NoError(t, err)
		require.Len(t, news.Entries, 1)
		require.True(t, r.read(t, "").IsComplete())

		r.make(t, "identity-b", 0)
		standing, _ := r.standing(t, "ses_a")
		require.Equal(t, marks.Unknown, standing)
		require.False(t, r.read(t, "").IsComplete())
		revision := r.set(t, "ses_b", second)
		require.LessOrEqual(t, revision, news.Next.Number, "the new store counts from 1 again")
		again, err := r.store.Since(ctx, news.Next)
		require.NoError(t, err)
		require.True(t, again.IsWhole)
		require.Len(t, again.Entries, 1)
		require.Equal(t, "ses_b", again.Entries[0].Session)
		require.Equal(t, "identity-b", again.Next.Store)

		r.complete(t)
		standing, _ = r.standing(t, "ses_a")
		require.Equal(t, marks.Absent, standing)
	})

	t.Run("since gives each mark once, and every one where the numbers fell back or the store is new", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		r.set(t, "ses_a", first)
		r.set(t, "ses_b", second)
		r.complete(t)
		news, err := r.store.Since(ctx, markstore.Position{})
		require.NoError(t, err)
		require.True(t, news.IsWhole)
		require.Len(t, news.Entries, 2)
		require.Equal(t, uint64(3), news.Next.Number)

		quiet, err := r.store.Since(ctx, news.Next)
		require.NoError(t, err)
		require.Equal(t, markstore.News{Next: news.Next}, quiet)

		_, err = r.store.End(ctx, r.read(t, "ses_a"), native.MarkEndOperator, time.Now())
		require.NoError(t, err)
		ended, err := r.store.Since(ctx, news.Next)
		require.NoError(t, err)
		require.Len(t, ended.Entries, 1)
		require.Equal(t, owner, ended.Entries[0].Owner)
		require.Equal(t, "ses_a", ended.Entries[0].Session)

		for _, from := range []markstore.Position{
			{Store: "identity-a", Number: 1_000},
			{Store: "identity-before", Number: news.Next.Number},
		} {
			all, err := r.store.Since(ctx, from)
			require.NoError(t, err)
			require.True(t, all.IsWhole, "%+v", from)
			require.Len(t, all.Entries, 2, "%+v", from)
		}
	})

	t.Run("a mark that cannot be decoded is unknown and counted, and can be ended", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		r.complete(t)
		registry := &metrics.Registry{}
		counting, err := markstore.New(r.conn, "counting", bus.RegisterUnreadableSubjects(registry))
		require.NoError(t, err)
		counted := func() string {
			_, err := counting.Read(ctx, owner, "ses_a")
			require.NoError(t, err)
			return string(registry.Text("envoy_unreadable_subject_total"))
		}
		require.Contains(t, counted(), `{stream="KV_envoy_session_marks",writer="counting"} 0`)
		key, err := native.MarkKey(owner, "ses_a")
		require.NoError(t, err)
		_, err = r.js.Publish("$KV."+native.MarksBucket+"."+key, []byte(`{"state":"later"}`))
		require.NoError(t, err)
		standing, _ := r.standing(t, "ses_a")
		require.Equal(t, marks.Unknown, standing)
		require.Contains(t, counted(), `writer="counting"} 1`)
		news, err := counting.Since(ctx, markstore.Position{Store: "identity-a", Number: 1})
		require.NoError(t, err)
		require.False(t, news.IsWhole)
		require.Contains(t, counted(), `writer="counting"} 3`, "one for Since and one for Read")
		_, err = r.js.Publish("$KV."+native.MarksBucket+"."+completeKey(t), []byte(`{"store":7}`))
		require.NoError(t, err)
		require.Contains(t, counted(), `writer="counting"} 5`)
		for _, from := range []struct {
			position markstore.Position
			counted  int
		}{{markstore.Position{}, 6}, {markstore.Position{Store: "identity-a", Number: 1}, 8}} {
			news, err := counting.Since(ctx, from.position)
			require.NoError(t, err)
			require.True(t, news.IsWhole)
			require.Contains(t, string(registry.Text("envoy_unreadable_subject_total")), fmt.Sprintf(`writer="counting"} %d`, from.counted), "one count for each read: the second call reads the new marks, then all")
		}
		_, err = counting.MarksOf(ctx, owner)
		require.NoError(t, err)
		require.Contains(t, string(registry.Text("envoy_unreadable_subject_total")), `writer="counting"} 9`)
		_, err = r.store.End(ctx, r.read(t, "ses_a"), native.MarkEndOperator, time.Now())
		require.NoError(t, err)
		standing, mark := r.standing(t, "ses_a")
		require.Equal(t, marks.Ended, standing)
		require.Equal(t, native.MarkEndOperator, mark.Reason)
	})

	t.Run("a write belongs to the connection of its reading", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		r.complete(t)
		held := r.read(t, "ses_a")
		require.NoError(t, r.conn.ForceReconnect())
		testwait.Eventually(t, "the connection is back", func() bool { return r.conn.Stats().Reconnects > 0 && r.conn.IsConnected() })
		_, err := r.store.Set(ctx, held, standsAs(first))
		require.ErrorIs(t, err, markstore.ErrReconnected)
		standing, _ := r.standing(t, "ses_a")
		require.Equal(t, marks.Absent, standing)
	})

	t.Run("a reading of another connection ends no mark of a new store", func(t *testing.T) {
		ctx := testwait.Context(t)
		r.make(t, "identity-a", 0)
		former := over(t, testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1)))
		revision := r.set(t, "ses_a", first)
		held, err := former.Read(ctx, owner, "ses_a")
		require.NoError(t, err)
		r.make(t, "identity-b", 0)
		latter := over(t, testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1)))
		require.Equal(t, revision, r.set(t, "ses_a", second), "the new store counts from 1 again")
		_, err = latter.End(ctx, held, native.MarkEndResumed, time.Now())
		require.ErrorIs(t, err, markstore.ErrReconnected)
		standing, mark := r.read(t, "ses_a").Judge(owners)
		require.Equal(t, marks.Stands, standing)
		require.Equal(t, second, mark.ID)
	})

	t.Run("a key that the store lists and does not return is no missing mark", func(t *testing.T) {
		r.make(t, "identity-a", 0)
		r.complete(t)
		key, err := native.MarkKey(owner, "ses_a")
		require.NoError(t, err)
		unreadable := "$KV." + native.MarksBucket + "." + key
		unreadableComplete := "$KV." + native.MarksBucket + "." + completeKey(t)
		relay := testnats.StartPublishRewriteRelayOn(t, cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+stream, func(data []byte) ([]byte, error) {
			var request map[string]any
			if err := json.Unmarshal(data, &request); err != nil ||
				request["next_by_subj"] == nil && request["last_by_subj"] != unreadable && request["last_by_subj"] != unreadableComplete {
				return data, err
			}
			return []byte(`{"last_by_subj":"$KV.` + native.MarksBucket + `.nothing"}`), nil
		})
		relayed := testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1))
		behind := over(t, relayed)
		ctx := testwait.Context(t)
		empty, err := behind.Read(ctx, owner, "ses_a")
		require.NoError(t, err)
		standing, _ := empty.Judge(nil)
		require.Equal(t, marks.Absent, standing)

		r.set(t, "ses_a", first)
		hidden, err := behind.Read(ctx, owner, "ses_a")
		require.NoError(t, err)
		standing, _ = hidden.Judge(nil)
		require.Equal(t, marks.Unknown, standing)
		_, err = behind.End(ctx, hidden, native.MarkEndOperator, time.Now())
		require.ErrorIs(t, err, bus.ErrUnreadableSubject)
		for _, at := range []markstore.Reading{empty, hidden} {
			_, err = behind.Set(ctx, at, standsAs(second))
			require.ErrorIs(t, err, bus.ErrUnreadableSubject, "a first write does not pass over it")
			var refused *markstore.Refused
			require.ErrorAs(t, err, &refused)
		}

		r.set(t, "ses_b", second)
		before, err := r.store.Since(ctx, markstore.Position{})
		require.NoError(t, err)
		r.set(t, "ses_c", first)
		for _, from := range []markstore.Position{{}, before.Next} {
			news, err := behind.Since(ctx, from)
			require.NoError(t, err)
			require.True(t, news.IsWhole)
			judged := map[string]marks.Standing{}
			for _, entry := range news.Entries {
				judged[entry.Session], _ = entry.Judge()
			}
			require.Equal(t, map[string]marks.Standing{"ses_a": marks.Unknown, "ses_b": marks.Stands, "ses_c": marks.Stands}, judged, "from %+v", from)
		}

		beside, err := behind.Read(ctx, owner, "ses_b")
		require.NoError(t, err)
		require.False(t, beside.IsComplete())
		_, err = behind.SetOwnerGone(ctx, beside)
		require.ErrorIs(t, err, bus.ErrUnreadableSubject)
		_, err = behind.End(ctx, beside, native.MarkEndOperator, time.Now())
		require.NoError(t, err, "an end needs no complete key")
		standing, mark := r.standing(t, "ses_a")
		require.Equal(t, marks.Stands, standing)
		require.Equal(t, first, mark.ID)

		for _, subject := range []string{unreadable, unreadableComplete} {
			stored, err := r.js.GetLastMsg(stream, subject)
			require.NoError(t, err)
			require.NoError(t, r.js.DeleteMsg(stream, stored.Sequence))
		}
		_, err = behind.End(ctx, hidden, native.MarkEndOperator, time.Now())
		require.ErrorIs(t, err, bus.ErrUnreadableSubject, "an end of a mark that nobody has read")
		_, err = behind.Set(ctx, hidden, standsAs(second))
		require.ErrorIs(t, err, bus.ErrUnreadableSubject)
		_, err = behind.SetOwnerGone(ctx, beside)
		require.ErrorIs(t, err, bus.ErrUnreadableSubject)
		standing, _ = r.standing(t, "ses_a")
		require.Equal(t, marks.Unknown, standing)
		require.Zero(t, r.read(t, "ses_a").Mark)

		require.NoError(t, relayed.ForceReconnect())
		testwait.Eventually(t, "the connection is back", func() bool { return relayed.Stats().Reconnects > 0 && relayed.IsConnected() })
		_, err = behind.Set(ctx, hidden, standsAs(second))
		require.ErrorIs(t, err, markstore.ErrReconnected, "a reading of a connection that is gone says nothing")
	})
	t.Run("a reading that fails has counted the mark that it could not decode", func(t *testing.T) {
		r.make(t, "identity-a", 0)
		key, err := native.MarkKey(owner, "ses_a")
		require.NoError(t, err)
		_, err = r.js.Publish("$KV."+native.MarksBucket+"."+key, []byte(`{"state":"later"}`))
		require.NoError(t, err)
		r.set(t, "ses_b", first)
		relay := testnats.StartPublishRewriteRelayOn(t, cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+stream, func(data []byte) ([]byte, error) {
			var request struct {
				Seq uint64 `json:"seq"`
			}
			if err := json.Unmarshal(data, &request); err != nil || request.Seq < 2 {
				return data, err
			}
			return []byte(`{"seq":"none"}`), nil
		})
		registry := &metrics.Registry{}
		counting, err := markstore.New(testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), "counting", bus.RegisterUnreadableSubjects(registry))
		require.NoError(t, err)
		ctx := testwait.Context(t)
		var outage *markstore.Outage
		_, err = counting.Since(ctx, markstore.Position{})
		require.ErrorAs(t, err, &outage)
		require.Contains(t, string(registry.Text("envoy_unreadable_subject_total")), `writer="counting"} 1`)
		_, err = counting.MarksOf(ctx, owner)
		require.ErrorAs(t, err, &outage)
		require.Contains(t, string(registry.Text("envoy_unreadable_subject_total")), `writer="counting"} 2`)
	})

	t.Run("a first write while the store is gone is no refusal", func(t *testing.T) {
		r.make(t, "identity-a", 0)
		empty := r.read(t, "ses_a")
		require.NoError(t, r.js.DeleteStream(stream))
		var outage *markstore.Outage
		_, err := r.store.Set(testwait.Context(t), empty, standsAs(first))
		require.ErrorAs(t, err, &outage)
	})
}

func readingsSayWhen(t *testing.T, r rig) {
	t.Helper()
	ctx := testwait.Context(t)
	r.make(t, "identity-a", 0)
	r.set(t, "ses_a", first)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	_, err := r.store.End(ctx, r.read(t, "ses_a"), native.MarkEndMoved, at)
	require.NoError(t, err)
	took := map[string]times{"ses_a": {at: at}}
	for _, session := range []string{"ses_a", "ses_b"} {
		key, err := native.MarkKey(owner, session)
		require.NoError(t, err)
		subject := "$KV." + native.MarksBucket + "." + key
		if session == "ses_b" {
			removal := nats.NewMsg(subject)
			removal.Header.Set("KV-Operation", "DEL")
			_, err = r.js.PublishMsg(removal)
			require.NoError(t, err)
		}
		stored, err := r.js.GetLastMsg(stream, subject)
		require.NoError(t, err)
		took[session] = times{took[session].at, stored.Time}
	}
	same := func(_, answer []byte) []byte { return answer }
	listedAlone := func(request, answer []byte) []byte {
		if bytes.Contains(request, []byte("next_by_subj")) {
			return []byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`)
		}
		return answer
	}
	reads := map[string]func(*markstore.Store) (map[string]times, error){
		"Read": func(store *markstore.Store) (map[string]times, error) {
			a, err := store.Read(ctx, owner, "ses_a")
			if err != nil {
				return nil, err
			}
			b, err := store.Read(ctx, owner, "ses_b")
			return map[string]times{"ses_a": timesOf(a.Mark), "ses_b": timesOf(b.Mark)}, err
		},
		"Since": func(store *markstore.Store) (map[string]times, error) {
			news, err := store.Since(ctx, markstore.Position{})
			return timesOfEach(news.Entries), err
		},
		"MarksOf": func(store *markstore.Store) (map[string]times, error) {
			entries, err := store.MarksOf(ctx, owner)
			return timesOfEach(entries), err
		},
	}
	for name, read := range reads {
		for way, answers := range map[string]func(_, _ []byte) []byte{"": same, ", by the index alone": listedAlone} {
			got, err := read(over(t, testnats.Connect(t, testnats.StartRewritingAnswers(t, r.conn, answers), nats.ReconnectBufSize(-1))))
			require.NoError(t, err, name+way)
			want := maps.Clone(took)
			if way != "" && name != "Read" {
				delete(want, "ses_b")
			}
			require.Equal(t, want, got, name+way)
		}
	}
	require.Zero(t, r.read(t, "ses_c").Mark, "a key that is missing")
}

type times struct{ at, stored time.Time }

func timesOf(value markstore.Value) times {
	end, _ := native.DecodeMark(value.Data)
	return times{end.At, value.Stored}
}

func timesOfEach(entries []markstore.Entry) map[string]times {
	each := map[string]times{}
	for _, entry := range entries {
		each[entry.Session] = timesOf(entry.Value)
	}
	return each
}

func TestAReadingSaysWhetherItsOwnerMayBeGone(t *testing.T) {
	encoded := func(complete native.Complete) markstore.Value {
		data, err := native.EncodeComplete(complete)
		require.NoError(t, err)
		return markstore.Value{Data: data, Revision: 1}
	}
	for name, row := range map[string]struct {
		complete      markstore.Value
		isGone, mayBe bool
	}{
		"no key":                               {},
		"its marks are right":                  {complete: encoded(native.Complete{Store: "one"})},
		"an operator says that it is gone":     {encoded(native.Complete{Store: "one", IsOwnerGone: true}), true, true},
		"an operator said so for a lost store": {complete: encoded(native.Complete{Store: "another", IsOwnerGone: true})},
		"the server does not return the key":   {complete: markstore.Value{IsUnreadable: true}, mayBe: true},
		"nobody can decode it":                 {complete: markstore.Value{Data: []byte(`{"stream":"ORDERS","seq":7}`), Revision: 1}, mayBe: true},
	} {
		reading := markstore.Reading{Owner: owner, Store: "one", Complete: row.complete}
		require.Equal(t, []bool{row.isGone, row.mayBe}, []bool{reading.IsOwnerGone(), reading.MayOwnerBeGone()}, name)
	}
}

func TestNewRefusesAConnectionThatSendsAgain(t *testing.T) {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	_, err := markstore.New(conn, "markstore_test", nil)
	require.ErrorContains(t, err, "ReconnectBufSize")
}
