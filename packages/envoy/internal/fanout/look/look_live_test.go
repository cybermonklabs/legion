//go:build natslive

package look

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	liveStreamID = "store"
	liveLoss     = "loss"
	liveID       = liveStreamID + "." + liveLoss
)

type rig struct {
	cluster *testnats.Cluster
	js      jetstream.JetStream
}

func newRig(t *testing.T) rig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return rig{cluster: cluster, js: js}
}

type liveStore struct {
	*logread.Reader
	rig     rig
	name    string
	subject string
	stream  jetstream.Stream
}

func (r rig) store(t *testing.T, name, subject string, maxAge time.Duration, messages int) liveStore {
	t.Helper()
	stream, err := r.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name: name, Subjects: []string{subject + ".>"}, Replicas: 3, Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, Discard: jetstream.DiscardNew, MaxMsgsPerSubject: -1, MaxAge: maxAge,
		Metadata: map[string]string{bus.StreamIDMetadataKey: liveStreamID},
	})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := logread.Open(testwait.Context(t), r.js, name, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	})
	s := liveStore{Reader: reader, rig: r, name: name, subject: subject, stream: stream}
	for range messages {
		s.publish(t, "one")
	}
	return s
}

func (s liveStore) leader() *StreamLeader { return NewStreamLeader(s.rig.js, s.name) }

func (s liveStore) publish(t *testing.T, tail string) route.Message {
	t.Helper()
	ack, err := s.rig.js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: s.subject + "." + tail, Header: nats.Header{native.HeaderMessageID: {rand.Text()}}, Data: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}
	return s.message(t, ack.Sequence)
}

