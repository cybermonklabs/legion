//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordsInfo is the subject of a read of envoy_context_records' stream's information, whose
// answer a test replaces at the proxy with a stale server's.
const recordsInfo = "$JS.API.STREAM.INFO." + store.ContextRecordsStream

// keyReads is the head-record adapter of epoch 1 on client, a connection as fan-out's storage user
// through proxy, whose alerts logs keeps, and the writer of the contexts it reads.
type keyReads struct {
	w       *world
	heads   *fanouttest.Heads
	proxy   *testnats.Proxy
	client  *bus.Client
	logs    *logtest.Recorder
	adapter *store.HeadRecords
}

func newKeyReads(t *testing.T) *keyReads {
	t.Helper()
	w := startWorld(t)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	client := &bus.Client{Conn: conn}
	logs := &logtest.Recorder{}
	return &keyReads{
		w: w, heads: fanouttest.ContextHeads(t, w.ops), proxy: proxy, client: client, logs: logs,
		adapter: store.NewHeadRecords(store.LeaderBucket{Client: client, Log: slog.New(logs)}, 1),
	}
}

// lostContext is a context of session sid under testScope: its registration following
// backfillTopic, a source on subject stored after it, and its head after that marked lost and kept,
// as mark changes it. A head marked lost copies nothing, so the adapter takes from the bucket what
// it holds for it, and the follow state at the source comes from what the adapter read (DecideAt).
type lostContext struct {
	key          protocol.ContextKey
	source, mark protocol.Source
	// marked is the marked head, revision its key's revision, and stale the answer of the stream's
	// information under every key of the context read before the context's first key was stored,
	// as a server whose store predates the context answers it.
	marked   listenerwire.CatchupContextHead
	revision uint64
	stale    testnats.Answer
}

