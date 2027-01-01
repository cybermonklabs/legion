//go:build testhooks

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func judgedSearch(t *testing.T, memberKind, filters, steps string) (searchListsReading, measure) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `insert into people (email, member_kind) values ('bob', $1)`, memberKind); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only,
		page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values (gen_random_uuid(), $1, '/api/v1/search', 'user', 'bob', 'test', 'kiwi', false, $2::text::jsonb, true, 20, 0, false, 'keyword', '{}', '{}', $3::text::jsonb, 1000, 'ok', 'test')`,
		startTablesAt.Add(time.Minute), filters, steps); err != nil {
		t.Fatal(err)
	}
	step, end := t.TempDir(), startTablesAt.Add(time.Hour)
	if err := writeIndentedJSON(filepath.Join(step, startTablesFile), startTables{At: startTablesAt, WorkerStart: &unwrittenRows{Table: true}}); err != nil {
		t.Fatal(err)
	}
	if n, err := writeSearchRecords(ctx, &pgxStatsDB{conn: conn}, step, startTablesAt, end); err != nil || n != 1 {
		t.Fatalf("wrote %d search records: %v", n, err)
	}
	r := searchListsOf(step, startTablesAt, end)
	lines := searchListMeasures(r)
	if r == nil || r.Unmeasured != "" || r.Searches != 1 || len(lines) != 1 {
		t.Fatalf("one search reads as %+v with the lines %+v", r, lines)
	}
	return *r, lines[0]
}

func TestASearchOfTheOneListPasses(t *testing.T) {
	if r, line := judgedSearch(t, "full", `{}`, `[{"name": "bm25_read", "us": 5, "outcome": "ok", "path": "one-narrow"}]`); r.OneList != 1 || line.State != measurePass {
		t.Errorf("a search of the one list reads as %+v and is %s", r, line.State)
	}
}

func TestASearchOfAPastTimePassesWithoutAKeywordRead(t *testing.T) {
	if r, line := judgedSearch(t, "full", `{"as_of": "2026-12-01T00:00:00Z"}`, `[{"name": "statement", "us": 5, "outcome": "ok"}]`); r.PastTime != 1 || line.State != measurePass {
		t.Errorf("a search of a past time reads as %+v and is %s", r, line.State)
	}
}

func TestASearchOfARestrictedMemberWhoNamesNoProjectPasses(t *testing.T) {
	if r, line := judgedSearch(t, "restricted", `{}`, `[{"name": "bm25_read", "us": 5, "outcome": "ok", "path": "narrow"}]`); r.Restricted != 1 || line.State != measurePass {
		t.Errorf("a restricted member's search of every project reads as %+v and is %s", r, line.State)
	}
}

func TestASearchThatReadsNoKeywordsPasses(t *testing.T) {
	if r, line := judgedSearch(t, "full", `{}`, `[{"name": "keys", "us": 5, "outcome": "ok"}]`); r.NoKeywordRead != 1 || line.State != measurePass {
		t.Errorf("a search that an issue's key answered reads as %+v and is %s", r, line.State)
	}
}

func TestASearchOfTheKindListsWithoutAReasonIsNoPass(t *testing.T) {
	if r, line := judgedSearch(t, "full", `{}`, `[{"name": "bm25_read", "us": 5, "outcome": "ok", "path": "narrow"}]`); r.WithoutReason != 1 || line.State != measureFail || !line.Gated {
		t.Errorf("a full member's search of the lists of each kind reads as %+v and is %s (gated %t)", r, line.State, line.Gated)
	}
}
