package dispatchcli

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func TestMigrationRefusals(t *testing.T) {
	rows := []clikit.MigrationRow{
		{Old: "dispatch read REF", Class: clikit.MigrationUnchanged},
		{Old: "dispatch read --issue KEY", Class: clikit.MigrationRetired, New: []string{"dispatch read KEY"}},
		{Old: "dispatch issue", Class: clikit.MigrationRetired, New: []string{"dispatch issue create"}},
		{Old: "dispatch issue blocker add", Class: clikit.MigrationRetired, New: []string{"dispatch issue update KEY --needs KEY2"}},
		{Old: "dispatch result", Class: clikit.MigrationSplit, New: []string{"dispatch result record", "dispatch result retract ID"}},
		{Old: "dispatch result --project KEY", Class: clikit.MigrationRetired, New: []string{"dispatch result record --project KEY"}},
		{Old: "dispatch start-state", Class: clikit.MigrationRetired, Note: "Read the issue to see why it waits."},
		{Old: "dispatch older REF", Class: clikit.MigrationUnchanged},
	}
	type scenario struct {
		args  []string
		code  int
		forms []string
	}
	cases := []scenario{
		{args: []string{"read", "DSP-7"}, code: 0},
		{args: []string{"read", "--issue=DSP-7"}, code: 2, forms: []string{"dispatch read DSP-7"}},
		{args: []string{"read", "--output", "--issue", "DSP-7"}, code: 0},
		{args: []string{"read", "--", "--issue"}, code: 0},
		{args: []string{"issue", "create"}, code: 0},
		{args: []string{"issue", "blocker", "add", "--issue", "DSP-7"}, code: 2, forms: []string{"dispatch issue update KEY --needs KEY2"}},
		{args: []string{"result", "--observed", "current"}, code: 2, forms: []string{"dispatch result record", "dispatch result retract ID"}},
		{args: []string{"result", "--project", "DSP"}, code: 2, forms: []string{"dispatch result record --project DSP"}},
		{args: []string{"start-state"}, code: 2, forms: []string{"Read the issue to see why it waits."}},
		{args: []string{"issue", "blocker", "add"}, code: 2, forms: []string{"dispatch issue update KEY --needs KEY2"}},
	}
	check := func(rows []clikit.MigrationRow, test scenario) string {
		var stderr bytes.Buffer
		calls := 0
		setup := func(r Registrar) {
			r.Migrate(rows...)
			read := &cobra.Command{Use: "read REF", RunE: func(*cobra.Command, []string) error { calls++; return nil }}
			read.Flags().String("output", "", "Output path")
			r.Add(r.Root(), read, Command{Declaration: clikit.Declaration{
				Right: clikit.NoRight, Arguments: []clikit.Argument{{Name: "REF", Required: true}},
				RefusedFlags: map[string]string{"issue": "read REF"},
			}})
			issue := r.Group("issue", "Work with issues")
			create := &cobra.Command{Use: "create", RunE: func(*cobra.Command, []string) error { calls++; return nil }}
			r.Add(issue, create, Command{Declaration: clikit.Declaration{Right: clikit.NoRight}})
			r.Group("result", "Work with results").AddCommand(&cobra.Command{Use: "record", Run: func(*cobra.Command, []string) { calls++ }})
		}
		code := Main(test.args, nil, Stdio{Stdout: io.Discard, Stderr: &stderr}, nil, setup)
		if code != test.code {
			return "unexpected exit"
		}
		if (calls == 1) != (test.code == 0) {
			return "unexpected number of operation calls"
		}
		for _, form := range test.forms {
			if !strings.Contains(stderr.String(), form) {
				return "missing form: " + form
			}
		}
		return ""
	}
	for _, test := range cases {
		if mismatch := check(rows, test); mismatch != "" {
			t.Errorf("dispatch %v: %s", test.args, mismatch)
		}
	}
	wrongClass := append([]clikit.MigrationRow(nil), rows...)
	wrongClass[0].Class = clikit.MigrationRetired
	if mismatch := check(wrongClass, cases[0]); mismatch != "" {
		t.Errorf("Registered leaf lost precedence: %s", mismatch)
	}
	older := func(rows []clikit.MigrationRow) (int, string) {
		var stderr bytes.Buffer
		code := Main([]string{"older", "DSP-7"}, nil, Stdio{Stdout: io.Discard, Stderr: &stderr}, nil, func(r Registrar) { r.Migrate(rows...) })
		return code, stderr.String()
	}
	if code, stderr := older(rows); code != 2 || strings.Contains(stderr, "The old form") || !strings.Contains(stderr, `Unknown command "older"`) {
		t.Errorf("The unchanged old form was refused as an old form: exit %d, stderr %q", code, stderr)
	}
	wrongClass[len(wrongClass)-1].Class = clikit.MigrationRetired
	if code, stderr := older(wrongClass); code != 2 || !strings.Contains(stderr, `The old form "dispatch older REF" is retired.`) {
		t.Errorf("The planted retired row did not refuse the unregistered form: exit %d, stderr %q", code, stderr)
	}
	missingForm := append([]clikit.MigrationRow(nil), rows...)
	missingForm[4].New = []string{"dispatch result record"}
	if mismatch := check(missingForm, cases[6]); mismatch != "missing form: dispatch result retract ID" {
		t.Errorf("Incomplete split: control produced %q", mismatch)
	}
}

