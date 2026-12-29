// The inventory of the SQL objects that read a version's text: a read of the database's catalog for
// each SQL function and trigger that names a text column of artifact_versions, or the table of the
// versions' forms, artifact_version_forms.

package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// versionTextColumns are the columns of artifact_versions that hold a version's text and its
// vector.
var versionTextColumns = map[string]bool{"markdown": true, "search": true}

// versionFormsTable is the table of each version's form (migration
// 20261222010748_artifact_versions_text_form): its delta, the byte length and SHA-256 of its text,
// and its schema version. Every column of it describes a version's text.
const versionFormsTable = "artifact_version_forms"

// The SQL objects that read version text. TestEverySQLObjectThatReadsVersionTextIsAnAccessorFunctionOrPinned
// reads every function of schema public, and every trigger on artifact_versions and on
// artifact_version_forms. A function reads version text where its body names a version-text
// column as a word and also names artifact_versions, or is a trigger function attached to either
// table, or names artifact_version_forms at all, every column of which describes a version's text.
// Each such function is an accessor function, a pinned reader or a row security function; each
// accessor function and each pinned reader, read or not by that rule, has the body of its pin; and
// each trigger that runs no row security function is pinned. A row security function and its
// triggers name no column that holds version text. So a new read added to any of them, or a new
// object that reads, fails the test.

// versionTextAccessorFunctions are the accessor's SQL functions, each by the md5 of its prosrc.
var versionTextAccessorFunctions = map[string]string{
	"artifact_version_text":           "0b965a52b67fd892934e17c30fd464c1",
	"artifact_version_search":         "1a84c8088adc1535a3c8f5b19fab39e5",
	"artifact_version_text_sha256":    "0dc6268b8e15037eebe453a20d488d57",
	"artifact_versions_search":        "6c4473abb0a915466d1f2ce360999da8",
	"artifact_versions_issues_search": "e0a724bd713da695e88fbc5ef1820b8b",
}

// versionTextPinnedReaders are the SQL functions that read version text and stay as they are, each
// by the md5 of its prosrc, with the reason it stays.
var versionTextPinnedReaders = map[string]struct{ md5, reason string }{
	"issue_embedding_spec": {
		md5:    "5621ca9febdbb132063030088a349ff0",
		reason: "it reads the newest version, which every form keeps whole; changing it would empty embedding_issue_sources",
	},
	"search_coverage_issue_refresh": {
		md5:    "59ddbe832c118a28acd146861f4838ec",
		reason: "it reads text only through issue_embedding_spec",
	},
	"artifact_versions_document_search": {
		md5:    "5da9d6cb2ff1e9afe31a3d6438ed32d6",
		reason: "it reads new.search of a whole row, under its trigger's when (new.markdown is not null)",
	},
}

