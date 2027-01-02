package live_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type started struct {
	source      native.StartSource
	reason      native.FloorUnknownReason
	from, below uint64
	topics      []string
	refused     []string
}

type moveCase struct {
	name string
	set  func(t *testing.T, m *mover) started
	run  func(t *testing.T, m *mover, want started) (progress string)
}

func TestAMoveTakesThePlaceAndTheTopics(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names)+" names", func(t *testing.T) {
			t.Parallel()
			s := newStand(t, names, nil)
			stays := s.mover(t, "stays")
			stays.isServed(t, listenertest.Done, stays.Follows)
			stays.awaitConfirmed(t, stays.mail(t, stays.Follows, "before the others move"))
			before := stays.consumer(t)
			t.Run("each", func(t *testing.T) {
				for _, tc := range moveCases() {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						m := s.mover(t, tc.name)
						m.requireMoved(t, tc)
					})
				}
			})
			if after := stays.consumer(t); after == nil || after.Name != before.Name || !after.Created.Equal(before.Created) || !slices.Equal(after.Config.FilterSubjects, before.Config.FilterSubjects) {
				t.Errorf("the consumer of a session that stayed was %+v and is %+v", before, after)
			}
			stays.awaitConfirmed(t, stays.mail(t, stays.Follows, "after the others moved"))
		})
	}
}

func TestNothingIsServedWhileAMoveIsOpen(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names), func(t *testing.T) {
			t.Parallel()
			s := newStand(t, names, nil)
			stays, m := s.mover(t, "stays"), s.mover(t, "is open for long")
			stays.isServed(t, listenertest.Done, stays.Follows)
			m.isServed(t, listenertest.Done, m.Follows)
			first := m.mail(t, m.Follows, "first")
			m.awaitConfirmed(t, first)
			m.atSignIn(func() { m.service.OldLogins = 12 * time.Minute })
			run := m.start(t)
			testwait.Until(t, "the record to wait for the old logins", func() (int, bool) {
				writes := m.writes()
				return len(writes), len(writes) > 0 && writes[len(writes)-1].Step == native.TransferStepLogins
			})
			m.hasTheListenerAsk(t)
			heard := m.client.Frames()
			during := m.mail(t, m.Follows, "while the move is open")
			for range 3 {
				m.isRefused(t, "while the move is open")
				stays.awaitConfirmed(t, stays.mail(t, stays.Follows, "while the other one moves"))
			}
			if now := m.client.Frames(); now != heard {
				t.Errorf("the old side delivered %d messages while the move was open", now-heard)
			}
			m.atSignIn(func() { m.service.OldLogins = 0 })
			if result, code := run.end(t); code != sessionmove.ExitDone {
				t.Fatalf("the move ended with %d and\n%s", code, result)
			}
			m.requireStart(t, started{source: native.StartSourceServer, from: first, below: during, topics: []string{m.Follows}})
			if now := m.client.Frames(); now != heard {
				t.Errorf("the old side delivered %d messages in all", now-heard)
			}
		})
	}
}

func TestAMoveEndsThoughTheAnswerToTheDeleteIsLost(t *testing.T) {
	t.Parallel()
	var proxy *testnats.Proxy
	s := newStand(t, consumernames.ModeFixed, func(url string) string {
		proxy = testnats.StartProxy(t, url)
		return proxy.URL()
	})
	m := s.mover(t, "loses the answer")
	want := m.owesOneToItsClient(t)
	stood := m.consumer(t)
	answer := proxy.WithholdDelivery("", "consumer_delete_response")
	run := m.start(t)
	testwait.Receive(t, "the answer to the delete", answer.Held())
	answer.Drop()
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	m.requireStart(t, want)
	m.awaitRefused(t, "the listener to end the delete whose answer was lost")
	m.requireHandedOver(t, stood)

	refused := s.count(t, refusals)
	const asks = 14
	for range asks {
		m.isRefused(t, "long after the move")
	}
	if more := s.count(t, refusals) - refused; more != asks {
		t.Errorf("%d refused registrations counted as %d", asks, more)
	}
}

