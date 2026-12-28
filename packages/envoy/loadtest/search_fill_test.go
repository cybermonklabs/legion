package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type refusingSearchFillTarget struct{ copyTarget }

func (refusingSearchFillTarget) guard(context.Context, copyTargetProbe) (copyTargetInfo, error) {
	return copyTargetInfo{}, errors.New("search fill target refused")
}

func rowsByKey(t *testing.T, ctx context.Context, database *store.Store, sql string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var key, row string
	if _, err := pgx.ForEachRow(rows, []any{&key, &row}, func() error {
		out[key] = row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func searchRowsOf(t *testing.T, ctx context.Context, database *store.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, sql := range []string{
		`select 'item ' || kind || ' ' || id, to_jsonb(s)::text from search_items s`,
		`select 'word ' || project_key || ' ' || word, items::text from search_word_counts`,
		`select 'project ' || project_key, items::text from search_word_projects`,
	} {
		maps.Copy(out, rowsByKey(t, ctx, database, sql))
	}
	return out
}

func searchItemVersions(t *testing.T, ctx context.Context, database *store.Store) map[string]string {
	t.Helper()
	return rowsByKey(t, ctx, database, `select kind || ' ' || id, xmin::text from search_items`)
}

func requireSameRows(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if got[key] != want[key] {
			t.Errorf("%s: %s is\n%s\nwant the queue worker's\n%s", what, key, got[key], want[key])
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("%s: %s is no row of the queue worker's", what, key)
		}
	}
}

func writeSearchFillSource(t *testing.T, ctx context.Context) (*store.Store, map[string]string) {
	t.Helper()
	database := storetest.Open(t)
	writeResumeCopySource(t, database)
	t.Run("write the long and the named document", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for name, content := range map[string]string{
			"Long_Survey.notes.md": "# Survey\n\n" + strings.Repeat("glacier harbour violin orchard ", 2000),
			"empty.md":             "",
		} {
			body, err := json.Marshal(map[string]any{"name": name, "content": content})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/RES-1/artifacts", string(body))
		}
	})
	for {
		n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
		if searchItemsByKind(t, ctx, database.Pool)[kind] < 4 {
			t.Fatalf("the queue worker wrote %v, want at least four rows of each kind", searchItemsByKind(t, ctx, database.Pool))
		}
	}
	written := searchRowsOf(t, ctx, database)
	emptySearchItems(t, ctx, database)
	return database, written
}

func emptySearchItems(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, sql := range []string{
		`truncate search_items, search_word_counts, search_word_projects cascade`,
		`update search_items_fill set kind = '', id = '', done = false, completed_at = null`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if left := searchRowsOf(t, ctx, database); len(left) != 0 {
		t.Fatalf("the emptied table still holds %d rows", len(left))
	}
}

func TestTheSearchFillWritesTheQueueWorkersRowsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, want := writeSearchFillSource(t, ctx)
	target := newStoreTestCopyTarget(t, database)
	items := countRowsOf(want, "item ")

	if got, err := fillCopySearchItems(ctx, refusingSearchFillTarget{target}); err == nil || !strings.Contains(err.Error(), "search fill target refused") || got.Rows != 0 {
		t.Fatalf("a target the guard refuses was filled: %+v, %v", got, err)
	}
	if left := searchRowsOf(t, ctx, database); len(left) != 0 {
		t.Fatalf("a target the guard refuses took %d rows", len(left))
	}

	got, err := fillCopySearchItems(ctx, target)
	if err != nil || got.Rows != items || got.Seconds <= 0 {
		t.Fatalf("the fill answered %+v (%v), want %d rows and how long it took", got, err, items)
	}
	requireSameRows(t, "after the fill", searchRowsOf(t, ctx, database), want)
	requireBootWorkSettled(t, ctx, database.Pool, "search_items_fill", "search_items_queue")

	before := searchItemVersions(t, ctx, database)
	if got, err := fillCopySearchItems(ctx, target); err != nil || got.Rows != 0 {
		t.Errorf("a second run answered %+v (%v), want no row written", got, err)
	}
	if after := searchItemVersions(t, ctx, database); !maps.Equal(before, after) {
		t.Error("a second run wrote rows of search_items again")
	}
}

func countRowsOf(rows map[string]string, prefix string) int64 {
	var n int64
	for key := range rows {
		if strings.HasPrefix(key, prefix) {
			n++
		}
	}
	return n
}

func TestASearchFillStoppedMidwayResumesToTheSameRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, want := writeSearchFillSource(t, ctx)
	target := newStoreTestCopyTarget(t, database)
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var last string
	if err := database.Pool.QueryRow(ctx, `select id::text from comments order by id desc limit 1`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	exec(`create function stop_the_fill() returns trigger language plpgsql as $$ begin raise exception 'the fill stops here'; end $$`)
	exec(`create trigger stop_the_fill before insert on search_items for each row when (new.id = '` + last + `') execute function stop_the_fill()`)

	stopped, err := fillCopySearchItems(ctx, target)
	if err == nil || !strings.Contains(err.Error(), "the fill stops here") {
		t.Fatalf("the fill answered %+v (%v), want it stopped at the last comment", stopped, err)
	}
	held := searchItemVersions(t, ctx, database)
	byKind := searchItemsByKind(t, ctx, database.Pool)
	if stopped.Rows != int64(len(held)) || byKind["comment"] == 0 || byKind["message"] != 0 {
		t.Fatalf("the stopped fill answered %d rows and left %v, want it stopped inside the comments", stopped.Rows, byKind)
	}
	if done, err := store.SearchItemsFillDone(ctx, database.Pool); err != nil || done {
		t.Fatalf("a stopped fill reads done %t (%v)", done, err)
	}

	exec(`drop trigger stop_the_fill on search_items`)
	resumed, err := fillCopySearchItems(ctx, target)
	if err != nil || resumed.Rows != countRowsOf(want, "item ")-stopped.Rows {
		t.Errorf("the resumed fill answered %+v (%v), want the %d rows the stopped one left", resumed, err, countRowsOf(want, "item ")-stopped.Rows)
	}
	requireSameRows(t, "after the resumed fill", searchRowsOf(t, ctx, database), want)
	after := searchItemVersions(t, ctx, database)
	for key, version := range held {
		if after[key] != version {
			t.Errorf("the resumed fill wrote %s again", key)
		}
	}
}

func TestTwoSearchFillsAtOnceWriteEachRowOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, want := writeSearchFillSource(t, ctx)
	target := newStoreTestCopyTarget(t, database)
	var runs [2]searchFillResult
	var errs [2]error
	var wg sync.WaitGroup
	for i := range runs {
		wg.Go(func() { runs[i], errs[i] = fillCopySearchItems(ctx, target) })
	}
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	if rows := runs[0].Rows + runs[1].Rows; rows != countRowsOf(want, "item ") {
		t.Errorf("two fills at once wrote %d and %d rows, want each of the %d items once", runs[0].Rows, runs[1].Rows, countRowsOf(want, "item "))
	}
	requireSameRows(t, "after two fills at once", searchRowsOf(t, ctx, database), want)
}

func TestTheSearchFillCommandRefusesProductionsInstance(t *testing.T) {
	t.Parallel()
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnFile, []byte("postgres://dispatch:secret@192.0.2.10:5432/dispatch?sslmode=require\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-dsn-file", dsnFile, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-instance-prefix", "loadtest-clone-", "-prod-address", "192.0.2.10"},
			"matches production address 192.0.2.10"},
		{[]string{"-dsn-file", dsnFile}, `unsupported -target ""`},
		{[]string{"-target", "cloudsql"}, "-dsn-file is required"},
		{[]string{"-dsn-file", dsnFile, "-target", "cloudsql", "again"}, "fill-search-items takes flags only"},
	} {
		var out bytes.Buffer
		if err := runSearchFill(c.args, &out); err == nil || !strings.Contains(err.Error(), c.want) || out.Len() != 0 || strings.Contains(err.Error(), "secret") {
			t.Errorf("loadgen fill-search-items %v gave %v and printed %q; want a refusal naming %q, with nothing printed and no password", c.args, err, out.String(), c.want)
		}
	}
}
