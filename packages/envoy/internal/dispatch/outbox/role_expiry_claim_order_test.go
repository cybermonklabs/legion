package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/lockwaittest"
)

type expiryClaimWorld struct {
	rig    *roleRig
	outbox *Outbox
	events []model.Event
	role   string
}

func newExpiryClaimWorld(t *testing.T, count int, writing bool) expiryClaimWorld {
	t.Helper()
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	if !writing {
		rig.database = storetest.OpenCopiesOff(t)
	}
	const role = "expiry-claim-order"
	events := routedEvents(t, rig.database, rig.broker, "T-1", role, model.Actor{Kind: "user", ID: "alice"}, count)
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != count {
		t.Fatalf("the real route produced %d kept copies, want %d", len(lane), count)
	}
	for _, copy := range lane {
		expire(t, rig.client, role, copy)
	}
	for {
		full, failed := outbox.readKeptExpiries(ctx, unfenced{})
		if failed {
			t.Fatal("record the real kept-copy expiry notices")
		}
		if !full {
			break
		}
	}
	var produced, owned int
	var gate, system bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where e.issue_key = 'T-1' and e.project_key is null
			and e.artifact_id is null and x.keep_attempt = 1 and x.settled_at is null
			and x.rule_project is not distinct from case when $1 then 'TT'::text end),
			public.dispatch_rule_project_writing(), not public.dispatch_request_role()
		from outbox_role_copy_expiries x join events e on e.id = x.event_id
	`, writing).Scan(&produced, &owned, &gate, &system); err != nil {
		t.Fatal(err)
	}
	if produced != count || owned != count || gate != writing || !system {
		t.Fatalf("produced=%d issue-owned copies=%d writing=%t system=%t, want %d/%d/%t/true", produced, owned, gate, system, count, count, writing)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('NEXT', 'Next', 'alice')
	`); err != nil {
		t.Fatal(err)
	}
	return expiryClaimWorld{rig: rig, outbox: outbox, events: events, role: role}
}

func expiryClaimExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// expiryClaimSource opens direct owner-issued SQL that holds issue key's row for update, at READ
// COMMITTED and with no advisory lock, as any source change of the issue does first.
func expiryClaimSource(t *testing.T, database *store.Store, key string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	expiryClaimExec(t, tx, `select from issues where key = $1 for update`, key)
	var direct bool
	if err := tx.QueryRow(testwait.Context(t), `
		select current_setting('transaction_isolation') = 'read committed'
			and not exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory')
	`).Scan(&direct); err != nil || !direct {
		t.Fatalf("direct owner-issued source SQL acquired an advisory lock or changed isolation: %t, %v", direct, err)
	}
	return tx
}

