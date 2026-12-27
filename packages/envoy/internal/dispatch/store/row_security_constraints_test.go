package store

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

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

func TestAnotherProjectsCredentialWritesTheNextVersionOfAConversationFile(t *testing.T) {
	t.Parallel()
	const file = "40000000-0000-4000-8000-000000000001"
	version := func(number int, project string) string {
		return fmt.Sprintf(`insert into artifact_versions (artifact_id, number, markdown, authors)
			values ('%s', %d, '# Notes', '[{"kind":"session","id":"ses","project":"%s"}]')`, file, number, project)
	}
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "keys to issues alone", true: "a second key to artifacts too"}[control], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'carol'), ('BETA', 'Beta', 'carol')`,
				`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('` + file + `', 'ses', 'notes', 'notes.md', 'doc', '{"kind":"session","id":"ses"}')`,
				version(1, "ALPHA"),
				`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
					values ('` + file + `', 'b1', 'agent/ses/notes#b1', 'paragraph', repeat('1', 64), 'Notes', 1, now(), 1)`,
			} {
				changeRow(t, database, statement)
			}
			if control {
				changeRow(t, database, `alter table artifacts add constraint artifacts_id_subject_project_unique unique (id, subject_project)`)
				changeRow(t, database, `alter table document_blocks add constraint document_blocks_artifact_row_security_fkey
					foreign key (artifact_id, project_key) references artifacts (id, subject_project) on delete cascade`)
			}
			_, err := database.Pool.Exec(t.Context(), version(2, "BETA"))
			if control {
				if !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
					t.Errorf("control: with a second key to artifacts the next version answers %v, want it refused", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the next version by another project's credential: %v", err)
			}
			var held string
			if err := database.Pool.QueryRow(t.Context(), `select a.subject_project || ' ' || b.project_key from artifacts a join document_blocks b on b.artifact_id = a.id where a.id = $1`, file).Scan(&held); err != nil || held != "BETA BETA" {
				t.Errorf("the file and its block are in the projects %q (%v), want BETA BETA", held, err)
			}
		})
	}
}
