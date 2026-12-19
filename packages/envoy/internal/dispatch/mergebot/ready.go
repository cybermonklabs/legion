package mergebot

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// CIOKCheck is the name of the check run that reports the whole of a head's CI
// (.github/workflows/ci.yaml). The cutover takes it out of the repository's required checks and
// keeps it a fact the bot reads: no pull request enters a group without a success for it at its
// current head.
const CIOKCheck = "ci-ok"

const PrivateNamesCheck = "private-names"

// RepositoryRequiredChecks matches REQUIRED_CHECKS in .github/scripts/workflow_paths.py for
// cybermonklabs/legion; TestRepositoryRequiredChecksAreWorkflowPathsRequiredChecks checks parity.
func RepositoryRequiredChecks(repo string) []string {
	if strings.EqualFold(repo, "cybermonklabs/legion") {
		return legionRequiredChecks[:]
	}
	return nil
}

var legionRequiredChecks = [...]string{CIOKCheck, "pr-title", PrivateNamesCheck}

// IssueResults is what the caller read of one pull request's Dispatch issue: its planned owner
// acceptance and its Verification document's before_merge checks (api.GateReader.ResultsAt).
// Read means the reads succeeded, including a Git-history proof where needed. AcceptanceRequired
// means the newest plan has an acceptance:owner step; AcceptancePassed means every such step's
// newest run passed at this head or at an earlier head with a proved clean-base-merge-only suffix.
// A passed run without its full end commit proves no head. No plan or no such step requires none.
// Failing names each before_merge check whose pass does not stand at this head, by its block id.
// A pull request with no Dispatch issue has Read true, AcceptanceRequired false and no failing
// check. After-merge checks are not read. A group exposes fixed reasons, not these issue-owned ids.
// CIHeads is the number of heads the read selected for the issue's checks CI proves, 0 where it
// has none: a read that listed GitHub's check runs listed each of them once, and the gate's read
// at a head lists none, so the bot's log line counts the listing the snapshot spared. A read that
// fails after its read at the head answers them alone with its error. No readiness rule reads it.
type IssueResults struct {
	Read               bool
	AcceptanceRequired bool
	AcceptancePassed   bool
	Failing            []string
	CIHeads            int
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

// Ready decides whether the bot takes pr at its current head and admission pass.
// It requires the repository's list from RepositoryRequiredChecks beside the snapshot's ruleset
// checks. A Legion stacked head needs no private-names check, including when the ruleset requires it.
// Every fact is read at the head the pull request has now; nothing a tree writes is a fact here.
// The first fact that does not hold is the answer's code:
//
//   - The repository's default branch was read (LeftOutFactDefaultBranch).
//   - Its tree has not turned it back into a draft (LeftOutDraft), and the window frees it at this
//     pass (admission.Kind is mergewindow.Free): those two are the explicit holds, and the bot
//     keeps no store of holds of its own. A head the window holds is
//     LeftOutHeld, one that waits for a place in the queue LeftOutWaitsForCap, one that waits for
//     a lower layer of its stack LeftOutWaitsForLayer, and one the window did not judge, or did
//     not answer in any other way, LeftOutNotJudged. A pull request in the merge queue is no part
//     of the window's admission list.
//   - Its delivery rank was read (LeftOutFactRank): a rank not read has no place in the order,
//     and names no issue whose results the bot could read.
//   - Its queue place was read (LeftOutFactQueue): a pull request whose place was not read may be
//     in the merge queue already (mergewindow.QueuePlaceUnread), and the window frees one such so
//     it keeps its verdict.
//   - The window's own approval rule holds at the head (mergewindow.ApprovalReadiness), in the
//     window's order: the state was read at the head (LeftOutFactState), GitHub does not answer
//     it CONFLICTING (LeftOutNotMergeable), the reviews and the approval carry were read
//     (LeftOutFactReviews, LeftOutFactApprovalCarry), or the trusted approval check passed at
//     the head in check mode. An unread approval check is LeftOutFactApprovalCheck. The checks were
//     read (LeftOutFactChecks), and no required check failed there (LeftOutCIOKNotPassed for ci-ok,
//     LeftOutCheckNotPassed with its name for any other). The queued basis of mergewindow.Ready
//     is no part of it.
//   - GitHub answers that its merge adds no conflict (mergewindow.MergeableYes): an UNKNOWN
//     answer, and a head GitHub has not answered, are not that answer (LeftOutNotMergeable).
//   - Its checks were read at this head (LeftOutFactChecks), and a success stands there for ci-ok
//     (LeftOutCIOKNotPassed) and for each required check (LeftOutCheckNotPassed, the check in
//     Check), excluding mergewindow.CheckRunName and mergewindow.BotCheckRunName.
//     Counting either as a required check would make readiness circular. A check
//     still running, one the record holds no conclusion of, a skipped one and a cancelled one are
//     no success (the strict-success output of delivery.windowCheckResults).
//   - Its issue's acceptance and before_merge results were read (LeftOutFactIssueResults). Every
//     applicable acceptance:owner step passed at this head or one whose suffix is proved to
//     contain only clean base merges (LeftOutIssueAcceptanceNotPassed otherwise).
//     No plan or no such step requires none.
//     The before_merge checks pass at this head (LeftOutIssueResultsNotPassed).
func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, required []string, defaultBranch, repo string, approval mergewindow.ApprovalCheck) Readiness {
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
	}
	repositoryChecks := RepositoryRequiredChecks(repo)
	skipPrivateNames := pr.BaseRef != defaultBranch && slices.Contains(repositoryChecks, PrivateNamesCheck)
	if skipPrivateNames && slices.Contains(required, PrivateNamesCheck) {
		filtered := make([]string, 0, len(required)-1)
		for _, name := range required {
			if name != PrivateNamesCheck {
				filtered = append(filtered, name)
			}
		}
		required = filtered
	}
	if pr.Draft {
		return Readiness{Reason: LeftOutDraft}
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
	if r := mergewindow.ApprovalReadiness(pr, required, approval); !r.Ready {
		switch {
		case r.Fact != "":
			return notRead(r.Fact)
		case pr.Mergeable == mergewindow.MergeableConflicting:
			return Readiness{Reason: LeftOutNotMergeable}
		case r.Failed != "":
			return notPassed(r.Failed)
		}
		return Readiness{Reason: LeftOutNotApproved}
	}
	switch {
	case pr.Mergeable != mergewindow.MergeableYes:
		return Readiness{Reason: LeftOutNotMergeable}
	case pr.ChecksHead != pr.Head:
		return notRead(LeftOutFactChecks)
	}
	if !slices.Contains(pr.SuccessfulChecks, CIOKCheck) {
		return notPassed(CIOKCheck)
	}
	for group, names := range [][]string{repositoryChecks, required} {
		for i, name := range names {
			if slices.Contains(names[:i], name) || (group == 1 && slices.Contains(repositoryChecks, name)) ||
				name == mergewindow.CheckRunName || name == mergewindow.BotCheckRunName || name == CIOKCheck ||
				(name == PrivateNamesCheck && skipPrivateNames) {
				continue
			}
			if !slices.Contains(pr.SuccessfulChecks, name) {
				return notPassed(name)
			}
		}
	}
	if !results.Read {
		return notRead(LeftOutFactIssueResults)
	}
	if results.AcceptanceRequired && !results.AcceptancePassed {
		return Readiness{Reason: LeftOutIssueAcceptanceNotPassed}
	}
	if len(results.Failing) > 0 {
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
