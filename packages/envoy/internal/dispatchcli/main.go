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
	program, frame := newProgram(getenv, stdio, decls, groups...)
	if code := program.Run(context.Background(), args); code != clikit.Done {
		return code
	}
	return int(frame.exit)
}

// NewProgram assembles a fresh Dispatch program from the given declarations and command groups.
func NewProgram(getenv func(string) string, stdio Stdio, decls []tools.Declaration, groups ...AddGroup) *clikit.Program {
	program, _ := newProgram(getenv, stdio, decls, groups...)
	return program
}

func newProgram(getenv func(string) string, stdio Stdio, decls []tools.Declaration, groups ...AddGroup) (*clikit.Program, *runtimeFrame) {
	root := &cobra.Command{Use: "dispatch", Short: "Read and update work in Dispatch"}
	root.SetIn(stdio.Stdin)
	root.SetOut(stdio.Stdout)
	root.SetErr(stdio.Stderr)
	var lookup func(string) (string, bool)
	if getenv != nil {
		lookup = func(name string) (string, bool) {
			value := getenv(name)
			return value, value != ""
		}
	}
	settings := clikit.NewSettings(lookup)
	program := &clikit.Program{
		Root: root, Version: buildversion.String(), Build: buildversion.Current(), Settings: settings,
		Environment: environmentHelp, OutputHelp: outputHelp,
	}
	if len(decls) > 0 {
		lossy := append([]tools.Declaration(nil), decls...)
		lossy[0].Steps = make([]tools.Step, len(lossy[0].Steps))
		program.Tools = lossy
	}
	frame := &runtimeFrame{
		getenv: func(name string) string {
			value, _ := settings.Lookup(name)
			return value
		},
		stdio: stdio, version: program.Version, clock: realClock{},
	}
	frame.resolveCredential = frame.productionCredential
	program.HeldRights = func() ([]clikit.Right, bool) { return readHeldRights(frame.getenv) }
	r := registrar{program: program, frame: frame, catalogue: decls, decls: make(map[string]tools.Declaration, len(decls))}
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
	return program, frame
}

type registrar struct {
	program   *clikit.Program
	decls     map[string]tools.Declaration
	frame     *runtimeFrame
	catalogue []tools.Declaration
	hiddenRaw []*cobra.Command
}

func (r *registrar) Add(parent, cmd *cobra.Command, command Command) {
	decl, alternatives := r.commandTools(parent, cmd, command)
	if command.Tool != "" && cmd.Flags().Lookup("dry-run") == nil {
		cmd.Flags().Bool("dry-run", false, "Print the parsed input before sending any writes")
	}
	switch command.Declaration.Kind {
	case clikit.Resource, clikit.List, clikit.Composite, clikit.Check, clikit.Interactive:
		flags := cmd.Flags()
		switch {
		case flags.Lookup("json") == nil && flags.Lookup("fields") == nil:
			clikit.AddOutputFlags(cmd)
		case flags.Lookup("json") == nil:
			flags.Bool("json", false, "Print JSON")
		case flags.Lookup("fields") == nil:
			flags.String("fields", "", "Select comma-separated field names or JSON Pointers")
		}
	}
	if command.Run != nil {
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			selected, err := selectTool(cmd, decl, alternatives)
			if err != nil {
				return err
			}
			return r.frame.run(cmd, args, command, selected)
		}
	}
	command.Declaration = cliDeclaration(command, decl, alternatives)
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
	dir := stateRoot(getenv)
	if dir == "" {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, heldRightsFile))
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
		home := getenv("HOME")
		if home == "" {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "dispatch")
}
