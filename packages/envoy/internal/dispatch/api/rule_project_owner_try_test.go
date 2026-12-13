package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	ruleProjectSourceInventories["the_share_hold_makes_the_owner_try_lock_skip"] = testOwnerTryLookupSkip
}

const ownerTryAdvisorySQL = `select locked_key, legacy_fleet from public.owner_lock('try', $1, $2::text[], $3, $4) as owner_lock`
const ownerTryIssueRowsSQL = `select key from issues where key = any($1::text[]) order by key collate "C" for no key update skip locked`

func ownerTrySQL(sql string) string { return strings.Join(strings.Fields(strings.ToLower(sql)), " ") }

type ownerTryTraceRow struct {
	phase, sql string
	args       []any
	pid        uint32
	rows       int64
	err        error
}

type ownerTryQueryKey struct{}

type ownerTryTrace struct {
	mu   sync.Mutex
	rows []ownerTryTraceRow
}

func (trace *ownerTryTrace) add(row ownerTryTraceRow) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.rows = append(trace.rows, row)
}

func (trace *ownerTryTrace) drain() []ownerTryTraceRow {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	rows := trace.rows
	trace.rows = nil
	return rows
}

func (*ownerTryTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, ownerTryQueryKey{}, ownerTryTraceRow{
		phase: "query", sql: ownerTrySQL(data.SQL), args: slices.Clone(data.Args), pid: conn.PgConn().PID(),
	})
}

func (trace *ownerTryTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	row, _ := ctx.Value(ownerTryQueryKey{}).(ownerTryTraceRow)
	row.rows, row.err = data.CommandTag.RowsAffected(), data.Err
	trace.add(row)
}

func (trace *ownerTryTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		trace.add(ownerTryTraceRow{phase: "queued", sql: ownerTrySQL(query.SQL), args: slices.Clone(query.Arguments), pid: conn.PgConn().PID()})
	}
	return ctx
}

func (trace *ownerTryTrace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.add(ownerTryTraceRow{phase: "batch", sql: ownerTrySQL(data.SQL), args: slices.Clone(data.Args), pid: conn.PgConn().PID(), rows: data.CommandTag.RowsAffected(), err: data.Err})
}

func (trace *ownerTryTrace) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.add(ownerTryTraceRow{phase: "closed", pid: conn.PgConn().PID(), err: data.Err})
}

func requireOwnerTrySession(t *testing.T, tx pgx.Tx, level pgx.TxIsoLevel) uint32 {
	t.Helper()
	var role, person, session, credential, isolation string
	var system bool
	if err := tx.QueryRow(t.Context(), `select current_setting('role'), current_user = session_user,
		coalesce(current_setting('dispatch.viewer_person', true), ''),
		coalesce(current_setting('dispatch.viewer_session', true), ''),
		coalesce(current_setting('dispatch.viewer_credential', true), ''), current_setting('transaction_isolation')`).
		Scan(&role, &system, &person, &session, &credential, &isolation); err != nil {
		t.Fatal(err)
	}
	if role != "none" || !system || person != "" || session != "" || credential != "" || isolation != string(level) {
		t.Fatalf("owner-system transaction: role=%q system=%t person=%q session=%q credential=%q isolation=%q, want no viewer at %s", role, system, person, session, credential, isolation, level)
	}
	return tx.Conn().PgConn().PID()
}

func requireOwnerTryLegacy(t *testing.T, tx pgx.Tx, head bool) {
	t.Helper()
	var legacy bool
	if head {
		var writing, reading bool
		if err := tx.QueryRow(t.Context(), `select public.owner_lock_fleet_read($1, $2), m.writing, r.reading
			from public.rule_project_earlier_mark m cross join public.rule_project_reading r
			where m.singleton and r.singleton`, store.OwnerLockLegacyWindow.Seconds(), store.OwnerLockMarkWindow.Seconds()).
			Scan(&legacy, &writing, &reading); err != nil {
			t.Fatal(err)
		}
		if !legacy || !writing || !reading {
			t.Fatalf("independent modes: owner legacy=%t, copy writing=%t reading=%t, want all true", legacy, writing, reading)
		}
	} else if err := tx.QueryRow(t.Context(), `select public.owner_lock_fleet_read($1, $2)`,
		store.OwnerLockLegacyWindow.Seconds(), store.OwnerLockMarkWindow.Seconds()).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if !legacy {
		t.Fatal("the actual owner-lock fleet read did not select its legacy row branch")
	}
}

func requireOwnerTryRowProbe(t *testing.T, database *store.Store, owner store.Owner, mode, want string) {
	t.Helper()
	result, err := database.Pool.Exec(t.Context(), `select key from issues where key = $1 for `+mode+` nowait`, owner.Key)
	if got := copiedProjectSQLState(err); got != want || (err != nil && got == "") || (err == nil && result.RowsAffected() != 1) {
		t.Fatalf("%s FOR %s NOWAIT: state=%q rows=%d err=%v, want state=%q", owner.LockKey(), mode, got, result.RowsAffected(), err, want)
	}
}

