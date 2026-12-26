package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDisplayTreeCacheReadsOnlyRequestedVersionAndPairs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	const version = 501
	for _, partition := range []int{version, version + 1} {
		if err := EnsureTextTreePartition(ctx, database.Pool, partition); err != nil {
			t.Fatal(err)
		}
	}
	first, second := sha256.Sum256([]byte("first authorized source")), sha256.Sum256([]byte("second authorized source"))
	if _, err := database.Pool.Exec(ctx, `insert into public.text_trees (sum, mode, version, tree) values
		($1, 0, $3, 'first'::bytea), ($1, 1, $3, 'unrequested mode'::bytea),
		($2, 0, $3, 'unrequested mode'::bytea), ($2, 1, $3, 'second'::bytea),
		($1, 0, $4, 'other version'::bytea)`, first[:], second[:], version, version+1); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		var raw int
		if err := tx.QueryRow(ctx, `select count(*) from public.text_trees`).Scan(&raw); err != nil {
			return err
		}
		if raw != 0 {
			t.Fatalf("request reads %d raw cache rows, want none", raw)
		}
		rows, err := tx.Query(ctx, `select sum, mode, tree
			from public.dispatch_read_display_trees($1, $2::bytea[], $3::smallint[])
			order by mode`, version, [][]byte{first[:], second[:]}, []int16{0, 1})
		if err != nil {
			return err
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var sum, tree []byte
			var mode int16
			if err := row.Scan(&sum, &mode, &tree); err != nil {
				return "", err
			}
			switch mode {
			case 0:
				if !bytes.Equal(sum, first[:]) {
					t.Errorf("mode 0 returned sum %x, want %x", sum, first)
				}
			case 1:
				if !bytes.Equal(sum, second[:]) {
					t.Errorf("mode 1 returned sum %x, want %x", sum, second)
				}
			default:
				t.Errorf("returned unrequested mode %d", mode)
			}
			return string(tree), nil
		})
		if err != nil {
			return err
		}
		if !slices.Equal(got, []string{"first", "second"}) {
			t.Errorf("paired cache read = %q, want first and second only", got)
		}
		for _, modes := range [][]int16{nil, {9}} {
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from public.dispatch_read_display_trees($1, $2::bytea[], $3::smallint[])`,
				version, [][]byte{first[:]}, modes).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				t.Errorf("cache modes %v returned %d rows, want none", modes, count)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDisplayTreeCacheReaderPrivilegesStayNarrow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	const function = "public.dispatch_read_display_trees(integer,bytea[],smallint[])"
	var public, limited, request, rawLimited, definer, pinned bool
	if err := database.Pool.QueryRow(ctx, `select
		has_function_privilege('public'::name, p.oid, 'EXECUTE'),
		has_function_privilege('dispatch_row_limited'::name, p.oid, 'EXECUTE'),
		has_function_privilege('dispatch_app'::name, p.oid, 'EXECUTE'),
		has_table_privilege('dispatch_row_limited'::name, 'public.text_trees', 'SELECT'),
		p.prosecdef, coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false)
		from pg_catalog.pg_proc p where p.oid = $1::regprocedure`, function).
		Scan(&public, &limited, &request, &rawLimited, &definer, &pinned); err != nil {
		t.Fatal(err)
	}
	if public || limited || !request || rawLimited || !definer || !pinned {
		t.Errorf("cache reader privileges PUBLIC=%t limited=%t request=%t rawLimited=%t definer=%t pinned=%t; want false false true false true true",
			public, limited, request, rawLimited, definer, pinned)
	}
	for _, statement := range []string{
		`select * from public.dispatch_read_display_trees(501, '{}'::bytea[], '{}'::smallint[])`,
		`select * from public.text_trees`,
	} {
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_row_limited`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, statement)
			return err
		})
		if !refusedByPolicy(err) {
			t.Errorf("limited reader executing %q returned %v, want SQLSTATE 42501", statement, err)
		}
	}
}
