package schema_test

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/github/gateway/schema"
	"github.com/sjawhar/legion/github/internal/testpg/testdb"
)

type applied struct {
	version int
	name    string
}

func TestTheSchemaAppliesTwiceAsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testdb.Pool(t, testdb.Database(t, "gateway_schema_twice"))
	for boot := range 2 {
		if err := schema.Apply(ctx, pool); err != nil {
			t.Fatalf("boot %d: %v", boot+1, err)
		}
	}
	if got, want := appliedRows(t, pool), []applied{{1, "0001_gateway"}}; !slices.Equal(got, want) {
		t.Fatalf("gateway.schema_migrations = %v, want %v", got, want)
	}
}

// A crash empties an unlogged table, which costs the validators only savings: each dies with its
// token's generation within the hour anyway. Every other table is logged.
func TestValidatorsAreUnlogged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testdb.Pool(t, testdb.Database(t, "gateway_schema_unlogged"))
	if err := schema.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `select c.relname::text, c.relpersistence::text from pg_class c
		join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'gateway' and c.relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var name, persistence string
		if err := rows.Scan(&name, &persistence); err != nil {
			t.Fatal(err)
		}
		got[name] = persistence
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"installation_tokens": "p", "validators": "u", "repositories": "p", "schema_migrations": "p"}
	if !maps.Equal(got, want) {
		t.Fatalf("tables of schema gateway and their persistence = %v, want %v", got, want)
	}
}

func TestTwoAppliesAtOnceApplyOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databaseURL := testdb.Database(t, "gateway_schema_race")
	pools := []*pgxpool.Pool{testdb.Pool(t, databaseURL), testdb.Pool(t, databaseURL)}
	errs := make([]error, len(pools))
	start := make(chan struct{})
	var done sync.WaitGroup
	for i, pool := range pools {
		done.Go(func() {
			<-start
			errs[i] = schema.Apply(ctx, pool)
		})
	}
	close(start)
	done.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("boot %d: %v", i+1, err)
		}
	}
	if got, want := appliedRows(t, pools[0]), []applied{{1, "0001_gateway"}}; !slices.Equal(got, want) {
		t.Fatalf("gateway.schema_migrations = %v, want %v", got, want)
	}
}

func appliedRows(t *testing.T, pool *pgxpool.Pool) []applied {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select version, name from gateway.schema_migrations order by version")
	if err != nil {
		t.Fatalf("read gateway.schema_migrations: %v", err)
	}
	defer rows.Close()
	var got []applied
	for rows.Next() {
		var row applied
		if err := rows.Scan(&row.version, &row.name); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}
