package store

import (
	"flag"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var writeKeyFunctions = flag.String("write-key-functions", "", "The name of a new migration, such as 20270101120000_direct_posts. It gets each generated function and trigger that the database before it holds in another form")

var statedTrigger = regexp.MustCompile(`(?s)^create or replace trigger (\w+) .*? on (?:public\.)?(\w+)\b`)

func namedByDefinitions(t *testing.T, statement string) string {
	t.Helper()
	if named := statedTrigger.FindStringSubmatch(statement); named != nil {
		return "trigger " + named[1] + " on " + named[2]
	}
	named := statedFunction.FindStringSubmatch(statement)
	if named == nil {
		t.Fatalf("a generated statement makes neither a function nor a trigger: %.120s", statement)
	}
	return "function " + named[1]
}

// changedKeyFunctionsSQL is the text of a migration after which database holds what statements make: the functions and
// triggers that it holds in another form, and the removal of those that no statement makes any more.
func changedKeyFunctionsSQL(t *testing.T, database *Store, statements []string) string {
	t.Helper()
	made := map[string]string{}
	for _, statement := range statements {
		made[namedByDefinitions(t, statement)] = statement
	}
	var functions, triggers strings.Builder
	for _, name := range unlikeGenerated(t, database, statements, nil) {
		if signature, isFunction := strings.CutPrefix(name, "function "); isFunction {
			bare, _, _ := strings.Cut(name, "(")
			if made[bare] == "" {
				t.Fatalf("the generator changes %s, and none of its statements names it", name)
			}
			functions.WriteString(made[bare] + ";\nrevoke all on function public." + signature + " from public;\n")
		} else if made[name] != "" {
			triggers.WriteString(made[name])
		}
	}
	rows, err := database.Pool.Query(t.Context(), `
		select p.oid::regprocedure::text, p.proname::text, coalesce(array_agg(format('drop trigger %I on public.%I;', g.tgname, c.relname) order by c.relname, g.tgname)
			filter (where g.tgparentid = 0), '{}')
		from pg_proc p left join pg_trigger g on g.tgfoid = p.oid left join pg_class c on c.oid = g.tgrelid
		where p.pronamespace = 'public'::regnamespace group by p.oid order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var gone strings.Builder
	var signature, name string
	var drops []string
	if _, err := pgx.ForEachRow(rows, []any{&signature, &name, &drops}, func() error {
		if keptFunction.MatchString(name) && made["function "+name] == "" {
			gone.WriteString(strings.Join(append(slices.Clone(drops), "drop function public."+signature+";"), "\n") + "\n")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if functions.Len()+triggers.Len()+gone.Len() == 0 {
		return ""
	}
	return triggersAtOnce("-- The key functions and triggers of the entries of RowSecurityClasses that changed.\nset local lock_timeout = '500ms';\n" +
		functions.String() + gone.String() + triggers.String())
}

func writeChangedKeyFunctions(t *testing.T, name string) {
	t.Helper()
	digits, _, _ := strings.Cut(name, "_")
	version, err := strconv.Atoi(digits)
	if err != nil || len(digits) != len(migrationVersion) {
		t.Fatalf("-write-key-functions=%s: want the name of a migration, as 20270101120000_direct_posts", name)
	}
	sql := changedKeyFunctionsSQL(t, openMigratedTestStore(t, migrationBefore(t, version)), generatedStatements(t))
	if sql == "" {
		t.Fatalf("the database before %s holds everything as the generator renders it, so there is nothing to write", name)
	}
	if err := os.WriteFile("migrations/"+name+".up.sql", []byte(sql), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAMigrationOfChangedKeyFunctionsHoldsTheDifferenceAlone changes the database in place of the entries: one function
// and one trigger differ, and one function belongs to no entry any more.
func TestAMigrationOfChangedKeyFunctionsHoldsTheDifferenceAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	statements := generatedStatements(t)
	if sql := changedKeyFunctionsSQL(t, database, statements); sql != "" {
		t.Fatalf("the database holds what the generator renders, and a migration would still say:\n%.600s", sql)
	}
	changeRow(t, database, `create or replace function public.messages_row_security_stamp() returns trigger language plpgsql as $$ begin return new; end $$;
		drop trigger zz_row_security_stamp_unfilled on public.comments;
		create table public.left_over (id int);
		create function public.left_over_row_security_stamp() returns trigger language plpgsql as $$ begin return new; end $$;
		create trigger zz_row_security_stamp before insert on public.left_over for each row execute function public.left_over_row_security_stamp()`)
	sql := changedKeyFunctionsSQL(t, database, statements)
	if made := statedFunction.FindAllStringSubmatch(sql, -1); len(made) != 1 || made[0][1] != "messages_row_security_stamp" {
		t.Errorf("the migration makes the functions %q, want messages_row_security_stamp alone", made)
	}
	if made := installedTrigger.FindAllStringSubmatch(sql, -1); len(made) != 1 || made[0][1] != "comments" {
		t.Errorf("the migration makes the triggers %q, want one on comments alone", made)
	}
	changeRow(t, database, sql)
	if unlike := unlikeGenerated(t, database, statements, nil); len(unlike) != 0 {
		t.Errorf("after the migration the database still holds %q in another form", unlike)
	}
	contentWant(t, database, `select count(*)::text from pg_proc where proname = 'left_over_row_security_stamp'`, "0")
}
