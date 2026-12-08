package store

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Another registry stores a chunked interest after the read's barrier was written, but before
// its delivery. Every delivery after that barrier stays held: only the leader's answers can fill
// this registry's copy, and its manifest must follow its chunks rather than Unmarked's key order.
func TestAnInterestWrittenAfterTheReadBarrierIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID, machineID = "ses_interest_leader_chunks", "m1"
	conn := kvchunktest.SmallPayloadNATS(t)
	open := func() *Registry {
		r, err := Open(testwait.Context(t), conn, WithReplicas(1))
		if err != nil {
			t.Fatalf("open the interest registry: %v", err)
		}
		t.Cleanup(r.StopWatch)
		testwait.Until(t, "the interest registry's first read to complete", func() (bool, bool) {
			following := r.watcher.Following()
			return following, following
		})
		return r
	}
	reg, other := open(), open()
	reg.watcher.End(testwait.Context(t))
	kv := reg.watcher.KV()
	logs := &logtest.Recorder{}
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), interestCache{reg}, kvwatch.WithLogger(slog.New(logs)))
	reg.watcher.Start()
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the read's stored barrier before its delivery", window.Barrier())

	topics := kvchunktest.Topics("leader", 600)
	if _, err := other.Upsert(Interest{SessionID: sessionID, MachineID: machineID, Dir: "/leader"}, topics); err != nil {
		t.Fatalf("store the interest through the other registry: %v", err)
	}
	stored, _, err := other.RefreshAt(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the interest the other registry stored: %v", err)
	}
	kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	if _, held := reg.Cached(sessionID); held {
		t.Fatal("the consumer delivered the post-barrier interest while its deliveries were held")
	}
	window.PassBarrier()
	testwait.Until(t, "the interest read to complete while post-barrier deliveries remain held", func() (bool, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the interest leader read")
		following := reg.watcher.Following()
		return following, following
	})

	listed, err := reg.List()
	if err != nil {
		t.Fatalf("list the completed read's interests: %v", err)
	}
	at := slices.IndexFunc(listed, func(item Interest) bool { return item.SessionID == sessionID })
	if at < 0 {
		t.Fatalf("the completed leader verification lists no %s while consumer deliveries remain held, want the whole post-barrier interest", sessionID)
	}
	if item := listed[at]; item.MachineID != machineID || !slices.Equal(item.Topics, stored.Topics) {
		t.Fatalf("the completed leader verification lists %s on %q with %d topics, want %s with all %d stored topics", sessionID, item.MachineID, len(item.Topics), machineID, len(stored.Topics))
	}
	if matched := reg.Match(machineID, topics[len(topics)-1]); len(matched) != 1 || matched[0].SessionID != sessionID {
		t.Fatalf("the completed leader verification matches %d interests for the last topic, want %s alone", len(matched), sessionID)
	}
}
