package store

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var (
	statedFunction = regexp.MustCompile(`(?im)^create (?:or replace )?function (?:public\.)?(\w+)\(`)
	bodyQuote      = regexp.MustCompile(`\$\w*\$`)
	keptFunction   = regexp.MustCompile(`^(\w+)_row_security_(stamp|propagate)$`)
)

func statedFunctions(t *testing.T, sql string) []string {
	t.Helper()
	var found []string
	for at := statedFunction.FindStringIndex(sql); at != nil; at = statedFunction.FindStringIndex(sql) {
		sql = sql[at[0]:]
		opened := bodyQuote.FindStringIndex(sql)
		if opened == nil {
			t.Fatalf("a generated function has no quoted body: %.120s", sql)
		}
		quote := sql[opened[0]:opened[1]]
		body, rest, closed := strings.Cut(sql[opened[1]:], quote)
		if !closed {
			t.Fatalf("the body of a generated function does not end: %.120s", sql)
		}
		head := sql[:opened[0]]
		if replaced, plain := strings.CutPrefix(head, "create function "); plain {
			head = "create or replace function " + replaced
		}
		found = append(found, head+quote+body+quote)
		sql = rest
	}
	return found
}

func generatedStatements(t *testing.T) []string {
	t.Helper()
	migrations, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, migration := range migrations {
		texts = append(texts, migration.Up)
	}
	for _, render := range []func() (string, error){
		RowSecurityDocumentRevisionsSQL,
		RowSecurityErrorAuthorMarkSQL,
		func() (string, error) { return RowSecurityIssueNamesSQL(RowSecurityClasses) },
		RowSecuritySupersessionsSQL,
		RowSecurityDocumentRoomsSQL,
		RowSecurityRoleHolderRevisionsSQL,
		func() (string, error) { return RowSecurityClasses.stampSQL("search_coverage_issues") },
		func() (string, error) { return RowSecurityIssueSessionsSQL(RowSecurityClasses) },
		func() (string, error) { return RowSecuritySessionTuplesSQL(RowSecurityClasses) },
		func() (string, error) { return RowSecurityClasses.stampSQL("issues_never_appended") },
		func() (string, error) { return RowSecurityClasses.stampSQL("workflow_run_launch_seals") },
		func() (string, error) { return RowSecurityClasses.stampSQL("workflow_run_launches") },
		func() (string, error) { return RowSecurityClasses.stampSQL("workflow_run_reports") },
		RowSecurityNodeChangedSQL,
	} {
		text, err := render()
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	names, joined, err := joinedObjects(repositoryEventRegistry.withIssueListKeys())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.DeleteFunc(names, ofIssueListTable) {
		texts = append(texts, joined[name])
	}
	var statements []string
	for _, text := range texts {
		statements = append(statements, statedFunctions(t, text)...)
		for _, trigger := range installedTrigger.FindAllString(text, -1) {
			if strings.HasPrefix(trigger, "create or replace ") {
				statements = append(statements, trigger)
			}
		}
	}
	return statements
}

func definitions(t *testing.T, tx pgx.Tx) map[string]string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `
		select 'function ' || p.oid::regprocedure::text, pg_get_functiondef(p.oid) from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
			and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		union all
		select 'trigger ' || g.tgname || ' on ' || g.tgrelid::regclass::text, pg_get_triggerdef(g.oid) from pg_trigger g
		join pg_class c on c.oid = g.tgrelid where c.relnamespace = 'public'::regnamespace and not g.tgisinternal`)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]string{}
	var name, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
		held[name] = definition
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func unlikeGenerated(t *testing.T, database *Store, statements []string, change func(pgx.Tx)) []string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if change != nil {
		change(tx)
	}
	stood := definitions(t, tx)
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("run a generated statement again: %v\n%.300s", err, statement)
		}
	}
	generated := definitions(t, tx)
	var unlike []string
	for _, name := range slices.Sorted(maps.Keys(generated)) {
		if stood[name] != generated[name] {
			unlike = append(unlike, name)
		}
	}
	return unlike
}

// TestTheDatabaseHoldsWhatTheGeneratorRenders compares the functions and triggers of a migrated database with the
// generator's own, where the test beside it compares files. A file can lose a body that the generator renders, and a later
// migration can replace a function by hand. Each stamp and each propagation of the database has to be among them.
// The controls empty the body of one function of each kind, and the comparison names that function alone.
func TestTheDatabaseHoldsWhatTheGeneratorRenders(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	statements := generatedStatements(t)
	for _, name := range unlikeGenerated(t, database, statements, nil) {
		t.Errorf("the database holds another %s than the generator renders", name)
	}

	rendered := map[string]bool{}
	for _, statement := range statements {
		if named := statedFunction.FindStringSubmatch(statement); named != nil {
			rendered[named[1]] = true
		}
	}
	rows, err := database.Pool.Query(t.Context(), `select proname::text, oid::regprocedure::text from pg_proc where pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	signatures := map[string]string{}
	var name, signature string
	if _, err := pgx.ForEachRow(rows, []any{&name, &signature}, func() error {
		signatures[name] = signature
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(signatures)) {
		if keptFunction.MatchString(name) && !rendered[name] {
			t.Errorf("the database holds %s, and no statement of the generator makes it: add its renderer to generatedStatements", name)
		}
	}

	for _, name := range []string{"dispatch_lock_going_inputs", "messages_row_security_stamp", "artifacts_row_security_propagate"} {
		emptied := unlikeGenerated(t, database, statements, func(tx pgx.Tx) {
			var definition string
			if err := tx.QueryRow(t.Context(), `select pg_get_functiondef($1::regprocedure)`, signatures[name]).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			opened := bodyQuote.FindStringIndex(definition)
			quote := definition[opened[0]:opened[1]]
			if _, err := tx.Exec(t.Context(), `set local check_function_bodies = off; `+definition[:opened[1]]+quote); err != nil {
				t.Fatalf("empty the body of %s: %v", name, err)
			}
		})
		if want := []string{"function " + signatures[name]}; !slices.Equal(emptied, want) {
			t.Errorf("control: with an empty body of %s the comparison names %q, want %q", name, emptied, want)
		}
	}
}
