package envoyload

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheStreamBytesReadGrowWithTheConsumersThatRead(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.example.repo.push"
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatal(err)
	}
	reader := func(url, name string, policy jetstream.DeliverPolicy, filters ...string) (jetstream.Consumer, *nats.Conn) {
		t.Helper()
		own := testnats.Connect(t, url)
		readerJS, err := jetstream.New(own)
		if err != nil {
			t.Fatal(err)
		}
		consumer, err := readerJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: name, DeliverPolicy: policy,
			AckPolicy: jetstream.AckExplicitPolicy, FilterSubjects: filters})
		if err != nil {
			t.Fatal(err)
		}
		return consumer, own
	}
	take := func(consumer jetstream.Consumer, count int, answer func(jetstream.Msg) error) {
		t.Helper()
		for range count {
			message, err := consumer.Next(jetstream.FetchMaxWait(10 * time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if err := answer(message); err != nil {
				t.Fatal(err)
			}
		}
	}
	ack := func(m jetstream.Msg) error { return m.DoubleAck(context.WithoutCancel(ctx)) }
	tracker := NewOfferedTracker()
	if err := tracker.ObserveStream(ctx, js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	reads := &streamReadTracker{}
	observe := func() {
		t.Helper()
		infos := stream.ListConsumers(ctx)
		for info := range infos.Info() {
			reads.observe(time.Now(), info)
		}
		if err := infos.Err(); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(count int) (messages []StoredMessage) {
		t.Helper()
		from := tracker.LastObservedSeq()
		for i := range count {
			message := nats.NewMsg(subject)
			message.Data = make([]byte, 100*(i+1))
			message.Header.Set("Kind", "push")
			if _, err := js.PublishMsg(ctx, message); err != nil {
				t.Fatal(err)
			}
		}
		if err := tracker.DrainTo(ctx, from+uint64(count)); err != nil {
			t.Fatal(err)
		}
		return tracker.StoredAfter(from)
	}

	single, singleConn := reader(conn.ConnectedUrl(), "listener-machine-0", jetstream.DeliverAllPolicy, "notifications.github.>")
	first := publish(5)
	before := singleConn.Stats()
	take(single, 5, ack)
	observe()
	var sizes uint64
	for _, m := range first {
		sizes += uint64(m.Bytes)
	}
	one := reads.summarize(first, tracker.Stored())
	if got := one[StreamReadListener]; got != (StreamReads{Consumers: 1, Deliveries: 5, Bytes: sizes}) {
		t.Fatalf("one consumer read %+v, want the 5 messages' %d bytes once", got, sizes)
	}
	if after := singleConn.Stats(); after.InBytes-before.InBytes < sizes {
		t.Errorf("the reader's connection took %d bytes, fewer than the %d the count says it read", after.InBytes-before.InBytes, sizes)
	}

	for i := range 9 {
		more, _ := reader(conn.ConnectedUrl(), fmt.Sprintf("listener-machine-%d", i+1), jetstream.DeliverAllPolicy, subject)
		take(more, 5, ack)
	}
	observe()
	if got := reads.summarize(first, tracker.Stored())[StreamReadListener]; got != (StreamReads{Consumers: 10, Deliveries: 50, Bytes: 10 * sizes}) {
		t.Errorf("ten consumers read %+v, want ten times the %d bytes one read", got, sizes)
	}

	session, _ := reader(conn.ConnectedUrl(), "s-ses_late", jetstream.DeliverNewPolicy, subject)
	reader(conn.ConnectedUrl(), standInPrefix+"g1-1", jetstream.DeliverAllPolicy, "notifications.slack.>")
	second := publish(2)
	take(session, 1, func(m jetstream.Msg) error { return m.Nak() })
	take(session, 2, ack)
	observe()
	got := reads.summarize(second, tracker.Stored())
	sizes = uint64(second[0].Bytes + second[1].Bytes)
	if want := (StreamReads{Consumers: 1, Deliveries: 3, Redelivered: 1, Bytes: sizes + (sizes+1)/2}); got[StreamReadSession] != want {
		t.Errorf("a session that refused one message once read %+v, want %+v", got[StreamReadSession], want)
	}
	if got[StreamReadListener].Bytes != 0 || got[StreamReadStandIn] != (StreamReads{Consumers: 1}) {
		t.Errorf("the consumers that took none of the phase's messages read %+v and %+v", got[StreamReadListener], got[StreamReadStandIn])
	}
	observe()
	if again := reads.summarize(second, tracker.Stored())[StreamReadSession]; again.Redelivered != 0 {
		t.Errorf("a second summary counts the same redelivery again: %+v", again)
	}
	if total := programStreamBytes(got); total != got[StreamReadSession].Bytes {
		t.Errorf("the programs' total is %d, want the session's %d", total, got[StreamReadSession].Bytes)
	}
}

func TestStreamReadsKeepOnlyTheMeasuredWindowsConsumersAndRepeats(t *testing.T) {
	t.Parallel()
	reads := &streamReadTracker{}
	info := func(name string, delivered uint64) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Name: name, Created: judgeT0,
			Config:    jetstream.ConsumerConfig{Durable: name, FilterSubject: "notifications.>"},
			Delivered: jetstream.SequenceInfo{Stream: 1, Consumer: delivered}}
	}
	message := StoredMessage{StreamSeq: 1, Subject: "notifications.test", Bytes: 100, StoredAt: judgeT0}
	all := []StoredMessage{message}
	reads.observe(judgeT0, info("listener-old", 3))
	reads.observe(judgeT0, info("listener-live", 4))
	reads.beginWindow(judgeT0.Add(time.Second))
	reads.observe(judgeT0.Add(2*time.Second), info("listener-live", 4))
	reads.observe(judgeT0.Add(3*time.Second), info("listener-live", 5))
	got := reads.summarize(nil, all)[StreamReadListener]
	if want := (StreamReads{Consumers: 1, Deliveries: 1, Redelivered: 1, Bytes: 100}); got != want {
		t.Fatalf("measured reads %+v, want %+v; the old consumer and ramp repeats are outside the window", got, want)
	}
}