func requireOwnerTryLocks(t *testing.T, database *store.Store, pid uint32, owner store.Owner, want int) {
	t.Helper()
	var exclusive, gate int
	if err := database.Pool.QueryRow(t.Context(), `select
		count(*) filter (where classid = ($2::bigint & 4294967295)::oid
			and objid = (hashtext($3)::bigint & 4294967295)::oid and mode = 'ExclusiveLock' and granted),
		count(*) filter (where classid = ($4::bigint & 4294967295)::oid and objid = $5::oid)
		from pg_locks where pid = $1 and locktype = 'advisory' and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())`,
		pid, int64(store.OwnerLockNamespace), owner.LockKey(), int64(store.OwnerLockGateNamespace), store.OwnerLockGateKey).
		Scan(&exclusive, &gate); err != nil {
		t.Fatal(err)
	}
	if exclusive != want || gate != 0 {
		t.Fatalf("backend %d's %s resources: exclusive owner locks=%d gate locks=%d, want %d/0", pid, owner.LockKey(), exclusive, gate, want)
	}
}

func requireOwnerTryFallback(t *testing.T, rows []ownerTryTraceRow, pid uint32, owner store.Owner, wantRows int64) {
	t.Helper()
	if len(rows) != 4 {
		t.Fatalf("actual TryLockOwners sends/results = %+v, want its advisory query, queued row fallback, row result and batch close", rows)
	}
	for index, phase := range []string{"query", "queued", "batch", "closed"} {
		if rows[index].phase != phase || rows[index].pid != pid || rows[index].err != nil {
			t.Fatalf("TryLockOwners event %d = %+v, want successful %s on backend %d", index, rows[index], phase, pid)
		}
	}
	advisory := rows[0]
	if advisory.sql != ownerTrySQL(ownerTryAdvisorySQL) || advisory.rows != 1 || len(advisory.args) != 4 ||
		advisory.args[0] != store.OwnerLockNamespace || advisory.args[2] != store.OwnerLockLegacyWindow.Seconds() || advisory.args[3] != store.OwnerLockMarkWindow.Seconds() {
		t.Fatalf("actual owner advisory try = %+v", advisory)
	}
	keys, ok := advisory.args[1].([]string)
	if !ok || !slices.Equal(keys, []string{owner.LockKey()}) {
		t.Fatalf("actual owner advisory identities = %#v, want only %s", advisory.args[1], owner.LockKey())
	}
	for _, row := range rows[1:3] {
		if row.sql != ownerTrySQL(ownerTryIssueRowsSQL) || len(row.args) != 1 {
			t.Fatalf("actual legacy row fallback = %+v, want the issue's FOR NO KEY UPDATE SKIP LOCKED", row)
		}
		keys, ok := row.args[0].([]string)
		if !ok || !slices.Equal(keys, []string{owner.Key}) {
			t.Fatalf("actual legacy row identities = %#v, want only %s", row.args[0], owner.Key)
		}
	}
	if rows[2].rows != wantRows {
		t.Fatalf("actual legacy row fallback returned %d rows, want %d", rows[2].rows, wantRows)
	}
}

func testOwnerTryLookupSkip(t *testing.T, inventory *ruleProjectInventory) {
	if len(inventory.childTriggers("user_issue_state", []string{"rule_project"})) == 0 {
		t.Fatal("the head has no actual user_issue_state P4 lookup trigger")
	}
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.ReadCommitted} {
		t.Run(string(level), func(t *testing.T) {
			for _, head := range []bool{false, true} {
				t.Run(fmt.Sprintf("head=%t", head), func(t *testing.T) {
					driveOwnerTryLookupSkip(t, level, head)
				})
			}
		})
	}
}

