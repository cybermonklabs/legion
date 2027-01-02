package dispatchcli

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
)

type toolTarget struct {
	declaration tools.Declaration
	flags       []string
}

func (r *registrar) commandTools(parent, cmd *cobra.Command, command Command) (tools.Declaration, []toolTarget) {
	if command.Tool == "" {
		return tools.Declaration{Steps: command.Steps}, nil
	}
	decl, ok := r.decls[command.Tool]
	if !ok {
		panic("dispatch: no declaration for " + command.Tool)
	}
	path := append(strings.Fields(parent.CommandPath())[1:], cmd.Name())
	for _, form := range decl.Commands {
		if slices.Equal(form.Path, path) {
			decl.Right = decl.RightOf(form)
		}
	}
	var targets []toolTarget
	for _, candidate := range r.catalogue {
		if candidate.Tool == decl.Tool {
			continue
		}
		for _, form := range candidate.Commands {
			if len(form.Targets) != 0 && slices.Equal(form.Path, path) {
				targets = append(targets, toolTarget{declaration: candidate, flags: form.Targets})
			}
		}
	}
	return decl, targets
}

func cliDeclaration(command Command, decl tools.Declaration, alternatives []toolTarget) clikit.Declaration {
	out := command.Declaration
	if decl.Tool != "" {
		out.Right = clikit.Right(decl.Right)
		out.Checks = nil
	}
	if decl.Tool != "" || len(command.Steps) != 0 {
		out.Steps = nil
	}
	declaredGuards := make(map[string]bool)
	add := func(d tools.Declaration) {
		for _, step := range d.Steps {
			out.Steps = append(out.Steps, clikit.WriteStep{Name: step.Name, Role: string(step.Role), Condition: step.Condition, BuiltFromRead: step.BuiltFrom != ""})
		}
		for _, guard := range d.Guards {
			if command.Guards[guard.Step] == nil {
				panic(fmt.Sprintf("dispatch: %s declares a guard for %q without a callback", d.Tool, guard.Step))
			}
			declaredGuards[guard.Step] = true
			description := guard.Description
			if guard.ServerTwin != "" {
				description += " Server check: " + guard.ServerTwin + "."
			} else if guard.Notice != "" {
				description += " " + guard.Notice
			}
			out.Checks = append(out.Checks, clikit.ClientCheck{Description: description, Step: guard.Step})
		}
	}
	add(decl)
	for _, target := range alternatives {
		add(target.declaration)
	}
	for step := range command.Guards {
		if !declaredGuards[step] {
			panic(fmt.Sprintf("dispatch: %s has a guard callback for undeclared guard %q", command.Tool, step))
		}
	}
	return out
}

func selectTool(cmd *cobra.Command, defaultTool tools.Declaration, alternatives []toolTarget) (tools.Declaration, error) {
	selected := defaultTool
	for _, target := range alternatives {
		match := true
		for _, name := range target.flags {
			flag := cmd.Flag(strings.TrimPrefix(name, "--"))
			match = match && flag != nil && flag.Changed && flag.Value.String() != "" && flag.Value.String() != "false"
		}
		if !match {
			continue
		}
		if selected.Tool != defaultTool.Tool && selected.Tool != target.declaration.Tool {
			return tools.Declaration{}, clikit.Usage("Choose flags for one target.")
		}
		selected = target.declaration
	}
	return selected, nil
}

func (f *runtimeFrame) run(cmd *cobra.Command, args []string, command Command, selected tools.Declaration) error {
	stdout := cmd.OutOrStdout()
	var output bytes.Buffer
	cmd.SetOut(&output)
	defer cmd.SetOut(stdout)
	x := &commandExec{
		runtimeFrame: f, cmd: cmd, args: args, declaration: selected, guards: command.Guards,
		dryRunReads: command.DryRunReads, oneWrite: command.OneWrite,
		sessionless: cmd.CommandPath() == "dispatch result record" && flagValue(cmd, "project") != "",
		stdout:      stdout,
	}
	if command.Tool != "" {
		for _, step := range command.Steps {
			x.own = append(x.own, step.Name)
		}
	}
	err := command.Run(cmd.Context(), x, args)
	var exit ExitCode
	if errors.As(err, &exit) {
		f.exit = exit
		err = nil
	}
	x.recordResult(err)
	if err != nil {
		failure := commandFailure(err, x.writes)
		var commandErr *clikit.CommandError
		if errors.As(failure, &commandErr) && len(x.notices) != 0 {
			problem := *commandErr
			problem.Problem.Problems = append(slices.Clone(commandErr.Problem.Problems), x.notices...)
			return &problem
		}
		return failure
	}
	if x.writtenErr != nil {
		return x.writtenErr
	}
	if bytes.HasPrefix(output.Bytes(), []byte(x.writtenLine)) {
		output.Next(len(x.writtenLine))
	} else if x.writtenLine != "" && bytes.Equal(output.Bytes(), []byte(strings.TrimSuffix(x.writtenLine, "\n"))) {
		output.Reset()
	}
	for _, notice := range x.notices {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	_, err = output.WriteTo(stdout)
	return err
}

func (x *commandExec) recordResult(err error) {
	if x.DryRun() || x.declaration.Tool == "" || x.identity == nil || x.sessionless {
		return
	}
	identity, failure := x.identity()
	if failure != nil || identity.Session == "" || identity.Source != Launcher && x.Getenv("DISPATCH_HOST") == "" {
		return
	}
	entry := ResultEntry{Tool: x.declaration.Tool}
	if err != nil {
		var usage *clikit.CommandError
		if errors.As(err, &usage) {
			entry.Error = usage.Problem.Code
		} else {
			entry.Error = "The Dispatch call failed."
		}
	}
	state := localState{getenv: x.getenv, clock: x.clock}
	if err := state.UpdateSession(identity.Session, nil, &entry); err != nil {
		x.Warn("Could not record the result in the session's local ledger: " + err.Error())
	}
}
