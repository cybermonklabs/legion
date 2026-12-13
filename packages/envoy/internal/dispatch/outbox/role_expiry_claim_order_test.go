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

func expiryClaimSource(t *testing.T, w expiryClaimWorld) pgx.Tx {
	t.Helper()
	tx, err := w.rig.database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	expiryClaimExec(t, tx, `select from issues where key = 'T-1' for update`)
	var direct bool
	if err := tx.QueryRow(testwait.Context(t), `
		select current_setting('transaction_isolation') = 'read committed'
			and not exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory')
	`).Scan(&direct); err != nil || !direct {
		t.Fatalf("direct owner-issued source SQL acquired an advisory lock or changed isolation: %t, %v", direct, err)
	}
	return tx
}

func expiryClaimMove(ctx context.Context, tx pgx.Tx) error {
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `update issues set project_key = 'NEXT', number = 1 where key = 'T-1'`); err != nil {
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
					source = expiryClaimSource(t, w)
					go func() { moved <- expiryClaimMove(ctx, source) }()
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

type expiryTerminalGate struct {
	backendPIDTrace
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	lookup  bool
}

func (g *expiryTerminalGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.backendPIDTrace.TraceQueryStart(ctx, conn, data)
	if g.lookup && data.SQL == expiryPrivateProjectsQuery {
		g.once.Do(func() {
			close(g.entered)
			<-g.release
		})
	}
	return ctx
}

func (g *expiryTerminalGate) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	g.backendPIDTrace.TraceBatchStart(ctx, conn, data)
	if g.lookup {
		return ctx
	}
	for _, query := range data.Batch.QueuedQueries {
		if strings.Contains(query.SQL, "from issues where key = $1 for no key update") {
			g.once.Do(func() {
				close(g.entered)
				<-g.release
			})
			break
		}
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

func TestExpiryTerminalRecordAndIssueCascadeDependency(t *testing.T) {
	for _, writing := range []bool{true, false} {
		for _, sourceFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("writing_%t/source_first_%t", writing, sourceFirst), func(t *testing.T) {
				w := newExpiryClaimWorld(t, 1, writing)
				wantVictims := 0
				if writing {
					wantVictims = 1
				}
				expiryTerminalSourceDependency(t, w, sourceFirst, wantVictims)
			})
		}
	}
}