func driveOwnerTryLookupSkip(t *testing.T, level pgx.TxIsoLevel, head bool) {
	var database *store.Store
	if head {
		database = storetest.Open(t)
	} else {
		database = openRuleProjectBase(t)
		if got := copiedProjectValue(t, database.Pool, `select to_regprocedure('public.dispatch_rule_project_of_issue(text)')::text`); got != "" {
			t.Fatalf("the pure base unexpectedly contains the feature lookup %s", got)
		}
	}
	seedCopiedProjectOwners(t, database)
	owner := store.IssueOwner("ACME-1")
	const login = "reader@example.com"
	ctx := store.WithSystemWork(testwait.Context(t))
	if _, viewed := store.ViewerFrom(ctx); viewed {
		t.Fatal("the background owner-try proof unexpectedly carries a request viewer")
	}
	copiedProjectExec(t, database.Pool, `insert into public.owner_lock_legacy_mark(singleton, seen_at) values (true, now())
		on conflict (singleton) do update set seen_at = excluded.seen_at`)
	if got := copiedProjectValue(t, database.Pool, `select count(*)::text from server_processes where owner_lock_protocol = 0`); got != "0" {
		t.Fatalf("the mark-only legacy setup registered an earlier process: %s", got)
	}
	sourceSQL := `select xmin::text || ':' || to_jsonb(i)::text from issues i where key = $1`
	source := copiedProjectValue(t, database.Pool, sourceSQL, owner.Key)
	holder, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	holderPID := requireOwnerTrySession(t, holder, level)
	requireOwnerTryLegacy(t, holder, head)
	if got := copiedProjectValue(t, holder, sourceSQL, owner.Key); got != source {
		t.Fatalf("H did not read the same committed source: %s != %s", got, source)
	}
	inserted, err := holder.Exec(ctx, `insert into user_issue_state(login, issue_key) values ($1, $2)`, login, owner.Key)
	if err != nil || inserted.RowsAffected() != 1 {
		t.Fatalf("H's real user_issue_state insert: rows=%d err=%v", inserted.RowsAffected(), err)
	}
	if got := copiedProjectValue(t, holder, `select login || ':' || issue_key from user_issue_state where login = $1 and issue_key = $2`, login, owner.Key); got != login+":"+owner.Key {
		t.Fatalf("H inserted a different child: %q", got)
	}
	if head {
		if got := copiedProjectValue(t, holder, `select rule_project from user_issue_state where login = $1 and issue_key = $2`, login, owner.Key); got != "ACME" {
			t.Fatalf("H's actual P4 lookup copied %q, want ACME", got)
		}
	}
	if got := copiedProjectValue(t, database.Pool, `select count(*)::text from user_issue_state where login = $1 and issue_key = $2`, login, owner.Key); got != "0" {
		t.Fatalf("H's child committed before the owner try: %s", got)
	}
	requireOwnerTryLocks(t, database, holderPID, owner, 0)
	requireOwnerTryRowProbe(t, database, owner, "update", "55P03")
	requireOwnerTryRowProbe(t, database, owner, "share", "")
	wantHeld := !(head && level == pgx.RepeatableRead)
	wantSourceRefusal := ""
	if !wantHeld {
		wantSourceRefusal = "55P03"
	}
	requireOwnerTryRowProbe(t, database, owner, "no key update", wantSourceRefusal)

	trace := &ownerTryTrace{}
	traced := storetest.TracedStore(t, database, trace)
	try := func(wantHeld bool) {
		t.Helper()
		tx, err := traced.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		pid := requireOwnerTrySession(t, tx, pgx.ReadCommitted)
		if pid == holderPID {
			t.Fatal("the child holder and owner try must use distinct PostgreSQL backends")
		}
		requireOwnerTryLegacy(t, tx, head)
		trace.drain()
		taken, err := store.TryLockOwners(ctx, tx, owner)
		calls := trace.drain()
		if err != nil {
			t.Fatalf("the real store.TryLockOwners: %v", err)
		}
		var want []store.Owner
		var wantRows int64
		if wantHeld {
			want, wantRows = []store.Owner{owner}, 1
		}
		if !slices.Equal(taken, want) {
			t.Fatalf("real store.TryLockOwners returned %v, want %v", taken, want)
		}
		requireOwnerTryFallback(t, calls, pid, owner, wantRows)
		requireOwnerTryLocks(t, database, pid, owner, 1)
		wantShareRefusal := ""
		if wantHeld {
			wantShareRefusal = "55P03"
		}
		requireOwnerTryRowProbe(t, database, owner, "share", wantShareRefusal)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		requireOwnerTryLocks(t, database, pid, owner, 0)
		requireOwnerTryRowProbe(t, database, owner, "share", "")
	}
	try(wantHeld)
	requireOwnerTryRowProbe(t, database, owner, "no key update", wantSourceRefusal)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireOwnerTryLocks(t, database, holderPID, owner, 0)
	for _, mode := range []string{"update", "no key update", "share"} {
		requireOwnerTryRowProbe(t, database, owner, mode, "")
	}
	if got := copiedProjectValue(t, database.Pool, `select count(*)::text from user_issue_state where login = $1 and issue_key = $2`, login, owner.Key); got != "0" {
		t.Fatalf("H's rolled-back child remains: %s", got)
	}
	if got := copiedProjectValue(t, database.Pool, sourceSQL, owner.Key); got != source {
		t.Fatalf("the source changed during the hold/try comparison: %s -> %s", source, got)
	}
	try(true)
	t.Logf("head=%t child_isolation=%s caller=owner-system caller_isolation=%s owner=%s legacy=true skipped_while_held=%t taken_after_release=true", head, level, pgx.ReadCommitted, owner.LockKey(), !wantHeld)
}
