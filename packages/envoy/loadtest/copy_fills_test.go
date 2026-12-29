package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func copyFillsExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func copyFillsDatabase(t *testing.T, comments int) (*store.Store, copyTarget, copyOptions) {
	t.Helper()
	database := storetest.Open(t)
	copyFillsExec(t, database, `insert into projects (key,name,default_assignee) values ('FILL','Fill fixture','alice');
		insert into issues (key,project_key,number,title,created_by,rank) values ('FILL-1','FILL',1,'Glacier Harbour','{"kind":"person","id":"alice"}','a');
		insert into comments (id,issue_key,author,body) select md5(n::text)::uuid,'FILL-1','{"kind":"person","id":"alice"}', 'orchard violin ' || n from generate_series(1,$1::int) n`, pgx.QueryExecModeSimpleProtocol, comments)
	copyFillsExec(t, database, `truncate search_items, search_word_counts cascade;
		update search_word_projects set items=0, listed=false;
		update search_items_fill set kind='',id='',done=false,completed_at=null`)
	opts := copyOptions{CopyID: "fill-test", OutDir: t.TempDir()}
	progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
	if err := progress.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	return database, newStoreTestCopyTarget(t, database), opts
}

func copyFillsSuccess(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	done, err := (copyProgress{pool: database.Pool, copyID: id}).done(t.Context(), "search-fill", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

func copyFillsVersions(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select kind || ':' || id, xmin::text from search_items`)
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{}
	var key, value string
	if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error { versions[key] = value; return nil }); err != nil {
		t.Fatal(err)
	}
	return versions
}

func TestCopyFillsRejectsEachKindsCountMismatch(t *testing.T) {
	for _, kind := range []string{"ask", "comment", "document", "issue", "message"} {
		t.Run(kind, func(t *testing.T) {
			database, target, opts := copyFillsDatabase(t, 1)
			if kind != "issue" && kind != "comment" {
				copyFillsExec(t, database, `insert into search_items(kind,id,written_at,node_kind,node_id) values ($1,'extra',now(),$1,'extra')`, kind)
			}
			copyFillsExec(t, database, `create function omit_fill_kind() returns trigger language plpgsql as $$ begin if new.kind = '`+kind+`' then return null; end if; return new; end $$;
				create trigger omit_fill_kind before insert on search_items for each row execute function omit_fill_kind()`)
			var output bytes.Buffer
			_, err := fillCopySearchItems(t.Context(), target, opts, &output)
			wantExpected, wantActual := "0", "1"
			if kind == "issue" || kind == "comment" {
				wantExpected, wantActual = "1", "0"
			}
			if err == nil || !strings.Contains(err.Error(), kind) || !strings.Contains(err.Error(), wantExpected) || !strings.Contains(err.Error(), wantActual) {
				t.Fatalf("%s mismatch: got %v, want kind and counts %s/%s", kind, err, wantExpected, wantActual)
			}
			if copyFillsSuccess(t, database, opts.CopyID) {
				t.Fatal("failed fill recorded search-fill success")
			}
			raw, readErr := os.ReadFile(filepath.Join(opts.OutDir, "copy-fills.json"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			var record struct{ Expected, Actual map[string]int64 }
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if len(record.Expected) != 5 || len(record.Actual) != 5 || record.Expected[kind] == record.Actual[kind] {
				t.Fatalf("mismatch record: %s", raw)
			}
		})
	}
}

func TestCopyFillsResumesAfterABatchFailure(t *testing.T) {
	database, target, opts := copyFillsDatabase(t, 450)
	copyFillsExec(t, database, `create function stop_fill_batch() returns trigger language plpgsql as $$ begin
		if new.kind='comment' and new.id=(select id::text from comments order by id offset 249 limit 1) then raise exception using errcode='P0001'; end if;
		return new; end $$;
		create trigger stop_fill_batch before insert on search_items for each row execute function stop_fill_batch()`)
	var output bytes.Buffer
	_, err := fillCopySearchItems(t.Context(), target, opts, &output)
	if err == nil {
		t.Fatal("fill did not stop")
	}
	held := copyFillsVersions(t, database)
	if len(held) < 2 || len(held) >= 451 {
		t.Fatalf("stopped with %d rows, want committed and uncommitted batches", len(held))
	}
	if copyFillsSuccess(t, database, opts.CopyID) {
		t.Fatal("stopped fill recorded success")
	}
	if err := requireCopySearchFill(t.Context(), database.Pool, opts.CopyID); err == nil {
		t.Fatal("cursor passed the ready guard")
	}
	var cursors int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from loadtest_copy_progress where copy_id=$1 and step='search-fill-cursor'`, opts.CopyID).Scan(&cursors); err != nil {
		t.Fatal(err)
	}
	if cursors == 0 {
		t.Fatal("committed batch has no durable cursor")
	}
	copyFillsExec(t, database, `drop trigger stop_fill_batch on search_items`)
	if _, err := fillCopySearchItems(t.Context(), target, opts, &output); err != nil {
		t.Fatal(err)
	}
	after := copyFillsVersions(t, database)
	for key, version := range held {
		if after[key] != version {
			t.Errorf("resumed fill rewrote %s", key)
		}
	}
	if len(after) != 451 || !copyFillsSuccess(t, database, opts.CopyID) {
		t.Fatalf("resumed rows=%d success=%t", len(after), copyFillsSuccess(t, database, opts.CopyID))
	}
	if _, err := fillCopySearchItems(t.Context(), target, opts, &output); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(after, copyFillsVersions(t, database)) {
		t.Fatal("successful second run rewrote rows")
	}
	copyFillsExec(t, database, `delete from search_items where kind='comment' and id=(select min(id::text) from comments)`)
	if _, err := fillCopySearchItems(t.Context(), target, opts, &output); err == nil {
		t.Fatal("successful second run did not recheck counts")
	}
	if copyFillsSuccess(t, database, opts.CopyID) {
		t.Fatal("recheck failure retained success")
	}
}

func TestCopyFillsRollsBackRowsWhenItsCursorCannotCommit(t *testing.T) {
	database, target, opts := copyFillsDatabase(t, 2)
	copyFillsExec(t, database, `create function stop_fill_cursor() returns trigger language plpgsql as $$ begin
		if new.step='search-fill-cursor' and new.record->>'id'<>'' then raise exception using errcode='P0001'; end if; return new; end $$;
		create trigger stop_fill_cursor before insert or update on loadtest_copy_progress for each row execute function stop_fill_cursor()`)
	var output bytes.Buffer
	if _, err := fillCopySearchItems(t.Context(), target, opts, &output); err == nil {
		t.Fatal("fill ignored the failed cursor commit")
	}
	if rows := copyFillsVersions(t, database); len(rows) != 0 {
		t.Fatalf("failed cursor commit left %d search rows", len(rows))
	}
	if copyFillsSuccess(t, database, opts.CopyID) {
		t.Fatal("failed cursor commit recorded success")
	}
	copyFillsExec(t, database, `drop trigger stop_fill_cursor on loadtest_copy_progress`)
	if _, err := fillCopySearchItems(t.Context(), target, opts, &output); err != nil {
		t.Fatal(err)
	}
	if rows := copyFillsVersions(t, database); len(rows) != 3 {
		t.Fatalf("resumed fill wrote %d rows", len(rows))
	}
}

type refusingCopyFillTarget struct{ copyTarget }

func (refusingCopyFillTarget) guard(context.Context, copyTargetProbe) (copyTargetInfo, error) {
	return copyTargetInfo{}, fmt.Errorf("refused fixture target")
}

func TestCopyFillsUsesTheCopyTargetGuard(t *testing.T) {
	database, target, opts := copyFillsDatabase(t, 1)
	var output bytes.Buffer
	if _, err := fillCopySearchItems(t.Context(), refusingCopyFillTarget{target}, opts, &output); err == nil {
		t.Fatal("fill bypassed target guard")
	}
	if rows := copyFillsVersions(t, database); len(rows) != 0 {
		t.Fatalf("refused target took %d rows", len(rows))
	}
	dsn := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://dispatch:secret@192.0.2.10/dispatch"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status, _ := runLoadgen([]string{"copy-fills", "-target", "cloudsql", "-dsn-file", dsn, "-instance", "loadtest-copy", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-", "-copy-id", "fixture", "-out", opts.OutDir}, &stdout, &stderr)
	if status == 0 || strings.Contains(stderr.String(), "secret") {
		t.Fatalf("unsafe command: status=%d stderr=%s", status, &stderr)
	}
}
