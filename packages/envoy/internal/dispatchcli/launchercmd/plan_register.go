package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addPlanRegister(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "register REF@vN", Short: "Register a version of a plan with Legion"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return runPlanRegister(cmd, frame, out, args[0]) }
	inputFlags(cmd, "cancellations-json", "JSON list of task cancellations")
	inputFlags(cmd, "transfers-json", "JSON list of task transfers")
	inputFlags(cmd, "archives-json", "JSON list of task archives")
	cmd.Flags().Bool("dry-run", false, "Print the planned request without sending it")
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Right: daemonRight, Source: "daemon",
		Description: "Resolve a named plan in Dispatch and register the version with Legion. An issue-qualified artifact ID needs no lookup.",
		Input:       "Give a versioned reference and any dispositions. Each disposition list accepts inline JSON, a file or stdin.",
		Output:      "Legion's registered plan, or the request preview on a dry run.",
		Fields:      []string{"plan", "/plan/version", "/plan/added", "/plan/tasks", "/plan/tasks/-/id", "/plan/attempts", "method", "path", "body"},
		Errors:      "The reference or a list is invalid, Dispatch cannot resolve the plan, or Legion refuses registration.",
		Authority:   "Legion checks the architect's process proof and authority over the issue.",
		Flags: map[string]clikit.FlagDetails{
			"cancellations-json": {FileForm: "cancellations-json-file"},
			"transfers-json":     {FileForm: "transfers-json-file"},
			"archives-json":      {FileForm: "archives-json-file"},
		},
		Arguments: []clikit.Argument{{Name: "REF@vN", Binding: "ref", Required: true, Description: "A versioned plan reference such as DSP-1/plan@v3."}},
		Examples:  []clikit.Example{{Command: "dispatch plan register DSP-1/plan@v3 --dry-run", Class: "dry-run"}},
		Marks:     clikit.Marks{Writes: true}, Operation: "POST /legion/v1/plans/register",
		ExitCodes: []clikit.Exit{{Code: unknown, Meaning: "Legion may have registered the plan. Read the plan before trying again."}},
	})
}