func (s liveStore) message(t *testing.T, seq uint64) route.Message {
	t.Helper()
	m, err := s.Get(testwait.Context(t), seq)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (s liveStore) known(t *testing.T, seq uint64) Known {
	t.Helper()
	return Known{LogID: liveID, Seq: seq, StoredAt: s.message(t, seq).StoredAt}
}

func (s liveStore) copy(t *testing.T, seq uint64) Copy {
	t.Helper()
	m := s.message(t, seq)
	return Copy{MailboxID: liveID, Session: "ses_a", Seq: seq, MessageID: m.Header[native.HeaderMessageID][0], StoredAt: m.StoredAt}
}

type steppedClock struct {
	clock.Clock
	at      time.Time
	slept   []time.Duration
	onSleep func(sleeps int)
}

func newSteppedClock() *steppedClock { return &steppedClock{Clock: clock.Real(), at: time.Unix(0, 0)} }

func (c *steppedClock) Now() time.Time { return c.at }

func (c *steppedClock) Sleep(ctx context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	c.at = c.at.Add(d)
	if c.onSleep != nil {
		c.onSleep(len(c.slept))
	}
	return ctx.Err()
}

type behindStore struct {
	Store
	info   logread.Info
	absent error
	behind bool
}

func (s *behindStore) Info(ctx context.Context) (logread.Info, error) {
	if s.behind {
		return s.info, nil
	}
	return s.Store.Info(ctx)
}

func (s *behindStore) Get(ctx context.Context, seq uint64) (route.Message, error) {
	if s.behind {
		return route.Message{}, s.absent
	}
	return s.Store.Get(ctx, seq)
}

func (s liveStore) behindBefore(t *testing.T, seq uint64) *behindStore {
	t.Helper()
	info, err := s.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	_, absent := s.Get(testwait.Context(t), seq)
	if !errors.Is(absent, nats.ErrMsgNotFound) || info.Last >= seq {
		t.Fatalf("the leader has %d already: %+v, %v", seq, info, absent)
	}
	return &behindStore{Store: s, info: info, absent: absent, behind: true}
}

type arriving struct {
	Entries
	arrive func()
}

func (a arriving) AnyEntry(ctx context.Context) (bool, error) {
	found, err := a.Entries.AnyEntry(ctx)
	a.arrive()
	return found, err
}

func TestLiveLog(t *testing.T) {
	r := newRig(t)
	whole := r.store(t, "WHOLE", "notifications.whole", 0, 5)
	short := r.store(t, "SHORT", "notifications.short", 0, 3)
	pause := []time.Duration{3 * time.Second}

	t.Run("transient-answer-of-a-lagging-leader", func(t *testing.T) {
		behind := whole.behindBefore(t, 6)
		whole.publish(t, "one")
		at := newSteppedClock()
		at.onSleep = func(int) { behind.behind = false }
		got, err := NewLog(behind, whole.leader(), Config{Clock: at, Loss: liveLoss}).Number(testwait.Context(t), whole.known(t, 6))
		if err != nil || got != NoLoss {
			t.Fatalf("one answer of a leader that was behind counted: %q, want %q (%v)", got, NoLoss, err)
		}
	})

	t.Run("lost-tail", func(t *testing.T) {
		at := newSteppedClock()
		log := NewLog(short, short.leader(), Config{Clock: at, Loss: liveLoss})
		tail := whole.known(t, 5)
		got, err := log.Number(testwait.Context(t), tail)
		if err != nil || got != Sign || !slices.Equal(at.slept, pause) {
			t.Fatalf("a lost tail shows %q after pauses %v, want %q after %v (%v)", got, at.slept, Sign, pause, err)
		}
		look, err := log.Place(testwait.Context(t), Place{Known: tail})
		if err != nil || look.Verdict != Sign {
			t.Fatalf("a place above a lost tail shows %q, want %q (%v)", look.Verdict, Sign, err)
		}
		tail.LogID = liveStreamID + ".earlier-loss"
		if got, err := log.Number(testwait.Context(t), tail); err != nil || got != Uncounted {
			t.Fatalf("a number of an earlier loss value shows %q, want %q (%v)", got, Uncounted, err)
		}
	})

	t.Run("another-message-at-the-number", func(t *testing.T) {
		log := NewLog(short, short.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss})
		if got, err := log.Number(testwait.Context(t), whole.known(t, 2)); err != nil || got != Sign {
			t.Fatalf("another message at the number shows %q, want %q (%v)", got, Sign, err)
		}
		if got, err := log.Number(testwait.Context(t), short.known(t, 2)); err != nil || got != NoLoss {
			t.Fatalf("the message itself shows %q, want %q (%v)", got, NoLoss, err)
		}
	})

	t.Run("lead-lost-and-taken-back-between-the-readings", func(t *testing.T) {
		led, err := short.leader().Leader(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		at := newSteppedClock()
		at.onSleep = func(sleeps int) {
			if sleeps == 1 {
				member := r.cluster.Member(led.Server)
				r.cluster.MoveStreamLeader(t, "SHORT", (member+1)%3)
				r.cluster.MoveStreamLeader(t, "SHORT", member)
			}
		}
		got, err := NewLog(short, short.leader(), Config{Clock: at, Loss: liveLoss}).Number(testwait.Context(t), whole.known(t, 5))
		if err != nil || got != Sign || len(at.slept) != 2 {
			t.Fatalf("a sign across a change of leader shows %q after %d pauses, want %q after a fresh pair's (%v)", got, len(at.slept), Sign, err)
		}
	})

	t.Run("ended-by-age", func(t *testing.T) {
		const kept = 2 * time.Second
		aged := r.store(t, "AGED", "notifications.aged", kept, 3)
		first := aged.known(t, 1)
		testwait.Eventually(t, "the log to end its three messages by age", func() bool {
			info, err := aged.Info(testwait.Context(t))
			return err == nil && info.First == 4
		})
		at := newSteppedClock()
		log := NewLog(aged, aged.leader(), Config{Judge: Judge{Ended: kept / 2, Kept: kept}, Clock: at, Loss: liveLoss})
		look, err := log.Place(testwait.Context(t), Place{Known: first})
		if err != nil || look.Verdict != EndedByAge || look.Unread != (Range{2, 3}) || !slices.Equal(at.slept, pause) {
			t.Fatalf("a place whose next messages ended shows %q with %v unread after %v, want %q with %v after %v (%v)", look.Verdict, look.Unread, at.slept, EndedByAge, Range{2, 3}, pause, err)
		}
		if got, err := log.Number(testwait.Context(t), first); err != nil || got != EndedByAge {
			t.Fatalf("an ended message shows %q, want %q (%v)", got, EndedByAge, err)
		}
		young := NewLog(aged, aged.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss})
		if look, err := young.Place(testwait.Context(t), Place{Known: first}); err != nil || look.Verdict != Sign {
			t.Fatalf("a place whose young message is gone shows %q, want %q (%v)", look.Verdict, Sign, err)
		}

		on := Place{Known: Known{LogID: liveID, Seq: 3, StoredAt: first.StoredAt}}
		if look, err := log.Mark(testwait.Context(t), first, on); err != nil || look.Verdict != EndedByAge || look.Unread != (Range{1, 3}) {
			t.Fatalf("a mark below the first number shows %q with %v unread, want %q with %v (%v)", look.Verdict, look.Unread, EndedByAge, Range{1, 3}, err)
		}
		on.Seq = 9
		if look, err := log.Mark(testwait.Context(t), first, on); err != nil || look.Verdict != Sign || look.Unread != (Range{}) {
			t.Fatalf("a mark while the slice's place shows a sign shows %q with %v unread, want %q with none (%v)", look.Verdict, look.Unread, Sign, err)
		}
	})

	t.Run("slice-without-a-place", func(t *testing.T) {
		lists := r.store(t, "LISTS", "notifications.envoy", 0, 5)
		log := NewLog(lists, lists.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss, Backlog: 2})
		if err := lists.stream.DeleteMsg(testwait.Context(t), 3); err != nil {
			t.Fatal(err)
		}
		start, err := log.Start(testwait.Context(t), arriving{Entries: lists.leader(), arrive: func() { lists.publish(t, "one") }})
		if want := lists.known(t, 2); err != nil || start.Lost || start.Place.Known != want || start.LogLast != 5 {
			t.Fatalf("a first start begins at %+v, want at %+v, by the last number from before the search (%v)", start, want, err)
		}
		short := NewLog(lists, lists.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss})
		if start, err := short.Start(testwait.Context(t), lists.leader()); err != nil || start.Lost || start.Place.Seq != 0 || start.LogLast != 6 {
			t.Fatalf("a first start on a log of six messages begins at %+v, want below the first number (%v)", start, err)
		}
		lists.publish(t, "list.ses_a")
		start, err = log.Start(testwait.Context(t), lists.leader())
		if err != nil || !start.Lost || start.Place.Seq != 0 {
			t.Fatalf("a slice that lost its place begins at %+v, want below the first number with an alarm (%v)", start, err)
		}
	})

	t.Run("no-verdict-without-an-answer", func(t *testing.T) {
		ctx, cancel := context.WithCancel(testwait.Context(t))
		cancel()
		log := NewLog(whole, whole.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss})
		if look, err := log.Place(ctx, Place{Known: Known{LogID: liveID, Seq: 5}}); err == nil || look != (Look{}) {
			t.Fatalf("a look without an answer shows %+v (%v), want an error and no verdict", look, err)
		}
	})
}

