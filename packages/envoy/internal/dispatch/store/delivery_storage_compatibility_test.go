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

	"github.com/jackc/pgx/v5"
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
		var retained []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(prefix_key order by prefix_length),'{}') from merge_bot_staging_prefixes where repo=$1 and staging=$2`, repo, stagingID).Scan(&retained); err != nil {
			t.Fatal(err)
		}
		want := []string{
			`[[7, "first"]]`,
			`[[7, "first"], [8, "second"]]`,
			`[[7, "first"], [8, "second"], [9, "third"]]`,
		}
		if !reflect.DeepEqual(retained, want) {
			t.Fatalf("retained prefixes = %v; want %v", retained, want)
		}
		var keys int
		if err := database.Pool.QueryRow(ctx, `select cardinality(merge_bot_member_keys(members)) from merge_bot_stagings where repo=$1 and id=$2`, repo, stagingID).Scan(&keys); err != nil || keys != len(want) {
			t.Fatalf("the batch has %d keys, %v; want one for each of its %d prefixes", keys, err, len(want))
		}
		var wrongMetadata int
		if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_staging_prefixes
			where repo=$1 and staging=$2 and (prefix_length not between 1 and 3
				or is_whole is distinct from (prefix_length=3))`, repo, stagingID).Scan(&wrongMetadata); err != nil || wrongMetadata != 0 {
			t.Fatalf("incorrect prefix metadata = %d, %v; want none", wrongMetadata, err)
		}
		for _, prefix := range retained {
			if found := stagingsBeginningWith(t, database.Pool, repo, prefix); !reflect.DeepEqual(found, []string{stagingID}) {
				t.Fatalf("prefix %s finds %v; want %s", prefix, found, stagingID)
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
	// A repository has one staging in flight at a time.
	exec(`update merge_bot_stagings set ended_at=now(),verdict='not_ready' where repo=$1 and id=$2`, repo, stagingID)
	checkPrefixes()
	const unbuiltID = "00000000-0000-4000-8000-000000000080"
	exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits)
		values($1,$2,'00000000-0000-4000-8000-000000000079','base','[{"number":10,"head":"inserted"}]','[]')`, repo, unbuiltID)
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_staging_prefixes where repo=$1 and staging=$2`, repo, unbuiltID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unbuilt retained prefixes = %d, %v; want none", count, err)
	}
	const singlePrefix = `[[10, "inserted"]]`
	if found := stagingsBeginningWith(t, database.Pool, repo, singlePrefix); len(found) != 0 {
		t.Fatalf("the prefix of an unbuilt batch finds %v; want none", found)
	}
	exec(`update merge_bot_stagings set sha='new-build',commits='["new-build"]' where repo=$1 and id=$2`, repo, unbuiltID)
	var retainedKey string
	if err := database.Pool.QueryRow(ctx, `select prefix_key from merge_bot_staging_prefixes where repo=$1 and staging=$2`, repo, unbuiltID).Scan(&retainedKey); err != nil || retainedKey != singlePrefix {
		t.Fatalf("new build prefix = %q, %v; want %s", retainedKey, err, singlePrefix)
	}
	if found := stagingsBeginningWith(t, database.Pool, repo, singlePrefix); !reflect.DeepEqual(found, []string{unbuiltID}) {
		t.Fatalf("the prefix of the new build finds %v; want %s", found, unbuiltID)
	}
}

type stagingQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// stagingsBeginningWith finds the batches that begin with the pull requests of prefix, a prefix_key of
// merge_bot_staging_prefixes.
func stagingsBeginningWith(t *testing.T, q stagingQuerier, repo, prefix string) []string {
	t.Helper()
	statement, err := StagingLookupForTest()
	if err != nil {
		t.Fatal(err)
	}
	return stagingsFound(t, q, statement, repo, prefix)
}

func stagingsFound(t *testing.T, q stagingQuerier, statement, repo, prefix string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), "select id::text from ("+statement+") found order by id", repo, membersOfPrefix(t, q, prefix))
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func membersOfPrefix(t *testing.T, q stagingQuerier, prefix string) string {
	t.Helper()
	var members string
	if err := q.QueryRow(t.Context(), `select jsonb_agg(jsonb_build_object('number', pair->0, 'head', pair->1) order by ord)::text
		from jsonb_array_elements($1::jsonb) with ordinality as pairs(pair, ord)`, prefix).Scan(&members); err != nil {
		t.Fatal(err)
	}
	return members
}