func expiryTerminalSourceDependency(t *testing.T, w expiryClaimWorld, sourceFirst bool, wantVictims int) {
	t.Helper()
	ctx := testwait.Context(t)
	terminal := backendMatching("update outbox_role_copy_expiries set settled_at = now(), outcome = $5")
	gate := &expiryTerminalGate{backendPIDTrace: backendPIDTrace{terminal}, entered: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(gate.release) })
	defer unblock()
	deps := w.outbox.deps
	deps.Store = tracedStore(t, w.rig.database, gate)
	var finalHold atomic.Bool
	deps.holdLocked = func() { finalHold.Store(true) }
	var source pgx.Tx
	if sourceFirst {
		source = expiryClaimSource(t, w)
	}
	claimed, err := claimExpiredCopies(ctx, deps, w.outbox.instance)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("standalone claim: %d rows, %v", len(claimed), err)
	}
	probe := beginRecordHold(t, ctx, w.rig.database, "the standalone claim's committed row")
	expiryClaimExec(t, probe.tx, `select from outbox_role_copy_expiries where event_id = $1 for update nowait`, w.events[0].ID)
	probe.release()
	expiryClaimGone(t, w, claimed[0])
	row := cannotKeep{held: claimed[0], reason: model.RoleUndeliveredCopyGone}
	recorded := make(chan error, 1)
	go func() { recorded <- recordCannotKeep(ctx, deps, w.outbox.instance, row) }()
	testwait.Receive(t, "the terminal transaction reaching its actual event-owner append", gate.entered)
	if source == nil {
		source = expiryClaimSource(t, w)
	}
	if finalHold.Load() {
		t.Fatal("the final publisher-hold lock ran before the terminal append acquired its owner row")
	}
	unblock()
	if err, early := storetest.WaitForQueuedBehind(t, source, terminal.pid.Load(), recorded); early {
		t.Fatalf("the terminal append did not wait for the source's actual issue row: %v", err)
	}
	var rowWait bool
	if err := source.QueryRow(ctx, `
		select $1 = any(pg_blocking_pids($2))
			and exists (select from pg_locks where pid = $2 and not granted and locktype in ('transactionid', 'tuple'))
			and not exists (select from pg_locks where pid = $2 and not granted and locktype = 'advisory')
	`, source.Conn().PgConn().PID(), terminal.pid.Load()).Scan(&rowWait); err != nil || !rowWait {
		t.Fatalf("the terminal wait was not the source-held issue row: %t, %v", rowWait, err)
	}
	retained := beginRecordHold(t, ctx, w.rig.database, "the expiry retained during the terminal issue-row wait")
	_, locked := retained.tx.Exec(ctx, `select from outbox_role_copy_expiries
		where event_id = $1 and role = $2 and keep_attempt = $3 for update nowait`,
		row.held.eventID, row.held.role, row.held.attempt)
	retained.release()
	if expiryClaimSQLState(locked) != "55P03" {
		t.Fatalf("the terminal owner-row waiter did not retain its exact expiry key: %v", locked)
	}
	t.Logf("terminal backend %d holds expiry (%d,%s,%d) and waits on source backend %d's issue row, not an advisory lock",
		terminal.pid.Load(), row.held.eventID, row.held.role, row.held.attempt, source.Conn().PgConn().PID())
	moved := make(chan error, 1)
	go func() { moved <- expiryClaimMove(ctx, source) }()
	recordErr := testwait.Receive(t, "the terminal transaction's actual completion", recorded)
	moveErr := testwait.Receive(t, "the owner-issued source UPDATE's actual completion", moved)
	victims := 0
	for _, failure := range []error{recordErr, moveErr} {
		if expiryClaimSQLState(failure) == "40P01" {
			victims++
		} else if failure != nil {
			t.Fatalf("the schedule failed for a reason other than its lock cycle: record=%v source=%v", recordErr, moveErr)
		}
	}
	if victims != wantVictims {
		t.Fatalf("terminal/source dependency produced %d deadlock victims, want %d: record=%v source=%v", victims, wantVictims, recordErr, moveErr)
	}
	t.Logf("standalone claim committed; direct issue-row source schedule: record=%v source=%v", recordErr, moveErr)
	if recordErr != nil {
		if err := recordCannotKeep(ctx, deps, w.outbox.instance, row); err != nil {
			t.Fatalf("finish the terminal record after the diagnostic victim: %v", err)
		}
	}
	if !finalHold.Load() || undeliveredCount(t, w.rig.database, w.events[0].ID) != 1 {
		t.Fatal("the successful terminal transaction did not append once and take its late publisher-hold lock")
	}
	var ended, noted, owned int
	if err := w.rig.database.Pool.QueryRow(ctx, `
		select (select count(*) from outbox_role_copy_expiries where event_id = $1 and role = $2
			and keep_attempt = 1 and next_attempt_at = $3 and outcome = 'undelivered' and settled_at is not null),
			(select count(*) from outbox_role_undelivered_notes where event_id = $1 and role = $2
			and issue_key = 'T-1' and keeps = 1 and reason = 'copy_gone'),
			(select count(*) from events where type = 'role.undelivered' and issue_key = 'T-1'
			and artifact_id is null and project_key is null and (payload->>'event_id')::bigint = $1
			and payload->>'role' = $2 and payload->>'event_type' = 'message.created'
			and payload->>'reason' = 'copy_gone' and (payload->>'keeps')::int = 1)
	`, row.held.eventID, row.held.role, row.held.claim).Scan(&ended, &noted, &owned); err != nil || ended != 1 || noted != 1 || owned != 1 {
		t.Fatalf("terminal claim/owner/note: ended=%d noted=%d owned=%d, %v", ended, noted, owned, err)
	}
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
	source := expiryClaimSource(t, w)
	if err := expiryClaimMove(ctx, source); err != nil {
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
	source := expiryClaimSource(t, w)
	moved := make(chan error, 1)
	go func() { moved <- expiryClaimMove(ctx, source) }()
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

