//go:build natslive

package fanouttest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type troubledStream struct {
	jetstream.Stream
	shows                string
	stays, holdsBack     bool
	silent, refused, led int
}

type holdsBack struct{ jetstream.Consumer }

func (c holdsBack) CachedInfo() *jetstream.ConsumerInfo {
	info := *c.Consumer.CachedInfo()
	info.NumPending = 1
	return &info
}

func (s *troubledStream) OrderedConsumer(ctx context.Context, cfg jetstream.OrderedConsumerConfig) (jetstream.Consumer, error) {
	if s.refuses() {
		return nil, jetstream.ErrNoStreamResponse
	}
	if s.shows != "" {
		cfg.FilterSubjects = []string{s.shows}
		if !s.stays {
			s.shows = ""
		}
	}
	consumer, err := s.Stream.OrderedConsumer(ctx, cfg)
	if s.holdsBack && err == nil {
		s.holdsBack, consumer = false, holdsBack{consumer}
	}
	return consumer, err
}

func (s *troubledStream) refuses() bool {
	s.refused--
	return s.refused >= 0
}

func (s *troubledStream) Info(ctx context.Context, opts ...jetstream.StreamInfoOpt) (*jetstream.StreamInfo, error) {
	if s.refuses() {
		return nil, jetstream.ErrNoStreamResponse
	}
	if s.silent > 0 {
		s.silent--
		<-ctx.Done()
		return nil, ctx.Err()
	}
	info, err := s.Stream.Info(ctx, opts...)
	if s.led--; s.led >= 0 && err == nil {
		other := *info
		other.State = jetstream.StreamState{}
		other.Cluster = &jetstream.ClusterInfo{Leader: "leads", Replicas: []*jetstream.PeerInfo{{Name: "leads"}}}
		info = &other
	}
	return info, err
}

func makeBoth(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for name, subjects := range map[string][]string{bus.Stream: {"notifications.agent.>", native.SessionListPrefix + ">"}, native.MailboxStream: {native.SessionMailboxPrefix + ">"}} {
		if _, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: subjects}, nats.Context(testnats.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
	return js
}

func openTroubled(t *testing.T) (*Beside, *troubledStream, nats.JetStreamContext) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js := makeBoth(t, conn)
	b, err := OpenBeside(testnats.Context(t), conn, conn)
	if err != nil {
		t.Fatal(err)
	}
	trouble := &troubledStream{Stream: b.log.Stream}
	b.log.Stream = trouble
	return b, trouble, js
}

