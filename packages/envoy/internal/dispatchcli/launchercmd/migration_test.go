package launchercmd

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func checkLauncherMigrations(t *testing.T, rows []clikit.MigrationRow) error {
	for _, tc := range []struct {
		args    []string
		exit    int
		message string
	}{
		{[]string{"report", "--dry-run"}, 0, "dry run, no action taken"},
		{[]string{"task", "take", "--task", "build", "--issue", "DSP-2"}, 2, "dispatch task take TASK --issue KEY"},
	} {
		test := testProgram(testFrame{})
		test.Migration = rows
		var out, err bytes.Buffer
		test.Root.SetOut(&out)
		test.Root.SetErr(&err)
		got := test.Run(t.Context(), tc.args)
		if got != tc.exit || !strings.Contains(out.String()+err.String(), tc.message) {
			return fmt.Errorf("%s: exit %d, stdout %q, stderr %q; expected %d and %q", strings.Join(tc.args, " "), got, out.String(), err.String(), tc.exit, tc.message)
		}
	}
	return nil
}

func TestLauncherMigrations(t *testing.T) {
	if err := checkLauncherMigrations(t, MigrationRows()); err != nil {
		t.Fatal(err)
	}
}

func TestLauncherMigrationControls(t *testing.T) {
	for _, tc := range []struct {
		name, old string
		change    func(*clikit.MigrationRow)
	}{
		{"unchanged form refused", "dispatch report", func(row *clikit.MigrationRow) {
			row.Class = clikit.MigrationRetired
			row.New = []string{"dispatch task report"}
		}},
		{"split form missing", "dispatch task take --task TASK --issue KEY", func(row *clikit.MigrationRow) {
			row.New = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := MigrationRows()
			for i := range rows {
				if rows[i].Old == tc.old {
					tc.change(&rows[i])
				}
			}
			if err := checkLauncherMigrations(t, rows); err == nil {
				t.Fatalf("migration check accepted the planted fault in %s", tc.old)
			} else {
				t.Log(err)
			}
		})
	}
}

func TestLauncherCatalogue(t *testing.T) {
	p := testProgram(testFrame{})
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
}
