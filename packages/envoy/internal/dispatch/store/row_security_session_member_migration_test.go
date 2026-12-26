package store

import (
	"flag"
	"maps"
	"os"
	"testing"
)

var updateSessionMemberRowSecurity = flag.String("update-session-member-row-security", "", "Write fixed session-member row-security migration SQL to this path")

func TestSessionMemberRowSecurityMigrationMatchesRegistry(t *testing.T) {
	rendered, err := RowSecuritySessionMemberSQL(sessionMemberMigrationRegistry)
	if err != nil {
		t.Fatal(err)
	}
	if *updateSessionMemberRowSecurity != "" {
		if err := os.WriteFile(*updateSessionMemberRowSecurity, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	const path = "migrations/20261226062633_delivery_session_member_row_security.up.sql"
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		t.Fatal("fixed session-member row-security migration differs from the canonical renderer")
	}
}

func TestSessionMemberRowSecurityRenderingIgnoresLaterActivation(t *testing.T) {
	original := cloneRowSecurityClasses(RowSecurityClasses)
	t.Cleanup(func() {
		clear(RowSecurityClasses)
		maps.Copy(RowSecurityClasses, original)
	})
	render := func() [4]string {
		t.Helper()
		var sql [4]string
		for index, renderer := range []func() (string, error){
			RowSecurityContentSQL, RowSecurityGraphSQL, RowSecurityLiveSQL,
			func() (string, error) { return RowSecuritySessionMemberSQL(sessionMemberMigrationRegistry) },
		} {
			var err error
			if sql[index], err = renderer(); err != nil {
				t.Fatal(err)
			}
		}
		return sql
	}
	before := render()
	RegisterRowSecuritySurface(RowSecurityClasses, "relationships")
	after := render()
	for index, name := range []string{"content", "graph", "live", "session-member"} {
		if before[index] != after[index] {
			t.Errorf("later relationship activation changed the fixed %s migration", name)
		}
	}
}
