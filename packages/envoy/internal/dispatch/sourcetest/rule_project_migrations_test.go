package sourcetest

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func ruleProjectPartitionFixture() (fstest.MapFS, ruleProjectMigrationPin, []byte) {
	base := []byte("select 1;\n")
	role := []byte("select 2;\n")
	headRole := []byte("select 3;\n")
	identities := "10_base.up.sql\x00" + pgmigrate.Checksum(base) + "\n" +
		"90_role.up.sql\x00" + pgmigrate.Checksum(role) + "\n"
	pin := ruleProjectMigrationPin{Commit: "fixture", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(identities))), Versions: []int{10, 90}}
	pin.Role.Base, pin.Role.Head, pin.Role.SHA256 = "90_role.up.sql", "100_role.up.sql", pgmigrate.Checksum(headRole)
	return fstest.MapFS{
		"migrations/10_base.up.sql":    {Data: base},
		"migrations/20_copy.up.sql":    {Data: []byte("select 20;\n")},
		"migrations/30_renamed.up.sql": {Data: []byte("select 30;\n")},
		"migrations/40_split.up.sql":   {Data: []byte("select 40;\n")},
		"migrations/100_role.up.sql":   {Data: headRole},
	}, pin, role
}

func TestRuleProjectMigrationPartitionKeepsThePureBaseAndEveryBoundary(t *testing.T) {
	t.Parallel()
	head, pin, role := ruleProjectPartitionFixture()
	set, err := partitionRuleProjectMigrations(head, pin, role)
	if err != nil {
		t.Fatal(err)
	}
	base, err := pgmigrate.LoadBuilt(set.Base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if names := []string{base[0].Name, base[1].Name}; len(base) != 2 || !slices.Equal(names, []string{"10_base.up.sql", "90_role.up.sql"}) {
		t.Fatalf("base = %v, want the original base and role alone", base)
	}
	if got, err := fs.ReadFile(set.Base, "migrations/90_role.up.sql"); err != nil || string(got) != "select 2;\n" {
		t.Fatalf("original role = %q (%v)", got, err)
	}
	want := []string{"20_copy.up.sql", "30_renamed.up.sql", "40_split.up.sql", "100_role.up.sql"}
	var names []string
	for i, migration := range set.Features {
		names = append(names, migration.Name)
		boundary, err := set.Through(migration.Version)
		if err != nil {
			t.Fatal(err)
		}
		applied, err := pgmigrate.LoadBuilt(boundary, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		var actual []string
		for _, file := range applied {
			actual = append(actual, file.Name)
		}
		expected := append([]string{"10_base.up.sql"}, want[:i+1]...)
		expected = append(expected, "90_role.up.sql")
		if migration.Name == "100_role.up.sql" {
			expected = []string{"10_base.up.sql", "20_copy.up.sql", "30_renamed.up.sql", "40_split.up.sql", "90_role.up.sql", "100_role.up.sql"}
		}
		if !slices.Equal(actual, expected) {
			t.Errorf("boundary %s = %v, want %v", migration.Name, actual, expected)
		}
	}
	if !slices.Equal(names, want) {
		t.Errorf("features = %v, want %v", names, want)
	}
	if _, err := set.Through(35); err == nil {
		t.Fatal("accepted a boundary that no feature migration carries")
	}
	changed := head["migrations/40_split.up.sql"]
	changed.Data = []byte("select 41;\n")
	other, err := partitionRuleProjectMigrations(head, pin, role)
	if err != nil {
		t.Fatal(err)
	}
	if other.Identity == set.Identity {
		t.Fatal("a changed feature text kept the same template identity")
	}
	if other.TemplateKey("base") == set.TemplateKey("base") {
		t.Fatal("a changed feature text kept the same template key")
	}
	if set.TemplateKey("base") == set.TemplateKey("through-20") {
		t.Fatal("two distinct boundaries shared one template key")
	}
}

func TestRuleProjectMigrationPartitionRefusesAMissingOrChangedBaseline(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(fstest.MapFS, *ruleProjectMigrationPin)
		want   string
	}{
		{"missing base", func(head fstest.MapFS, _ *ruleProjectMigrationPin) { delete(head, "migrations/10_base.up.sql") }, "baseline version 10"},
		{"changed SQL", func(head fstest.MapFS, _ *ruleProjectMigrationPin) {
			head["migrations/10_base.up.sql"].Data = []byte("select 9;")
		}, "baseline identity"},
		{"renamed base", func(head fstest.MapFS, _ *ruleProjectMigrationPin) {
			head["migrations/10_other.up.sql"] = head["migrations/10_base.up.sql"]
			delete(head, "migrations/10_base.up.sql")
		}, "baseline identity"},
		{"empty baseline", func(_ fstest.MapFS, pin *ruleProjectMigrationPin) { pin.Versions = nil }, "no baseline"},
		{"duplicate baseline", func(_ fstest.MapFS, pin *ruleProjectMigrationPin) { pin.Versions = append(pin.Versions, 10) }, "duplicate baseline"},
		{"unmapped role", func(_ fstest.MapFS, pin *ruleProjectMigrationPin) { pin.Role.Head = "101_role.up.sql" }, "mapped role"},
		{"colliding mapped role", func(_ fstest.MapFS, pin *ruleProjectMigrationPin) { pin.Role.Head = "10_base.up.sql" }, "collides with pinned baseline"},
		{"changed mapped role", func(head fstest.MapFS, _ *ruleProjectMigrationPin) {
			head["migrations/100_role.up.sql"].Data = []byte("select 4;")
		}, "mapped role"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			head, pin, role := ruleProjectPartitionFixture()
			row.change(head, &pin)
			if _, err := partitionRuleProjectMigrations(head, pin, role); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("partition = %v, want refusal containing %q", err, row.want)
			}
		})
	}
}

func TestRuleProjectMigrationPartitionRefusesNoFeature(t *testing.T) {
	t.Parallel()
	head, pin, role := ruleProjectPartitionFixture()
	delete(head, "migrations/20_copy.up.sql")
	delete(head, "migrations/30_renamed.up.sql")
	delete(head, "migrations/40_split.up.sql")
	delete(head, "migrations/100_role.up.sql")
	head["migrations/90_role.up.sql"] = &fstest.MapFile{Data: role}
	pin.Role.Head, pin.Role.SHA256 = pin.Role.Base, pgmigrate.Checksum(role)
	if _, err := partitionRuleProjectMigrations(head, pin, role); err == nil || !strings.Contains(err.Error(), "no feature") {
		t.Fatalf("partition = %v, want a non-vacuity refusal", err)
	}
}
