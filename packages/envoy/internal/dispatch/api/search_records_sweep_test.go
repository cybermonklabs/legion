package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The sweep of the search records (sweepSearchRecords): a record and its opened hits are deleted
// 90 days after the search, at most 1,000 records a pass, the oldest first, by each pass of the
// maintenance sweep.

// ageSearchRecord moves record's searched_at back to age before the database's clock, an interval
// Postgres reads ("90 days 1 second"): no search a test runs is that old.
func ageSearchRecord(t *testing.T, database *store.Store, record, age string) {
	t.Helper()
	seedExec(t, database, "an aged search record",
		`update search_records set searched_at = now() - $2::interval where id = $1::uuid`, record, age)
}

// searchRecordsLeft is the id of every record database holds, oldest first.
func searchRecordsLeft(t *testing.T, database *store.Store) []string {
	t.Helper()
	var ids []string
	for _, record := range searchRecordsWhere(t, database, "true") {
		ids = append(ids, record.ID)
	}
	return ids
}

// A record aged 90 days and a second is deleted with its opened hits, and one of 89 days is kept
// with its own: each is alice's, with a hit she opened from it through the route, and one pass of
// the sweep leaves the younger record and its hit alone.
func TestTheSweepDeletesARecordPastNinetyDaysWithItsOpenedHits(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	records := seedSearchRecords(t, database,
		seededSearchRecord{callerID: "alice", kinds: []string{"issue"}, ids: []string{"OLD-1"}},
		seededSearchRecord{callerID: "alice", kinds: []string{"issue"}, ids: []string{"OLD-2"}})
	past, kept := records[0], records[1]
	for search, hit := range map[string]string{past: "OLD-1", kept: "OLD-2"} {
		if response := openHit(t, handler, "/api/v2", search, "alice", uuid.NewString(), map[string]any{"kind": "issue", "id": hit, "rank": 1}); response.Code != http.StatusCreated {
			t.Fatalf("alice's opened hit of %s answered %d %s, want 201", search, response.Code, response.Body.String())
		}
	}
	ageSearchRecord(t, database, past, "90 days 1 second")
	ageSearchRecord(t, database, kept, "89 days")

	if err := sweepSearchRecords(context.Background(), database.Pool); err != nil {
		t.Fatalf("sweep the search records: %v", err)
	}
	if left := searchRecordsLeft(t, database); !slices.Equal(left, []string{kept}) {
		t.Fatalf("the sweep left the records %v, want the one of 89 days alone, %s", left, kept)
	}
	requireOpenedHits(t, database, "the record past 90 days", past)
	requireOpenedHits(t, database, "the record of 89 days", kept, storedOpenedHit{Rank: 1, Kind: "issue", ItemID: "OLD-2"})
}

// One pass deletes at most 1,000 records, the oldest first, so no statement on the table runs
// long: of 1,001 records past 90 days, one pass deletes the 1,000 oldest and leaves the youngest
// of them, and the next pass deletes it. A record of today stays through both.
func TestOnePassOfTheSweepDeletesAtMostOneThousandOldestFirst(t *testing.T) {
	t.Parallel()
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	today := seedSearchRecords(t, database, seededSearchRecord{callerID: "alice"})[0]
	// 1,001 records, the nth n seconds older than 91 days, so the 0th is the youngest of them.
	ctx := context.Background()
	seedExec(t, database, "1,001 aged search records", `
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
	if err := sweepSearchRecords(ctx, database.Pool); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if left := searchRecordsLeft(t, database); !slices.Equal(left, []string{youngest, today}) {
		t.Fatalf("the first pass left %d records (%v), want the youngest aged one %s and today's %s", len(left), cutList(left), youngest, today)
	}
	if err := sweepSearchRecords(ctx, database.Pool); err != nil {
		t.Fatalf("the second pass: %v", err)
	}
	if left := searchRecordsLeft(t, database); !slices.Equal(left, []string{today}) {
		t.Fatalf("the second pass left %v, want today's %s alone", left, today)
	}
}

// cutList is the first five of ids, for a failure to show.
func cutList(ids []string) []string {
	return ids[:min(len(ids), 5)]
}

// The maintenance pass sweeps the search records beside the keys and the answer runs, so a record
// past its 90 days goes with no loop of its own. The test triggers one pass (maintenancePass, the
// work RunMaintenanceSweep runs at each tick) and reads the records once it has returned, rather
// than running the loop on a shortened interval and waiting for one of its ticks.
func TestTheMaintenancePassSweepsSearchRecords(t *testing.T) {
	t.Parallel()
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	records := seedSearchRecords(t, database, seededSearchRecord{callerID: "alice"}, seededSearchRecord{callerID: "alice"})
	ageSearchRecord(t, database, records[0], "90 days 1 second")
	maintenancePass(context.Background(), database.Pool, store.DefaultMeaningVectorOwnerRepairCopies, nil)
	if left := searchRecordsLeft(t, database); !slices.Equal(left, records[1:]) {
		t.Fatalf("after a maintenance pass the records %v are left, want the one inside its 90 days alone, %s", left, records[1])
	}
}