func TestLiveMailboxes(t *testing.T) {
	const mailbox = native.SessionMailboxPrefix + "ses_a"
	r := newRig(t)
	whole := r.store(t, "WHOLE", mailbox, 0, 4)
	short := r.store(t, "SHORT", native.SessionMailboxPrefix+"ses_b", 0, 3)

	t.Run("copy-stands", func(t *testing.T) {
		got, err := NewMailboxes(whole, whole.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss}).Copy(testwait.Context(t), whole.copy(t, 2))
		if err != nil || got != NoLoss {
			t.Fatalf("a copy that stands shows %q, want %q (%v)", got, NoLoss, err)
		}
	})

	t.Run("another-sessions-copy", func(t *testing.T) {
		got, err := NewMailboxes(short, short.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss}).Copy(testwait.Context(t), whole.copy(t, 2))
		if err != nil || got != Sign {
			t.Fatalf("another session's copy at the number shows %q, want %q (%v)", got, Sign, err)
		}
	})

	t.Run("damaged-after-twenty-tries", func(t *testing.T) {
		own := whole.copy(t, 3)
		if err := whole.stream.DeleteMsg(testwait.Context(t), 3); err != nil {
			t.Fatal(err)
		}
		at := newSteppedClock()
		got, err := NewMailboxes(whole, whole.leader(), Config{Clock: at, Loss: liveLoss}).Copy(testwait.Context(t), own)
		if want := slices.Repeat([]time.Duration{time.Second}, 19); err != nil || got != Damaged || !slices.Equal(at.slept, want) {
			t.Fatalf("a copy that is gone shows %q after waits %v, want %q after %v (%v)", got, at.slept, Damaged, want, err)
		}
	})

	t.Run("copy-above-the-last-number", func(t *testing.T) {
		at := newSteppedClock()
		got, err := NewMailboxes(short, short.leader(), Config{Clock: at, Loss: liveLoss}).Copy(testwait.Context(t), whole.copy(t, 4))
		if err != nil || got != Above || len(at.slept) != 0 {
			t.Fatalf("a copy above the last number shows %q after %d waits, want %q at once (%v)", got, len(at.slept), Above, err)
		}
	})

	t.Run("search-names-a-lower-number", func(t *testing.T) {
		own := whole.copy(t, 2)
		at := newSteppedClock()
		asked, alarmed := 0, 0
		search := func(context.Context) (uint64, error) {
			asked++
			if asked < 6 {
				return 1, nil
			}
			return own.Seq, nil
		}
		wrong := func() {
			alarmed++
			if asked != 3 {
				t.Errorf("the alarm came after %d answers, want 3", asked)
			}
		}
		named, got, err := NewMailboxes(whole, whole.leader(), Config{Clock: at, Loss: liveLoss}).Search(testwait.Context(t), own, search, wrong)
		waits := []time.Duration{time.Second, time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
		if err != nil || named != own.Seq || got != NoLoss || alarmed != 1 || !slices.Equal(at.slept, waits) {
			t.Fatalf("a wrong search ends with %d, %q, %d alarms after %v, want %d, %q, 1 after %v (%v)", named, got, alarmed, at.slept, own.Seq, NoLoss, waits, err)
		}
	})

	t.Run("search-is-right-of-a-damaged-copy", func(t *testing.T) {
		own := Copy{MailboxID: liveID, Session: "ses_a", Seq: 3, MessageID: "gone", StoredAt: time.Now().UnixNano()}
		named, got, err := NewMailboxes(whole, whole.leader(), Config{Clock: newSteppedClock(), Loss: liveLoss}).Search(testwait.Context(t), own,
			func(context.Context) (uint64, error) { return 2, nil }, func() { t.Error("a damaged copy raised the alarm of a wrong search") })
		if err != nil || named != 2 || got != Damaged {
			t.Fatalf("a search below a damaged copy ends with %d, %q, want 2, %q (%v)", named, got, Damaged, err)
		}
	})
}