// expiryClaimMove moves issue key, which tx holds (expiryClaimSource), to project NEXT as number,
// which starts the installed cascade while copied projects act, and commits.
func expiryClaimMove(ctx context.Context, tx pgx.Tx, key string, number int) error {
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `update issues set project_key = 'NEXT', number = $2 where key = $1`, key, number); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func expiryClaimWait(t *testing.T, database *store.Store, waiter, holder uint32, done <-chan error) {
	t.Helper()
	testwait.Until(t, "the exact backend's lock dependency", func() (string, bool) {
		select {
		case err := <-done:
			t.Fatalf("backend %d returned before queuing behind %d: %v", waiter, holder, err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`
				and $2 = any(pg_blocking_pids(pid)))
		`, waiter, holder).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("backend %d waiting behind %d: %t", waiter, holder, waiting), waiting
	})
}

func expiryClaimRead(t *testing.T, w expiryClaimWorld) []expiredCopy {
	t.Helper()
	claimed, err := claimExpiredCopies(testwait.Context(t), w.outbox.deps, w.outbox.instance)
	if err != nil {
		t.Fatalf("claim the produced expiries: %v", err)
	}
	return claimed
}

func expiryClaimSnapshot(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select jsonb_build_array(event_id, role, keep_attempt)::text,
			(to_jsonb(x) - 'next_attempt_at' - 'rule_project' - 'source_rule_project')::text
		from outbox_role_copy_expiries x
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		found[key] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestExpiryClaimCommitsBeforeTheIssueSourceCascade(t *testing.T) {
	for _, writing := range []bool{true, false} {
		for _, sourceFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("writing_%t/source_first_%t", writing, sourceFirst), func(t *testing.T) {
				ctx := testwait.Context(t)
				w := newExpiryClaimWorld(t, batchSize+7, writing)
				database := w.rig.database
				ids := make([]int64, 0, len(w.events))
				for _, event := range w.events {
					ids = append(ids, event.ID)
				}
				if _, err := database.Pool.Exec(ctx, `
					update outbox_role_copy_expiries x set received_at = '2026-01-01'::timestamptz - p.n * interval '1 second'
					from unnest($1::bigint[]) with ordinality p(id, n) where x.event_id = p.id
				`, ids); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, `
					update outbox_role_copy_expiries set received_at = '2025-01-01',
						next_attempt_at = case when event_id = $2 then now() + interval '1 day' end,
						settled_at = case when event_id = $3 then now() end,
						outcome = case when event_id = $3 then 'kept' end
					where event_id = any($1)
				`, ids[:4], ids[1], ids[2]); err != nil {
					t.Fatal(err)
				}
				owedExpiry(t, database, ids[3], w.role, 2, 999999991, nil)
				if _, err := database.Pool.Exec(ctx, `
					update outbox_role_copy_expiries set settled_at = now(), outcome = 'undelivered'
					where event_id = $1 and role = $2 and keep_attempt = 2
				`, ids[3], w.role); err != nil {
					t.Fatal(err)
				}
				before := expiryClaimSnapshot(t, database)
				oldest := beginRecordHold(t, ctx, database, "the oldest due expiry and three ineligible rows")
				expiryClaimExec(t, oldest.tx, `select from outbox_role_copy_expiries where event_id = any($1) for update`, ids[:4])
				var source pgx.Tx
				moved := make(chan error, 1)
				startSource := func() {
					source = expiryClaimSource(t, database, "T-1")
					go func() { moved <- expiryClaimMove(ctx, source, "T-1", 1) }()
					if writing {
						if err, early := storetest.WaitForQueuedBehind(t, oldest.tx, source.Conn().PgConn().PID(), moved); early {
							t.Fatalf("the installed issue cascade did not reach the held expiry: %v", err)
						}
					} else if err := testwait.Receive(t, "the writing-off source update", moved); err != nil {
						t.Fatal(err)
					}
				}
				if sourceFirst {
					startSource()
				}
				claimed := expiryClaimRead(t, w)
				if len(claimed) != batchSize {
					t.Fatalf("claimed %d rows, want the bounded batch of %d", len(claimed), batchSize)
				}
				want := slices.Clone(ids[7:])
				slices.Sort(want)
				got := make([]int64, 0, len(claimed))
				for _, row := range claimed {
					got = append(got, row.eventID)
					if row.role != w.role || row.attempt != 1 || row.claim.IsZero() || row.failures != 0 {
						t.Fatalf("claim changed a full identity or operational field: %+v", row)
					}
					var exact bool
					if err := database.Pool.QueryRow(ctx, `
						select next_attempt_at = $4 and settled_at is null and outcome is null
							and next_attempt_at > now() and copy_sequence = $5 and dedupe_key = $6
						from outbox_role_copy_expiries where event_id = $1 and role = $2 and keep_attempt = $3
					`, row.eventID, row.role, row.attempt, row.claim, int64(row.sequence), row.dedupeKey).Scan(&exact); err != nil || !exact {
						t.Fatalf("claim token and full-PK update disagree for %+v: %t, %v", row, exact, err)
					}
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Fatalf("claimed identities %v, want the oldest eligible unlocked %v", got, want)
				}
				if !sourceFirst {
					startSource()
				}
				probe := beginRecordHold(t, ctx, database, "claim rows after collection and before lookup or settlement")
				expiryClaimExec(t, probe.tx, `select from outbox_role_copy_expiries where event_id = any($1) for update nowait`, ids[4:])
				probe.release()
				after := expiryClaimSnapshot(t, database)
				if len(after) != len(before) {
					t.Fatal("claim changed the expiry row set")
				}
				for key, value := range after {
					if before[key] != value {
						t.Fatalf("claim changed more than next_attempt_at for %s: %s -> %s", key, before[key], value)
					}
				}
				var untouched int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from outbox_role_copy_expiries where event_id = any($1)
					  and ((event_id = $2 and next_attempt_at > now() + interval '23 hours')
					    or (event_id <> $2 and next_attempt_at is null))
				`, ids[:7], ids[1]).Scan(&untouched); err != nil || untouched != 8 {
					t.Fatalf("claim changed a skipped, ineligible, ended-pair or over-batch token: untouched=%d/8, %v", untouched, err)
				}
				oldest.release()
				if writing {
					if err := testwait.Receive(t, "the real issue cascade committing after the held oldest row", moved); err != nil {
						t.Fatal(err)
					}
				}
				var copied int
				if err := database.Pool.QueryRow(ctx, `select count(*) from outbox_role_copy_expiries
					where rule_project is not distinct from case when $1 then 'NEXT'::text end`, writing).Scan(&copied); err != nil || copied != len(before) {
					t.Fatalf("actual cascade copied %d/%d expiry rows: %v", copied, len(before), err)
				}
				if _, err := loadExpiryPrivateProjects(ctx, w.outbox.deps, claimed); err != nil {
					t.Fatal(err)
				}
				records := make([]expiryRecord, 0, len(claimed))
				for _, row := range claimed {
					records = append(records, expiryRecord{held: row})
				}
				slices.Reverse(records)
				if mine, err := recordExpiredCopies(ctx, w.outbox.deps, w.outbox.instance, records); err != nil || !mine {
					t.Fatalf("settle the committed claims: mine=%t, %v", mine, err)
				}
				if wrong, err := claimExpiredCopies(ctx, w.outbox.deps, uuid.New()); err != nil || len(wrong) != 0 {
					t.Fatalf("a nonholder claimed %d rows: %v", len(wrong), err)
				}
				if _, err := database.Pool.Exec(ctx, `update duty_holds set expires_at = now() - interval '1 second' where name = $1`, publisherHold); err != nil {
					t.Fatal(err)
				}
				if expired, err := claimExpiredCopies(ctx, w.outbox.deps, w.outbox.instance); err != nil || len(expired) != 0 {
					t.Fatalf("an expired publisher hold claimed %d rows: %v", len(expired), err)
				}
			})
		}
	}
}

func TestExpiryClaimBlockingCandidateControl(t *testing.T) {
	ctx := testwait.Context(t)
	w := newExpiryClaimWorld(t, 2, true)
	holder := beginRecordHold(t, ctx, w.rig.database, "the blocking control's oldest candidate")
	expiryClaimExec(t, holder.tx, `select from outbox_role_copy_expiries where event_id = $1 for update`, w.events[0].ID)
	control := strings.Replace(expiryClaimQuery, "for update of pending skip locked", "for update of pending", 1)
	if control == expiryClaimQuery {
		t.Fatal("the blocking-candidate mutation did not change the claim")
	}
	tx := beginRecordHold(t, ctx, w.rig.database, "the blocking claim control")
	claimCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		rows, err := tx.tx.Query(claimCtx, control, batchSize, fallbackClaim, publisherHold, w.outbox.instance, expiryUndelivered)
		if err == nil {
			rows.Close()
			err = rows.Err()
		}
		done <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder.tx, tx.tx.Conn().PgConn().PID(), done); early {
		t.Fatalf("blocking candidate control completed without the forbidden dependency: %v", err)
	}
	cancel()
	if err := testwait.Receive(t, "the cancelled blocking candidate control", done); err == nil {
		t.Fatal("the blocked control completed successfully while its candidate stayed held")
	}
}

// expiryTerminalGate pauses, until release closes, the first statement of its kind a traced store
// sends: the pass's project lookup, a matching statement, or an append's owner-row lock. issue
// restricts the latter to one issue key; next can pause a later owner acquisition after a retry.
type expiryTerminalGate struct {
	backendPIDTrace
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
	lookup    bool
	statement string
	issue     string
	next      *expiryTerminalGate
	pid       atomic.Uint32
}

func (g *expiryTerminalGate) pause(conn *pgx.Conn) {
	g.once.Do(func() {
		g.pid.Store(conn.PgConn().PID())
		close(g.entered)
		<-g.release
	})
}

func (g *expiryTerminalGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.backendPIDTrace.TraceQueryStart(ctx, conn, data)
	if g.lookup && data.SQL == expiryPrivateProjectsQuery || g.statement != "" && strings.Contains(data.SQL, g.statement) {
		g.pause(conn)
	}
	return ctx
}

func (g *expiryTerminalGate) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	g.backendPIDTrace.TraceBatchStart(ctx, conn, data)
	if g.lookup || g.statement != "" {
		if g.next != nil {
			g.next.TraceBatchStart(ctx, conn, data)
		}
		return ctx
	}
	for _, query := range data.Batch.QueuedQueries {
		ownerRow := strings.Contains(query.SQL, "for no key update") &&
			(strings.Contains(query.SQL, "from issues") || strings.Contains(query.SQL, "from artifacts") || strings.Contains(query.SQL, "from projects"))
		if ownerRow && (g.issue == "" || len(query.Arguments) == 1 && query.Arguments[0] == g.issue) {
			g.pause(conn)
			break
		}
	}
	if g.next != nil {
		g.next.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func expiryClaimSQLState(err error) string {
	var databaseError *pgconn.PgError
	if errors.As(err, &databaseError) {
		return databaseError.Code
	}
	return ""
}

// issueRowSchedule is a terminal transaction run against direct owner-issued SQL that holds issue
// T-1's row, as a source change of the issue does, and then moves T-1 to project NEXT, which
// cascades through T-1's events and posts to the rows the terminal transaction writes while copied
// projects act. held locks one of those rows nowait; retained is whether the terminal transaction
// holds it while it waits for the issue's row, and victims how many deadlock victims the schedule
// ends with.
type issueRowSchedule struct {
	database *store.Store
	deps     Deps
	held     string
	heldArgs []any
	retained bool
	victims  int
}

// run runs terminal on deps traced to pause it at its first lock of an issue's row, opens the
// source there unless source holds T-1 already, reads what terminal holds once it waits behind the
// source, and moves T-1. It answers whether terminal took the publisher hold's final lock, and
// terminal's error.
func (s issueRowSchedule) run(t *testing.T, source pgx.Tx, terminal func(Deps) error) (bool, error) {
	t.Helper()
	ctx := testwait.Context(t)
	gate := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	deps := s.deps
	deps.Store = tracedStore(t, s.database, gate)
	var finalHold atomic.Bool
	deps.holdLocked = func() { finalHold.Store(true) }
	recorded := make(chan error, 1)
	go func() { recorded <- terminal(deps) }()
	testwait.Receive(t, "the terminal transaction reaching its first lock of the issue's row", gate.entered)
	if source == nil {
		source = expiryClaimSource(t, s.database, "T-1")
	}
	if finalHold.Load() {
		t.Fatal("the final publisher-hold lock ran before the terminal transaction took the issue's row")
	}
	unblock()
	pid := gate.pid.Load()
	if err, early := storetest.WaitForQueuedBehind(t, source, pid, recorded); early {
		t.Fatalf("the terminal transaction did not wait for the source's issue row: %v", err)
	}
	var rowWait bool
	if err := source.QueryRow(ctx, `
		select $1 = any(pg_blocking_pids($2))
			and exists (select from pg_locks where pid = $2 and not granted and locktype in ('transactionid', 'tuple'))
			and not exists (select from pg_locks where pid = $2 and not granted and locktype = 'advisory')
	`, source.Conn().PgConn().PID(), pid).Scan(&rowWait); err != nil || !rowWait {
		t.Fatalf("the terminal wait was not the source-held issue row: %t, %v", rowWait, err)
	}
	probe := beginRecordHold(t, ctx, s.database, "a cascade row of the terminal transaction during its issue-row wait")
	_, locked := probe.tx.Exec(ctx, s.held, s.heldArgs...)
	probe.release()
	retained := expiryClaimSQLState(locked) == "55P03"
	if retained != s.retained || !retained && locked != nil {
		t.Fatalf("the terminal transaction waiting on the issue row retained its cascade row: %t, want %t (%v)", retained, s.retained, locked)
	}
	t.Logf("terminal backend %d waits on source backend %d's issue row, not an advisory lock, retaining its cascade row: %t",
		pid, source.Conn().PgConn().PID(), retained)
	moved := make(chan error, 1)
	go func() { moved <- expiryClaimMove(ctx, source, "T-1", 1) }()
	recordErr := testwait.Receive(t, "the terminal transaction's completion", recorded)
	moveErr := testwait.Receive(t, "the owner-issued source UPDATE's completion", moved)
	victims := 0
	for _, failure := range []error{recordErr, moveErr} {
		if expiryClaimSQLState(failure) == "40P01" {
			victims++
		} else if failure != nil {
			t.Fatalf("the schedule failed for a reason other than its lock cycle: record=%v source=%v", recordErr, moveErr)
		}
	}
	if victims != s.victims {
		t.Fatalf("the terminal/source schedule produced %d deadlock victims, want %d: record=%v source=%v", victims, s.victims, recordErr, moveErr)
	}
	t.Logf("direct issue-row source schedule: record=%v source=%v", recordErr, moveErr)
	return finalHold.Load(), recordErr
}

// expiryTerminalRow claims w's one expiry in the standalone claim, which has committed once it
// answers, and removes its kept copy, so the real reader takes the terminal copy-gone branch.
func expiryTerminalRow(t *testing.T, w expiryClaimWorld) cannotKeep {
	t.Helper()
	claimed := expiryClaimRead(t, w)
	if len(claimed) != 1 {
		t.Fatalf("the standalone claim took %d rows, want one", len(claimed))
	}
	probe := beginRecordHold(t, testwait.Context(t), w.rig.database, "the standalone claim's committed row")
	expiryClaimExec(t, probe.tx, `select from outbox_role_copy_expiries where event_id = $1 for update nowait`, w.events[0].ID)
	probe.release()
	expiryClaimGone(t, w, claimed[0])
	return cannotKeep{held: claimed[0], reason: model.RoleUndeliveredCopyGone}
}

// expiryTerminalSchedule is the issue-row schedule of row's terminal record, held to row's expiry.
func expiryTerminalSchedule(w expiryClaimWorld, row cannotKeep, retained bool, victims int) issueRowSchedule {
	return issueRowSchedule{
		database: w.rig.database,
		deps:     w.outbox.deps,
		held:     `select from outbox_role_copy_expiries where event_id = $1 and role = $2 and keep_attempt = $3 for update nowait`,
		heldArgs: []any{row.held.eventID, row.held.role, row.held.attempt},
		retained: retained,
		victims:  victims,
	}
}

// expiryTerminalEnded fails t unless row's claim settled undelivered, and its event's one note and
// one role.undelivered record are on issue.
func expiryTerminalEnded(t *testing.T, w expiryClaimWorld, row cannotKeep, issue string) {
	t.Helper()
	var ended, noted, owned int
	if err := w.rig.database.Pool.QueryRow(testwait.Context(t), `
		select (select count(*) from outbox_role_copy_expiries where event_id = $1 and role = $2
			and keep_attempt = 1 and next_attempt_at = $3 and outcome = 'undelivered' and settled_at is not null),
			(select count(*) from outbox_role_undelivered_notes where event_id = $1 and role = $2
			and issue_key = $4 and keeps = 1 and reason = 'copy_gone'),
			(select count(*) from events where type = 'role.undelivered' and issue_key = $4
			and artifact_id is null and project_key is null and (payload->>'event_id')::bigint = $1
			and payload->>'role' = $2 and payload->>'event_type' = 'message.created'
			and payload->>'reason' = 'copy_gone' and (payload->>'keeps')::int = 1)
	`, row.held.eventID, row.held.role, row.held.claim, issue).Scan(&ended, &noted, &owned); err != nil || ended != 1 || noted != 1 || owned != 1 {
		t.Fatalf("terminal claim/owner/note on %s: ended=%d noted=%d owned=%d, %v", issue, ended, noted, owned, err)
	}
}

// The terminal record of a copy that cannot be kept again takes its event's issue row, and the
// event's row under it, before it writes the expiry while copied projects act. Direct
// owner-issued SQL that holds the issue's row, with no advisory lock, makes it wait holding no
// expiry, the issue's move cascades through the event to that expiry and commits, and the record
// then commits too: one record and one note on the issue, behind the late publisher-hold lock.
// While copied projects do not act the record settles the expiry first and waits at its append
// holding it, as before, and the move, which cascades nowhere, commits.
func TestExpiryTerminalTakesTheIssueRowBeforeItsExpiry(t *testing.T) {
	for _, writing := range []bool{true, false} {
		for _, sourceFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("writing_%t/source_first_%t", writing, sourceFirst), func(t *testing.T) {
				ctx := testwait.Context(t)
				w := newExpiryClaimWorld(t, 1, writing)
				var source pgx.Tx
				if sourceFirst {
					source = expiryClaimSource(t, w.rig.database, "T-1")
				}
				row := expiryTerminalRow(t, w)
				finalHold, err := expiryTerminalSchedule(w, row, !writing, 0).run(t, source, func(deps Deps) error {
					return recordCannotKeep(ctx, deps, w.outbox.instance, row)
				})
				if records := undeliveredCount(t, w.rig.database, w.events[0].ID); err != nil || !finalHold || records != 1 {
					t.Fatalf("the terminal record: %v, late hold lock %t, %d records; want one record behind the lock", err, finalHold, records)
				}
				expiryTerminalEnded(t, w, row, "T-1")
			})
		}
	}
}

// The control takes the order away: the same holder transaction writing the expiry first and then
// ending the pair (endRoleDelivery), with nothing taken before, waits for the source's issue row
// at its append holding the expiry, and the issue's move cascades to that expiry: PostgreSQL
// breaks the cycle with one victim.
func TestExpiryTerminalExpiryBeforeIssueRowControl(t *testing.T) {
	for _, sourceFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("source_first_%t", sourceFirst), func(t *testing.T) {
			ctx := testwait.Context(t)
			w := newExpiryClaimWorld(t, 1, true)
			var source pgx.Tx
			if sourceFirst {
				source = expiryClaimSource(t, w.rig.database, "T-1")
			}
			row := expiryTerminalRow(t, w)
			held := row.held
			expiryTerminalSchedule(w, row, true, 1).run(t, source, func(deps Deps) error {
				return inHolderTransaction(ctx, deps, w.outbox.instance, func(tx pgx.Tx) ([]model.Event, error) {
					if _, err := tx.Exec(ctx, expiryCannotKeepQuery, held.eventID, held.role, held.attempt, held.claim, expiryUndelivered); err != nil {
						return nil, err
					}
					return oneEvent(endRoleDelivery(ctx, deps, tx, model.RoleUndeliveredEventPayload{
						EventID: held.eventID, Role: held.role, Keeps: held.attempt, KeptAt: held.keptAt, DroppedAt: held.droppedAt, Reason: row.reason,
					}))
				})
			})
		})
	}
}

// expiryAtTerminalNotice keeps w's one event until the notice of its maxRoleKeeps'th copy is
// stored and unread, each earlier notice recorded and its keep settled.
func expiryAtTerminalNotice(t *testing.T, w expiryClaimWorld) {
	t.Helper()
	ctx := testwait.Context(t)
	for keep := 1; keep < maxRoleKeeps; keep++ {
		if _, failed := w.outbox.keepExpiredCopiesAgain(ctx, unfenced{}); failed {
			t.Fatal("keep the real routed copy until its terminal notice")
		}
		expire(t, w.rig.client, w.role, newestCopyOf(t, w.rig, w.role, w.events[0].ID))
		if keep < maxRoleKeeps-1 {
			if _, failed := w.outbox.readKeptExpiries(ctx, unfenced{}); failed {
				t.Fatal("record the real routed copy's next expiry")
			}
		}
	}
	if records := undeliveredCount(t, w.rig.database, w.events[0].ID); records != 0 {
		t.Fatalf("the unread terminal notice already appended %d records", records)
	}
}

// The record of a terminal notice takes the event's issue row before it writes the bound's expiry
// or ends the pair while copied projects act. An earlier attempt is left owed, as a takeover's
// copy reaching the bound in the same read leaves it: the record waits for the source's issue row
// holding neither that row nor its own, and both commit. While copied projects do not act it ends
// the pair first and waits at its append holding the owed row, as before.
func TestExpiryTerminalNoticeTakesTheIssueRowBeforeItsPair(t *testing.T) {
	for _, writing := range []bool{true, false} {
		t.Run(fmt.Sprintf("writing_%t", writing), func(t *testing.T) {
			ctx := testwait.Context(t)
			w := newExpiryClaimWorld(t, 1, writing)
			expiryAtTerminalNotice(t, w)
			owed := maxRoleKeeps - 1
			if _, err := w.rig.database.Pool.Exec(ctx, `
				update outbox_role_copy_expiries set settled_at = null, outcome = null
				where event_id = $1 and role = $2 and keep_attempt = $3
			`, w.events[0].ID, w.role, owed); err != nil {
				t.Fatal(err)
			}
			schedule := issueRowSchedule{
				database: w.rig.database,
				deps:     w.outbox.deps,
				held:     `select from outbox_role_copy_expiries where event_id = $1 and role = $2 and keep_attempt = $3 for update nowait`,
				heldArgs: []any{w.events[0].ID, w.role, owed},
				retained: !writing,
			}
			finalHold, err := schedule.run(t, nil, func(deps Deps) error {
				w.outbox.deps = deps
				if _, failed := w.outbox.readKeptExpiries(ctx, unfenced{}); failed {
					return errors.New("the real terminal notice's record failed")
				}
				return nil
			})
			if records := undeliveredCount(t, w.rig.database, w.events[0].ID); err != nil || !finalHold || records != 1 {
				t.Fatalf("the terminal notice's record: %v, late hold lock %t, %d records; want one record behind the lock", err, finalHold, records)
			}
			rows := expiryRows(t, w.rig.database, w.events[0].ID, w.role)
			if len(rows) != maxRoleKeeps {
				t.Fatalf("the pair has %d expiries, want %d", len(rows), maxRoleKeeps)
			}
			for _, row := range rows {
				if row.attempt >= owed && (!row.settled || row.outcome == nil || *row.outcome != expiryUndelivered) {
					t.Fatalf("the terminal notice left an attempt it ends unsettled: %+v", row)
				}
			}
		})
	}
}

// keptDeliveryOrderWorld is one post on T-1 for a role, whose one queued attempt rides a kept copy
// of its delivery whose expiry notice is stored and unread, with project NEXT to move T-1 to.
type keptDeliveryOrderWorld struct {
	rig    *roleRig
	outbox *Outbox
	post   listenerwire.DispatchPost
	role   string
	notice bus.KeptCopyExpiry
	queued roleAttempt
}

func newKeptDeliveryOrderWorld(t *testing.T, kind keptDeliveryKind, writing bool) keptDeliveryOrderWorld {
	t.Helper()
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	if !writing {
		rig.database = storetest.OpenCopiesOff(t)
	}
	role := "kept-delivery-order-" + kind.post
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, kind.post, role)
	kept := keepDelivery(t, rig, role, post)
	queued := roleAttempt{
		attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	}
	seedRoleAttempts(t, rig.database, post, role, queued)
	outbox := holding(t, rig.deps())
	notice := expire(t, rig.client, role, kept)
	var gate bool
	if err := rig.database.Pool.QueryRow(ctx, `select public.dispatch_rule_project_writing()`).Scan(&gate); err != nil || gate != writing {
		t.Fatalf("copied projects act: %t, want %t (%v)", gate, writing, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('NEXT', 'Next', 'alice')`); err != nil {
		t.Fatal(err)
	}
	return keptDeliveryOrderWorld{rig: rig, outbox: outbox, post: post, role: role, notice: notice, queued: queued}
}

// schedule is the issue-row schedule of d's notice's record, held to the post's one attempt.
func (d keptDeliveryOrderWorld) schedule(retained bool, victims int) issueRowSchedule {
	table, column := deliveryTable(d.post)
	return issueRowSchedule{
		database: d.rig.database,
		deps:     d.outbox.deps,
		held:     `select from ` + table + ` where ` + column + ` = $1 for update nowait`,
		heldArgs: []any{d.post.ID},
		retained: retained,
		victims:  victims,
	}
}

// The record of a kept delivery's notice takes the post's issue row, and the post's row under it,
// before it records the copy's end or settles the attempts while copied projects act: it waits
// for a source that holds the issue's row holding no attempt, the issue's move cascades through
// the post to its attempt and commits, and the record then settles the attempt with one receipt
// on the issue. While copied projects do not act it settles the attempt first and waits at the
// receipt's append holding it, as before.
func TestKeptDeliveryTerminalTakesTheIssueRowBeforeItsAttempts(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, writing := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/writing_%t", kind.post, writing), func(t *testing.T) {
				ctx := testwait.Context(t)
				d := newKeptDeliveryOrderWorld(t, kind, writing)
				finalHold, err := d.schedule(!writing, 0).run(t, nil, func(deps Deps) error {
					d.outbox.deps = deps
					if _, failed := d.outbox.readKeptExpiries(ctx, unfenced{}); failed {
						return errors.New("the real kept delivery notice's record failed")
					}
					return nil
				})
				if err != nil || !finalHold {
					t.Fatalf("the kept delivery notice's record: %v, late hold lock %t", err, finalHold)
				}
				if got, want := roleAttempts(t, d.rig.database, d.post), []roleAttempt{expiredAttempt(d.queued)}; !slices.Equal(got, want) {
					t.Fatalf("the post's attempts are %+v, want %+v", got, want)
				}
				receipts := deliveryReceipts(t, d.rig.database, d.post)
				if len(receipts) != 1 || receipts[0].IssueKey == nil || *receipts[0].IssueKey != "T-1" {
					t.Fatalf("the record appended %+v, want one receipt on T-1", receipts)
				}
			})
		}
	}
}