func (r *keyReads) lostContext(t *testing.T, sid, subject string, mark func(*listenerwire.CatchupContextHead)) lostContext {
	t.Helper()
	ctx, err := native.ContextID(sid, native.NewContextAuthority(testScope.Scope, testScope.ReadOnly, testScope.Projects, "", 0))
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	ckey, err := native.ContextCkey(sid, ctx)
	if err != nil {
		t.Fatalf("the ckey of %s/%s: %v", sid, ctx, err)
	}
	under := "$KV." + native.ContextRecordsBucket + "." + ckey + "."
	every := under + ">"
	// encoding/json writes ">" in the request as \u003e.
	served := r.proxy.RecordAnswers(recordsInfo, filterOf(under+`\u003e`))
	if _, err := r.client.StreamStatus(testnats.Context(t), store.ContextRecordsStream, every); err != nil {
		t.Fatalf("read %s's information under %s: %v", store.ContextRecordsStream, every, err)
	}
	answers := served.Answers()
	if len(answers) != 1 {
		t.Fatalf("the proxy kept %d answers of %s's information under %s, want 1", len(answers), store.ContextRecordsStream, every)
	}
	c := r.heads.Context(sid, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	c.Register(backfillTopic)
	src := r.w.storedSource(t, r.w.publish(t, subject, bus.Stream))
	marked := c.Head()
	marked.Lost = listenerwire.CatchupLostKept
	if mark != nil {
		mark(&marked)
	}
	head := r.w.storedSource(t, c.Write(marked))
	return lostContext{
		key: protocol.ContextKey{Session: sid, Context: ctx}, source: src, mark: head,
		marked: marked, revision: fanouttest.SourcedRevision(t, head.Header), stale: answers[0],
	}
}

// decideAt is what a core with no state of the context decides for the source at P from the mark
// alone, holding rec, the record the adapter read of it: whether it copies the source to the
// context, and whether it counts it context_lost.
func (l lostContext) decideAt(t *testing.T, rec *protocol.ContextRecord) (copied, lost bool) {
	t.Helper()
	mark := l.mark
	mark.Context = rec
	result, err := coreOf(t).DecideAt(l.source, []protocol.Source{mark})
	if err != nil {
		t.Fatalf("DecideAt(%d): %v", l.source.Seq, err)
	}
	copies := 0
	for _, w := range result.Writes {
		if w.Kind == protocol.WriteCopy && w.Context == l.key.Context {
			copies++
		}
	}
	return copies == 1, slices.Contains(result.ContextLost, l.key)
}

// filterOf is what a read of the stream's information under the filter subject carries in its
// request, as encoding/json writes it.
func filterOf(subject string) string { return `"subjects_filter":"` + subject + `"` }

// topicKey and partKey are the keys of a context's text of topic and of its authority part n of
// the marked head.
func topicKey(topic string) func(*testing.T, protocol.ContextKey, listenerwire.CatchupContextHead) string {
	return func(t *testing.T, ck protocol.ContextKey, _ listenerwire.CatchupContextHead) string {
		t.Helper()
		return fanouttest.TopicKey(t, ck.Session, ck.Context, topic)
	}
}

func partKey(n func(listenerwire.CatchupContextHead) uint64) func(*testing.T, protocol.ContextKey, listenerwire.CatchupContextHead) string {
	return func(t *testing.T, ck protocol.ContextKey, head listenerwire.CatchupContextHead) string {
		t.Helper()
		key, err := native.ContextAuthorityKey(ck.Session, ck.Context, n(head))
		if err != nil {
			t.Fatalf("the authority key %d: %v", n(head), err)
		}
		return key
	}
}

// A key of envoy_context_records that a head reads, a followed topic's text or an authority part,
// is absent only by the stream's information filtered to its subject, at a last sequence that
// reaches the head's revision, that counts no message of it. Each row reads a context's head
// marked lost and kept, which copies nothing, so a missing text or part would make a source before
// it unknown: copied nowhere and counted context_lost. While the key's read answers no message
// and the information is a stale server's, from before the context's first key, the adapter
// answers an error and no record: the head stays undecided and nothing is counted. Then the
// information at the stream's leader decides: a key the bucket holds is read again and the source
// is copied, never counted context_lost; a key the bucket never held is absent, and the source is
// counted context_lost.
func TestAHeadKeyThatAnswersNoMessageIsAbsentOnlyByItsStreamsInformationAtTheHeadsRevision(t *testing.T) {
	r := newKeyReads(t)
	firstPart := func(listenerwire.CatchupContextHead) uint64 { return 0 }
	rows := []struct {
		name string
		// subject is the source's; mark changes the marked head; key is the key whose reads the
		// proxy answers, and held whether the bucket holds it.
		subject string
		mark    func(*listenerwire.CatchupContextHead)
		key     func(*testing.T, protocol.ContextKey, listenerwire.CatchupContextHead) string
		held    bool
	}{
		{name: "a followed topic's text the bucket holds", subject: backfillTopic, key: topicKey(backfillTopic), held: true},
		{name: "an authority part the bucket holds", subject: backfillTopic, key: partKey(firstPart), held: true},
		{
			name: "a followed topic's text the bucket never held", subject: otherTopic, key: topicKey(otherTopic),
			mark: func(head *listenerwire.CatchupContextHead) { head.Follows = digestsOf(backfillTopic, otherTopic) },
		},
		{
			name: "an authority part the bucket never held", subject: backfillTopic,
			key:  partKey(func(head listenerwire.CatchupContextHead) uint64 { return head.Parts - 1 }),
			mark: func(head *listenerwire.CatchupContextHead) { head.Parts++ },
		},
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			l := r.lostContext(t, fmt.Sprintf("ses_absent_%d", i), row.subject, row.mark)
			key := row.key(t, l.key, l.marked)
			missing := fanouttest.NoMessageForKey(t, r.proxy, key, testnats.UntilReleased)
			stale := r.proxy.StaleAnswers(recordsInfo, filterOf("$KV."+native.ContextRecordsBucket+"."+key), testnats.UntilReleased, l.stale)
			rec, err := r.adapter.Record(testnats.Context(t), l.mark, nil)
			if err == nil {
				copied, lost := l.decideAt(t, rec)
				t.Fatalf("the head at revision %d read as a record while %s answered no message and the stream's information was stale; the source at %d is copied: %t, counted context_lost: %t", l.revision, key, l.source.Seq, copied, lost)
			}
			if rec != nil || errors.Is(err, store.ErrHeadRefused) || errors.Is(err, store.ErrKeyUnavailable) {
				t.Fatalf("the head at revision %d read as %+v, %v while %s answered no message and the stream's information was stale; want no record and an error the caller reads again", l.revision, rec, err, key)
			}
			testwait.Receive(t, "the proxy to answer the read of the stream's information with the stale answer", stale.Replaced())
			t.Logf("with a stale server's information, the head at revision %d stays undecided: %v", l.revision, err)
			stale.Release()
			missing.Release()

			var once *testnats.ReplacedAnswers
			if row.held {
				once = fanouttest.NoMessageForKey(t, r.proxy, key, 1)
			}
			rec, err = r.adapter.Record(testnats.Context(t), l.mark, nil)
			if err != nil || rec == nil {
				t.Fatalf("the head at revision %d with the stream's information at its leader read as %+v, %v; want it decided", l.revision, rec, err)
			}
			if once != nil {
				testwait.Receive(t, "the proxy to answer the first read of "+key+" with no message", once.Replaced())
			}
			copied, lost := l.decideAt(t, rec)
			switch {
			case row.held && (lost || !copied):
				t.Fatalf("with %s held, the source at %d is copied: %t, counted context_lost: %t; want it copied and not counted", key, l.source.Seq, copied, lost)
			case !row.held && !lost:
				t.Fatalf("with %s absent, the source at %d is copied: %t, counted context_lost: %t; want it counted", key, l.source.Seq, copied, lost)
			}
		})
	}
}

