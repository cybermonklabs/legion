package live_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (m *mover) startOf(t *testing.T) native.TransferStart {
	t.Helper()
	record, _ := m.record(t)
	if record.Change == nil || record.Change.Start == nil {
		t.Fatalf("WRONG the record is %+v", record)
	}
	return *record.Change.Start
}

func probeAsks(t *testing.T, m *mover, subject string, body any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(body)
	if body == nil {
		raw = nil
	}
	answer, err := m.Admin.Request(subject, raw, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var told map[string]any
	if err := json.Unmarshal(answer.Data, &told); err != nil || told["error"] != nil {
		t.Fatalf("%s: %v %s", subject, err, answer.Data)
	}
	return told
}

// probeOnlyOthersMailIsLeft lets the log drop what it holds by age, as after three days, and then stores mail of
// other sessions alone.
func probeOnlyOthersMailIsLeft(t *testing.T, m *mover, confirmed uint64) (begins uint64) {
	t.Helper()
	var through uint64
	for range 3 {
		through = m.mail(t, "notifications.team.other", "of another session")
	}
	config := probeAsks(t, m, "$JS.API.STREAM.INFO."+bus.Stream, nil)["config"].(map[string]any)
	age, window := config["max_age"], config["duplicate_window"]
	config["max_age"], config["duplicate_window"] = time.Second, time.Second/2
	probeAsks(t, m, "$JS.API.STREAM.UPDATE."+bus.Stream, config)
	testwait.Until(t, "the log to drop what is old", func() (uint64, bool) { first, _ := m.lastNumber(t); return first, first > through })
	config["max_age"], config["duplicate_window"] = age, window
	probeAsks(t, m, "$JS.API.STREAM.UPDATE."+bus.Stream, config)
	for range 3 {
		m.mail(t, "notifications.team.other", "newer, of another session")
	}
	begins, _ = m.lastNumber(t)
	stood := m.consumer(t)
	t.Logf("the session confirmed %d, the server says %d, and the log begins at %d", confirmed, stood.AckFloor.Stream, begins)
	if stood.AckFloor.Stream+1 >= begins || stood.NumPending != 0 || stood.NumAckPending != 0 {
		t.Errorf("SCENE the consumer is %+v", stood)
	}
	return begins
}

func TestProbeTheMailAgedOut(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names), func(t *testing.T) {
			t.Parallel()
			s := newStand(t, names, nil)
			m := s.mover(t, "had its mail age out")
			m.isServed(t, listenertest.Done, m.Follows)
			confirmed := m.mail(t, m.Follows, "first")
			m.awaitConfirmed(t, confirmed)
			begins := probeOnlyOthersMailIsLeft(t, m, confirmed)
			m.requireMoved(t, moveCase{set: func(*testing.T, *mover) started {
				return started{source: native.StartSourceLogEnd, topics: []string{m.Follows}}
			}})
			if start := m.startOf(t); start.Seq+1 < begins {
				t.Errorf("WRONG the new side starts at %d, and the log begins at %d", start.Seq, begins)
			}
		})
	}
}

func TestProbeTheMailAgedOutAndACopyIsHeldBack(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names), func(t *testing.T) {
			t.Parallel()
			cluster, s := standOnThreeServersWith(t, names)
			const tries = 5
			for try := 1; ; try++ {
				held, found := probePastACopyHeldBack(t, s, cluster, try)
				switch {
				case held:
					return
				case try == tries:
					t.Fatalf("SCENE in %d tries the server that leads the consumer never lacked the message; the last try found %s", tries, found)
				}
			}
		})
	}
}

func TestProbeNothingWasEverConfirmed(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names), func(t *testing.T) {
			t.Parallel()
			s := newStand(t, names, nil)
			m := s.mover(t, "never confirmed anything")
			m.stores(t, m.Follows)
			m.made(t, 0, 0)
			ended := m.mail(t, m.Follows, "ends unread")
			if err := m.JS.DeleteMsg(bus.Stream, ended); err != nil {
				t.Fatal(err)
			}
			m.Seen(t, 4*24*time.Hour)
			if result, code := m.start(t).end(t); code != sessionmove.ExitDone {
				t.Fatalf("WRONG the move ended with %d and\n%s", code, result)
			}
			start := m.startOf(t)
			t.Logf("the message that ended unread was %d: the new side starts at %d by %q with the reason %q", ended, start.Seq, start.Source, start.Reason)
			if start.Seq >= ended {
				t.Errorf("WRONG nobody hears of message %d", ended)
			}
		})
	}
}

func probePastACopyHeldBack(t *testing.T, s *stand, cluster *testnats.Cluster, try int) (held bool, found string) {
	t.Helper()
	m := s.mover(t, fmt.Sprintf("has a copy held back %d", try))
	m.isServed(t, listenertest.Done, m.Follows)
	first := m.mail(t, m.Follows, "first")
	m.awaitConfirmed(t, first)
	begins := probeOnlyOthersMailIsLeft(t, m, first)
	stood := m.consumer(t)
	leads := cluster.Member(stood.Cluster.Leader)
	stores, between := (leads+1)%3, (leads+2)%3
	cluster.MoveStreamLeader(t, bus.Stream, stores)
	there := livetest.Open(t, cluster.Servers[between].URL())
	m.servers = cluster.Servers[between].URL()
	permitted := make(chan struct{})
	permit := sync.OnceFunc(func() { close(permitted) })
	if _, err := there.Admin.Subscribe(recordSubject+m.ID, func(msg *nats.Msg) {
		if record, err := native.DecodeTransfer(msg.Data); err == nil && record.Delete {
			permit()
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := there.Admin.Flush(); err != nil {
		t.Fatal(err)
	}

	const shorterThanAnElection = 3 * time.Second
	var missed uint64
	var thaw func()
	var frozen *time.Timer
	m.atFirst = func() {
		thaw = cluster.FreezeRoutesBetween(t, stores, leads)
		frozen = time.AfterFunc(shorterThanAnElection, thaw)
		ack, err := there.JS.Publish(m.Follows, []byte(livetest.Words))
		if err != nil {
			t.Error(err)
			return
		}
		missed = ack.Sequence
	}
	run := m.start(t)
	testwait.Receive(t, "the command to permit the delete, heard where the command writes", permitted)
	info, err := there.JS.ConsumerInfo(bus.Stream, stood.Name)
	inTime := frozen.Stop()
	thaw()
	if err != nil {
		t.Fatal(err)
	}
	if !inTime || info.Cluster.Leader != stood.Cluster.Leader || info.NumPending != 0 || info.Delivered.Stream >= missed {
		m.kill()
		run.end(t)
		return false, fmt.Sprintf("the servers apart until then %t, the consumer led by %s and before by %s, %d messages pending and message %d delivered, message %d being the one held back",
			inTime, info.Cluster.Leader, stood.Cluster.Leader, info.NumPending, info.Delivered.Stream, missed)
	}
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	start := m.startOf(t)
	t.Logf("confirmed %d, the log begins at %d, held back %d: the new side starts at %d by %q", first, begins, missed, start.Seq, start.Source)
	if start.Seq >= missed || start.Seq != first && start.Seq+1 < begins {
		t.Errorf("WRONG the new side starts at %d, want the confirmed place %d, or a place below %d that does not lie before the log", start.Seq, first, missed)
	}
	m.requireHandedOver(t, stood)
	return true, ""
}