// The control takes the order away: the same holder transaction settling the attempts with only
// the owner's advisory lock taken first (settleKeptDeliveryAttempts) waits for the source's issue
// row at the receipt's append holding the attempt, and the issue's move cascades through the
// post to that attempt: PostgreSQL breaks the cycle with one victim.
func TestKeptDeliveryAttemptsBeforeIssueRowControl(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			ctx := testwait.Context(t)
			d := newKeptDeliveryOrderWorld(t, kind, true)
			d.schedule(true, 1).run(t, nil, func(deps Deps) error {
				return inHolderTransaction(ctx, deps, d.outbox.instance, func(tx pgx.Tx) ([]model.Event, error) {
					attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, d.post, "role:"+d.role, d.notice.EventID)
					if err != nil || !held {
						return nil, errors.Join(err, errors.New("the control found no delivery of the post to the role"))
					}
					return settleKeptDeliveryAttempts(ctx, deps, tx, d.post, d.notice, attempts)
				})
			})
		})
	}
}

// expiryOwnerMoveWorld is expiryTerminalRow's world with a second issue, T-2, to move the event to,
// whose owner sequence starts past every sequence of T-1's events, so the event moved there and an
// append on T-2 take different sequences.
func expiryOwnerMoveWorld(t *testing.T) (expiryClaimWorld, cannotKeep) {
	t.Helper()
	w := newExpiryClaimWorld(t, 1, true)
	if _, err := w.rig.database.Pool.Exec(testwait.Context(t), `
		insert into issues (key, project_key, number, title, created_by, rank, last_seq)
		values ('T-2', 'TT', (select count(*) + 1 from issues), 'Other', '{"kind":"user","id":"alice"}', 'V',
			(select coalesce(max(seq), 0) + 100 from events where issue_key = 'T-1'))
	`); err != nil {
		t.Fatal(err)
	}
	return w, expiryTerminalRow(t, w)
}

