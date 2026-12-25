package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/poolguard"
)

const probeRule OwnerRule = "a rule of this test"

// openRequestProbe opens a request pool beside a migrated store that holds one table with row
// security, rls_probe: a row of the project PUB, one of PRIV and one of no project, under the form
// of policy that each table of a project takes.
func openRequestProbe(t *testing.T) (system *Store, request *Pool) {
	t.Helper()
	ctx := context.Background()
	system = openTestStore(t)
	for _, statement := range []string{
		`create table rls_probe (id int primary key, project_key text)`,
		`alter table rls_probe enable row level security`,
		`create policy viewer on rls_probe to dispatch_app using (
			project_key = any((select dispatch_viewer_projects())::text[])
			or (project_key is null and (select dispatch_viewer_open())))`,
		`insert into rls_probe values (1, 'PUB'), (2, 'PRIV'), (3, null)`,
	} {
		if _, err := system.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	return system, request
}

const probeRows = `select coalesce(array_agg(id order by id), '{}') from rls_probe`

func readProbe(t *testing.T, ctx context.Context, q Queryer) []int {
	t.Helper()
	var ids []int
	if err := q.QueryRow(ctx, probeRows).Scan(&ids); err != nil {
		t.Fatalf("read rls_probe: %v", err)
	}
	return ids
}

func refusedByPolicy(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "42501"
}

// TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed: every way the request pool runs a statement
// runs it as dispatch_app under the viewer its context carries, so a table's policy decides its
// rows. A statement with no viewer is refused, and one that reaches the database with no setting
// reads no row.
func TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system, request := openRequestProbe(t)
	limited := WithViewer(ctx, Viewer{Person: "carol@example.com", Sees: []string{"PUB"}})
	full := WithViewer(ctx, Viewer{Person: "bob@example.com", Sees: []string{"PUB"}, Open: true})

	t.Run("the role owns nothing and cannot bypass row security", func(t *testing.T) {
		var role string
		var superuser, bypasses, logsIn bool
		var owned int
		if err := request.QueryRow(full, `
			select r.rolname::text, r.rolsuper, r.rolbypassrls, r.rolcanlogin,
				(select count(*) from pg_class c where c.relowner = r.oid)
			from pg_roles r where r.rolname = current_user`).Scan(&role, &superuser, &bypasses, &logsIn, &owned); err != nil {
			t.Fatal(err)
		}
		if role != "dispatch_app" || superuser || bypasses || logsIn || owned != 0 {
			t.Errorf("a request runs as %s (superuser %t, bypassrls %t, login %t, %d relations owned), want dispatch_app with none of them", role, superuser, bypasses, logsIn, owned)
		}
	})

	t.Run("each statement reads what its viewer sees", func(t *testing.T) {
		if got := readProbe(t, limited, request); !slices.Equal(got, []int{1}) {
			t.Errorf("QueryRow of a limited member read %v, want its project's row alone", got)
		}
		if got := readProbe(t, full, request); !slices.Equal(got, []int{1, 3}) {
			t.Errorf("QueryRow of a full member read %v, want its project's row and the one of no project", got)
		}
		rows, err := request.Query(limited, `select id from rls_probe`)
		if err != nil {
			t.Fatal(err)
		}
		if ids, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(ids, []int{1}) {
			t.Errorf("Query of a limited member read %v, %v, want its project's row alone", ids, err)
		}
		described, err := request.Query(limited, `select id from rls_probe where id < $1`, pgx.QueryExecModeDescribeExec, 9)
		if err != nil {
			t.Fatal(err)
		}
		if ids, err := pgx.CollectRows(described, pgx.RowTo[int]); err != nil || !slices.Equal(ids, []int{1}) {
			t.Errorf("Query in a mode of its own read %v, %v, want its project's row alone", ids, err)
		}
		var batched []int
		batch := &pgx.Batch{}
		batch.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&batched) })
		if err := request.SendBatch(limited, batch).Close(); err != nil || !slices.Equal(batched, []int{1}) {
			t.Errorf("SendBatch of a limited member read %v, %v, want its project's row alone", batched, err)
		}
		tx, err := request.BeginTx(limited, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if got := readProbe(t, limited, tx); !slices.Equal(got, []int{1}) {
			t.Errorf("a transaction of a limited member read %v, want its project's row alone", got)
		}
		var isolation, readOnly string
		if err := tx.QueryRow(limited, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&isolation, &readOnly); err != nil || isolation != "repeatable read" || readOnly != "on" {
			t.Errorf("the transaction runs at %q, read only %q, %v; want the options it was begun with", isolation, readOnly, err)
		}
	})

	t.Run("a write that the policy refuses fails and one it admits lands", func(t *testing.T) {
		if _, err := request.Exec(limited, `insert into rls_probe values (4, 'PRIV')`); !refusedByPolicy(err) {
			t.Errorf("an insert into a hidden project answered %v, want SQLSTATE 42501", err)
		}
		if tag, err := request.Exec(limited, `insert into rls_probe values (5, 'PUB')`); err != nil || tag.RowsAffected() != 1 {
			t.Errorf("an insert into the viewer's project answered %v, %v", tag, err)
		}
		var id int
		if err := request.QueryRow(limited, `delete from rls_probe where id = 5 returning id`).Scan(&id); err != nil || id != 5 {
			t.Errorf("a write that returns its row answered %d, %v", id, err)
		}
		if got := readProbe(t, ctx, system.Pool); !slices.Equal(got, []int{1, 2, 3}) {
			t.Errorf("the owner reads %v after the three writes, want the first three rows", got)
		}
	})

	t.Run("a read in the past runs as the role too", func(t *testing.T) {
		var role string
		if err := request.QueryRow(asof.WithCut(limited, asof.CutAt(time.Now())), `select current_user::text`).Scan(&role); err != nil || role != RequestRole {
			t.Errorf("a read at a cut ran as %q, %v, want %s", role, err, RequestRole)
		}
	})

	t.Run("with no viewer nothing is sent, and with no setting nothing is read", func(t *testing.T) {
		before := request.Stat().AcquireCount()
		if err := request.QueryRow(ctx, `select 1`).Scan(new(int)); !errors.Is(err, ErrNoViewer) {
			t.Errorf("QueryRow with no viewer answered %v, want ErrNoViewer", err)
		}
		if _, err := request.Begin(ctx); !errors.Is(err, ErrNoViewer) {
			t.Errorf("Begin with no viewer answered %v, want ErrNoViewer", err)
		}
		if err := request.QueryRow(WithViewer(ctx, Viewer{Sees: []string{"A,B"}}), `select 1`).Scan(new(int)); err == nil {
			t.Error("a viewer whose key holds a comma was sent, and its setting would name two projects")
		}
		if after := request.Stat().AcquireCount(); after != before {
			t.Errorf("the refusals took %d connections, want none", after-before)
		}
		conn, err := request.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		for _, reset := range []string{`select 1`, `reset role`} {
			if _, err := conn.Exec(ctx, reset); err != nil {
				t.Fatal(err)
			}
			if got := readProbe(t, ctx, conn); len(got) != 0 {
				t.Errorf("after %q a connection with no viewer read %v, want no row", reset, got)
			}
		}
	})

	t.Run("a connection whose session user was reset serves the next request as the role", func(t *testing.T) {
		one, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := one.pool.Exec(ctx, `discard all`); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, limited, one); !slices.Equal(got, []int{1}) {
			t.Errorf("after discard all a limited member read %v, want its project's row alone", got)
		}
	})

	t.Run("the server's own work runs as the owner", func(t *testing.T) {
		if got := readProbe(t, WithSystemWork(limited), request); !slices.Equal(got, []int{1, 2, 3}) {
			t.Errorf("system work read %v, want every row", got)
		}
	})

	t.Run("it hands out nothing that would run outside a viewer", func(t *testing.T) {
		for name, ask := range map[string]func() error{
			"Acquire": func() error { _, err := request.Acquire(limited); return err },
			"CopyFrom": func() error {
				_, err := request.CopyFrom(limited, pgx.Identifier{"rls_probe"}, []string{"id"}, pgx.CopyFromRows(nil))
				return err
			},
			"Rooms":    func() error { _, err := request.Rooms(); return err },
			"Leases":   func() error { _, err := request.Leases(); return err },
			"Listener": func() error { _, err := request.Listener(limited); return err },
		} {
			if err := ask(); !errors.Is(err, ErrRequestPoolRefuses) {
				t.Errorf("%s answered %v, want ErrRequestPoolRefuses", name, err)
			}
		}
	})

	t.Run("the reads of one request run side by side", func(t *testing.T) {
		tracked := poolguard.WithTransactionTracking(limited)
		var seen [3][]int
		reads := make([]func(context.Context) error, len(seen))
		for index := range reads {
			reads[index] = func(ctx context.Context) error {
				return request.QueryRow(ctx, `select coalesce(array_agg(id), '{}') from rls_probe, pg_sleep(0.05)`).Scan(&seen[index])
			}
		}
		if err := poolguard.ReadSideBySide(tracked, reads...); err != nil {
			t.Fatal(err)
		}
		for index, got := range seen {
			if !slices.Equal(got, []int{1}) {
				t.Errorf("read %d of the three read %v, want its project's row alone", index, got)
			}
		}
	})
}

