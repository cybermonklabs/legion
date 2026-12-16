package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// writerDurable is the test's stand-in for the event store's writer: a pull durable on the CI
// events stream that acknowledges each message once it holds it.
const writerDurable = "event-store-writer"

// fetchJobs pulls up to n messages from the writer's durable, waiting at most wait for the first.
func fetchJobs(t *testing.T, sub *nats.Subscription, n int, wait time.Duration) []*nats.Msg {
	t.Helper()
	msgs, err := sub.Fetch(n, nats.MaxWait(wait))
	if err != nil && err != nats.ErrTimeout {
		t.Fatalf("fetch from %s: %v", writerDurable, err)
	}
	return msgs
}

// sourceEventID is the stored envelope's source_event_id, the delivery GUID by which the event
// store's views keep one item of a delivery; the writer itself stores every message it reads.
func sourceEventID(t *testing.T, msg *nats.Msg) string {
	t.Helper()
	var held contracts.Envelope
	if err := json.Unmarshal(msg.Data, &held); err != nil {
		t.Fatalf("decode the stored message: %v", err)
	}
	return held.SourceEventID
}

// The CI lane beside the event store's writer, on a real server: the writer receives each stored
// workflow_job whole and acknowledges it; a redelivery of the same delivery within the duplicate
// window is stored once; one after the window is stored again under the same delivery id, and the
// writer receives it as a message of its own, which the store's views, not the writer, keep once
// by that id; while the writer is stopped the stream keeps every job, each is answered 200, and a
// push on GitHub's lane is still stored on the notification stream; a delivery the writer read and
// never acknowledged comes to it again; and the restarted writer reads every job it missed, in
// order.
func TestTheWriterReceivesEachJobAndAStoppedWriterLosesNoneAndHoldsBackNoNotification(t *testing.T) {
	t.Parallel()
	client, err := connectOwningStream(t, []string{testnats.URL(t)}, bus.WithStreamMaxBytes(1<<20))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	js := client.JS()
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes, config.Duplicates = 1, 1<<20, 3*time.Second
			if _, err := js.AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	if _, err := js.AddConsumer(topology.CIEventsStream, &nats.ConsumerConfig{
		Durable: writerDurable, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Second,
	}); err != nil {
		t.Fatalf("make the writer's durable: %v", err)
	}
	writer, err := js.PullSubscribe(contracts.CITopicPrefix+">", writerDurable, nats.Bind(topology.CIEventsStream, writerDurable))
	if err != nil {
		t.Fatalf("bind the writer: %v", err)
	}
	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(client, registry.NewCounter("ci_lane", "test")))
	post := func(delivery, action string) []byte {
		t.Helper()
		body := workflowJobBody(action)
		if rec := postWorkflowJob(handler, delivery, body); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d %q, want 200", delivery, rec.Code, rec.Body.String())
		}
		return body
	}

	firstStored, receipt := time.Now(), testDelivery("receipt")
	body := post(receipt, "queued")
	got := fetchJobs(t, writer, 1, 5*time.Second)
	if len(got) != 1 || sourceEventID(t, got[0]) != receipt || got[0].Header.Get(nats.MsgIdHdr) != testCISigner.MessageID(got[0].Subject, receipt) {
		t.Fatalf("the writer received %d messages, want the one of %s under its CI message id", len(got), receipt)
	}
	var held contracts.Envelope
	if err := json.Unmarshal(got[0].Data, &held); err != nil || held.Payload != string(body) {
		t.Fatalf("the writer received %q (%v), want the body whole", held.Payload, err)
	}
	if err := got[0].AckSync(); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}

	post(receipt, "queued")
	if again := fetchJobs(t, writer, 1, 300*time.Millisecond); len(again) != 0 {
		t.Fatalf("a redelivery within the window reached the writer as %d new messages, want none", len(again))
	}
	// The window is the stream's own clock, so the test waits it out from the first publish.
	time.Sleep(time.Until(firstStored.Add(3*time.Second + 100*time.Millisecond)))
	post(receipt, "queued")
	late := fetchJobs(t, writer, 1, 5*time.Second)
	if len(late) != 1 || sourceEventID(t, late[0]) != receipt {
		t.Fatalf("a redelivery after the window reached the writer as %d messages, want one more copy of %s", len(late), receipt)
	}
	if err := late[0].AckSync(); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}

	var stopped []string
	for n := range 5 {
		delivery := testDelivery(fmt.Sprintf("stopped-%d", n))
		post(delivery, "in_progress")
		stopped = append(stopped, delivery)
	}
	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(push))
	req.Header.Set("X-GitHub-Delivery", "d-push")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", githubSign("s", push))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("a push while the writer is stopped: status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if info, err := js.StreamInfo(bus.Stream); err != nil || info.State.Msgs != 1 {
		t.Fatalf("the notification stream holds %+v (%v), want the push", info, err)
	}
	if info, err := js.ConsumerInfo(topology.CIEventsStream, writerDurable); err != nil || info.NumPending != uint64(len(stopped)) {
		t.Fatalf("the writer's durable is %+v (%v), want %d jobs pending", info, err, len(stopped))
	}

	unacked := fetchJobs(t, writer, 1, 5*time.Second)
	if len(unacked) != 1 || sourceEventID(t, unacked[0]) != stopped[0] {
		t.Fatalf("the restarted writer first read %d messages, want %s", len(unacked), stopped[0])
	}
	var read []string
	redelivered := false
	for len(read) < len(stopped) {
		msgs := fetchJobs(t, writer, len(stopped), 5*time.Second)
		if len(msgs) == 0 {
			t.Fatalf("the writer read %v, want %v; the unacknowledged one again after its wait among them", read, stopped)
		}
		for _, msg := range msgs {
			if meta, err := msg.Metadata(); err == nil && sourceEventID(t, msg) == stopped[0] && meta.NumDelivered >= 2 {
				redelivered = true
			}
			if err := msg.AckSync(); err != nil {
				t.Fatalf("acknowledge: %v", err)
			}
			read = append(read, sourceEventID(t, msg))
		}
	}
	want := slices.Clone(stopped)
	slices.Sort(want)
	slices.Sort(read)
	if !slices.Equal(read, want) || !redelivered {
		t.Fatalf("the writer read %v after its stop (the unacknowledged one again: %t), want every job it missed, %v, the unacknowledged one redelivered", read, redelivered, want)
	}
}
