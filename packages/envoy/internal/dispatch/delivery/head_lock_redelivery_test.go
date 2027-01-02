//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const claimStatement = "insert into applied_deliveries"

func claimOf(effect string) statementMatch {
	return func(sql string, args []any) bool {
		return strings.Contains(sql, claimStatement) && slices.Contains(args, any(effect))
	}
}

type contention struct {
	at    func() statementMatch
	takes func(context.Context, pgx.Tx) error
	waits func(context.Context, pgx.Tx) error
}

func claiming(delivery, effect string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
			on conflict (delivery_id, effect) do nothing`, delivery, effect)
		return err
	}
}

func locking(query string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, query+` for update`, args...)
		return err
	}
}

func awaitAttempt(t *testing.T, what string, reached <-chan uint32, lost func() string) uint32 {
	t.Helper()
	gone := ""
	pid := testwait.Until(t, what+" to reach the contended statement", func() (uint32, bool) {
		select {
		case pid := <-reached:
			return pid, true
		default:
		}
		gone = lost()
		return 0, gone != ""
	})
	if gone != "" {
		t.Fatalf("%s: %s", what, gone)
	}
	return pid
}

func deadlockWith(t *testing.T, pool *store.Pool, held uint32, contended contention, release func()) {
	t.Helper()
	ctx := testwait.Context(t)
	one, pid := crossingPool(t, pool, nil, leavesTheCycle)
	tx, err := one.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the contending transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := contended.takes(ctx, tx); err != nil {
		t.Fatalf("take what the intake needs next: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- contended.waits(ctx, tx) }()
	if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, held, pid, waited); ended {
		t.Fatalf("the contending transaction took what the intake holds (%v), so no cycle formed", err)
	}
	release()
	if err := testwait.Receive(t, "PostgreSQL to end the intake's transaction", waited); err != nil {
		t.Fatalf("the contending transaction was ended in the intake's place: %v", err)
	}
}

func TestACIMessageThatPostgresDeadlockedIsAppliedOnItsNextAttempt(t *testing.T) {
	t.Parallel()
	const (
		runID       = 7101
		delivery    = "contended-run"
		effect      = "ci_check_run"
		extraEffect = "ci_check_run_extra"
		runRow      = `select 1 from ci_check_runs where check_run_id = $1`
	)
	head := sha("a")
	theRow := contention{
		at:    func() statementMatch { return statementWith("from ci_check_runs where check_run_id = $1 for update") },
		takes: locking(runRow, int64(runID)), waits: claiming(delivery, effect),
	}
	theClaim := contention{
		at:    func() statementMatch { return statementWith(claimStatement) },
		takes: claiming(delivery, effect), waits: locking(runRow, int64(runID)),
	}
	theInsert := contention{
		at: func() statementMatch { return statementWith("insert into ci_check_runs") },
		takes: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id,
				app_slug, check_suite_id, status, html_url, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
				stream_seq, stream_epoch, delivery)
			values ($1, 1, 'octo-org/octo-repo', $2, 'build', 15368, 'github-actions', 77, 'in_progress',
				'https://github.com/octo-org/octo-repo/runs/7101', $3, $3, $3, $3, 1, 1, 'contending-run')`,
				int64(runID), head, parkedPublished(1))
			return err
		},
		waits: locking(`select 1 from pull_request_heads where repo = $1 and number = $2`, "octo-org/octo-repo", 71),
	}
	theSecondClaim := contention{
		at:    func() statementMatch { return claimOf(extraEffect) },
		takes: claiming(delivery, extraEffect),
		waits: claiming(delivery, effect),
	}
	for _, path := range []struct {
		name        string
		contended   contention
		failed      int64
		parked      bool
		unseeded    bool
		twoHandlers bool
	}{
		{name: "a batch at its effect's claim", contended: theClaim},
		{name: "a batch at its handler", contended: theInsert, unseeded: true},
		{name: "a message applied alone at its handler at the repeated-delivery threshold", contended: theRow, failed: ciRepeatedDeliveries - 1},
		{name: "a message applied alone at its effect's claim at the repeated-delivery threshold", contended: theSecondClaim, failed: ciRepeatedDeliveries - 1, twoHandlers: true},
		{name: "a parked replay at its handler", contended: theRow, parked: true},
		{name: "a parked replay at its effect's claim", contended: theSecondClaim, parked: true, twoHandlers: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			handlers := []cievents.Handler{cievents.CheckRunHandler()}
			wantClaims := 1
			if path.twoHandlers {
				handlers = append(handlers, cievents.Handler{
					Kind: ciTestKind, Effect: extraEffect, Version: 1,
					Apply: func(context.Context, pgx.Tx, cievents.Message) (cievents.Applied, error) {
						return cievents.Applied{}, nil
					},
				})
				wantClaims = 2
			}
			r := newCIRig(t, cievents.NewRegistry(handlers...), ciRigOptions{})
			shared := r.pool
			issue := seedHeadIssue(t, t.Context(), shared, 71)
			if err := UpsertPullRequestHead(t.Context(), shared, nil, crossingHead("octo-org/octo-repo", 71, issue, head, formerHeadsAt(0))); err != nil {
				t.Fatalf("seed the head for owed checks: %v", err)
			}
			if !path.unseeded {
				if err := commitCI(t.Context(), shared, ciEnvelope(ciTestKind, "started-run", crossingRunBody(runID, head, "in_progress", "")), 1, 1, false); err != nil {
					t.Fatalf("seed the check run: %v", err)
				}
			}
			item := ciEnvelope(ciTestKind, delivery, crossingRunBody(runID, head, "completed", "success"))
			epoch := r.streamEpoch()
			seq := uint64(9)

			hold := &statementHold{}
			r.pool = storetest.Traced(t, shared, hold, map[string]string{"deadlock_timeout": endsTheCycle})
			var commits, contending atomic.Int64
			beforeCommit := func() error {
				failed := commits.Add(1)
				if failed > path.failed {
					return nil
				}
				if failed == path.failed {
					contending.Store(1)
				}
				return errors.New("the injected commit failure")
			}
			r.tuning.beforeCommit.Store(&beforeCommit)
			r.tuning.replayRetryPause = 0
			if path.failed == 0 {
				contending.Store(1)
			}
			match := path.contended.at()
			contended := func(sql string, args []any) bool { return contending.Load() == 1 && match(sql, args) }
			reached, release := hold.arm(contended)
			defer func() { release() }()

			if path.parked {
				r.insertParked(ciTestKind, item, epoch, seq, parkedPublished(seq))
			} else {
				seq = r.publish(item)
			}
			r.start()
			lost := func() string {
				row, held := r.parked(epoch, seq)
				if !held || row.reason != cievents.ParkedPoison {
					return ""
				}
				return "the message was parked as poison instead of tried again: " + row.errText
			}

			held := awaitAttempt(t, "the first contended attempt", reached, lost)
			if _, err := shared.Exec(t.Context(), `delete from check_states_owed`); err != nil {
				t.Fatalf("clear initial owed marks: %v", err)
			}
			again, releaseAgain := reached, release
			deadlockWith(t, shared, held, path.contended, func() {
				again, releaseAgain = hold.arm(contended)
				release()
			})
			release = releaseAgain
			awaitAttempt(t, "the attempt after the deadlock", again, lost)

			var conclusion string
			var claims, owed int
			if err := shared.QueryRow(t.Context(), `select
					coalesce((select conclusion from ci_check_runs where check_run_id = $1), ''),
					(select count(*) from applied_deliveries where delivery_id = $2),
					(select count(*) from check_states_owed where issue_key = $3)`, int64(runID), delivery, issue).Scan(&conclusion, &claims, &owed); err != nil {
				t.Fatalf("read what the deadlocked attempt left: %v", err)
			}
			if conclusion != "" || claims != 0 || owed != 0 {
				t.Errorf("the deadlocked attempt left conclusion %q, %d claims and %d owed marks, want none", conclusion, claims, owed)
			}
			if position, _ := r.position(); !path.parked && position.lastApplied >= int64(seq) {
				t.Errorf("the position reads %d before the message at %d applied", position.lastApplied, seq)
			}
			if row, held := r.parked(epoch, seq); held != path.parked || row.attempts != 0 {
				t.Errorf("after the deadlock the message is parked %t as %+v, want parked %t with no attempt counted", held, row, path.parked)
			}

			release()
			if path.parked {
				testwait.Until(t, "the parked row to be applied and deleted", func() (int, bool) {
					return r.parkedCount(""), r.parkedCount("") == 0
				})
			} else {
				r.awaitAckFloor(seq)
				r.awaitApplied(seq)
			}
			if run := r.readRun(runID); run.conclusion != "success" || run.unresolved || run.delivery != delivery {
				t.Errorf("the check run is stored as %+v, want success from %s", run, delivery)
			}
			if err := shared.QueryRow(t.Context(), `select
					(select count(*) from applied_deliveries where delivery_id = $1),
					(select count(*) from check_states_owed where issue_key = $2)`, delivery, issue).Scan(&claims, &owed); err != nil || claims != wantClaims || owed != 1 {
				t.Errorf("the message holds %d claims and %d owed marks (%v), want %d and 1", claims, owed, err, wantClaims)
			}
			if parked := r.parkedCount(""); parked != 0 {
				t.Errorf("%d messages are parked, want none", parked)
			}
		})
	}
}