// expiryEventMove is owner-issued SQL that moves w's event to issue T-2 and commits, cascading
// through the event to its expiry and note.
const expiryEventMove = `update events set issue_key = 'T-2' where id = $1`

func expiryOldOwnerLocksAvailable(t *testing.T, w expiryClaimWorld, want bool) {
	t.Helper()
	ctx := testwait.Context(t)
	probe := beginRecordHold(t, ctx, w.rig.database, "both locks of the old owner")
	defer probe.release()
	var advisory bool
	if err := probe.tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, hashtext($2::text))`,
		store.OwnerLockNamespace, store.IssueOwner("T-1").LockKey()).Scan(&advisory); err != nil || advisory != want {
		t.Fatalf("the old owner's advisory lock is available: %t, want %t (%v)", advisory, want, err)
	}
	_, err := probe.tx.Exec(ctx, `select from issues where key = 'T-1' for no key update nowait`)
	if want && err != nil || !want && expiryClaimSQLState(err) != "55P03" {
		t.Fatalf("the old owner's native row lock is available: %t, want %t (%v)", err == nil, want, err)
	}
}

// An owner move between the plain read and lock is retried with every stale lock released.
// The probe first rejects an old owner whose locks are deliberately retained, then acquires
// both of those same locks while the real record has rolled back its old savepoint and is
// paused before taking T-2. The record and note are appended on T-2.
func TestExpiryTerminalTakesTheOwnerItsEventMovedTo(t *testing.T) {
	ctx := testwait.Context(t)
	w, row := expiryOwnerMoveWorld(t)
	control := beginRecordHold(t, ctx, w.rig.database, "the deliberately retained old owner locks")
	if err := w.outbox.deps.Broker.LockAppendOwner(ctx, control.tx, model.Event{IssueKey: new("T-1")}); err != nil {
		t.Fatal(err)
	}
	expiryOldOwnerLocksAvailable(t, w, false)
	control.release()
	retry := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{}), issue: "T-2"}
	releaseRetry := sync.OnceFunc(func() { close(retry.release) })
	defer releaseRetry()
	gate := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{}), issue: "T-1", next: retry}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	deps := w.outbox.deps
	deps.Store = tracedStore(t, w.rig.database, gate)
	recorded := make(chan error, 1)
	go func() { recorded <- recordCannotKeep(ctx, deps, w.outbox.instance, row) }()
	testwait.Receive(t, "the terminal record locking the owner it read", gate.entered)
	if _, err := w.rig.database.Pool.Exec(ctx, expiryEventMove, row.held.eventID); err != nil {
		t.Fatalf("move the event before the record locks its owner: %v", err)
	}
	unblock()
	testwait.Receive(t, "the terminal record retrying on the new owner", retry.entered)
	expiryOldOwnerLocksAvailable(t, w, true)
	releaseRetry()
	if err := testwait.Receive(t, "the terminal record", recorded); err != nil {
		t.Fatal(err)
	}
	expiryTerminalEnded(t, w, row, "T-2")
}

// A move of the event attempted once the terminal record holds the event's owner waits for the
// record, which holds the event's row too: the record ends on T-1, the owner it held, and the move
// commits after it.
func TestExpiryTerminalHoldsItsEventsOwnerUntilItCommits(t *testing.T) {
	ctx := testwait.Context(t)
	w, row := expiryOwnerMoveWorld(t)
	gate := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{}), statement: expiryCannotKeepQuery}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	deps := w.outbox.deps
	deps.Store = tracedStore(t, w.rig.database, gate)
	recorded := make(chan error, 1)
	go func() { recorded <- recordCannotKeep(ctx, deps, w.outbox.instance, row) }()
	testwait.Receive(t, "the terminal record reaching its expiry with its owner held", gate.entered)
	mover := beginRecordHold(t, ctx, w.rig.database, "the owner-issued move of the event")
	moved := make(chan error, 1)
	go func() {
		_, err := mover.tx.Exec(ctx, expiryEventMove, row.held.eventID)
		if err == nil {
			err = mover.tx.Commit(ctx)
		}
		moved <- err
	}()
	expiryClaimWait(t, w.rig.database, mover.tx.Conn().PgConn().PID(), gate.pid.Load(), moved)
	unblock()
	if err := testwait.Receive(t, "the terminal record", recorded); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the move after the record", moved); err != nil {
		t.Fatal(err)
	}
	expiryTerminalEnded(t, w, row, "T-1")
}

// The control takes the event's row out of the record's locks: a transaction that holds T-1's
// lock and row, as the record's owner lock takes them, but not the event's row, lets the move of
// the event to T-2 commit, settles the expiry, and then appends on T-2, which it reads at its
// append: it waits for a source holding T-2's row while it holds the expiry, and T-2's move
// cascades through the event to that expiry, so PostgreSQL breaks the cycle with one victim.
func TestExpiryTerminalUnpinnedOwnerMoveControl(t *testing.T) {
	ctx := testwait.Context(t)
	w, row := expiryOwnerMoveWorld(t)
	held := row.held
	record := beginRecordHold(t, ctx, w.rig.database, "the unpinned terminal control")
	if mine, err := holdsPublisherHold(ctx, record.tx, w.outbox.instance); err != nil || !mine {
		t.Fatalf("the control did not start under its publisher hold: %t, %v", mine, err)
	}
	if err := w.outbox.deps.Broker.LockAppendOwner(ctx, record.tx, model.Event{IssueKey: new("T-1")}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.rig.database.Pool.Exec(ctx, expiryEventMove, held.eventID); err != nil {
		t.Fatalf("the move of an event whose row the control does not hold waited or failed: %v", err)
	}
	expiryClaimExec(t, record.tx, expiryCannotKeepQuery, held.eventID, held.role, held.attempt, held.claim, expiryUndelivered)
	source := expiryClaimSource(t, w.rig.database, "T-2")
	recorded := make(chan error, 1)
	go func() {
		_, err := endRoleDelivery(ctx, w.outbox.deps, record.tx, model.RoleUndeliveredEventPayload{
			EventID: held.eventID, Role: held.role, Keeps: held.attempt, KeptAt: held.keptAt, DroppedAt: held.droppedAt, Reason: row.reason,
		})
		if err == nil {
			err = record.tx.Commit(ctx)
		}
		recorded <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, source, record.tx.Conn().PgConn().PID(), recorded); early {
		t.Fatalf("the control's append did not wait for T-2's row: %v", err)
	}
	moved := make(chan error, 1)
	go func() { moved <- expiryClaimMove(ctx, source, "T-2", 1) }()
	recordErr := testwait.Receive(t, "the control's append", recorded)
	moveErr := testwait.Receive(t, "T-2's move", moved)
	victims := 0
	for _, failure := range []error{recordErr, moveErr} {
		if expiryClaimSQLState(failure) == "40P01" {
			victims++
		} else if failure != nil {
			t.Fatalf("the control failed outside its cycle: record=%v source=%v", recordErr, moveErr)
		}
	}
	if victims != 1 {
		t.Fatalf("the unpinned owner move produced %d deadlock victims, want 1: record=%v source=%v", victims, recordErr, moveErr)
	}
	t.Logf("unpinned owner move rejected: record=%v source=%v", recordErr, moveErr)
}

func expiryClaimGone(t *testing.T, w expiryClaimWorld, held expiredCopy) {
	t.Helper()
	if err := w.rig.client.JS().DeleteMsg(bus.Stream, held.sequence); err != nil {
		t.Fatalf("remove the genuinely expired kept copy: %v", err)
	}
	if _, exists, err := readExpiredCopy(testwait.Context(t), w.outbox.deps, held); err != nil || exists {
		t.Fatalf("the actual expiry reader did not select the terminal copy-gone branch: exists=%t, %v", exists, err)
	}
}

func TestExpiryClaimReleasesRowsBeforeItsPassLookupAndSend(t *testing.T) {
	ctx := testwait.Context(t)
	w := newExpiryClaimWorld(t, 2, true)
	gate := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{}), lookup: true}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	w.outbox.deps.Store = tracedStore(t, w.rig.database, gate)
	passed := make(chan [2]bool, 1)
	go func() {
		full, failed := w.outbox.keepExpiredCopiesAgain(ctx, unfenced{})
		passed <- [2]bool{full, failed}
	}()
	testwait.Receive(t, "the actual pass starting its post-claim project lookup", gate.entered)
	probe := beginRecordHold(t, ctx, w.rig.database, "every claim row before the actual pass lookup")
	expiryClaimExec(t, probe.tx, `select from outbox_role_copy_expiries for update nowait`)
	probe.release()
	source := expiryClaimSource(t, w.rig.database, "T-1")
	if err := expiryClaimMove(ctx, source, "T-1", 1); err != nil {
		t.Fatalf("the actual source cascade could not finish before the pass's follow-up lookup/send: %v", err)
	}
	unblock()
	if end := testwait.Receive(t, "the actual expiry lookup, send and settlement", passed); end != [2]bool{} {
		t.Fatalf("the two-copy pass returned full=%t failed=%t", end[0], end[1])
	}
	for _, event := range w.events {
		rows := expiryRows(t, w.rig.database, event.ID, w.role)
		if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryKept || rows[0].due != nil {
			t.Fatalf("the real keep was not settled for event %d: %+v", event.ID, rows)
		}
	}
	if lane := keptLane(t, w.rig.client, w.role); len(lane) != 4 {
		t.Fatalf("the actual pass stored %d kept copies, want the two originals and their two new keeps", len(lane))
	}
}

func TestExpiryClaimRetainedIntoTerminalWorkControl(t *testing.T) {
	ctx := testwait.Context(t)
	w := newExpiryClaimWorld(t, 1, true)
	retained := beginRecordHold(t, ctx, w.rig.database, "the claim incorrectly retained into terminal work")
	if mine, err := holdsPublisherHold(ctx, retained.tx, w.outbox.instance); err != nil || !mine {
		t.Fatalf("the retained-claim control did not start under its publisher hold: %t, %v", mine, err)
	}
	rows, err := retained.tx.Query(ctx, expiryClaimQuery, batchSize, fallbackClaim, publisherHold, w.outbox.instance, expiryUndelivered)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredCopy, error) {
		var held expiredCopy
		var sequence int64
		err := row.Scan(&held.eventID, &held.role, &held.attempt, &sequence, &held.dedupeKey,
			&held.keptAt, &held.droppedAt, &held.failures, &held.claim)
		held.sequence = uint64(sequence)
		return held, err
	})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("the retained control collected %d rows: %v", len(claimed), err)
	}
	expiryClaimGone(t, w, claimed[0])
	source := expiryClaimSource(t, w.rig.database, "T-1")
	moved := make(chan error, 1)
	go func() { moved <- expiryClaimMove(ctx, source, "T-1", 1) }()
	expiryClaimWait(t, w.rig.database, source.Conn().PgConn().PID(), retained.tx.Conn().PgConn().PID(), moved)
	recorded := make(chan error, 1)
	go func() {
		held := claimed[0]
		_, err := endRoleDelivery(ctx, w.outbox.deps, retained.tx, model.RoleUndeliveredEventPayload{
			EventID: held.eventID, Role: held.role, Keeps: held.attempt,
			KeptAt: held.keptAt, DroppedAt: held.droppedAt, Reason: model.RoleUndeliveredCopyGone,
		})
		if err == nil {
			var mine bool
			mine, err = lockPublisherHold(ctx, retained.tx, w.outbox.instance)
			if err == nil && !mine {
				err = errNotTheHolder
			}
		}
		if err == nil {
			err = retained.tx.Commit(ctx)
		} else {
			_ = retained.tx.Rollback(context.Background())
		}
		recorded <- err
	}()
	recordErr := testwait.Receive(t, "the retained claim's later owner append", recorded)
	moveErr := testwait.Receive(t, "the cascade blocked by the retained claim", moved)
	victims := 0
	for _, failure := range []error{recordErr, moveErr} {
		if expiryClaimSQLState(failure) == "40P01" {
			victims++
		} else if failure != nil {
			t.Fatalf("retained-claim control failed outside its cycle: record=%v source=%v", recordErr, moveErr)
		}
	}
	if victims != 1 {
		t.Fatalf("retaining the claim into later blocking work produced %d deadlock victims: record=%v source=%v", victims, recordErr, moveErr)
	}
	t.Logf("retained-claim fault rejected: record=%v source=%v", recordErr, moveErr)
}

func expiryClaimAwaitPrelock(t *testing.T, holder *recordHold, backend *backendPID, done <-chan error) {
	t.Helper()
	testwait.Until(t, "the ordinary writer queuing at its lowest full primary key", func() (string, bool) {
		select {
		case err := <-done:
			t.Fatalf("the ordinary writer completed before reaching its held first key: %v", err)
		default:
		}
		pid := backend.pid.Load()
		queued, err := storetest.QueuedBehind(testwait.Context(t), holder.tx, pid)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("writer backend %d queued: %t", pid, queued), queued
	})
}

func TestExpiryRecordConsumesItsFullPKPrelock(t *testing.T) {
	for _, writing := range []bool{true, false} {
		t.Run(fmt.Sprintf("writing_%t", writing), func(t *testing.T) {
			ctx := testwait.Context(t)
			w := newExpiryClaimWorld(t, 2, writing)
			claimed := expiryClaimRead(t, w)
			if len(claimed) != 2 {
				t.Fatalf("claimed %d rows, want two", len(claimed))
			}
			slices.SortFunc(claimed, func(a, b expiredCopy) int {
				if a.eventID < b.eventID {
					return 1
				}
				if a.eventID > b.eventID {
					return -1
				}
				return 0
			})
			backend := backendMatching("as o(event_id, role, keep_attempt, claim, outcome, retry_after, counted)")
			deps := w.outbox.deps
			deps.Store = tracedStore(t, w.rig.database, backendPIDTrace{backend})
			first := beginRecordHold(t, ctx, w.rig.database, "the first expiry-record key")
			expiryClaimExec(t, first.tx, `select from outbox_role_copy_expiries where event_id = $1 for update`, w.events[0].ID)
			done := make(chan error, 1)
			go func() {
				mine, err := recordExpiredCopies(ctx, deps, w.outbox.instance, []expiryRecord{
					{held: claimed[0], delay: time.Hour}, {held: claimed[1], delay: time.Hour},
				})
				if err == nil && !mine {
					err = errNotTheHolder
				}
				done <- err
			}()
			expiryClaimAwaitPrelock(t, first, backend, done)
			if writing {
				probe := beginRecordHold(t, ctx, w.rig.database, "the higher expiry key before its UPDATE")
				expiryClaimExec(t, probe.tx, `select from outbox_role_copy_expiries where event_id = $1 for update nowait`, w.events[1].ID)
				probe.release()
			}
			first.release()
			if err := testwait.Receive(t, "the ordinary expiry record", done); err != nil {
				t.Fatal(err)
			}
			for _, row := range claimed {
				records := expiryRows(t, w.rig.database, row.eventID, row.role)
				if len(records) != 1 || records[0].settled || records[0].due == nil || records[0].due.Equal(row.claim) {
					t.Fatalf("ordinary record did not release its exact claim with the requested backoff: %+v", records)
				}
			}
			if mine, err := recordExpiredCopies(ctx, deps, w.outbox.instance, []expiryRecord{{held: claimed[0], outcome: expirySkipped}}); err != nil || !mine {
				t.Fatalf("stale-token record: mine=%t, %v", mine, err)
			}
			if records := expiryRows(t, w.rig.database, claimed[0].eventID, w.role); records[0].settled {
				t.Fatal("an obsolete claim token settled the released row")
			}
		})
	}
}

func TestExpiryNoteWritersConsumeTheirFullPKPrelocks(t *testing.T) {
	for _, writing := range []bool{true, false} {
		for _, posted := range []bool{false, true} {
			t.Run(fmt.Sprintf("writing_%t/posted_%t", writing, posted), func(t *testing.T) {
				ctx := testwait.Context(t)
				w := newExpiryClaimWorld(t, 2, writing)
				claimed := expiryClaimRead(t, w)
				if len(claimed) != 2 {
					t.Fatalf("claimed %d rows, want two", len(claimed))
				}
				slices.SortFunc(claimed, func(a, b expiredCopy) int {
					if a.eventID < b.eventID {
						return 1
					}
					if a.eventID > b.eventID {
						return -1
					}
					return 0
				})
				for _, row := range claimed {
					expiryClaimGone(t, w, row)
					if err := recordCannotKeep(ctx, w.outbox.deps, w.outbox.instance,
						cannotKeep{held: row, reason: model.RoleUndeliveredCopyGone}); err != nil {
						t.Fatal(err)
					}
				}
				endWindows(t, w.rig.database, w.role)
				windows, err := dueUndeliveredWindows(ctx, w.outbox.deps, w.outbox.instance)
				if err != nil || len(windows) != 1 || len(windows[0].notes) != 2 {
					t.Fatalf("read the real terminal-note window: %+v, %v", windows, err)
				}
				window := windows[0]
				slices.Reverse(window.notes)
				backend := backendMatching("with locked as materialized")
				deps := w.outbox.deps
				deps.Store = tracedStore(t, w.rig.database, backendPIDTrace{backend})
				first := beginRecordHold(t, ctx, w.rig.database, "the lowest terminal-note key")
				expiryClaimExec(t, first.tx, `select from outbox_role_undelivered_notes where event_id = $1 for update`, w.events[0].ID)
				messageID := uuid.NewString()
				done := make(chan error, 1)
				go func() {
					if posted {
						done <- markUndeliveredWindowPosted(ctx, deps, w.outbox.instance, window, messageID)
					} else {
						done <- backOffUndeliveredWindow(ctx, deps, w.outbox.instance, window, time.Hour)
					}
				}()
				expiryClaimAwaitPrelock(t, first, backend, done)
				if writing {
					probe := beginRecordHold(t, ctx, w.rig.database, "the higher terminal-note key before UPDATE")
					expiryClaimExec(t, probe.tx, `select from outbox_role_undelivered_notes where event_id = $1 for update nowait`, w.events[1].ID)
					probe.release()
				}
				first.release()
				if err := testwait.Receive(t, "the ordinary terminal-note writer", done); err != nil {
					t.Fatal(err)
				}
				var changed int
				if err := w.rig.database.Pool.QueryRow(ctx, `
					select count(*) from outbox_role_undelivered_notes where role = $1
					  and case when $2 then posted_at is not null and message_id = $3::uuid and next_attempt_at is null
					           else posted_at is null and message_id is null and attempt_count = 1 and next_attempt_at > now() end
				`, w.role, posted, messageID).Scan(&changed); err != nil || changed != 2 {
					t.Fatalf("the note writer changed %d/2 intended rows with writing=%t: %v", changed, writing, err)
				}
			})
		}
	}
}

func TestExpiryTerminalEndConsumesItsFullPKPrelock(t *testing.T) {
	for _, writing := range []bool{true, false} {
		t.Run(fmt.Sprintf("writing_%t", writing), func(t *testing.T) {
			ctx := testwait.Context(t)
			w := newExpiryClaimWorld(t, 1, writing)
			expiryAtTerminalNotice(t, w)
			if _, err := w.rig.database.Pool.Exec(ctx, `
				update outbox_role_copy_expiries set settled_at = null, outcome = null
				where event_id = $1 and role = $2 and keep_attempt < $3
			`, w.events[0].ID, w.role, maxRoleKeeps); err != nil {
				t.Fatal(err)
			}
			backend := backendMatching("select exists (select 1 from outbox_role_copy_expiries where event_id = $1 and role = $2 and outcome = $3")
			deps := w.outbox.deps
			deps.Store = tracedStore(t, w.rig.database, backendPIDTrace{backend})
			var finalHold atomic.Bool
			deps.holdLocked = func() { finalHold.Store(true) }
			w.outbox.deps = deps
			first := beginRecordHold(t, ctx, w.rig.database, "the terminal pair's first keep attempt")
			expiryClaimExec(t, first.tx, `select from outbox_role_copy_expiries
				where event_id = $1 and role = $2 and keep_attempt = 1 for update`, w.events[0].ID, w.role)
			done := make(chan error, 1)
			go func() {
				full, failed := w.outbox.readKeptExpiries(ctx, unfenced{})
				if failed {
					done <- fmt.Errorf("the real terminal-notice transaction failed (full=%t)", full)
					return
				}
				done <- nil
			}()
			expiryClaimAwaitPrelock(t, first, backend, done)
			if writing {
				probe := beginRecordHold(t, ctx, w.rig.database, "the later attempt before the terminal UPDATE")
				expiryClaimExec(t, probe.tx, `select from outbox_role_copy_expiries
					where event_id = $1 and role = $2 and keep_attempt = 2 for update nowait`, w.events[0].ID, w.role)
				probe.release()
			}
			first.release()
			if err := testwait.Receive(t, "the terminal pair settlement and late publisher-hold check", done); err != nil {
				t.Fatal(err)
			}
			for _, row := range expiryRows(t, w.rig.database, w.events[0].ID, w.role) {
				if !row.settled || row.outcome == nil || *row.outcome != expiryUndelivered {
					t.Fatalf("terminal pair left an owed attempt: %+v", row)
				}
			}
			if !finalHold.Load() || undeliveredCount(t, w.rig.database, w.events[0].ID) != 1 {
				t.Fatal("the actual end/append/note transaction omitted its late hold check or append")
			}
		})
	}
}

// expiryWithoutOwnerLock rejects an owner-row acquisition even when that acquisition would fail
// without waiting, as it does for an artifact that has been linked to an issue.
func expiryWithoutOwnerLock(t *testing.T, database *store.Store, deps Deps, run func(context.Context, Deps) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	gate := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	deps.Store = tracedStore(t, database, gate)
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	select {
	case <-gate.entered:
		cancel()
		unblock()
		err := testwait.Receive(t, "the unwanted owner acquisition rolling back", done)
		t.Fatalf("an expiry operation with no record to append tried to acquire an owner row: %v", err)
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("the expiry operation did not return")
	}
}

func expiryNoOpSnapshot(t *testing.T, database *store.Store) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(jsonb_agg(to_jsonb(x) order by event_id, role, keep_attempt), '[]'::jsonb)::text
		from outbox_role_copy_expiries x
	`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// An unconditional native owner acquisition would fail on this artifact rather than returning
