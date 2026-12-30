package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMendTimes(t *testing.T) {
	file, err := os.ReadFile("replica-issue-hashes.sql")
	if err != nil {
		t.Fatal(err)
	}
	fill, err := os.ReadFile("mend-fill.sql")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, n := range []string{"15100", "45300"} {
		database := storetest.Open(t)
		called := database.Pool.Config().ConnConfig.Copy()
		called.RuntimeParams["options"] = "-c statement_timeout=0 -c lock_timeout=10s"
		conn, err := pgx.ConnectConfig(ctx, called)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if _, err := conn.PgConn().Exec(ctx, strings.ReplaceAll(string(fill), ":n", n)).ReadAll(); err != nil {
			t.Fatal(err)
		}
		var size string
		if err := conn.QueryRow(ctx, `select pg_size_pretty(pg_database_size(current_database()))`).Scan(&size); err != nil {
			t.Fatal(err)
		}
		t.Errorf("TIMES %s sources, %s: filled in %s", n, size, time.Since(began).Round(time.Second))
		rest := string(file)
		for _, part := range []struct{ name, until string }{
			{"pairs, index and first check", "create temporary table source_issues"},
			{"sources and their key", "do $$\ndeclare\n  wrong text;\nbegin\n  select string_agg(replica"},
			{"second check", "with mended as ("},
			{"update and commit", ""},
		} {
			sql := rest
			if part.until != "" {
				var found bool
				if sql, _, found = strings.Cut(rest, part.until); !found {
					t.Fatalf("the file holds no %q", part.until)
				}
				rest = rest[len(sql):]
			}
			began = time.Now()
			results, err := conn.PgConn().Exec(ctx, sql).ReadAll()
			if err != nil {
				t.Fatalf("%s: %v", part.name, err)
			}
			said := ""
			for _, r := range results {
				for _, row := range r.Rows {
					said += " mended " + string(row[0])
				}
			}
			t.Errorf("TIMES %s sources, %s: %s%s", n, part.name, time.Since(began).Round(time.Millisecond), said)
		}
		if err := conn.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
