package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// asksAsStepTwo has the requests of a build of step 1 ask for their role as a build of step 2, which knows OpenRole. The
// function that the migration made goes on under the name dispatch_role_for_step.
const asksAsStepTwo = `
	alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_step;
	create function public.dispatch_role_for_build(build_step integer) returns text
	language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
	as $$ select public.dispatch_role_for_step(case build_step when 1 then 2 else build_step end) $$;
	revoke all on function public.dispatch_role_for_build(integer) from public;
	grant execute on function public.dispatch_role_for_build(integer) to dispatch_app`

func readNames(t *testing.T, q Queryer, statement string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), statement)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

func changeRow(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func plant(t *testing.T, database *Store, table string, values map[string]any) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		var defaults string
		if err := tx.QueryRow(ctx, `
			select coalesce(jsonb_object_agg(a.attname, case t.typcategory
				when 'N' then to_jsonb(0) when 'B' then to_jsonb(false) when 'A' then to_jsonb('{}'::text)
				when 'D' then to_jsonb(now()) when 'U' then case t.typname
					when 'uuid' then to_jsonb(gen_random_uuid()) when 'bytea' then to_jsonb(''::text) else '{}'::jsonb end
				else to_jsonb('x'::text) end), '{}')::text
			from pg_attribute a join pg_type t on t.oid = a.atttypid
			where a.attrelid = ('public.' || $1)::regclass and a.attnum > 0 and a.attnotnull and not a.atthasdef
				and a.attidentity = '' and not a.attisdropped`, table).Scan(&defaults); err != nil {
			return err
		}
		row := map[string]any{}
		if err := json.Unmarshal([]byte(defaults), &row); err != nil {
			return err
		}
		maps.Copy(row, values)
		columns := slices.Sorted(maps.Keys(row))
		encoded, err := json.Marshal(row)
		if err != nil {
			return err
		}
		list := strings.Join(columns, ", ")
		_, err = tx.Exec(ctx, `insert into public.`+table+` (`+list+`) select `+list+` from jsonb_populate_record(null::public.`+table+`, $1::jsonb)`, encoded)
		return err
	})
	if err != nil {
		t.Fatalf("store a row of %s: %v", table, err)
	}
}

func contentWant(t *testing.T, database *Store, statement, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(context.Background(), statement).Scan(&got); err != nil || got != want {
		t.Errorf("%s = %q (%v), want %q", statement, got, err, want)
	}
}

func beginRowSecurityTransaction(t *testing.T, ctx context.Context, database *Store, options pgx.TxOptions) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, options)
	if err != nil {
		t.Fatalf("begin a row-security transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx, tx.Conn().PgConn().PID()
}

func startRowSecurityStatement(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, args ...any) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, err := tx.Exec(ctx, statement, args...)
		answered <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the row-security statement worker to return before transaction cleanup", joined)
	})
	return answered
}
