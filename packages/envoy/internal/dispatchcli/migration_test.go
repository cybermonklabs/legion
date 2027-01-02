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
	}
	check := func(rows []clikit.MigrationRow, test scenario) string {
		var stderr bytes.Buffer
		calls := 0
		setup := func(r Registrar) {
			r.Migrate(rows...)
			read := &cobra.Command{Use: "read REF", RunE: func(*cobra.Command, []string) error { calls++; return nil }}
			read.Flags().String("output", "", "Output path")
			r.Add(r.Root(), read, Command{Declaration: clikit.Declaration{Right: clikit.NoRight, Arguments: []clikit.Argument{{Name: "REF", Required: true}}}})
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
	if mismatch := check(wrongClass, cases[0]); mismatch != "unexpected exit" {
		t.Errorf("Refused unchanged form: control produced %q", mismatch)
	}
	missingForm := append([]clikit.MigrationRow(nil), rows...)
	missingForm[4].New = []string{"dispatch result record"}
	if mismatch := check(missingForm, cases[6]); mismatch != "missing form: dispatch result retract ID" {
		t.Errorf("Incomplete split: control produced %q", mismatch)
	}
}
