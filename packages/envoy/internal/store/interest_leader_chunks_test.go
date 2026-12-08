package store

import (
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Another registry stores a chunked interest after the read's barrier was written, but before
// its delivery. Every delivery after that barrier stays held: only the leader's answers can fill
// this registry's copy, and its manifest must follow its chunks rather than Unmarked's key order.
func TestAnInterestWrittenAfterTheReadBarrierIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID, machineID = "ses_interest_leader_chunks", "m1"
	reg, other, kv, logs := interestLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the interest leader read")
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

// The list names one manifest generation. Its real leader request is held while another
// registry replaces it with chunks outside that list and the consumer's filter.
func TestAnInterestReplacedAfterTheKeyListIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID, machineID = "ses_interest_leader_replaced", "m1"
	reg, other, kv, logs := interestLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the interest replacement leader read")
	relay := testnats.StartUnansweredRelayOn(t, kv.Streams().Conn().ConnectedUrl(), "$JS.API.STREAM.MSG.GET.KV_"+kv.Bucket())
	var options []bus.ConnectOption
	if end, bounded := testwait.GiveUpAt(t); bounded {
		options = append(options, bus.WithBucketReadTimeout(time.Until(end)))
	}
	client, err := bus.Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the interest leader reader through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	relay.HoldNext(release)

	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	reg.watcher = kvwatch.New("interest registry",
		bus.NewKeyValue(kv.Legacy(), window, interestLeaderReadsOn{JetStream: kv.Streams(), conn: client.Connection()}),
		interestCache{reg}, kvwatch.WithLogger(slog.New(logs)), kvwatch.WithKeys(sessionID))
	reg.watcher.Start()
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the interest read's stored barrier before its delivery", window.Barrier())
	if _, err := other.Upsert(Interest{SessionID: sessionID, MachineID: machineID, Dir: "/listed"}, kvchunktest.Topics("listed", 600)); err != nil {
		t.Fatalf("store the interest generation the read will list: %v", err)
	}
	listed := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	window.PassBarrier()
	testwait.Until(t, "the interest manifest's leader request after the key list to reach the relay", func() (int, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the held interest manifest's read")
		sent := relay.Sent()
		return sent, sent > 0
	})

	topics := kvchunktest.Topics("replacement", 600)
	if _, err := other.Upsert(Interest{SessionID: sessionID, MachineID: machineID, Dir: "/replacement"}, topics); err != nil {
		t.Fatalf("replace the interest while its manifest request is held: %v", err)
	}
	stored, _, err := other.RefreshAt(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the replacement interest the other registry stored: %v", err)
	}
	replacement := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	if replacement.Generation == listed.Generation {
		t.Fatal("the replacement interest kept the listed chunk generation")
	}
	if _, held := reg.Cached(sessionID); held {
		t.Fatal("the consumer delivered the replacement interest while its post-barrier deliveries were held")
	}
	let()
	testwait.Until(t, "the interest replacement read to complete while later deliveries remain held", func() (bool, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the interest replacement leader read")
		following := reg.watcher.Following()
		return following, following
	})
	list, err := reg.List()
	if err != nil {
		t.Fatalf("list the completed read's replacement interest: %v", err)
	}
	at := slices.IndexFunc(list, func(item Interest) bool { return item.SessionID == sessionID })
	if at < 0 {
		t.Fatalf("the completed leader verification lists no %s while consumer deliveries remain held, want the whole replacement interest", sessionID)
	}
	if item := list[at]; item.MachineID != machineID || item.Dir != "/replacement" || !slices.Equal(item.Topics, stored.Topics) {
		t.Fatalf("the completed leader verification lists the replacement on %q in %q with %d topics, want %s in /replacement with all %d stored topics", item.MachineID, item.Dir, len(item.Topics), machineID, len(stored.Topics))
	}
	if matched := reg.Match(machineID, topics[len(topics)-1]); len(matched) != 1 || matched[0].SessionID != sessionID {
		t.Fatalf("the completed replacement verification matches %d interests for the last topic, want %s alone", len(matched), sessionID)
	}
}

// Only list and leader requests use the relayed connection; the real consumer stays independent.
type interestLeaderReadsOn struct {
	jetstream.JetStream
	conn *nats.Conn
}

func (s interestLeaderReadsOn) Conn() *nats.Conn { return s.conn }

func interestLeaderStores(t *testing.T) (*Registry, *Registry, bus.KeyValue, *logtest.Recorder) {
	t.Helper()
	conn := kvchunktest.SmallPayloadNATS(t)
	logs := &logtest.Recorder{}
	open := func() *Registry {
		r, err := Open(testwait.Context(t), conn, WithReplicas(1), WithLogger(slog.New(logs)))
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
	return reg, other, reg.watcher.KV(), logs
}
