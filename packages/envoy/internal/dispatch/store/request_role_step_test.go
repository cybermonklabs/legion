package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func nameRequestRole(t *testing.T, system *Store, answer string) {
	t.Helper()
	execFixture(t, context.Background(), system, "name the request role", `
		create or replace function public.dispatch_role_for_build(build_step integer) returns text
		language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
		as $$ begin `+answer+`; end $$`)
}

func asLimitedLogin(t *testing.T, system *Store, request *Pool) *Pool {
	t.Helper()
	ctx := context.Background()
	var superuser bool
	if err := system.Pool.QueryRow(ctx, `select rolsuper from pg_roles where rolname = session_user`).Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if !superuser {
		return request
	}
	login := "rls_login_" + randomDatabaseSuffix(t)
	execFixture(t, ctx, system, "make a login", `create role `+login+` nologin nosuperuser`)
	t.Cleanup(func() { execFixture(t, ctx, system, "drop the login", `drop role `+login) })
	execFixture(t, ctx, system, "let the login take the request role", `grant dispatch_app to `+login+` with set true, inherit false`)
	config := request.pool.Config()
	connected := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if err := connected(ctx, conn); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, `set session authorization `+login+`; set role `+RequestRole)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Pool{pool: pool, roles: request.roles, poolSizes: request.poolSizes, request: request.request}
}

func TestARequestIsRefusedWhereItsRoleCannotBeTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system, request := openRequestProbe(t)
	viewer := WithViewer(ctx, Viewer{Person: "carol@example.com", Sees: []string{"PUB"}})
	closed := "rls_closed_" + randomDatabaseSuffix(t)
	execFixture(t, ctx, system, "make a role that the login may not take", `create role `+closed+` nologin`)
	t.Cleanup(func() { execFixture(t, ctx, system, "drop the role", `drop role `+closed) })
	limited := asLimitedLogin(t, system, request)
	for _, row := range []struct {
		name, answer string
		pool         *Pool
	}{
		{"it raises an error", `raise exception 'the role cannot be read'`, request},
		{"it names a role that does not exist", `return 'rls_no_such_role'`, request},
		{"it names a role that the login may not take", `return '` + closed + `'`, limited},
		{"it is missing", "", request},
	} {
		t.Run(row.name, func(t *testing.T) {
			nameRequestRole(t, system, `return 'dispatch_app'`)
			begin := func() pgx.Tx {
				t.Helper()
				tx, err := row.pool.Begin(viewer)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			ownerStep, ownerBatch := begin(), begin()
			if row.answer == "" {
				execFixture(t, ctx, system, "drop the function", `drop function public.dispatch_role_for_build(integer)`)
			} else {
				nameRequestRole(t, system, row.answer)
			}
			var ids []int
			if err := row.pool.QueryRow(viewer, probeRows).Scan(&ids); err == nil {
				t.Errorf("a statement read %v", ids)
			}
			if tx, err := row.pool.Begin(viewer); err == nil {
				_ = tx.Rollback(ctx)
				t.Error("a transaction began")
			}
			const lockAndSeeTheChange = `select count(*) from rls_probe`
			if err := AsOwner(viewer, ownerStep, probeRule, func(tx pgx.Tx) error {
				return tx.QueryRow(viewer, lockAndSeeTheChange).Scan(new(int))
			}); err == nil {
				t.Error("an operation as the owner gave the transaction back")
			}
			if err := RunWrite(viewer, ownerBatch, func(b *WriteBatch) error {
				QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("read the probe", lockAndSeeTheChange) })
				return nil
			}); err == nil {
				t.Error("queued writes as the owner gave the transaction back")
			}
			for name, tx := range map[string]pgx.Tx{"the operation": ownerStep, "the queued writes": ownerBatch} {
				if err := tx.QueryRow(viewer, probeRows).Scan(&ids); err == nil {
					t.Errorf("the transaction of %s read %v", name, ids)
				}
			}
		})
	}
}

func TestARequestWorksAsTheRequestRoleWhereTheDatabaseNamesNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system, request := openRequestProbe(t)
	nameRequestRole(t, system, `return null`)
	viewer := WithViewer(ctx, Viewer{Person: "carol@example.com", Sees: []string{"PUB"}})
	if got := readProbe(t, viewer, request); !slices.Equal(got, []int{1}) {
		t.Errorf("a request reads %v, want [1]", got)
	}
	conn, err := pgx.ConnectConfig(ctx, system.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `set role `+RequestRole); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, statement string
		request         bool
	}{
		{"the statement of a request", switchBackSQL, true},
		{"the same with the null name taken as it is", `select set_config('role', public.dispatch_role_for_build(1), true)`, false},
	} {
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, row.statement); err != nil {
				return err
			}
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
				return err
			}
			if (role == RequestRole) != row.request {
				t.Errorf("%s leaves the transaction with the role %s", row.name, role)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEachStepOfTheBuildNamesTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system, request := openRequestProbe(t)
	for name, pool := range map[string]*Pool{"the owner": system.Pool, "the request role": request} {
		for _, step := range []any{1, 0, -1, 999, nil} {
			var role *string
			if err := pool.QueryRow(WithViewer(ctx, Viewer{}), `select public.dispatch_role_for_build($1)`, step).Scan(&role); err != nil {
				t.Errorf("%s asks for step %v: %v", name, step, err)
			} else if role == nil || *role != RequestRole {
				t.Errorf("%s is given %v for step %v, want %s", name, role, step, RequestRole)
			}
		}
	}
}