// the nil result the no-append operation owes.
func expiryRelinkedOwnerControl(t *testing.T, database *store.Store, deps Deps, document string) {
	t.Helper()
	control := beginRecordHold(t, testwait.Context(t), database, "the relinked artifact's native owner lock")
	err := deps.Broker.LockAppendOwner(testwait.Context(t), control.tx, model.Event{ArtifactID: new(document)})
	control.release()
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the relinked-artifact control returned %v, want the native owner lookup's no-row error", err)
	}
}

// Moving the owner lock ahead of these plain decisions would make a stale claim wait on the
// issue row, or fail to resolve an artifact that was linked to an issue, though no append is due.
// A sibling that carries the copy, or one that already ended the pair, still settles this row
// without appending another record.
func TestExpiryTerminalSkipsTheOwnerForClaimsThatAppendNothing(t *testing.T) {
	for _, state := range []string{"missing", "stale", "settled", "carried", "ended_pair"} {
		for _, owner := range []string{"held_issue", "relinked_artifact"} {
			t.Run(state+"/"+owner, func(t *testing.T) {
				ctx := testwait.Context(t)
				w := newExpiryClaimWorld(t, 1, true)
				row := expiryTerminalRow(t, w)
				switch state {
				case "missing":
					if _, err := w.rig.database.Pool.Exec(ctx, `delete from outbox_role_copy_expiries where event_id = $1`, row.held.eventID); err != nil {
						t.Fatal(err)
					}
				case "stale":
					if _, err := w.rig.database.Pool.Exec(ctx, `
						update outbox_role_copy_expiries set next_attempt_at = next_attempt_at + interval '1 second' where event_id = $1
					`, row.held.eventID); err != nil {
						t.Fatal(err)
					}
				case "settled":
					if _, err := w.rig.database.Pool.Exec(ctx, `
						update outbox_role_copy_expiries set settled_at = now(), outcome = 'kept' where event_id = $1
					`, row.held.eventID); err != nil {
						t.Fatal(err)
					}
				case "carried", "ended_pair":
					owedExpiry(t, w.rig.database, row.held.eventID, w.role, 2, 999999992, nil)
					if state == "ended_pair" {
						if _, err := w.rig.database.Pool.Exec(ctx, `
							update outbox_role_copy_expiries set settled_at = now(), outcome = 'undelivered'
							where event_id = $1 and keep_attempt = 2
						`, row.held.eventID); err != nil {
							t.Fatal(err)
						}
					}
				}
				if owner == "relinked_artifact" {
					document := seedDocument(t, w.rig.database, nil, "expiry-no-record", model.Actor{Kind: "user", ID: "alice"})
					if _, err := w.rig.database.Pool.Exec(ctx, `update events set issue_key = null, artifact_id = $2 where id = $1`, row.held.eventID, document); err != nil {
						t.Fatal(err)
					}
					if _, err := w.rig.database.Pool.Exec(ctx, `update artifacts set issue_key = 'T-1' where id = $1`, document); err != nil {
						t.Fatal(err)
					}
					expiryRelinkedOwnerControl(t, w.rig.database, w.outbox.deps, document)
				} else {
					expiryClaimSource(t, w.rig.database, "T-1")
				}
				before := expiryNoOpSnapshot(t, w.rig.database)
				expiryWithoutOwnerLock(t, w.rig.database, w.outbox.deps, func(ctx context.Context, deps Deps) error {
					return recordCannotKeep(ctx, deps, w.outbox.instance, row)
				})
				if state == "ended_pair" || state == "carried" {
					rows := expiryRows(t, w.rig.database, row.held.eventID, w.role)
					outcome := expiryUndelivered
					if state == "carried" {
						outcome = expiryCarried
					}
					if len(rows) != 2 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != outcome ||
						rows[0].due == nil || !rows[0].due.Equal(row.held.claim) {
						t.Fatalf("the %s operation did not settle the exact claim: %+v", state, rows)
					}
				} else if after := expiryNoOpSnapshot(t, w.rig.database); after != before {
					t.Fatalf("the stale operation changed the expiry rows, including their claims: %s -> %s", before, after)
				}
				var notes int
				if err := w.rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes`).Scan(&notes); err != nil || notes != 0 {
					t.Fatalf("the operation made %d notes: %v", notes, err)
				}
				if count := undeliveredCount(t, w.rig.database, row.held.eventID); count != 0 {
					t.Fatalf("the operation appended %d records", count)
				}
			})
		}
	}
}

// A missing event or one with no owner still ends the claim without acquiring an owner row or
// appending a record, even with the event's former issue row held by direct owner-issued SQL.
func TestExpiryTerminalWithNoEventOwnerAcquiresNoOwnerRow(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing_event_%t", missing), func(t *testing.T) {
			ctx := testwait.Context(t)
			w := newExpiryClaimWorld(t, 1, true)
			row := expiryTerminalRow(t, w)
			sql := `update events set issue_key = null where id = $1`
			if missing {
				sql = `delete from events where id = $1`
			}
			if _, err := w.rig.database.Pool.Exec(ctx, sql, row.held.eventID); err != nil {
				t.Fatal(err)
			}
			expiryClaimSource(t, w.rig.database, "T-1")
			expiryWithoutOwnerLock(t, w.rig.database, w.outbox.deps, func(ctx context.Context, deps Deps) error {
				return recordCannotKeep(ctx, deps, w.outbox.instance, row)
			})
			rows := expiryRows(t, w.rig.database, row.held.eventID, w.role)
			if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered ||
				rows[0].due == nil || !rows[0].due.Equal(row.held.claim) {
				t.Fatalf("the ownerless operation did not end its exact claim: %+v", rows)
			}
			var notes int
			if err := w.rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes`).Scan(&notes); err != nil || notes != 0 {
				t.Fatalf("the ownerless operation made %d notes: %v", notes, err)
			}
			if count := undeliveredCount(t, w.rig.database, row.held.eventID); count != 0 {
				t.Fatalf("the ownerless operation appended %d records", count)
			}
		})
	}
}