func TestALookupTellsBatchesOfOneHashApart(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	const repo, first, second = "acme/widgets", "00000000-0000-4000-8000-000000000081", "00000000-0000-4000-8000-000000000082"
	for _, statement := range []string{
		`create or replace function public.merge_bot_member_keys(members jsonb) returns text[]
			language sql immutable parallel safe as $$
				select array_agg(case when (members->0->>'number')::int < 10 then 'one hash' else md5(members::text || ord) end order by ord)
				from jsonb_array_elements(members) with ordinality as entries(member, ord) $$`,
		`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,sha,verdict,ended_at)
			values('` + repo + `','` + first + `','` + first + `','base','[{"number":1,"head":"one"},{"number":2,"head":"two"}]','[]','built','not_ready',now()),
			('` + repo + `','` + second + `','` + second + `','base','[{"number":1,"head":"one"},{"number":2,"head":"another two"}]','[]','built','not_ready',now())`,
		// Postgres reads a table of a few batches whole, so the lookup needs more of them to use its index.
		`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,sha,verdict,ended_at)
			select '` + repo + `', gen_random_uuid(), gen_random_uuid(), 'base',
				(select jsonb_agg(jsonb_build_object('number', 10 * batch + n, 'head', md5(batch || '/' || n))) from generate_series(1, 1 + batch % 8) n),
				'[]', 'built', 'not_ready', now()
			from generate_series(1, 112) batch`,
		`reindex index merge_bot_stagings_member_prefixes`,
		`analyze merge_bot_stagings`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	lookup, err := StagingLookupForTest()
	if err != nil {
		t.Fatal(err)
	}
	byHash, _, compares := strings.Cut(lookup, "and jsonb_path_query_array")
	if !compares {
		t.Fatalf("the lookup compares no members:\n%s", lookup)
	}
	const ofFirst, ofSecond, ofNone = `[[1, "one"], [2, "two"]]`, `[[1, "one"], [2, "another two"]]`, `[[3, "one"], [2, "two"]]`
	if found := stagingsFound(t, tx, byHash, repo, ofFirst); !reflect.DeepEqual(found, []string{first, second}) {
		t.Fatalf("by the hash alone the lookup finds %v; want both batches, or they do not share it", found)
	}
	for prefix, want := range map[string][]string{ofFirst: {first}, ofSecond: {second}, ofNone: {}} {
		if found := stagingsFound(t, tx, lookup, repo, prefix); !reflect.DeepEqual(found, want) {
			t.Errorf("prefix %s finds %v; want %v", prefix, found, want)
		}
	}
	rows, err := tx.Query(t.Context(), "explain "+lookup, repo, membersOfPrefix(t, tx, ofFirst))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !strings.Contains(strings.Join(plan, "\n"), "merge_bot_stagings_member_prefixes") {
		t.Errorf("the lookup does not search its index, %v:\n%s", err, strings.Join(plan, "\n"))
	}
}

func TestABatchsKeyDependsOnTheMembersUpToItAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var beginsAlike, swapped bool
	var differing int
	if err := database.Pool.QueryRow(t.Context(), `
		with members as (
			select n, jsonb_build_object('number', 20000 + n, 'head', md5(n::text)) as member from generate_series(1, 64) n
		), begins as (
			select n, (select jsonb_agg(member order by m.n) from members m where m.n <= last.n) as part from generate_series(1, 64) last(n)
		), whole as (
			select merge_bot_member_keys(part) as keys from begins where n = 64
		)
		select (select keys[1:8] from whole) = (select merge_bot_member_keys(part) from begins where n = 8),
			(select count(*) from begins, whole where keys[n] is distinct from (merge_bot_member_keys(part))[n]),
			(select keys[2] from whole) = (merge_bot_member_keys((select jsonb_agg(member order by n desc) from members where n <= 2)))[2]
	`).Scan(&beginsAlike, &differing, &swapped); err != nil {
		t.Fatal(err)
	}
	if !beginsAlike || differing != 0 || swapped {
		t.Errorf("a batch of 8 has the first 8 keys of the 64 that begins with it: %t; %d of 64 keys depend on a later member; two members in the other order share a key: %t",
			beginsAlike, differing, swapped)
	}
}
