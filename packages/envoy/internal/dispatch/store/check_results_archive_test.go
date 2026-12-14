package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestResultArchiveKeepsGrandfatheredChecksWithoutRewritingRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, 20261202192054)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
		 ('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
		 ('7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'ACME-1', 'ACME', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatal(err)
	}
	insert := func(database *store.Store, role string) error {
		_, err := database.Pool.Exec(ctx, `insert into check_results
		 (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		 values ('ACME-1', 'ACME-1', '7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'c1', 1, 'digest', $1, repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')`, role)
		return err
	}
	for _, role := range []string{"-legacy", "controller", "tester", ""} {
		if err := insert(database, role); err != nil {
			t.Fatal(err)
		}
	}
	physical := func(database *store.Store) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select to_jsonb(r)::text from check_results r order by id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var values []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			values = append(values, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return values
	}
	before := physical(database)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := physical(database); !reflect.DeepEqual(before, got) {
		t.Fatalf("additive migration rewrote results: before=%v after=%v", before, got)
	}
	var moved int
	if err := database.Pool.QueryRow(ctx, `select archive_check_results(array(select id from only check_results))`).Scan(&moved); err != nil || moved != 2 {
		t.Fatalf("archive valid rows: moved=%d error=%v", moved, err)
	}
	for _, database := range []*store.Store{database, storetest.Restore(t, database)} {
		if got := physical(database); !reflect.DeepEqual(before, got) {
			t.Fatalf("transfer/restore rewrote grandfathered evidence: before=%v after=%v", before, got)
		}
		var parentValidated bool
		if err := database.Pool.QueryRow(ctx, `select convalidated from pg_constraint where conrelid = 'check_results'::regclass and conname = 'check_results_role_check'`).Scan(&parentValidated); err != nil || parentValidated {
			t.Fatalf("grandfathered parent CHECK changed validity: %t %v", parentValidated, err)
		}
		var protected, protectedBytes, allocatedBytes int64
		if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(sum(pg_column_size(r)), 0), pg_total_relation_size('check_results') from only check_results r where not check_result_archivable(r)`).Scan(&protected, &protectedBytes, &allocatedBytes); err != nil || protected != 2 || protectedBytes == 0 {
			t.Fatalf("grandfathered class: rows=%d row_bytes=%d allocated_hot_bytes=%d error=%v", protected, protectedBytes, allocatedBytes, err)
		}
		t.Logf("grandfathered hot rows=%d physical_row_bytes=%d allocated_hot_bytes=%d; new parent inserts still enforce the NOT VALID CHECK", protected, protectedBytes, allocatedBytes)
		for _, role := range []string{"-legacy", "controller"} {
			var refusal *pgconn.PgError
			if err := insert(database, role); !errors.As(err, &refusal) || refusal.Code != "23514" {
				t.Fatalf("new public-schema role %q was not refused: %v", role, err)
			}
		}
		for _, row := range []struct{ name, sql, state string }{
			{"cold check", `insert into check_results_cold select (jsonb_populate_record(null::check_results, to_jsonb(r) || '{"id":"5c2c92b1-a96c-4a4f-a33a-ab353f10c1e7","role":"controller"}')).* from only check_results_cold r limit 1`, "23514"},
			{"cold issue FK", `insert into check_results_cold select (jsonb_populate_record(null::check_results, to_jsonb(r) || '{"id":"5c2c92b1-a96c-4a4f-a33a-ab353f10c1e7","issue_key":"ACME-404"}')).* from only check_results_cold r limit 1`, "23503"},
			{"cold retraction FK", `insert into check_result_retractions_cold (result_id, reason, actor) values ('5c2c92b1-a96c-4a4f-a33a-ab353f10c1e7', 'missing', '{}')`, "23503"},
		} {
			var refusal *pgconn.PgError
			if _, err := database.Pool.Exec(ctx, row.sql); !errors.As(err, &refusal) || refusal.Code != row.state {
				t.Fatalf("%s: got %v want SQLSTATE %s", row.name, err, row.state)
			}
		}
		if _, err := database.Pool.Exec(ctx, `insert into check_result_retractions_cold (result_id, reason, actor) select id, 'preserved cold retraction', '{"kind":"user","id":"alice"}' from only check_results_cold`); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = '7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b'`); err != nil {
			t.Fatal(err)
		}
		var results, retractions int
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from check_results), (select count(*) from check_result_retractions)`).Scan(&results, &retractions); err != nil || results != 0 || retractions != 0 {
			t.Fatalf("artifact cascade left results=%d retractions=%d error=%v", results, retractions, err)
		}
	}
}