// With no eligible attempt the notice still records the copy's end where a delivery exists,
// but it appends no receipt. Taking the receipt's owner row anyway would wait on the held issue
// or fail on the relinked artifact.
func TestKeptDeliveryWithoutReceiptsSkipsTheOwnerRow(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, state := range []string{"no_attempts", "settled"} {
			owners := []string{"held_issue"}
			if kind.post == listenerwire.DispatchPostComment {
				owners = append(owners, "relinked_artifact")
			}
			for _, owner := range owners {
				t.Run(kind.post+"/"+state+"/"+owner, func(t *testing.T) {
					ctx := testwait.Context(t)
					d := newKeptDeliveryOrderWorld(t, kind, true)
					table, column := deliveryTable(d.post)
					sql := `delete from ` + table + ` where ` + column + ` = $1`
					if state == "settled" {
						sql = `update ` + table + ` set state = 'failed', error = 'already answered', envelope_id = null where ` + column + ` = $1`
					}
					if _, err := d.rig.database.Pool.Exec(ctx, sql, d.post.ID); err != nil {
						t.Fatal(err)
					}
					if owner == "relinked_artifact" {
						document := seedDocument(t, d.rig.database, nil, "delivery-no-receipt", model.Actor{Kind: "user", ID: "alice"})
						if _, err := d.rig.database.Pool.Exec(ctx, `update comments set issue_key = null, artifact_id = $2 where id = $1`, d.post.ID, document); err != nil {
							t.Fatal(err)
						}
						if _, err := d.rig.database.Pool.Exec(ctx, `update artifacts set issue_key = 'T-1' where id = $1`, document); err != nil {
							t.Fatal(err)
						}
						expiryRelinkedOwnerControl(t, d.rig.database, d.outbox.deps, document)
					} else {
						expiryClaimSource(t, d.rig.database, "T-1")
					}
					before := roleAttempts(t, d.rig.database, d.post)
					expiryWithoutOwnerLock(t, d.rig.database, d.outbox.deps, func(ctx context.Context, deps Deps) error {
						d.outbox.deps = deps
						if _, failed := d.outbox.readKeptExpiries(ctx, unfenced{}); failed {
							return errors.New("the notice with no receipt to append failed")
						}
						return nil
					})
					if after := roleAttempts(t, d.rig.database, d.post); !slices.Equal(after, before) {
						t.Fatalf("the operation changed attempts: before=%+v after=%+v", before, after)
					}
					if receipts := deliveryReceipts(t, d.rig.database, d.post); len(receipts) != 0 {
						t.Fatalf("the operation appended receipts: %+v", receipts)
					}
					want := 1
					if kind.post == listenerwire.DispatchPostComment && state == "no_attempts" {
						want = 0
					}
					if rows := keptDeliveryExpiryRows(t, d.rig.database); len(rows) != want {
						t.Fatalf("the notice recorded %d delivery ends, want %d: %+v", len(rows), want, rows)
					}
				})
			}
		}
	}
}

