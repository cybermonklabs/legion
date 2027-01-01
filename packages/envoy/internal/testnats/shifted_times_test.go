package testnats_test

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestARelayThatShiftsTimesShiftsEachTimeOfAStreamAndNoneOfABucket(t *testing.T) {
	t.Parallel()
	const ahead = 50 * time.Hour
	_, url := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "test.shifted.unused")
	relay.ShiftTimes(func(at time.Time) time.Time { return at.Add(ahead) })
	conn := testnats.Connect(t, relay.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "SHIFTED", Subjects: []string{"shifted.>"}}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	before := time.Now()
	if _, err := js.Publish("shifted.one", []byte("one")); err != nil {
		t.Fatalf("store a message: %v", err)
	}
	require := func(what string, got time.Time, shifted bool) {
		t.Helper()
		from, through := before.Add(-time.Second), time.Now().Add(time.Second)
		if shifted {
			from, through = from.Add(ahead), through.Add(ahead)
		}
		if got.Before(from) || got.After(through) {
			t.Errorf("%s is %s, want it from %s through %s", what, got, from, through)
		}
	}
	ask := func(subject, request string) (answer struct {
		At      time.Time `json:"ts"`
		Message struct {
			Time time.Time `json:"time"`
		} `json:"message"`
		State struct {
			First time.Time `json:"first_ts"`
		} `json:"state"`
	}) {
		t.Helper()
		reply, err := conn.RequestWithContext(testnats.Context(t), subject, []byte(request))
		if err == nil {
			err = json.Unmarshal(reply.Data, &answer)
		}
		if err != nil {
			t.Fatalf("ask %s: %v", subject, err)
		}
		return answer
	}
	require("the message's time by its number", ask("$JS.API.STREAM.MSG.GET.SHIFTED", `{"seq":1}`).Message.Time, true)
	require("the stream's first time", ask("$JS.API.STREAM.INFO.SHIFTED", "").State.First, true)

	sub, err := js.PullSubscribe("shifted.>", "reader", natsgo.AckExplicit())
	if err != nil {
		t.Fatalf("make the consumer: %v", err)
	}
	messages, err := sub.Fetch(1, natsgo.Context(testnats.Context(t)))
	if err != nil || len(messages) != 1 {
		t.Fatalf("take the message: %d messages, %v", len(messages), err)
	}
	delivered, err := messages[0].Metadata()
	if err != nil {
		t.Fatalf("read the delivery: %v", err)
	}
	require("the delivery's time", delivered.Timestamp, true)
	if err := messages[0].AckSync(natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("acknowledge the message through its shifted delivery: %v", err)
	}
	require("the time of the consumer's answer", ask("$JS.API.CONSUMER.INFO.SHIFTED.reader", "").At, true)
	relay.AnswerAhead(time.Hour)
	told := ask("$JS.API.STREAM.INFO.SHIFTED", "")
	require("the stream's first time behind a clock that went ahead", told.State.First, true)
	require("the time of that answer", told.At.Add(-time.Hour), true)
	relay.AnswerAhead(0)
	if info, err := sub.ConsumerInfo(); err != nil || info.NumAckPending != 0 {
		t.Fatalf("after the acknowledgement the consumer is %+v (%v), want no message pending", info, err)
	}

	bucket, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "shifted"})
	if err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	if _, err := bucket.Put("key", []byte("value")); err != nil {
		t.Fatalf("write the bucket: %v", err)
	}
	entry, err := bucket.Get("key")
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	require("the entry's time", entry.Created(), false)
	const read, last = "$JS.API.STREAM.MSG.GET.KV_shifted", `{"last_by_subj":"$KV.shifted.key"}`
	require("the time of the bucket's value", ask(read, last).Message.Time, false)

	var strides testnats.Strides
	relay.ShiftAllTimes(strides.At)
	require("the time of the bucket's value before the clock's first stride", ask(read, last).Message.Time, false)
	strides.Take(before.Add(-time.Second), ahead)
	strides.Take(time.Now().Add(time.Hour), 2*ahead)
	require("the time of the bucket's value where buckets are shifted too", ask(read, last).Message.Time, true)
}