// R6's head-key read under the case "one not found is never absence": a key whose read answers no
// message is read through the guard's reads, the stream's information filtered to its subject and,
// where that lists it, its newest message, each read again where the message is not found. Where
// every get finds nothing, the adapter answers ErrKeyUnavailable and no record, and logs an error
// naming the stream, the key and the head's revision; the caller holds the head. Where the guard's
// get answers the key, the head is decided as any other: the source the lost and kept mark follows
// is copied, never counted context_lost.
func TestAHeadKeyItsStreamListsIsReadAgainAndIsUnavailableWhenItStillAnswersNoMessage(t *testing.T) {
	r := newKeyReads(t)
	for i, row := range []struct {
		name string
		key  func(*testing.T, protocol.ContextKey, listenerwire.CatchupContextHead) string
	}{
		{"a followed topic's text", topicKey(backfillTopic)},
		{"an authority part", partKey(func(listenerwire.CatchupContextHead) uint64 { return 0 })},
	} {
		t.Run(row.name, func(t *testing.T) {
			l := r.lostContext(t, fmt.Sprintf("ses_listed_%d", i), backfillTopic, nil)
			key := row.key(t, l.key, l.marked)
			missing := fanouttest.NoMessageForKey(t, r.proxy, key, testnats.UntilReleased)
			rec, err := r.adapter.Record(testnats.Context(t), l.mark, nil)
			if rec != nil {
				copied, lost := l.decideAt(t, rec)
				t.Fatalf("the head at revision %d read as a record while every read of %s, which its stream lists, answered no message; the source at %d is copied: %t, counted context_lost: %t", l.revision, key, l.source.Seq, copied, lost)
			}
			if !errors.Is(err, store.ErrKeyUnavailable) {
				t.Fatalf("the head at revision %d read with %v while every read of %s, which its stream lists, answered no message; want %v", l.revision, err, key, store.ErrKeyUnavailable)
			}
			if n := missing.Requests(); n != 3 {
				t.Fatalf("the adapter read %s %d times, want the read and the guard's two reads of the message", key, n)
			}
			alerts := fanouttest.KeyUnavailable(r.logs.Records(), key)
			if len(alerts) != 1 {
				t.Fatalf("the adapter logged %d errors reporting %s unavailable, want 1", len(alerts), key)
			}
			revision := alerts[0]["revision"]
			if got := alerts[0]["stream"].String(); got != store.ContextRecordsStream || revision.Kind() != slog.KindUint64 || revision.Uint64() != l.revision {
				t.Fatalf("the alert for %s names the stream %s and the revision %v, want %s and %d", key, got, revision, store.ContextRecordsStream, l.revision)
			}
			t.Logf("the head at revision %d waits: %v", l.revision, err)
			missing.Release()

			once := fanouttest.NoMessageForKey(t, r.proxy, key, 1)
			rec, err = r.adapter.Record(testnats.Context(t), l.mark, nil)
			if err != nil || rec == nil {
				t.Fatalf("the head at revision %d whose second read of %s answers it read as %+v, %v; want it decided", l.revision, key, rec, err)
			}
			testwait.Receive(t, "the proxy to answer the first read of "+key+" with no message", once.Replaced())
			if n := once.Requests(); n != 2 {
				t.Fatalf("the adapter read %s %d times, want the read and one read again", key, n)
			}
			if copied, lost := l.decideAt(t, rec); !copied || lost {
				t.Fatalf("with the second read of %s answered, the source at %d is copied: %t, counted context_lost: %t; want it copied and not counted", key, l.source.Seq, copied, lost)
			}
			if n := len(fanouttest.KeyUnavailable(r.logs.Records(), key)); n != 1 {
				t.Fatalf("the adapter logged %d errors reporting %s unavailable after its second read answered it, want the one before", n, key)
			}
		})
	}
}

