//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	switchIsOff  = `(select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)`
	noneLimited  = `not exists (select from public.people where member_kind is distinct from 'full')`
	nonePrivate  = `not exists (select from public.projects where visibility is distinct from 'public')`
	nonePrepared = `not exists (select from (select distinct on (project_key) state from public.project_privacy_preparations
		order by project_key, revision desc) newest where newest.state is distinct from 'cancelled')`
	hasReader = `current_setting('dispatch.viewer_open', true) = 'true'`
	ownStep   = `when build_step = 2 and`
	itsEnd    = "\n  end);\nend\n"
)

const itsText = `select pg_get_functiondef('public.dispatch_role_for_step(integer)'::regprocedure)`

type roleProof struct {
	system   *Store
	request  *Pool
	outsider context.Context
	function string
}

func newRoleProof(t *testing.T) *roleProof {
	t.Helper()
	ctx := context.Background()
	system, request := openRequestProbe(t)
	execFixture(t, ctx, system, "turn the switch off again", `update row_security_switch set turned_on_at = null, seen_at = null`)
	execFixture(t, ctx, system, "let each request ask as step 2", asksAsStepTwo)
	execFixture(t, ctx, system, "let dispatch_open read every row", `create policy open on rls_probe to dispatch_open using (true) with check (true)`)
	plant(t, system, "people", map[string]any{"email": "owner@example.com", "member_kind": "full"})
	for _, key := range []string{"PUB", "PRIV"} {
		plant(t, system, "projects", map[string]any{"key": key, "visibility": "public", "owner": "owner@example.com"})
	}
	proof := &roleProof{system: system, request: request,
		outsider: WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true})}
	if err := system.Pool.QueryRow(ctx, itsText).Scan(&proof.function); err != nil {
		t.Fatal(err)
	}
	return proof
}

func (p *roleProof) exec(t *testing.T, statement string) {
	t.Helper()
	execFixture(t, context.Background(), p.system, statement, statement)
}

func (p *roleProof) choose(t *testing.T, from, to string) {
	t.Helper()
	if strings.Count(p.function, from) != 1 {
		t.Fatalf("the function holds %q %d times, want once:\n%s", from, strings.Count(p.function, from), p.function)
	}
	p.exec(t, strings.Replace(p.function, from, to, 1))
}

func (p *roleProof) requireEarlier(t *testing.T, when, role string) {
	t.Helper()
	var got string
	if err := p.system.Pool.QueryRow(context.Background(), `select public.dispatch_role_for_step(1)`).Scan(&got); err != nil || got != role {
		t.Errorf("%s, the build before gets %q (%v), want %s", when, got, err, role)
	}
}

func (p *roleProof) requireMayHide(t *testing.T, when string, want bool) {
	t.Helper()
	var got bool
	if err := p.system.Pool.QueryRow(context.Background(), `select `+MayHideSQL).Scan(&got); err != nil || got != want {
		t.Errorf("%s, the server's own work is told that something may be hidden: %t (%v), want %t", when, got, err, want)
	}
}

const roleAndRows = `select current_user::text, (select coalesce(array_agg(id order by id), '{}') from rls_probe)`

func (p *roleProof) requirePrivacyActive(t *testing.T, when string, want bool) {
	t.Helper()
	var got bool
	if err := p.system.Pool.QueryRow(context.Background(), `select public.dispatch_privacy_active()`).Scan(&got); err != nil || got != want {
		t.Errorf("%s, the server's own checks are told that a project is private or being made so: %t (%v), want %t", when, got, err, want)
	}
}

