package live_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/live/livetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const pastTheClocks = 6 * time.Second

func TestThePlaceOnThreeServers(t *testing.T) {
	t.Parallel()
	hub := livetest.StartThree(t)
	const (
		confirmed   = "the message that the session confirmed"
		theLast     = "the server's number, which is the log's last"
		rightBefore = "right before the later message on the session's topic"
		theEnd      = "the end of the log"
		rawCI       = "notifications.ci.example"
	)
	type reader struct {
		*livetest.Hub
		held         *nats.Msg
		first, later uint64
	}
	added := func(s *livetest.Hub) string { return s.Follows + "_added" }
	repository := func(s *livetest.Hub) string { return "notifications.github.example." + s.ID + ".>" }
	cases := []struct {
		name       string
		noMail     bool
		late       bool
		stored     func(s *livetest.Hub) []string
		filters    func(s *livetest.Hub) []string
		later      func(s *livetest.Hub) string
		nobodyAsks bool
		misses     bool
		want       string
	}{
		{name: "it confirmed at once, and the server passed over the mail of others", want: theLast},
		{name: "it confirmed late, and the server passed over the mail of others", late: true, want: theLast},
		{name: "it had no mail yet, and the server passed over the mail of others", noMail: true, want: theLast},
		{name: "the server passed over mail on a stored topic that the consumer lacks",
			stored: func(s *livetest.Hub) []string { return []string{added(s)} }, later: added, want: rightBefore},
		{name: "the server passed over such mail, and the leader's first search does not return it", misses: true,
			stored: func(s *livetest.Hub) []string { return []string{added(s)} }, later: added, want: rightBefore},
		{name: "the server passed over mail on a subject of the session's own with a literal > under the star",
			later: func(s *livetest.Hub) string { return native.DispatchAgentPrefix + ">." + s.ID }, want: rightBefore},
		{name: "the consumer has each stored topic", nobodyAsks: true,
			stored: func(s *livetest.Hub) []string { return []string{added(s)} }, filters: func(s *livetest.Hub) []string { return []string{added(s)} }, want: theEnd},
		{name: "the consumer lacks a stored topic without mail", nobodyAsks: true,
			stored: func(s *livetest.Hub) []string { return []string{added(s)} }, want: theEnd},
		{name: "the consumer lacks a stored topic with mail", nobodyAsks: true,
			stored: func(s *livetest.Hub) []string { return []string{added(s)} }, later: added, want: confirmed},
		{name: "the mail of a stored issue topic names the project, and the topic does not", nobodyAsks: true,
			stored: func(*livetest.Hub) []string { return []string{"notifications.dispatch.issue.EXAMPLE-1.>"} },
			later:  func(*livetest.Hub) string { return "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.comment.created" }, want: confirmed},
		{name: "the server passed over mail that does not name the project of a stored issue topic",
			stored: func(*livetest.Hub) []string { return []string{"notifications.dispatch.issue.EXAMPLE.EXAMPLE-2.>"} },
			later:  func(*livetest.Hub) string { return "notifications.dispatch.issue.EXAMPLE-2.comment.created" }, want: rightBefore},
		{name: "a repository has mail of a kind that a session must name", nobodyAsks: true,
			stored:  func(s *livetest.Hub) []string { return []string{repository(s)} },
			filters: func(s *livetest.Hub) []string { return contracts.GithubSessionTopics(repository(s)) },
			later:   func(s *livetest.Hub) string { return "notifications.github.example." + s.ID + ".ci.check" }, want: theEnd},
		{name: "a stored topic brings nothing today", nobodyAsks: true,
			stored: func(*livetest.Hub) []string { return []string{"notifications.>", rawCI} },
			later:  func(*livetest.Hub) string { return rawCI }, want: theEnd},
	}
	readers := make([]*reader, len(cases))
	for i, tc := range cases {
		r := &reader{Hub: hub.Of(fmt.Sprintf("ses_%d", i))}
		readers[i] = r
		stored, filters := []string{r.Follows}, []string(nil)
		if tc.stored != nil {
			stored = append(stored, tc.stored(r.Hub)...)
		}
		if tc.filters != nil {
			filters = tc.filters(r.Hub)
		}
		r.Put(t, bus.InterestBucket, store.Interest{SessionID: r.ID, MachineID: "machine", UpdatedAt: 1, Topics: stored})
		r.Consumer(t, r.FixedName(t), 0, 0, filters...)
		if tc.want != theLast {
			r.Seen(t, time.Hour)
		}
		if tc.noMail {
			continue
		}
		r.first = storedAt(t, hub, r.Follows)
		got, err := pullsOf(t, r.Hub, r.FixedName(t)).Fetch(1, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatal(err)
		}
		if tc.late {
			r.held = got[0]
		} else if err := got[0].AckSync(nats.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(pastTheClocks)
	for i, tc := range cases {
		if tc.later != nil {
			readers[i].later = storedAt(t, hub, tc.later(readers[i].Hub))
		}
	}
	hub.Mail(t, other, other)
	last := storedAt(t, hub, other)
	for i, tc := range cases {
		r := readers[i]
		t.Run(tc.name, func(t *testing.T) {
			if !tc.nobodyAsks {
				awaitPassedOver(t, r.Hub, r.FixedName(t), last)
			}
			if r.held != nil {
				if err := r.held.AckSync(nats.Context(testwait.Context(t))); err != nil {
					t.Fatal(err)
				}
			}
			want := map[string]string{
				confirmed: fmt.Sprintf("%d server", r.first), theLast: fmt.Sprintf("%d server", last),
				rightBefore: fmt.Sprintf("%d server", r.later-1), theEnd: fmt.Sprintf("%d log_end", last),
			}[tc.want]
			url := r.URL
			if tc.misses {
				oneServer, _, _ := strings.Cut(r.URL, ",")
				reads := bustest.StartUnreadableReads(t, oneServer)
				reads.Fail(bustest.NextRead, added(r.Hub), 1)
				url = reads.URL()
			}
			side := open(t, url).OldSide()
			if tc.misses {
				if state, err := side.Look(testwait.Context(t), r.ID); err != nil || state.PlaceErr == nil {
					t.Errorf("the look whose search missed gave %q and %v, want an error of the place", placeText(state), err)
				}
			}
			state, err := side.Look(testwait.Context(t), r.ID)
			if got := placeText(state); err != nil || state.ListErr != nil || got != want {
				t.Errorf("the look gave %q, %v and %v, want %q, %s", got, err, state.ListErr, want, tc.want)
			}
		})
	}
}

func TestAMoveDoesNotGoPastMailInABlockThatTheServerCannotOpen(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	s, server := livetest.StartOnDisk(t)
	blocks := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	rollTo := func(block string) {
		t.Helper()
		for range 8 {
			if _, err := os.Stat(filepath.Join(blocks, block)); err == nil {
				return
			}
			if _, err := s.JS.Publish(other, make([]byte, 10_000)); err != nil {
				t.Fatal(err)
			}
		}
		t.Fatalf("the log has not come to block %s", block)
	}
	const start, added = 40, topic + "_added"
	s.Put(t, bus.InterestBucket, store.Interest{SessionID: moved, MachineID: "machine", UpdatedAt: 1, Topics: []string{topic, added}})
	if _, err := s.JS.AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Durable: livetest.FixedName(t), FilterSubjects: []string{topic}, AckPolicy: nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: start,
	}); err != nil {
		t.Fatal(err)
	}
	rollTo("2.blk")
	time.Sleep(pastTheClocks)
	mailWithABrokenHeader(t, s, added)
	first := storedAt(t, s, other) - 1
	rollTo("3.blk")
	storedAt(t, s, added)
	for storedAt(t, s, other) < start {
	}
	unopenable := filepath.Join(blocks, "2.blk")
	server.Stop(t)
	if err := os.Chmod(unopenable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unopenable, 0o640) })
	server.Start(t)

	side := open(t, s.URL).OldSide()
	if state, err := side.Look(testwait.Context(t), moved); err != nil || state.PlaceErr == nil {
		t.Errorf("the look gave %q and %v, and message %d lies in a block that the server cannot open", placeText(state), err, first)
	}
	if err := os.Chmod(unopenable, 0o640); err != nil {
		t.Fatal(err)
	}
	if state, err := side.Look(testwait.Context(t), moved); err != nil || placeText(state) != fmt.Sprintf("%d server", first-1) {
		t.Errorf("the look gave %q and %v once the server can open the block, want the place before message %d", placeText(state), err, first)
	}
}

