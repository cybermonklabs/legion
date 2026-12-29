package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestCopyFillsCommandRequiresAnExplicitPlan(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen([]string{"copy-fills", "-h"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String()+stderr.String(), "after-copy-fill") {
		t.Fatalf("copy-fills help: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	code, _ = runLoadgen([]string{"copy-fills"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "requires -image-migrated") {
		t.Fatalf("missing plan: exit %d, stderr %q", code, stderr.String())
	}
	code, _ = runLoadgen([]string{"copy-fills", "-unknown"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("unknown flag: exit %d, want 2", code)
	}
}

func openFillCompatibilityDatabase(t *testing.T, commit string) *store.Store {
	t.Helper()
	admin := os.Getenv("LEGION_TEST_PG_DSN")
	if admin == "" { t.Fatal("LEGION_TEST_PG_DSN is required") }
	dsn := testdb.DatabaseOn(t, admin, "", "fillcompat_test")
	file, err := os.Open(filepath.Join("testdata", "fillcompat", commit, "database.sql.gz"))
	if err != nil { t.Fatal(err) }
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil { t.Fatal(err) }
	defer reader.Close()
	sql, err := io.ReadAll(reader)
	if err != nil { t.Fatal(err) }
	database, err := store.Open(t.Context(), dsn)
	if err != nil { t.Fatal(err) }
	t.Cleanup(database.Pool.Close)
	if _, err := database.Pool.Exec(t.Context(), string(sql), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("restore target %s own migrated fixture: %v", commit, err)
	}
	return database
}

func fillCompatibilityRows(t *testing.T, db *store.Store, table, order string) []any {
	t.Helper()
	var raw []byte
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(t) order by `+order+`),'[]'::jsonb) from public.`+pgx.Identifier{table}.Sanitize()+` t`).Scan(&raw); err != nil { t.Fatal(err) }
	var value []any
	if err := json.Unmarshal(raw, &value); err != nil { t.Fatal(err) }
	return value
}

func fillCompatibilityExpected(t *testing.T, commit, file string) []any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "fillcompat", commit, file+".json"))
	if err != nil { t.Fatal(err) }
	var value []any
	if err := json.Unmarshal(raw, &value); err != nil { t.Fatal(err) }
	return value
}

func TestOldSearchFillMatchesEachTargetWorker(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{"0840161", "e157848"} {
		t.Run(commit, func(t *testing.T) {
			t.Parallel()
			db := openFillCompatibilityDatabase(t, commit)
			var publicCursor []byte
			if commit == "0840161" {
				if err := db.Pool.QueryRow(t.Context(), `select to_jsonb(f) from public.search_items_fill f`).Scan(&publicCursor); err != nil { t.Fatal(err) }
			}
			if err := (copyProgress{pool: db.Pool, copyID: "fixture"}).ensure(t.Context()); err != nil { t.Fatal(err) }
			if err := (copyProgress{pool: db.Pool, copyID: "fixture"}).mark(t.Context(), db.Pool, copyStepRebuild, "", 0, nil); err != nil { t.Fatal(err) }
			if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil { t.Fatal(err) }
			got := fillCompatibilityRows(t, db, "search_items", "kind, id")
			want := fillCompatibilityExpected(t, commit, "search-items")
			if !reflect.DeepEqual(got, want) { t.Fatalf("whole search rows differ: got %#v, want %#v", got, want) }
			if len(got) != 10 { t.Fatalf("%d search rows, want 2 of each of five kinds", len(got)) }
			var gone bool
			if err := db.Pool.QueryRow(t.Context(), `select to_regnamespace('loadtest_fills') is null`).Scan(&gone); err != nil || !gone { t.Fatalf("harness cursor schema remains: %v, %v", !gone, err) }
			if commit == "0840161" {
				var after []byte
				if err := db.Pool.QueryRow(t.Context(), `select to_jsonb(f) from public.search_items_fill f`).Scan(&after); err != nil { t.Fatal(err) }
				if !bytes.Equal(publicCursor, after) { t.Fatal("public server cursor changed") }
			} else {
				if err := db.Pool.QueryRow(t.Context(), `select to_regclass('public.search_items_fill') is null`).Scan(&gone); err != nil || !gone { t.Fatalf("dropped server cursor recreated: %v", err) }
			}
			if _, err := db.Pool.Exec(t.Context(), `update search_items set name='changed control' where kind='issue' and id='FILL-1'`); err != nil { t.Fatal(err) }
			if reflect.DeepEqual(fillCompatibilityRows(t, db, "search_items", "kind, id"), want) { t.Fatal("changed-row control was not detected") }
			t.Log("all five kinds match the target worker by whole row; changed name control detected")
		})
	}
}

func TestCopyTargetTriggersReplaceTheOtherSixFills(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{"0840161", "e157848"} {
		t.Run(commit, func(t *testing.T) {
			t.Parallel()
			db := openFillCompatibilityDatabase(t, commit)
			for _, table := range []string{"document_search", "priority_members", "issue_resolved", "embeddings"} {
				got := fillCompatibilityRows(t, db, table, "to_jsonb(t)::text")
				want := fillCompatibilityExpected(t, commit, table)
				if len(got) != 2 || !reflect.DeepEqual(got, want) { t.Fatalf("%s rows at multiple 2: got %#v, want %#v", table, got, want) }
			}
			members := fillCompatibilityRows(t, db, "priority_members", "to_jsonb(t)::text")
			resolved := fillCompatibilityRows(t, db, "issue_resolved", "to_jsonb(t)::text")
			if _, err := db.Pool.Exec(t.Context(), `select public.priority_members_recompute(array['FILL-1','FILL-2'],null,false); select public.issue_resolved_recompute(array['FILL-1','FILL-2'],false)`, pgx.QueryExecModeSimpleProtocol); err != nil { t.Fatal(err) }
			if !reflect.DeepEqual(members, fillCompatibilityRows(t, db, "priority_members", "to_jsonb(t)::text")) { t.Fatal("live membership recompute changed trigger-written whole rows") }
			if !reflect.DeepEqual(resolved, fillCompatibilityRows(t, db, "issue_resolved", "to_jsonb(t)::text")) { t.Fatal("live resolved recompute changed trigger-written whole rows") }
			var correct bool
			if err := db.Pool.QueryRow(t.Context(), `select not exists(select from embeddings e where e.project_key is distinct from embeddings_owner_project_key(e.kind,e.id))`).Scan(&correct); err != nil || !correct { t.Fatalf("embedding owner mismatch: %v", err) }
			t.Log("multiple 2: whole document_search, priority_members (all fields/order/hour), issue_resolved and embeddings rows match target-owned triggers")
		})
	}
}

