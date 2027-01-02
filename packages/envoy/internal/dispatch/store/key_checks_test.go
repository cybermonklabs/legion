//go:build testhooks

package store

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func keyCheckOf(t *testing.T, q Queryer, table string) KeyCheck {
	t.Helper()
	checks, err := KeyChecks(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(checks, func(check KeyCheck) bool { return check.Table == table })
	if at < 0 {
		t.Fatalf("no check is meant for %s", table)
	}
	return checks[at]
}

func addEveryKeyCheck(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	checks, err := KeyChecks(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		if err := check.Add(t.Context(), conn, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		if err := check.Validate(t.Context(), conn); err != nil {
			rows, counted := check.Broken(t.Context(), conn)
			t.Errorf("%d right rows break their check (%v): %v", rows, counted, err)
		}
	}
}

// TestEveryKeyCheckHasANameThatPostgresKeepsWhole: PostgreSQL cuts a longer name, and then nobody finds the check by it.
func TestEveryKeyCheckHasANameThatPostgresKeepsWhole(t *testing.T) {
	t.Parallel()
	for _, table := range KeyCountTables() {
		if name := table + keyCheckSuffix; len(name) > 63 {
			t.Errorf("%s has %d bytes, want at most 63", name, len(name))
		}
	}
}

// TestARightRowOfEachTablePassesItsCheck takes a row with right keys in each table with keys, and then the marks that a
// server gives such a row: '!' in place of its project, and '*' or '!' among its second projects.
func TestARightRowOfEachTablePassesItsCheck(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	addEveryKeyCheck(t, conn)
	for _, name := range KeyCountTables() {
		table := RowSecurityClasses[name]
		closed := table.KeyColumn() + " = '" + NobodyTarget + "'"
		if RowSecurityClasses.HoldsOwner(name) {
			closed += ", " + table.OwnerColumn() + " = null, " + table.PartiesColumn() + " = null"
		}
		marks := map[string]string{"closed": closed}
		for _, mark := range reservedTargets {
			if target := table.TargetColumn(); table.EachTarget {
				marks["with "+mark+" among its second projects"] = target + " = " + target + " || array['" + mark + "']"
			} else if table.HasTargets() {
				marks["with "+mark+" as its second project"] = target + " = '" + mark + "'"
			}
		}
		if len(table.CustomKeyColumns) != 0 {
			marks = map[string]string{"of an unknown maker": "maker_project_key = '" + EveryProjectTarget + "'"}
		}
		for mark, change := range marks {
			tx, err := conn.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tag, err := tx.Exec(t.Context(), `set local session_replication_role = replica; update public.`+name+` set `+change, pgx.QueryExecModeSimpleProtocol)
			state := ReadSQLState(err)
			ruledOut := (state.Is(pgerrcode.CheckViolation) || state.Is(pgerrcode.ForeignKeyViolation)) && state.PgError().ConstraintName != name+keyCheckSuffix
			if !ruledOut && (err != nil || tag.RowsAffected() == 0) {
				t.Errorf("a right row of %s %s: %v, %d rows changed, want it accepted", name, mark, err, tag.RowsAffected())
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestSavesGoOnWhileATableIsValidated keeps the transaction of a validation open, so that it holds all its locks.
func TestSavesGoOnWhileATableIsValidated(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const save = `insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'saved')`
	contentExec(t, database, save)
	conn := keyCountConn(t, database)
	check := keyCheckOf(t, conn, "comments")
	if err := check.Add(t.Context(), conn, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	validation, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := check.Validate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{save, `update comments set body = 'changed'`, `select from comments`} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), statement)
			return err
		}); err != nil {
			t.Errorf("beside the validation %s: %v, want it to go on", statement, err)
		}
	}
	if err := validation.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if check = keyCheckOf(t, conn, "comments"); !check.Validated {
		t.Errorf("after the validation the check of comments is %+v, want it validated", check)
	}
}

// TestACheckOfAnotherRuleIsReplaced: a release can change the rule of a table whose check stands.
func TestACheckOfAnotherRuleIsReplaced(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := keyCountConn(t, database)
	earlier := keyCheckOf(t, conn, "asks")
	earlier.rule = "project_key is not null"
	if err := earlier.Add(t.Context(), conn, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := earlier.Validate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	check := keyCheckOf(t, conn, "asks")
	if !check.OtherRule || check.Stands || check.Validated || !check.Open() {
		t.Errorf("beside the check of an earlier rule asks has %+v, want that it is of another rule and open", check)
	}
	if err := check.Add(t.Context(), conn, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if check = keyCheckOf(t, conn, "asks"); check.OtherRule || !check.Stands || check.Validated {
		t.Errorf("after its replacement asks has %+v, want the check of this rule, not validated yet", check)
	}
	contentWant(t, database, `select string_agg(pg_get_constraintdef(oid), ' ') from pg_constraint where conname = 'asks_row_security_key_check'`,
		`CHECK (((project_key IS NOT NULL) AND (project_key <> ''::text))) NOT VALID`)
}

func TestRowSecurityNamesEachTableWithoutAValidatedCheck(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := keyCountConn(t, database)
	addEveryKeyCheck(t, conn)
	ruleless, err := KeyTablesWithoutRule(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range ruleless {
		changeRow(t, database, `drop table `+table+` cascade`)
	}
	names := func(when string, want ...string) {
		t.Helper()
		missing, err := keyChecksMissing(t.Context(), conn)
		if err != nil || !slices.Equal(missing, want) {
			t.Errorf("%s row security lacks %q (%v), want %q", when, missing, err, want)
		}
	}
	names("with every check")
	changeRow(t, database, `create table of_a_later_release (id int primary key, project_key text)`)
	names("beside a table without a rule", "the database has no validated checks of the stored keys of of_a_later_release")
	changeRow(t, database, `drop table of_a_later_release`)
	changeRow(t, database, `alter table asks drop constraint asks_row_security_key_check`)
	comments := keyCheckOf(t, conn, "comments")
	if err := comments.Add(t.Context(), conn, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `drop table issue_links cascade`)
	names("without two of them", "the database has no validated checks of the stored keys of asks, comments")
}