func storedAt(t *testing.T, s *livetest.Hub, subject string) uint64 {
	t.Helper()
	stored, err := s.JS.Publish(subject, []byte(livetest.Words))
	if err != nil {
		t.Fatal(err)
	}
	return stored.Sequence
}

func pullsOf(t *testing.T, s *livetest.Hub, consumer string) *nats.Subscription {
	t.Helper()
	pulls, err := s.JS.PullSubscribe("", consumer, nats.Bind(bus.Stream, consumer))
	if err != nil {
		t.Fatal(err)
	}
	return pulls
}

func awaitPassedOver(t *testing.T, s *livetest.Hub, consumer string, last uint64) {
	t.Helper()
	pulls := pullsOf(t, s, consumer)
	testwait.Until(t, fmt.Sprintf("the server to pass over message %d without a delivery", last), func() (string, bool) {
		if got, _ := pulls.Fetch(1, nats.MaxWait(100*time.Millisecond)); len(got) > 0 {
			t.Fatalf("the consumer delivered a message on %s", got[0].Subject)
		}
		info, err := s.JS.ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d", info.Delivered.Stream), info.Delivered.Stream >= last
	})
}

func TestAMoveBringsMailThatTheServerPassedOver(t *testing.T) {
	t.Parallel()
	_, s := standOnThreeServers(t)
	m := s.mover(t, "adds a topic")
	m.isServed(t, listenertest.Done, m.Follows)
	confirmed := m.mail(t, m.Follows, "first")
	m.awaitConfirmed(t, confirmed)
	time.Sleep(pastTheClocks)
	added := "notifications.team.added"
	passed := m.mail(t, added, "passed over")
	last := m.mail(t, added, "passed over too")
	awaitPassedOver(t, m.Hub, m.consumer(t).Name, last)
	if answer := m.registers(t, m.Follows, added); answer.status != http.StatusOK {
		t.Fatalf("the registration with the added topic answered %d %s", answer.status, answer.body)
	}
	if info := m.consumer(t); info.NumPending != 0 || info.AckFloor.Stream < confirmed || info.Delivered.Stream < last {
		t.Fatalf("with the added topic the consumer has %d messages to come, confirmed %d and delivered %d", info.NumPending, info.AckFloor.Stream, info.Delivered.Stream)
	}
	stood := m.consumer(t)
	run := m.start(t)
	m.awaitPermission(t)
	m.hasTheListenerAsk(t)
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	m.requireStart(t, started{source: native.StartSourceServer, from: passed - 1, below: passed, topics: []string{m.Follows, added}})
	m.requireHandedOver(t, stood)
	m.requireBrings(t, added, passed, last)
}