func (p *roleProof) require(t *testing.T, when, role string, hidden ...int) {
	t.Helper()
	ctx := context.Background()
	tx, err := p.request.Begin(p.outsider)
	if err != nil {
		t.Fatalf("%s, a request is refused: %v", when, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var got, visibility string
	var ids []int
	if err := tx.QueryRow(p.outsider, `select current_user::text`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != role {
		t.Errorf("%s, a request works as %s, want %s", when, got, role)
	}
	if err := p.system.Pool.QueryRow(ctx, `select visibility from projects where key = 'PRIV'`).Scan(&visibility); err != nil {
		t.Fatal(err)
	}
	p.exec(t, `update projects set visibility = 'private' where key = 'PRIV'`)
	defer p.exec(t, `update projects set visibility = '`+visibility+`' where key = 'PRIV'`)
	reads := func(q Queryer, in string) {
		t.Helper()
		if err := q.QueryRow(p.outsider, probeRows).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		for _, id := range hidden {
			if shown := slices.Contains(ids, id); shown != (role == OpenRole) {
				t.Errorf("%s, the outsider of a project that is private by now reads %v in %s, want row %d among them: %t", when, ids, in, id, role == OpenRole)
			}
		}
	}
	reads(tx, "the same transaction")
	reads(p.request, "a new transaction")
}

// TestARequestGetsTheRoleThatHidesOnceTheSwitchIsOnOrAPersonIsLimited is the proof of the function that chooses the role: a
// mistake in it shows hidden rows. Each case starts where a request works as dispatch_open, enters one state, and must
// get dispatch_app from the next transaction on. Its control takes from the function what the case is about, and gets
// dispatch_open in the same state. MayHideSQL holds the same condition for the server's own work, and answers alike.
func TestARequestGetsTheRoleThatHidesOnceTheSwitchIsOnOrAPersonIsLimited(t *testing.T) {
	t.Parallel()
	const limitSomebody = `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`
	for _, c := range []struct{ state, enter, opensFrom, to string }{
		{"the switch is on", `update row_security_switch set turned_on_at = now()`, switchIsOff, `true`},
		{"a person is limited by plain SQL, with the switch off", limitSomebody, noneLimited, `true`},
		{"the row of the switch is gone", `alter table row_security_switch disable trigger user; delete from row_security_switch`,
			switchIsOff, `not exists (select from public.row_security_switch where turned_on_at is not null)`},
		{"the switch has two answers", `alter table row_security_switch drop constraint row_security_switch_pkey;
			insert into row_security_switch (turned_on_at) values (now())`,
			switchIsOff, `(select turned_on_at is null from public.row_security_switch order by turned_on_at nulls first limit 1)`},
	} {
		t.Run(c.state, func(t *testing.T) {
			t.Parallel()
			p := newRoleProof(t)
			p.require(t, "with the switch off and nobody limited", OpenRole, 2)
			p.requireEarlier(t, "with the switch off and nobody limited", "none")
			p.requireMayHide(t, "with the switch off and nobody limited", false)
			p.exec(t, c.enter)
			p.require(t, "where "+c.state, RequestRole, 2)
			p.requireEarlier(t, "where "+c.state, RequestRole)
			p.requireMayHide(t, "where "+c.state, true)
			p.choose(t, c.opensFrom, c.to)
			p.require(t, "control: with the condition changed, where "+c.state, OpenRole, 2)
			p.requireEarlier(t, "control: with the condition changed, where "+c.state, "none")
		})
	}

	t.Run("the function fails", func(t *testing.T) {
		t.Parallel()
		p := newRoleProof(t)
		p.exec(t, `drop table row_security_switch`)
		var role string
		if err := p.request.QueryRow(p.outsider, `select current_user::text`).Scan(&role); err == nil {
			t.Errorf("a request works as %s, want it refused", role)
		}
		p.choose(t, itsEnd, "\n  end);\nexception when others then return 'dispatch_open';\nend\n")
		p.require(t, "control: with the error caught", OpenRole, 2)
	})

	t.Run("a build's step gets an error", func(t *testing.T) {
		t.Parallel()
		p := newRoleProof(t)
		nameRequestRole(t, p.system, `raise exception 'this build may not work here'`)
		p.requireMayHide(t, "with the switch off and nobody limited", false)
		p.exec(t, limitSomebody)
		p.requireMayHide(t, "with a limited person", true)
	})

	t.Run("no reader is set", func(t *testing.T) {
		t.Parallel()
		p := newRoleProof(t)
		const ask, setting = `select ` + requestRoleSQL, `select coalesce(current_setting('dispatch.viewer_open', true), 'null')`
		const (
			unset   = "a new connection"
			emptied = "a connection whose last transaction had a reader"
			closed  = "the closed viewer"
		)
		forms := func(when string, want map[string]string) {
			t.Helper()
			ctx := context.Background()
			conn := p.requestConnection(t)
			var before, after, withoutReader string
			if err := conn.QueryRow(ctx, setting).Scan(&before); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{unset: p.roleOn(t, conn, `select 1`, ask)}
			p.roleOn(t, conn, setsReader, ask)
			if err := conn.QueryRow(ctx, setting).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if before != "null" || after != "" {
				t.Fatalf("the reader of a new connection is %q, and %q after a transaction that had one; want null, then empty", before, after)
			}
			got[emptied] = p.roleOn(t, conn, `select 1`, ask)
			if err := p.request.QueryRow(WithViewer(ctx, Viewer{}), `select current_user::text`).Scan(&withoutReader); err != nil {
				t.Fatal(err)
			}
			got[closed] = withoutReader
			for form, role := range want {
				if got[form] != role {
					t.Errorf("%s, %s works as %s, want %s", when, form, got[form], role)
				}
			}
		}
		forms("where nothing is hidden", map[string]string{unset: RequestRole, emptied: RequestRole, closed: RequestRole})
		p.choose(t, hasReader, `true`)
		forms("control: without the condition", map[string]string{unset: OpenRole, emptied: OpenRole, closed: OpenRole})
		p.choose(t, hasReader, `current_setting('dispatch.viewer_open', true) is not null`)
		forms("control: where a setting alone counts as a reader", map[string]string{unset: RequestRole, emptied: OpenRole, closed: OpenRole})
	})

	t.Run("the step is not this build's", func(t *testing.T) {
		t.Parallel()
		p := newRoleProof(t)
		answers := func(when, want string) {
			t.Helper()
			for _, step := range []any{3, 0, -1, nil} {
				role := p.roleOn(t, p.request.pool, setsReader,
					`select set_config('role', public.dispatch_role_for_build($1), true)`, step)
				if role != want {
					t.Errorf("%s, step %v works as %s, want %s", when, step, role, want)
				}
			}
		}
		answers("where nothing is hidden", RequestRole)
		p.choose(t, ownStep, `when`)
		answers("control: with every later step taken for this build's", OpenRole)
	})
}

// TestAPrivateProjectAloneLeavesARequestWithTheRoleOfTheSwitch: the server's own checks hide a private project while the
// switch is off, so they are told of it in each state. The control gives the function a condition about projects, and the
// policies then judge in the same state.
func TestAPrivateProjectAloneLeavesARequestWithTheRoleOfTheSwitch(t *testing.T) {
	t.Parallel()
	enter := func(statement string) func(*testing.T, *roleProof) {
		return func(t *testing.T, p *roleProof) { p.exec(t, statement) }
	}
	for _, c := range []struct {
		state     string
		enter     func(*testing.T, *roleProof)
		condition string
		hidden    []int
	}{
		{"a project is private", enter(`update projects set visibility = 'private' where key = 'PRIV'`), nonePrivate, []int{2}},
		{"a project is being prepared", enter(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PRIV', 1, 'cancelled', 'owner@example.com', now()), ('PRIV', 2, 'preparing', 'owner@example.com', now())`), nonePrepared, []int{2}},
		{"a project's preparation is committed", enter(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PRIV', 1, 'committed', 'owner@example.com', now())`), nonePrepared, []int{2}},
		{"a restored database holds a private project", func(t *testing.T, p *roleProof) {
			plant(t, p.system, "projects", map[string]any{"key": "RESTORED", "visibility": "private", "owner": "owner@example.com"})
			p.exec(t, `insert into rls_probe values (4, 'RESTORED')`)
		}, nonePrivate, []int{2, 4}},
	} {
		t.Run(c.state, func(t *testing.T) {
			t.Parallel()
			p := newRoleProof(t)
			c.enter(t, p)
			p.require(t, "where "+c.state, OpenRole, c.hidden...)
			p.requireEarlier(t, "where "+c.state, "none")
			p.requireMayHide(t, "where "+c.state, false)
			p.requirePrivacyActive(t, "where "+c.state, true)
			p.choose(t, switchIsOff, switchIsOff+" and "+c.condition)
			p.require(t, "control: with a condition about projects, where "+c.state, RequestRole, c.hidden...)
			p.requireEarlier(t, "control: with a condition about projects, where "+c.state, RequestRole)
		})
	}
}

type connecting interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

const setsReader = `select set_config('dispatch.viewer_open', 'true', true)`

func (p *roleProof) roleOn(t *testing.T, on connecting, first, last string, arguments ...any) string {
	t.Helper()
	var role string
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, on, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, first); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, last, arguments...); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
	}); err != nil {
		t.Fatal(err)
	}
	return role
}

// TestTheNextTransactionAsksAgainWhateverAConnectionKept: an answer from before the switch, or from before a person was
// limited, must not live on in a pooled connection, in a prepared statement with a generic plan or in the plan that the
// function keeps after a few calls. Each control keeps the answer in that place. The server drops every plan of a connection
// that falls behind the other sessions' changes of the catalogue, so a control may need more than one connection.
func TestTheNextTransactionAsksAgainWhateverAConnectionKept(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ name, statement string }{
		{"the switch is turned on", `update row_security_switch set turned_on_at = now()`},
		{"a person is limited", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`},
	} {
		for _, kept := range []struct{ name, prepare, ask, keeps, keptAsk string }{
			{name: "a pooled connection", prepare: `select 1`, ask: `select ` + requestRoleSQL,
				keeps:   `select set_config('dispatch.kept_for_good', public.dispatch_role_for_build(2), false)`,
				keptAsk: `select set_config('role', current_setting('dispatch.kept_for_good'), true)`},
			{name: "a prepared statement", prepare: `prepare next_role as select ` + requestRoleSQL, ask: `execute next_role`,
				keeps:   `alter function public.dispatch_role_for_build(integer) immutable`,
				keptAsk: `execute next_role`},
		} {
			t.Run(kept.name+" from before "+change.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				after := func(control bool) string {
					p := newRoleProof(t)
					conn := p.requestConnection(t)
					ask := kept.ask
					if control {
						ask = kept.keptAsk
						if strings.HasPrefix(kept.keeps, "alter") {
							p.exec(t, kept.keeps)
						} else {
							p.roleOn(t, conn, setsReader, kept.keeps)
						}
					}
					for _, statement := range []string{`set plan_cache_mode = force_generic_plan`, kept.prepare} {
						if _, err := conn.Exec(ctx, statement); err != nil {
							t.Fatal(err)
						}
					}
					for range 10 {
						if role := p.roleOn(t, conn, setsReader, ask); role != OpenRole {
							t.Fatalf("before the change the connection works as %s, want %s", role, OpenRole)
						}
					}
					p.exec(t, change.statement)
					return p.roleOn(t, conn, setsReader, ask)
				}
				if role := after(false); role != RequestRole {
					t.Errorf("after %s, the connection works as %s, want %s", change.name, role, RequestRole)
				}
				const tries = 5
				for try := 1; after(true) != OpenRole; try++ {
					if try == tries {
						t.Fatalf("control: with the answer kept, after %s, none of %d connections works as %s", change.name, tries, OpenRole)
					}
				}
			})
		}
	}
}

// TestEachWayOfARequestWorksAsTheRoleOfItsOwnTime: whatever a request sends its statements through, it asks for its role
// when it sends them, on a pool that served requests before the change.
func TestEachWayOfARequestWorksAsTheRoleOfItsOwnTime(t *testing.T) {
	t.Parallel()
	const current = `select current_user::text`
	for _, change := range []struct{ name, begin, end string }{
		{"the switch is turned on", `update row_security_switch set turned_on_at = now()`, `update row_security_switch set turned_on_at = null`},
		{"a person is limited", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`, `update people set member_kind = 'full'`},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			p := newRoleProof(t)
			refreshed := WithTransactionViewerSource(p.outsider, func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
				viewer, err := Prepare(Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true})
				return ctx, viewer, err
			})
			inTransaction := func(ctx context.Context, options pgx.TxOptions) (role string, err error) {
				tx, err := p.request.BeginTx(ctx, options)
				if err != nil {
					return "", err
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				return role, tx.QueryRow(ctx, current).Scan(&role)
			}
			ways := map[string]func() (string, error){
				"a statement on the pool": func() (role string, err error) {
					return role, p.request.QueryRow(p.outsider, current).Scan(&role)
				},
				"a batch": func() (role string, err error) {
					batch := &pgx.Batch{}
					batch.Queue(`select 1`)
					batch.Queue(current).QueryRow(func(row pgx.Row) error { return row.Scan(&role) })
					return role, p.request.SendBatch(p.outsider, batch).Close()
				},
				"a transaction": func() (string, error) { return inTransaction(p.outsider, pgx.TxOptions{}) },
				"a snapshot that refreshes its grants": func() (string, error) {
					return inTransaction(refreshed, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				},
			}
			works := func(when, want string) {
				t.Helper()
				for name, way := range ways {
					if role, err := way(); err != nil || role != want {
						t.Errorf("%s, %s works as %q (%v), want %s", when, name, role, err, want)
					}
				}
			}
			works("with the switch off and nobody limited", OpenRole)
			p.exec(t, change.begin)
			works("once "+change.name, RequestRole)
			p.exec(t, change.end)
			works("once that ended", OpenRole)
		})
	}
}

