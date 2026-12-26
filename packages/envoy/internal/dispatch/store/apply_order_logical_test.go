package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestTheApplyOrderTestAlignsColumnsByName(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql": pgdumpFixture(t, "column-order-common.sql"),
		"0003_z.up.sql": pgdumpFixture(t, "column-order-z.sql"),
	}
	seen := map[string]int{}
	result := compareApplyOrders(t, t.Context(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_a.up.sql": pgdumpFixture(t, "column-order-a.sql")}),
		seedStatements("insert into t (id) values (1)"), func(ctx context.Context, order string, store *Store) error {
			var columns []string
			if err := store.Pool.QueryRow(ctx, `select array_agg(attname::text order by attnum)
				from pg_attribute where attrelid = 't'::regclass and attnum > 0 and not attisdropped`).Scan(&columns); err != nil {
				return err
			}
			want := []string{"id", "z_text", "a_text"}
			if order == "fresh" {
				want = []string{"id", "a_text", "z_text"}
			}
			if !slices.Equal(columns, want) {
				return fmt.Errorf("%s columns are %q, want %q", order, columns, want)
			}
			var id int
			var a, z string
			if err := store.Pool.QueryRow(ctx, "select id, a_text, z_text from t").Scan(&id, &a, &z); err != nil {
				return err
			}
			if id != 1 || a != "alpha" || z != "zulu" {
				return fmt.Errorf("%s named row is (%d,%q,%q), want (1,alpha,zulu)", order, id, a, z)
			}
			seen[order]++
			return nil
		})
	requirePairs(t, result, [2]string{"0002_a.up.sql", "0003_z.up.sql"})
	if seen["deployed"] != 2 || seen["fresh"] != 1 {
		t.Fatalf("observed clones %v, want two deployed and one fresh", seen)
	}
	if result.difference != "" {
		t.Errorf("equal named definitions and values differ only in column placement: %s", result.difference)
	}
}