// versionTextPinnedTriggers are the triggers on artifact_versions and on artifact_version_forms,
// each by its exact pg_get_triggerdef: a row trigger on an insert of a whole row or on an update of
// markdown, a statement trigger that counts the table's rows, or a row trigger whose function reads
// no version text (artifact_versions_question_revisions moves the question-map revisions of the
// row's document and of its (artifact_id, number) slot, and its WHEN compares old.markdown with
// new.markdown alone, so a delta row's write moves them as a whole row's does;
// check_scope_owe_document_version reads the row's artifact_id alone, to mark the issue of a new
// Verification version). The triggers of the row security functions, the only ones on
// artifact_version_forms, have no pin (rowSecurityFunction).
var versionTextPinnedTriggers = map[string]string{
	"artifact_versions_authors_shape":              `CREATE TRIGGER artifact_versions_authors_shape BEFORE INSERT OR UPDATE OF authors ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION artifact_versions_authors_shape()`,
	"artifact_versions_block_index_owed":           `CREATE TRIGGER artifact_versions_block_index_owed AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION document_block_versions_owe()`,
	"artifact_versions_document_search":            `CREATE TRIGGER artifact_versions_document_search AFTER INSERT OR UPDATE OF markdown, search ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION artifact_versions_document_search()`,
	"artifact_versions_file_text":                  `CREATE TRIGGER artifact_versions_file_text AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NULL)) EXECUTE FUNCTION artifact_versions_file_text()`,
	"artifact_versions_issue_embeddings_enqueue":   `CREATE TRIGGER artifact_versions_issue_embeddings_enqueue AFTER INSERT ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION embeddings_enqueue_issue_spec()`,
	"artifact_versions_issues_search":              `CREATE TRIGGER artifact_versions_issues_search AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION artifact_versions_issues_search()`,
	"artifact_versions_question_revisions_changed": `CREATE TRIGGER artifact_versions_question_revisions_changed AFTER UPDATE OF artifact_id, number, markdown ON public.artifact_versions FOR EACH ROW WHEN (((old.artifact_id IS DISTINCT FROM new.artifact_id) OR (old.number IS DISTINCT FROM new.number) OR (old.markdown IS DISTINCT FROM new.markdown))) EXECUTE FUNCTION artifact_versions_question_revisions()`,
	"artifact_versions_question_revisions_written": `CREATE TRIGGER artifact_versions_question_revisions_written AFTER INSERT OR DELETE ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION artifact_versions_question_revisions()`,
	"artifact_versions_refs_forms_owed":            `CREATE TRIGGER artifact_versions_refs_forms_owed AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION refs_forms_owe_version()`,
	"artifact_versions_refs_grammar_owed":          `CREATE TRIGGER artifact_versions_refs_grammar_owed AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION refs_grammar_owe_version()`,
	"artifact_versions_search":                     `CREATE TRIGGER artifact_versions_search BEFORE INSERT OR UPDATE OF markdown ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION artifact_versions_search()`,
	"artifact_versions_version_count_delete":       `CREATE TRIGGER artifact_versions_version_count_delete AFTER DELETE ON public.artifact_versions REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION artifact_versions_version_count()`,
	"artifact_versions_version_count_insert":       `CREATE TRIGGER artifact_versions_version_count_insert AFTER INSERT ON public.artifact_versions REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION artifact_versions_version_count()`,
	"check_scope_owe_document_version":             `CREATE TRIGGER check_scope_owe_document_version AFTER INSERT ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION check_scope_owe_document_version()`,
	"search_coverage_artifact_versions_delete":     `CREATE TRIGGER search_coverage_artifact_versions_delete AFTER DELETE ON public.artifact_versions REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION search_coverage_count_rows('document_version')`,
	"search_coverage_artifact_versions_insert":     `CREATE TRIGGER search_coverage_artifact_versions_insert AFTER INSERT ON public.artifact_versions REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION search_coverage_count_rows('document_version')`,
	"search_coverage_artifact_versions_rows":       `CREATE TRIGGER search_coverage_artifact_versions_rows AFTER INSERT OR DELETE OR UPDATE OF markdown ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION search_coverage_artifact_versions_refresh()`,
	"search_coverage_artifact_versions_truncate":   `CREATE TRIGGER search_coverage_artifact_versions_truncate AFTER TRUNCATE ON public.artifact_versions FOR EACH STATEMENT EXECUTE FUNCTION search_coverage_truncated('document_version')`,
	"task_progress_owe_versions":                   `CREATE CONSTRAINT TRIGGER task_progress_owe_versions AFTER INSERT ON public.artifact_versions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION task_progress_owe()`,
}

var (
	versionTextColumnWord   = regexp.MustCompile(`\b(` + strings.Join(slices.Sorted(maps.Keys(versionTextColumns)), "|") + `)\b`)
	versionTextRelationWord = regexp.MustCompile(`\bartifact_versions\b`)
	versionFormsTableWord   = regexp.MustCompile(`(?i)\b` + versionFormsTable + `\b`)
)

// versionTextTables is the SQL list of the two tables a trigger that reads version text is on:
// artifact_version_forms through to_regclass, which is null on a database that has no such table.
const versionTextTables = `('public.artifact_versions'::regclass, to_regclass('public.` + versionFormsTable + `'))`

func rowSecurityFunction(name string) bool {
	for _, suffix := range []string{"_row_security_stamp", "_row_security_propagate"} {
		if table, written := strings.CutSuffix(name, suffix); written {
			_, classed := RowSecurityClasses[table]
			return classed
		}
	}
	return false
}

func versionTextColumnOf(t *testing.T, store *Store) *regexp.Regexp {
	t.Helper()
	var columns []string
	if err := store.Pool.QueryRow(t.Context(), `select array_agg(attname::text) from pg_attribute
		where attrelid = 'public.`+versionFormsTable+`'::regclass and attnum > 0 and not attisdropped
		  and attname <> 'version_id' and attname::text <> all($1::text[])`, RowSecurityClasses.KeyColumns(versionFormsTable)).Scan(&columns); err != nil {
		t.Fatalf("read the columns of %s: %v", versionFormsTable, err)
	}
	if !slices.Contains(columns, "delta") {
		t.Fatalf("%s has the text columns %v, want delta among them", versionFormsTable, columns)
	}
	columns = slices.AppendSeq(columns, maps.Keys(versionTextColumns))
	return regexp.MustCompile(`\b(` + strings.Join(columns, "|") + `)\b`)
}