// TestTheServerRefusesARequestRoleThatRowSecurityDoesNotHold: OpenRequestPool's check refuses each
// role under which a policy would not decide a request's rows, and names the fault.
func TestTheServerRefusesARequestRoleThatRowSecurityDoesNotHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	for _, row := range []struct{ name, setup, want string }{
		{"another role", `create role %s nologin`, "is not dispatch_app"},
		{"a superuser", `create role %s nologin superuser`, "is a superuser"},
		{"a role that bypasses row security", `create role %s nologin bypassrls`, "can bypass row security"},
		{"an owner of a table", `create role %s nologin; grant create on schema public to %[1]s; create table owned_probe (id int); alter table owned_probe owner to %[1]s`, "owns 1 relations of schema public"},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := system.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			role := "rls_probe_" + randomDatabaseSuffix(t)
			if _, err := tx.Exec(ctx, strings.NewReplacer("%[1]s", role, "%s", role).Replace(row.setup)); err != nil {
				if refusedByPolicy(err) {
					testdb.SkipOutsideCI(t, "the test server's login may not make the role: %v", err)
				}
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `set local role `+role); err != nil {
				t.Fatal(err)
			}
			if err := checkRequestRole(ctx, tx); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("the check answered %v, want a refusal that the role %s", err, row.want)
			}
		})
	}
}

