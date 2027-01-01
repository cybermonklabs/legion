//go:build testhooks

package store

import (
	"flag"
	"io/fs"
	"os"
	"strings"
	"testing"
)

var updateJoinedRowSecurity = flag.Bool("update-joined-row-security", false, "Write the joined row-security migrations, and no migration below them")

func TestJoinedRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	sources, err := GraphSourceLockMigration()
	if err != nil {
		t.Fatal(err)
	}
	joined, err := RowSecurityJoinedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range append([]RowSecurityMigration{sources, ItemValueLockMigration()}, joined...) {
		for direction, rendered := range map[string]string{"up": migration.Up, "down": migration.Down} {
			path := "migrations/" + migration.Name + "." + direction + ".sql"
			if *updateJoinedRowSecurity {
				if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			held, err := migrationFiles.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(held) != rendered {
				t.Errorf("%s differs from its renderer; write it with -run '^%s$' -update-joined-row-security", path, t.Name())
			}
		}
	}
}

// TestContentRowSecurityMigrationMatchesRegistry compares each generated migration with what the registry renders.
func TestContentRowSecurityMigrationMatchesRegistry(t *testing.T) {
	rendered := map[string]bool{}
	matchRequestRules(t, rendered)
	posts, err := RowSecurityDirectPostMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range posts {
		path := "migrations/" + migration.Name + ".up.sql"
		rendered[path] = true
		matchContentMigration(t, path, migration.Up)
	}
	requireNoOtherContentFile(t, rendered)
	for name, render := range map[string]func() (string, error){
		"20270101140020_direct_post_stamps":  RowSecurityDirectPostStampsSQL,
		"20270101140050_direct_post_lookups": RowSecurityDirectPostLookupsSQL,
		"20270101160000_going_rows_closed":   RowSecurityClosedRowsSQL,
		"20270101161000_reply_event_keys":    RowSecurityReplyPreviewsSQL,
	} {
		sql, err := render()
		if err != nil {
			t.Fatal(err)
		}
		matchContentMigration(t, "migrations/"+name+".up.sql", sql)
	}
	for _, stage := range []struct {
		name string
		up   func() (string, error)
		down func() (string, error)
	}{
		{"20261231001709_document_blocks_left_to_fill", RowSecurityLeftToFillSQL, RowSecurityLeftToFillDownSQL},
		{"20261231060000_one_plan", RowSecurityOnePlanSQL, RowSecurityOnePlanDownSQL},
		{"20261231093547_role_failed_event_keys", RowSecurityRoleFailedSQL, RowSecurityRoleFailedDownSQL},
		{"20261231231143_primary_key_stamp_read", RowSecurityPrimaryKeyReadSQL, RowSecurityPrimaryKeyReadDownSQL},
		{"20270101090000_messages_reach_unseen_agents", RowSecurityUnseenReadersSQL, RowSecurityUnseenReadersDownSQL},
		{checkInEventsMigration, RowSecurityCheckInEventsSQL, RowSecurityCheckInEventsDownSQL},
		{"20270101125500_insert_pass", RowSecurityInsertPassSQL, RowSecurityInsertPassDownSQL},
	} {
		for _, direction := range []string{"up", "down"} {
			render := stage.up
			if direction == "down" {
				render = stage.down
			}
			sql, err := render()
			if err != nil {
				t.Fatal(err)
			}
			matchContentMigration(t, "migrations/"+stage.name+"."+direction+".sql", sql)
		}
	}
	matchCheckInRowSecurity(t)
}

func matchCheckInRowSecurity(t *testing.T) {
	t.Helper()
	const path = "migrations/" + checkInTableMigration + ".up.sql"
	written, _, found := strings.Cut(heldMigration(t, path), checkInRowSecurityStart)
	if !found {
		t.Fatalf("%s has no start of its generated project protection", path)
	}
	protection, err := checkInRowSecuritySQL()
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, path, written+checkInRowSecurityStart+protection+checkInKeyFillDone)
}

func requireNoOtherContentFile(t *testing.T, rendered map[string]bool) {
	t.Helper()
	var files fs.FS = migrationFiles
	if *updateContentRowSecurity {
		files = os.DirFS(".")
	}
	var held []string
	for _, step := range []string{contentStampsAlone.Step, contentPolicies.Step, directPostColumns.Step, directPostPolicies.Step} {
		found, err := fs.Glob(files, "migrations/*_"+step+"*.up.sql")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, found...)
	}
	for _, file := range newestBaseline(t, shippedMigrations(t)).Baseline.Covers {
		rendered["migrations/"+file.Identity.Name] = true
	}
	for _, path := range held {
		if rendered[path] {
			continue
		}
		if !*updateContentRowSecurity {
			t.Errorf("%s has no renderer. A migration that main holds stays: keep its renderer. Only a file that no release has can be removed, with -tags testhooks -run '^%s$' -update-content-row-security", path, t.Name())
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheReleaseBeforeWritesAfterEachFileOfTheStamps: its servers write while the files are applied, and they name no
// key. From the file with the triggers on, a new row and a changed older one get the project of their issue.
func TestTheReleaseBeforeWritesAfterEachFileOfTheStamps(t *testing.T) {
	const first, triggers = 20261229080204, 20261229080211
	last := migrationBefore(t, first)
	database := openMigratedTestStore(t, last)
	seedContentProjects(t, database)
	write := func(body string) {
		changeRow(t, database, `insert into messages (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', $1)`, body)
		changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYCASE-2', '{"kind":"user","id":"dave"}', $1)`, body)
	}
	keys := func(body string) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(m.project_key, 'none') || ' ' || coalesce(c.project_key, 'none')
			from messages m join comments c using (body) where body = $1`, body).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	write("older")
	for _, migration := range shippedMigrations(t) {
		if migration.Version < first {
			continue
		}
		migrateAbove(t, database, last, migration.Version)
		last = migration.Version
		write(migration.Name)
		changeRow(t, database, `update messages set edited_at = now() where body = 'older'`)
		changeRow(t, database, `update comments set edited_at = now() where body = 'older'`)
		want := "none none"
		if migration.Version >= triggers {
			want = "SEEDA SEEDB"
		}
		for _, body := range []string{migration.Name, "older"} {
			if held := keys(body); held != want {
				t.Errorf("after %s the message and the comment %q hold %s, want %s", migration.Name, body, held, want)
			}
		}
	}
}
