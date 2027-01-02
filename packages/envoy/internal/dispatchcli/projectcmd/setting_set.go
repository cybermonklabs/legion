package projectcmd

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingSet() (*cobra.Command, dispatchcli.Command) {
	cmd := settingCommand("set SETTING VALUE", "Set one setting.", 2, true)
	return cmd, dispatchcli.Command{Tool: settingTool, Run: runSettingSet, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: settingSource,
		Description: "Set one setting. legion-daemon takes the daemon's state URL, a source takes its branch, and new-issue takes a JSON object " +
			"with string label and session. default-assignee, default-repository and proven-sessions are fields of the project: " +
			"set them with dispatch project update KEY. gated-steps is read-only.",
		Arguments: settingArguments(true),
		Input:     settingNoInput,
		Output:    "The setting, the value Dispatch stored, and the write's recipients when Dispatch names them. The text is Dispatch's answer as indented JSON.",
		Fields:    []string{"setting", "value", "write_recipients"},
		Errors:    "Dispatch refused the write, or Dispatch did not answer.",
		ExitCodes: []clikit.Exit{{Code: settingUnknownExit, Meaning: settingUnknownMeaning}},
		Authority: settingWriteAuthority,
		Examples: []clikit.Example{
			{Command: "dispatch setting set spec-sources/acme/widgets main --project DSP", Class: "fake"},
			{Command: `dispatch setting set new-issue '{"label":"triage","session":""}' --dry-run`, Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}}
}

func runSettingSet(ctx context.Context, x dispatchcli.Exec, args []string) error {
	project, err := settingProjectOf(x)
	if err != nil {
		return err
	}
	target, err := settingTargetOf("set", args[0], project)
	if err != nil {
		return err
	}
	value := args[1]
	if target.spec.source && strings.TrimSpace(value) == "" {
		return clikit.Usage("A source branch must not be blank.")
	}
	var newIssue projects.SettingNewIssue
	if target.spec.name == "new-issue" {
		if newIssue, err = settingNewIssueOf(value); err != nil {
			return err
		}
	}
	if err := settingValueText(value); err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return settingDryRun(x, "set", target.name, &value, project)
	}
	in := dispatchcli.StepInput{Path: target.path()}
	switch {
	case target.spec.source:
		in.Body = projects.SettingSourcePut{Actor: actor, Branch: value}
	case target.spec.name == "new-issue":
		in.Body = projects.SettingNewIssuePut{Actor: actor, Label: newIssue.Label, Session: newIssue.Session}
	default:
		in.Body = projects.SettingLegionDaemonPut{Actor: actor, StateURL: value}
	}
	answer, err := x.Step(ctx, target.spec.setStep, in, nil)
	if err != nil {
		return err
	}
	return settingWriteAnswer(x, answer, target.name, false)
}