// TestTheViewerFunctionsReadTheViewerAndFailClosed: under a viewer each function answers what the
// viewer holds, and with each setting unset, or emptied by the end of an earlier transaction, no
// project, false or null.
func TestTheViewerFunctionsReadTheViewerAndFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	const read = `select to_jsonb(r)::text from (select dispatch_viewer_projects() as projects, dispatch_viewer_open() as open, dispatch_viewer_person() as person,
		dispatch_viewer_session() as session, dispatch_viewer_project() as project, dispatch_viewer_parties() as parties,
		dispatch_request_role() as request) r`
	viewer := Viewer{
		Sees: []string{"A", "B"}, Person: `o'brien\@example.com`, Session: "ses_1", HeldTo: "B",
		Open: true,
	}
	closed := `{"open": false, "person": null, "parties": [], "project": null, "request": true, "session": null, "projects": []}`
	holds := `{"open": true, "person": "o'brien\\@example.com", "parties": ["person:o'brien\\@example.com"], "project": "B", "request": true, "session": "ses_1", "projects": ["A", "B"]}`
	unset := func(when string) {
		t.Helper()
		var got string
		if err := request.pool.QueryRow(ctx, read).Scan(&got); err != nil || got != closed {
			t.Errorf("%s the functions answered %s, %v, want %s", when, got, err, closed)
		}
	}
	unset("before any viewer")
	for name, begin := range map[string]func() error{
		"a statement": func() error {
			var got string
			err := request.QueryRow(WithViewer(ctx, viewer), read).Scan(&got)
			if err == nil && got != holds {
				t.Errorf("in a statement the functions answered %s, want %s", got, holds)
			}
			return err
		},
		"a transaction": func() error {
			return pgx.BeginFunc(WithViewer(ctx, viewer), request, func(tx pgx.Tx) error {
				var got string
				err := tx.QueryRow(ctx, read).Scan(&got)
				if err == nil && got != holds {
					t.Errorf("in a transaction the functions answered %s, want %s", got, holds)
				}
				return err
			})
		},
	} {
		if err := begin(); err != nil {
			t.Fatalf("%s under a viewer: %v", name, err)
		}
		unset("after " + name)
	}
}