func (p *roleProof) requestConnection(t *testing.T) *pgxpool.Conn {
	t.Helper()
	config := p.request.pool.Config()
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	return conn
}

// TestASnapshotFromBeforeTheSwitchReadsNothingWrittenAfterIt: a transaction keeps the role that it got, so one that
// reads one snapshot goes on as dispatch_open. It reads what no policy hid when it began, and no row from after that. The
// next transaction works as dispatch_app.
func TestASnapshotFromBeforeTheSwitchReadsNothingWrittenAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newRoleProof(t)
	read := func(tx pgx.Tx) (role string, ids []int) {
		t.Helper()
		if err := tx.QueryRow(p.outsider, roleAndRows).Scan(&role, &ids); err != nil {
			t.Fatal(err)
		}
		return role, ids
	}
	begin := func(level pgx.TxIsoLevel) pgx.Tx {
		t.Helper()
		tx, err := p.request.BeginTx(p.outsider, pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}
	snapshot, latest := begin(pgx.RepeatableRead), begin(pgx.ReadCommitted)
	if role, ids := read(snapshot); role != OpenRole || !slices.Equal(ids, []int{1, 2, 3}) {
		t.Fatalf("before the switch the snapshot works as %s and reads %v", role, ids)
	}
	p.exec(t, `update projects set visibility = 'private' where key = 'PRIV'`)
	p.exec(t, `update row_security_switch set turned_on_at = now()`)
	p.exec(t, `insert into rls_probe values (5, 'PRIV')`)
	if role, ids := read(snapshot); role != OpenRole || !slices.Equal(ids, []int{1, 2, 3}) {
		t.Errorf("after the switch the snapshot works as %s and reads %v, want %s and [1 2 3], as before", role, ids, OpenRole)
	}
	p.require(t, "after the switch", RequestRole, 2, 5)
	if _, ids := read(latest); !slices.Contains(ids, 5) {
		t.Errorf("control: an open transaction that reads the latest rows reads %v, want row 5 among them: no write that limits a person would then have to wait for it", ids)
	}
}

