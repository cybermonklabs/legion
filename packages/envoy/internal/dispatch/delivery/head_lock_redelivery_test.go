package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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

func afterClaimOf(effect string, then statementMatch) statementMatch {
	claimed := false
	return func(sql string, args []any) bool {
		if claimed && then(sql, args) {
			return true
		}
		if strings.Contains(sql, claimStatement) && slices.Contains(args, any(effect)) {
			claimed = true
		}
		return false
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
		waits: claiming(delivery, effect),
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

func installTestFaultTrigger(t *testing.T, ctx context.Context, pool *store.Pool, target, table, op string) {
	t.Helper()
	for _, stmt := range []string{
		`create table if not exists deadlock_test_faults (target text primary key, active boolean not null)`,
		`insert into deadlock_test_faults (target, active) values ('` + target + `', true)
			on conflict (target) do update set active = true`,
		`create or replace function fail_deadlock_test_` + target + `() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from deadlock_test_faults where target = '` + target + `' and active) then
				raise exception 'injected non-deadlock ` + target + ` failure' using errcode = '55P03';
			end if;
			return new;
		end $$`,
		`create trigger fail_deadlock_test_` + target + ` before ` + op + ` on ` + table + `
			for each row execute function fail_deadlock_test_` + target + `()`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("install %s fault trigger: %v", target, err)
		}
	}
}

func clearTestFaults(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update deadlock_test_faults set active = false`); err != nil {
		t.Fatalf("clear test faults: %v", err)
	}
}

func TestAHeadWritePostgresDeadlockedIsAppliedPastTheDeliveryCap(t *testing.T) {
	t.Parallel()
	const (
		number   = 147
		delivery = "contended-head"
	)
	head := contention{
		at: func() statementMatch {
			return afterClaimOf(effectPullRequestHead, statementWith("pg_advisory_xact_lock"))
		},
		takes: func(ctx context.Context, tx pgx.Tx) error {
			return LockPullRequestHead(ctx, tx, deliveryRepo, number)
		},
		waits: claiming(delivery, effectPullRequestHead),
	}
	window := contention{
		at:    func() statementMatch { return afterClaimOf(effectMergeWindow, statementWith("window")) },
		takes: locking(`select 1 from pull_request_window_facts where repo = $1 and number = $2`, deliveryRepo, number),
		waits: claiming(delivery, effectMergeWindow),
	}
	for _, path := range []struct {
		name       string
		window     bool
		headFault  bool
		winFault   bool
		contention []contention
	}{
		{name: "the head write alone", contention: []contention{head}},
		{name: "the head and merge window writes together", window: true, contention: []contention{head, window}},
		{name: "a non-deadlock head failure joined with a deadlocked merge window write", window: true, headFault: true, contention: []contention{window}},
		{name: "a deadlocked head write joined with a non-deadlock merge window failure", window: true, winFault: true, contention: []contention{head}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 47)
			if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, issue, formerH0, formerHeadsAt(0))); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			if path.window {
				if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)`,
					deliveryRepo, number, formerH0); err != nil {
					t.Fatalf("seed the window's facts: %v", err)
				}
			}

			natsClient := intakeTestClient(t)
			ackWaitPastTheRun(t)
			redeliverHeadWritesSoon(t)
			logs := &lockedBuffer{}
			tuning := tuningFor(t)
			tuning.headWriteMaxDeliveries, tuning.log = 1, slog.New(slog.NewJSONHandler(logs, nil))
			hold := &statementHold{}
			traced := storetest.Traced(t, pool, hold, map[string]string{"deadlock_timeout": endsTheCycle})
			intake := newIntake(tuning, natsClient, traced, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
				events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			if path.window {
				intake.windowRepos = []string{deliveryRepo}
			}
			attempt := path.contention
			reached, release := hold.arm(attempt[0].at())
			defer func() { release() }()
			startIntake(t, intake)
			awaitBoundDurable(t, natsClient)
			awaitOpenHeadsMarked(t, func() []map[string]any { return loggedRecords(logs) }, deliveryLines, 1)
			if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
				t.Fatalf("clear initial owed marks: %v", err)
			}
			if path.headFault {
				installTestFaultTrigger(t, ctx, pool, "head", "pull_request_former_heads", "insert or update")
			}
			if path.winFault {
				installTestFaultTrigger(t, ctx, pool, "window", "pull_request_window_facts", "update")
			}

			body := (&formerHeadsRig{issue: issue}).webhook(deliveryRepo, number, pushed(formerH0, formerH1, formerHeadsAt(20)))
			body["pull_request"].(map[string]any)["draft"] = false
			payload, err := json.Marshal(envelopePayload(t, body))
			if err != nil {
				t.Fatalf("encode the push: %v", err)
			}
			stored, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
				EventID: delivery, Source: "github", SourceEventID: delivery, TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
				Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "147"), Payload: string(payload),
			})
			if err != nil {
				t.Fatalf("publish the push: %v", err)
			}
			lost := func() string {
				info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
				if err != nil || info.AckFloor.Stream < stored.Sequence {
					return ""
				}
				return "the push was acknowledged with its head write undone: " + logs.Lines("40P01")
			}

			const deliveriesDeadlocked = 2
			for delivered := range deliveriesDeadlocked {
				for index := range attempt {
					held := awaitAttempt(t, "a contended delivery", reached, lost)
					next, releaseNext := reached, release
					last := delivered == deliveriesDeadlocked-1 && index == len(attempt)-1
					deadlockWith(t, pool, held, attempt[index], func() {
						if !last {
							next, releaseNext = hold.arm(attempt[(index+1)%len(attempt)].at())
						} else {
							next, releaseNext = hold.arm(head.at())
						}
						release()
					})
					reached, release = next, releaseNext
				}
			}
			awaitAttempt(t, "the delivery after contention ends", reached, lost)

			if got := readHead(t, ctx, pool, deliveryRepo, number); got.HeadSHA != formerH0 {
				t.Errorf("the deadlocked deliveries left the head at %.4s, want %.4s", got.HeadSHA, formerH0)
			}
			if former := formerHeadsOf(t, ctx, pool, deliveryRepo, number); len(former) != 0 {
				t.Errorf("the deadlocked deliveries left former heads %v, want none", former)
			}
			var midClaims, midOwed int
			if err := pool.QueryRow(ctx, `select
				(select count(*) from applied_deliveries where delivery_id = $1),
				(select count(*) from check_states_owed where issue_key = $2)`, delivery, issue).Scan(&midClaims, &midOwed); err != nil {
				t.Fatalf("read rolled-back head state: %v", err)
			}
			if midClaims != 0 || midOwed != 0 {
				t.Errorf("the deadlocked deliveries left %d claims and %d owed marks, want 0 and 0", midClaims, midOwed)
			}
			if path.window {
				var factsAt string
				var parked int
				var pos int64
				if err := pool.QueryRow(ctx, `select
					(select head_sha from pull_request_window_facts where repo = $1 and number = $2),
					(select count(*) from merge_window_repairs where repo = $1 and number = $2),
					coalesce((select stream_seq from merge_window_event_positions where repo = $1), 0)`,
					deliveryRepo, number).Scan(&factsAt, &parked, &pos); err != nil {
					t.Fatalf("read rolled-back window state: %v", err)
				}
				if factsAt != formerH0 || parked != 0 || pos >= int64(stored.Sequence) {
					t.Errorf("the deadlocked deliveries left window head %.4s, %d repairs and position %d, want %.4s, 0 and <%d",
						factsAt, parked, pos, formerH0, stored.Sequence)
				}
			}
			if path.headFault || path.winFault {
				clearTestFaults(t, ctx, pool)
			}
			release()

			awaitAckFloor(t, natsClient, stored.Sequence, "the push")
			if got := readHead(t, ctx, pool, deliveryRepo, number); got.HeadSHA != formerH1 {
				t.Errorf("the head is at %.4s once the push was acknowledged, want %.4s", got.HeadSHA, formerH1)
			}
			if former := formerHeadsOf(t, ctx, pool, deliveryRepo, number); !slices.Equal(former, []string{formerAt(formerH0, formerHeadsAt(20))}) {
				t.Errorf("the push left the former heads %v, want %.4s once", former, formerH0)
			}
			claims := map[string]int{}
			rows, err := pool.Query(ctx, `select effect, count(*) from applied_deliveries where delivery_id = $1 group by effect`, delivery)
			if err != nil {
				t.Fatalf("read the push's claims: %v", err)
			}
			var effect string
			var count int
			if _, err := pgx.ForEachRow(rows, []any{&effect, &count}, func() error {
				claims[effect] = count
				return nil
			}); err != nil {
				t.Fatalf("read the push's claims: %v", err)
			}
			if claims[effectPullRequestHead] != 1 {
				t.Errorf("the push holds the claims %v, want its head write's once", claims)
			}
			var finalOwed int
			if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&finalOwed); err != nil || finalOwed < 1 {
				t.Errorf("check_states_owed for %s = %d (%v), want at least 1", issue, finalOwed, err)
			}
			if path.window {
				var factsAt string
				var parked int
				var pos int64
				if err := pool.QueryRow(ctx, `select
					(select head_sha from pull_request_window_facts where repo = $1 and number = $2),
					(select count(*) from merge_window_repairs where repo = $1 and number = $2 and reason = $3),
					coalesce((select stream_seq from merge_window_event_positions where repo = $1), 0)`,
					deliveryRepo, number, windowRepairNotApplied).Scan(&factsAt, &parked, &pos); err != nil {
					t.Fatalf("read the window's facts: %v", err)
				}
				if factsAt != formerH1 || claims[effectMergeWindow] != 1 || parked != 0 || pos < int64(stored.Sequence) {
					t.Errorf("the window holds head %.4s under claims %v with %d parked events and position %d, want %.4s applied once at >=%d",
						factsAt, claims, parked, pos, formerH1, stored.Sequence)
				}
			}
		})
	}
}