// R6's head-key read of a key the bucket deleted or purged: the read answers no message once, the
// stream's information filtered to the key lists its marker, and the subject's newest message, read
// once more, is the delete or purge marker. The key is absent, decided at that read, with no
// further read and no alert: the record of the lost and kept mark holds no text or no scope from
// the key, and the source before the mark is counted context_lost.
func TestAHeadKeyWhoseStreamListsItsDeleteOrPurgeMarkerIsAbsentWithNoAlert(t *testing.T) {
	r := newKeyReads(t)
	bucket := r.w.bucket(t, native.ContextRecordsBucket)
	firstPart := func(listenerwire.CatchupContextHead) uint64 { return 0 }
	for i, row := range []struct {
		name  string
		key   func(*testing.T, protocol.ContextKey, listenerwire.CatchupContextHead) string
		purge bool
	}{
		{name: "a followed topic's deleted text", key: topicKey(backfillTopic)},
		{name: "a followed topic's purged text", key: topicKey(backfillTopic), purge: true},
		{name: "a deleted authority part", key: partKey(firstPart)},
		{name: "a purged authority part", key: partKey(firstPart), purge: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			l := r.lostContext(t, fmt.Sprintf("ses_marked_%d", i), backfillTopic, nil)
			key := row.key(t, l.key, l.marked)
			subject := "$KV." + native.ContextRecordsBucket + "." + key
			original, err := r.client.LastBySubject(testnats.Context(t), store.ContextRecordsStream, subject)
			if err != nil {
				t.Fatalf("read %s before its removal: %v", key, err)
			}
			remove := bucket.Delete
			if row.purge {
				remove = bucket.Purge
			}
			if err := remove(testnats.Context(t), key); err != nil {
				t.Fatalf("remove %s: %v", key, err)
			}
			status, err := r.client.StreamStatus(testnats.Context(t), store.ContextRecordsStream, subject)
			if err != nil || status.Subjects[subject] != 1 {
				t.Fatalf("the stream's information under %s counts %v, %v; want its marker listed", subject, status.Subjects, err)
			}

			once := fanouttest.NoMessageForKey(t, r.proxy, key, 1)
			rec, err := r.adapter.Record(testnats.Context(t), l.mark, nil)
			if err != nil || rec == nil {
				t.Fatalf("the head at revision %d whose %s the stream lists by its marker read as %+v, %v; want it decided with the key absent", l.revision, key, rec, err)
			}
			testwait.Receive(t, "the proxy to answer the first read of "+key+" with no message", once.Replaced())
			if n := once.Requests(); n != 2 {
				t.Fatalf("the adapter read %s %d times, want the read and one read of the subject's newest message", key, n)
			}
			if alerts := fanouttest.KeyUnavailable(r.logs.Records(), key); len(alerts) != 0 {
				t.Fatalf("the adapter reported %s unavailable %d times, want no alert for a key its marker shows absent", key, len(alerts))
			}
			if copied, lost := l.decideAt(t, rec); copied || !lost {
				t.Fatalf("with %s absent, the source at %d is copied: %t, counted context_lost: %t; want it counted", key, l.source.Seq, copied, lost)
			}
			once.Release()

			if _, err := bucket.Put(testnats.Context(t), key, original.Data); err != nil {
				t.Fatalf("restore %s: %v", key, err)
			}
			rec, err = r.adapter.Record(testnats.Context(t), l.mark, nil)
			if err != nil || rec == nil {
				t.Fatalf("read the head again after %s was restored: %+v, %v", key, rec, err)
			}
			if copied, lost := l.decideAt(t, rec); !copied || lost {
				t.Fatalf("after %s was restored, the source at %d is copied: %t, counted context_lost: %t; want it copied and not counted", key, l.source.Seq, copied, lost)
			}
		})
	}
}