type roundTrips struct{ count atomic.Int64 }

func (r *roundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	r.count.Add(1)
	return ctx
}

func (r *roundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	r.count.Add(1)
	return ctx
}

func (r *roundTrips) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *roundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TestAStatementUnderAViewerCostsOneRoundTrip: the viewer goes in the round trip of the statement,
// and of the begin of a transaction, so a request makes no more round trips than on the system
// pool. A statement that fails leaves its connection idle for the next one.
func TestAStatementUnderAViewerCostsOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trips := &roundTrips{}
	system := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.Tracer = trips
	})
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	made := func(run func()) int64 {
		before := trips.count.Load()
		run()
		return trips.count.Load() - before
	}
	if got := made(func() {
		if err := request.QueryRow(viewed, `select 1`).Scan(new(int)); err != nil {
			t.Error(err)
		}
	}); got != 1 {
		t.Errorf("a statement made %d round trips, want 1", got)
	}
	if got := made(func() {
		if _, err := request.Exec(viewed, `select 1/0`); err == nil {
			t.Error("a division by zero answered no error")
		}
		if err := request.QueryRow(viewed, `select 1`).Scan(new(int)); err != nil {
			t.Errorf("the statement after a failed one: %v", err)
		}
	}); got != 2 {
		t.Errorf("a failed statement and the next one made %d round trips, want 2", got)
	}
	if got := made(func() {
		tx, err := request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(viewed); err != nil {
			t.Error(err)
		}
	}); got != 2 {
		t.Errorf("a begin and a commit made %d round trips, want 2", got)
	}
	prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
	if err != nil {
		t.Fatal(err)
	}
	ordinary := WithViewerSource(ctx, func(context.Context) (*PreparedViewer, error) { return prepared, nil })
	ordinary = WithTransactionViewerSource(ordinary, func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		return ctx, prepared, nil
	})
	if got := made(func() {
		tx, err := request.Begin(ordinary)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ordinary); err != nil {
			t.Fatal(err)
		}
	}); got != 2 {
		t.Fatalf("unchanged read-committed viewer begin and commit round trips=%d", got)
	}
}

