//go:build natslive

package fanouttest

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// troubledStream is a stream some of whose servers have trouble: the first consumer stands on one that has only the
// entries under shows, and silent questions for the stream's state get no answer.
type troubledStream struct {
	jetstream.Stream
	shows  string
	silent int
}

func (s *troubledStream) OrderedConsumer(ctx context.Context, cfg jetstream.OrderedConsumerConfig) (jetstream.Consumer, error) {
	if s.shows != "" {
		cfg.FilterSubjects, s.shows = []string{s.shows}, ""
	}
	return s.Stream.OrderedConsumer(ctx, cfg)
}

func (s *troubledStream) Info(ctx context.Context, opts ...jetstream.StreamInfoOpt) (*jetstream.StreamInfo, error) {
	if s.silent > 0 {
		s.silent--
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.Stream.Info(ctx, opts...)
}

func openTroubled(t *testing.T) (*Beside, *troubledStream, nats.JetStreamContext) {
	t.Helper()
	_, url := testnats.Start(t)
	ctx, conn := testnats.Context(t), testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for name, subject := range map[string]string{bus.Stream: "notifications.agent.>", native.MailboxStream: native.SessionMailboxPrefix + ">"} {
		if _, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{subject}}, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := OpenBeside(ctx, conn, conn)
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
