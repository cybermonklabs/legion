package dispatchcli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/spf13/cobra"
)

// Stdio carries the command's input, output, and error streams.
type Stdio struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Main builds and runs one Dispatch invocation from arguments after the executable name.
func Main(args []string, getenv func(string) string, stdio Stdio, decls []tools.Declaration, groups ...AddGroup) int {
	return NewProgram(getenv, stdio, decls, groups...).Run(context.Background(), args)
}

// NewProgram assembles a fresh Dispatch program from the given declarations and command groups.
func NewProgram(getenv func(string) string, stdio Stdio, decls []tools.Declaration, groups ...AddGroup) *clikit.Program {
	if getenv == nil {
		getenv = os.Getenv
	}
	root := &cobra.Command{Use: "dispatch", Short: "Read and update work in Dispatch"}
	root.SetIn(stdio.Stdin)
	root.SetOut(stdio.Stdout)
	root.SetErr(stdio.Stderr)
	settings := clikit.NewSettings(func(name string) (string, bool) {
		value := getenv(name)
		return value, value != ""
	})
	program := &clikit.Program{
		Root: root, Version: buildversion.String(), Build: buildversion.Current(), Settings: settings,
		Environment: environmentHelp, OutputHelp: outputHelp,
	}
	program.HeldRights = func() ([]clikit.Right, bool) {
		return readHeldRights(func(name string) string {
			value, _ := settings.Lookup(name)
			return value
		})
	}
	r := registrar{program: program, decls: make(map[string]tools.Declaration, len(decls))}
	for _, declaration := range decls {
		r.decls[declaration.Tool] = declaration
	}
	for _, group := range groups {
		group(&r)
	}
	program.Before = migrationBefore(program)
	program.Prepare()
	for _, cmd := range r.hiddenRaw {
		cmd.Args = cobra.ArbitraryArgs
	}
	return program
}

type registrar struct {
	program   *clikit.Program
	decls     map[string]tools.Declaration
	frame     Frame
	hiddenRaw []*cobra.Command
}

func (r *registrar) Add(parent, cmd *cobra.Command, command Command) {
	if command.Tool != "" {
		decl, ok := r.decls[command.Tool]
		if !ok {
			panic("dispatch: no declaration for " + command.Tool)
		}
		command.Declaration.Right = clikit.Right(decl.Right)
		command.Declaration.Steps = nil
		command.Declaration.Checks = nil
		for _, step := range decl.Steps {
			command.Declaration.Steps = append(command.Declaration.Steps, clikit.WriteStep{
				Name: step.Name, Role: string(step.Role), Condition: step.Condition, BuiltFromRead: step.BuiltFrom != "",
			})
		}
		for _, guard := range decl.Guards {
			command.Declaration.Checks = append(command.Declaration.Checks, clikit.ClientCheck{Description: guard.Description, Step: guard.Step})
		}
	}
	parent.AddCommand(cmd)
	r.program.Declare(cmd, command.Declaration)
	if cmd.Hidden && cmd.DisableFlagParsing {
		r.hiddenRaw = append(r.hiddenRaw, cmd)
	}
}

func (r *registrar) Group(name, short string) *cobra.Command {
	for _, child := range r.Root().Commands() {
		if child.Name() == name {
			return child
		}
	}
	group := &cobra.Command{Use: name, Short: short}
	r.Root().AddCommand(group)
	return group
}

func (r *registrar) Migrate(rows ...clikit.MigrationRow) {
	r.program.Migration = append(r.program.Migration, rows...)
}

func (r *registrar) Program() *clikit.Program { return r.program }
func (r *registrar) Root() *cobra.Command     { return r.program.Root }
func (r *registrar) Frame() Frame             { return r.frame }

const heldRightsFile = "held-rights.json"

func readHeldRights(getenv func(string) string) ([]clikit.Right, bool) {
	data, err := os.ReadFile(filepath.Join(stateRoot(getenv), heldRightsFile))
	if err != nil {
		return nil, false
	}
	var rights []clikit.Right
	if err := json.Unmarshal(data, &rights); err != nil || rights == nil {
		return nil, false
	}
	return rights, true
}

func stateRoot(getenv func(string) string) string {
	if dir := getenv("DISPATCH_STATE_DIR"); dir != "" {
		return dir
	}
	dir := getenv("XDG_STATE_HOME")
	if dir == "" {
		dir = filepath.Join(getenv("HOME"), ".local", "state")
	}
	return filepath.Join(dir, "dispatch")
}