// TestAnOwnerRuleRunsAsTheOwnerAndGivesTheRequestBack: a declared rule reads and writes what its
// request's viewer does not see, in the request's transaction and order. The statements around it
// stay under the policy, also after a rule that fails, and a rule the route does not declare is
// refused before it runs.
func TestAnOwnerRuleRunsAsTheOwnerAndGivesTheRequestBack(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	ctx := WithOwnerRules(WithViewer(background, Viewer{Sees: []string{"PUB"}}), "POST /probe", []OwnerRule{probeRule})
	undeclared := WithOwnerRules(ctx, "GET /probe", nil)
	begin := func(t *testing.T) pgx.Tx {
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(background) })
		return tx
	}

	t.Run("in a transaction", func(t *testing.T) {
		tx := begin(t)
		failure := errors.New("the rule's own answer")
		if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
			if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("the rule read %v, want every row", got)
			}
			if err := AsOwner(ctx, tx, probeRule, func(pgx.Tx) error { return nil }); err != nil {
				t.Errorf("a rule inside the rule: %v", err)
			}
			if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("after a rule inside it, the rule read %v, want every row", got)
			}
			return failure
		}); !errors.Is(err, failure) {
			t.Errorf("AsOwner answered %v, want the rule's own error", err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
			t.Errorf("after the rule the request read %v, want its project's row alone", got)
		}
	})

	t.Run("in a savepoint", func(t *testing.T) {
		savepoint, err := begin(t).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := AsOwner(ctx, savepoint, probeRule, func(tx pgx.Tx) error {
			if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("the rule read %v, want every row", got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, savepoint); !slices.Equal(got, []int{1}) {
			t.Errorf("after the rule the savepoint read %v, want its project's row alone", got)
		}
	})

	t.Run("a statement that fails ends the transaction", func(t *testing.T) {
		tx := begin(t)
		err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `select 1/0`); return err })
		var failed *pgconn.PgError
		if !errors.As(err, &failed) || failed.Code != "22012" {
			t.Errorf("AsOwner answered %v, want the statement's own error", err)
		}
		if err := tx.QueryRow(ctx, `select 1`).Scan(new(int)); !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("a statement after it answered %v, want pgx.ErrTxClosed", err)
		}
	})

	t.Run("a read of a transaction", func(t *testing.T) {
		tx := begin(t)
		if err := AsOwnerIn(ctx, tx, probeRule, func(q Queryer) error {
			if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("the rule read %v, want every row", got)
			}
			if err := q.QueryRow(ctx, `select id from rls_probe where id = $1`, 99).Scan(new(int)); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("a read of no row answered %v, want pgx.ErrNoRows", err)
			}
			return AsOwnerIn(ctx, q, probeRule, func(q Queryer) error {
				if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
					t.Errorf("the rule inside the rule read %v, want every row", got)
				}
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
			t.Errorf("after the rule the request read %v, want its project's row alone", got)
		}
	})

	t.Run("on the pool", func(t *testing.T) {
		if err := AsOwnerIn(ctx, request, probeRule, func(q Queryer) error {
			if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("the rule read %v, want every row", got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, request); !slices.Equal(got, []int{1}) {
			t.Errorf("after the rule the request read %v, want its project's row alone", got)
		}
	})

	t.Run("in a write batch", func(t *testing.T) {
		tx := begin(t)
		var between []int
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
			QueueAsOwner(b, probeRule, func(b *WriteBatch) {
				b.Queue("", `insert into rls_probe values (10, 'PRIV')`)
				QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("", `insert into rls_probe values (11, 'PRIV')`) })
			})
			b.Queue("", probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&between) })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(between, []int{1}) {
			t.Errorf("a statement after the section read %v, want the request's row alone", between)
		}
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error { b.Queue("", `insert into rls_probe values (12, 'PRIV')`); return nil }); !refusedByPolicy(err) {
			t.Errorf("a write outside a section answered %v, want SQLSTATE 42501", err)
		}
	})

	t.Run("on the system pool", func(t *testing.T) {
		if err := pgx.BeginFunc(background, system.Pool, func(tx pgx.Tx) error {
			if err := RunWrite(background, tx, func(b *WriteBatch) error {
				QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("", `insert into rls_probe values (20, 'PRIV')`) })
				return nil
			}); err != nil {
				return err
			}
			var role string
			if err := tx.QueryRow(background, `select current_user::text`).Scan(&role); err != nil || role == RequestRole {
				t.Errorf("after a rule on the system pool its transaction runs as %q, %v, want its own login", role, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("undeclared", func(t *testing.T) {
		tx := begin(t)
		run := func(pgx.Tx) error { t.Error("an undeclared rule ran"); return nil }
		if err := AsOwner(undeclared, tx, probeRule, run); !errors.Is(err, ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), "GET /probe") {
			t.Errorf("AsOwner answered %v, want ErrOwnerRuleNotDeclared naming the route", err)
		}
		if err := AsOwnerIn(undeclared, request, probeRule, func(Queryer) error { return run(nil) }); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("AsOwnerIn answered %v, want ErrOwnerRuleNotDeclared", err)
		}
		if err := RunWrite(undeclared, tx, func(b *WriteBatch) error {
			b.Queue("", `insert into rls_probe values (30, 'PUB')`)
			QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("", `insert into rls_probe values (31, 'PRIV')`) })
			return nil
		}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("Send answered %v, want ErrOwnerRuleNotDeclared", err)
		}
		if got := readProbe(t, ctx, tx); slices.Contains(got, 30) {
			t.Error("a batch with an undeclared rule sent its other statements")
		}
	})
}

func TestRequestPoolKeepsUTCAndCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(ctx, Viewer{})
	var timestamp time.Time
	if err := request.QueryRow(viewed, `select '2026-12-25 10:00:00+03'::timestamptz`).Scan(&timestamp); err != nil {
		t.Fatal(err)
	}
	if timestamp.Location() != time.UTC || timestamp.Hour() != 7 {
		t.Fatalf("timestamp=%s location=%s", timestamp, timestamp.Location())
	}
	cancelled, cancel := context.WithCancel(viewed)
	cancel()
	if _, err := request.Exec(cancelled, `select pg_sleep(30)`); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request=%v", err)
	}
	if err := request.QueryRow(viewed, `select 1`).Scan(new(int)); err != nil {
		t.Fatalf("connection after cancellation: %v", err)
	}
}

func TestRequestViewerObserverReadsActualDatabaseState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	var observed []RequestViewerStateForTest
	ctx = WithRequestViewerObserverForTest(WithViewer(ctx, Viewer{
		Sees: []string{"PUB"}, Person: "observer@example.com", Session: "observer-session", HeldTo: "PUB", Open: true,
	}), func(_ context.Context, state RequestViewerStateForTest) { observed = append(observed, state) })
	var answer int
	if err := request.QueryRow(ctx, `select 7`).Scan(&answer); err != nil || answer != 7 {
		t.Fatalf("query answer=%d: %v", answer, err)
	}
	if _, err := request.Exec(ctx, `select 8`); err != nil {
		t.Fatal(err)
	}
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 3 {
		t.Fatalf("observations=%d, want 3", len(observed))
	}
	for i, state := range observed {
		if state.Role != RequestRole || !slices.Equal(state.Viewer.Sees, []string{"PUB"}) ||
			state.Viewer.Person != "observer@example.com" || state.Viewer.Session != "observer-session" ||
			state.Viewer.HeldTo != "PUB" || !state.Viewer.Open {
			t.Fatalf("observation %d=%+v", i, state)
		}
	}
	if observed[0].SQL != "select 7" || observed[1].SQL != "select 8" || observed[2].SQL != "begin isolation level repeatable read read only" {
		t.Fatalf("observed caller statements=%q, %q, %q", observed[0].SQL, observed[1].SQL, observed[2].SQL)
	}
}

type ownerCountingReader struct {
	Queryer
	count *int
}

func (q ownerCountingReader) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	*q.count++
	return q.Queryer.Query(ctx, sql, args...)
}

func (q ownerCountingReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	*q.count++
	return q.Queryer.QueryRow(ctx, sql, args...)
}

type ownerCountingTx struct {
	pgx.Tx
	count *int
}

func (q ownerCountingTx) WithOwnerReads(ctx context.Context, rule OwnerRule, fn func(Queryer) error) error {
	return AsOwnerIn(ctx, q.Tx, rule, func(authorized Queryer) error {
		return fn(ownerCountingReader{Queryer: authorized, count: q.count})
	})
}

func TestOwnerReadProviderPreservesTransactionDecorator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, request := openRequestProbe(t)
	ctx = WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "GET /decorated", []OwnerRule{probeRule})
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	count := 0
	decorated := ownerCountingTx{Tx: tx, count: &count}
	if err := AsOwnerIn(ctx, decorated, probeRule, func(q Queryer) error {
		if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatal(got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("decorated owner read count=%d, want 1", count)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatal(got)
	}
}
