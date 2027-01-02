package launchercmd

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func checkLauncherMigrations(t *testing.T, rows []clikit.MigrationRow) error {
	t.Helper()
	for _, tc := range []struct {
		args    []string
		exit    int
		old     string
		message string
	}{
		{[]string{"report", "--dry-run"}, 0, "", "dry run, no action taken"},
		{[]string{"task", "take", "--task", "build", "--issue", "DSP-2"}, 2, "dispatch task take --task TASK --issue KEY", "\n- dispatch task take build --issue DSP-2"},
		{[]string{"start-task"}, 2, "dispatch start-task", "\n- dispatch task start"},
	} {
		var out, err bytes.Buffer
		got := dispatchcli.Main(tc.args, func(string) string { return "" }, dispatchcli.Stdio{Stdout: &out, Stderr: &err}, nil, frameGroup(testFrame{}, rows))
		refused := tc.old == "" || strings.Contains(err.String(), fmt.Sprintf("The old form %q", tc.old))
		if got != tc.exit || !refused || !strings.Contains(out.String()+err.String(), tc.message) {
			return fmt.Errorf("%s: exit %d, stdout %q, stderr %q; expected %d, the refusal of %q and %q", strings.Join(tc.args, " "), got, out.String(), err.String(), tc.exit, tc.old, tc.message)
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
		{"split form unchanged", "dispatch task take --task TASK --issue KEY", func(row *clikit.MigrationRow) {
			row.Class = clikit.MigrationUnchanged
		}},
		{"retired form unchanged", "dispatch start-task", func(row *clikit.MigrationRow) {
			row.Class = clikit.MigrationUnchanged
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
