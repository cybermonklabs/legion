package issuecmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
)

const legionOwnsStatusLine = "Legion's daemon moves this issue's status on an issue it runs, so leave it alone: the daemon undoes a status anyone else writes."

type claimDryRun struct {
	Issue   string `json:"issue"`
	Release bool   `json:"release,omitempty"`
}

func runIssueClaim(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return claimOrRelease(ctx, x, args, false)
}

func runIssueRelease(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return claimOrRelease(ctx, x, args, true)
}

func claimOrRelease(ctx context.Context, x dispatchcli.Exec, args []string, release bool) error {
	command, step := "issue claim", "set-claim"
	if release {
		command, step = "issue release", "delete-claim"
	}
	ref, err := issueOperand(command, args)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printDryRun(x, claimDryRun{Issue: ref, Release: release})
	}
	key, err := resolveIssue(ctx, x, ref)
	if err != nil {
		return err
	}
	var after issues.Claimed
	answer, err := x.Step(ctx, step, dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: issues.ClaimInput{Actor: actor}}, &after)
	if err != nil {
		return err
	}
	var text string
	if release {
		text = fmt.Sprintf("%s: claim released; nobody is working it now. Its status is still %s", key, after.Status)
		if after.LegionManagedStatus {
			text += "; " + legionOwnsStatusLine
		} else {
			text += " — move it yourself if that is no longer where the work is."
		}
	} else {
		if after.Claim == nil {
			return clikit.Failure(clikit.Problem{Code: "CLAIM_MISSING", Detail: fmt.Sprintf("Dispatch claimed %s but answered with no claim", key), Applied: clikit.AppliedYes})
		}
		text = fmt.Sprintf("%s: claimed by you since %s. Its status is %s", key, after.Claim.At, after.Status)
		reaches := fmt.Sprintf("A person's answers, comments and messages on %s now reach you directly.", key)
		if after.LegionManagedStatus {
			text += "; " + legionOwnsStatusLine + " Release the claim when you stop. " + reaches
		} else {
			text += fmt.Sprintf("; a claim moves nothing, so move it to in_progress with dispatch issue update %s --status in_progress when you start, and release the claim when you stop. %s", key, reaches)
		}
	}
	text += subscribe.NotSubscribed(ctx, x, subscribe.IssueTopic(key))
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body))
}
