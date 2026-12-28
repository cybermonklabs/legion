package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGraphSourceLocksWaitForHiddenRowsWithoutChangingTheCaller(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, request := openRequestProbe(t)
	comments := seedGraphLockComments(t, database)
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "immediate", true: "queued"}[queued], func(t *testing.T) {
			callCtx := WithOwnerRules(WithViewer(ctx, Viewer{
				Person: "alice", Session: "source-lock-session", Sees: []string{"PUB"}, HeldTo: "PUB",
			}), "POST /source-lock", []OwnerRule{OwnerStatesDerivedGraph})
			tx, err := request.Begin(callCtx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			before := graphLockCaller(t, callCtx, tx)
			var hidden int
			if err := tx.QueryRow(callCtx, `select count(*) from comments where id = $1::uuid`, comments[0]).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("hidden source is readable before locking: count=%d error=%v", hidden, err)
			}
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, comments[0]); err != nil {
				t.Fatal(err)
			}
			inputs := GraphSourceLockInputs{
				RefFromKinds: []string{"comment"}, RefFromIDs: []string{comments[0]},
				RefToKinds: []string{""}, RefToIDs: []string{""},
			}
			writer := sessionWriter{name: "hidden graph source lock", tx: tx, pid: tx.Conn().PgConn().PID(), write: func(ctx context.Context, tx pgx.Tx) error {
				if queued {
					return RunWrite(ctx, tx, func(b *WriteBatch) error {
						QueueGraphSourceLocks(b, OwnerStatesDerivedGraph, inputs)
						b.Queue("write public content after the source lock", `insert into rls_probe values (90, 'PUB')`)
						return nil
					})
				}
				return LockGraphSources(ctx, tx, OwnerStatesDerivedGraph, inputs)
			}}
			finish := writer.writeBehind(t, callCtx, database, sessionWriter{name: "hidden comment holder", tx: holder, pid: holderPID})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finish()
			if after := graphLockCaller(t, callCtx, tx); !reflect.DeepEqual(after, before) || after[0] != RequestRole {
				t.Fatalf("source locking changed caller role/settings: before=%q after=%q", before, after)
			}
			if err := tx.QueryRow(callCtx, `select count(*) from comments where id = $1::uuid`, comments[0]).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("source locking exposed hidden content: count=%d error=%v", hidden, err)
			}
			want := []int{1}
			if queued {
				want = []int{1, 90}
			}
			if got := readProbe(t, callCtx, tx); !slices.Equal(got, want) {
				t.Fatalf("ordinary SQL after locking read %v, want %v", got, want)
			}
			if _, err := tx.Exec(callCtx, `insert into rls_probe values (91, 'PRIV')`); !refusedByPolicy(err) {
				t.Fatalf("source locking permitted a hidden content write: %v", err)
			}
		})
	}
}

func TestGraphSourceLocksRequireDeclaredAuthorityBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, request := openRequestProbe(t)
	ctx = WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "POST /undeclared-source-lock", nil)
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := LockGraphSources(ctx, tx, OwnerStatesDerivedGraph, GraphSourceLockInputs{}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared immediate lock answered %v", err)
	}
	if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
		b.Queue("ordinary write before an undeclared source lock", `insert into rls_probe values (92, 'PUB')`)
		QueueGraphSourceLocks(b, OwnerStatesDerivedGraph, GraphSourceLockInputs{})
		return nil
	}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared queued lock answered %v", err)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatalf("undeclared source-lock batch sent partial writes: %v", got)
	}
	if got := graphLockCaller(t, ctx, tx); got[0] != RequestRole {
		t.Fatalf("refusal changed request role: %q", got)
	}
}

