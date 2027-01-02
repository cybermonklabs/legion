package projectcmd

import (
	"context"
	"net/url"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := settingCommand("delete SETTING", "Remove one setting.", 1, true)
	return cmd, dispatchcli.Command{Tool: settingTool, Run: runSettingDelete, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: settingSource,
		Description: "Remove one setting: legion-daemon, one source, or new-issue, which then takes the environment defaults again. " +
			"default-assignee, default-repository and proven-sessions are fields of the project: change them with dispatch project update KEY. " +
			"gated-steps is read-only.",
		Arguments: settingArguments(false),
		Input:     settingNoInput,
		Output:    "The setting, its value null, and the write's recipients when Dispatch names them. The text is Dispatch's answer as indented JSON, or null.",
		Fields:    []string{"setting", "value", "write_recipients"},
		Errors:    "Dispatch refused the write, or Dispatch did not answer.",
		ExitCodes: []clikit.Exit{{Code: settingUnknownExit, Meaning: settingUnknownMeaning}},
		Authority: settingWriteAuthority,
		Examples: []clikit.Example{
			{Command: "dispatch setting delete architecture-sources/acme/widgets --project DSP", Class: "fake"},
			{Command: "dispatch setting delete new-issue --dry-run", Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}}
}

func runSettingDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	project, err := settingProjectOf(x)
	if err != nil {
		return err
	}
	target, err := settingTargetOf("delete", args[0], project)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return settingDryRun(x, "unset", target.name, nil, project)
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	in := dispatchcli.StepInput{Path: target.path()}
	if target.spec.name == "spec-sources" {
		in.Query = url.Values{"session": {actor.ID}}
	} else {
		in.Body = settingActorBody{Actor: actor}
	}
	return settingWrite(ctx, x, target.spec.deleteStep, in, target.name, true)
}
