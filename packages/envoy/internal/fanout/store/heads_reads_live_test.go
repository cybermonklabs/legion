//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// recordsInfo is the subject of a read of envoy_context_records' stream's information, whose
// answer a test replaces at the proxy with a stale server's.
const recordsInfo = "$JS.API.STREAM.INFO." + store.ContextRecordsStream

// headKeysFilter is store's filter of every head key of envoy_context_records, under which it reads
// the newest head key.
const headKeysFilter = "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*"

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
	ctx, err := native.ContextID(sid, testScope.Scope, testScope.ReadOnly, testScope.Projects)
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

// headLanding is the owner of partition 1, whose pinned connection runs through proxy, beside
// envoy_context_records, its source into ENVOY_NOTIFICATIONS of the epoch attached last, the writer
// of its heads and its key-value writer.
type headLanding struct {
	w      *world
	owner  *store.Owner
	proxy  *testnats.Proxy
	heads  *fanouttest.Heads
	bucket jetstream.KeyValue
}

func newHeadLanding(t *testing.T) *headLanding {
	t.Helper()
	w := startWorld(t)
	return headLandingOn(t, w, testnats.StartProxy(t, w.rig.Servers[0].URL()))
}

// headLandingOn is a headLanding on w, whose owner's pinned connection runs through proxy.
func headLandingOn(t *testing.T, w *world, proxy *testnats.Proxy) *headLanding {
	t.Helper()
	heads := fanouttest.ContextHeads(t, w.ops)
	cfg := config(1, holderA)
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	owner, _, _ := w.acquire(t, 0, cfg)
	return &headLanding{w: w, owner: owner, proxy: proxy, heads: heads, bucket: w.bucket(t, native.ContextRecordsBucket)}
}

// create stores the creation record of sid's context ctx's head key, and answers its revision.
func (l *headLanding) create(t *testing.T, sid, ctx string) uint64 {
	t.Helper()
	key, err := native.ContextHeadKey(sid, ctx)
	if err != nil {
		t.Fatal(err)
	}
	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := l.bucket.Create(testnats.Context(t), key, creation)
	if err != nil {
		t.Fatalf("create the head key %s: %v", key, err)
	}
	return revision
}

// recordBucketRestore writes into the bucket stream's metadata the recovery record of a restore of
// the bucket that began epoch and kept the bucket through restoredThrough, under a new identity, as
// a restore records it before writers resume.
func (l *headLanding) recordBucketRestore(t *testing.T, restoredThrough, epoch uint64) {
	t.Helper()
	js := l.w.ops.JetStream(store.ContextRecordsStream)
	s, err := js.Stream(testnats.Context(t), store.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	config := s.CachedInfo().Config
	restored := id.New()
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: fmt.Sprintf("bucket-restore-%d", epoch), PreviousStreamID: config.Metadata[bus.StreamIDMetadataKey], StreamID: restored,
		RestoredThrough: restoredThrough, Epoch: epoch, SyncCompleted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	config.Metadata = maps.Clone(config.Metadata)
	config.Metadata[bus.StreamIDMetadataKey] = restored
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+restored] = string(record)
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("record the bucket's restore: %v", err)
	}
}

// sourced waits until the newest record of notifications.envoy.context.> in ENVOY_NOTIFICATIONS
// names revision or a later one.
func (l *headLanding) sourced(t *testing.T, revision uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the source to store the bucket's revision %d", revision), func() (bool, bool) {
		msg, err := l.w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.ContextPrefix+">")
		if errors.Is(err, bus.ErrNoMessage) {
			return false, false
		}
		if err != nil {
			t.Fatalf("read the newest record of %s>: %v", native.ContextPrefix, err)
		}
		done := fanouttest.SourcedRevision(t, msg.Header) >= revision
		return done, done
	})
}

