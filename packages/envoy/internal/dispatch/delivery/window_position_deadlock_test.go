package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const windowDeadlockPullRequest = `{"kind":"pr","repo":"acme/widgets","action":"synchronize","number":"7","head_sha":"h2","base_ref":"main","draft":"false"}`

// TestAChecksEventWhoseShaMissesItsRowDoesNotDeadlockWithAPolicyEvent holds a checks
// event at h1, whose sha misses #7's facts row at h2, at its commit, after it took the
// repository's event position. A policy event locks that facts row and then waits for
// the position: the checks event's commit-time lock of the row must not close a cycle.
func TestAChecksEventWhoseShaMissesItsRowDoesNotDeadlockWithAPolicyEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h2")
	policy := windowSource{repo: "acme/widgets", p: map[string]string{"kind": "policy", "repo": "acme/widgets", "action": "edited", "ruleset_id": "1"}}
	raceWindowEventsWithChecksCommit(t, ctx, pool, nil, policy)
}

// TestAChecksEventDoesNotDeadlockOverAFactsRowCreatedAfterItsWrites starts a checks
// event at h1 for #7 while #7 has no facts row. Before the event commits, another
// writer creates the row, and a pull request event locks it and then waits for the
// position the checks event holds: the row's late creation must not reorder the locks.
func TestAChecksEventDoesNotDeadlockOverAFactsRowCreatedAfterItsWrites(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	create := func(ctx context.Context) error {
		_, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, windowDeadlockPullRequest)
		return err
	}
	raceWindowEventsWithChecksCommit(t, ctx, pool, create, windowDeadlockSource(t, windowDeadlockPullRequest))
}

func windowDeadlockSource(t *testing.T, payload string) windowSource {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatal(err)
	}
	source := windowPayloadSource([]string{"acme/widgets"}, flatPayload(fields), fields)
	if source.repo == "" {
		t.Fatalf("no window source for %s", payload)
	}
	return source
}

func raceWindowEventsWithChecksCommit(t *testing.T, ctx context.Context, pool *store.Pool, create func(context.Context) error, holder windowSource) {
	t.Helper()
	checks := windowDeadlockSource(t, `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h1","check_runs":[{"name":"ci-ok","id":100,"app_id":15368}]}`)
	gate := storetest.NewStatementGate()
	writerPool, writer := windowChecksConnection(t, pool, gate)
	blocked := func(ctx context.Context) (int, error) {
		var n int
		err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and $1::int = any(pg_blocking_pids(pid))`, int64(writer)).Scan(&n)
		return n, err
	}
	await := func(ctx context.Context, want int, done chan error, what string) error {
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		for {
			select {
			case err := <-done:
				done <- err
				return nil
			default:
			}
			n, err := blocked(deadline)
			if err != nil || n >= want {
				return err
			}
			select {
			case <-deadline.Done():
				return fmt.Errorf("%s neither finished nor waited on the checks event: %w", what, deadline.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	createDone, holderDone, control := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }, func(ctx context.Context, _ *pgx.Conn) {
		want := 1
		if create != nil {
			go func() { createDone <- create(ctx) }()
			if err := await(ctx, 1, createDone, "the facts row's creation"); err != nil {
				control <- err
				return
			}
			select {
			case err := <-createDone:
				createDone <- err
			default:
				want = 2
			}
		}
		go func() {
			holderDone <- applyWindowSource(withStreamSeq(ctx, 11), pool, nil, mergewindow.ApprovalCheck{}, slog.Default(), holder, nil)
		}()
		control <- await(ctx, want, holderDone, "the "+holder.p["kind"]+" event")
	})
	err := applyWindowSource(withStreamSeq(ctx, 10), writerPool, nil, mergewindow.ApprovalCheck{}, slog.Default(), checks, nil)
	select {
	case err := <-control:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the checks event did not reach its gated commit")
	}
	if err != nil {
		t.Fatalf("the checks event failed beside the %s event: %v", holder.p["kind"], err)
	}
	for what, done := range map[string]chan error{"the " + holder.p["kind"] + " event": holderDone, "the facts row's creation": createDone} {
		if what == "the facts row's creation" && create == nil {
			continue
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s failed beside the checks event: %v", what, err)
			}
		case <-time.After(8 * time.Second):
			t.Fatalf("%s did not complete", what)
		}
	}
	var position int64
	var checksRows int
	if err := pool.QueryRow(ctx, `select (select stream_seq from merge_window_event_positions where repo = 'acme/widgets'),
		(select count(*) from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1')`).Scan(&position, &checksRows); err != nil {
		t.Fatal(err)
	}
	if position != 11 || checksRows != 1 {
		t.Fatalf("control: want both events recorded, position 11 and h1's checks row; got position %d and %d checks rows", position, checksRows)
	}
}
