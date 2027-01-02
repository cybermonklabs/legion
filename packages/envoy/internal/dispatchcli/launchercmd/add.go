// Package launchercmd registers Dispatch's launcher and Legion daemon commands.
package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

// Add registers the launcher and daemon leaves. Set the frame's other Before hook first.
func Add(r dispatchcli.Registrar) {
	program, root, frame := r.Program(), r.Root(), r.Frame()
	r.Migrate(MigrationRows()...)
	agent := group(root, "agent", "Inspect the calling agent")
	task := group(root, "task", "Work on a Legion task")
	plan := group(root, "plan", "Work with Legion plans")
	issue := group(root, "issue", "Work with Dispatch issues")
	addAgentView(program, agent, frame)
	addTaskStart(program, task, frame)
	addTaskWait(program, task, frame)
	addTaskReport(program, task, frame)
	addTaskTake(program, task, frame)
	addReport(program, root, frame)
	addPlanRegister(program, plan, frame)
	addIssueClose(program, issue, frame)

	before := program.Before
	program.Before = func(args []string) (*cobra.Command, error) {
		if err := refuseMigration(program.Migration, args); err != nil {
			return root, err
		}
		if before != nil {
			return before(args)
		}
		return nil, nil
	}
}

func group(root *cobra.Command, name, short string) *cobra.Command {
	for _, cmd := range root.Commands() {
		if cmd.Name() == name {
			return cmd
		}
	}
	cmd := &cobra.Command{Use: name, Short: short}
	root.AddCommand(cmd)
	return cmd
}
