package outbox

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestContendedWakeSchedulesPastAndFutureRetries(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"legacy writes", "state only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			stateOnly := phase == "state only"
			deliveryTable := "events"
			if stateOnly {
				deliveryTable = "event_delivery_state"
			}
			for _, row := range []struct {
				name   string
				past   bool
				future bool
				want   time.Duration
			}{
				{name: "past failure", past: true, want: 50 * time.Millisecond},
				{name: "earlier future retry", future: true, want: 20 * time.Millisecond},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					timers := clocktest.New(time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC))
					scene := newLaneScene(t, bus.WithWindowClock(timers))
					seedRecordProjects(t, scene.database)
					if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
						t.Fatal(err)
					}
					source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
						Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
					var parked model.Event
					if row.future {
						parked = appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("BB-1"), Type: "issue.updated",
							Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
					}
					if stateOnly {
						activateStateOnly(t, scene.database)
					}
					var due *time.Time
					if row.past {
						due = new(timers.Now().Add(-time.Second))
					}
					if _, err := scene.database.Pool.Exec(t.Context(), `update `+deliveryTable+` set attempt_count = 1, next_attempt_at = $2 where id = $1`, source.ID, due); err != nil {
						t.Fatal(err)
					}
					if row.future {
						if _, err := scene.database.Pool.Exec(t.Context(), `update `+deliveryTable+` set next_attempt_at = $2 where id = $1`, parked.ID, timers.Now().Add(20*time.Millisecond)); err != nil {
							t.Fatal(err)
						}
					}
					committed := taskWakeEventVersion(t, scene.database, source.ID)
					var deliveryBefore string
					if err := scene.database.Pool.QueryRow(t.Context(), `select to_jsonb(s)::text || s.xmin::text from `+deliveryTable+` s where id = $1`, source.ID).Scan(&deliveryBefore); err != nil {
						t.Fatal(err)
					}
					lockContext := poolguard.ForConcurrentWorker(t.Context())
					holder, err := scene.database.Pool.Begin(lockContext)
					if err != nil {
						t.Fatal(err)
					}
					defer holder.Rollback(lockContext)
					lockWakePair(t, lockContext, holder, stateOnly, source.ID)
					service := startTaskWakeService(t, scene, timers, func(deps *Deps) {
						deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"BB-1"}, nil })
					})
					if wait := testwait.Receive(t, "the service's actual contention retry timer", service.armed); wait != row.want {
						t.Fatalf("contention armed %v, want %v", wait, row.want)
					}
					testwait.Receive(t, "the contended service waiting without another scan", service.waiting)
					var deliveryAfter string
					if err := scene.database.Pool.QueryRow(t.Context(), `select to_jsonb(s)::text || s.xmin::text from `+deliveryTable+` s where id = $1`, source.ID).Scan(&deliveryAfter); err != nil || deliveryAfter != deliveryBefore {
						t.Fatalf("contention changed persistent delivery state: before=%s after=%s: %v", deliveryBefore, deliveryAfter, err)
					}
					if taskWakeEventVersion(t, scene.database, source.ID) != committed {
						t.Fatal("contention changed the committed source event")
					}
					assertTaskQueueInvariant(t, scene.database)
					if err := holder.Rollback(lockContext); err != nil {
						t.Fatal(err)
					}
					service.move(timers.Now().Add(row.want))
					testwait.Until(t, "source and wake finish on the actual retry timer", func() (bool, bool) {
						finished := readTaskWakeDelivery(t, scene.database, source.ID)
						complete := finished.publishedAt != nil
						if !stateOnly {
							return complete, complete && slices.Contains(finished.destinations, "private.BB."+inlineBB1Wake)
						}
						var woken bool
						if err := scene.database.Pool.QueryRow(t.Context(), `select exists (
							select from outbox_task_reconciliations r join event_delivery e on e.id = r.target_event_id
							where r.source_event_id = $1 and e.published_at is not null)`, source.ID).Scan(&woken); err != nil {
							t.Fatal(err)
						}
						return complete, complete && woken
					})
					if !stateOnly {
						assertTaskWakeLegacyMirror(t, scene.database, source.ID)
					}
					if stateOnly && taskWakeEventVersion(t, scene.database, source.ID) != committed {
						t.Fatal("retry changed the committed source event")
					}
					assertTaskQueueInvariant(t, scene.database)
				})
			}
		})
	}
}

