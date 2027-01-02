package projectcmd

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingList() (*cobra.Command, dispatchcli.Command) {
	cmd := settingCommand("list", "List each setting, its scope and its value.", 0, false)
	return cmd, dispatchcli.Command{Tool: settingTool, Run: runSettingList, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: settingSource,
		Description: "List each setting with its scope and value. Without --project, project settings show no value and are not read. " +
			"A setting that cannot be read shows its error in place of a value.",
		Input:     settingNoInput,
		Output:    "One row for each setting: setting, scope, and value or error.",
		Fields:    []string{"setting", "scope", "value", "error"},
		Errors:    "No setting could be read, or --project is not a project key.",
		Authority: settingReadAuthority,
		Examples:  []clikit.Example{{Command: "dispatch setting list --project DSP", Class: "fake"}, {Command: "dispatch setting list", Class: "fake"}},
	}}
}

type settingListRow struct {
	Setting string          `json:"setting"`
	Scope   string          `json:"scope"`
	Value   json.RawMessage `json:"value,omitempty"`
	Error   string          `json:"error,omitempty"`
}

func runSettingList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	project, err := settingProjectOf(x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return settingDryRun(x, "list", "", nil, project)
	}
	reader := newSettingReader(x, project)
	rows := make([]settingListRow, 0, len(settingSpecs))
	var first error
	read := false
	for i := range settingSpecs {
		spec := &settingSpecs[i]
		row := settingListRow{Setting: spec.name, Scope: spec.scope}
		if spec.scope == settingProjectScope && project == "" {
			rows = append(rows, row)
			continue
		}
		value, err := reader.read(ctx, spec)
		if err != nil {
			row.Error = settingError(err)
			if first == nil {
				first = err
			}
		} else {
			row.Value, read = value, true
		}
		rows = append(rows, row)
	}
	if project == "" {
		x.Warn("Use --project KEY to read project settings.")
	}
	if !read {
		return first
	}
	body, err := settingJSON(rows)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, body, settingText(body))
}
