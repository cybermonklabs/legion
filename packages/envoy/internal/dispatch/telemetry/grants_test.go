package telemetry

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The schema's roles are the ones RoleReader, RoleDispatchReader and RoleBusWriter name, all made
// by the first migration, and RoleBusWriter holds exactly BusWriterGrants: a deployment grants its
// users these names and, for the reader's, may grant it BusWriterGrants directly, so a migration
// that makes, renames or drops a role, or grants or revokes RoleBusWriter anything, fails here
// until the exported values follow it. A migration may change the settings of a role SchemaGrants
// holds ALTER ROLE on, and of no other, since the schema login can alter no other.
func TestTheMigrationsMakeTheThreeRolesAndGrantTheBusWriterExactlyBusWriterGrants(t *testing.T) {
	t.Parallel()
	migrations, err := embeddedSchema()
	if err != nil || len(migrations) == 0 {
		t.Fatalf("load the embedded schema: %d migrations, %v", len(migrations), err)
	}
	createRole := regexp.MustCompile(`^CREATE ROLE IF NOT EXISTS (\w+) ON CLUSTER events\b`)
	alterRole := regexp.MustCompile(`^ALTER ROLE (.+?) ON CLUSTER events ADD SETTINGS\b`)
	grant := regexp.MustCompile(`^GRANT ON CLUSTER events (.+?) ON (\S+) TO (.+?)( WITH GRANT OPTION)?$`)
	namesRole := regexp.MustCompile(`\bROLE\b`)
	namesBusWriter := regexp.MustCompile(`\b` + RoleBusWriter + `\b`)
	var alterable []string
	for _, g := range SchemaGrants {
		if g.Privileges == "ALTER ROLE" {
			alterable = append(alterable, g.On)
		}
	}
	var made []string
	var busWriter []Grant
	for index, migration := range migrations {
		statements, err := Statements(migration.SQL)
		if err != nil {
			t.Fatalf("split %s: %v", migration.Name, err)
		}
		for _, statement := range statements {
			code := statementCode(statement)
			if match := createRole.FindStringSubmatch(code); match != nil {
				if index != 0 {
					t.Errorf("%s makes the role %s; every role is the first migration's", migration.Name, match[1])
				}
				made = append(made, match[1])
				continue
			}
			if match := alterRole.FindStringSubmatch(code); match != nil {
				for _, role := range strings.Split(match[1], ", ") {
					if !slices.Contains(alterable, role) {
						t.Errorf("%s changes the settings of %s, which SchemaGrants holds no ALTER ROLE on: %s", migration.Name, role, code)
					}
				}
				continue
			}
			if namesRole.MatchString(code) {
				t.Errorf("%s changes a role outside a CREATE ROLE or an ALTER ROLE of settings this test reads: %s", migration.Name, code)
			}
			if !namesBusWriter.MatchString(code) {
				continue
			}
			match := grant.FindStringSubmatch(code)
			if match == nil || !slices.Contains(strings.Split(match[3], ", "), RoleBusWriter) {
				t.Errorf("%s names %s in a statement that is no grant to it this test reads: %s", migration.Name, RoleBusWriter, code)
				continue
			}
			busWriter = append(busWriter, Grant{Privileges: match[1], On: match[2], GrantOption: match[4] != ""})
		}
	}
	if want := []string{RoleReader, RoleDispatchReader, RoleBusWriter}; !slices.Equal(made, want) {
		t.Errorf("the migrations make the roles %v, want %v", made, want)
	}
	if !slices.Equal(busWriter, BusWriterGrants) {
		t.Errorf("the migrations grant %s %+v, want BusWriterGrants %+v", RoleBusWriter, busWriter, BusWriterGrants)
	}
}

// statementCode is statement without its comment lines, its words separated by one space each.
func statementCode(statement string) string {
	var code []string
	for line := range strings.Lines(statement) {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			code = append(code, line)
		}
	}
	return strings.Join(strings.Fields(strings.Join(code, " ")), " ")
}