func TestARestartThatHangsDuringAMoveMakesNoConsumer(t *testing.T) {
	t.Parallel()
	t.Run("fixed names", func(t *testing.T) {
		t.Parallel()
		restartHangs(t, consumernames.ModeFixed, func(proxy *testnats.Proxy, _ *mover, stood string) *testnats.Withheld {
			return proxy.Withhold("$JS.API.CONSUMER.DELETE."+bus.Stream+"."+stood, "")
		})
	})
	t.Run("fresh names", func(t *testing.T) {
		t.Parallel()
		restartHangs(t, consumernames.ModeFresh, func(proxy *testnats.Proxy, m *mover, _ string) *testnats.Withheld {
			return proxy.Withhold("$KV."+consumernames.SessionBucket+"."+m.ID, `"replace"`)
		})
	})
}

func restartHangs(t *testing.T, names consumernames.Mode, hold func(proxy *testnats.Proxy, m *mover, stood string) *testnats.Withheld) {
	var proxy *testnats.Proxy
	s := newStand(t, names, func(url string) string {
		proxy = testnats.StartProxy(t, url)
		return proxy.URL()
	})
	m := s.mover(t, "restarts during its move")
	want := m.owesOneToItsClient(t)
	stood := m.consumer(t)
	makesAgain := hold(proxy, m, stood.Name)
	proxy.ForgetClients()
	testwait.Receive(t, "the first request of the restart to make the consumer again", makesAgain.Held())
	at := time.Now()

	run := m.start(t)
	m.awaitPermission(t)
	if err := m.JS.DeleteConsumer(bus.Stream, stood.Name); err != nil {
		t.Fatal(err)
	}
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	m.requireStart(t, want)
	testwait.Span(t, time.Until(at.Add(bus.SessionConsumerCallTimeout+time.Second)), "the restart hangs past its time limit")
	makesAgain.Release()
	m.awaitRefused(t, "the listener to answer a registration again")
	made := func() (made []string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for name, times := range s.created {
			for range times {
				made = append(made, name)
			}
		}
		return made
	}
	before := made()
	stays := s.mover(t, "stays")
	stays.isServed(t, listenertest.Done, stays.Follows)
	stays.awaitConfirmed(t, stays.mail(t, stays.Follows, "after the move"))
	m.requireHandedOver(t, stood)
	if !slices.Equal(before, []string{stood.Name}) || len(made()) != 2 {
		t.Errorf("the consumers made are %v and then %v, want the one of the session, before its move, and then the one of the session that stays", before, made())
	}
}

func standOnThreeServers(t *testing.T) (*testnats.Cluster, *stand) {
	t.Helper()
	return standOnThreeServersWith(t, consumernames.ModeFixed)
}

func standOnThreeServersWith(t *testing.T, names consumernames.Mode) (*testnats.Cluster, *stand) {
	t.Helper()
	cluster := testnats.StartClusterConfig(t, 3, livetest.Config(t, ""))
	return cluster, newStandAt(t, cluster.URL(), names, nil, bus.ReplicasEnvVar+"=3")
}

func TestAMoveAfterThreeDaysWithoutMail(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names)+" names on one server", func(t *testing.T) {
			t.Parallel()
			movesAfterThreeDaysWithoutMail(t, newStand(t, names, nil))
		})
		t.Run(string(names)+" names on three servers", func(t *testing.T) {
			t.Parallel()
			_, s := standOnThreeServersWith(t, names)
			movesAfterThreeDaysWithoutMail(t, s)
		})
	}
}

func movesAfterThreeDaysWithoutMail(t *testing.T, s *stand) {
	t.Helper()
	old := s.mover(t, "had no mail for three days")
	old.isServed(t, listenertest.Done, old.Follows)
	confirmed := old.mail(t, old.Follows, "first")
	old.awaitConfirmed(t, confirmed)
	old.endByAge(t, old.mail(t, "notifications.team.other", "of another session"))
	for range 3 {
		old.mail(t, "notifications.team.other", "newer, of another session")
	}
	first, _ := s.lastNumber(t)
	if stands := old.consumer(t); stands.AckFloor.Stream != confirmed || first <= confirmed+1 {
		t.Fatalf("the log begins at %d, and the consumer has confirmed %d, want it at %d and the log to begin later", first, stands.AckFloor.Stream, confirmed)
	}
	old.requireMoved(t, moveCase{set: func(*testing.T, *mover) started {
		return started{source: native.StartSourceLogEnd, topics: []string{old.Follows}}
	}})
}

