//go:build testhooks

package store_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestWithLiteralsWritesEachValueWherePostgresReadsAParameter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenTestStore(t).Pool
	const sql = `select $1::text, $2::text[], $3::int, $4::text, '$1', $q$ $1 $q$, "$1" -- $1
		from (select 5 as "$1") named where'\' = $5::text /* $2 */`
	text, err := store.WithLiterals(sql, `it's a \ and $1`, []string{`a"b`, `c'd\e`}, 7, nil, `\`)
	if err != nil {
		t.Fatal(err)
	}
	var note, quoted, dollars string
	var list []string
	var number, column int
	var none *string
	if err := pool.QueryRow(ctx, text).Scan(&note, &list, &number, &none, &quoted, &dollars, &column); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	if note != `it's a \ and $1` || !slices.Equal(list, []string{`a"b`, `c'd\e`}) || number != 7 || none != nil || quoted != "$1" || dollars != " $1 " || column != 5 {
		t.Errorf("Postgres read %q, %q, %d, %v, %q, %q and %d from\n%s", note, list, number, none, quoted, dollars, column, text)
	}
	for sql, args := range map[string][]any{
		misreadText:              {escapingValue},
		`select $2`:              {1},
		`select $0`:              {1},
		`select $1, 'unclosed`:   {1},
		`select $1::text`:        {1, 2},
		`select $1 as "no type"`: {struct{ hidden int }{1}},
	} {
		if text, err := store.WithLiterals(sql, args...); err == nil {
			t.Errorf("WithLiterals(%q, %v) = %q, want an error", sql, args, text)
		}
	}
}
