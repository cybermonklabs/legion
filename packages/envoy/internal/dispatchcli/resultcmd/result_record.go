package resultcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addResultRecord(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "record", Short: "Record a check result from a run, carry a pass, or submit a CI job's result"}
	f := cmd.Flags()
	f.String("issue", "", "Issue key or owner/repo#n reference to record the result against, even when the check belongs to a parent issue")
	f.String("project", "", "Project key for a CI job's result of a spec check, for example ACME")
	f.String("check", "", "The check block ID from the Verification document of --issue or an ancestor's, or dispatch://KEY/artifact/verification-md#b-<id> when the ID is ambiguous; with --project, the check ID from the spec files")
	f.String("role", "", "Omit this flag. The command does not send it and prints a warning")
	f.String("verdict", "", "pass or fail; a CI job with --project can use could_not_run if the check did not finish")
	f.String("commit", "", "The commit the result is recorded at: the full 40-character SHA")
	f.String("carried-from", "", "The earlier pull request head where the pass still stands; give --reason with it")
	f.String("surface", "", "Where a person reaches the change")
	f.String("run", "", "The command that proved it")
	f.String("observed", "", "What the command printed; NUL and invalid UTF-8 become U+FFFD")
	f.String("observed-file", "", "Read --observed from a file. Use - for stdin")
	f.String("negative-control", "", "Required with --issue for every pass from a run: the reading that would have caught a failure")
	f.String("negative-control-file", "", "Read --negative-control from a file. Use - for stdin")
	f.Int("failed", 0, "Number of failed cases. Defaults to zero")
	f.Int("skipped", 0, "Number of skipped cases. Defaults to zero")
	f.Int("excluded", 0, "Number of excluded cases. Defaults to zero")
	f.StringArray("screenshot", nil, "dispatch:// reference to an image document of this issue or of the check's issue. Repeat the flag for each item")
	f.Bool("clear-screenshots", false, "Clear the value by sending an empty list")
	f.String("request-id", "", "The request the attempt answered: step/<Legion step record id> or delivery/<delivery id>")
	f.Bool("ran", false, "Whether the check ran; --ran=false records an attempt that did not run, whose verdict is fail")
	f.String("reason", "", "With --carried-from, why the pass still holds: one nonblank line of at most 300 characters")
	f.String("reason-file", "", "Read --reason from a file. Use - for stdin")
	cmd.MarkFlagsMutuallyExclusive("observed", "observed-file")
	cmd.MarkFlagsMutuallyExclusive("negative-control", "negative-control-file")
	cmd.MarkFlagsMutuallyExclusive("reason", "reason-file")
	cmd.MarkFlagsMutuallyExclusive("screenshot", "clear-screenshots")
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_result", Run: runResultRecord, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Record a check result from a run, carry a pass to a later head, or submit a CI job's result. " +
			"To record an issue result from a run, give --issue, --check, --verdict and --commit. Dispatch uses your role on --issue. " +
			"A pass cannot report failed, skipped or excluded cases, and a pass from a run needs --negative-control. " +
			"For CHECK_CONTENDED, run the same command again: Dispatch recorded nothing. " +
			"To carry a pass, give --carried-from with --issue, --check, --commit and --reason, and none of --verdict, --run, --surface, --observed, --negative-control, --failed, --skipped, --excluded, --request-id and --ran. " +
			"For a CI job, give --project, --check, --verdict and --commit, and --observed if needed; the grant supplies DISPATCH_RESULTS_TOKEN, and the command reads no host, session or launcher. " +
			"Its standard output is the stored result as JSON; {\"landed_without_answer\": CODE} (exit 0) means Dispatch stored it but the answer was lost, and {\"write_outcome_unknown\": CODE} (exit 1) means it may be stored. " +
			"With --dry-run the command prints the checked input as JSON and sends nothing.",
		Input: "Free text of --observed, --negative-control and --reason, inline or from its -file form (- reads stdin). " +
			"The observed text is captured program output: each NUL and each invalid UTF-8 sequence becomes U+FFFD, and with --project the command keeps its start and its end within the limit Dispatch keeps.",
		Output:    "The recorded result, its Result line and the Recipients line; with --project, the stored result as JSON.",
		Errors:    "Dispatch refused the result, or its answer did not confirm a carry.",
		Authority: "An issue result uses the caller's session credential and the role the session holds on --issue; a project result uses the CI job's result grant.",
		Flags: map[string]clikit.FlagDetails{
			"verdict":          {Values: []string{"pass", "fail", "could_not_run"}},
			"observed":         {FileForm: "observed-file"},
			"negative-control": {FileForm: "negative-control-file"},
			"reason":           {FileForm: "reason-file"},
		},
		Examples: []clikit.Example{
			{Command: "dispatch result record --issue DSP-42 --check k1 --verdict fail --commit 1111111111111111111111111111111111111111 --observed 'The check failed'", Class: "fake"},
			{Command: "dispatch result record --project DSP --check ci/one --verdict pass --commit 1111111111111111111111111111111111111111", Class: "fake"},
		},
	}})
}

const carryReasonMax = contracts.ResultCarryReasonMax