func TestMigrationBindsPositionalAndFlagOperands(t *testing.T) {
	rows := []clikit.MigrationRow{
		{Old: "dispatch older REF", Class: clikit.MigrationRetired, New: []string{"dispatch read REF"}},
		{Old: "dispatch older REF --project KEY", Class: clikit.MigrationRetired, New: []string{"dispatch artifact view KEY/artifact/REF"}},
		{Old: "dispatch older KEY/artifact/SLUG --format short", Class: clikit.MigrationRetired, New: []string{"dispatch artifact view KEY/artifact/SLUG"}, Note: "Read SLUG in KEY before REF."},
		{Old: "dispatch older KEY/artifact/SLUG --format short", Class: clikit.MigrationRetired, New: []string{"dispatch issue view KEY"}},
	}
	for _, test := range []struct {
		args []string
		want string
		note string
	}{
		{[]string{"older", "notes", "--project", "DSP"}, "dispatch artifact view DSP/artifact/notes", ""},
		{[]string{"older", "DSP-1/artifact/notes", "--format=short", "--project", "DSP"}, "dispatch artifact view DSP-1/artifact/notes", "Read notes in DSP-1 before REF."},
		{[]string{"older", "DSP-1/spec/notes", "--format=short"}, "dispatch read DSP-1/spec/notes", ""},
	} {
		var stderr bytes.Buffer
		code := Main(test.args, nil, Stdio{Stdout: io.Discard, Stderr: &stderr}, nil, func(r Registrar) { r.Migrate(rows...) })
		if code != 2 || !strings.Contains(stderr.String(), test.want) || !strings.Contains(stderr.String(), test.note) || strings.Contains(stderr.String(), "dispatch issue view DSP-1") {
			t.Errorf("dispatch %v exit %d, stderr %q", test.args, code, stderr.String())
		}
	}
}

func TestMigrationRegisteredLeafUsesRowsForRemovedFlags(t *testing.T) {
	for _, args := range [][]string{{"read", "--issue", "DSP-7"}, {"read", "--issue=DSP-7"}} {
		var stdout, stderr bytes.Buffer
		code := Main(args, func(name string) string {
			t.Errorf("Retired flag read a setting: %s", name)
			return ""
		}, Stdio{Stdout: &stdout, Stderr: &stderr}, nil, func(r Registrar) {
			r.Migrate(clikit.MigrationRow{
				Old:   "dispatch read --issue KEY",
				Class: clikit.MigrationSplit,
				New:   []string{"dispatch issue inspect KEY", "dispatch artifact inspect KEY/spec"},
			})
			r.Add(r.Root(), &cobra.Command{Use: "read REF", Run: func(*cobra.Command, []string) {
				t.Error("Retired flag ran the leaf")
			}}, Command{Declaration: clikit.Declaration{Right: clikit.NoRight, Arguments: []clikit.Argument{{Name: "REF", Required: true}}}})
		})
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "dispatch issue inspect DSP-7") || !strings.Contains(stderr.String(), "dispatch artifact inspect DSP-7/spec") {
			t.Errorf("dispatch %v exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}
