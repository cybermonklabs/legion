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

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/poolguard"
)

const probeRule OwnerRule = "a rule of this test"
const probeRows = `select coalesce(array_agg(id order by id), '{}') from rls_probe`

func openRequestProbe(t *testing.T) (*Store, *Pool) {
	t.Helper()
	ctx := context.Background()
	system := openTestStore(t)
	for _, statement := range []string{
		`create table rls_probe (id int primary key, project_key text)`,
		`alter table rls_probe enable row level security`,
		`create policy viewer on rls_probe to dispatch_app using (project_key = any((select dispatch_viewer_projects())::text[]) or (project_key is null and (select dispatch_viewer_open())))`,
		`insert into rls_probe values (1, 'PUB'), (2, 'PRIV'), (3, null)`,
	} {
		execFixture(t, ctx, system, "seed request probe", statement)
	}
	turnRowSecurityOnForTest(t, system)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return system, request
}

func readProbe(t *testing.T, ctx context.Context, q Queryer) []int {
	t.Helper()
	var ids []int
	if err := q.QueryRow(ctx, probeRows).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func refusedByPolicy(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "42501"
}

func TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system, request := openRequestProbe(t)
	limited := WithViewer(ctx, Viewer{Person: "carol@example.com", Sees: []string{"PUB"}})
	full := WithViewer(ctx, Viewer{Person: "bob@example.com", Sees: []string{"PUB"}, Open: true})
	t.Run("role owns nothing and cannot bypass", func(t *testing.T) {
		var role string
		var superuser, bypasses, logsIn bool
		var owned int
		if err := request.QueryRow(full, `select r.rolname::text, r.rolsuper, r.rolbypassrls, r.rolcanlogin, (select count(*) from pg_class c where c.relowner = r.oid) from pg_roles r where r.rolname = current_user`).Scan(&role, &superuser, &bypasses, &logsIn, &owned); err != nil {
			t.Fatal(err)
		}
		if role != "dispatch_app" || superuser || bypasses || logsIn || owned != 0 {
			t.Fatalf("role=%s superuser=%t bypass=%t login=%t owned=%d", role, superuser, bypasses, logsIn, owned)
		}
	})
	t.Run("statements batch and transaction obey viewer", func(t *testing.T) {
		if got := readProbe(t, limited, request); !slices.Equal(got, []int{1}) {
			t.Fatalf("limited read %v", got)
		}
		if got := readProbe(t, full, request); !slices.Equal(got, []int{1, 3}) {
			t.Fatalf("full read %v", got)
		}
		for _, args := range [][]any{nil, {pgx.QueryExecModeDescribeExec}} {
			rows, err := request.Query(limited, `select id from rls_probe`, args...)
			if err != nil {
				t.Fatal(err)
			}
			if ids, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(ids, []int{1}) {
				t.Fatalf("query read %v: %v", ids, err)
			}
		}
		var batched []int
		batch := &pgx.Batch{}
		batch.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&batched) })
		if err := request.SendBatch(limited, batch).Close(); err != nil || !slices.Equal(batched, []int{1}) {
			t.Fatalf("batch read %v: %v", batched, err)
		}
		tx, err := request.BeginTx(limited, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if got := readProbe(t, limited, tx); !slices.Equal(got, []int{1}) {
			t.Fatalf("transaction read %v", got)
		}
		var isolation, readOnly string
		if err := tx.QueryRow(limited, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&isolation, &readOnly); err != nil || isolation != "repeatable read" || readOnly != "on" {
			t.Fatalf("isolation=%q readOnly=%q: %v", isolation, readOnly, err)
		}
	})
	t.Run("writes obey policy", func(t *testing.T) {
		if _, err := request.Exec(limited, `insert into rls_probe values (4, 'PRIV')`); !refusedByPolicy(err) {
			t.Fatalf("hidden insert: %v", err)
		}
		if tag, err := request.Exec(limited, `insert into rls_probe values (5, 'PUB')`); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("visible insert: %v, %v", tag, err)
		}
		var id int
		if err := request.QueryRow(limited, `delete from rls_probe where id = 5 returning id`).Scan(&id); err != nil || id != 5 {
			t.Fatalf("delete returning=%d: %v", id, err)
		}
	})
	t.Run("missing viewer fails before acquire", func(t *testing.T) {
		before := request.Stat().AcquireCount()
		if err := request.QueryRow(ctx, `select 1`).Scan(new(int)); !errors.Is(err, ErrNoViewer) {
			t.Fatal(err)
		}
		if _, err := request.Begin(ctx); !errors.Is(err, ErrNoViewer) {
			t.Fatal(err)
		}
		if err := request.QueryRow(WithViewer(ctx, Viewer{Sees: []string{"A,B"}}), `select 1`).Scan(new(int)); err == nil {
			t.Fatal("invalid viewer was accepted")
		}
		if request.Stat().AcquireCount() != before {
			t.Fatal("missing or invalid viewer acquired a connection")
		}
	})
	t.Run("reuse and reset stay closed", func(t *testing.T) {
		one, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, full, one); !slices.Equal(got, []int{1, 3}) {
			t.Fatal(got)
		}
		if got := readProbe(t, WithViewer(ctx, Viewer{}), one); len(got) != 0 {
			t.Fatalf("empty viewer inherited %v", got)
		}
		if got := readProbe(t, ctx, one.pool); len(got) != 0 {
			t.Fatalf("unset connection inherited %v", got)
		}
		conn, err := one.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `discard all`); err != nil {
			conn.Release()
			t.Fatal(err)
		}
		err = conn.Conn().DeallocateAll(ctx)
		conn.Release()
		if err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, limited, one); !slices.Equal(got, []int{1}) {
			t.Fatalf("reset role bypassed policy: %v", got)
		}
	})
	t.Run("system work and raw-handle refusal", func(t *testing.T) {
		if got := readProbe(t, WithSystemWork(limited), request); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatal(got)
		}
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
				t.Fatalf("%s: %v", name, err)
			}
		}
	})
	t.Run("concurrent ordinary reads", func(t *testing.T) {
		tracked := poolguard.WithTransactionTracking(limited)
		var seen [3][]int
		reads := make([]func(context.Context) error, len(seen))
		for index := range reads {
			reads[index] = func(ctx context.Context) error { return request.QueryRow(ctx, probeRows).Scan(&seen[index]) }
		}
		if err := poolguard.ReadSideBySide(tracked, reads...); err != nil {
			t.Fatal(err)
		}
		for _, got := range seen {
			if !slices.Equal(got, []int{1}) {
				t.Fatal(got)
			}
		}
	})
}