func TestNonDeadlockHeadAndWindowFailuresKeepTheirDeliveryCap(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name       string
		window     bool
		wantParked int
	}{
		{name: "non-deadlock head failure acknowledges at cap", window: false, wantParked: 0},
		{name: "non-deadlock merge window failure parks and acknowledges at cap", window: true, wantParked: 1},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				number   = 148
				delivery = "non-deadlock-capped"
			)
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 48)
			if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, issue, formerH0, formerHeadsAt(0))); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			if path.window {
				if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)`,
					deliveryRepo, number, formerH0); err != nil {
					t.Fatalf("seed the window's facts: %v", err)
				}
			}

			natsClient := intakeTestClient(t)
			ackWaitPastTheRun(t)
			redeliverHeadWritesSoon(t)
			tuning := tuningFor(t)
			tuning.headWriteMaxDeliveries = 1
			intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
				events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			if path.window {
				intake.windowRepos = []string{deliveryRepo}
				installTestFaultTrigger(t, ctx, pool, "window", "pull_request_window_facts", "update")
			} else {
				installTestFaultTrigger(t, ctx, pool, "head", "pull_request_former_heads", "insert or update")
			}
			startIntake(t, intake)
			awaitBoundDurable(t, natsClient)
			before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

			body := (&formerHeadsRig{issue: issue}).webhook(deliveryRepo, number, pushed(formerH0, formerH1, formerHeadsAt(20)))
			body["pull_request"].(map[string]any)["draft"] = false
			payload, err := json.Marshal(envelopePayload(t, body))
			if err != nil {
				t.Fatalf("encode the push: %v", err)
			}
			stored, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
				EventID: delivery, Source: "github", SourceEventID: delivery, TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
				Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "148"), Payload: string(payload),
			})
			if err != nil {
				t.Fatalf("publish the push: %v", err)
			}

			awaitAckFloor(t, natsClient, stored.Sequence, path.name)
			if delivered := deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before; delivered != 1 {
				t.Errorf("delivered %d times, want bounded to cap 1", delivered)
			}
			if path.window {
				var parked int
				if err := pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = $1 and number = $2 and reason = $3`,
					deliveryRepo, number, windowRepairNotApplied).Scan(&parked); err != nil {
					t.Fatalf("read parked window repairs: %v", err)
				}
				if parked != path.wantParked {
					t.Errorf("parked window repairs = %d, want %d", parked, path.wantParked)
				}
			} else if got := readHead(t, ctx, pool, deliveryRepo, number); got.HeadSHA != formerH0 {
				t.Errorf("head moved to %.4s despite failing trigger, want %.4s", got.HeadSHA, formerH0)
			}
		})
	}
}
