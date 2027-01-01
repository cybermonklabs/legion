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
	keyProjectsStampFile    = "20270101164656_search_records_key_projects.up.sql"
	keyProjectsRestampFile  = "20270101164657_search_records_key_projects_restamp.up.sql"

	insertPersonSearch = `insert into search_records
		(id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit,
		page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values ($1, '2026-01-02', '/api/v2/search-results', 'user', 'carol', 'client', $2, false, $3::jsonb, true, 10, 0, 0,
		false, $4, '{}', '{}', '[]', 12, 'ok', 'pipeline')`
)

// TestTheRestampGivesAKeySearchStampedBeforeItTheProjectsOfItsKey: a database whose stamp of a search record left out the
// projects of a key that the search read directly holds such records with keys. The key fill gives the new stamp only
// to a record without keys and leaves these as they are, so the later migration stamps again each record whose
// keys the new stamp changes, and passes them on to its opened hits. It writes no other record, and takes no lock that
// holds off a read or a write of another transaction.
func TestTheRestampGivesAKeySearchStampedBeforeItTheProjectsOfItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, keyProjectsStampVersion-1)
	rosters := make([]string, 10)
	for index := range rosters {
		rosters[index] = fmt.Sprintf("ROSTER%d", index)
	}
	for _, project := range append([]string{"ALPHA", "BETA"}, rosters...) {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	kept := `"projects":["` + strings.Join(rosters, `","`) + `"]`
	ofRosters, withAlpha := "{"+strings.Join(rosters, ",")+"}", "{ALPHA,"+strings.Join(rosters, ",")+"}"
	searches := []struct{ name, words, filters, shape, before, after string }{
		{"one key", "ALPHA-1", `{"project_count":1}`, "issue-key", "{} true", "{ALPHA} false"},
		{"a key beside a project filter", "ALPHA-1", `{"projects":["BETA"],"project_count":2}`, "issue-key", "{BETA} true", "{ALPHA,BETA} false"},
		{"a key whose three names hold one project", "ALPHA999", `{"project_count":3}`, "issue-key", "{} true", "{ALPHA} false"},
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
	const unfilled = "97000000-0000-4000-8000-000000000099"
	changeRow(t, database, insertPersonSearch, unfilled, "ALPHA-1", `{"project_count":1}`, "issue-key")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update search_records set filter_project_keys = null, filter_projects_truncated = null,
			names_project = null, maker_key = null, maker_project_key = null where id = $1`, unfilled)
		return err
	}); err != nil {
		t.Fatalf("take the keys out of the record that the fill has still to stamp: %v", err)
	}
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
	for index, search := range searches {
		if got := read(keysOfRecord, ids[index]); got != search.before {
			t.Fatalf("before the new stamp, %s is stamped %s, want %s", search.name, got, search.before)
		}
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
	fillRowSecurityKeys(t, database)
	if got := read(keysOfRecord, unfilled); got != "{ALPHA} false" {
		t.Errorf("the key fill stamps the record without keys %s, want {ALPHA} false", got)
	}
	for index, search := range searches {
		if got := read(keysOfRecord, ids[index]); got != search.before {
			t.Errorf("the key fill stamped %s again, to %s: a stamp of it that is stale has to be given by a migration", search.name, got)
		}
	}

	versions := make([]string, len(searches))
	for index := range searches {
		versions[index] = read(versionOfRecord, ids[index])
	}
	if err := database.Migrate(ctx); err != nil {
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
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})

	locks := tableLocksOf(t, database, keyProjectsRestampFile)
	for _, lock := range strings.Split(locks, ", ") {
		mode, _, _ := strings.Cut(lock, " on ")
		if !slices.Contains([]string{"AccessShareLock", "RowShareLock", "RowExclusiveLock"}, mode) {
			t.Errorf("the restamp takes %s, which holds off reads or writes of other transactions: %s", mode, locks)
		}
	}
}

// TestTheSearchStampReadsTheProjectsOfAKeyAsTheServersRuleDoes: the stamp of search_records reads the projects of a key
// with the text of text.WrittenKeyProjectsSQL, the subquery of the server's rule of the list of search records and of the
// expected keys, and the migration that stamps the stored records again reads them as the migration of that stamp does.
// Each control changes one character of the text and sees its check refuse it.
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
	if strings.Contains(body, strings.Replace(read, "[1-9]", "[0-9]", 1)) {
		t.Error("control: the stamp reads the projects of a key as a text that reads another number")
	}
	_, stamped, found := strings.Cut(readMigrationText(t, keyProjectsStampFile), "key_projects := array")
	stamped, _, ended := strings.Cut(stamped, ";\n")
	if !found || !ended {
		t.Fatalf("%s reads the projects of no key", keyProjectsStampFile)
	}
	restamp := readMigrationText(t, keyProjectsRestampFile)
	again := strings.ReplaceAll(stamped, "new.words", "r.words")
	if got := strings.Count(restamp, again); got != 2 {
		t.Errorf("%s reads the projects of a key %d times as %s does, want 2:\n%s", keyProjectsRestampFile, got, keyProjectsStampFile, again)
	}
	if got := strings.Count(restamp, strings.Replace(again, "[1-9]", "[0-9]", 1)); got != 0 {
		t.Errorf("control: %s reads the projects of a key %d times as a text that reads another number", keyProjectsRestampFile, got)
	}
}
