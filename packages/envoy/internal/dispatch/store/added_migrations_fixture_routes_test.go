package store

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type fixtureTemplateExpectation struct {
	isolated bool
	restored bool
	written  seededTemplateMade
}

func expectedFixtureTemplate(t *testing.T, set fs.FS, dump string, executable []pgmigrate.Migration) fixtureTemplateExpectation {
	t.Helper()
	base, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	want := fixtureTemplateExpectation{isolated: templateMigrationsRoute(base, executable).isolated}
	if dump != "" {
		want.written = readSeededTemplateMade(t, dump)
		if digest := migrationSetDigest(t, set); want.written.Set != digest {
			t.Fatalf("the supplied fixture dump names %s, want %s", want.written.Set, digest)
		}
		want.isolated = want.isolated || want.written.Isolated
		want.restored = !want.isolated
	}
	return want
}

func fixtureTemplateRouteError(want fixtureTemplateExpectation, got seededTemplate) error {
	if want.restored && !got.restored {
		return fmt.Errorf("the consumer did not restore its genuine writer dump")
	}
	if got.isolated != want.isolated || got.restored != want.restored {
		return fmt.Errorf("the consumer selected private=%t, restored=%t; want private=%t, restored=%t", got.isolated, got.restored, want.isolated, want.restored)
	}
	return nil
}

func requireFixtureTemplateRoute(t *testing.T, want fixtureTemplateExpectation, got seededTemplate) {
	t.Helper()
	if err := fixtureTemplateRouteError(want, got); err != nil {
		t.Fatal(err)
	}
}

func requireFixtureWriterKeys(t *testing.T, want fixtureTemplateExpectation, template seededTemplate, copied *Store) {
	t.Helper()
	if !want.restored {
		return
	}
	writerMade, err := madeKeyOIDs(t.Context(), copied.Pool, want.written.Keys)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(template.made, writerMade) {
		t.Fatal("the restored consumer did not use the original writer's made-key metadata")
	}
}

func TestAddedMigrationsFixtureAssertionsFollowSelectedRoute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		baseRole   bool
		addedRole  bool
		sidecar    bool
		unusedKeys bool
	}{
		{name: "eligible ordinary"},
		{name: "base role", baseRole: true},
		{name: "added role", addedRole: true},
		{name: "sidecar role", sidecar: true},
		{name: "private unused writer keys", baseRole: true, unusedKeys: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			sql := "create table ib_fixture_routes (c integer primary key, v text);\ninsert into ib_fixture_routes values (1, 'kept');\n" +
				"comment on table ib_fixture_routes is '" + randomDatabaseSuffix(t) + "';\n"
			if row.baseRole {
				sql += "reset role;\n"
			}
			set := craftedSet(map[string]string{"0001_routes.up.sql": sql})
			sourceAdmin := isolatedTemplateAdmin(t)
			source, err := Open(t.Context(), testdb.DatabaseOn(t, sourceAdmin.String(), "", "dispatch_test"))
			if err != nil {
				t.Fatal(err)
			}
			withTestDeadline(t, source)
			t.Cleanup(source.Pool.Close)
			made, _, _ := migrateAndSeed(t, t.Context(), source, set)
			if row.sidecar {
				if _, err := source.Pool.Exec(t.Context(), "create role ib_fixture_sidecar_reader"); err != nil {
					t.Fatal(err)
				}
			}
			sourceName := source.Pool.Config().ConnConfig.Database
			referenceURL := databaseOn(sourceAdmin, sourceName)
			wantState := fixtureTransferState(t, source.Pool)
			wantKeys := madeKeysByName(t, source, made)
			expectedSchema := schemaDump(t, referenceURL)
			source.Pool.Close()
			dump := dumpSeededFixture(t, fixtureBase{admin: sourceAdmin, name: sourceName, files: set})
			written := readSeededTemplateMade(t, dump)
			if written.Isolated != row.sidecar {
				t.Fatalf("the genuine dump sidecar requires isolation=%t, want %t", written.Isolated, row.sidecar)
			}
			written.Keys = wantKeys
			if row.unusedKeys {
				written.Keys = []madeKey{{Schema: "public", Table: "unused_dump_table", Constraint: "unused_dump_key", Statement: "unused dump metadata"}}
			}
			encoded, err := json.Marshal(written)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(strings.TrimSuffix(dump, ".dump")+".keys", encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			head := set
			if row.addedRole {
				head = craftedSet(fsFiles(set), map[string]string{"0002_role.up.sql": "reset role;\n"})
			}
			executable, err := pgmigrate.LoadBuilt(head, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			want := expectedFixtureTemplate(t, set, dump, executable)
			private := row.baseRole || row.addedRole || row.sidecar
			if want.isolated != private || want.restored == private {
				t.Fatalf("the independent input route is private=%t, restored=%t; want private=%t, restored=%t", want.isolated, want.restored, private, !private)
			}
			template := seededTemplateOf(t, "a route-dependent assertion fixture", set, dump, executable)
			requireFixtureTemplateRoute(t, want, template)
			copied := openTemplateCopy(t, template.admin, template.name)
			requireFixtureWriterKeys(t, want, template, copied)
			if templateServerIdentity(t, template.admin) == templateServerIdentity(t, sourceAdmin) {
				t.Fatal("the consumer reused the genuine dump writer's cluster")
			}
			ordinary := adminDatabaseURL(t)
			if shared := templateServerIdentity(t, template.admin) == templateServerIdentity(t, ordinary); shared == private {
				t.Fatalf("the selected consumer uses the shared cluster=%t, want %t", shared, !private)
			}
			if want.restored {
				archive := t.TempDir() + "/slow.dump"
				dumpSchema(t, referenceURL, archive)
				canonical := testdb.DatabaseOn(t, sourceAdmin.String(), "", "dispatch_test")
				restoreDump(t, canonical, archive)
				expectedSchema = schemaDump(t, canonical)
			}
			if diff := schemaDiff(expectedSchema, schemaDump(t, databaseOn(template.admin, copied.Pool.Config().ConnConfig.Database))); diff != "" {
				t.Errorf("the selected fixture's schema differs at the same transfer stage (- source, + consumer):\n%s", diff)
			}
			requireFixtureTransferState(t, wantState, copied.Pool)
			if got := madeKeysByName(t, copied, template.made); !slices.Equal(got, wantKeys) {
				t.Errorf("the selected fixture's made keys are\n%v\nwant the migrated source's\n%v", got, wantKeys)
			}
		})
	}
}

func TestAddedMigrationsFixtureRouteAssertionRejectsEligibleReplay(t *testing.T) {
	t.Parallel()
	want := fixtureTemplateExpectation{restored: true}
	if err := fixtureTemplateRouteError(want, seededTemplate{restored: true}); err != nil {
		t.Fatal(err)
	}
	if err := fixtureTemplateRouteError(want, seededTemplate{}); err == nil {
		t.Fatal("the route assertion accepted replay instead of an eligible supplied dump")
	}
}
