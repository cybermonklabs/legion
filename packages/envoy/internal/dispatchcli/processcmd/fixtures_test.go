package processcmd_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatchcli/processcmd"
	"github.com/spf13/cobra"
)

type registrar struct {
	root     *cobra.Command
	program  *clikit.Program
	commands map[string]dispatchcli.Command
	leaves   map[string]*cobra.Command
	rows     []clikit.MigrationRow
}

func newRegistrar() *registrar {
	root := &cobra.Command{Use: "dispatch"}
	return &registrar{root: root, program: &clikit.Program{Root: root}, commands: map[string]dispatchcli.Command{}, leaves: map[string]*cobra.Command{}}
}

func (r *registrar) Add(parent, cmd *cobra.Command, c dispatchcli.Command) {
	parent.AddCommand(cmd)
	path := strings.TrimPrefix(cmd.CommandPath(), "dispatch ")
	r.commands[path] = c
	r.leaves[path] = cmd
	r.program.Declare(cmd, c.Declaration)
}

func (r *registrar) Group(name, short string) *cobra.Command {
	for _, child := range r.root.Commands() {
		if child.Name() == name {
			return child
		}
	}
	group := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(group)
	return group
}

func (r *registrar) Migrate(rows ...clikit.MigrationRow) { r.rows = append(r.rows, rows...) }
func (r *registrar) Program() *clikit.Program            { return r.program }
func (r *registrar) Root() *cobra.Command                { return r.root }
func (r *registrar) Frame() dispatchcli.Frame            { return nil }

func leaf(t *testing.T, path string) (*cobra.Command, dispatchcli.Command) {
	t.Helper()
	r := newRegistrar()
	processcmd.Add(r)
	cmd, ok := r.leaves[path]
	if !ok {
		t.Fatalf("processcmd.Add registered no leaf %q", path)
	}
	return cmd, r.commands[path]
}

func run(t *testing.T, path string, env map[string]string, args ...string) (*cmdtest.Exec, error) {
	t.Helper()
	cmd, command := leaf(t, path)
	words := args
	if !cmd.DisableFlagParsing {
		if err := cmd.Flags().Parse(args); err != nil {
			t.Fatalf("parse %q: %v", args, err)
		}
		words = cmd.Flags().Args()
	}
	x := &cmdtest.Exec{Cmd: cmd, Env: env}
	return x, command.Run(context.Background(), x, words)
}

func wantExit(t *testing.T, err error, code int) {
	t.Helper()
	var exit dispatchcli.ExitCode
	if !errors.As(err, &exit) || int(exit) != code {
		t.Fatalf("Run() = %v, want exit %d", err, code)
	}
}

func printed(x *cmdtest.Exec) string {
	var out strings.Builder
	for _, p := range x.Printed {
		out.WriteString(p.Text)
	}
	return out.String()
}
