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

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type silentConnection struct {
	publishOnly
	probes atomic.Int32
}

func (p *silentConnection) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *silentConnection) PublishAsync(contracts.Envelope) <-chan error {
	return answered(fmt.Errorf("bus: %w: %w", envoybustest.ErrNotAcknowledged, natsgo.ErrAsyncPublishTimeout))
}

func (p *silentConnection) Probe(time.Duration) error {
	p.probes.Add(1)
	return fmt.Errorf("bus: %w: the flush probe failed: %w", envoybustest.ErrUnavailable, natsgo.ErrTimeout)
}

const batchRecord = "event_delivery_record("

type recordPastItsTimeout struct {
	statementTracer
	spared int
}

func (r *recordPastItsTimeout) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = r.statementTracer.TraceBatchStart(ctx, conn, data)
	if !slices.ContainsFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool { return strings.Contains(query.SQL, batchRecord) }) ||
		len(r.matching(batchRecord)) <= r.spared {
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
// A scan that read a batch's error before its natsLost would end as failed alone: serve would keep
// the hold and back off, the release would wait for a later end - the grace, or the hold's loss -
// and when that end was not NATS lost, the process could take the hold again without a probe of
// the connection the batch had found dead. Under that rule this test fails.
//
// The batch sends through a stand-in for a connection gone silent (silentConnection), and its
// record runs on a pool whose tracer ends that one statement's context before it is sent
// (recordPastItsTimeout). The scan is called directly, under a hold whose deadline never comes,
// and how it ended is read from what it returns.
func TestABatchThatFoundNATSLostEndsTheTurnAsNATSLostWhenItsRecordFails(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "sent on a silent connection"}},
	})
	publisher := &silentConnection{}
	tracer := &recordPastItsTimeout{}
	outbox := holding(t, Deps{Store: tracedStore(t, database, tracer), Publisher: publisher})

	var end scanEnd
	testwait.Returns(t, "the scan returning", func() { end = outbox.scan(ctx, unfenced{}) })

	if probes := publisher.probes.Load(); probes != 1 {
		t.Fatalf("the batch probed its connection %d times, want once, after NATS acknowledged none of its sends", probes)
	}
	if records := len(tracer.matching(batchRecord)); records != 1 {
		t.Fatalf("the batch's record ran %d times, want once", records)
	}
	var recorded bool
	if err := database.Pool.QueryRow(ctx, `select owed_seq is not null from event_delivery where id = $1`, event.ID).Scan(&recorded); err != nil {
		t.Fatalf("read event %d's owed_seq: %v", event.ID, err)
	}
	if recorded {
		t.Fatalf("event %d has an owed_seq, which a record by the holder writes, want it null as it was appended: its record wrote where it must fail", event.ID)
	}
	if want := (scanEnd{natsLost: true, failed: true}); end != want {
		t.Fatalf("the scan ended %+v, want %+v: NATS lost, with the record's failure marked beside it", end, want)
	}
}
