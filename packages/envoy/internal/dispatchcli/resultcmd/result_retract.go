package resultcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/results"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

func addResultRetract(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "retract ID", Short: "Retract a recorded result, which then stops counting"}
	cmd.Flags().String("reason", "", "Why the result is wrong")
	cmd.Flags().String("reason-file", "", "Read --reason from a file. Use - for stdin")
	cmd.MarkFlagsMutuallyExclusive("reason", "reason-file")
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_result", Run: runResultRetract, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Retract a recorded result, giving --reason. The recorder session, the session holding the recording issue's claim, or a caller with a person credential can retract. " +
			"They can retract any check's result, even on a closed issue. If Dispatch returns RESULT_RETRACTED, the result already stopped counting. " +
			"A retracted result stays readable and stops counting. Record a new result if the check still needs one. With --dry-run the command prints its input and sends nothing.",
		Arguments: []clikit.Argument{{Name: "ID", Binding: "retract", Required: true, Description: "ID of the result to retract"}},
		Input:     "--reason TEXT, or --reason-file PATH (- reads stdin).",
		Output:    "Who retracted the result, when and why, and the Recipients line.",
		Errors:    "Dispatch refused the retraction.",
		Authority: "Uses the caller's session credential; Dispatch checks that the caller may retract the result.",
		Flags:     map[string]clikit.FlagDetails{"reason": {FileForm: "reason-file"}},
		Examples: []clikit.Example{
			{Command: "dispatch result retract 01942af2-2000-7000-8000-000000000042 --reason 'The run checked the wrong commit'", Class: "fake"},
		},
	}})
}

type retractArgs struct {
	Retract string  `json:"retract"`
	Reason  *string `json:"reason,omitempty"`
}

func runResultRetract(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if len(args) != 1 {
		return clikit.Usage("Name one ID, the result to retract.")
	}
	a := retractArgs{Retract: args[0]}
	flags := x.Command().Flags()
	inline, file := flags.Lookup("reason"), flags.Lookup("reason-file")
	if inline.Changed || file.Changed {
		reason, err := x.ReadText("reason", inline.Value.String(), file.Value.String())
		if err != nil {
			return err
		}
		a.Reason = &reason
	}
	if a.Reason == nil || strings.TrimSpace(*a.Reason) == "" {
		return clikit.Usage("retract needs reason, the words that say why the result is wrong.")
	}
	if x.DryRun() {
		return printParsed(x, a)
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var state results.StateAnswer
	answer, err := x.Step(ctx, "set-result-state", dispatchcli.StepInput{
		Path: map[string]string{"id": a.Retract},
		Body: &results.StateInput{Actor: actor, Reason: *a.Reason, State: "retracted"},
	}, &state)
	if err != nil {
		return err
	}
	retracted := state.Retracted
	text := fmt.Sprintf("Retracted result %s. %s retracted it at %s. The reason: %s\n\nThe result stays readable, and it proves nothing from now on. Record a new result where the check still needs one.",
		printable(state.ID), actorText(retracted.Actor), printable(retracted.CreatedAt), printable(retracted.Reason))
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body)+"\n")
}
