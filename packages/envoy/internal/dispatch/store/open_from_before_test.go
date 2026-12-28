package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldKeysStore is a store in which nothing is open: every key fill has ended and every key constraint is validated.
func heldKeysStore(t *testing.T, configure func(*pgxpool.Config)) *Store {
	t.Helper()
	db := openTestStoreWithPool(t, configure)
	if err := db.FillKeysInBackground(t.Context(), discardLog, clock.Real(), func(time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Fatal(err)
	}
	return db
}

func pastTheRequests(t *testing.T, db *Store, moment time.Time) {
	t.Helper()
	past := moment.Add(requestsFromBefore + openTransactionMargin)
	testwait.Until(t, "the database's clock to pass the last request from before", func() (time.Time, bool) {
		now := databaseNow(t, db.Pool)
		return now, now.After(past)
	})
}

func requireOpen(t *testing.T, db *Store, stage string, moment time.Time, project string, want ...OpenKind) map[OpenKind]StillOpen {
	t.Helper()
	open, err := db.OpenFromBefore(t.Context(), moment, project)
	if err != nil {
		t.Fatalf("%s: %v", stage, err)
	}
	named := make(map[OpenKind]StillOpen, len(open))
	for _, one := range open {
		if _, twice := named[one.Kind]; twice {
			t.Errorf("%s: %s is named twice", stage, one.Kind)
		}
		named[one.Kind] = one
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(named)); !slices.Equal(got, want) {
		t.Errorf("%s: open are %q, want %q", stage, got, want)
	}
	return named
}

func requireCounted(t *testing.T, stage string, open StillOpen, count int64, oldest *time.Time) {
	t.Helper()
	same := oldest == nil && open.Oldest == nil || oldest != nil && open.Oldest != nil && open.Oldest.Equal(*oldest)
	if open.Count != count || !same {
		t.Errorf("%s: %s counts %d, oldest %v, want %d, oldest %v", stage, open.Kind, open.Count, open.Oldest, count, oldest)
	}
}

func TestEachKindIsNamedUntilNothingOfItIsLeft(t *testing.T) {
	t.Parallel()
	db := heldKeysStore(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	changeRow(t, db, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	hidden := seedPartitionedProject(t, db, "MVHIDDEN", 0)
	moment := databaseNow(t, db.Pool).Add(-30 * time.Minute)
	before := moment.Add(-time.Minute)
	requireOpen(t, db, "with nothing open", moment, hidden.key)

	changeRow(t, db, `insert into session_tuple_marks (session_id, made_at) values ('agent-of-another-project', $1)`, before)
	named := requireOpen(t, db, "with the links of an agent marked", moment, hidden.key, OpenAgentLinks)
	requireCounted(t, "with the links of an agent marked", named[OpenAgentLinks], 1, &before)
	drainSessionTupleTest(t, db, "agent-of-another-project", 10)
	requireOpen(t, db, "with the links of the agent settled", moment, hidden.key)

	changeRow(t, db, `insert into pull_request_item_claim_marks (repo, number, created_at) values ('acme/unnamed', 1, $1), ('acme/unnamed', 2, $2)`, before, before.Add(-time.Hour))
	named = requireOpen(t, db, "with two pull requests marked", moment, hidden.key, OpenPullRequestIssues)
	earlier := before.Add(-time.Hour)
	requireCounted(t, "with two pull requests marked", named[OpenPullRequestIssues], 2, &earlier)
	if err := db.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	requireOpen(t, db, "with both pull requests settled", moment, hidden.key)

	changeRow(t, db, `insert into pull_request_item_claim_marks (repo, number, head_sha, own_unread, created_at) values ('acme/unnamed', 3, 'aaaa', true, $1)`, before)
	requireOpen(t, db, "with a pull request marked that has unread words", moment, hidden.key, OpenPullRequestIssues)
	if err := db.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	requireOpen(t, db, "with that mark settled and its words still unread", moment, hidden.key, OpenPullRequestWords)
	changeRow(t, db, `update pull_request_items set own_claims_unread = false where repo = 'acme/unnamed'`)
	changeRow(t, db, `select refresh_pull_request_item_claims('acme/unnamed', 3)`)
	requireOpen(t, db, "with those words read", moment, hidden.key)

	changeRow(t, db, `insert into pull_request_items (repo, number, item_claims_unread, item_claim_issue_keys, own_inputs, item_claims_gone_since, item_claims_retry_after) values
		('acme/unnamed', 4, true, '{MVHIDDEN-1}', null, null, null),
		('acme/unnamed', 5, true, '{}', null, null, null),
		('acme/unnamed', 6, true, '{MVHIDDEN-1}', '{"head_sha":"an earlier push"}', null, null),
		('acme/unnamed', 7, true, '{}', null, now(), now() + interval '15 minutes')`)
	for left := int64(4); left > 0; left-- {
		stage := fmt.Sprintf("with the words of %d pull requests unread", left)
		named = requireOpen(t, db, stage, moment, hidden.key, OpenPullRequestWords)
		requireCounted(t, stage, named[OpenPullRequestWords], left, nil)
		changeRow(t, db, `update pull_request_items set item_claims_unread = false where repo = 'acme/unnamed' and number = $1`, 8-left)
	}
	requireOpen(t, db, "with all words read", moment, hidden.key)

	for _, lacking := range []struct{ name, breaks, mends string }{
		{"a table without its policy", `alter policy dispatch_row_security on comments rename to another`, `alter policy another on comments rename to dispatch_row_security`},
		{"a key check that is missing", `alter table comments rename constraint comments_row_security_key_check to another`, `alter table comments rename constraint another to comments_row_security_key_check`},
		{"an unfinished key fill", `update key_fills set done_at = null where table_name = 'comments'`, `update key_fills set done_at = now() where table_name = 'comments'`},
	} {
		changeRow(t, db, lacking.breaks)
		named = requireOpen(t, db, "with "+lacking.name, moment, hidden.key, OpenRowRules)
		if refusal := named[OpenRowRules].Refusal; !errors.Is(refusal, ErrKeysNotHeld) || !strings.Contains(refusal.Error(), "comments") {
			t.Errorf("%s: the refusal is %v, want the one of the change to private, which names comments", lacking.name, refusal)
		}
		changeRow(t, db, lacking.mends)
		requireOpen(t, db, "after "+lacking.name, moment, hidden.key)
	}

	hidden.jobs(t)
	requireOpen(t, db, "with a search partition that holds no row", moment, hidden.key, OpenNames)
	requireOpen(t, db, "with that partition, asked for no project", moment, "")
	hidden.prepare(t, 1, "preparing")
	hidden.jobs(t)
	requireOpen(t, db, "with that partition dropped", moment, hidden.key)

	moved := seedPartitionedProject(t, db, "MVMOVED", 4)
	moved.jobs(t)
	requireOpen(t, db, "before the move of a project's vectors", moment, moved.key, OpenNames)
	moved.prepare(t, 1, "preparing")
	moved.jobs(t)
	if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); queued == 0 {
		t.Fatal("the move of the vectors queued no repair, so the next line shows nothing")
	}
	requireOpen(t, db, "with the repairs of moved vectors queued", moment, moved.key)
}

func TestAMessageAboutUndeliveredEventsIsNamedUntilItIsRepaired(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	keylesstest.DropConstraints(t, db.Pool)
	event := seedLiveNote(t, db)
	const message = "63636363-6363-4363-8363-636363636363"
	changeRow(t, db, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary awaiting its mark')`, message)
	changeRow(t, db, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
	moment := databaseNow(t, db.Pool).Add(-30 * time.Minute)
	stage := "with the message marked"
	named := requireOpen(t, db, stage, moment, "", OpenUndeliveredMessages, OpenRowRules)
	requireCounted(t, stage, named[OpenUndeliveredMessages], 1, nil)
	if taken, _, err := db.DrainUndeliveredMarks(t.Context()); err != nil || taken != 1 {
		t.Fatalf("the repair took %d marks (%v), want 1", taken, err)
	}
	requireOpen(t, db, "with the message repaired", moment, "", OpenRowRules)
}

func TestAMarkIsFromBeforeUntilTheLastRequestFromBeforeHasEnded(t *testing.T) {
	t.Parallel()
	db := heldKeysStore(t, func(*pgxpool.Config) {})
	moment := databaseNow(t, db.Pool).Add(-30 * time.Minute)
	for _, mark := range []struct {
		kind         OpenKind
		table, write string
	}{
		{OpenAgentLinks, "session_tuple_marks", `insert into session_tuple_marks (session_id, made_at) values ('agent', $1)`},
		{OpenPullRequestIssues, "pull_request_item_claim_marks", `insert into pull_request_item_claim_marks (repo, number, created_at) values ('acme/unnamed', 1, $1)`},
	} {
		during := moment.Add(9 * time.Minute)
		changeRow(t, db, mark.write, during)
		stage := "nine minutes after the moment"
		requireCounted(t, stage, requireOpen(t, db, stage, moment, "", mark.kind)[mark.kind], 1, &during)
		changeRow(t, db, `delete from `+mark.table)
		changeRow(t, db, mark.write, moment.Add(12*time.Minute))
		requireOpen(t, db, "twelve minutes after the moment", moment, "")
		changeRow(t, db, `delete from `+mark.table)
	}

	now := databaseNow(t, db.Pool)
	for _, asked := range []struct {
		stage  string
		moment time.Time
		want   []OpenKind
	}{
		{"asked at the moment", now, []OpenKind{OpenRequests}},
		{"asked nine minutes after it", now.Add(-9 * time.Minute), []OpenKind{OpenRequests}},
		{"asked twelve minutes after it", now.Add(-12 * time.Minute), nil},
	} {
		named := requireOpen(t, db, asked.stage, asked.moment, "", asked.want...)
		if len(asked.want) == 0 {
			continue
		}
		if until := named[OpenRequests].Until; until == nil || !until.Equal(asked.moment.Add(11*time.Minute)) {
			t.Errorf("%s: the requests can run until %v, want 11 minutes after the moment %s", asked.stage, until, asked.moment)
		}
	}
}

// commitAfterTheFirstRead commits once the first statement that reads transactions or marks has ended.
type commitAfterTheFirstRead struct{ commit func() }

type firstRead struct{}

func (c *commitAfterTheFirstRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.commit != nil && (strings.Contains(data.SQL, "pg_stat_activity") || strings.Contains(data.SQL, "session_tuple_marks")) {
		return context.WithValue(ctx, firstRead{}, true)
	}
	return ctx
}

func (c *commitAfterTheFirstRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if commit := c.commit; commit != nil && ctx.Value(firstRead{}) != nil {
		c.commit = nil
		commit()
	}
}

func TestNoAnswerMissesAMarkThatATransactionFromBeforeStillWrites(t *testing.T) {
	t.Parallel()
	between := &commitAfterTheFirstRead{}
	db := heldKeysStore(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = between })
	ctx := t.Context()
	for _, mark := range []struct {
		kind         OpenKind
		table, write string
		dated        bool
	}{
		{OpenAgentLinks, "session_tuple_marks", `insert into session_tuple_marks (session_id) values ('agent')`, true},
		{OpenPullRequestIssues, "pull_request_item_claim_marks", `insert into pull_request_item_claim_marks (repo, number) values ('acme/unnamed', 1)`, true},
		{OpenUndeliveredMessages, "live_undelivered_marks_owed", `insert into live_undelivered_marks_owed (message_id) values (gen_random_uuid())`, false},
	} {
		t.Run(string(mark.kind), func(t *testing.T) {
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
			var began time.Time
			if err := writer.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
				t.Fatal(err)
			}
			moment := began.Add(-requestsFromBefore)
			pastTheRequests(t, db, moment)
			stage := "with a transaction open that has written nothing"
			requireCounted(t, stage, requireOpen(t, db, stage, moment, "", OpenTransactions)[OpenTransactions], 1, &began)
			if _, err := writer.Exec(ctx, mark.write); err != nil {
				t.Fatal(err)
			}
			stage = "with its mark written and not committed"
			requireCounted(t, stage, requireOpen(t, db, stage, moment, "", OpenTransactions)[OpenTransactions], 1, &began)
			var committed error
			between.commit = func() { committed = writer.Commit(ctx) }
			requireOpen(t, db, "with its commit between the reads", moment, "", OpenTransactions, mark.kind)
			if between.commit != nil || committed != nil {
				t.Fatalf("the writer did not commit between the reads: %v", committed)
			}
			stage = "after its commit"
			oldest := &began
			if !mark.dated {
				oldest = nil
			}
			requireCounted(t, stage, requireOpen(t, db, stage, moment, "", mark.kind)[mark.kind], 1, oldest)
			changeRow(t, db, `delete from `+mark.table)
			requireOpen(t, db, "with the mark settled", moment, "")
		})
	}
}

// loginOf makes a login of this test and gives it what grants says of %[1]s. The owner may be no superuser, so it takes
// the login's place to drop what the login owns, and it inherits nothing: a right of the dump login would be its own.
func loginOf(t *testing.T, db *Store, kind string, grants ...string) *Store {
	t.Helper()
	name, password := "open_from_before_"+kind+"_"+uuid.NewString()[:8], uuid.NewString()
	changeRow(t, db, fmt.Sprintf(`create role %[1]s login nosuperuser nobypassrls password '%[2]s';
		grant %[1]s to current_user with set true, inherit false`, name, password))
	t.Cleanup(func() {
		changeRow(t, db, fmt.Sprintf(`set local role %[1]s; drop owned by %[1]s cascade`, name))
		changeRow(t, db, fmt.Sprintf(`revoke all on all tables in schema public from %[1]s; revoke all on schema public from %[1]s; drop role %[1]s`, name))
	})
	for _, grant := range grants {
		changeRow(t, db, fmt.Sprintf(grant, name))
	}
	return storeWithPool(t, db.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = name, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
}

func hold(t *testing.T, db *Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `select 1`); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestWhichOpenTransactionsAreNamed(t *testing.T) {
	t.Parallel()
	db := heldKeysStore(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	changeRow(t, db, `do $$ begin
		if to_regrole('`+readRole+`') is null then create role `+readRole+` nologin nobypassrls; end if;
		if to_regrole('`+readDumpRole+`') is null then create role `+readDumpRole+` nologin nobypassrls; end if;
	exception when duplicate_object or unique_violation then null; end $$`)
	end := func(tx pgx.Tx) {
		t.Helper()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	idle := loginOf(t, db, "idle")
	if err := idle.Pool.QueryRow(ctx, `select 1`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	dump := hold(t, loginOf(t, db, "dump", `grant `+readDumpRole+` to %[1]s`))
	reader := hold(t, loginOf(t, db, "reader", `grant `+readRole+` to %[1]s`))
	writer := loginOf(t, db, "writer")
	moment := databaseNow(t, db.Pool).Add(-requestsFromBefore)
	pastTheRequests(t, db, moment)
	stage := "with a dump, a session of the read login and an idle session"
	requireCounted(t, stage, requireOpen(t, db, stage, moment, "", OpenTransactions)[OpenTransactions], 1, startOf(t, db, reader))
	end(reader)
	requireOpen(t, db, "with a dump and an idle session", moment, "")
	end(dump)

	after := hold(t, writer)
	requireOpen(t, db, "with a transaction that began after the last request from before", moment, "")
	end(after)

	hiding := loginOf(t, db, "observer", `grant create on schema public to %[1]s;
		alter table session_tuple_marks owner to %[1]s;
		alter table pull_request_item_claim_marks owner to %[1]s;
		alter table live_undelivered_marks_owed owner to %[1]s;
		alter table pull_request_items owner to %[1]s;
		alter table key_fills owner to %[1]s`)
	requireOpen(t, hiding, "asked by a login that reads the start of no other login's transaction", moment, "")
	unreadable := hold(t, writer)
	stage = "with a transaction whose start is hidden from that login"
	requireCounted(t, stage, requireOpen(t, hiding, stage, moment, "", OpenTransactions)[OpenTransactions], 1, nil)
	end(unreadable)
	requireOpen(t, hiding, "with that transaction ended", moment, "")
}

func startOf(t *testing.T, db *Store, tx pgx.Tx) *time.Time {
	t.Helper()
	var start *time.Time
	if err := db.Pool.QueryRow(t.Context(), `select xact_start from pg_stat_activity where pid = $1`, tx.Conn().PgConn().PID()).Scan(&start); err != nil || start == nil {
		t.Fatalf("read the start of a transaction: %v (%v)", start, err)
	}
	return start
}

func TestAPreparedTransactionIsNamedUntilItEnds(t *testing.T) {
	t.Parallel()
	db := heldKeysStore(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	var most int
	if err := db.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::integer`).Scan(&most); err != nil {
		t.Fatal(err)
	}
	if most == 0 {
		t.Skip("Postgres has prepared transactions disabled")
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	gid := "open_from_before_" + uuid.NewString()
	for _, statement := range []string{
		`insert into session_tuple_marks (session_id) values ('agent')`,
		`prepare transaction '` + gid + `'`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	prepared := true
	t.Cleanup(func() {
		if prepared {
			changeRow(t, db, `rollback prepared '`+gid+`'`)
		}
	})
	moment := databaseNow(t, db.Pool).Add(-30 * time.Minute)
	stage := "with a prepared transaction"
	requireCounted(t, stage, requireOpen(t, db, stage, moment, "", OpenTransactions)[OpenTransactions], 1, nil)
	changeRow(t, db, `rollback prepared '`+gid+`'`)
	prepared = false
	requireOpen(t, db, "with that transaction ended", moment, "")
}

func TestAConcurrentIndexBuildIsNotNamed(t *testing.T) {
	t.Parallel()
	db := heldKeysStore(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	changeRow(t, db, `create table public.built_beside (id integer)`)
	phase := func() (phase string) {
		if err := db.Pool.QueryRow(ctx, `select coalesce((select phase from pg_stat_progress_create_index where relid = 'public.built_beside'::regclass), 'none')`).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		return phase
	}
	write := func() pgx.Tx {
		tx := hold(t, db)
		if _, err := tx.Exec(ctx, `insert into public.built_beside values (1)`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	first := write()
	built := make(chan error, 1)
	go func() {
		_, err := db.Pool.Exec(ctx, `create index concurrently built_beside_id on public.built_beside (id)`)
		built <- err
	}()
	reach := func(want string) {
		t.Helper()
		testwait.Until(t, "the index build to be "+want, func() (string, bool) {
			at := phase()
			return at, at == want
		})
	}
	reach("waiting for writers before build")
	moment := databaseNow(t, db.Pool).Add(-requestsFromBefore)
	pastTheRequests(t, db, moment)
	second := write()
	if err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	reach("waiting for writers before validation")
	requireOpen(t, db, "with an index build from before that waits", moment, "")
	if err := second.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-built; err != nil {
		t.Fatal(err)
	}
}

func TestOnlyALoginThatSeesEveryMarkGetsAnAnswer(t *testing.T) {
	t.Parallel()
	db := heldKeysStore(t, func(*pgxpool.Config) {})
	moment := databaseNow(t, db.Pool).Add(-30 * time.Minute)
	changeRow(t, db, `insert into session_tuple_marks (session_id, made_at) values ('agent', $1)`, moment)
	other := loginOf(t, db, "other", `grant select on all tables in schema public to %[1]s`)
	if open, err := other.OpenFromBefore(t.Context(), moment, ""); !errors.Is(err, ErrOpenHidden) {
		t.Errorf("a login under row security got %v (%v), want ErrOpenHidden", open, err)
	}
	pool, err := OpenRequestPoolForTest(t.Context(), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	requests := &Store{Pool: pool}
	requireOpen(t, requests, "asked through the pool of requests", moment, "", OpenAgentLinks)
}
