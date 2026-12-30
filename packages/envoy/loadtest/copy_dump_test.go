package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func dumpDataAsCopy(t *testing.T, ctx context.Context, database *store.Store) string {
	t.Helper()
	tables, err := database.Pool.Query(ctx, `select quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'
		order by 1`)
	if err != nil {
		t.Fatalf("list the tables to dump: %v", err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables to dump: %v", err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection to dump: %v", err)
	}
	defer conn.Release()
	var out bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&out, "COPY %s FROM stdin;\n", name)
		if _, err := conn.Conn().PgConn().CopyTo(ctx, &out, "copy "+name+" to stdout"); err != nil {
			t.Fatalf("copy %s to stdout: %v", name, err)
		}
		out.WriteString("\\.\n")
	}
	return out.String()
}

// rowBesideKeys is the SQL of a row t of table as JSON without its stored keys (copyEmptyColumns), which
// the copy empties and a server fills.
func rowBesideKeys(table string) string {
	return "(to_jsonb(t) - '{" + strings.Join(copyEmptyOf(table), ",") + "}'::text[])"
}
