package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestDeliveryStorageCutoverKeepsQueueOrderAndStagingPrefixes(t *testing.T) {
	t.Parallel()
	const beforeTheMergedTables = 20261225000000
	database := openMigratedTestStore(t, migrationBefore(t, beforeTheMergedTables))
	ctx := t.Context()
	exec := func(statement string, args ...any) { t.Helper(); changeRow(t, database, statement, args...) }
	const repo = "acme/queue"
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	const entries = `[{"number":8,"head":"h8","group":"g8","position":2,"state":"QUEUED","against_held":true},{"number":7,"head":"h7","group":"g7","position":1,"state":"AWAITING_CHECKS"},{"position":3,"state":"UNMERGEABLE"}]`
	const groups = `[{"group_sha":"g8","entries":[{"number":8,"head":"h8","position":2}]},{"group_sha":"g7","entries":[{"number":7,"head":"h7","position":1}]},{"entries":[{"position":3}]}]`
	exec(`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)`, repo, at, entries)
	exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,$2,'[{"group_sha":"old-history","entries":[]}]')`, repo, at)
	exec(`insert into merge_window_passes(repo,completed,pending,failures) values($1,'complete','pending',3)`, repo)
	const stagingID = "00000000-0000-4000-8000-000000000077"
	exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,sha)
		values($1,$2,'00000000-0000-4000-8000-000000000078','base',
		'[{"number":7,"head":"first"},{"number":8,"head":"second"},{"number":9,"head":"third"}]','["commit"]','built')`, repo, stagingID)

	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var readAt time.Time
	var heldEntries, heldGroups, wantEntries, wantGroups []map[string]any
	if err := database.Pool.QueryRow(ctx, `select read_at,entries,groups from merge_bot_queue_reads where repo=$1 and entries is not null order by read_at desc limit 1`, repo).Scan(&readAt, &heldEntries, &heldGroups); err != nil {
		t.Fatal(err)
	}
	for document, want := range map[string]*[]map[string]any{entries: &wantEntries, groups: &wantGroups} {
		if err := json.Unmarshal([]byte(document), want); err != nil {
			t.Fatal(err)
		}
	}
	if !readAt.Equal(at) || !reflect.DeepEqual(heldEntries, wantEntries) || !reflect.DeepEqual(heldGroups, wantGroups) {
		t.Errorf("the queue read of %v holds\n%v\n%v\nwant that of %v with\n%v\n%v", readAt, heldEntries, heldGroups, at, wantEntries, wantGroups)
	}

	var completed, pending string
	var failures int
	if err := database.Pool.QueryRow(ctx, `select completed,pending,failures from merge_window_passes where repo=$1`, repo).Scan(&completed, &pending, &failures); err != nil || completed != "complete" || pending != "pending" || failures != 3 {
		t.Errorf("separate pass row = %q,%q,%d,%v; want complete,pending,3", completed, pending, failures, err)
	}

	for _, prefix := range []string{
		`[[7, "first"]]`,
		`[[7, "first"], [8, "second"]]`,
		`[[7, "first"], [8, "second"], [9, "third"]]`,
	} {
		var matched string
		if err := database.Pool.QueryRow(ctx, `select id::text from merge_bot_stagings where repo=$1 and sha is not null and merge_bot_member_keys(members) @> array[$2]::text[]`, repo, prefix).Scan(&matched); err != nil || matched != stagingID {
			t.Errorf("prefix %s resolved %q,%v; want %s", prefix, matched, err, stagingID)
		}
	}
}
