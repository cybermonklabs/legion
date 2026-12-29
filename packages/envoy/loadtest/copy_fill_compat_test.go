package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

func fillCompatibilityRows(t *testing.T, db *store.Store, table, order string) []any {
	t.Helper()
	var raw []byte
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(t) order by `+order+`),'[]'::jsonb) from public.`+pgx.Identifier{table}.Sanitize()+` t`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var value []any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func fillCompatibilityExpected(t *testing.T, commit, file string) []any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "fillcompat", commit, file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var value []any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestOldSearchFillMatchesEachTargetWorker(t *testing.T) {
	t.Parallel()
	for _, commit := range fillCompatibilityServers(t) {
		t.Run(commit, func(t *testing.T) {
			t.Parallel()
			db := openFillCompatibilityDatabase(t, commit)
			if err := checkImageMigratedCopyLedger(t.Context(), db.Pool); err != nil {
				t.Fatal(err)
			}
			if err := checkCopyRequiredBehavior(t.Context(), db.Pool); err != nil {
				t.Fatal(err)
			}
			var publicCursor []byte
			if commit == "0840161" {
				if err := db.Pool.QueryRow(t.Context(), `select to_jsonb(f) from public.search_items_fill f`).Scan(&publicCursor); err != nil {
					t.Fatal(err)
				}
			}
			if err := (copyProgress{pool: db.Pool, copyID: "fixture"}).ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := (copyProgress{pool: db.Pool, copyID: "fixture"}).mark(t.Context(), db.Pool, copyStepRebuild, "", 0, nil); err != nil {
				t.Fatal(err)
			}
			writeFillCompatibilityBaseline(t, db)
			var queued int
			if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items_queue`).Scan(&queued); err != nil || queued == 0 {
				t.Fatalf("fixture has no queued source items: %d, %v", queued, err)
			}
			if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil {
				t.Fatal(err)
			}
			got := fillCompatibilityRows(t, db, "search_items", "kind, id")
			want := fillCompatibilityExpected(t, commit, "search-items")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("whole search rows differ: got %#v, want %#v", got, want)
			}
			if len(got) != 10 {
				t.Fatalf("%d search rows, want 2 of each of five kinds", len(got))
			}
			for _, table := range []string{"search_word_counts", "search_word_projects", "search_items_bm25_terms"} {
				got := fillCompatibilityRows(t, db, table, "to_jsonb(t)::text")
				want := fillCompatibilityExpected(t, commit, table)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s whole rows differ: got %#v, want %#v", table, got, want)
				}
			}
			if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items_queue q
				join public.search_items s on s.kind=q.kind and s.id=q.item_id`).Scan(&queued); err != nil || queued != 0 {
				t.Errorf("the server would rewrite %d filled items: %v", queued, err)
			}
			var gone bool
			if err := db.Pool.QueryRow(t.Context(), `select to_regnamespace('loadtest_fills') is null`).Scan(&gone); err != nil || !gone {
				t.Fatalf("harness cursor schema remains: %v, %v", !gone, err)
			}
			if commit == "0840161" {
				var after []byte
				if err := db.Pool.QueryRow(t.Context(), `select to_jsonb(f) from public.search_items_fill f`).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(publicCursor, after) {
					t.Fatal("public server cursor changed")
				}
			} else {
				if err := db.Pool.QueryRow(t.Context(), `select to_regclass('public.search_items_fill') is null`).Scan(&gone); err != nil || !gone {
					t.Fatalf("dropped server cursor recreated: %v", err)
				}
			}
			if _, err := db.Pool.Exec(t.Context(), `update search_items set name='changed control' where kind='issue' and id='FILL-1'`); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(fillCompatibilityRows(t, db, "search_items", "kind, id"), want) {
				t.Fatal("changed-row control was not detected")
			}
			t.Log("all five kinds match the target worker by whole row; changed name control detected")
		})
	}
}

func TestCopyTargetTriggersReplaceTheOtherSixFills(t *testing.T) {
	t.Parallel()
	for _, commit := range fillCompatibilityServers(t) {
		t.Run(commit, func(t *testing.T) {
			t.Parallel()
			db := openFillCompatibilityDatabase(t, commit)
			for _, table := range []string{"document_search", "priority_members", "issue_resolved", "embeddings"} {
				got := fillCompatibilityRows(t, db, table, "to_jsonb(t)::text")
				want := fillCompatibilityExpected(t, commit, table)
				if len(got) != 2 || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s rows at multiple 2: got %#v, want %#v", table, got, want)
				}
			}
			members := fillCompatibilityRows(t, db, "priority_members", "to_jsonb(t)::text")
			resolved := fillCompatibilityRows(t, db, "issue_resolved", "to_jsonb(t)::text")
			if _, err := db.Pool.Exec(t.Context(), `select public.priority_members_recompute(array['FILL-1','FILL-2'],null,false); select public.issue_resolved_recompute(array['FILL-1','FILL-2'],false)`, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(members, fillCompatibilityRows(t, db, "priority_members", "to_jsonb(t)::text")) {
				t.Fatal("live membership recompute changed trigger-written whole rows")
			}
			if !reflect.DeepEqual(resolved, fillCompatibilityRows(t, db, "issue_resolved", "to_jsonb(t)::text")) {
				t.Fatal("live resolved recompute changed trigger-written whole rows")
			}
			var correct bool
			if err := db.Pool.QueryRow(t.Context(), `select not exists(select from embeddings e where e.project_key is distinct from embeddings_owner_project_key(e.kind,e.id))`).Scan(&correct); err != nil || !correct {
				t.Fatalf("embedding owner mismatch: %v", err)
			}
			t.Log("multiple 2: whole document_search, priority_members (all fields/order/hour), issue_resolved and embeddings rows match target-owned triggers")
		})
	}
}

func TestOldFillSQLCompatibilityMatrix(t *testing.T) {
	t.Parallel()
	for _, commit := range fillCompatibilityServers(t) {
		t.Run(commit, func(t *testing.T) {
			t.Parallel()
			db := openFillCompatibilityDatabase(t, commit)
			fills := []struct {
				name, table, reset string
				run                func(context.Context) (int64, error)
			}{
				{"search_items", "search_items", `update public.search_items_fill set kind='',id='',done=false,completed_at=null`, db.FillSearchItems},
				{"document_search", "document_search", `update public.document_search_backfill set artifact_id='00000000-0000-0000-0000-000000000000',done=false`, func(ctx context.Context) (int64, error) { return db.FillDocumentSearch(ctx, versions.HeadForm) }},
				{"embedding_project_key", "embeddings", `update public.embeddings_project_key_backfill set kind='',id='',done=false`, db.FillEmbeddingProjectKeys},
				{"priority_members", "priority_members", `update public.priority_members_fill set cursor='',done=false,migration_xid='1',completed_at=null`, db.FillPriorityMembers},
				{"priority_fields", "priority_members", `update public.priority_members_fields_fill set cursor='',done=false,migration_xid='1',completed_at=null`, db.FillPriorityMembersFields},
				{"priority_order", "priority_members", `update public.priority_members_order_fill set cursor='',done=false,migration_xid='1',completed_at=null`, db.FillPriorityMembersOrder},
				{"issue_resolved", "issue_resolved", `update public.issue_resolved_fill set cursor='',done=false,migration_xid='1',completed_at=null`, db.FillIssueResolved},
			}
			for _, fill := range fills {
				t.Run(fill.name, func(t *testing.T) {
					var cursor bool
					relation := map[string]string{
						"search_items": "search_items_fill", "document_search": "document_search_backfill",
						"embedding_project_key": "embeddings_project_key_backfill", "priority_members": "priority_members_fill",
						"priority_fields": "priority_members_fields_fill", "priority_order": "priority_members_order_fill",
						"issue_resolved": "issue_resolved_fill",
					}[fill.name]
					if err := db.Pool.QueryRow(t.Context(), `select to_regclass($1) is not null`, "public."+relation).Scan(&cursor); err != nil {
						t.Fatal(err)
					}
					if !cursor {
						if _, err := fill.run(t.Context()); err == nil || !strings.Contains(err.Error(), "does not exist") {
							t.Fatalf("old fill on dropped cursor: %v, want missing relation", err)
						}
						t.Log("old operation refuses the target's dropped progress relation")
						return
					}
					var before []any
					if fill.name != "search_items" {
						before = fillCompatibilityRows(t, db, fill.table, "to_jsonb(t)::text")
					}
					if _, err := db.Pool.Exec(t.Context(), fill.reset); err != nil {
						t.Fatal(err)
					}
					if _, err := fill.run(t.Context()); err != nil {
						t.Fatal(err)
					}
					if before != nil && !reflect.DeepEqual(before, fillCompatibilityRows(t, db, fill.table, "to_jsonb(t)::text")) {
						t.Fatal("old fill differs from target trigger-written whole rows")
					}
					t.Log("old SQL runs and keeps target trigger-written whole rows")
				})
			}
		})
	}
}

func TestCopySearchFillRefusesMissingRebuildAndShortRows(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	progress := copyProgress{pool: db.Pool, copyID: "fixture"}
	if err := progress.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := runCopySearchFill(t.Context(), db, "fixture", out); err == nil || !strings.Contains(err.Error(), "rebuild") {
		t.Fatalf("unfinished copy: %v, want rebuild refusal", err)
	}
	if err := progress.mark(t.Context(), db.Pool, copyStepRebuild, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	writeFillCompatibilityBaseline(t, db)
	if err := runCopySearchFill(t.Context(), db, "fixture", out); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `delete from public.search_items where kind='message' and id='50000000-0000-4000-8000-000000000001'`); err != nil {
		t.Fatal(err)
	}
	first := runCopySearchFill(t.Context(), db, "fixture", out)
	if first == nil || !strings.Contains(first.Error(), "message") || !strings.Contains(first.Error(), "expected 2, actual 1") {
		t.Fatalf("short message kind: %v, want count refusal", first)
	}
	if done, err := progress.done(t.Context(), copyStepSearchFill, "", 0); err != nil || done {
		t.Errorf("count failure retains success: %t, %v", done, err)
	}
	t.Log("unfinished rebuild and one missing message are each refused")
	if _, err := db.Pool.Exec(t.Context(), `delete from public.messages where issue_key='FILL-1'`); err != nil {
		t.Fatal(err)
	}
	if again := runCopySearchFill(t.Context(), db, "fixture", out); again == nil || again.Error() != first.Error() {
		t.Fatalf("repeat count failure: %v, want %v", again, first)
	}
	t.Run("source snapshot", func(t *testing.T) {
		db := openFillCompatibilityDatabase(t, "f860341")
		prepareFillFixture(t, db)
		if _, err := db.Pool.Exec(t.Context(), `delete from public.messages where issue_key='FILL-1'`); err != nil {
			t.Fatal(err)
		}
		if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err == nil || !strings.Contains(err.Error(), "source times multiple") {
			t.Fatalf("lost base message: %v, want source snapshot refusal", err)
		}
	})
}

func writeFillCompatibilityBaseline(t *testing.T, db *store.Store) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `insert into public.loadtest_copy_progress (copy_id,step,table_name,replica,record)
	values ('fixture','census','',0,'{"multiple":2,"search_sources":{"issue":1,"document":1,"comment":1,"ask":1,"message":1}}')`); err != nil {
		t.Fatal(err)
	}
}

func TestCopySearchBaselineRequiresRecordedFiveKinds(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	progress := copyProgress{pool: db.Pool, copyID: "fixture"}
	if err := progress.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := copySearchBaseline(t.Context(), db.Pool, "fixture"); err == nil {
		t.Fatal("unrecorded source snapshot was accepted")
	}
	writeFillCompatibilityBaseline(t, db)
	for _, raw := range []string{
		`{"multiple":2}`,
		`{"multiple":0,"search_sources":{"issue":1,"document":1,"comment":1,"ask":1,"message":1}}`,
		`{"multiple":2,"search_sources":{"issue":1,"document":1,"comment":1,"ask":1}}`,
		`{"multiple":2,"search_sources":{"issue":1,"document":1,"comment":1,"ask":1,"message":-1}}`,
		`{"multiple":2,"search_sources":{"issue":1,"document":1,"comment":1,"ask":1,"message":9223372036854775807}}`,
	} {
		if _, err := db.Pool.Exec(t.Context(), `update public.loadtest_copy_progress set record=$1 where copy_id='fixture' and step='census'`, raw); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := copySearchBaseline(t.Context(), db.Pool, "fixture"); err == nil {
			t.Fatalf("invalid source snapshot accepted: %s", raw)
		}
	}
	t.Log("missing, partial, negative, zero-multiple and overflowing source snapshots are refused")
}