func TestAReadGoesOnWhereAServerLacksTheNewestEntries(t *testing.T) {
	t.Parallel()
	b, trouble, js := openTroubled(t)
	ctx := testnats.Context(t)
	for _, to := range []string{"early", "early", "late", "late", "after"} {
		if _, err := js.Publish("notifications.agent."+to, []byte("x"), nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	for what, shows := range map[string]string{"the first two of four": "notifications.agent.early", "none": "notifications.agent.nobody"} {
		trouble.shows = shows
		if times, err := b.LogTimes(ctx, 1, 4); err != nil || len(times) != 4 {
			t.Errorf("a server that has %s gives the times of %d entries, %v; want all four, which the log's leader has", what, len(times), err)
		}
	}
	if err := js.DeleteMsg(bus.Stream, 4, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	trouble.shows = "notifications.agent.early"
	if times, err := b.LogTimes(ctx, 1, 4); err != nil || len(times) != 3 {
		t.Errorf("with the fourth entry gone: the times of %d entries, %v; want three, and no wait for the one that is gone", len(times), err)
	}
}

func TestAReadEndsWhereNoServerGivesWhatTheLeaderHolds(t *testing.T) {
	t.Parallel()
	b, trouble, js := openTroubled(t)
	ctx, stop := context.WithTimeout(testnats.Context(t), 10*time.Second)
	defer stop()
	for _, to := range []string{"early", "late"} {
		if _, err := js.Publish("notifications.agent."+to, nil, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	trouble.shows, trouble.stays, b.log.patience = "notifications.agent.early", true, time.Second
	if times, err := b.LogTimes(ctx, 1, 2); err == nil || ctx.Err() != nil || len(times) != 1 {
		t.Errorf("where each server lacks the second entry, which the leader holds, the read gives the times of %d entries and ends with %v, its context with %v; want it to end by itself after the first", len(times), err, ctx.Err())
	}
}

func TestAReadLeavesAServerThatHoldsItsEntriesBack(t *testing.T) {
	t.Parallel()
	b, trouble, js := openTroubled(t)
	ctx, stop := context.WithTimeout(testnats.Context(t), 5*silentWithin)
	defer stop()
	for range 2 {
		if _, err := js.Publish("notifications.agent.a", nil, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	trouble.shows, trouble.holdsBack = "notifications.agent.nobody", true
	if times, err := b.LogTimes(ctx, 1, 2); err != nil || len(times) != 2 {
		t.Errorf("where the first server sends heartbeats and no entry, the read gives the times of %d entries, %v; want both, from another server", len(times), err)
	}
}

func TestTheCopiesThatAFailedReadingReadAreKept(t *testing.T) {
	t.Parallel()
	b, _, js := openTroubled(t)
	ctx := testnats.Context(t)
	header, err := native.CopyHeader{MailboxID: "mailboxes", LogSeq: 1, LogID: "log", ListSeq: 1, MessageID: FixtureContext("message"), Kind: native.SessionMailCopyKindMessage, LogTime: 1}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	gapHeader, err := native.CopyHeader{MailboxID: "mailboxes", LogID: "log", MessageID: FixtureContext("gap"), Kind: native.SessionLiveGap, Change: 1}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	gap, err := native.FanoutGap{Reason: native.FanoutGapSubagentMailBeforeList, Since: 1}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []nats.Msg{{Header: gapHeader, Data: gap}, {Header: header}, {}} {
		entry.Subject = native.SessionMailboxPrefix + "a." + FixtureContext("a")
		if _, err := js.PublishMsg(&entry, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	w := readWindow(t, replayOf(t, []string{"a"}, listAt(0, "a", ListKind), messageAt(1, time.Minute, "notifications.agent.a", 0)), Arrangement{Name: "test", Span: time.Hour, Sets: 1})
	over, end := context.WithCancel(ctx)
	end()
	if copies, err := b.AwaitCopies(ctx, over, w, &Loaded{Shared: true, Seqs: []uint64{1}}, 0, nil); err == nil || len(copies) != 2 || copies[0].Reason != native.FanoutGapSubagentMailBeforeList || copies[1].LogSeq != 1 {
		t.Errorf("a reading that fails at the third entry gives %+v, %v; want the gap with its reason, the copy, and why it failed", copies, err)
	}
}

func writesItsList(t *testing.T, js nats.JetStreamContext, topic string) (body []byte) {
	t.Helper()
	body, err := json.Marshal(FixtureListEntry{Session: "a", Kind: ListKind, Topics: []string{topic}, Context: FixtureContext("a"), Change: 1})
	if err != nil {
		t.Fatal(err)
	}
	list := &nats.Msg{Subject: native.SessionListPrefix + "a", Data: body, Header: nats.Header{FixtureListWriteHeader: {strings.Repeat("1", 32)}}}
	if _, err := js.PublishMsg(list, nats.Context(testnats.Context(t))); err != nil {
		t.Fatal(err)
	}
	return body
}

type decodesOnce struct {
	FixtureLists
	then func()
}

func (d decodesOnce) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	defer d.then()
	return d.FixtureLists.DecodeList(subject, header, body)
}

func TestTheListsThatWereReadStayWhereALaterReadFails(t *testing.T) {
	t.Parallel()
	b, _, js := openTroubled(t)
	ctx := testnats.Context(t)
	w := readWindow(t, replayOf(t, []string{"a"}, listAt(0, "a", ListKind, issueTopic+"DEMO.>"), listAt(time.Minute, "a", ListKind, issueTopic+"OTHER.>"),
		listAt(2*time.Minute, "a", ListKind, issueTopic+"THIRD.>"), messageAt(1, 3*time.Minute, issueTopic+"THIRD.THIRD-1.comment.created", 0)), Arrangement{Name: "test", From: time.Second, Span: time.Hour, Sets: 1})
	body := writesItsList(t, js, issueTopic+"OTHER.>")
	lists := decodesOnce{then: sync.OnceFunc(func() {
		if err := js.DeleteStream(bus.Stream, nats.Context(ctx)); err != nil {
			t.Error(err)
		}
	})}
	l := &Loaded{Began: time.Now().Add(-time.Minute)}
	if stored, err := b.ListsStood(ctx, lists, w, l, 0); err == nil || !slices.Equal(l.ListSeqs, []uint64{1, 0}) || len(stored) != 1 || !slices.Equal(stored[0].Body, body) {
		t.Errorf("with the log gone after the first of two changes was read the lists stand at %v, as %+v, %v; want the first at 1 with its entry, and why the second was not read", l.ListSeqs, stored, err)
	}
}

func TestAReadAfterTheLoadAsksAgainWhereAQuestionGetsNoAnswer(t *testing.T) {
	t.Parallel()
	b, trouble, js := openTroubled(t)
	ctx := testnats.Context(t)
	w := readWindow(t, replayOf(t, []string{"a"}, listAt(0, "a", ListKind, issueTopic+"DEMO.>"), listAt(time.Minute, "a", ListKind, issueTopic+"OTHER.>"),
		listAt(time.Minute+time.Second, "a", ListKind, issueTopic+"OTHER.>"), messageAt(1, 2*time.Minute, issueTopic+"OTHER.OTHER-1.comment.created", 0)), Arrangement{Name: "test", From: time.Second, Span: time.Hour, Sets: 1})
	body := writesItsList(t, js, issueTopic+"OTHER.>")
	b.log.within = 100 * time.Millisecond
	trouble.silent, trouble.refused, trouble.led = 1, 1, 1
	l, asked := &Loaded{Began: time.Now().Add(-time.Minute)}, time.Now()
	if stored, err := b.ListsStood(ctx, FixtureLists{}, w, l, 0); err != nil || !slices.Contains(l.ListSeqs, 1) || len(stored) != 1 || !slices.Equal(stored[0].Body, body) {
		t.Errorf("after three questions without the answer of its leader the lists stand at %v, as %+v, %v; want the one of the change at 1", l.ListSeqs, stored, err)
	}
	if took := time.Since(asked); took >= listsWithin {
		t.Errorf("the lists took %v: the day's last one, which changes nothing, was waited for", took)
	}
	trouble.refused = 1
	if times, err := b.LogTimes(ctx, 1, 1); err != nil || len(times) != 1 {
		t.Errorf("after a question without an answer the log gives %d times, %v; want the one of its entry", len(times), err)
	}
}

func TestOnlyTheLeaderTellsTheLastCopyAndItsClock(t *testing.T) {
	t.Parallel()
	b, trouble, js := openTroubled(t)
	ctx := testnats.Context(t)
	if _, err := js.Publish(native.SessionMailboxPrefix+"a.b", nil, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	b.mailboxes.Stream = &troubledStream{Stream: b.mailboxes.Stream, led: 1}
	if last, err := b.LastCopy(ctx); err != nil || last != 1 {
		t.Errorf("after the answer of a server that does not lead the newest entry is %d, %v; want 1", last, err)
	}
	trouble.led = 1
	if reading, err := b.readClocks(ctx); !errors.Is(err, bus.ErrNotFromLeader) {
		t.Errorf("the clock of a server that does not lead gives the reading %+v, %v; want none", reading, err)
	}
}

func TestAReadWhoseStreamIsGoneEnds(t *testing.T) {
	t.Parallel()
	b, _, js := openTroubled(t)
	ctx := testnats.Context(t)
	const all = 1500
	for range all {
		if _, err := js.PublishAsync("notifications.agent.a", nil); err != nil {
			t.Fatal(err)
		}
	}
	<-js.PublishAsyncComplete()
	ended := make(chan error, 1)
	go func() {
		gone := false
		ended <- b.log.eachHeader(ctx, 1, all, func(jetstream.Msg, *jetstream.MsgMetadata) error {
			if gone {
				return nil
			}
			gone = true
			return js.DeleteStream(bus.Stream, nats.Context(ctx))
		})
	}()
	select {
	case err := <-ended:
		if err == nil {
			t.Errorf("a stream that went away while it was read gave all %d entries", all)
		}
	case <-time.After(10 * time.Second):
		t.Error("the read of a stream that is gone goes on")
	}
}

func TestALoadEndsSoonAfterAMessageWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx, conn := testnats.Context(t), testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.agent.>"}, NoAck: true}, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	w := readWindow(t, replayOf(t, []string{"a"}, messageAt(1, 0, "notifications.agent.a", 0), messageAt(2, time.Second, "notifications.agent.a", 0), messageAt(3, time.Minute, "notifications.agent.a", 0)),
		Arrangement{Name: "test", Span: time.Hour, Sets: 1, Paced: true, NoConditions: true})
	loaded, err := Load(ctx, conn, w, LoadConfig{Shared: true, AnswerWithin: 200 * time.Millisecond})
	if !errors.Is(err, ErrAnswer) || loaded == nil || len(loaded.Seqs) != 0 || loaded.Refused != 0 || loaded.Seconds > 30 {
		t.Errorf("the log took the messages and answered none: %v with %+v; want the log's failure long before the third message is due", err, loaded)
	}
}

func TestAPlayDoesNotBeginWithALoginThatMayNotAskTheLeaders(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{bus.Stream, native.MailboxStream} {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			url := testnats.StartNkeyDenied(t, public, "$JS.API.STREAM.MSG.GET."+stream)
			makeBoth(t, testnats.Connect(t, url))
			conn, err := testnats.ConnectSeed(t, url, seed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := OpenBeside(testnats.Context(t), conn, conn); err == nil || !strings.Contains(err.Error(), stream+", which needs $JS.API.STREAM.MSG.GET") {
				t.Errorf("a login that may not ask the leader of %s opens the streams with %v, want an error that names the right", stream, err)
			}
		})
	}
}

func TestAnUnansweredQuestionCostsAWatchOneReadingOfTheClocks(t *testing.T) {
	t.Parallel()
	b, trouble, _ := openTroubled(t)
	stop, err := b.WatchClocks(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	trouble.silent = 1
	asked := time.Now()
	readings, err := stop()
	if err != nil || len(readings) != 2 || readings[0].Failed != "" || len(readings[0].Ahead) != 2 || readings[1].Failed == "" || readings[1].Ahead != nil || readings[1].At.Before(asked) {
		t.Errorf("a question without an answer: the readings %+v, %v; want the first, and a second that says when and why it failed", readings, err)
	}
	if took := time.Since(asked); took > 10*time.Second {
		t.Errorf("one question without an answer held the watch for %s", took)
	}

	trouble.silent = 1
	if _, err := b.WatchClocks(testnats.Context(t)); err == nil {
		t.Error("a watch began without one reading of the clocks")
	}
}
