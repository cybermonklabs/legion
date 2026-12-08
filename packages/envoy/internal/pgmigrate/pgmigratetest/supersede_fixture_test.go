package pgmigratetest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

func TestSupersedeBuildRecordRequiresExactlyOneJSONValue(t *testing.T) {
	t.Parallel()
	files := map[string]string{"20261201000000_widgets.up.sql": widgets}
	f, err := NewSupersedeFixture(supersedeTree("base", files), supersedeTree("candidate", files), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "supersede-migrate"), []byte("a driver"), 0o755); err != nil {
		t.Fatal(err)
	}
	record, err := f.NewBuildRecord(SupersedeHeadDriver, f.Candidate.Commit, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupersedeBuildRecord(dir, record); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, SupersedeBuildRecordName)
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{" \n\t", "{}", "garbage"} {
		if err := os.WriteFile(file, append(slices.Clone(text), suffix...), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := f.VerifyBuild(dir, SupersedeHeadDriver)
		if suffix == " \n\t" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "JSON") {
			t.Errorf("record with trailing %q: %v", suffix, err)
		}
	}
}

func TestSupersedeEmptyHistoryComparesOnlySharedForwardText(t *testing.T) {
	t.Parallel()
	const name = "20261201000000_widgets.up.sql"
	baseFiles := map[string]string{name: widgets, "20261201000000_widgets.down.sql": "drop table widgets;", "20261201000000_widgets.census.sql": "select 0;"}
	for _, row := range []struct {
		name, file, text string
		refused          bool
	}{
		{"down companion", "20261201000000_widgets.down.sql", "drop table if exists widgets;", false},
		{"census companion", "20261201000000_widgets.census.sql", "-- new census\nselect 0;", false},
		{"forward text", name, widgets + "-- edited forward text\n", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := supersedeTree("base", baseFiles)
			head := supersedeTree("candidate", baseFiles)
			head.Migrations[row.file] = []byte(row.text)
			f, err := NewSupersedeFixture(base, head, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if f.Base.Migrations == f.Candidate.Migrations {
				t.Fatal("the whole-directory digest ignored the edit")
			}
			_, err = f.History(SupersedeFromEmpty)
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), name) || !slices.Equal(f.SharedDifferences, []string{name}) {
					t.Fatalf("shared forward edit: differences %v, refusal %v", f.SharedDifferences, err)
				}
			} else if err != nil || len(f.SharedDifferences) != 0 {
				t.Fatalf("companion-only edit refused history (c): differences %v, %v", f.SharedDifferences, err)
			}
		})
	}
}

// A migration renamed under a replaces line, as the statement rule lets a landed file be renamed,
// keeps its version in both trees. A fresh head database records the candidate's text of that
// version as applied, a text the base's file neither has nor names in a replaces line, so the
// base's reader refuses that row (pgmigrate.Reconcile) for a cause no supersede has, as it refuses
// the head's text of a file that keeps its name. History (c) names it as a shared difference too:
// an ordinary run skips that history and an explicit run fails it, rather than letting the base's
// release fail to boot.
func TestSupersedeEmptyHistoryComparesARenamedSharedMigrationByVersion(t *testing.T) {
	t.Parallel()
	const baseName, headName = "20261201000000_widgets.up.sql", "20261201000000_gadgets.up.sql"
	renamed := "-- replaces: " + identity(baseName, widgets).String() + "\n" + widgets
	f, err := NewSupersedeFixture(
		supersedeTree("base", map[string]string{baseName: widgets}),
		supersedeTree("candidate", map[string]string{headName: renamed}),
		nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.SharedDifferences) == 0 {
		t.Errorf("SharedDifferences is empty; want it to name version 20261201000000, which the candidate renamed from %s to %s and whose text it changed", baseName, headName)
	}
	if _, err := f.History(SupersedeFromEmpty); err == nil {
		t.Errorf("History(%s) accepted the candidate's %s, whose text a fresh head database records as applied and the base's reader refuses", SupersedeFromEmpty, headName)
	}
}
