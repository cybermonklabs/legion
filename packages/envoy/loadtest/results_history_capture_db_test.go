package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// With -pg-file the capture writes, beside its answers and under its label, the distinct failed_by
// log ids of each table of unread facts the database holds with that column, and lists absent a
// table the database does not hold or holds with no failed_by column.
func TestTheCaptureWritesTheUnreadFactsFailedBy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	base := isolatedTestDatabaseURL(t, ctx, database)
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	created := map[string][]string{"commit_holds_unread": {"log-1", "log-2"}, "pull_request_merge_unread": {"log-3"}}
	exec(`create schema unread_fixture`)
	for table, ids := range created {
		exec(`create table unread_fixture.` + table + ` (sha text, failed_by text)`)
		exec(`insert into unread_fixture.` + table + ` values ('x', null)`)
		for _, id := range ids {
			exec(`insert into unread_fixture.` + table + ` values ('a', '` + id + `'), ('b', '` + id + `')`)
		}
	}
	exec(`create table unread_fixture.branch_commit_reads (sha text)`)
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	pg := base + sep + "search_path=unread_fixture"
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := conn.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil || schema != "unread_fixture" {
		t.Fatalf("the fixture's connection reads schema %q (%v), want unread_fixture", schema, err)
	}
	_ = conn.Close(ctx)

	d := newCaptureDispatch(t, "", func(string, string) (int, string) { return http.StatusOK, `{"checks":[],"items":[]}` })
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "pg-url"), []byte(pg+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "head", "-pg-file", filepath.Join(dir, "pg-url"), "-out", filepath.Join(dir, "results-history-answers-head.json")}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "results-history-unread-head.json"))
	if err != nil {
		t.Fatalf("the head capture wrote no unread record under its label: %v", err)
	}
	var rec historyUnreadRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Label != "head" || len(rec.FailedBy) != len(created) {
		t.Errorf("the record is %+v, want the head's, reading the %d tables the fixture made with failed_by", rec, len(created))
	}
	for table, ids := range created {
		if got := rec.FailedBy[table]; !slices.Equal(got, ids) {
			t.Errorf("%s's failed_by is %v, want %v", table, got, ids)
		}
	}
	for _, table := range []string{"branch_commit_reads", "repository_default_branches"} {
		if !slices.Contains(rec.Absent, table) {
			t.Errorf("the record lists %v absent, which lacks %s", rec.Absent, table)
		}
	}
	for _, table := range rec.Absent {
		if _, read := rec.FailedBy[table]; read {
			t.Errorf("the record lists %s both read and absent", table)
		}
	}
}

// The capture reads the merge-state home of unread facts, pull_request_merge_unread.
func TestTheCaptureReadsTheMergeStateUnreadHome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	base := isolatedTestDatabaseURL(t, ctx, database)
	for _, sql := range []string{
		`create schema merge_unread_fixture`,
		`create table merge_unread_fixture.pull_request_merge_unread (repo text, number int, failed_by text not null)`,
		`insert into merge_unread_fixture.pull_request_merge_unread values ('acme/widgets', 7, 'log-m')`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	rec, err := readHistoryUnread(ctx, base+sep+"search_path=merge_unread_fixture", "head")
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.FailedBy["pull_request_merge_unread"]; !slices.Equal(got, []string{"log-m"}) {
		t.Errorf("the record reads %v of pull_request_merge_unread, want its log-m", rec.FailedBy)
	}
}
