package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLiveFillRepairsVerifiedMessagesAndTheirCopiedEvents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	event := seedLiveNote(t, database)
	const message = "60606060-6060-4060-8060-606060606060"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"outbox"}', 'earlier summary')`, message)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'message.created', '{"kind":"system","id":"outbox"}', jsonb_build_object('id', $1::text), false, 2)`, message)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
	changeRow(t, database, `insert into messages (issue_key, author, body) values ('HOME-1', '{"kind":"user","id":"carol"}', 'ordinary positive control')`)
	var ordinaryBefore string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t where body = 'ordinary positive control'`).Scan(&ordinaryBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatal(err)
	}
	var role string
	var ids []int64
	if err := database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids from messages where id = $1`, message).Scan(&role, &ids); err != nil || role != "reviewer" || !slices.Equal(ids, []int64{event}) {
		t.Fatalf("filled identity role=%s ids=%v (%v)", role, ids, err)
	}
	for _, query := range []string{
		`select target_project_keys, case when target_owner_required then target_parties end from messages where id = '` + message + `'`,
		`select target_project_keys, case when target_owner_required then target_parties end from events where type = 'message.created'`,
	} {
		var projects, parties []string
		if err := database.Pool.QueryRow(ctx, query).Scan(&projects, &parties); err != nil || !slices.Equal(projects, []string{"HOME", "SOURCE"}) || !slices.Equal(parties, []string{"person:carol"}) {
			t.Fatalf("%s: projects=%v parties=%v (%v)", query, projects, parties, err)
		}
	}
	var ordinaryAfter string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t where body = 'ordinary positive control'`).Scan(&ordinaryAfter); err != nil || ordinaryAfter != ordinaryBefore {
		t.Fatalf("ordinary row changed across live fill (%v)\nbefore %s\nafter %s", err, ordinaryBefore, ordinaryAfter)
	}
}

func TestLiveFillDoesNotInventMarkerlessSummaryIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	ctx := context.Background()
	seedLiveNote(t, database)
	const summary = "90909090-9090-4090-8090-909090909090"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'unassociated summary')`, summary)
	changeRow(t, database, `insert into messages (issue_key, author, body)
		values ('HOME-1', '{"kind":"user","id":"carol"}', 'ordinary positive control')`)
	metadata := rowSecurityMetadataOf(t, "messages")
	check := func(stage string) {
		t.Helper()
		var absent, pending, complete bool
		if err := database.Pool.QueryRow(ctx, `select undelivered_role is null and undelivered_event_ids is null,
			target_project_keys is null, (`+metadata.Complete+`) is true from messages where id = $1`, summary).
			Scan(&absent, &pending, &complete); err != nil || !absent || !pending || complete {
			t.Errorf("%s: unresolved identity absent=%t pending=%t complete=%t (%v)", stage, absent, pending, complete, err)
		}
		for _, viewer := range []struct {
			open string
			want int
		}{{"true", 1}, {"false", 0}} {
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', 'carol', true),
					set_config('dispatch.viewer_open', $1, true), set_config('dispatch.viewer_sees', 'HOME', true)`, viewer.open); err != nil {
					return err
				}
				var hidden, ordinary int
				if err := tx.QueryRow(ctx, `select count(*) filter (where id = $1),
					count(*) filter (where body = 'ordinary positive control') from messages`, summary).Scan(&hidden, &ordinary); err != nil {
					return err
				}
				if hidden != viewer.want || ordinary != 1 {
					t.Errorf("%s: full=%s reads unresolved=%d ordinary=%d, want %d and 1", stage, viewer.open, hidden, ordinary, viewer.want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	check("inserted by an earlier build")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update messages set target_project_keys = '{}', copied_project_keys = '{}',
			target_owner_required = false, target_parties = '{}' where id = $1`, summary)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var staleComplete bool
	if err := database.Pool.QueryRow(ctx, `select (`+metadata.Complete+`) is true from messages where id = $1`, summary).
		Scan(&staleComplete); err != nil || staleComplete {
		t.Fatalf("pre-fill stored empty targets certified unresolved provenance: complete=%t (%v)", staleComplete, err)
	}
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", summary)
	}); err != nil {
		t.Fatal(err)
	}
	check("after fill and refresh")
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table messages add constraint unresolved_summary_complete check (`+metadata.Complete+`) not valid`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table messages validate constraint unresolved_summary_complete`)
		return err
	})
	var violation *pgconn.PgError
	if !errors.As(err, &violation) || violation.Code != "23514" {
		t.Fatalf("validated completeness accepted an unresolved summary: %v", err)
	}
}