func (m *mover) endByAge(t *testing.T, through uint64) {
	t.Helper()
	kept := m.logSettings(t, "INFO", nil)
	short := maps.Clone(kept)
	short["max_age"], short["duplicate_window"] = time.Second, time.Second/2
	m.logSettings(t, "UPDATE", short)
	testwait.Until(t, "the log to drop what is old", func() (uint64, bool) {
		first, _ := m.lastNumber(t)
		return first, first > through
	})
	m.logSettings(t, "UPDATE", kept)
}

func (m *mover) logSettings(t *testing.T, call string, settings map[string]any) map[string]any {
	t.Helper()
	var body []byte
	if settings != nil {
		raw, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		body = raw
	}
	answer, err := m.Admin.RequestWithContext(testwait.Context(t), "$JS.API.STREAM."+call+"."+bus.Stream, body)
	if err != nil {
		t.Fatal(err)
	}
	var told struct {
		Config map[string]any `json:"config"`
		Error  any            `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &told); err != nil || told.Error != nil {
		t.Fatalf("the log's settings, asked by %s: %v, %s", call, err, answer.Data)
	}
	return told.Config
}

func TestAMoveSkipsNoMessageThatAServersCopyLacks(t *testing.T) {
	t.Parallel()
	cluster, s := standOnThreeServers(t)
	const tries = 3
	for try := 1; ; try++ {
		held, found := movesPastACopyHeldBack(t, s, cluster, try)
		switch {
		case held:
			return
		case try == tries:
			t.Fatalf("in %d tries the server that leads the consumer never lacked the message while the place was read; the last try found %s", tries, found)
		}
	}
}

func movesPastACopyHeldBack(t *testing.T, s *stand, cluster *testnats.Cluster, try int) (held bool, found string) {
	t.Helper()
	m := s.mover(t, fmt.Sprintf("has a copy held back %d", try))
	m.isServed(t, listenertest.Done, m.Follows)
	first := m.mail(t, m.Follows, "first")
	m.awaitConfirmed(t, first)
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
	m.requireStart(t, started{source: native.StartSourceServer, from: first, below: missed, topics: []string{m.Follows}})
	m.requireHandedOver(t, stood)
	return true, ""
}

func (m *mover) requireMoved(t *testing.T, tc moveCase) {
	t.Helper()
	want := tc.set(t, m)
	stood := m.consumer(t)
	if want.source == native.StartSourceLogEnd {
		_, want.from = m.lastNumber(t)
	}
	var progress string
	if tc.run == nil {
		progress = m.moves(t)
	} else if progress = tc.run(t, m, want); progress == "" {
		return
	}
	switch first, last := m.lastNumber(t); {
	case want.source == native.StartSourceLogEnd:
		want.below = last + 1
	case want.reason != "":
		want.from, want.below = first-1, first
	}
	m.requireStart(t, want)
	m.requireHandedOver(t, stood)
	for _, topic := range want.refused {
		if !strings.Contains(progress, topic) {
			t.Errorf("the output does not name the refused topic %s:\n%s", topic, progress)
		}
	}
}

func (m *mover) requireStart(t *testing.T, want started) {
	t.Helper()
	record, _ := m.record(t)
	if record.State != native.TransferClosed || record.Change == nil || record.Change.Side != native.SideNative || record.Change.Start == nil {
		t.Fatalf("the record is %+v", record)
	}
	start := *record.Change.Start
	if start.Source != want.source || start.Reason != want.reason || start.Log != m.log || start.Seq < want.from || start.Seq >= want.below {
		t.Errorf("the new side starts at %d of %s by %q with the reason %q, want from %d and below %d of %s by %q with %q", start.Seq, start.Log, start.Source, start.Reason, want.from, want.below, m.log, want.source, want.reason)
	}
	topics := slices.Clone(start.Topics)
	slices.Sort(topics)
	slices.Sort(want.topics)
	if !slices.Equal(topics, want.topics) {
		t.Errorf("the record holds %d topics, want %d: %v", len(topics), len(want.topics), topics[:min(len(topics), 5)])
	}
}

func (m *mover) requireHandedOver(t *testing.T, stood *nats.ConsumerInfo) {
	t.Helper()
	if now := m.consumer(t); now != nil {
		t.Errorf("after the move the consumer %s stands, made at %s", now.Name, now.Created)
	}
	if m.signedInPath() != string(native.SideNative) {
		t.Errorf("the sign-in says %s after the move", m.signedInPath())
	}
	m.isRefused(t, "after the move")
	if stood == nil {
		return
	}
	writes := m.awaitClosed(t)
	permitted := slices.IndexFunc(writes, func(w written) bool { return w.Change != nil && w.Change.Start != nil })
	m.mu.Lock()
	defer m.mu.Unlock()
	if gone, was := m.deleted[stood.Name]; permitted < 0 || !was || gone.Before(writes[permitted].at) {
		t.Errorf("the consumer %s went at %s, and the record of %d writes held the place from write %d on", stood.Name, gone, len(writes), permitted)
		if permitted >= 0 && was {
			t.Logf("CONTROL consumer deleted %s before the write that holds the place, which the hub stored at %s", writes[permitted].at.Sub(gone), writes[permitted].at)
		}
		t.Logf("CONTROL the listener's sweeps:\n%s", m.listener.Output.Lines("session consumer sweep pass"))
	}
}

func moveCases() []moveCase {
	owesNothing := func(t *testing.T, m *mover) uint64 {
		seq := m.mail(t, m.Follows, "confirmed")
		m.made(t, 1, 1)
		m.mail(t, "notifications.team.other", "of another session")
		return seq
	}
	atTheEnd := func(m *mover) started { return started{source: native.StartSourceLogEnd, topics: []string{m.Follows}} }
	confirmed := func(m *mover, from, below uint64) started {
		return started{source: native.StartSourceServer, from: from, below: below, topics: []string{m.Follows}}
	}
	return []moveCase{
		{name: "each message was confirmed and its registration stands", set: func(t *testing.T, m *mover) started {
			m.isServed(t, listenertest.Done, m.Follows)
			m.mail(t, m.Follows, "first")
			m.awaitConfirmed(t, m.mail(t, m.Follows, "second"))
			return atTheEnd(m)
		}},
		{name: "a message was delivered and not confirmed", set: func(t *testing.T, m *mover) started {
			m.isServed(t, func(frame listenertest.Frame) []string {
				if strings.Contains(string(frame.Msg.Data), "it waits") {
					return []string{bus.RelayReplyReceived}
				}
				return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
			}, m.Follows)
			first := m.mail(t, m.Follows, "first")
			m.awaitConfirmed(t, first)
			second := m.mail(t, m.Follows, "it waits")
			m.hears(t, "it waits")
			return confirmed(m, first, second)
		}},
		{name: "a message was never delivered", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			first, second := m.mail(t, m.Follows, "first"), m.mail(t, m.Follows, "second")
			m.made(t, 1, 1)
			return confirmed(m, first, second)
		}},
		{name: "the consumer is gone and the listener noted its place", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			noted := m.mail(t, m.Follows, "noted")
			m.mail(t, m.Follows, "after the note")
			m.Note(t, bus.SessionResumeRecord{Floor: noted, StreamID: m.log, Since: time.Now()})
			return started{source: native.StartSourceNote, from: noted, below: noted + 1, topics: []string{m.Follows}}
		}},
		{name: "the consumer is gone and nobody noted its place", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			m.mail(t, m.Follows, "kept")
			return started{source: native.StartSourceNone, reason: native.FloorUnknownConsumerMissing, topics: []string{m.Follows}}
		}},
		{name: "the note is of another log", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			m.Note(t, bus.SessionResumeRecord{Floor: m.mail(t, m.Follows, "kept"), StreamID: "another-log", Since: time.Now()})
			return started{source: native.StartSourceNone, reason: native.FloorUnknownStreamReplaced, topics: []string{m.Follows}}
		}},
		{name: "seen four days ago and its only message ended unread", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			first := owesNothing(t, m)
			ended := m.mail(t, m.Follows, "ends unread")
			if err := m.JS.DeleteMsg(bus.Stream, ended); err != nil {
				t.Fatal(err)
			}
			m.Seen(t, 4*24*time.Hour)
			return confirmed(m, first, ended)
		}},
		{name: "seen 70 hours ago", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			first := owesNothing(t, m)
			m.Seen(t, 70*time.Hour)
			return confirmed(m, first, first+1)
		}},
		{name: "seen 68 hours ago", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			owesNothing(t, m)
			m.Seen(t, 68*time.Hour)
			return atTheEnd(m)
		}},
		{name: "its topics lie in pieces", set: func(t *testing.T, m *mover) started {
			topics := topicsOf(m, 300, 100)
			m.PutInPieces(t, bus.InterestBucket, inPieces(m, topics))
			owesNothing(t, m)
			m.Seen(t, time.Hour)
			return started{source: native.StartSourceLogEnd, topics: topics}
		}},
		{name: "a piece of its topics is missing", set: func(t *testing.T, m *mover) started {
			pieces := m.PutInPieces(t, bus.InterestBucket, inPieces(m, []string{m.Follows}))
			if err := m.Bucket(t, bus.InterestBucket).Purge(pieces[1]); err != nil {
				t.Fatal(err)
			}
			owesNothing(t, m)
			return started{}
		}, run: func(t *testing.T, m *mover, _ started) string {
			result, code := m.start(t).end(t)
			want := "refused: legacy serves " + m.ID + ". Nothing was written.\n  old_side_unread: the session's row of topics in envoy_interests: the stored value does not decode\n"
			if result != want || code != sessionmove.ExitRefused || len(m.writes()) != 0 || m.requests != 0 || m.consumer(t) == nil {
				t.Errorf("the move ended with %d, %d writes, %d requests, the consumer %v and\n%swant\n%s", code, len(m.writes()), m.requests, m.consumer(t), result, want)
			}
			return ""
		}},
		{name: "the record of when it was seen lies in pieces", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			owesNothing(t, m)
			m.PutInPieces(t, bus.KnownSessionBucket, session.KnownSession{SessionID: m.ID, LastSeen: time.Now().UnixMilli(), Topics: topicsOf(m, 1000, 100)})
			return atTheEnd(m)
		}},
		{name: "a piece of the record of when it was seen is missing", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows)
			first := owesNothing(t, m)
			pieces := m.PutInPieces(t, bus.KnownSessionBucket, session.KnownSession{SessionID: m.ID, LastSeen: time.Now().UnixMilli(), Topics: topicsOf(m, 1000, 100)})
			if err := m.Bucket(t, bus.KnownSessionBucket).Purge(pieces[1]); err != nil {
				t.Fatal(err)
			}
			return confirmed(m, first, first+1)
		}},
		{name: "one topic ends and one begins while it moves", set: func(t *testing.T, m *mover) started {
			ends, begins := m.Follows+".ends", m.Follows+".begins"
			m.isServed(t, listenertest.Done, m.Follows, ends)
			m.awaitConfirmed(t, m.mail(t, m.Follows, "first"))
			m.atFirst = func() {
				if answer := m.unfollows(t, ends); answer.status != http.StatusOK {
					t.Errorf("the end of a topic was answered %d %s", answer.status, answer.body)
				}
				if answer := m.registers(t, m.Follows, begins); !answer.elsewhere() {
					t.Errorf("the start of a topic was answered %d %s", answer.status, answer.body)
				}
			}
			return atTheEnd(m)
		}},
		{name: "a topic that brings nothing", set: func(t *testing.T, m *mover) started {
			m.stores(t, m.Follows, refusedHere)
			owesNothing(t, m)
			m.Seen(t, time.Hour)
			want := atTheEnd(m)
			want.refused = []string{refusedHere}
			return want
		}},
		{name: "wide topics", set: func(t *testing.T, m *mover) started {
			wide := []string{"notifications.github.example.app.>", "notifications.github.example.*.pr.>", "notifications.dispatch.issue.EXAMPLE.>", "notifications.slack.>"}
			m.isServed(t, listenertest.Done, append([]string{m.Follows}, wide...)...)
			m.awaitConfirmed(t, m.mail(t, m.Follows, "first"))
			if filters := m.consumer(t).Config.FilterSubjects; slices.Contains(filters, wide[0]) {
				t.Fatalf("the listener takes a repository whole: %v", filters)
			}
			want := atTheEnd(m)
			want.topics = append(want.topics, wide...)
			return want
		}},
		{name: "many short topics", set: func(t *testing.T, m *mover) started {
			topics := upTo(t, m, 60)
			if len(topics) <= 256 {
				t.Fatalf("the list has %d topics", len(topics))
			}
			m.stores(t, topics...)
			owesNothing(t, m)
			m.Seen(t, time.Hour)
			return started{source: native.StartSourceLogEnd, topics: topics}
		}},
		{name: "few long topics", set: func(t *testing.T, m *mover) started {
			topics := upTo(t, m, 380)
			if len(topics) > 256 {
				t.Fatalf("the list has %d topics", len(topics))
			}
			m.stores(t, topics...)
			owesNothing(t, m)
			m.Seen(t, time.Hour)
			return started{source: native.StartSourceLogEnd, topics: topics}
		}},
		{name: "stopped right before the permission", set: owesOne, run: func(t *testing.T, m *mover, _ started) string {
			m.stopsAtThePermission(t, false)
			if record, _ := m.record(t); record.State != native.TransferOpen || record.Delete || record.Change.Start != nil {
				t.Errorf("before the permission the record is %+v", record)
			}
			if m.consumer(t) == nil {
				t.Errorf("before the permission the consumer is gone")
			}
			return m.moves(t)
		}},
		{name: "stopped right after the permission", set: owesOne, run: func(t *testing.T, m *mover, want started) string {
			m.stopsAtThePermission(t, true)
			record, _ := m.record(t)
			if record.State != native.TransferOpen || !record.Delete || record.Change.Start == nil || record.Change.Start.Seq < want.from || record.Change.Start.Seq >= want.below || !slices.Equal(record.Change.Start.Topics, want.topics) {
				t.Errorf("after the permission the record is %+v", record)
			}
			return m.moves(t)
		}},
	}
}

func owesOne(t *testing.T, m *mover) started {
	m.stores(t, m.Follows)
	first, second := m.mail(t, m.Follows, "first"), m.mail(t, m.Follows, "second")
	m.made(t, 1, 1)
	return started{source: native.StartSourceServer, from: first, below: second, topics: []string{m.Follows}}
}

func (m *mover) made(t *testing.T, delivered, confirmed int) {
	t.Helper()
	name := m.FixedName(t)
	if m.names == consumernames.ModeFresh {
		name = consumernames.SessionPrefix + "~" + id.New()
		m.Put(t, consumernames.SessionBucket, consumernames.Record{Key: m.ID, Current: name})
	}
	m.Consumer(t, name, delivered, confirmed)
}

func topicsOf(m *mover, count, length int) []string {
	topics := []string{m.Follows}
	for i := range count - 1 {
		topics = append(topics, fmt.Sprintf("%s.%0*d", m.Follows, max(length-len(m.Follows)-1, 4), i))
	}
	return topics
}

func upTo(t *testing.T, m *mover, length int) []string {
	t.Helper()
	topics := topicsOf(m, native.ListedTopicsMaxBytes/length*2, length)
	fits, size := 0, len("[")
	for fits < len(topics) && size+native.ListedTopicSize(topics[fits]) <= native.ListedTopicsMaxBytes {
		size += native.ListedTopicSize(topics[fits])
		fits++
	}
	if fits == len(topics) || size < native.ListedTopicsMaxBytes-length-3 {
		t.Fatalf("the list takes %d bytes", size)
	}
	return topics[:fits]
}

func inPieces(m *mover, topics []string) store.Interest {
	return store.Interest{SessionID: m.ID, MachineID: livetest.Machine, Dir: "/" + strings.Repeat("d", 70_000), UpdatedAt: 1, Topics: topics}
}