// The first unlocked eligibility read is not admission: a receipt can become due or cease to be
// due before the owner advisory lock. Only the reread under that lock decides whether the
// native owner row is needed. Removing that reread either locks an owner for no receipt or
// reaches the owner row holding the newly queued attempt.
func TestKeptDeliveryRechecksReceiptsUnderItsOwnerLock(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, pending := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/pending_after_admission_%t", kind.post, pending), func(t *testing.T) {
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				d := newKeptDeliveryOrderWorld(t, kind, true)
				table, column := deliveryTable(d.post)
				setPending := func(value bool) {
					t.Helper()
					state, failure, envelope := model.DeliveryStateFailed, columnValue("already answered"), columnValue(sqlNull)
					if value {
						state, failure, envelope = model.DeliveryStateQueued, columnValue(sqlNull), new(d.queued.envelope)
					}
					if _, err := d.rig.database.Pool.Exec(ctx, `update `+table+`
						set state = $2, error = $3, envelope_id = $4 where `+column+` = $1`,
						d.post.ID, state, failure, envelope); err != nil {
						t.Fatal(err)
					}
				}
				setPending(!pending)
				source := expiryClaimSource(t, d.rig.database, "T-1")
				native := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{})}
				releaseNative := sync.OnceFunc(func() { close(native.release) })
				admission := &expiryTerminalGate{
					entered: make(chan struct{}), release: make(chan struct{}),
					statement: store.OwnerLockStatement, next: native,
				}
				releaseAdmission := sync.OnceFunc(func() { close(admission.release) })
				deps := d.outbox.deps
				deps.Store = tracedStore(t, d.rig.database, admission)
				done := make(chan error, 1)
				completed := false
				defer func() {
					cancel()
					releaseAdmission()
					releaseNative()
					if !completed {
						testwait.Receive(t, "the receipt admission transaction rolling back", done)
					}
				}()
				go func() {
					done <- inHolderTransaction(ctx, deps, d.outbox.instance, func(tx pgx.Tx) ([]model.Event, error) {
						receipts, held, err := settleKeptDelivery(ctx, deps, tx, d.post, d.notice)
						if err == nil && !held {
							err = errors.New("the admission test lost the post's delivery")
						}
						return receipts, err
					})
				}()
				testwait.Receive(t, "the receipt transaction entering its advisory owner lock", admission.entered)
				setPending(pending)
				releaseAdmission()
				if pending {
					testwait.Receive(t, "the newly queued attempt requiring the native owner row", native.entered)
					releaseNative()
					if err, early := storetest.WaitForQueuedBehind(t, source, native.pid.Load(), done); early {
						completed = true
						t.Fatalf("the receipt did not wait for its owner's row: %v", err)
					}
					probe := beginRecordHold(t, ctx, d.rig.database, "the newly queued attempt before the native owner lock")
					expiryClaimExec(t, probe.tx, `select from `+table+` where `+column+` = $1 for update nowait`, d.post.ID)
					probe.release()
					if err := expiryClaimMove(ctx, source, "T-1", 1); err != nil {
						t.Fatal(err)
					}
				} else {
					select {
					case <-native.entered:
						t.Fatal("the receipt transaction acquired the native owner row after its attempt was answered")
					case err := <-done:
						completed = true
						if err != nil {
							t.Fatal(err)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				if !completed {
					err := testwait.Receive(t, "the admitted receipt transaction", done)
					completed = true
					if err != nil {
						t.Fatal(err)
					}
				}
				want := 0
				if pending {
					want = 1
				}
				if receipts := deliveryReceipts(t, d.rig.database, d.post); len(receipts) != want {
					t.Fatalf("the admission transaction appended %d receipts, want %d", len(receipts), want)
				}
			})
		}
	}
}