func (m *mover) requireBrings(t *testing.T, topic string, want ...uint64) {
	t.Helper()
	record, _ := m.record(t)
	mail, err := m.JS.SubscribeSync(topic, nats.BindStream(bus.Stream), nats.OrderedConsumer(), nats.StartSequence(record.Change.Start.Seq+1))
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range want {
		message, err := mail.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if meta, err := message.Metadata(); err != nil || meta.Sequence.Stream != seq {
			t.Errorf("the new side gets message %+v on %s and %v, want message %d", meta, topic, err, seq)
		}
	}
}

func TestAMoveBringsMailOnATopicThatTheConsumerWasMadeWithout(t *testing.T) {
	t.Parallel()
	var proxy *testnats.Proxy
	s := newStand(t, consumernames.ModeFixed, func(url string) string {
		proxy = testnats.StartProxy(t, url)
		return proxy.URL()
	})
	m := s.mover(t, "adds a topic beside the create")
	create := proxy.Withhold("", `"durable_name":"`+m.FixedName(t)+`"`)
	m.isServed(t, listenertest.Done, m.Follows)
	testwait.Receive(t, "the create of the consumer", create.Held())
	added := "notifications.team.added"
	if answer := m.registers(t, m.Follows, added); answer.status != http.StatusOK {
		t.Fatalf("the registration beside the create answered %d %s", answer.status, answer.body)
	}
	_, before := m.lastNumber(t)
	waits := m.mail(t, added, "on the added topic")
	var stood *nats.ConsumerInfo
	m.atFirst = func() {
		create.Release()
		stood = testwait.Until(t, "the consumer to be made", func() (*nats.ConsumerInfo, bool) {
			info := m.consumer(t)
			return info, info != nil
		})
	}
	run := m.start(t)
	m.awaitPermission(t)
	m.hasTheListenerAsk(t)
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	if slices.Contains(stood.Config.FilterSubjects, added) {
		t.Fatalf("the consumer was made with the added topic: %v", stood.Config.FilterSubjects)
	}
	m.requireStart(t, started{source: native.StartSourceServer, from: before, below: waits, topics: []string{m.Follows, added}})
	m.requireHandedOver(t, stood)
	m.requireBrings(t, added, waits)
}