// TestAnOwnerStepGivesBackTheRoleThatItsTransactionGot, also where the step fails and where the switch was turned on in
// between: the transaction asked once, at its start.
func TestAnOwnerStepGivesBackTheRoleThatItsTransactionGot(t *testing.T) {
	t.Parallel()
	const current = `select current_user::text`
	steps := map[string]func(ctx context.Context, tx pgx.Tx, role *string) error{
		"an operation": func(ctx context.Context, tx pgx.Tx, role *string) error {
			return AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { return tx.QueryRow(ctx, current).Scan(role) })
		},
		"an operation that fails": func(ctx context.Context, tx pgx.Tx, role *string) error {
			failure := errors.New("refused")
			err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
				if err := tx.QueryRow(ctx, current).Scan(role); err != nil {
					return err
				}
				return failure
			})
			if errors.Is(err, failure) {
				return nil
			}
			return errors.Join(errors.New("the operation did not fail as it was told to"), err)
		},
		"a statement that fails in a savepoint": func(ctx context.Context, tx pgx.Tx, role *string) error {
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			if err := AsOwner(ctx, savepoint, probeRule, func(tx pgx.Tx) error {
				if err := tx.QueryRow(ctx, current).Scan(role); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `select 1/0`)
				return err
			}); err == nil {
				return errors.New("the statement did not fail")
			}
			if err := savepoint.Rollback(ctx); !errors.Is(err, pgx.ErrTxClosed) {
				return fmt.Errorf("the failed step left its savepoint open: %w", err)
			}
			return nil
		},
		"queued writes": func(ctx context.Context, tx pgx.Tx, role *string) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				QueueAsOwner(b, probeRule, func(b *WriteBatch) {
					b.Queue("note the role", `insert into rls_probe values (9, current_user) on conflict (id) do update set project_key = excluded.project_key`)
				})
				*role = ""
				return nil
			})
		},
		"a queued read": func(ctx context.Context, tx pgx.Tx, role *string) error {
			batch := &pgx.Batch{}
			if err := QueueReadAsOwner(ctx, tx, batch, probeRule, func(b *pgx.Batch) {
				b.Queue(current).QueryRow(func(row pgx.Row) error { return row.Scan(role) })
			}); err != nil {
				return err
			}
			return tx.SendBatch(ctx, batch).Close()
		},
		"a read": func(ctx context.Context, tx pgx.Tx, role *string) error {
			return AsOwnerIn(ctx, tx, probeRule, func(q Queryer) error { return q.QueryRow(ctx, current).Scan(role) })
		},
	}
	for _, on := range []bool{false, true} {
		p := newRoleProof(t)
		want := OpenRole
		if on {
			p.exec(t, `update row_security_switch set turned_on_at = now()`)
			want = RequestRole
		}
		for name, step := range steps {
			p.exec(t, `update row_security_switch set turned_on_at = `+map[bool]string{false: `null`, true: `now()`}[on])
			tx, err := p.request.Begin(p.outsider)
			if err != nil {
				t.Fatal(err)
			}
			p.exec(t, `update row_security_switch set turned_on_at = now()`)
			var during, after string
			if err := step(p.outsider, tx, &during); err != nil {
				t.Errorf("switch on %t, %s: %v", on, name, err)
			} else if err := tx.QueryRow(p.outsider, current).Scan(&after); err != nil || after != want || during == want {
				t.Errorf("switch on %t, %s works as %q and leaves the transaction with %q (%v), want the owner and then %s", on, name, during, after, err, want)
			}
			if err := tx.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestAnOwnerStepGivesBackOnlyARoleThatTheFunctionAnswers: the owner's name and a name that nobody knows count as lost.
func TestAnOwnerStepGivesBackOnlyARoleThatTheFunctionAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const current = `select current_user::text`
	p := newRoleProof(t)
	owner := p.system.Pool.Config().ConnConfig.User
	for stored, want := range map[string]string{
		"": RequestRole, "rls_no_such_role": RequestRole, owner: RequestRole, RequestRole: RequestRole, OpenRole: OpenRole, "none": owner,
	} {
		tx, err := p.request.Begin(p.outsider)
		if err != nil {
			t.Fatal(err)
		}
		var before, after string
		if err := tx.QueryRow(p.outsider, current).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if err := AsOwner(p.outsider, tx, probeRule, func(tx pgx.Tx) error {
			_, err := tx.Exec(p.outsider, `select set_config('dispatch.request_role', $1, true)`, stored)
			return err
		}); err != nil {
			t.Fatalf("with %q stored: %v", stored, err)
		}
		if err := tx.QueryRow(p.outsider, current).Scan(&after); err != nil || before != OpenRole || after != want {
			t.Errorf("with %q stored, a transaction of %s works as %s (%v) after an owner step, want %s", stored, before, after, err, want)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	conn := p.requestConnection(t)
	var unset bool
	if err := conn.QueryRow(ctx, `select current_setting('dispatch.request_role', true) is null`).Scan(&unset); err != nil || !unset {
		t.Fatalf("a new connection has a stored role (%v), so it cannot show what null gives", err)
	}
	if role := p.roleOn(t, conn, `select 1`, `select `+keptRoleSQL); role != RequestRole {
		t.Errorf("with null stored, a transaction works as %s, want %s", role, RequestRole)
	}
}

// TestAnOlderServerStaysTheOwnerAfterAnOwnerStep: the function answers none for an older step, since later migrations take
// rights that such a build still uses.
func TestAnOlderServerStaysTheOwnerAfterAnOwnerStep(t *testing.T) {
	t.Parallel()
	p := newRoleProof(t)
	p.choose(t, `'dispatch_open'`, `'none'`)
	p.exec(t, `revoke insert on rls_probe from `+RequestRole)
	if err := p.request.QueryRow(p.outsider, `insert into rls_probe values (6, 'PUB') returning id`).Scan(new(int)); err != nil {
		t.Fatalf("before an owner step an older server cannot write to a table whose right is gone: %v", err)
	}
	tx, err := p.request.Begin(p.outsider)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := AsOwner(p.outsider, tx, probeRule, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(p.outsider, `insert into rls_probe values (7, 'PUB')`); err != nil {
		t.Errorf("after an owner step an older server cannot write to a table whose right is gone: %v", err)
	}
}

// TestAnOwnerStepLeavesNoSavepointOpen: a rollback to a savepoint also takes the role back to what it was there.
func TestAnOwnerStepLeavesNoSavepointOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newRoleProof(t)
	const current = `select current_user::text`
	savepoint := func(end func(pgx.Tx) error) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			savepoint, err := tx.Begin(p.outsider)
			if err != nil {
				return err
			}
			return end(savepoint)
		}
	}
	leave := func(pgx.Tx) error { return nil }
	for _, c := range []struct {
		name    string
		step    func(pgx.Tx) error
		refused bool
	}{
		{name: "a savepoint that stays open", step: savepoint(leave), refused: true},
		{name: "a savepoint that stays open in one that ends", step: savepoint(func(tx pgx.Tx) error {
			return errors.Join(savepoint(leave)(tx), tx.Commit(p.outsider))
		})},
		{name: "a savepoint that is released", step: savepoint(func(tx pgx.Tx) error { return tx.Commit(p.outsider) })},
		{name: "a savepoint that is rolled back", step: savepoint(func(tx pgx.Tx) error { return tx.Rollback(p.outsider) })},
	} {
		tx, err := p.request.Begin(p.outsider)
		if err != nil {
			t.Fatal(err)
		}
		err = AsOwner(p.outsider, tx, probeRule, c.step)
		var role string
		read := tx.QueryRow(p.outsider, current).Scan(&role)
		if c.refused {
			if err == nil || !strings.Contains(err.Error(), "left a savepoint open") || !errors.Is(read, pgx.ErrTxClosed) {
				t.Errorf("%s: the step ends with %v and the transaction works as %q (%v), want a refusal and the transaction closed", c.name, err, role, read)
			}
			continue
		}
		if err != nil || read != nil || role != OpenRole {
			t.Errorf("%s: the step ends with %v and the transaction works as %q (%v), want %s", c.name, err, role, read, OpenRole)
		}
		_ = tx.Rollback(ctx)
	}

	for _, c := range []struct {
		name, refusal string
		next          func(outer pgx.Tx) error
	}{
		{"the savepoint that the step began in ends", "give the transaction its role back", leave},
		{"another savepoint stays open after it", "left a savepoint open", savepoint(leave)},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := p.request.Begin(p.outsider)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			inner, err := tx.Begin(p.outsider)
			if err != nil {
				t.Fatal(err)
			}
			err = AsOwner(p.outsider, inner, probeRule, func(pgx.Tx) error {
				return errors.Join(inner.Commit(p.outsider), c.next(tx))
			})
			var role string
			read := tx.QueryRow(p.outsider, current).Scan(&role)
			if err == nil || !strings.Contains(err.Error(), c.refusal) || !errors.Is(read, pgx.ErrTxClosed) {
				t.Errorf("the step ends with %v and the transaction works as %q (%v), want %q and the transaction closed", err, role, read, c.refusal)
			}
		})
	}

	t.Run("control: a savepoint that the store does not know brings the owner back", func(t *testing.T) {
		tx, err := p.request.Begin(p.outsider)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var role string
		if err := AsOwner(p.outsider, tx, probeRule, func(tx pgx.Tx) error {
			err := tx.QueryRow(p.outsider, current).Scan(&role)
			_, unknown := pgxConnOf(tx).Exec(p.outsider, `savepoint left_open`)
			return errors.Join(err, unknown)
		}); err != nil || IsRequestRole(role) {
			t.Fatalf("the step ends with %v and worked as %q, want the tables' owner", err, role)
		}
		if err := tx.QueryRow(p.outsider, current).Scan(&role); err != nil || role != OpenRole {
			t.Fatalf("after the step the transaction works as %q (%v), want %s", role, err, OpenRole)
		}
		if _, err := pgxConnOf(tx).Exec(p.outsider, `rollback to savepoint left_open`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(p.outsider, current).Scan(&role); err != nil || IsRequestRole(role) {
			t.Errorf("the transaction works as %q (%v), want the tables' owner: a savepoint that stays open would then be harmless", role, err)
		}
	})
}

