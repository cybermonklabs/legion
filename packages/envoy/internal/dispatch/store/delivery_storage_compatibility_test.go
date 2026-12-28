package store

import (
	"context"
	"encoding/json"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestDeliveryStorageCutoverKeepsQueueOrderAndStagingPrefixes(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := context.Background()
	set := fstest.MapFS{}
	files := Migrations()
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		version, _, _ := strings.Cut(entry.Name(), "_")
		if version >= "20261225000000" {
			continue
		}
		data, err := fs.ReadFile(files, "migrations/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	if err := database.MigrateSet(ctx, set); err != nil {
		t.Fatal(err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	const repo = "acme/queue"
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	first := `[{"number":8,"head":"h8","group":"g8","position":2,"state":"QUEUED","against_held":true},{"number":7,"head":"h7","group":"g7","position":1,"state":"AWAITING_CHECKS"},{"position":3,"state":"UNMERGEABLE"}]`
	second := `[{"number":7,"head":"new7","group":"new-group","position":4,"state":"LOCKED","against_held":true},{"number":8,"head":"h8","position":5,"state":"QUEUED"}]`
	exec(`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)`, repo, at, first)
	exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,$2,'[{"group_sha":"old-history","entries":[]}]')`, repo, at)
	exec(`insert into merge_window_passes(repo,completed,pending,failures) values($1,'complete','pending',3)`, repo)
	const stagingID = "00000000-0000-4000-8000-000000000077"
	exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,sha)
		values($1,$2,'00000000-0000-4000-8000-000000000078','base',
		'[{"number":7,"head":"first"},{"number":8,"head":"second"},{"number":9,"head":"third"}]','["commit"]','built')`, repo, stagingID)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	type queueEntry struct {
		Number      int    `json:"number,omitempty"`
		Head        string `json:"head,omitempty"`
		Group       string `json:"group,omitempty"`
		Position    int    `json:"position,omitempty"`
		State       string `json:"state,omitempty"`
		AgainstHeld bool   `json:"against_held,omitempty"`
	}
	type readEntry struct {
		Number   int    `json:"number,omitempty"`
		Head     string `json:"head,omitempty"`
		Position int    `json:"position"`
	}
	type readGroup struct {
		GroupSHA string      `json:"group_sha,omitempty"`
		Entries  []readEntry `json:"entries"`
	}
	checkQueue := func(expectedAt time.Time, document string) {
		t.Helper()
		var expected []queueEntry
		if err := json.Unmarshal([]byte(document), &expected); err != nil {
			t.Fatal(err)
		}
		var oldAt, newAt time.Time
		var old, current []queueEntry
		var groups []readGroup
		if err := database.Pool.QueryRow(ctx, `select read_at,entries from merge_window_queues where repo=$1`, repo).Scan(&oldAt, &old); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(ctx, `select read_at,entries,groups from merge_bot_queue_reads where repo=$1 and entries is not null order by read_at desc limit 1`, repo).Scan(&newAt, &current, &groups); err != nil {
			t.Fatal(err)
		}
		if !oldAt.Equal(expectedAt) || !newAt.Equal(expectedAt) || !reflect.DeepEqual(old, expected) || !reflect.DeepEqual(current, expected) {
			t.Fatalf("queue rows retained=(%v,%+v), current=(%v,%+v); want (%v,%+v)", oldAt, old, newAt, current, expectedAt, expected)
		}
		wantGroups := []readGroup{}
		places := map[string]int{}
		for _, entry := range expected {
			place, ok := places[entry.Group]
			if !ok {
				place = len(wantGroups)
				places[entry.Group] = place
				wantGroups = append(wantGroups, readGroup{GroupSHA: entry.Group})
			}
			wantGroups[place].Entries = append(wantGroups[place].Entries, readEntry{Number: entry.Number, Head: entry.Head, Position: entry.Position})
		}
		if !reflect.DeepEqual(groups, wantGroups) {
			t.Fatalf("queue groups = %+v; want %+v", groups, wantGroups)
		}
	}
	checkQueue(at, first)
	exec(`update merge_window_queues set entries=$2::jsonb where repo=$1`, repo, second)
	checkQueue(at, second)
	for _, previous := range []struct {
		at       time.Time
		document string
	}{{at, first}, {later, second}, {later, second}} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)
			on conflict(repo) do update set read_at=excluded.read_at,entries=excluded.entries`,
			repo, previous.at, previous.document); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into merge_bot_queue_reads(repo,read_at,groups)
			values($1,$2,public.merge_window_queue_groups($3::jsonb))
			on conflict(repo,read_at) do update set groups=excluded.groups`,
			repo, previous.at, previous.document); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		checkQueue(previous.at, previous.document)
	}
	for range 2 {
		exec(`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)
			on conflict(repo) do update set read_at=excluded.read_at,entries=excluded.entries`, repo, later, first)
		checkQueue(later, first)
	}
	exec(`delete from merge_window_queues where repo=$1`, repo)
	var visible int
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_queue_reads where repo=$1 and entries is not null`, repo).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("queue rows after retained delete = %d, %v; want none", visible, err)
	}
	exec(`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)`, repo, later, second)
	checkQueue(later, second)
	exec(`delete from merge_bot_queue_reads where repo=$1 and read_at=$2`, repo, later)
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_window_queues where repo=$1`, repo).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("retained queues after current delete = %d, %v; want none", visible, err)
	}
	for _, document := range []string{first, second, second} {
		exec(`insert into merge_bot_queue_reads(repo,read_at,groups,entries) values($1,$2,public.merge_window_queue_groups($3::jsonb),$3::jsonb)
			on conflict(repo,read_at) do update set groups=excluded.groups,entries=excluded.entries`, repo, later, document)
		checkQueue(later, document)
	}
	exec(`update merge_bot_queue_reads set groups=public.merge_window_queue_groups($3::jsonb),entries=$3::jsonb where repo=$1 and read_at=$2`, repo, later, first)
	checkQueue(later, first)
	exec(`insert into merge_bot_queue_reads(repo,read_at,groups,entries) values($1,$2,'[]','[]')`, repo, at.Add(-time.Hour))
	checkQueue(later, first)
	var completed, pending string
	var failures int
	if err := database.Pool.QueryRow(ctx, `select completed,pending,failures from merge_window_passes where repo=$1`, repo).Scan(&completed, &pending, &failures); err != nil || completed != "complete" || pending != "pending" || failures != 3 {
		t.Fatalf("separate pass row = %q,%q,%d,%v; want complete,pending,3", completed, pending, failures, err)
	}

	checkPrefixes := func() {
		t.Helper()
		var retained, current []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(prefix_key order by prefix_length),'{}') from merge_bot_staging_prefixes where repo=$1 and staging=$2`, repo, stagingID).Scan(&retained); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(ctx, `select merge_bot_member_keys(members) from merge_bot_stagings where repo=$1 and id=$2`, repo, stagingID).Scan(&current); err != nil {
			t.Fatal(err)
		}
		want := []string{
			`[[7, "first"]]`,
			`[[7, "first"], [8, "second"]]`,
			`[[7, "first"], [8, "second"], [9, "third"]]`,
		}
		if !reflect.DeepEqual(current, want) || !reflect.DeepEqual(retained, want) {
			t.Fatalf("ordered prefixes current=%v retained=%v; want %v", current, retained, want)
		}
		var wrongMetadata int
		if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_staging_prefixes
			where repo=$1 and staging=$2 and (prefix_length not between 1 and 3
				or is_whole is distinct from (prefix_length=3))`, repo, stagingID).Scan(&wrongMetadata); err != nil || wrongMetadata != 0 {
			t.Fatalf("incorrect prefix metadata = %d, %v; want none", wrongMetadata, err)
		}
		for _, key := range current {
			var matched string
			if err := database.Pool.QueryRow(ctx, `select id::text from merge_bot_stagings where repo=$1 and sha is not null and merge_bot_member_keys(members) @> array[$2]::text[]`, repo, key).Scan(&matched); err != nil || matched != stagingID {
				t.Fatalf("prefix %s resolved %q,%v; want %s", key, matched, err, stagingID)
			}
		}
	}
	checkPrefixes()
	exec(`update merge_bot_stagings set sha='rebuilt' where repo=$1 and id=$2`, repo, stagingID)
	checkPrefixes()
	for range 2 {
		exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,sha)
			select repo,id,group_id,base_sha,members,commits,sha from merge_bot_stagings where repo=$1 and id=$2
			on conflict(repo,id) do update set sha=excluded.sha`, repo, stagingID)
		checkPrefixes()
	}
	exec(`delete from merge_bot_stagings where repo=$1 and id=$2`, repo, stagingID)
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from merge_bot_stagings where repo=$1 and id=$2) +
		(select count(*) from merge_bot_staging_prefixes where repo=$1 and staging=$2)`, repo, stagingID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("staging/prefix rows after delete = %d, %v; want none", visible, err)
	}
	exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits)
		values($1,$2,'00000000-0000-4000-8000-000000000079','base','[{"number":10,"head":"inserted"}]','[]')`, repo, stagingID)
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_staging_prefixes where repo=$1 and staging=$2`, repo, stagingID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unbuilt retained prefixes = %d, %v; want none", count, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_stagings where repo=$1 and id=$2
		and sha is not null and merge_bot_member_keys(members) @> array['[[10, "inserted"]]']::text[]`, repo, stagingID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unbuilt current prefix matches = %d, %v; want none", count, err)
	}
	exec(`update merge_bot_stagings set sha='new-build',commits='["new-build"]' where repo=$1 and id=$2`, repo, stagingID)
	var retainedKey, currentKey string
	if err := database.Pool.QueryRow(ctx, `select p.prefix_key,(merge_bot_member_keys(s.members))[1]
		from merge_bot_stagings s join merge_bot_staging_prefixes p on p.repo=s.repo and p.staging=s.id
		where s.repo=$1 and s.id=$2`, repo, stagingID).Scan(&retainedKey, &currentKey); err != nil || retainedKey != currentKey {
		t.Fatalf("new build prefix retained=%q current=%q error=%v", retainedKey, currentKey, err)
	}
	const singlePrefix = `[[10, "inserted"]]`
	if retainedKey != singlePrefix || currentKey != singlePrefix {
		t.Fatalf("new build prefix retained=%q current=%q; want %s", retainedKey, currentKey, singlePrefix)
	}
}