// expiryOwnerLookupWindow pauses the terminal transaction run on deps at its first native owner
// lookup, after its plain decision read, runs between in that window as direct owner-issued SQL,
// and answers whether the transaction took the publisher hold's late lock, and its error.
func expiryOwnerLookupWindow(t *testing.T, database *store.Store, deps Deps, run func(Deps) error, between func()) (bool, error) {
	t.Helper()
	gate := &expiryTerminalGate{entered: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	deps.Store = tracedStore(t, database, gate)
	var finalHold atomic.Bool
	deps.holdLocked = func() { finalHold.Store(true) }
	done := make(chan error, 1)
	go func() { done <- run(deps) }()
	testwait.Receive(t, "the terminal transaction reaching its native owner lookup", gate.entered)
	between()
	unblock()
	err := testwait.Receive(t, "the terminal transaction after its owner lookup", done)
	return finalHold.Load(), err
}

// An issue takes the event's document between the record's plain decision and its native owner
// lookup, which then finds no unlinked document to lock. The lookup's savepoint is rolled back
// and the decision read again. A claim settled in the same window appends nothing: the record
// answers nil behind its late hold lock and writes nothing, as the base's fenced update would.
// The control leaves the claim due: the record answers the lookup's no-row error, which its
// append would have met, and writes nothing.
func TestExpiryTerminalRedecidesAnOwnerItsDocumentLeft(t *testing.T) {
	for _, settled := range []bool{true, false} {
		t.Run(fmt.Sprintf("settled_in_window_%t", settled), func(t *testing.T) {
			ctx := testwait.Context(t)
			w := newExpiryClaimWorld(t, 1, true)
			row := expiryTerminalRow(t, w)
			document := seedDocument(t, w.rig.database, nil, "expiry-redecide", model.Actor{Kind: "user", ID: "alice"})
			if _, err := w.rig.database.Pool.Exec(ctx, `update events set issue_key = null, artifact_id = $2 where id = $1`, row.held.eventID, document); err != nil {
				t.Fatal(err)
			}
			var before string
			finalHold, err := expiryOwnerLookupWindow(t, w.rig.database, w.outbox.deps, func(deps Deps) error {
				return recordCannotKeep(ctx, deps, w.outbox.instance, row)
			}, func() {
				if settled {
					if _, err := w.rig.database.Pool.Exec(ctx, `
						update outbox_role_copy_expiries set settled_at = now(), outcome = 'kept' where event_id = $1
					`, row.held.eventID); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := w.rig.database.Pool.Exec(ctx, `update artifacts set issue_key = 'T-1' where id = $1`, document); err != nil {
					t.Fatal(err)
				}
				before = expiryNoOpSnapshot(t, w.rig.database)
			})
			if settled && (err != nil || !finalHold) {
				t.Fatalf("the record whose claim was settled in the window: %v, late hold lock %t; want nil behind the lock", err, finalHold)
			}
			if !settled && (!errors.Is(err, pgx.ErrNoRows) || finalHold) {
				t.Fatalf("the record still due: %v, late hold lock %t; want the owner lookup's no-row error and no commit", err, finalHold)
			}
			if after := expiryNoOpSnapshot(t, w.rig.database); after != before {
				t.Fatalf("the record changed the expiry rows: %s -> %s", before, after)
			}
			var notes int
			if err := w.rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes`).Scan(&notes); err != nil || notes != 0 {
				t.Fatalf("the record made %d notes: %v", notes, err)
			}
			if count := undeliveredCount(t, w.rig.database, row.held.eventID); count != 0 {
				t.Fatalf("the record appended %d records", count)
			}
		})
	}
}

// An issue takes the comment's document between the notice's eligibility check, made under the
// document's advisory lock, and its native owner lookup, which then finds no unlinked document.
// The lookup's savepoint is rolled back and the delivery read again. An attempt answered in the
// same window leaves nothing to settle: the notice records the copy's end with no receipt and
// commits behind its late hold lock, as before. The control leaves the attempt queued: the
// notice answers the lookup's no-row error, which its receipt's append would have met, and
// writes nothing.
func TestKeptDeliveryRedecidesAnOwnerItsDocumentLeft(t *testing.T) {
	kind := keptDeliveryKinds[slices.IndexFunc(keptDeliveryKinds, func(k keptDeliveryKind) bool {
		return k.post == listenerwire.DispatchPostComment
	})]
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("answered_in_window_%t", answered), func(t *testing.T) {
			ctx := testwait.Context(t)
			d := newKeptDeliveryOrderWorld(t, kind, true)
			document := seedDocument(t, d.rig.database, nil, "delivery-redecide", model.Actor{Kind: "user", ID: "alice"})
			if _, err := d.rig.database.Pool.Exec(ctx, `update comments set issue_key = null, artifact_id = $2 where id = $1`, d.post.ID, document); err != nil {
				t.Fatal(err)
			}
			var before []roleAttempt
			finalHold, err := expiryOwnerLookupWindow(t, d.rig.database, d.outbox.deps, func(deps Deps) error {
				return inHolderTransaction(ctx, deps, d.outbox.instance, func(tx pgx.Tx) ([]model.Event, error) {
					receipts, held, err := settleKeptDelivery(ctx, deps, tx, d.post, d.notice)
					if err == nil && !held {
						err = errors.New("the notice lost the post's delivery to the role")
					}
					return receipts, err
				})
			}, func() {
				if answered {
					if _, err := d.rig.database.Pool.Exec(ctx, `
						update comment_deliveries set state = 'failed', error = 'answered', envelope_id = null where comment_id = $1
					`, d.post.ID); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := d.rig.database.Pool.Exec(ctx, `update artifacts set issue_key = 'T-1' where id = $1`, document); err != nil {
					t.Fatal(err)
				}
				before = roleAttempts(t, d.rig.database, d.post)
			})
			ends := 0
			if answered {
				ends = 1
				if err != nil || !finalHold {
					t.Fatalf("the notice whose attempt was answered in the window: %v, late hold lock %t; want nil behind the lock", err, finalHold)
				}
			} else if !errors.Is(err, pgx.ErrNoRows) || finalHold {
				t.Fatalf("the notice still due a receipt: %v, late hold lock %t; want the owner lookup's no-row error and no commit", err, finalHold)
			}
			if after := roleAttempts(t, d.rig.database, d.post); !slices.Equal(after, before) {
				t.Fatalf("the notice changed the attempts: %+v -> %+v", before, after)
			}
			if receipts := deliveryReceipts(t, d.rig.database, d.post); len(receipts) != 0 {
				t.Fatalf("the notice appended receipts: %+v", receipts)
			}
			if rows := keptDeliveryExpiryRows(t, d.rig.database); len(rows) != ends {
				t.Fatalf("the notice recorded %d ends of the copy, want %d: %+v", len(rows), ends, rows)
			}
		})
	}
}