// TestACancelledRequestLeavesNoRoleToTheNext: the server ends a request whose caller went away in the middle of a statement
// or of an owner step. Each connection of the pool then works as the role that hides, and the next request asks again.
func TestACancelledRequestLeavesNoRoleToTheNext(t *testing.T) {
	t.Parallel()
	const slow = `select pg_sleep(30)`
	for name, request := range map[string]func(p *roleProof, ctx context.Context, cancel context.CancelFunc) error{
		"in a statement on the pool": func(p *roleProof, ctx context.Context, cancel context.CancelFunc) error {
			time.AfterFunc(50*time.Millisecond, cancel)
			_, err := p.request.Exec(ctx, slow)
			return err
		},
		"in a statement of an owner step": func(p *roleProof, ctx context.Context, cancel context.CancelFunc) error {
			return pgx.BeginFunc(ctx, p.request, func(tx pgx.Tx) error {
				return AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
					time.AfterFunc(50*time.Millisecond, cancel)
					_, err := tx.Exec(ctx, slow)
					return err
				})
			})
		},
		"between two statements of an owner step": func(p *roleProof, ctx context.Context, cancel context.CancelFunc) error {
			return pgx.BeginFunc(ctx, p.request, func(tx pgx.Tx) error {
				return AsOwner(ctx, tx, probeRule, func(pgx.Tx) error {
					cancel()
					return nil
				})
			})
		},
		"between two statements of a transaction": func(p *roleProof, ctx context.Context, cancel context.CancelFunc) error {
			return pgx.BeginFunc(ctx, p.request, func(tx pgx.Tx) error {
				cancel()
				_, err := tx.Exec(ctx, `select 1`)
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRoleProof(t)
			for range 3 {
				ctx, cancel := context.WithCancel(p.outsider)
				if err := request(p, ctx, cancel); !errors.Is(err, context.Canceled) {
					t.Errorf("the request ends with %v, want it cancelled", err)
				}
				cancel()
			}
			p.require(t, "after it", OpenRole, 2)
			p.exec(t, `update row_security_switch set turned_on_at = now()`)
			p.require(t, "after it, with the switch on", RequestRole, 2)

			ctx := context.Background()
			var held []*pgxpool.Conn
			defer func() {
				for _, conn := range held {
					conn.Release()
				}
			}()
			for range p.request.pool.Config().MaxConns {
				conn, err := p.request.pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				held = append(held, conn)
				var role, reader string
				if err := conn.QueryRow(ctx, `select current_user::text, coalesce(current_setting('dispatch.viewer_person', true), '')`).Scan(&role, &reader); err != nil || role != RequestRole || reader != "" {
					t.Errorf("between two requests a connection works as %q for the reader %q (%v), want %s and none", role, reader, err, RequestRole)
				}
			}
		})
	}
}