func TestRefreshCopiedRowSecurityKeepsUnknownSourcePending(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	ctx := context.Background()
	const source = "70707070-7070-4070-8070-707070707070"
	const reply = "80808080-8080-4080-8080-808080808080"
	plant(t, database, "messages", map[string]any{"id": source, "target": "person:dave", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "unfilled source"})
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'copy of pending source', $2, 'source')`, reply, source)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", reply)
	}); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := database.Pool.QueryRow(ctx, `select target_project_keys is null and array_position(copied_project_keys, null) is not null
		from messages where id = $1`, reply).Scan(&pending); err != nil || !pending {
		t.Fatalf("unknown source became empty protection: pending=%t (%v)", pending, err)
	}
}

func TestUndeliveredIdentityFillTakesOwnerBeforeMessage(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	event := seedLiveNote(t, database)
	const message = "74747474-7474-4474-8474-747474747474"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary')`, message)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
	var fill keyFill
	for _, candidate := range liveRowSecurityKeyFills(nil) {
		if candidate.progress == "messages_undelivered_identities" {
			fill = candidate
		}
	}
	if fill.table == "" {
		t.Fatal("the live identity fill is absent")
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := LockOwner(ctx, holder, IssueOwner("HOME-1")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- database.fillTable(ctx, discardLog, RowSecurityClasses, fill)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		if done != nil {
			testwait.ReceiveInCleanup(t, "the identity fill to stop", done)
		}
	}()
	testwait.UntilBeforeAnswer(t, "the identity fill to wait on its owner", "the identity fill", done, func() (bool, bool) {
		var waiting bool
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks
			where locktype = 'advisory' and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if _, err := holder.Exec(ctx, `select id from messages where id = $1 for no key update nowait`, message); err != nil {
		t.Fatalf("identity fill locked its message before its owner: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the identity fill to finish", done); err != nil {
		t.Fatal(err)
	}
	done = nil
	var role string
	var ids []int64
	if err := database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids from messages where id = $1`, message).
		Scan(&role, &ids); err != nil || role != "reviewer" || !slices.Equal(ids, []int64{event}) {
		t.Fatalf("owner-guarded identity role=%q ids=%v (%v), want reviewer and its source", role, ids, err)
	}
	if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != 1 {
		t.Fatalf("identity fill progress %+v, want one committed repair and done", record)
	}
}

func TestAKeyFillBoundsEachStatementOfARunOfItsOwn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fillClock(t, database)
	seedContentProjects(t, database)
	plant(t, database, "handoffs", map[string]any{"issue_key": "KEYCASE-1", "phase": "first", "version": 1})
	slowFirstRun(t, database, "handoffs", "true")
	limit := keyFillDeadlockTimeout(t, database) / 2
	fill := keyFill{table: "handoffs", run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		tx = boundedTx{tx}
		if _, err := tx.Exec(ctx, `select pg_sleep($1)`, limit.Seconds()*2/5); err != nil {
			return 0, err
		}
		_, err := tx.Exec(ctx, `update handoffs set version = version where ctid >= $1::tid and ctid < $2::tid`, first, past)
		return 0, err
	}}
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
		t.Fatalf("the fill gave up, want the slow second statement cancelled before the transaction ends and a later try to finish: %v", err)
	}
	requireSlowFirstRun(t, database)
}

func TestALaterStatementOfAFillGetsWhatTheEarlierOnesLeft(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const keep = `select set_config('fill.limit', current_setting('statement_timeout'), true)`
	for name, send := range map[string]func(context.Context, pgx.Tx) error{
		"Exec": func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, keep)
			return err
		},
		"Query": func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, keep)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		},
		"QueryRow": func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, keep).Scan(nil) },
		"SendBatch": func(ctx context.Context, tx pgx.Tx) error {
			batch := &pgx.Batch{}
			batch.Queue(keep)
			return tx.SendBatch(ctx, batch).Close()
		},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local transaction_timeout = '20s'`); err != nil {
				return err
			}
			var limits [2]float64
			for index := range limits {
				if err := send(t.Context(), boundedTx{tx}); err != nil {
					return err
				}
				if err := tx.QueryRow(t.Context(), `select extract(epoch from current_setting('fill.limit')::interval)::float8 from pg_sleep(0.2)`).Scan(&limits[index]); err != nil {
					return err
				}
			}
			if limits[0] <= 0 || limits[0] > 18 || limits[1] <= 0 || limits[1] > limits[0]-0.1 {
				t.Errorf("%s: two statements 0.2s apart get %v seconds of 20, want at most 18 and then less", name, limits)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEachFillOfSeveralStatementsSendsNoneAfterItsTime(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	// PostgreSQL starts the timer at the first value and keeps it at the second, so the time is over and the connection stays.
	if _, err := tx.Exec(t.Context(), `set local transaction_timeout = '1h'; set local transaction_timeout = '1ms'`); err != nil {
		t.Fatal(err)
	}
	var several int
	for _, fill := range rowSecurityKeyFills() {
		if fill.run == nil {
			continue
		}
		several++
		if _, err := fill.run(t.Context(), tx, "(0,0)", "(1,0)"); !errors.Is(err, errKeyFillOutOfTime) {
			t.Errorf("%s answers %v when its transaction has no time left, want no statement sent", fill.progress, err)
		}
	}
	if several == 0 {
		t.Fatal("no fill sends several statements")
	}
}
