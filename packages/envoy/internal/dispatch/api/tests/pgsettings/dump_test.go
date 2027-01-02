// Package pgsettings is a scratch fixture for INFRA-10293 (branch INFRA-10293-prc-pgsettings-api, not
// for merge). It sits under packages/envoy/internal/dispatch/api/tests beside the Dispatch API test
// packages. Each test prints every pg_settings row of the PostgreSQL server that its target's
// service starts, keyed by the test's name. The printer is the one of
// packages/envoy/internal/pgsettingsfixture, and the test names differ from that package's, so one
// --go run can hold both packages. Under Bazel, svcinit copies the branch line of
// pg_server_in_memory.sh ("PostgreSQL: using ...") into the test's log, so the tests print it no
// second time.
package pgsettings

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// dump prints, for the test t, to standard output:
//
//	PGENV<TAB><test><TAB>TEST_SIZE=<size><TAB>TEST_TARGET=<label>
//	PGSET<TAB><test><TAB>name<TAB>setting<TAB>source<TAB>boot_val<TAB>reset_val, one line a row
//	PGROWS<TAB><test><TAB><rows>
func dump(t *testing.T) {
	t.Helper()
	test := t.Name()
	fmt.Printf("PGENV\t%s\tTEST_SIZE=%s\tTEST_TARGET=%s\n", test, os.Getenv("TEST_SIZE"), os.Getenv("TEST_TARGET"))

	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatal("LEGION_TEST_PG_DSN is unset, so no server is known")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(ctx, `select name, setting, source, coalesce(boot_val, ''), coalesce(reset_val, '') from pg_settings order by name`)
	if err != nil {
		t.Fatalf("query pg_settings: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var name, bootVal, resetVal string
		var setting, source *string
		if err := rows.Scan(&name, &setting, &source, &bootVal, &resetVal); err != nil {
			t.Fatalf("scan pg_settings: %v", err)
		}
		fmt.Printf("PGSET\t%s\t%s\t%s\t%s\t%s\t%s\n", test, name, text(setting), text(source), bootVal, resetVal)
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_settings: %v", err)
	}
	if count == 0 {
		t.Fatal("pg_settings gave no row")
	}
	fmt.Printf("PGROWS\t%s\t%d\n", test, count)
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
