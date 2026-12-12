package delivery

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowChecksQueryPID records the backend of one statement before handing it to an
// existing query gate. Each writer here sends the gated statement alone, not in a batch.
type windowChecksQueryPID struct {
	pgx.QueryTracer
	sql  string
	once sync.Once
	pid  chan uint32
}

func (p *windowChecksQueryPID) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == p.sql {
		p.once.Do(func() { p.pid <- conn.PgConn().PID() })
	}
	return p.QueryTracer.TraceQueryStart(ctx, conn, data)
}

// holdBeforeCommit holds the transaction a statement of which runs on its pool just before that
// transaction's commit is sent, until release is closed, and closes held as it holds it: the
// transaction's rows are written and not yet committed.
type holdBeforeCommit struct {
	once    sync.Once
	held    chan struct{}
	release chan struct{}
}

func (h *holdBeforeCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "commit" {
		h.once.Do(func() {
			close(h.held)
			<-h.release
		})
	}
	return ctx
}

func (h *holdBeforeCommit) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// H publishes its uncommitted head row first. C then writes a settled revision, finishes
// its reads and waits just before commit, so its scan cannot have seen H. H may finish
// only after C commits: otherwise both can miss the other's arrival. No later event or
// reconcile pass repairs the schedule in this test.
func TestAHeadAndASettledRevisionArrivingTogetherRecordTheWindowsChecks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := ciTestHead(7403)
	headGate := &pauseAfterQuery{sql: upsertHeadQuery, paused: make(chan struct{}), release: make(chan struct{})}
	ciGate := &holdBeforeCommit{held: make(chan struct{}), release: make(chan struct{})}
	releaseHead := sync.OnceFunc(func() { close(headGate.release) })
	releaseCI := sync.OnceFunc(func() { close(ciGate.release) })
	headTrace := &windowChecksQueryPID{QueryTracer: headGate, sql: upsertHeadQuery, pid: make(chan uint32, 1)}
	ciTrace := &windowChecksQueryPID{QueryTracer: ciGate, sql: "commit", pid: make(chan uint32, 1)}
	headPool := storetest.Traced(t, pool, headTrace, nil)
	ciPool := storetest.Traced(t, pool, ciTrace, nil)
	in := windowCopyIntake(t, headPool)
	consumer := windowCopyConsumer(ciPool)
	headDone, ciDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := in.recordPullRequestHead(ctx, windowCopyHeadPayload(head.SHA), 7)
		headDone <- err
	}()
	t.Cleanup(releaseHead)
	testwait.Receive(t, "the head write after it published its uncommitted row", headGate.paused)
	headPID := testwait.Receive(t, "the head writer's backend", headTrace.pid)
	rev := ciTestRevision(head, 1, []cievidence.CheckRun{windowCopyRun(303, cievidence.RunCompleted, cievidence.ConclusionFailure, 1)})
	go func() {
		_, err := consumer.write(ctx, &natsgo.Msg{}, ciHeadRevisionOf(refs.Renames{}, rev, ciTestStart))
		ciDone <- err
	}()
	t.Cleanup(releaseCI)
	testwait.Receive(t, "the revision writer after its read phase, before commit", ciGate.held)
	ciPID := testwait.Receive(t, "the revision writer's backend", ciTrace.pid)
	var visible bool
	if err := pool.QueryRow(ctx, `select exists (select from pull_request_heads where repo = 'acme/widgets' and number = 7)
		or exists (select from ci_heads where repo = 'acme/widgets' and head_sha = $1 and revision is not null)`, head.SHA).Scan(&visible); err != nil {
		t.Fatal(err)
	}
	if visible {
		t.Fatal("the held writers exposed a committed head or revision before the race began")
	}

	releaseHead()
	var headAnswered bool
	testwait.Until(t, "the head writer to wait for the revision's commit, or finish without that lock", func() (bool, bool) {
		select {
		case err := <-headDone:
			headAnswered = true
			if err != nil {
				t.Fatalf("the head writer: %v", err)
			}
			return true, true
		default:
		}
		var waiting bool
		if err := pool.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2::integer))`, ciPID, headPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	releaseCI()
	if err := testwait.Receive(t, "the revision writer after its commit is released", ciDone); err != nil {
		t.Fatalf("the revision writer: %v", err)
	}
	if !headAnswered {
		if err := testwait.Receive(t, "the head writer after the revision committed", headDone); err != nil {
			t.Fatalf("the head writer: %v", err)
		}
	}
	assertWindowCopyRow(t, ctx, pool, head.SHA, "ci-ok#303=failure", "failed=[ci-ok] passed=[] running=[]", false)
}
