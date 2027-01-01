//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
)

func TestTheSweepDeletesARecordPastNinetyDaysWithItsOpenedHits(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "OLD", "Quillbeacon")
	records := apitest.SeedSearchRecords(t, database,
		apitest.SeededSearchRecord{CallerID: "alice", Kinds: []string{"issue"}, Ids: []string{"OLD-1"}},
		apitest.SeededSearchRecord{CallerID: "alice", Kinds: []string{"issue"}, Ids: []string{"OLD-2"}})
	past, kept := records[0], records[1]
	for search, hit := range map[string]string{past: "OLD-1", kept: "OLD-2"} {
		if response := openHit(t, handler, "/api/v2", search, "alice", uuid.NewString(), map[string]any{"kind": "issue", "id": hit, "rank": 1}); response.Code != http.StatusCreated {
			t.Fatalf("alice's opened hit of %s answered %d %s, want 201", search, response.Code, response.Body.String())
		}
	}
	apitest.AgeSearchRecord(t, database, past, "90 days 1 second")
	apitest.AgeSearchRecord(t, database, kept, "89 days")

	if err := apiMoveSearch.SweepSearchRecordsForTest(context.Background(), database.Pool); err != nil {
		t.Fatalf("sweep the search records: %v", err)
	}
	if left := testserver.SearchRecordsLeft(t, database); !slices.Equal(left, []string{kept}) {
		t.Fatalf("the sweep left the records %v, want the one of 89 days alone, %s", left, kept)
	}
	requireOpenedHits(t, database, "the record past 90 days", past)
	requireOpenedHits(t, database, "the record of 89 days", kept, storedOpenedHit{Rank: 1, Kind: "issue", ItemID: "OLD-2"})
}

func TestOnePassOfTheSweepDeletesAtMostOneThousandOldestFirst(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	today := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"})[0]
	ctx := context.Background()
	apitest.SeedExec(t, database, "1,001 aged search records", `
		insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, filters,
			keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us,
			status, http_status, pipeline_version, words_cut)
		select gen_random_uuid(), now() - interval '91 days' - make_interval(secs => n), '/api/v1/search', 'user', 'alice',
			'Mozilla/5.0 (X11; Linux x86_64)', 'aged words', '{}', false, 20, 0, false, 'keyword', '{}', '{}', '[]', 1000,
			'ok', 200, 'seeded', false
		from generate_series(0, 1000) as n`)
	var youngest string
	if err := database.Pool.QueryRow(ctx,
		`select id::text from search_records where words = 'aged words' order by searched_at desc limit 1`).Scan(&youngest); err != nil {
		t.Fatalf("read the youngest aged record: %v", err)
	}
	if err := apiMoveSearch.SweepSearchRecordsForTest(ctx, database.Pool); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if left := testserver.SearchRecordsLeft(t, database); !slices.Equal(left, []string{youngest, today}) {
		t.Fatalf("the first pass left %d records (%v), want the youngest aged one %s and today's %s", len(left), apitest.CutList(left), youngest, today)
	}
	if err := apiMoveSearch.SweepSearchRecordsForTest(ctx, database.Pool); err != nil {
		t.Fatalf("the second pass: %v", err)
	}
	if left := testserver.SearchRecordsLeft(t, database); !slices.Equal(left, []string{today}) {
		t.Fatalf("the second pass left %v, want today's %s alone", left, today)
	}
}

func TestTheMaintenancePassSweepsSearchRecords(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	records := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"}, apitest.SeededSearchRecord{CallerID: "alice"})
	apitest.AgeSearchRecord(t, database, records[0], "90 days 1 second")
	usecases.MaintenancePassForTest(context.Background(), database.Pool)
	if left := testserver.SearchRecordsLeft(t, database); !slices.Equal(left, records[1:]) {
		t.Fatalf("after a maintenance pass the records %v are left, want the one inside its 90 days alone, %s", left, records[1])
	}
}
