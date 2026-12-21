package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// CIOKCheck is the name of the check run that reports the whole of a head's CI
// (.github/workflows/ci.yaml), which main's ruleset requires today; the bot requires it at a head
// while the ruleset does, and reads it as the verdict of its own push runs.
const CIOKCheck = "ci-ok"

const PrivateNamesCheck = "private-names"

// CheckProducer is the check identity the merge bot publishes.
func CheckProducer() mergewindow.AdmissionProducer {
	return mergewindow.AdmissionProducer{App: MergeBotApp, Check: mergewindow.BotCheckRunName}
}

// IssueResults is what the caller read of one pull request's Dispatch issue: its acceptance
// and the Verification document's before_merge checks (api.GateReader.ResultsAt).
// Read means the reads succeeded, including a Git-history proof where needed. A check whose
// answer at this head is a read that failed (read_failed) leaves Read false, and Failing names it
// as well: whether the bot would take the pull request is not known. AcceptanceRequired means
// the pull request has a Dispatch issue. AcceptancePassed means the right actor accepted this
// pull request and, on a Legion pull request, each planned owner acceptance step passed too.
// Each accepted commit must be at this head or carry across only merges of the base.
// Failing names each before_merge check whose pass does not stand at this head, by its block id.
// NoBranchNoResult names those of Failing that name no branch and whose answer at this head is no
// result, with no CI side, or, for a check CI proves, a ci-ok run that proves no check (the ci case
// absent), while no check of the issue names branches: the owner's interim keeps no pull request
// out for them (Ready). The gate's answer still fails them, as the results route does.
// A pull request with no Dispatch issue has Read true, AcceptanceRequired false and no failing
// check. After-merge checks are not read. A group exposes fixed reasons, not these issue-owned ids.
// CIHeads is the number of heads the read selected for the issue's checks CI proves, 0 where it
// has none: a read that listed GitHub's check runs listed each of them once, and the gate's read
// at a head lists none, so the bot's log line counts the listing the snapshot spared. A read that
// fails after its read at the head answers them alone with its error. No readiness rule reads it.
// DesignGateNotOpen means a required design gate did not read open. A failed read returns an
// error instead (Bot.readIssue).
// StaleHead and UnreadableCIRepo say why the gate fails a check no result could pass, so the bot's
// log names what an operator fixes (Bot.readIssue); no readiness rule reads them, and the interim
// waives none of the checks they fail. StaleHead is set where the bot asked at a head that is not
// the pull request's stored open head and a check applies there: every applicable check fails.
// UnreadableCIRepo names each applicable check whose `ci_repo` Dispatch cannot read as
// owner/repo, with the value it holds: such a check fails at every pull request.
type IssueResults struct {
	Read               bool
	AcceptanceRequired bool
	AcceptancePassed   bool
	Failing            []string
	NoBranchNoResult   []string
	CIHeads            int
	DesignGateNotOpen  bool
	StaleHead          *StaleHead
	UnreadableCIRepo   []UnreadableCIRepo
}

// StaleHead is the pull request's head Dispatch stores (Stored) beside the head the bot asked at
// (Asked), where they differ or the stored pull request is no longer open.
type StaleHead struct {
	Stored, Asked string
}

// UnreadableCIRepo is a check, by its block id, and the `ci_repo` value Dispatch cannot read.
type UnreadableCIRepo struct {
	Check, Value string
}

// Readiness is Ready's answer: whether the bot takes the pull request into a group, and, where it
// does not, the code of the one fact that keeps it out, with the check that code names (Check,
// for LeftOutCheckNotPassed) or the fact not read (Fact, one of the LeftOutFact names, for
// LeftOutFactNotRead), as the group's record gives them (LeftOut). Ready answers
// LeftOutWaitsForLayer for the window's own wait for a lower layer, and Build names that layer
// (LeftOut.Behind) from the window's verdict.
type Readiness struct {
	Ready  bool
	Reason LeftOutReason
	Check  string
	Fact   string
}

// Ready combines the window's admission, GitHub's observed inputs, and Dispatch's direct
// issue results. Base is the current head of the pull request's immediate base branch.
func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, defaultBranch, base string) Readiness {
	if r := readyBeforeIssue(pr, admission, defaultBranch, base); !r.Ready {
		return r
	}
	return readyWithIssue(pr.Rank.HasIssue, results)
}

// readyBeforeIssue checks the admission and GitHub inputs before an issue read.
// A successful preflight is not acceptance or permission to stage or merge.
func readyBeforeIssue(pr mergewindow.PullRequest, admission mergewindow.Admission, defaultBranch, base string) Readiness {
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
	}
	if pr.Draft {
		return Readiness{Reason: LeftOutDraft}
	}
	if pr.ClaimIssueMissing {
		return Readiness{Reason: LeftOutDispatchClaimUnknownIssue}
	}
	switch admission.Kind {
	case mergewindow.Free:
	case mergewindow.Held:
		return Readiness{Reason: LeftOutHeld}
	case mergewindow.WaitsForCap:
		return Readiness{Reason: LeftOutWaitsForCap}
	case mergewindow.WaitsForLayer:
		return Readiness{Reason: LeftOutWaitsForLayer}
	default:
		return Readiness{Reason: LeftOutNotJudged}
	}
	switch {
	case !pr.Rank.Known:
		return notRead(LeftOutFactRank)
	case mergewindow.QueuePlaceUnread(pr):
		return notRead(LeftOutFactQueue)
	}
	if r := mergewindow.GitHubAdmission(pr, base, CheckProducer(), mergewindow.RequireHeadCIOK); !r.Ready {
		switch {
		case r.Fact != "":
			return notRead(r.Fact)
		case r.Failed != "":
			return notPassed(r.Failed)
		case pr.GitHubReadiness != nil && pr.GitHubReadiness.Conflict == mergewindow.MergeableConflicting:
			return Readiness{Reason: LeftOutNotMergeable}
		default:
			return Readiness{Reason: LeftOutNotApproved}
		}
	}
	return Readiness{Ready: true}
}

func readyWithIssue(claimed bool, results IssueResults) Readiness {
	if results.DesignGateNotOpen {
		return Readiness{Reason: LeftOutDesignGateNotOpen}
	}
	if !results.Read {
		return notRead(LeftOutFactIssueResults)
	}
	if claimed && (!results.AcceptanceRequired || !results.AcceptancePassed) {
		return Readiness{Reason: LeftOutIssueAcceptanceNotPassed}
	}
	if slices.ContainsFunc(results.Failing, func(check string) bool { return !slices.Contains(results.NoBranchNoResult, check) }) {
		return Readiness{Reason: LeftOutIssueResultsNotPassed}
	}
	return Readiness{Ready: true}
}

func notPassed(name string) Readiness {
	if name == CIOKCheck {
		return Readiness{Reason: LeftOutCIOKNotPassed}
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: name}
}

func notRead(fact string) Readiness {
	return Readiness{Reason: LeftOutFactNotRead, Fact: fact}
}
