package migrationcmd

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

type addedLeaf struct {
	parent *cobra.Command
	cmd    *cobra.Command
	c      dispatchcli.Command
}

type fakeRegistrar struct {
	root  *cobra.Command
	rows  []clikit.MigrationRow
	added []addedLeaf
}

func (f *fakeRegistrar) Add(parent, cmd *cobra.Command, c dispatchcli.Command) {
	parent.AddCommand(cmd)
	f.added = append(f.added, addedLeaf{parent: parent, cmd: cmd, c: c})
}

func (f *fakeRegistrar) Group(name, short string) *cobra.Command {
	group := &cobra.Command{Use: name, Short: short}
	f.root.AddCommand(group)
	return group
}

func (f *fakeRegistrar) Migrate(rows ...clikit.MigrationRow) { f.rows = append(f.rows, rows...) }

func (f *fakeRegistrar) Program() *clikit.Program { return nil }

func (f *fakeRegistrar) Root() *cobra.Command { return f.root }

func (f *fakeRegistrar) Frame() dispatchcli.Frame { return nil }

func added() *fakeRegistrar {
	r := &fakeRegistrar{root: &cobra.Command{Use: "dispatch"}}
	Add(r)
	return r
}

// TestAddMigratesTheRows: Add hands the frame every row of MigrationRows, in its order, through
// Registrar.Migrate.
func TestAddMigratesTheRows(t *testing.T) {
	r := added()
	if !reflect.DeepEqual(r.rows, MigrationRows()) {
		t.Fatalf("Add migrated %d rows, MigrationRows gives %d, or they differ", len(r.rows), len(MigrationRows()))
	}
}

// TestAddHiddenLeaves: Add registers a hidden root leaf for each of the eleven INFRA-10520
// commands, which takes every word as an operand, needs no right, has no tool and so no step,
// and refuses with the command's own plan line.
func TestAddHiddenLeaves(t *testing.T) {
	r := added()
	var names []string
	for _, leaf := range r.added {
		names = append(names, leaf.cmd.Name())
		if leaf.parent != r.root || !leaf.cmd.Hidden || !leaf.cmd.DisableFlagParsing || leaf.c.Tool != "" ||
			leaf.c.Declaration.Kind != clikit.Execution || leaf.c.Declaration.Right != clikit.NoRight || leaf.c.Run == nil {
			t.Errorf("%s: parent %q, hidden %v, no flag parsing %v, tool %q, kind %q, right %q", leaf.cmd.Name(), leaf.parent.Name(), leaf.cmd.Hidden, leaf.cmd.DisableFlagParsing, leaf.c.Tool, leaf.c.Declaration.Kind, leaf.c.Declaration.Right)
		}
		if err := leaf.cmd.Args(leaf.cmd, []string{"--issue", "DSP-1", "extra"}); err != nil {
			t.Errorf("%s refuses operands: %v", leaf.cmd.Name(), err)
		}
		if want, err := expectedRetiredLine(leaf.cmd.Name(), retiredCallers[0]); err == nil {
			x := &cmdtest.Exec{Identity: retiredCallers[0].identity}
			var refusal *clikit.CommandError
			err := leaf.c.Run(t.Context(), x, nil)
			if !errors.As(err, &refusal) || !slices.Equal(refusal.Problem.Problems, []string{want}) {
				t.Errorf("%s refuses with %v, want %q", leaf.cmd.Name(), err, want)
			}
		}
	}
	slices.Sort(names)
	var want []string
	for name := range planNamedLines {
		want = append(want, name)
	}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("hidden leaves %v, want %v", names, want)
	}
}
