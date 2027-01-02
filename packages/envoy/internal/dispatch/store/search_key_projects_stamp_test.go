//go:build testhooks

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	keyProjectsStampVersion = 20270101164656
	keyProjectsRestampFile  = "20270101164657_search_records_key_projects_restamp.up.sql"
	keyedSession            = "keyed-session"

	insertPersonSearch = `insert into search_records
		(id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit,
		page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values ($1, '2026-01-02', '/api/v2/search-results', 'user', 'carol', 'client', $2, false, $3::jsonb, true, 10, 0, 0,
		false, $4, '{}', '{}', '[]', 12, 'ok', 'pipeline')`
)

var insertKeyedSessionSearch = strings.Replace(insertPersonSearch, "'user', 'carol'", "'session', '"+keyedSession+"'", 1)

// TestTheRestampGivesAKeySearchStampedBeforeItTheProjectsOfItsKey: a database whose stamp of a search record left out the
// projects of a key that the search read directly holds such records with keys. The key fill gives the new stamp only
// to a record without keys and leaves these as they are, so the later migration stamps again each record whose
// keys the new stamp changes, and passes them on to its opened hits. It writes no other record, leaves a record without
// keys to the key fill, gives the search of an agent's session the project that the session has now, and takes no lock
// that holds off a read or a write of another transaction. At the end the new stamp runs on every record and gives each
// the keys that the restamp gave or kept.
func TestTheRestampGivesAKeySearchStampedBeforeItTheProjectsOfItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, keyProjectsStampVersion-1)
	rosters := make([]string, 10)
	for index := range rosters {
		rosters[index] = fmt.Sprintf("ROSTER%d", index)
	}
	for _, project := range append([]string{"ALPHA", "BETA", "GAMMA", "GAMMA9"}, rosters...) {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	placeSession(t, database, keyedSession, "ALPHA")
	kept := `"projects":["` + strings.Join(rosters, `","`) + `"]`
	ofRosters, withAlpha := "{"+strings.Join(rosters, ",")+"}", "{ALPHA,"+strings.Join(rosters, ",")+"}"
	searches := []struct{ name, words, filters, shape, before, after string }{
		{"one key", "ALPHA-1", `{"project_count":1}`, "issue-key", "{} true", "{ALPHA} false"},
		{"a key beside a project filter", "ALPHA-1", `{"projects":["BETA"],"project_count":2}`, "issue-key", "{BETA} true", "{ALPHA,BETA} false"},
		{"a key whose three names hold one project", "ALPHA999", `{"project_count":3}`, "issue-key", "{} true", "{ALPHA} false"},
		{"a key whose two names are both projects", "GAMMA99", `{"project_count":2}`, "issue-key", "{} true", "{GAMMA,GAMMA9} false"},
		{"a key whose other names the list leaves out", "ALPHA999", `{"projects":["ALPHA"],"project_count":3}`, "issue-key", "{ALPHA} true", "{ALPHA} false"},
		{"a cut list and a key outside it", "ALPHA-1", `{` + kept + `,"project_count":12}`, "issue-key", ofRosters + " true", withAlpha + " true"},
		{"a cut list that holds the key's project", "ROSTER0-1", `{` + kept + `,"project_count":11}`, "issue-key", ofRosters + " true", ofRosters + " true"},
		{"a key in its own project", "ALPHA-1", `{"projects":["ALPHA"],"project_count":1}`, "issue-key", "{ALPHA} false", "{ALPHA} false"},
		{"a key that its count left out", "ALPHA-1", `{"projects":["BETA"],"project_count":1}`, "issue-key", "{BETA} false", "{ALPHA,BETA} false"},
		{"the words of a key that no direct read found", "ALPHA-1", `{}`, "keyword", "{} false", "{} false"},
	}
	ids := make([]string, len(searches))
	for index, search := range searches {
		ids[index] = fmt.Sprintf("97000000-0000-4000-8000-%012d", index+1)
		changeRow(t, database, insertPersonSearch, ids[index], search.words, search.filters, search.shape)
	}
	changeRow(t, database, insertOpenedHit, ids[0])
	const bySession = "97000000-0000-4000-8000-000000000097"
	changeRow(t, database, insertKeyedSessionSearch, bySession, "ALPHA-1", `{"project_count":1}`, "issue-key")
	unstamp := func(id, what string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update search_records set filter_project_keys = null, filter_projects_truncated = null,
				names_project = null, maker_key = null, maker_project_key = null where id = $1`, id)
			return err
		}); err != nil {
			t.Fatalf("take the keys out of %s: %v", what, err)
		}
	}
	const unfilled = "97000000-0000-4000-8000-000000000099"
	changeRow(t, database, insertPersonSearch, unfilled, "ALPHA-1", `{"project_count":1}`, "issue-key")
	unstamp(unfilled, "the record that the fill has still to stamp")
	read := func(statement, id string) string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, statement, id).Scan(&value); err != nil {
			t.Fatalf("%s for %s: %v", statement, id, err)
		}
		return value
	}
	const keysOfRecord = `select coalesce(filter_project_keys::text || ' ' || filter_projects_truncated::text, 'none') from search_records where id = $1`
	const keysOfHit = `select filter_project_keys::text || ' ' || filter_projects_truncated::text from search_opened_hits where search_id = $1`
	const versionOfRecord = `select xmin::text from search_records where id = $1`
	const makerProjectOfRecord = `select coalesce(maker_project_key, 'none') from search_records where id = $1`
	for index, search := range searches {
		if got := read(keysOfRecord, ids[index]); got != search.before {
			t.Fatalf("before the new stamp, %s is stamped %s, want %s", search.name, got, search.before)
		}
	}
	if got := read(keysOfRecord, bySession) + " " + read(makerProjectOfRecord, bySession); got != "{} true ALPHA" {
		t.Fatalf("before the new stamp, the session's search for one key is stamped %s, want {} true ALPHA", got)
	}

	if err := database.MigrateThrough(ctx, keyProjectsStampVersion); err != nil {
		t.Fatal(err)
	}
	expected := rowSecurityExpectedKeyDifferenceSQL(rowSecurityMetadataOf(t, "search_records"))
	var misKeyed []string
	for index, search := range searches {
		if read(keysOfRecord, ids[index]) != search.before {
			t.Errorf("the migration of the stamp rewrote %s", search.name)
		}
		if countRowSecurityRows(t, database, "search_records", "t.id = '"+ids[index]+"' and "+expected) == 1 {
			misKeyed = append(misKeyed, search.name)
		}
	}
	changed := []string{}
	for _, search := range searches {
		if search.before != search.after {
			changed = append(changed, search.name)
		}
	}
	if !slices.Equal(misKeyed, changed) {
		t.Errorf("under the new stamp, the expected keys of %q differ from the stored ones, want those of %q", misKeyed, changed)
	}
	ofRecords := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != "search_records" })
	if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, ofRecords); err != nil {
		t.Fatalf("fill the keys of search_records: %v", err)
	}
	if got := read(keysOfRecord, unfilled); got != "{ALPHA} false" {
		t.Errorf("the key fill stamps the record without keys %s, want {ALPHA} false", got)
	}
	for index, search := range searches {
		if got := read(keysOfRecord, ids[index]); got != search.before {
			t.Errorf("the key fill stamped %s again, to %s: a stamp of it that is stale has to be given by a migration", search.name, got)
		}
	}

	const untouched = "97000000-0000-4000-8000-000000000098"
	changeRow(t, database, insertPersonSearch, untouched, "ALPHA-1", `{"project_count":1}`, "issue-key")
	unstamp(untouched, "a record that the restamp finds without keys")
	placeSession(t, database, keyedSession, "BETA")
	if got := read(makerProjectOfRecord, bySession); got != "ALPHA" {
		t.Fatalf("the move of its session stamped the session's search again, to the project %s", got)
	}
	locks := tableLocksOf(t, database, keyProjectsRestampFile)
	if !strings.Contains(locks, "RowExclusiveLock on search_opened_hits") {
		t.Errorf("control: run on the stale records, the restamp passes no keys to an opened hit: %s", locks)
	}
	for _, lock := range strings.Split(locks, ", ") {
		mode, _, _ := strings.Cut(lock, " on ")
		if !slices.Contains([]string{"AccessShareLock", "RowShareLock", "RowExclusiveLock"}, mode) {
			t.Errorf("the restamp takes %s, which holds off reads or writes of other transactions: %s", mode, locks)
		}
	}
	versions := make([]string, len(searches))
	for index := range searches {
		versions[index] = read(versionOfRecord, ids[index])
	}
	untouchedVersion := read(versionOfRecord, untouched)
	if err := database.MigrateThrough(ctx, keyProjectsStampVersion+1); err != nil {
		t.Fatal(err)
	}
	for index, search := range searches {
		if got := read(keysOfRecord, ids[index]); got != search.after {
			t.Errorf("after the restamp, %s is stamped %s, want %s", search.name, got, search.after)
		}
		if rewritten := read(versionOfRecord, ids[index]) != versions[index]; rewritten != (search.before != search.after) {
			t.Errorf("the restamp wrote %s: %t, want it written only where its keys change", search.name, rewritten)
		}
	}
	if got := read(keysOfHit, ids[0]); got != "{ALPHA} false" {
		t.Errorf("after the restamp, the opened hit of the search for one key is stamped %s, want {ALPHA} false", got)
	}
	if got := read(keysOfRecord, bySession) + " " + read(makerProjectOfRecord, bySession); got != "{ALPHA} false BETA" {
		t.Errorf("after the restamp, the session's search for one key is stamped %s, want {ALPHA} false and its session's project now, BETA", got)
	}
	if got, version := read(keysOfRecord, untouched), read(versionOfRecord, untouched); got != "none" || version != untouchedVersion {
		t.Errorf("the restamp wrote the record without keys: %s, version %s, was %s; the key fill stamps it", got, version, untouchedVersion)
	}
	changeRow(t, database, `delete from search_records where id = $1`, untouched)

	changeRow(t, database, `update search_records set maker_key = maker_key`)
	for index, search := range searches {
		if got := read(keysOfRecord, ids[index]); got != search.after {
			t.Errorf("stamped again by the new stamp, %s is stamped %s, want %s", search.name, got, search.after)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})
}

// TestTheSearchStampReadsTheProjectsOfAKeyAsTheServersRuleDoes: the stamp of search_records reads the projects of a key
// with the text of text.WrittenKeyProjectsSQL, the subquery of the server's rule of the list of search records and of the
// expected keys, and it does so for a search that lists an issue and what references it too.
func TestTheSearchStampReadsTheProjectsOfAKeyAsTheServersRuleDoes(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select prosrc from pg_catalog.pg_proc where oid = 'public.dispatch_stamp_search_record()'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	read := "key_projects := array" + text.WrittenKeyProjectsSQL("new.words") + ";"
	if !strings.Contains(body, read) {
		t.Errorf("the stamp of search_records does not read the projects of a key as\n%s\nbut as:\n%s", read, body)
	}
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	const listed = "97000000-0000-4000-8000-000000000001"
	changeRow(t, database, insertPersonSearch, listed, "ALPHA-1", `{"project_count":1}`, "references")
	var keys string
	if err := database.Pool.QueryRow(t.Context(), `select filter_project_keys::text || ' ' || filter_projects_truncated::text from search_records where id = $1`, listed).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if keys != "{ALPHA} false" {
		t.Errorf("a search that lists ALPHA-1 and what references it is stamped %s, want {ALPHA} false", keys)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"search_records"})
}

func tableLocksOf(t *testing.T, db *Store, file string) string {
	t.Helper()
	statements, err := migrationFiles.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := connectForTest(t, t.Context(), db).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), string(statements)); err != nil {
		t.Fatalf("run %s: %v", file, err)
	}
	var locks string
	if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(l.mode || ' on ' || c.relname, ', ' order by c.relname, l.mode), '')
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	return locks
}
