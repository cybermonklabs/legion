package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// silentConnection is a test publisher with no NATS behind it, standing for a connection that has
// gone silent: it still reads connected and its connection never changes (publishOnly), NATS
// acknowledges none of its sends, each answered as a window answers a publish whose
// acknowledgement ran out on a connection that stayed current (bus.ErrNotAcknowledged), and every
// probe of it fails as a flush probe that ran out of time does (bus.ErrUnavailable). probes counts
// the probes made.
type silentConnection struct {
	publishOnly
	probes atomic.Int32
}

func (p *silentConnection) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *silentConnection) PublishAsync(contracts.Envelope) <-chan error {
	return answered(fmt.Errorf("bus: %w: %w", bus.ErrNotAcknowledged, natsgo.ErrAsyncPublishTimeout))
}

func (p *silentConnection) Probe(time.Duration) error {
	p.probes.Add(1)
	return fmt.Errorf("bus: %w: the flush probe failed: %w", bus.ErrUnavailable, natsgo.ErrTimeout)
}

// batchRecord is the phrases that name recordBatch's statement among those a pool runs: the head
// the fallback record (recordFallbackCopies) shares with it, and the update of events that is its
// own, as recordStatement names it in pg_stat_activity.
var batchRecord = []string{"with hold as", "recorded as (", "update events e set"}

// recordPastItsTimeout records every statement its pool runs (statementTracer), and hands
// recordBatch's statement (batchRecord) a context whose deadline has already passed. pgx sends
// nothing on a context that has ended, so the record fails with a timeout, as one that ran out its
// recordTimeout does, and writes nothing. Every other statement runs as the code sent it.
type recordPastItsTimeout struct {
	statementTracer
}

func (r *recordPastItsTimeout) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = r.statementTracer.TraceQueryStart(ctx, conn, data)
	if slices.ContainsFunc(batchRecord, func(phrase string) bool { return !strings.Contains(data.SQL, phrase) }) {
		return ctx
	}
	ended, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return ended
}

// A batch whose sends NATS left unanswered, and whose probe of their connection then failed, has
// found NATS lost, and the scan it ran in ends as NATS lost even when that batch's record then
// fails: the scan marks the record's failure, and logs it, beside NATS lost. serve ends the turn
// on NATS lost before anything else a scan found (Outbox.serve), so the release names NATS lost at
// once and the process probes its connection before it takes the hold again (probeBeforeHold).
// The rule before ecf2dae85 read the batch's error before its natsLost, so the scan ended as
// failed alone: serve kept the hold and backed off, the release waited for a later end - the
// grace, or the hold's loss - and when that end was not NATS lost, the process could take the hold
// again without a probe of the connection the batch had found dead. Under that rule this test
// fails.
//
// The batch sends through a stand-in for a connection gone silent (silentConnection), and its
// record runs on a pool whose tracer ends that one statement's context before it is sent
// (recordPastItsTimeout). The scan is called directly, under a hold whose deadline never comes,
// and how it ended is read from what it returns.
func TestABatchThatFoundNATSLostEndsTheTurnAsNATSLostWhenItsRecordFails(t *testing.T) {
	t.Parallel()
	ctx := store.WithTransactionTracking(testwait.Context(t))
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "sent on a silent connection"},
	})
	publisher := &silentConnection{}
	tracer := &recordPastItsTimeout{}
	outbox := holding(t, Deps{Store: tracedStore(t, database, tracer), Publisher: publisher})

	ended := make(chan scanEnd, 1)
	go func() { ended <- outbox.scan(ctx, unfenced{}) }()
	end := testwait.Receive(t, "the scan returning", ended)

	// What the row forces, read before how the scan ended, so that the row cannot pass without
	// both events: the batch found NATS lost by the one probe its unanswered sends call for, and
	// its record ran once and wrote nothing.
	if probes := publisher.probes.Load(); probes != 1 {
		t.Fatalf("the batch probed its connection %d times, want once, after NATS acknowledged none of its sends", probes)
	}
	if records := len(tracer.matching(batchRecord...)); records != 1 {
		t.Fatalf("the batch's record ran %d times, want once", records)
	}
	attempts, failure, destinations := eventState(t, database, event.ID)
	if published := publishedAt(t, database, event.ID); attempts != 0 || failure != nil || len(destinations) != 0 || published != nil {
		t.Fatalf("event %d has attempt_count %d, publish_error %s, published_destinations %v and published_at %v, want it as it was appended: its record failed",
			event.ID, attempts, publishFailure(failure), destinations, published)
	}
	if !end.natsLost || !end.failed || end.fenced {
		t.Fatalf("the scan ended %+v, want NATS lost, with the record's failure marked beside it", end)
	}
}
