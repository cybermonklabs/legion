package store

import (
	"flag"
	"io/fs"
	"os"
	"strings"
	"testing"
)

var updateContentRowSecurity = flag.Bool("update-content-row-security", false, "Write fixed content row-security migration SQL")

// TestContentRowSecurityMigrationMatchesRegistry compares each generated migration with what the registry renders.
func TestContentRowSecurityMigrationMatchesRegistry(t *testing.T) {
	rendered := map[string]bool{}
	matchRequestRules(t, rendered)
	requireNoOtherContentFile(t, rendered)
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

func matchContentMigration(t *testing.T, path, rendered string) {
	t.Helper()
	if *updateContentRowSecurity {
		if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	held, err := migrationFiles.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		writer, _, _ := strings.Cut(t.Name(), "/")
		t.Errorf("%s differs from its renderer. A migration that main holds is never written again: put the change into a new one. Only a file that no release has can be regenerated, with -run '^%s$' -update-content-row-security", path, writer)
	}
}

func requireNoOtherContentFile(t *testing.T, rendered map[string]bool) {
	t.Helper()
	var files fs.FS = migrationFiles
	if *updateContentRowSecurity {
		files = os.DirFS(".")
	}
	held, err := fs.Glob(files, "migrations/*_"+contentPolicies.Step+"*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range held {
		if rendered[path] {
			continue
		}
		if !*updateContentRowSecurity {
			t.Errorf("%s has no renderer. A migration that main holds stays: keep its renderer. Only a file that no release has can be removed, with -run '^%s$' -update-content-row-security", path, t.Name())
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func heldMigration(t *testing.T, path string) string {
	t.Helper()
	read := migrationFiles.ReadFile
	if *updateContentRowSecurity {
		read = os.ReadFile
	}
	held, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(held)
}
