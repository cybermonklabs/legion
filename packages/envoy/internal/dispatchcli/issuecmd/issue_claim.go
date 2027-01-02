package issuecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

var issueKeyArgument = clikit.Argument{Name: "KEY", Binding: "issue", Required: true, Description: "The issue's key, such as DSP-1, or the owner/repo#n of a GitHub issue it imports."}

func addIssueClaim(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "claim KEY", Short: "Claim an issue before you work on it", Args: cobra.ArbitraryArgs}
	r.Add(parent, cmd, dispatchcli.Command{Tool: "dispatch_claim", Run: runIssueClaim, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Claim an issue before you implement it, and release it with dispatch issue release KEY when you stop. " +
			"Dispatch records your session as the holder; a claim moves no status. On ISSUE_CLAIMED, contact the named session; " +
			"on CLAIM_CONTENDED nothing was applied, so read the issue before you try again.",
		Input:     "Give KEY.",
		Arguments: []clikit.Argument{issueKeyArgument},
		Output:    "The issue's status and the claim, and whether to move the status yourself or leave it to Legion.",
		Errors:    "The issue does not exist, another session holds the claim, or the holder changed while the claim was taken.",
		Authority: "Uses the caller's Dispatch credential and session; Dispatch records a takeover of a gone holder's claim.",
		Examples:  []clikit.Example{{Command: "dispatch issue claim DSP-1", Class: "fake"}},
		Marks:     clikit.Marks{Writes: true},
	}})
}

func addIssueRelease(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "release KEY", Short: "Release your claim on an issue", Args: cobra.ArbitraryArgs}
	r.Add(parent, cmd, dispatchcli.Command{Tool: "dispatch_claim", Run: runIssueRelease, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Release a claim on an issue when you stop working on it. Releasing moves no status.",
		Input:       "Give KEY.",
		Arguments:   []clikit.Argument{issueKeyArgument},
		Output:      "The issue's status after the release, and whether to move it yourself or leave it to Legion.",
		Errors:      "The issue does not exist, or another session holds the claim.",
		Authority:   "Uses the caller's Dispatch credential and session; the holder or a person can release a claim.",
		Examples:    []clikit.Example{{Command: "dispatch issue release DSP-1", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