// TestTheServerChecksEachRoleThatARequestCanGet: a role that the login may not take, or that owns what a policy protects,
// stops the server and not each request.
func TestTheServerChecksEachRoleThatARequestCanGet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newRoleProof(t)
	for role, request := range map[string]bool{RequestRole: true, OpenRole: true, "none": false, "": false, p.system.Pool.Config().ConnConfig.User: false} {
		if IsRequestRole(role) != request {
			t.Errorf("IsRequestRole(%q) = %t, want %t", role, !request, request)
		}
		if request {
			if err := checkRoleOfRequests(ctx, p.request.pool, role); err != nil {
				t.Errorf("%s: %v", role, err)
			}
		}
	}
	if err := checkRoleOfRequests(ctx, p.request.pool, "rls_no_such_role"); err == nil || !strings.Contains(err.Error(), "rls_no_such_role") {
		t.Errorf("a role that does not exist: %v, want a refusal that names it", err)
	}
	owner := "rls_owner_" + randomDatabaseSuffix(t)
	p.exec(t, `create role `+owner+` nologin; grant create on schema public to `+owner+`; alter table rls_probe owner to `+owner)
	t.Cleanup(func() {
		p.exec(t, `alter table rls_probe owner to session_user; revoke all on schema public from `+owner+`; drop role `+owner)
	})
	if err := checkRoleOfRequests(ctx, p.request.pool, owner); err == nil || !strings.Contains(err.Error(), "owns 2 relations of schema public") {
		t.Errorf("a role that owns a table: %v, want a refusal", err)
	}
}

// IsRequestRole reports whether role, the current_user of a statement, is one that a request works as, and so neither the
// tables' owner nor another login.
func IsRequestRole(role string) bool { return slices.Contains(requestRoles, role) }
