package store

import (
	"flag"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
)

var updateKeyConstraints = flag.Bool("update-key-constraints", false, "write the migrations that add the constraints on stored keys")

func TestTheKeyConstraintsMigrationMatchesItsGenerator(t *testing.T) {
	for _, migration := range []struct {
		name, header string
		render       func() (string, error)
	}{
		{"20261229110001_row_security_key_constraints.up.sql", `
-- Adds what holds the stored keys: on each keyed table a check that a row has all of its keys, and beside each
-- foreign key to an issue a second one that holds the copied project to the issue's. NOT VALID reads no stored
-- row, so each table is locked only for a moment. The server validates them once it runs.
`, RowSecurityClasses.constraintsSQL},
	} {
		rendered, err := migration.render()
		if err != nil {
			t.Fatal(err)
		}
		path, want := "migrations/"+migration.name, "-- "+migration.name+"\n--"+migration.header+rendered
		if *updateKeyConstraints {
			if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		held, err := os.ReadFile(path)
		if err != nil || string(held) != want {
			t.Errorf("%s differs from its generator (%v); write it with -run %s -update-key-constraints", path, err, t.Name())
		}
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
	changeRow(t, database, `update comments set body = body || ' again'`)
	if err := fill(); err != nil {
		t.Fatalf("the fill once an update gave the comment its keys: %v", err)
	}
	if held, err := database.KeysHeld(t.Context()); !held || err != nil {
		t.Errorf("the keys are held: %t (%v), want them held", held, err)
	}
}