func TestTaskReconciliationRechecksPairAfterItsSnapshotPlan(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"legacy writes", "state only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			stateOnly := phase == "state only"
			deliveryTable := "events"
			if stateOnly {
				deliveryTable = "event_delivery_state"
			}
			for _, change := range []string{"mapping", "mapping of a recorded inline wake", "completion"} {
				t.Run(change, func(t *testing.T) {
					t.Parallel()
					scene := newPrivateRecordScene(t)
					seedRecordProjects(t, scene.database)
					source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
						Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
					if change == "mapping of a recorded inline wake" {
						recordInlineBB1Wake(t, scene.database, source.ID)
					}
					if stateOnly {
						activateStateOnly(t, scene.database)
					}
					committed := taskWakeEventVersion(t, scene.database, source.ID)
					pause := &taskWakeProbePause{heldRelease: newHeldRelease()}
					traced := tracedStore(t, scene.database, pause)
					ctx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(t.Context()))
					type result struct {
						written model.Event
						err     error
					}
					finished := make(chan result, 1)
					stopped := make(chan struct{})
					go func() {
						defer close(stopped)
						var got result
						tx, err := traced.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
						if err != nil {
							got.err = err
						} else {
							defer tx.Rollback(context.Background())
							got.written, got.err = appendTaskReconciliation(ctx, tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
							if got.err == nil {
								got.err = tx.Commit(ctx)
							}
						}
						finished <- got
					}()
					defer func() {
						pause.let()
						cancel()
						testwait.Receive(t, "paused pair writer to stop", stopped)
					}()
					testwait.Receive(t, "snapshot plan completed before bounded lock probes", pause.started)
					var targetID int64
					if change != "completion" {
						if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
							target, err := appendTaskReconciliation(t.Context(), tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
							targetID = target.ID
							return err
						}); err != nil || targetID == 0 {
							t.Fatalf("competing mapping did not commit its target: %d %v", targetID, err)
						}
					} else if _, err := scene.database.Pool.Exec(t.Context(), `update `+deliveryTable+` set published_destinations = array[$2::text] where id = $1`, source.ID, inlineBB1Wake); err != nil {
						t.Fatal(err)
					}
					assertTaskQueueInvariant(t, scene.database)
					if !stateOnly {
						committed = taskWakeEventVersion(t, scene.database, source.ID)
					}
					pause.let()
					got := testwait.Receive(t, "writer rechecks the committed pair before appending", finished)
					if got.err != nil || got.written.ID != 0 {
						t.Fatalf("locked re-read ignored competing %s: appended=%d error=%v", change, got.written.ID, got.err)
					}
					var mappings, targets, sequence int
					var mapped *int64
					var legacy *string
					if err := scene.database.Pool.QueryRow(t.Context(), `select target_event_id, legacy_subject,
						(select count(*) from outbox_task_reconciliations where source_event_id = $1),
						(select count(*) from events where issue_key = 'BB-1' and type = 'workflow.task.dependency_changed'),
						(select last_seq from issues where key = 'BB-1')
						from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, source.ID).Scan(&mapped, &legacy, &mappings, &targets, &sequence); err != nil {
						t.Fatal(err)
					}
					if change != "completion" {
						if mapped == nil || *mapped != targetID || legacy != nil || mappings != 1 || targets != 1 || sequence != 1 {
							t.Fatalf("competing target changed: mapped=%v legacy=%v mappings=%d targets=%d sequence=%d", mapped, legacy, mappings, targets, sequence)
						}
					} else if mapped != nil || legacy == nil || *legacy != inlineBB1Wake || mappings != 1 || targets != 0 || sequence != 0 {
						t.Fatalf("completed wake minted work instead of its association: mapped=%v legacy=%v mappings=%d targets=%d sequence=%d", mapped, legacy, mappings, targets, sequence)
					}
					if taskWakeEventVersion(t, scene.database, source.ID) != committed {
						t.Fatal("state-only plan or locked re-read changed the committed source event")
					}
					assertTaskQueueInvariant(t, scene.database)
				})
			}
		})
	}
}

type taskWakeProbePause struct {
	*heldRelease
}

func (p *taskWakeProbePause) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(strings.TrimSpace(data.SQL), "show lock_timeout") {
		p.onceStart.Do(func() { close(p.started) })
		select {
		case <-p.goAhead:
		case <-ctx.Done():
		}
	}
	return ctx
}

func taskWakeEventVersion(t *testing.T, database *store.Store, id int64) string {
	t.Helper()
	var version string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(e.xmin::text, e.ctid::text, to_jsonb(e))::text from events e where id = $1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}
