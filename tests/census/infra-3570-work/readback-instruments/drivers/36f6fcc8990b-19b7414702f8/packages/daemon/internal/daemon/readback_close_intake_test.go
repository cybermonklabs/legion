//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (f *composedOutside) observeReadbackClose(issue, eventID string, afterCheck int, revision int64) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	js, err := jetstream.New(testnats.Connect(t, f.home.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatalf("open JetStream for the verified Close: %v", err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the verified Close notification stream: %v", err)
	}
	subject := dispatchSubject(issue, "issue.closed")
	factID := "dispatch-" + eventID
	var raw *jetstream.RawStreamMsg
	var envelope struct {
		EventID       string `json:"event_id"`
		SourceEventID string `json:"source_event_id"`
		Payload       string `json:"payload"`
	}
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the verified Close's original notification in JetStream", func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != factID {
			return false
		}
		raw = message
		return true
	})
	var stored scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, issue) {
		if event.factID() == factID {
			stored = event
			break
		}
	}
	var delivered scratchEvent
	if err := json.Unmarshal([]byte(envelope.Payload), &delivered); err != nil {
		t.Fatalf("decode verified Close notification payload: %v", err)
	}
	if stored.ID <= 0 || stored.Type != "issue.closed" || stored.Seq != revision || envelope.SourceEventID != eventID ||
		delivered.ID != stored.ID || delivered.Seq != stored.Seq || delivered.Type != stored.Type || delivered.Actor != stored.Actor {
		t.Fatalf("verified Close notification disagrees with the stored event or Close receipt: event=%s delivered=%+v stored=%+v revision=%d", eventID, delivered, stored, revision)
	}

	consumerName := "legion-go-" + f.home.cfg.Project + "-dispatch"
	acknowledged := func(label string, sequence uint64) uint64 {
		t.Helper()
		var floor uint64
		testwait.WithinPolling(t, 20*time.Second, testwait.Poll, fmt.Sprintf("the owner durable to acknowledge %s at stream sequence %d", label, sequence), func() bool {
			consumer, err := stream.Consumer(ctx, consumerName)
			if err != nil {
				return false
			}
			floor = consumer.CachedInfo().AckFloor.Stream
			return floor >= sequence
		})
		return floor
	}
	countReadsAndCloses := func(mark int) (reads, closes int) {
		for _, request := range f.proxy.since(t, mark) {
			route, err := url.ParseRequestURI(request.Route)
			if err != nil {
				t.Fatalf("parse recorded Dispatch route %q: %v", request.Route, err)
			}
			if request.Method == http.MethodGet && route.Path == "/api/v1/issues/"+issue+"/events" {
				for _, id := range strings.Split(route.Query().Get("ids"), ",") {
					if id == eventID {
						reads++
						break
					}
				}
			}
			if request.Method == http.MethodPost && route.Path == "/api/v2/issues/"+issue+"/close" {
				closes++
			}
		}
		return reads, closes
	}
	originalAck := acknowledged("the original verified Close", raw.Sequence)
	originalReads, _ := countReadsAndCloses(afterCheck)
	before := f.readClose("before-close-notice-duplicate", issue)
	processedBefore := f.home.processed("dispatch", factID)
	mark := f.proxy.count()
	duplicate, err := js.Publish(ctx, subject, raw.Data, jetstream.WithMsgID("test-duplicate-close-"+factID))
	if err != nil || duplicate.Duplicate || duplicate.Sequence <= raw.Sequence {
		t.Fatalf("publish a second delivery of verified Close %s: receipt=%+v error=%v", factID, duplicate, err)
	}
	duplicateAck := acknowledged("the separate duplicate verified Close delivery", duplicate.Sequence)
	duplicateReads, duplicateCloses := countReadsAndCloses(mark)
	after := f.readClose("after-close-notice-duplicate", issue)
	processedAfter := f.home.processed("dispatch", factID)
	composedCapture(t, f.name+"-close-intake.json", map[string]any{
		"issue": issue, "stored_event_id": eventID, "stored_revision": revision, "subject": subject,
		"owner_durable": consumerName, "original_stream_sequence": raw.Sequence, "original_ack_floor": originalAck,
		"duplicate_stream_sequence": duplicate.Sequence, "duplicate_ack_floor": duplicateAck,
		"original_event_id_reads": originalReads, "duplicate_event_id_reads": duplicateReads, "duplicate_close_posts": duplicateCloses,
		"processed_before": processedBefore, "processed_after": processedAfter,
		"original_envelope": json.RawMessage(raw.Data),
	})
	if originalReads == 0 {
		t.Errorf("verified Close %s was acknowledged without an observed read of its event ID", factID)
	}
	if duplicateReads != 0 || duplicateCloses != 0 || processedBefore != processedAfter || !reflect.DeepEqual(before, after) {
		t.Errorf("duplicate verified Close %s caused %d new event-ID reads, %d Close requests, processed receipt %t to %t, close state unchanged=%t", factID, duplicateReads, duplicateCloses, processedBefore, processedAfter, reflect.DeepEqual(before, after))
	}
}
