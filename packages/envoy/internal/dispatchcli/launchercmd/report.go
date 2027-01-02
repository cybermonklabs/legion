package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addReport(program *clikit.Program, root *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "report", Short: "Submit a report for the launcher-managed task"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return runReport(cmd, frame, out) }
	addReportFlags(cmd)
	root.AddCommand(cmd)
	declaration := reportDeclaration("dispatch report --body-file report.json")
	declaration.Kind = clikit.Composite
	declaration.Fields = []string{"key", "saved", "sent", "status"}
	declaration.Output = "The saved request's key, delivery state, and HTTP status if confirmed. Pending guidance goes to stderr."
	program.Declare(cmd, declaration)
}