// await waits on keys' landing in the background through a landing the owner's attempt read, and
// answers the channel its end goes to.
func (l *headLanding) await(t *testing.T, keys []store.HeadKey) <-chan error {
	t.Helper()
	attempt, err := l.owner.HeadAttempt()
	if err != nil {
		t.Fatalf("start an attempt on the head keys: %v", err)
	}
	landing, err := attempt.Landing(testnats.Context(t))
	if err != nil {
		t.Fatalf("read the landing state: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- landing.Await(testnats.Context(t), keys) }()
	return done
}

// waiting fails the test where done ends within a two-second look.
func waiting(t *testing.T, done <-chan error, what string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the landing wait ended with %v while %s", err, what)
	case <-time.After(2 * time.Second):
	}
}

// syncPutBound bounds a wait for the owner's put of h.sync and for its put again after a refusal:
// the owner puts it at its first read that finds no counted record, and again store.HeadLandingPoll
// (100 ms) after a refusal, each answered within its acknowledgement wait, the JetStream handle's
// five seconds. Fifteen seconds holds either with a margin, so a build that puts no sync, or never
// puts it again, fails at once rather than at the test's give-up.
const syncPutBound = 15 * time.Second

// untilSyncBound fails the test unless cond holds within syncPutBound, read every 50 ms.
func untilSyncBound(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(syncPutBound)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not come within %s", what, syncPutBound)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// An owner's head reads are every head key of envoy_context_records whose session is of its
// partition, each read at the bucket stream's leader: a head, a creation record and a delete
// marker, each at the revision the key holds, and none of another partition's sessions, nor h.sync,
// which is no head key.
func TestTheHeadReadsAreEveryHeadKeyOfTheOwnersPartition(t *testing.T) {
	l := newHeadLanding(t)
	var want []store.HeadKey
	partitions := map[uint32]int{}
	for i := range 8 {
		sid := fmt.Sprintf("ses_heads_%d", i)
		ctx := ctxN(i + 1)
		revision := l.create(t, sid, ctx)
		partition := native.FanoutPartition(sid, readerPartitions)
		partitions[partition]++
		if partition == 1 {
			want = append(want, store.HeadKey{Session: sid, Context: ctx, Revision: revision})
		}
	}
	if partitions[0] == 0 || partitions[1] < 2 {
		t.Fatalf("the sessions fall into the partitions %v; want both, and two or more in partition 1", partitions)
	}
	key, err := native.ContextHeadKey(want[0].Session, want[0].Context)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.bucket.Delete(testnats.Context(t), key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	marker, err := l.w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	if err != nil {
		t.Fatal(err)
	}
	want[0].Revision = marker.Sequence
	var registered string
	for i := range 8 {
		if sid := fmt.Sprintf("ses_registered_%d", i); native.FanoutPartition(sid, readerPartitions) == 1 {
			registered = sid
			break
		}
	}
	c := l.heads.Context(registered, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	c.Register(backfillTopic)
	head := c.Head()
	subject, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := l.w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, subject)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, store.HeadKey{Session: c.SID, Context: c.Ctx, Revision: stored.Sequence, Head: &head})
	sync, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: id.New()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.bucket.Put(testnats.Context(t), native.ContextSyncKey, sync); err != nil {
		t.Fatalf("put h.sync: %v", err)
	}
	slices.SortFunc(want, func(a, b store.HeadKey) int {
		return strings.Compare(a.Session+"."+a.Context, b.Session+"."+b.Context)
	})

	attempt, err := l.owner.HeadAttempt()
	if err != nil {
		t.Fatal(err)
	}
	got, err := attempt.PartitionHeads(testnats.Context(t), 1, readerPartitions)
	if err != nil {
		t.Fatalf("read partition 1's head keys: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("partition 1's head reads are\n%+v\nwant\n%+v", got, want)
	}
}

// A start's read of every head key takes a "no message" answer to its read of the newest head key
// as no head only where the bucket stream's leader lists no head key, and its start wait passes
// only once the head values it read have landed. Partition 1's owner reads through a proxy; its
// context registers, the bucket's source is paused and the context follows another topic, whose
// head waits in the bucket. In the first row the proxy answers each read of the newest head key "no
// message" while the stream lists head keys, as a leader that cannot load it answers, and the
// start's read decides nothing (store.ErrUndecided over bus.ErrUnreadableSubject). The second row,
// a guard, answers that read with the older head read before the follow, as a leader that lost its
// quorum answers from an older prefix: the start's wait takes its revision from each head key's own
// read, so a stale newest head does not move it, and the start waits for the follow. Once the proxy
// answers the reads and the source resumes, the start reads the follow and its wait ends.
func TestAStartReadDoesNotPassAnUnprovedNewestHead(t *testing.T) {
	for _, row := range []struct {
		name  string
		stale bool
	}{
		{"a listed head answers no message", false},
		{"an older head answers while a newer head waits", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			heads := fanouttest.ContextHeads(t, w.ops)
			conn, proxy := w.rig.ConnectFanout(t, 0)
			owner, err := store.Acquire(testnats.Context(t), conn, config(1, holderA))
			if err != nil {
				t.Fatalf("acquire partition 1: %v", err)
			}
			ctx := testnats.Context(t)
			c := heads.Context(sessionOf(t, "ses_start_read", 1, readerPartitions), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
			c.Register(backfillTopic)
			recorded := proxy.RecordAnswers(fanouttest.MessageGet(store.ContextRecordsStream), lastBySubject(headKeysFilter))
			old, err := (&bus.Client{Conn: conn}).LastBySubject(ctx, store.ContextRecordsStream, headKeysFilter)
			if err != nil {
				t.Fatalf("read the newest head key: %v", err)
			}
			answers := recorded.Answers()
			if len(answers) != 1 {
				t.Fatalf("the newest-head read recorded %d answers; want one", len(answers))
			}
			heads.PauseSource(true)
			followed := make(chan uint64, 1)
			go func() { followed <- c.Follow(otherTopic) }()
			key, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
			if err != nil {
				t.Fatal(err)
			}
			follow := testwait.Until(t, "the follow to wait in the bucket", func() (uint64, bool) {
				last := fanouttest.LastOn(t, w.ops.Leader(store.ContextRecordsStream), store.ContextRecordsStream, key).Sequence
				return last, last > old.Sequence
			})
			var replaced *testnats.ReplacedAnswers
			if row.stale {
				replaced = proxy.StaleAnswers(fanouttest.MessageGet(store.ContextRecordsStream), lastBySubject(headKeysFilter), testnats.UntilReleased, answers[0])
			} else {
				replaced = proxy.NoMessageAnswers(t, fanouttest.MessageGet(store.ContextRecordsStream), lastBySubject(headKeysFilter), testnats.UntilReleased)
			}
			defer replaced.Release()
			start, err := owner.ReadStartHeads(ctx, readerPartitions)
			switch {
			case !row.stale && (!errors.Is(err, store.ErrUndecided) || !errors.Is(err, bus.ErrUnreadableSubject)):
				t.Fatalf("the start's read while its read of the newest head key answered no message and the stream listed the follow at %d = %+v, %v; want store.ErrUndecided over bus.ErrUnreadableSubject", follow, start, err)
			case row.stale && err != nil:
				t.Fatalf("the start's read while its read of the newest head key answered the older head at %d: %v", old.Sequence, err)
			case row.stale:
				if err := start.Landed(ctx); !errors.Is(err, store.ErrUndecided) {
					t.Fatalf("the start's wait while its read of the newest head key answered the older head at %d and the follow at %d waited = %v; want store.ErrUndecided", old.Sequence, follow, err)
				}
			}
			testwait.Receive(t, "the proxy to answer the read of the newest head key as the row answers it", replaced.Replaced())
			replaced.Release()
			start, err = owner.ReadStartHeads(ctx, readerPartitions)
			if err != nil || len(start.Keys) != 1 || start.Keys[0].Revision != follow {
				t.Fatalf("the start's read once its reads are answered = %+v, %v; want the head key at the follow's revision %d", start, err, follow)
			}
			if err := start.Landed(ctx); !errors.Is(err, store.ErrUndecided) {
				t.Fatalf("the start's wait while the follow at %d waited in the bucket = %v; want store.ErrUndecided", follow, err)
			}
			heads.PauseSource(false)
			testwait.Receive(t, "the follow to land", followed)
			testwait.Until(t, "the start's wait to end once the follow has landed", func() (error, bool) {
				err := start.Landed(ctx)
				if err != nil && !errors.Is(err, store.ErrUndecided) {
					t.Fatalf("the start's wait: %v", err)
				}
				return err, err == nil
			})
		})
	}
}

// An owner copies nothing until each head value its reads found has landed in
// ENVOY_NOTIFICATIONS: a value at or below the bucket's restored_through has; a value above it has
// once the newest record of notifications.envoy.context.> of a counted epoch names its revision or a
// later one, and while such a record names a lower revision the owner reads again and puts no
// sync; where the stream holds no such record, it puts one sync record to h.sync on its pinned
// connection, sending again a put the stream refused, and waits until
// notifications.envoy.context.sync holds that revision or a later one. A put whose answer was lost
// and that the stream stored is not sent again.
func TestAHeadValueLandsOnlyByTheLandingRule(t *testing.T) {
	t.Run("a counted record at the value's revision", func(t *testing.T) {
		l := newHeadLanding(t)
		syncs := l.proxy.RecordPublishes(native.ContextSyncKeySubject)
		revision := l.create(t, "ses_landing_a", ctxN(1))
		l.sourced(t, revision)
		if err := testwait.Receive(t, "the landing of a sourced value", l.await(t, []store.HeadKey{{Session: "ses_landing_a", Context: ctxN(1), Revision: revision}})); err != nil {
			t.Fatalf("the landing of a sourced value answered %v", err)
		}
		if n := len(syncs.Publishes()); n != 0 {
			t.Fatalf("the owner put %d sync records for a value a record shows landed; want none", n)
		}
	})
	t.Run("a counted record below the value's revision", func(t *testing.T) {
		l := newHeadLanding(t)
		syncs := l.proxy.RecordPublishes(native.ContextSyncKeySubject)
		l.sourced(t, l.create(t, "ses_landing_a", ctxN(1)))
		l.heads.PauseSource(true)
		revision := l.create(t, "ses_landing_b", ctxN(2))
		done := l.await(t, []store.HeadKey{{Session: "ses_landing_b", Context: ctxN(2), Revision: revision}})
		waiting(t, done, "the source holds the value back behind a counted record of a lower revision")
		if n := len(syncs.Publishes()); n != 0 {
			t.Fatalf("the owner put %d sync records while a counted record names a lower revision; want none", n)
		}
		l.heads.PauseSource(false)
		if err := testwait.Receive(t, "the landing once the source resumes", done); err != nil {
			t.Fatalf("the landing once the source resumes answered %v", err)
		}
		if n := len(syncs.Publishes()); n != 0 {
			t.Fatalf("the owner put %d sync records; want none", n)
		}
	})
	t.Run("a value at or below restored_through", func(t *testing.T) {
		l := newHeadLanding(t)
		syncs := l.proxy.RecordPublishes(native.ContextSyncKeySubject)
		l.heads.PauseSource(true)
		revision := l.create(t, "ses_landing_b", ctxN(2))
		l.recordBucketRestore(t, revision, 1)
		if err := testwait.Receive(t, "the landing of a restored value", l.await(t, []store.HeadKey{{Session: "ses_landing_b", Context: ctxN(2), Revision: revision}})); err != nil {
			t.Fatalf("the landing of a value at restored_through answered %v", err)
		}
		if n := len(syncs.Publishes()); n != 0 {
			t.Fatalf("the owner put %d sync records for a restored value; want none", n)
		}
	})
	t.Run("an earlier epoch's record of a higher revision", func(t *testing.T) {
		l := newHeadLanding(t)
		l.create(t, "ses_landing_a", ctxN(1))
		revision := l.create(t, "ses_landing_b", ctxN(2))
		l.sourced(t, l.create(t, "ses_landing_c", ctxN(3)))
		// A restore of the bucket that kept it through the first key begins epoch 2, so the second
		// key's value, above restored_through, lands only by a record of epoch 2: epoch 1's record of
		// the third key, at a higher revision, proves nothing of a revision the restore reused.
		l.recordBucketRestore(t, revision-1, 2)
		l.heads.DetachEpoch()
		l.heads.AttachNextEpochAfterBucket()
		l.heads.PauseSource(true)
		done := l.await(t, []store.HeadKey{{Session: "ses_landing_b", Context: ctxN(2), Revision: revision}})
		waiting(t, done, "only an earlier epoch's record names a revision at or above the value's")
		l.heads.PauseSource(false)
		if err := testwait.Receive(t, "the landing once epoch 2's source stores the sync", done); err != nil {
			t.Fatalf("the landing once epoch 2's source stores the sync answered %v", err)
		}
		requireOwnersSync(t, l)
	})
	t.Run("no counted record, a sync whose answer is lost", func(t *testing.T) {
		l := newHeadLanding(t)
		syncs := l.proxy.RecordPublishes(native.ContextSyncKeySubject)
		lost := l.proxy.LoseAnswers(native.ContextSyncKeySubject, "", 1, 0)
		l.heads.PauseSource(true)
		revision := l.create(t, "ses_landing_b", ctxN(2))
		done := l.await(t, []store.HeadKey{{Session: "ses_landing_b", Context: ctxN(2), Revision: revision}})
		untilSyncBound(t, "the proxy's drop of the sync record's acknowledgement", func() bool { return closed(lost.Lost()) })
		waiting(t, done, "the source holds back the value and the sync")
		l.heads.PauseSource(false)
		if err := testwait.Receive(t, "the landing once the sync is stored", done); err != nil {
			t.Fatalf("the landing once the sync is stored answered %v", err)
		}
		if n := len(syncs.Publishes()); n != 1 {
			t.Fatalf("the owner put %d sync records; want one, its lost answer read back", n)
		}
		requireOwnersSync(t, l)
	})
	t.Run("no counted record, a refused sync", func(t *testing.T) {
		l := newHeadLanding(t)
		syncs := l.proxy.RecordPublishes(native.ContextSyncKeySubject)
		refused := l.proxy.RefuseRequests(native.ContextSyncKeySubject, "")
		l.heads.PauseSource(true)
		revision := l.create(t, "ses_landing_b", ctxN(2))
		done := l.await(t, []store.HeadKey{{Session: "ses_landing_b", Context: ctxN(2), Revision: revision}})
		untilSyncBound(t, "the refusal of the first sync", func() bool { return closed(refused.Replaced()) })
		refused.Release()
		untilSyncBound(t, "the sync put again after its refusal", func() bool { return len(syncs.Publishes()) >= 2 })
		l.heads.PauseSource(false)
		if err := testwait.Receive(t, "the landing once the sync is stored", done); err != nil {
			t.Fatalf("the landing once the sync is stored answered %v", err)
		}
		requireOwnersSync(t, l)
	})
}

// requireOwnersSync fails the test unless h.sync holds a sync record of a 32-hex nonce, the one the
// owner put, and notifications.envoy.context.sync holds its sourced record.
func requireOwnersSync(t *testing.T, l *headLanding) {
	t.Helper()
	entry, err := l.bucket.Get(testnats.Context(t), native.ContextSyncKey)
	if err != nil {
		t.Fatalf("read h.sync: %v", err)
	}
	put, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextSync](entry.Value())
	if err != nil || len(put.Nonce) != 32 {
		t.Fatalf("h.sync holds %s: %v; want a sync record of a 32-hex nonce", entry.Value(), err)
	}
	msg, err := l.w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
	if err != nil {
		t.Fatalf("read %s: %v", native.ContextSyncSubject, err)
	}
	if fanouttest.SourcedRevision(t, msg.Header) != entry.Revision() {
		t.Fatalf("%s's newest record names the revision %d; want h.sync's %d", native.ContextSyncSubject, fanouttest.SourcedRevision(t, msg.Header), entry.Revision())
	}
}

// A head of an epoch that catch-up's rule does not give, even read again, of a context the owner
// holds no state of, holds its session alone: the partition copies another session's source
// meanwhile, and the checkpoint that passes the held head carries the held context's value, which
// holds the hold position alone. The owner of partition 1 holds context d of one session,
// registered under epoch 1; the bucket's source moves to epoch 2, which lands context c's
// registration, of another session of the partition, and back to epoch 1, so the rule gives epoch 1
// again. The owner is handed c's first head, then a source of d's topic: d's mailbox holds that
// source's copy, and once the owner commits, the checkpoint passes it and c's value holds only the
// hold position at c's first head, within the value's stated bound.
func TestAHeadOfAnEpochTheRuleDoesNotGiveHoldsItsSessionAlone(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	heads := fanouttest.ContextHeads(t, w.ops)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	owner, err := scan.ActivateRouted(ctx, conn, routedConfig(holderA, w.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("activate the owner of partition 1: %v", err)
	}
	t.Cleanup(owner.Close)
	var sessions []string
	for n := uint32(0); len(sessions) < 2; n++ {
		if candidate := sid(n); native.FanoutPartition(candidate, 2) == 1 {
			sessions = append(sessions, candidate)
		}
	}
	hand := func(seq uint64) {
		t.Helper()
		if err := owner.Offer(w.storedSource(t, seq)); err != nil {
			t.Fatalf("hand the owner the source at %d: %v", seq, err)
		}
		if err := owner.Turn(ctx); err != nil {
			t.Fatalf("a turn of the owner at %d: %v", seq, err)
		}
	}
	headsOf := func(c *fanouttest.HeadContext) []bus.SubjectMessage {
		t.Helper()
		subject, err := native.ContextSubject(c.SID, c.Ctx)
		if err != nil {
			t.Fatal(err)
		}
		return w.messagesOn(t, bus.Stream, subject)
	}
	d := heads.Context(sessions[0], testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	d.Register(backfillTopic)
	for _, msg := range headsOf(d) {
		hand(msg.Sequence)
	}
	heads.DetachEpoch()
	heads.AttachNextEpochAfterBucket()
	c := heads.Context(sessions[1], testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	c.Register(backfillTopic)
	heads.DetachEpoch()
	fanouttest.ContextHeads(t, w.ops)
	held := headsOf(c)[0].Sequence
	hand(held)
	s := w.publish(t, backfillTopic, bus.Stream)
	hand(s)
	copied := false
	for _, msg := range w.mailboxItems(t, mailboxOf(t, d.SID, d.Ctx)) {
		header := natsgo.Header(msg.Header)
		copied = copied || header.Get(native.HeaderMarker) == "" && header.Get(native.HeaderSourceSeq) == fmt.Sprint(s)
	}
	if !copied {
		t.Fatalf("d's mailbox holds no copy of the source at %d: c's held head at %d stopped the partition", s, held)
	}
	if err := owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit past c's held head: %v", err)
	}
	if checkpoint, ok := w.checkpoint(t, 1); !ok || checkpoint.SourceSeq < s {
		t.Fatalf("the checkpoint is %+v, want one through the source at %d", checkpoint, s)
	}
	raw, _, ok := w.stateAt(t, store.ContextPrefix(1)+c.SID+"."+c.Ctx)
	if !ok {
		t.Fatalf("envoy_fanout holds no value of c, whose head at %d is held", held)
	}
	if len(raw) > listenerwire.FanoutContextStateMaxBytes {
		t.Fatalf("c's held value is %d bytes, past %d", len(raw), listenerwire.FanoutContextStateMaxBytes)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](raw)
	if err != nil {
		t.Fatalf("decode c's held value %s: %v", raw, err)
	}
	notifications := w.streamID(t, bus.Stream)
	if value.HoldSeq == nil || *value.HoldSeq != held || value.HoldStreamID != notifications || value.HoldAt.IsZero() ||
		value.Status != "" || value.Change != "" || value.Cut != nil || value.Revision != nil || value.Epoch != nil || value.Parts != nil {
		t.Fatalf("c's held value is %s, want the hold position %s:%d alone", raw, notifications, held)
	}
}

// A held, unread value leaves no hold behind once its head resolves: the next activation restores
// no hold and drains nothing again. Partition 1's owner holds context k of a session, registered
// under epoch 1; the bucket's source moves to epoch 2, which lands context c of the same session,
// and back to epoch 1. The owner is handed c's heads, which hold the session, and a source s of
// k's topic, whose copy the hold keeps back, and commits. The source moves to epoch 2 again, so c's
// first head resolves: the hold ends, its drain stores k's copy of s, and the owner commits past the
// drain. Where c's head key holds a creation record alone, envoy_fanout then holds no value of c;
// where it holds c's registration, it holds c's registered value, and no write since the commit
// past s purged or deleted c's key. The owner restarts: it holds no hold of the session, stores no
// copy into k's mailbox in its first turns, and k's mailbox holds each copy as often as before.
// The hold gauges' reading of 0 for the session waits for the gauges.
func TestAHeldUnreadValueLeavesNoHoldOnceItsHeadResolves(t *testing.T) {
	for _, row := range []struct {
		name       string
		registered bool
	}{
		{"its head key holds a creation record alone", false},
		{"its head key holds a registration", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			ctx := testnats.Context(t)
			heads := fanouttest.ContextHeads(t, w.ops)
			activate := func(opts ...natsgo.Option) *scan.Partition {
				t.Helper()
				conn, proxy := w.rig.ConnectFanout(t, 0, opts...)
				owner, err := scan.ActivateRouted(ctx, conn, routedConfig(holderA, w.rig.KeepPinned(t, proxy.URL())), 1)
				if err != nil {
					t.Fatalf("activate the owner of partition 1: %v", err)
				}
				t.Cleanup(owner.Close)
				return owner
			}
			owner := activate()
			session := ""
			for n := uint32(0); session == ""; n++ {
				if candidate := sid(n); native.FanoutPartition(candidate, 2) == 1 {
					session = candidate
				}
			}
			hand := func(seq uint64) {
				t.Helper()
				if err := owner.Offer(w.storedSource(t, seq)); err != nil {
					t.Fatalf("hand the owner the source at %d: %v", seq, err)
				}
				if err := owner.Turn(ctx); err != nil {
					t.Fatalf("a turn of the owner at %d: %v", seq, err)
				}
			}
			headsOf := func(c *fanouttest.HeadContext) []bus.SubjectMessage {
				t.Helper()
				subject, err := native.ContextSubject(c.SID, c.Ctx)
				if err != nil {
					t.Fatal(err)
				}
				return w.messagesOn(t, bus.Stream, subject)
			}
			k := heads.Context(session, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
			k.Register(backfillTopic)
			for _, msg := range headsOf(k) {
				hand(msg.Sequence)
			}
			heads.DetachEpoch()
			heads.AttachNextEpochAfterBucket()
			c := heads.Context(session, testScope.Scope, testScope.ReadOnly, project, "OTHER")
			if row.registered {
				c.Register(backfillTopic)
			} else {
				key, err := native.ContextHeadKey(c.SID, c.Ctx)
				if err != nil {
					t.Fatal(err)
				}
				creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.bucket(t, native.ContextRecordsBucket).Create(ctx, key, creation); err != nil {
					t.Fatalf("store c's creation record: %v", err)
				}
				testwait.Until(t, "c's creation record to land", func() (int, bool) {
					landed := len(headsOf(c))
					return landed, landed > 0
				})
			}
			heads.DetachEpoch()
			back := fanouttest.ContextHeads(t, w.ops)
			for _, msg := range headsOf(c) {
				hand(msg.Sequence)
			}
			if _, held := owner.HoldPosition(session); !held {
				t.Fatal("c's heads, of an epoch the rule does not give, hold no hold of the session")
			}
			s := w.publish(t, backfillTopic, bus.Stream)
			hand(s)
			if err := owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit past s at %d: %v", s, err)
			}
			cKey := store.ContextPrefix(1) + c.SID + "." + c.Ctx
			var watch jetstream.KeyWatcher
			if row.registered {
				var err error
				if watch, err = w.bucket(t, topology.FanoutStateBucket).Watch(ctx, cKey, jetstream.UpdatesOnly()); err != nil {
					t.Fatalf("watch c's key: %v", err)
				}
				t.Cleanup(func() { _ = watch.Stop() })
			}
			back.DetachEpoch()
			back.AttachNextEpochAfterBucket()
			mailbox := mailboxOf(t, k.SID, k.Ctx)
			copiesByID := func() map[string]int {
				t.Helper()
				out := map[string]int{}
				for _, msg := range w.mailboxItems(t, mailbox) {
					header := natsgo.Header(msg.Header)
					if header.Get(native.HeaderMarker) == "" {
						out[header.Get(natsgo.MsgIdHdr)]++
					}
				}
				return out
			}
			testwait.Until(t, "the hold to end and its drain to store k's copy of s", func() (map[string]int, bool) {
				if err := owner.Turn(ctx); err != nil {
					t.Fatalf("a turn of the owner: %v", err)
				}
				if err := owner.CommitStep(ctx); err != nil {
					t.Fatalf("a commit of the owner: %v", err)
				}
				_, held := owner.HoldPosition(session)
				copies := copiesByID()
				return copies, !held && len(copies) > 0
			})
			before := copiesByID()
			if err := owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit past the drain: %v", err)
			}
			if row.registered {
				// A purge followed by a later batch's rewrite leaves the same last value, so the
				// watch, not the read, shows whether the key was ever purged.
				last, err := w.ops.Leader(stateStream).LastBySubject(ctx, stateStream, stateSubject(cKey))
				if err != nil {
					t.Fatalf("read c's value: %v", err)
				}
				var ops []jetstream.KeyValueOp
				testwait.Until(t, "the watch of c's key to reach its last revision", func() ([]jetstream.KeyValueOp, bool) {
					for {
						select {
						case entry := <-watch.Updates():
							if entry == nil {
								continue
							}
							ops = append(ops, entry.Operation())
							if entry.Revision() >= last.Sequence {
								return ops, true
							}
						default:
							return ops, false
						}
					}
				})
				if slices.Contains(ops, jetstream.KeyValuePurge) || slices.Contains(ops, jetstream.KeyValueDelete) {
					t.Fatalf("the owner purged or deleted c's key, which holds its registered value: %v", ops)
				}
			}
			owner.Close()
			trace := &fanouttest.SocketTrace{}
			next := activate(trace.Dialer())
			if position, held := next.HoldPosition(session); held {
				t.Fatalf("the restarted owner holds the session from %+v again", position)
			}
			mark := trace.Mark()
			for range 5 {
				if err := next.Turn(ctx); err != nil {
					t.Fatalf("a turn of the restarted owner: %v", err)
				}
			}
			for _, sent := range fanouttest.Since(trace.Exchanges(), mark) {
				if sent.Subject == mailbox {
					t.Fatalf("the restarted owner stored a copy into k's mailbox again: %s", sent.Header)
				}
			}
			if after := copiesByID(); !maps.Equal(after, before) {
				t.Fatalf("k's mailbox holds its copies %v times by id after the restart, want %v", after, before)
			}
			st, ok := next.State().Contexts[protocol.ContextKey{Session: c.SID, Context: c.Ctx}]
			if registered := ok && st.Status == listenerwire.FanoutContextStatusRegistered; registered != row.registered {
				t.Fatalf("the restarted owner holds c's state %+v, %v; want it registered: %v", st, ok, row.registered)
			}
			stored, err := w.ops.Leader(stateStream).LastBySubject(ctx, stateStream, stateSubject(cKey))
			switch {
			case row.registered:
				if err != nil {
					t.Fatalf("read c's value: %v", err)
				}
				value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](stored.Data)
				if err != nil || value.Status != listenerwire.FanoutContextStatusRegistered || value.Cut == nil || value.HoldSeq != nil {
					t.Fatalf("c's value is %s, %v; want its registered value with no hold position", stored.Data, err)
				}
			case err == nil && natsgo.Header(stored.Header).Get("KV-Operation") == "":
				t.Fatalf("envoy_fanout holds c's value %s, whose head key holds a creation record alone", stored.Data)
			case err != nil && !errors.Is(err, bus.ErrNoMessage):
				t.Fatalf("read c's value: %v", err)
			}
		})
	}
}
