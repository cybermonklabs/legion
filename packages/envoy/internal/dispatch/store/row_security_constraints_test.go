package store

import (
	"cmp"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

var updateKeyConstraints = flag.Bool("update-key-constraints", false, "write the migrations that add the constraints on stored keys")

func (c keyConstraint) addSQL() string {
	return fmt.Sprintf("alter table public.%s add constraint %s %s not valid;", pgx.Identifier{c.Table}.Sanitize(), pgx.Identifier{c.Name}.Sanitize(), c.Definition)
}

// keyConstraintMigrations gives each table of the held list a file of its own, which may wait for its one lock. A file
// that locks more than one table takes them all at once and never waits: it would hold some of them while it waits for
// the next, and a write that holds that one could need the first. A check locks the readers of its table out. A foreign
// key locks only writers out, but those of issues too.
func keyConstraintMigrations(classes RowSecurityList) ([]RowSecurityMigration, error) {
	constraints, err := classes.keyConstraints()
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(constraints, func(a, b keyConstraint) int {
		return cmp.Compare(classes[a.Table].place(), classes[b.Table].place())
	})
	var checks, otherChecks, keys, otherKeys []keyConstraint
	for _, constraint := range constraints {
		check := strings.HasPrefix(constraint.Definition, "check ")
		switch held := heldRelations[constraint.Table]; {
		case check && held:
			checks = append(checks, constraint)
		case check:
			otherChecks = append(otherChecks, constraint)
		case !strings.Contains(constraint.Definition, ` references public."issues" (`):
			return nil, fmt.Errorf("%s refers to another table than issues, which its migration does not lock", constraint.Name)
		case held:
			keys = append(keys, constraint)
		default:
			otherKeys = append(otherKeys, constraint)
		}
	}
	var migrations []RowSecurityMigration
	add := func(name, header, lock string, constraints ...keyConstraint) {
		timeout := "500ms"
		if lock == "" {
			timeout = "3s"
		}
		var up strings.Builder
		fmt.Fprintf(&up, "-- %s.up.sql\n--\n%sset local lock_timeout = '%s';\n\n%s", name, header, timeout, lock)
		for _, constraint := range constraints {
			up.WriteString(constraint.addSQL() + "\n")
		}
		migrations = append(migrations, RowSecurityMigration{Name: name, Up: up.String()})
	}
	tablesOf := func(constraints []keyConstraint) []string {
		var tables []string
		for _, constraint := range constraints {
			tables = append(tables, constraint.Table)
		}
		return tables
	}
	lockAtOnce := func(mode string, tables []string) string {
		slices.SortStableFunc(tables, func(a, b string) int { return cmp.Compare(classes[a].place(), classes[b].place()) })
		return "lock table public." + strings.Join(slices.Compact(tables), ",\n    public.") + "\n    in " + mode + " mode nowait;\n\n"
	}
	for index, check := range checks {
		add(fmt.Sprintf("202612291101%02d_row_security_key_check_%s", index+1, check.Table), fmt.Sprintf(`-- Adds the check that a row of %s has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
`, check.Table), "", check)
	}
	add("20261229110200_row_security_key_checks", `-- Adds to each other keyed table the check that a row has all of its keys. NOT VALID reads no stored row: the
-- server validates the checks once it runs. This takes all of its locks at once and waits for none: where a table
-- is held, the runner starts it again. None of the tables is one that long reads hold.
`, lockAtOnce("access exclusive", tablesOf(otherChecks)), otherChecks...)
	for index, key := range keys {
		add(fmt.Sprintf("202612291103%02d_row_security_issue_project_%s", index+1, key.Table), fmt.Sprintf(`-- Adds the foreign key that holds the project that a row of %s copied to the project of its issue. NOT
-- VALID reads no stored row: the server validates the key once it runs. Writers of both tables wait until the
-- commit, and readers do not. This takes both locks at once and waits for neither: where a table is held, the
-- runner starts it again.
`, key.Table), lockAtOnce("share row exclusive", []string{"issues", key.Table}), key)
	}
	add("20261229110400_row_security_issue_projects", `-- Adds to each other table with an issue the foreign key that holds the copied project to the issue's. NOT VALID
-- reads no stored row: the server validates the keys once it runs. Writers of these tables wait until the commit,
-- and readers do not. This takes all of its locks at once and waits for none: where a table is held, the runner
-- starts it again.
`, lockAtOnce("share row exclusive", append([]string{"issues"}, tablesOf(otherKeys)...)), otherKeys...)
	return migrations, nil
}

func TestTheKeyConstraintsMigrationMatchesItsGenerator(t *testing.T) {
	migrations, err := keyConstraintMigrations(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, migration := range migrations {
		path := "migrations/" + migration.Name + ".up.sql"
		paths = append(paths, path)
		if *updateKeyConstraints {
			if err := os.WriteFile(path, []byte(migration.Up), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		held, err := os.ReadFile(path)
		if err != nil || string(held) != migration.Up {
			t.Errorf("%s differs from its generator (%v); write it with -run %s -update-key-constraints", path, err, t.Name())
		}
	}
	if held, err := filepath.Glob("migrations/20261229110[1-4]*.up.sql"); err != nil || !slices.Equal(held, paths) {
		t.Errorf("the migrations that add key constraints are %q (%v), want those of the generator: %q", held, err, paths)
	}
}

func TestTheBackgroundFillValidatesEveryConstraintThatNoStoredRowBreaks(t *testing.T) {
	t.Parallel()
	const check = "comments_row_security_key_check"
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('KEYS', 'Keys', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('KEYS-1', 'KEYS', 1, 'Keyed', '{"kind":"user","id":"alice"}', 'a')`)
	changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYS-1', '{"kind":"user","id":"alice"}', 'keyed')`)
	constraints, err := RowSecurityClasses.keyConstraints()
	if err != nil {
		t.Fatal(err)
	}
	again := constraints[slices.IndexFunc(constraints, func(c keyConstraint) bool { return c.Name == check })].addSQL()
	changeRow(t, database, `do $$ begin
		alter table comments drop constraint `+check+`;
		alter table comments disable trigger user;
		update comments set project_key = null, owner = null, target_project_keys = null;
		alter table comments enable trigger user;
		`+again+`
	end $$`)
	fill := func() error {
		return database.FillKeysInBackground(t.Context(), slog.New(slog.DiscardHandler), clock.Real(), func(time.Duration, int64) time.Duration { return 0 })
	}
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) values ('comments', now(), now())`)
	if err := fill(); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("the fill over a comment without its keys returned %v, want the check's refusal", err)
	}
	unvalidated, err := database.unvalidatedKeyConstraints(t.Context())
	if err != nil || len(unvalidated) != 1 || unvalidated[0].Name != check {
		t.Fatalf("after the refusal %+v are not validated (%v), want %s alone", unvalidated, err, check)
	}
	if held, err := database.KeysHeld(t.Context()); held || err != nil {
		t.Errorf("the keys are held: %t (%v), want them not held", held, err)
	}
	changeRow(t, database, `update comments set id = id`)
	if err := fill(); err != nil {
		t.Fatalf("the fill once an update gave the comment its keys: %v", err)
	}
	if held, err := database.KeysHeld(t.Context()); !held || err != nil {
		t.Errorf("the keys are held: %t (%v), want them held", held, err)
	}
}

func TestWritesGoOnWhileAConstraintOnStoredKeysIsValidated(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('KEYS', 'Keys', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('KEYS-1', 'KEYS', 1, 'Keyed', '{"kind":"user","id":"alice"}', 'a')`)
	changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYS-1', '{"kind":"user","id":"alice"}', 'keyed')`)
	constraints, err := RowSecurityClasses.keyConstraints()
	if err != nil {
		t.Fatal(err)
	}
	validated := 0
	for _, constraint := range constraints {
		if constraint.Table != "comments" {
			continue
		}
		validated++
		validation, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validation.Exec(t.Context(), constraint.validateSQL()); err != nil {
			t.Fatalf("validate %s: %v", constraint.Name, err)
		}
		for _, write := range []string{
			`update comments set body = body || ' again'`,
			`insert into comments (issue_key, author, body) values ('KEYS-1', '{"kind":"user","id":"alice"}', 'beside it')`,
			`update issues set title = title || ' again'`,
			`insert into issues (key, project_key, number, title, created_by, rank) select 'KEYS-' || count(*) + 1, 'KEYS', count(*) + 1, 'Beside it', '{"kind":"user","id":"alice"}', 'b' || count(*) from issues`,
		} {
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), write)
				return err
			}); err != nil {
				t.Errorf("while %s is validated, %s: %v", constraint.Name, write, err)
			}
		}
		if err := validation.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if validated != 2 {
		t.Errorf("comments has %d constraints on its stored keys, want its check and its second foreign key", validated)
	}
}

func TestTheSwitchCheckAsksForEveryPolicyOfTheDatabase(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	rows, err := database.Pool.Query(t.Context(), `select c.relname::text || ' ' || coalesce(p.polname, 'no policy')
		from pg_class c left join pg_policy p on p.polrelid = c.oid
		where c.relnamespace = 'public'::regnamespace and c.relrowsecurity and not c.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	stands, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	tables, policies, err := RowSecurityClasses.heldPolicies()
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	for index, table := range tables {
		asked = append(asked, table+" "+policies[index])
	}
	for _, policy := range stands {
		if !slices.Contains(asked, policy) {
			t.Errorf("the check does not ask for the policy %s, which stands in the database", policy)
		}
	}
	for _, policy := range asked {
		if !slices.Contains(stands, policy) {
			t.Errorf("the check asks for the policy %s, which does not stand in the database", policy)
		}
	}
}
