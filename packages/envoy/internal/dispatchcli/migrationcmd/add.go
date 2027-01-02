// Package migrationcmd gives the dispatch program its migration table, the rows of each form of
// today's dispatch that the Go tree changes, and the hidden leaves of the old commands that refuse
// with a line of their own, so each old form exits 2 before any request and names its new forms.
package migrationcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

// Add gives the frame the rows of MigrationRows and registers the hidden leaf of each old command
// whose refusal has its own line.
func Add(r dispatchcli.Registrar) {
	r.Migrate(MigrationRows()...)
	for _, command := range retiredCommands {
		addHidden(r, command.name, "dispatch "+command.name+" is gone. It exits 2 before any request and names the dispatch api call that does its job.", runRetired(command))
	}
	addHidden(r, "doc-read", "dispatch doc-read is retired. It exits 2 before any request and names the dispatch read form of the document it names.", runDocRead)
	addHidden(r, "handoff-read", "dispatch handoff-read is retired. It exits 2 before any request and names the dispatch read form of the handoff it names.", runHandoffRead)
}

func addHidden(r dispatchcli.Registrar, name, description string, run dispatchcli.Run) {
	cmd := &cobra.Command{Use: name, Short: description, Hidden: true, DisableFlagParsing: true, Args: cobra.ArbitraryArgs}
	r.Add(r.Root(), cmd, dispatchcli.Command{
		Declaration: clikit.Declaration{
			Kind:        clikit.Execution,
			Right:       clikit.NoRight,
			Source:      "local",
			Description: description,
			Input:       "Any words; the command reads none of them as input.",
			Output:      "None: the command refuses.",
			Errors:      "Never: each call exits 2.",
			Authority:   "Local. It sends no request.",
		},
		Run: run,
	})
}
