// Package projectcmd holds the project and spec-tree leaves of the Go dispatch: project create,
// list and update, architecture sync and architecture source list, setting list, view, set and
// delete, priority list, limit list, inbox view, step list, handoff record, and statement and check
// create, update and delete.
package projectcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

type leaf func() (*cobra.Command, dispatchcli.Command)

// Add registers the leaves of this package.
func Add(r dispatchcli.Registrar) {
	add := func(parent *cobra.Command, leaves ...leaf) {
		for _, l := range leaves {
			cmd, c := l()
			r.Add(parent, cmd, c)
		}
	}
	add(r.Group("project", "Create, list and change projects."), projectCreate, projectList, projectUpdate)
	architecture := r.Group("architecture", "Sync a project's architecture and list its sources.")
	add(architecture, architectureSync)
	source := &cobra.Command{Use: "source", Short: "List a project's architecture sources."}
	architecture.AddCommand(source)
	add(source, architectureSourceList)
	add(r.Group("setting", "List, show, set and remove settings."), settingList, settingView, settingSet, settingDelete)
	add(r.Group("priority", "List priorities."), priorityList)
	add(r.Group("limit", "List the caller's limits."), limitList)
	add(r.Group("inbox", "Show the caller's inbox."), inboxView)
	add(r.Group("step", "List an issue's steps."), stepList)
	add(r.Group("handoff", "Record handoffs."), handoffRecord)
	add(r.Group("statement", "Create, change and delete spec statements."), statementCreate, statementUpdate, statementDelete)
	add(r.Group("check", "Create, change and delete checks that serve spec statements."), checkCreate, checkUpdate, checkDelete)
}
