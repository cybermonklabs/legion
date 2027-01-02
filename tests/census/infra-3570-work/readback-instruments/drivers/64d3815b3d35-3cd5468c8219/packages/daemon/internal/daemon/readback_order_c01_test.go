package daemon

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackOrdersOneIssuesEventReadsWithoutHoldingAnother(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	a, b := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(a, phase.Admitted))
	r.seedRoot(r.rootAt(b, phase.Admitted))
	priorityUpdate := func(key string, seq int64, priority int) busEvent {
		return r.issueUpdated(key, "in_progress", seq).with(map[string]any{
			"changed":           []string{"priority", "resolved_priority"},
			"priority":          priority,
			"resolved_priority": priority,
		})
	}
	a1 := priorityUpdate(a, 2, 1)
	a2 := priorityUpdate(a, 3, 2)
	b1 := priorityUpdate(b, 2, 3)

	a1Entered := make(chan struct{})
	a1Exited := make(chan struct{})
	a1Release := make(chan struct{})
	a2ReadDuringA1 := make(chan bool, 1)
	bReadDuringA1 := make(chan bool, 1)
	var firstA1, firstA2, firstB sync.Once
	release := sync.OnceFunc(func() { close(a1Release) })
	defer release()

	matches := func(req *http.Request, event busEvent) bool {
		return req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+event.Key+"/events" &&
			req.URL.Query().Get("ids") == fmt.Sprint(event.ID)
	}
	held := func() bool {
		select {
		case <-a1Entered:
		default:
			return false
		}
		select {
		case <-a1Release:
			return false
		case <-a1Exited:
			return false
		default:
			return true
		}
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case matches(req, a1):
			firstA1.Do(func() {
				defer close(a1Exited)
				close(a1Entered)
				select {
				case <-a1Release:
				case <-req.Context().Done():
				}
			})
		case matches(req, a2):
			firstA2.Do(func() { a2ReadDuringA1 <- held() })
		case matches(req, b1):
			firstB.Do(func() { bReadDuringA1 <- held() })
		}
		return false
	})
	r.boot()
	r.store(a1)
	r.board.feed(a, a1.Seq)
	a1Stream := r.publish(a1)
	testwait.ReceiveWithin(t, taskCutoverObservation, "A1's held event-ID read", "Dispatch must receive the exact ID before A2 is offered", a1Entered)
	if !held() {
		t.Fatal("A1's event-ID read ended before A2 was offered")
	}
	r.store(a2)
	r.board.feed(a, a2.Seq)
	a2Stream := r.publish(a2)
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumerName := "legion-go-" + r.cfg.Project + "-dispatch"
	var delivered *jetstream.ConsumerInfo
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "JetStream to deliver A2 while both A notices are pending", func() bool {
		select {
		case <-a2ReadDuringA1:
			t.Fatal("A2 read its event ID while A1 was held")
		default:
		}
		consumer, err := stream.Consumer(t.Context(), consumerName)
		if err != nil {
			return false
		}
		delivered = consumer.CachedInfo()
		return delivered.Delivered.Stream >= a2Stream && delivered.AckFloor.Stream < a1Stream && delivered.NumAckPending >= 2
	})
	t.Logf("A1 issue=%s event=%d stream=%d held, A2 event=%d stream=%d delivered, ack_floor=%d pending=%d", a, a1.ID, a1Stream, a2.ID, a2Stream, delivered.AckFloor.Stream, delivered.NumAckPending)

	r.store(b1)
	r.board.feed(b, b1.Seq)
	bStream := r.publish(b1)
	if overlapping := testwait.ReceiveWithin(t, taskCutoverObservation, "B's event-ID read", "B must read while A1 remains held", bReadDuringA1); !overlapping {
		t.Fatal("B reached its event-ID read after A1 had left the hold")
	}
	t.Logf("B issue=%s event=%d stream=%d read while A1 held", b, b1.ID, bStream)
	if !held() {
		t.Fatal("A1 left the hold before the test released it")
	}
	select {
	case <-a2ReadDuringA1:
		t.Fatal("A2 read its event ID before A1 was released")
	default:
	}
	release()
	if early := testwait.ReceiveWithin(t, taskCutoverObservation, "A2's ordered event-ID read", "A2 must read after the release", a2ReadDuringA1); early {
		t.Fatal("A2 read its event ID while A1 was held")
	}
	t.Logf("A2 event=%d read after release of A1 event=%d", a2.ID, a1.ID)
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "the durable ACK floor to cross all three notices", func() bool {
		consumer, err := stream.Consumer(t.Context(), consumerName)
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= bStream
	})
	t.Logf("durable ACK floor crossed stream=%d after the held read was released", bStream)
}
