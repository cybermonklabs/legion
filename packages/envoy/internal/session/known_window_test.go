package session

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The window of TestASessionAnotherListenerRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes
// for the known-session store, whose record is stored in chunks once it is past one NATS message
// (internal/kvchunk): another listener's store records a session whose record is past the max
// payload after this store's read made its consumer and before the read began. The bucket then
// holds the record's chunks and the manifest that names them, and nothing writes either into this
// store's copies, its copy of the records and its copy of the chunks, which the same read fills
// and sweeps (knownCache). The read's scan delivers neither, since nothing was pending when its
// consumer was made, and every delivery after the scan's end is held. A read that completes at its
// scan's end leaves this store without the session, whose record it answers by id and by topic
// only once the copy follows its bucket (Opened). A read that waits for its own consumer to pass a
// barrier completes only once the consumer has delivered the chunks and the manifest, so the store
// answers the record whole, and its copy of the chunks still joins the manifest. Every wait ends on
// its fact, bounded by the test binary's deadline alone (testwait).
func TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_window"
	conn := kvchunktest.SmallPayloadNATS(t)
	open := func(whose string) *KnownSessions {
		t.Helper()
		known, err := OpenKnownSessions(t.Context(), conn, WithKnownSessionReplicas(1))
		if err != nil {
			t.Fatalf("open %s known-session store: %v", whose, err)
		}
		t.Cleanup(known.StopWatch)
		testwait.Until(t, whose+" known-session store's first read to complete", func() (bool, bool) {
			opened := known.Opened()
			return opened, opened
		})
		return known
	}
	known := open("this listener's")
	other := open("the other listener's")

	// This store's read under test is its new watcher's, on a handle that holds the read in its
	// window. The watcher is ended rather than the store stopped (StopWatch), which would keep the
	// store from installing another.
	base := known.watch()
	base.End(t.Context())
	kv := base.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()))
	t.Cleanup(window.LetThrough)

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	topics := kvchunktest.Topics("window", 600)
	if err := other.RecordWithin(t.Context(), KnownSession{SessionID: sessionID, Title: "recorded elsewhere", Topics: topics}); err != nil {
		t.Fatalf("record the session through the other listener's store: %v", err)
	}
	head, err := kv.WatchHandle().Get(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the session's key from the bucket: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest: this row is about a record stored in chunks", head.Value())
	}
	joins := func() error {
		known.mu.RLock()
		defer known.mu.RUnlock()
		_, _, err := known.chunks.Join(head.Value())
		return err
	}
	if _, held := known.cached(sessionID); held {
		t.Fatal("this store's copy holds the other listener's record before its read began: the order this row forces did not hold")
	}
	if err := joins(); err == nil {
		t.Fatal("this store's copy of the chunks joins the other listener's manifest before its read began: the order this row forces did not hold")
	}
	lastSeq := func() uint64 {
		state, err := kv.ReadStreamState(t.Context())
		if err != nil {
			t.Fatalf("read the known-session bucket's stream: %v", err)
		}
		return state.LastSeq
	}
	recorded := lastSeq()
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after the
	// manifest and waits for its consumer to deliver the chunks, the manifest and the barrier.
	watcher := known.watch()
	testwait.Until(t, "the read to follow its bucket or store its barrier", func() (bool, bool) {
		done := watcher.Following() || lastSeq() > recorded
		return done, done
	})
	if !watcher.Following() {
		window.LetThrough()
		testwait.Until(t, "the read to complete past its barrier", func() (bool, bool) {
			following := watcher.Following()
			return following, following
		})
	}
	if !known.Opened() {
		t.Fatal("the store does not answer once its read completed")
	}
	record, ok := known.Get(sessionID)
	if !ok {
		t.Fatalf("the store answers no record for %s once its read completed: a publish counts the session for nothing and a send to it answers 404", sessionID)
	}
	if !slices.Equal(record.Topics, topics) {
		t.Fatalf("the store answers %s's record with %d topics once its read completed, want the %d recorded, whole", sessionID, len(record.Topics), len(topics))
	}
	var matched []string
	known.MatchEach(topics[len(topics)-1], func(record KnownSession) { matched = append(matched, record.SessionID) })
	if !slices.Equal(matched, []string{sessionID}) {
		t.Fatalf("the store matches %v for the record's last topic once its read completed, want %s alone", matched, sessionID)
	}
	if err := joins(); err != nil {
		t.Fatalf("the store's copy of the chunks does not join %s's manifest once its read completed (%v): the read swept chunks the bucket holds", sessionID, err)
	}
}