func TestLiveFirstRow(t *testing.T) {
	const session = "ses_a"
	r := newRig(t)
	mailbox := r.store(t, "MAILBOX", native.SessionMailboxPrefix+session, 0, 0)
	write := func(t *testing.T, newest uint64, logSeqs ...uint64) copywrite.Result {
		t.Helper()
		var last copywrite.Result
		w := copywrite.New(r.js, copywrite.Config{MailboxID: liveID, Stream: mailbox.name})
		w.Known(session, newest, 0)
		for _, seq := range logSeqs {
			w.Send(route.Copy{Session: session, Context: strings.Repeat("a", 64), Kind: route.KindMessage, ListSeq: 5, Change: 1, MessageID: fmt.Sprintf("%064x", seq), Body: []byte("{}")},
				route.Message{LogID: liveID, Seq: seq, StoredAt: 1}, func(r copywrite.Result) { last = r })
		}
		if err := w.Close(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		return last
	}

	t.Run("after-a-bucket-loss", func(t *testing.T) {
		if got := write(t, 0, 6, 7, 8); got.Answer != (copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}) {
			t.Fatalf("the third copy before the loss: %+v", got)
		}
		if err := mailbox.stream.DeleteMsg(testwait.Context(t), 1); err != nil {
			t.Fatal(err)
		}
		newest, err := mailbox.stream.GetLastMsgForSubject(testwait.Context(t), native.SessionMailboxPrefix+session+".*")
		if err != nil {
			t.Fatal(err)
		}
		row := FirstRowAt(&native.FanoutBegan{LogID: liveID, LogSeq: 4}, liveID, Entry{Kind: route.EntryList, Seq: 5}, newest.Sequence)
		next := write(t, row.Copy, 9)
		if row.Lost || next.Before != 3 || next.Answer.Outcome != copywrite.Stored {
			t.Fatalf("after a bucket loss the next copy names %d as the one before it, want 3, the second unread copy; its row: %+v, its answer: %+v (%v)", next.Before, row, next.Answer, next.Err)
		}
	})
}
