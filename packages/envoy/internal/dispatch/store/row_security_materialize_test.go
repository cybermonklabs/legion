//go:build testhooks

package store

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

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
			t.Errorf("%s has no renderer. A migration that main holds stays: keep its renderer. Only a file that no release has can be removed, with -tags testhooks -run '^%s$' -update-content-row-security", path, t.Name())
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