func TestEverySQLObjectThatReadsVersionTextIsAnAccessorFunctionOrPinned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	textColumn := versionTextColumnOf(t, store)
	rows, err := store.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.prosrc, md5(p.prosrc),
		       exists (select 1 from pg_trigger t
		                where t.tgrelid in `+versionTextTables+` and t.tgfoid = p.oid and not t.tgisinternal)
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public'
		 order by p.proname, 2`)
	if err != nil {
		t.Fatalf("read the functions of schema public: %v", err)
	}
	found := map[string]bool{}
	for rows.Next() {
		var name, signature, body, sum string
		var attached bool
		if err := rows.Scan(&name, &signature, &body, &sum, &attached); err != nil {
			t.Fatalf("scan a function: %v", err)
		}
		found[name] = true
		if want, ok := versionTextAccessorFunctions[name]; ok {
			if sum != want {
				t.Errorf("accessor function %s has a body other than its pin: md5 %s, pinned %s; its body:\n%s", signature, sum, want, body)
			}
			continue
		}
		if pin, ok := versionTextPinnedReaders[name]; ok {
			if sum != pin.md5 {
				t.Errorf("pinned reader %s (%s) has a body other than its pin: md5 %s, pinned %s; its body:\n%s", signature, pin.reason, sum, pin.md5, body)
			}
			continue
		}
		if (versionTextColumnWord.MatchString(body) && (attached || versionTextRelationWord.MatchString(body))) ||
			versionFormsTableWord.MatchString(body) {
			if !rowSecurityFunction(name) {
				t.Errorf("SQL function %s reads version text and is neither an accessor function nor a pinned reader (md5 %s); its body:\n%s", signature, sum, body)
			} else if column := textColumn.FindString(body); column != "" {
				t.Errorf("row security function %s names %s, a column that holds version text; its body:\n%s", signature, column, body)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the functions of schema public: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(versionTextAccessorFunctions)) {
		if !found[name] {
			t.Errorf("accessor function %s is missing", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(versionTextPinnedReaders)) {
		if !found[name] {
			t.Errorf("pinned reader %s (%s) is missing: remove its pin", name, versionTextPinnedReaders[name].reason)
		}
	}

	rows, err = store.Pool.Query(ctx, `
		select t.tgname, t.tgrelid::regclass::text, p.proname, pg_get_triggerdef(t.oid)
		  from pg_trigger t join pg_proc p on p.oid = t.tgfoid
		 where t.tgrelid in `+versionTextTables+` and not t.tgisinternal
		 order by t.tgname`)
	if err != nil {
		t.Fatalf("read the triggers on artifact_versions and %s: %v", versionFormsTable, err)
	}
	triggers := map[string]bool{}
	for rows.Next() {
		var name, table, function, definition string
		if err := rows.Scan(&name, &table, &function, &definition); err != nil {
			t.Fatalf("scan a trigger: %v", err)
		}
		triggers[name] = true
		if rowSecurityFunction(function) {
			if column := textColumn.FindString(definition); column != "" {
				t.Errorf("trigger %s on %s names %s, a column that holds version text: %s", name, table, column, definition)
			}
			continue
		}
		want, ok := versionTextPinnedTriggers[name]
		switch {
		case !ok:
			t.Errorf("trigger %s on %s is not pinned: %s", name, table, definition)
		case definition != want:
			t.Errorf("trigger %s on %s is not its pin:\n got %s\nwant %s", name, table, definition, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the triggers on artifact_versions and %s: %v", versionFormsTable, err)
	}
	for _, name := range slices.Sorted(maps.Keys(versionTextPinnedTriggers)) {
		if !triggers[name] {
			t.Errorf("pinned trigger %s is not on artifact_versions", name)
		}
	}
}

// versionTextReadFunctions are the functions the version-form migrations create or replace that a
// read statement calls; the trigger functions they replace are left out.
var versionTextReadFunctions = []string{"artifact_version_search", "artifact_version_text", "artifact_version_text_sha256"}

// TestTheVersionTextFunctionsAreParallelSafe: each function a read statement calls to read a
// version is declared parallel safe (pg_proc.proparallel 's'). A statement that calls a function
// that is not parallel safe gets no parallel plan, and every statement that composes
// versions.TextOf, the search statement among them, calls artifact_version_text.
func TestTheVersionTextFunctionsAreParallelSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.proparallel::text
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public' and p.proname = any($1)
		 order by p.proname, 2`, versionTextReadFunctions)
	if err != nil {
		t.Fatalf("read the parallel safety of the version text functions: %v", err)
	}
	found := map[string]bool{}
	for rows.Next() {
		var name, signature, parallel string
		if err := rows.Scan(&name, &signature, &parallel); err != nil {
			t.Fatalf("scan a function: %v", err)
		}
		found[name] = true
		if parallel != "s" {
			t.Errorf("function %s has proparallel %q; want 's' (parallel safe)", signature, parallel)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the parallel safety of the version text functions: %v", err)
	}
	for _, name := range versionTextReadFunctions {
		if !found[name] {
			t.Errorf("function %s is missing", name)
		}
	}
}
