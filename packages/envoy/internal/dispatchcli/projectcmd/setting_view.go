package projectcmd

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingView() (*cobra.Command, dispatchcli.Command) {
	cmd := settingCommand("view SETTING", "Show the value of one setting.", 1, true)
	return cmd, dispatchcli.Command{Tool: settingTool, Run: runSettingView, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: settingSource,
		Description: "Show the value of one setting as JSON. A project setting needs --project KEY; new-issue takes none. " +
			"architecture-sources and spec-sources show every source of the project.",
		Arguments: settingArguments(false),
		Input:     settingNoInput,
		Output:    "The setting and its value. The text is the value as indented JSON.",
		Fields:    []string{"setting", "value"},
		Errors:    "Dispatch refused the read, the project was not found, or Dispatch did not answer.",
		Authority: settingReadAuthority,
		Examples:  []clikit.Example{{Command: "dispatch setting view legion-daemon --project DSP", Class: "fake"}, {Command: "dispatch setting view new-issue", Class: "fake"}},
	}}
}

func runSettingView(ctx context.Context, x dispatchcli.Exec, args []string) error {
	project, err := settingProjectOf(x)
	if err != nil {
		return err
	}
	target, err := settingTargetOf("view", args[0], project)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return settingDryRun(x, "get", target.name, nil, project)
	}
	value, err := newSettingReader(x, project).read(ctx, target.spec)
	if err != nil {
		return err
	}
	body, err := settingJSON(struct {
		Setting string          `json:"setting"`
		Value   json.RawMessage `json:"value"`
	}{target.name, value})
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, body, settingText(value))
}
