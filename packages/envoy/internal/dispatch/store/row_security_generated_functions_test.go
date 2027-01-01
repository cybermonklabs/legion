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
	keptFunction   = regexp.MustCompile(`^(\w+)_row_security_(stamp|propagate|check_insert|check_parents)$`)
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

func primaryKeyStampDefinitions(t *testing.T, sql string) map[string]string {
	t.Helper()
	stamps := map[string]string{}
	for _, statement := range statedFunctions(t, sql) {
		function := statedFunction.FindStringSubmatch(statement)[1]
		table, stamp := strings.CutSuffix(function, "_row_security_stamp")
		if !stamp || stamps[table] != "" {
			t.Fatalf("unexpected stamp function %s", function)
		}
		stamps[table] = statement
	}
	return stamps
}

var stampLockClause = regexp.MustCompile(`(?i)\bfor\s+(?:key\s+share|no\s+key\s+update|share|update)\b|\bpg_(?:try_)?advisory_(?:xact_)?lock(?:_shared)?\s*\(`)

func guardedStampLocks(t *testing.T, stamp string) []string {
	t.Helper()
	var guards, locks []string
	pending := ""
	for line := range strings.SplitSeq(stamp, "\n") {
		line = strings.TrimSpace(line)
		if pending != "" || strings.HasPrefix(line, "if ") || strings.HasPrefix(line, "elsif ") {
			line = pending + line
			pending = ""
			if strings.HasSuffix(line, "end if;") {
				continue
			}
			if !strings.HasSuffix(line, " then") {
				pending = line + "\n"
				continue
			}
		}
		switch {
		case strings.HasPrefix(line, "if "):
			guards = append(guards, line)
		case line == "else" || strings.HasPrefix(line, "elsif "):
			if len(guards) == 0 {
				t.Fatalf("branch without an if: %s", line)
			}
			guards[len(guards)-1] += "\n" + line
		case line == "end if;":
			if len(guards) == 0 {
				t.Fatal("end if without an if")
			}
			guards = guards[:len(guards)-1]
		case strings.HasPrefix(line, "perform ") && strings.HasSuffix(line, ";") && stampLockClause.MatchString(line):
			locks = append(locks, strings.Join(guards, "\n")+"\n"+line)
		}
	}
	if pending != "" {
		t.Fatalf("incomplete if guard: %s", pending)
	}
	if len(guards) != 0 {
		t.Fatalf("unclosed if branches: %v", guards)
	}
	if count := len(stampLockClause.FindAllStringIndex(stamp, -1)); len(locks) != count {
		t.Fatalf("stamp contains lock clauses outside the supported PERFORM statements: collected %d of %d", len(locks), count)
	}
	return locks
}

func TestPrimaryKeyStampReadsPreservePredecessorLocks(t *testing.T) {
	t.Parallel()
	sql, err := RowSecurityPrimaryKeyReadSQL()
	if err != nil {
		t.Fatal(err)
	}
	up := primaryKeyStampDefinitions(t, sql)
	down := primaryKeyStampDefinitions(t, heldMigration(t, "migrations/20261231231143_primary_key_stamp_read.down.sql"))
	if len(up) != 72 || len(down) != 72 {
		t.Fatalf("expected 72 stamps in each direction, got %d up and %d down", len(up), len(down))
	}
	for _, table := range slices.Sorted(maps.Keys(down)) {
		t.Run(table, func(t *testing.T) {
			stamp, found := up[table]
			if !found {
				t.Fatal("stamp is missing from the up migration")
			}
			got, want := guardedStampLocks(t, stamp), guardedStampLocks(t, down[table])
			if !slices.Equal(got, want) {
				t.Errorf("ordered stamp locks or their guards differ from the predecessor\nup: %q\ndown: %q", got, want)
			}
		})
	}
}

func TestOfferedProjectKeyDerivationFollowsTheStampParent(t *testing.T) {
	t.Parallel()
	classes := maps.Clone(RowSecurityClasses)
	parent := classes["comments"]
	parent.Key = "fixture_project"
	classes["comments"] = parent
	for _, table := range []string{"comment_blocks", "comment_block_texts"} {
		sql, err := classes.stampSQL(table)
		if err != nil {
			t.Fatal(err)
		}
		stamp, check, ok := strings.Cut(sql, "create or replace function public."+table+"_row_security_check_parents")
		if !ok || !strings.Contains(stamp, "(p.fixture_project)::text") || !strings.Contains(check, "(p.fixture_project)::text") {
			t.Errorf("%s stamp and check did not both read the declared fixture_project key", table)
		}
	}
}

func requireSeparateStampRead(t *testing.T, stamp, lookup, order string) string {
	t.Helper()
	lock := "perform 1 " + lookup + " order by " + order + " for key share;\n  end if;\n"
	_, afterLock, found := strings.Cut(stamp, lock)
	if !found {
		t.Fatalf("stamp does not lock %s in %s order with FOR KEY SHARE", lookup, order)
	}
	read := regexp.MustCompile(`^  select true, [^;]+ ` + regexp.QuoteMeta(lookup) + `;\n`).FindString(afterLock)
	if read == "" {
		t.Fatalf("stamp does not read %s in its own SELECT immediately after the lock step", lookup)
	}
	return read
}

func TestPrimaryKeyStampReadsKeepTheirLockAndKeySelection(t *testing.T) {
	t.Parallel()
	sql, err := RowSecurityPrimaryKeyReadSQL()
	if err != nil {
		t.Fatal(err)
	}
	stamps := primaryKeyStampDefinitions(t, sql)
	for _, table := range []string{"comment_blocks", "comment_block_texts"} {
		t.Run(table, func(t *testing.T) {
			requireSeparateStampRead(t, stamps[table], "from public.comments p where (p.id = t.comment_id)", "p.id")
		})
	}
	t.Run("document_search", func(t *testing.T) {
		requireSeparateStampRead(t, stamps["document_search"], "from public.artifacts p where (p.id = t.artifact_id)", "p.id")
	})
	t.Run("check_result_retractions", func(t *testing.T) {
		requireSeparateStampRead(t, stamps["check_result_retractions"], "from public.check_results p where (p.id = t.result_id)", "p.created_at, p.id")
	})
	t.Run("check_results", func(t *testing.T) {
		const lookup = "from public.check_results p where (p.check_artifact_id = t.check_artifact_id) and " +
			"(p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and " +
			"(coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id) select "
		carriedPass := regexp.MustCompile(`(?m)^[ \t]*with source_rows as materialized \(select [^;\n]+ ` + regexp.QuoteMeta(lookup))
		if !carriedPass.MatchString(stamps["check_results"]) {
			t.Error("the stamp does not search for carried passes across multiple check results")
		}
	})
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
		RowSecurityLeftToFillSQL,
		RowSecurityPrimaryKeyReadSQL,
		RowSecurityOfferedProjectKeysSQL,
	} {
		text, err := render()
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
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
	for _, function := range onePlanFunctions {
		statements = append(statements, "alter function public."+function+onePlanSettings)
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