func TestGraphSourceLocksTakeCommentsInTheirKeyOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	comments := seedGraphLockComments(t, database)
	var first, last string
	if err := database.Pool.QueryRow(ctx, `select (array_agg(id::text order by `+strings.Join(RowSecurityClasses["comments"].KeyOrder, ", ")+`))[1],
		(array_agg(id::text order by `+strings.Join(RowSecurityClasses["comments"].KeyOrder, ", ")+`))[2] from comments where id = any($1::uuid[])`, comments[:]).Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, first); err != nil {
		t.Fatal(err)
	}
	writerTx, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	inputs := GraphSourceLockInputs{
		CommentIDs:     []uuid.UUID{uuid.MustParse(last), uuid.MustParse(first)},
		CommentToKinds: []string{"", ""}, CommentToIDs: []string{"", ""},
	}
	writer := sessionWriter{name: "two comment source locks", tx: writerTx, pid: writerPID, write: func(ctx context.Context, tx pgx.Tx) error {
		return LockGraphSources(ctx, tx, OwnerWritesTextReferences, inputs)
	}}
	finish := writer.writeBehind(t, ctx, database, sessionWriter{name: "holder of the first comment", tx: holder, pid: holderPID})
	if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update nowait`, last); err != nil {
		t.Fatalf("the last comment of the key order was locked before the first: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	finish()
}

func TestGraphSourceLockFunctionRejectsTheReadLoginAndPublic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openContentReaderGrantStore(t)
	migrateSubset(t, ctx, database, migrationFiles, func(version int) bool {
		return version >= 20261225163050
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range []string{
		`create role dispatch_reader login nosuperuser nocreatedb nocreaterole noinherit noreplication nobypassrls`,
		`grant dispatch_reader to current_user with set true, inherit false`,
		`grant usage on schema public to dispatch_reader`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"dispatch_reader", "dispatch_app"} {
		probe, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := probe.Exec(ctx, "set local role "+pgx.Identifier{role}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		_, err = probe.Exec(ctx, graphSourceLockStatement, (GraphSourceLockInputs{}).args()...)
		if role == "dispatch_reader" && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("read login executed the lock-only helper: %v", err)
		}
		if role == "dispatch_app" && err != nil {
			t.Fatalf("request role could not execute the lock-only helper: %v", err)
		}
		if err := probe.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var public bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from pg_catalog.pg_proc p,
		lateral pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
		where p.oid = to_regprocedure($1) and a.grantee = 0 and a.privilege_type = 'EXECUTE'
	)`, graphSourceLockIdentity).Scan(&public); err != nil || public {
		t.Fatalf("PUBLIC can execute the lock-only helper: allowed=%t error=%v", public, err)
	}
	if _, err := tx.Exec(ctx, graphSourceLockStatement, (GraphSourceLockInputs{}).args()...); err != nil {
		t.Fatalf("owner could not execute the lock-only helper: %v", err)
	}
}

func seedGraphLockComments(t *testing.T, database *Store) [2]string {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('LOCKSRC', 'Source locks', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('LOCKSRC-1', 'LOCKSRC', 1, 'Source locks', '{"kind":"user","id":"alice"}', 'a')`)
	ids := [2]string{"ffffffff-ffff-4fff-8fff-fffffffffff0", "00000000-0000-4000-8000-000000000001"}
	for index, id := range ids {
		changeRow(t, database, `insert into comments (id, issue_key, author, body, created_at) values ($1::uuid, 'LOCKSRC-1', '{"kind":"user","id":"alice"}', 'Source lock body', '2020-01-01'::timestamptz + make_interval(days => $2))`, id, index)
	}
	return ids
}

func graphLockCaller(t *testing.T, ctx context.Context, tx pgx.Tx) [6]string {
	t.Helper()
	var got [6]string
	if err := tx.QueryRow(ctx, `select current_user::text,
		current_setting('dispatch.viewer_sees', true), current_setting('dispatch.viewer_person', true),
		current_setting('dispatch.viewer_session', true), current_setting('dispatch.viewer_project', true),
		current_setting('dispatch.viewer_open', true)`).Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5]); err != nil {
		t.Fatal(err)
	}
	return got
}
