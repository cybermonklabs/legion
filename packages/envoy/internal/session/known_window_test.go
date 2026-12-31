package session

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_window"
	conn := kvchunktest.SmallPayloadNATS(t)
	open := func(whose string) *KnownSessions {
		t.Helper()
		known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t), WithKnownSessionReplicas(1))...)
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

	base := known.watch()
	base.End(t.Context())
	kv := base.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	waits := &kvwatchtest.ReadWait{}
	known.openMu.Lock()
	known.watchOptions = append(known.watchOptions, waits.Option())
	known.openMu.Unlock()
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()))
	t.Cleanup(window.LetThrough)

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	topics := kvchunktest.Topics("window", 600)
	if err := register(t, other, KnownSession{SessionID: sessionID, Title: "recorded elsewhere", Topics: topics}); err != nil {
		t.Fatalf("record the session through the other listener's store: %v", err)
	}
	head, err := kv.WatchHandle().Get(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the session's key from the bucket: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest: this row is about a record stored in chunks", head.Value())
	}
	kvwatchtest.FinishHeldRead(t, window, waits, known.watch())
	if _, ok := known.Get(sessionID); !ok {
		t.Fatalf("the store answers no record for %s once its read completed: a publish counts the session for nothing and a send to it answers 404", sessionID)
	}
	var matched []string
	known.MatchEach(topics[len(topics)-1], func(record KnownSession) { matched = append(matched, record.SessionID) })
	if !slices.Equal(matched, []string{sessionID}) {
		t.Fatalf("the store matches %v for the record's last topic once its read completed, want %s alone", matched, sessionID)
	}
	known.mu.RLock()
	_, _, err = known.chunks.Join(head.Value())
	known.mu.RUnlock()
	if err != nil {
		t.Fatalf("the store's copy of the chunks does not join %s's manifest once its read completed (%v): the read swept chunks the bucket holds", sessionID, err)
	}
	if !waits.Waiting() {
		t.Fatal("the store's read completed at its scan's end without waiting for its newest record: its scan delivered the record, so the order this row forces did not hold")
	}
}