func TestTheServerRefusesARequestRoleThatRowSecurityDoesNotHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	for _, row := range []struct{ name, setup, want string }{
		{"another role", `create role %s nologin`, "is not dispatch_app"},
		{"superuser", `create role %s nologin superuser`, "is a superuser"},
		{"bypass", `create role %s nologin bypassrls`, "can bypass row security"},
		{"owner", `create role %s nologin; grant create on schema public to %[1]s; create table owned_probe (id int); alter table owned_probe owner to %[1]s`, "owns 1 relations of schema public"},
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
					testdb.SkipOutsideCI(t, "cannot create test role: %v", err)
				}
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `set local role `+role); err != nil {
				t.Fatal(err)
			}
			if err := checkRequestRole(ctx, tx, RequestRole); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("startup check: %v, want %s", err, row.want)
			}
		})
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
func (r *roundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestAStatementUnderAViewerCostsOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trips := &roundTrips{}
	system := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.MaxConns = 1; config.ConnConfig.Tracer = trips })
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	before := trips.count.Load()
	if err := request.QueryRow(viewed, `select 1`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	if got := trips.count.Load() - before; got != 1 {
		t.Fatalf("statement round trips=%d, want 1", got)
	}
	before = trips.count.Load()
	if _, err := request.Exec(viewed, `select 1/0`); err == nil {
		t.Fatal("division succeeded")
	}
	if err := request.QueryRow(viewed, `select 1`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	if got := trips.count.Load() - before; got != 2 {
		t.Fatalf("failure and next statement round trips=%d", got)
	}
	before = trips.count.Load()
	tx, err := request.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(viewed, `select 1`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(viewed); err != nil {
		t.Fatal(err)
	}
	if got := trips.count.Load() - before; got != 3 {
		t.Fatalf("begin, statement and commit round trips=%d, want 3", got)
	}
	before = trips.count.Load()
	if tx, err = request.Begin(viewed); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(viewed, `select 1`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(viewed); err != nil {
		t.Fatal(err)
	}
	if got := trips.count.Load() - before; got != 3 {
		t.Fatalf("begin, statement and commit round trips=%d, want 3", got)
	}
	prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
	if err != nil {
		t.Fatal(err)
	}
	ordinary := WithViewerSource(ctx, func(context.Context) (*PreparedViewer, error) { return prepared, nil })
	ordinary = WithTransactionViewerSource(ordinary, func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		return ctx, prepared, nil
	})
	before = trips.count.Load()
	tx, err = request.Begin(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ordinary); err != nil {
		t.Fatal(err)
	}
	if got := trips.count.Load() - before; got != 2 {
		t.Fatalf("unchanged read-committed viewer begin and commit round trips=%d", got)
	}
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
	system := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.MaxConns = 1 })
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, system, "make a project after the viewer's grants", `insert into projects (key, name, default_assignee) values ('NEWER', 'Newer', 'alice@example.com')`)
	var observed []RequestViewerStateForTest
	var observedBackend int32
	var observedSnapshot string
	ctx = WithRequestViewerObserverForTest(WithViewer(ctx, Viewer{
		Sees: []string{"PUB"}, Person: "observer@example.com", Session: "observer-session", HeldTo: "PUB", Open: true,
	}), func(ctx context.Context, state RequestViewerStateForTest) {
		observed = append(observed, state)
		if strings.HasPrefix(state.SQL, "begin") {
			if state.Queryer == nil {
				t.Error("transaction observer has no same-transaction queryer")
				return
			}
			if err := state.Queryer.QueryRow(ctx, `select pg_backend_pid(), pg_current_snapshot()::text`).Scan(&observedBackend, &observedSnapshot); err != nil {
				t.Errorf("query through the observed transaction: %v", err)
			}
		} else if state.Queryer != nil {
			t.Error("batched observer exposes a busy connection")
		}
	})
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
	var backend int32
	var snapshot string
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), pg_current_snapshot()::text`).Scan(&backend, &snapshot); err != nil {
		t.Errorf("read the returned transaction's connection and snapshot: %v", err)
	}
	if observedBackend != backend || observedSnapshot != snapshot {
		t.Errorf("observer connection/snapshot = %d/%q, returned transaction = %d/%q", observedBackend, observedSnapshot, backend, snapshot)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 3 {
		t.Fatalf("observations=%d, want 3", len(observed))
	}
	for i, state := range observed {
		if state.Role != OpenRole || !slices.Equal(state.Viewer.Sees, []string{"PUB"}) ||
			state.Viewer.Person != "observer@example.com" || state.Viewer.Session != "observer-session" ||
			state.Viewer.HeldTo != "PUB" || !state.Viewer.Open {
			t.Fatalf("observation %d=%+v", i, state)
		}
	}
	if observed[0].SQL != "select 7" || observed[1].SQL != "select 8" || observed[2].SQL != "begin isolation level repeatable read read only" {
		t.Fatalf("observed caller statements=%q, %q, %q", observed[0].SQL, observed[1].SQL, observed[2].SQL)
	}
}
