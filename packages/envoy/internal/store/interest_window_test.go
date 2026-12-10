package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Another listener stores a session's interest past one NATS message, so in chunks a manifest
// names (internal/kvchunk), after this registry's read of the interest bucket made its consumer and
// before the read began. The bucket then holds the chunks and the manifest, and nothing writes
// either into this registry's copies, its copy of the interests and its copy of the chunks, which
// the same read fills and sweeps (interestCache). The read's scan delivers neither, since nothing
// was pending when its consumer was made, and every delivery after the scan's end is held. A read
// that completes at its scan's end leaves the copy without the session: the list, which answers
// once the copy can be served (Servable), leaves it out, and a publish to one of its topics matches
// nobody. A read that waits for its own consumer to pass a barrier completes only once the consumer
// has delivered the chunks and the manifest, so the copy holds the interest whole, and its copy of
// the chunks still joins the manifest. Every wait ends on its fact, bounded by the test binary's
// deadline alone (testwait).
func TestAnInterestAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes(t *testing.T) {
	const sessionID, machineID = "ses_interest_window", "m1"
	conn := kvchunktest.SmallPayloadNATS(t)
	open := func(whose string) *Registry {
		t.Helper()
		reg, err := Open(t.Context(), conn, WithReplicas(1))
		if err != nil {
			t.Fatalf("open %s registry: %v", whose, err)
		}
		t.Cleanup(reg.StopWatch)
		testwait.Until(t, whose+" interest registry's first read to complete", func() (bool, bool) {
			following := reg.watcher.Following()
			return following, following
		})
		return reg
	}
	reg := open("this listener's")
	other := open("the other listener's")

	reg.watcher.End(t.Context())
	kv := reg.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), interestCache{reg}, kvwatch.WithLogger(reg.logger()))
	t.Cleanup(window.LetThrough)
	reg.watcher.Start()

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	topics := kvchunktest.Topics("window", 600)
	if _, err := other.Upsert(Interest{SessionID: sessionID, MachineID: machineID, Dir: "/window"}, topics); err != nil {
		t.Fatalf("store the interest through the other listener's registry: %v", err)
	}
	stored, _, err := other.RefreshAt(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the interest the other listener stored from the bucket: %v", err)
	}
	head, err := kv.WatchHandle().Get(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the session's key from the bucket: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest: this row is about a record stored in chunks", head.Value())
	}
	joins := func() error {
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		_, _, err := reg.chunks.Join(head.Value())
		return err
	}
	if _, held := reg.Cached(sessionID); held {
		t.Fatal("this registry's copy holds the other listener's interest before its read began: the order this row forces did not hold")
	}
	if err := joins(); err == nil {
		t.Fatal("this registry's copy of the chunks joins the other listener's manifest before its read began: the order this row forces did not hold")
	}
	lastSeq := func() uint64 {
		state, err := kv.ReadStreamState(t.Context())
		if err != nil {
			t.Fatalf("read the interest bucket's stream: %v", err)
		}
		return state.LastSeq
	}
	upserted := lastSeq()
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after the
	// manifest and waits for its consumer to deliver the chunks, the manifest and the barrier.
	testwait.Until(t, "the read to follow its bucket or store its barrier", func() (bool, bool) {
		done := reg.watcher.Following() || lastSeq() > upserted
		return done, done
	})
	if !reg.watcher.Following() {
		window.LetThrough()
		testwait.Until(t, "the read to complete past its barrier", func() (bool, bool) {
			following := reg.watcher.Following()
			return following, following
		})
	}
	listed, err := reg.List()
	if err != nil {
		t.Fatalf("the registry cannot list its copy once its read completed: %v", err)
	}
	at := slices.IndexFunc(listed, func(item Interest) bool { return item.SessionID == sessionID })
	if at < 0 {
		t.Fatalf("the registry lists %d sessions once its read completed, none of them %s: GET /v1/interests/ answers this list", len(listed), sessionID)
	}
	if item := listed[at]; item.MachineID != machineID || !slices.Equal(item.Topics, stored.Topics) {
		t.Fatalf("the registry lists %s on %q with %d topics once its read completed, want %s with the %d the bucket holds, whole",
			sessionID, item.MachineID, len(item.Topics), machineID, len(stored.Topics))
	}
	if matched := reg.Match(machineID, topics[len(topics)-1]); len(matched) != 1 || matched[0].SessionID != sessionID {
		t.Fatalf("the registry matches %d sessions for the interest's last topic once its read completed, want %s alone", len(matched), sessionID)
	}
	if err := joins(); err != nil {
		t.Fatalf("the registry's copy of the chunks does not join %s's manifest once its read completed (%v): the read swept chunks the bucket holds", sessionID, err)
	}
}
