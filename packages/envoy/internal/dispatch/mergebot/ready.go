package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	CIOKCheck = contracts.CIOKJob
	CICheck   = contracts.CIJob
)

// VerdictJobName chooses between the split and one-job workflow layouts.
func VerdictJobName(hasCIOK, onlyCI bool) string {
	return contracts.CIVerdictJob(hasCIOK, onlyCI)
}

const PrivateNamesCheck = "private-names"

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
// NotCompleted names those of Failing whose answer at this head is no result for a CI run there
// that has not concluded, the gate's `ci` case not_completed (api's ciAnswerOf), while no failure
// stands for the check at the head: a before_merge result that waits for the CI of the head
// alone, which a running holder passes (spec R12, "Not ready"; RunningHolds). Ready still fails it.
// NotCompletedRuns names, each once in order, the GitHub check of this repository whose run at the
// head each of NotCompleted waits for (its ci_check, where its ci_repo names no other repository):
// GitHub shows that run to every reader of the repository, as the issue's block ids are not shown,
// so a held line names it and never the ids (mergewindow.BotTake.Checks).
type IssueResults struct {
	Read               bool
	AcceptanceRequired bool
	AcceptancePassed   bool
	Failing            []string
	NoBranchNoResult   []string
	NotCompleted       []string
	NotCompletedRuns   []string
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

// Ready decides whether the bot takes pr at its current head and admission pass.
// It requires the snapshot's ruleset checks (mergewindow.RequiredHeadChecks), at a stacked head as
// at any other, each that apps, the Apps the rules take each required check from alone
// (mergewindow.BranchRules.CheckApps), pins to an App from a run of that App alone.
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
//     it CONFLICTING (LeftOutNotMergeable), the base's pull_request rules turn on no parameter
//     the rule does not enforce (LeftOutFactNotRead, the parameter in Fact), the reviews were
//     read (LeftOutFactReviews), as many approvals as those rules require and one by an owner of
//     each file it changes at the head that has owners stand, each approving the head or an
//     earlier head of it (LeftOutNotApproved; LeftOutFactCodeOwners where its owners were not
//     read), or the trusted approval check passed at the head in check mode. An unread approval
//     check is LeftOutFactApprovalCheck. The checks were read (LeftOutFactChecks), and no
//     required check failed there (LeftOutCIOKNotPassed for ci-ok, LeftOutCheckNotPassed with its
//     name for any other). The queued basis of mergewindow.Ready is no part of it.
//   - GitHub answers that its merge adds no conflict (mergewindow.MergeableYes): an UNKNOWN
//     answer, and a head GitHub has not answered, are not that answer (LeftOutNotMergeable).
//   - Its checks were read at this head (LeftOutFactChecks), and a success stands there for each
//     check main's ruleset requires (mergewindow.RequiredHeadChecks): ci-ok first where the ruleset
//     requires it (LeftOutCIOKNotPassed), and any other (LeftOutCheckNotPassed, the check in Check),
//     excluding the window's check by either name (merge-window or Legion merge order) and
//     merge-bot. Counting any of them as a required check would make readiness circular. A check
//     still running, one the record holds no conclusion of, a skipped one and a cancelled one are
//     no success (the strict-success output of delivery.windowCheckResults). A check that apps
//     pins to an App succeeds only by a run of that App: a commit status of its name, and a run
//     of it by another App, are no success of it (spec, "Producers"). A status of its name fails
//     it no more. A newer run of its name by another App hides no run of that App: the CI record
//     keeps the newest run of each check name per App (cistore.State.ChecksByApp), and the
//     window's view of the head carries them (mergewindow.PullRequest.CheckRuns).
//   - Where the bot reads a Legion pull request's design gate, it must read open (LeftOutDesignGateNotOpen).
//   - Its issue's acceptance and before_merge results were read (LeftOutFactIssueResults).
//     Its own acceptance passed and, for a Legion pull request, each planned owner acceptance
//     step also passed (LeftOutIssueAcceptanceNotPassed otherwise). Each accepted commit is
//     the current head or carries across only merges of the base.
//     The before_merge checks that apply to the pull request pass at this head (LeftOutIssueResultsNotPassed), but for those
//     NoBranchNoResult names: while the repository's switch is off, which it is for every
//     repository until the bot reads the Dispatch check's verdict, a check that names no branch
//     and has no result at the head keeps no pull request out, until any check of its issue names
//     branches (the owner's interim, dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d).
func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, required []string, apps map[string][]int64, defaultBranch string, approval mergewindow.ApprovalCheck) Readiness {
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
	}
	approvalRules := required
	headChecks := mergewindow.RequiredHeadChecks(required)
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
	if r := mergewindow.ApprovalReadiness(pr, approvalRules, apps, approval); !r.Ready {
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
	if name, failed := mergewindow.FirstUnsuccessfulCheck(pr, headChecks, apps); failed {
		return notPassed(name)
	}
	return issueReadiness(results)
}

// issueReadiness is Ready's facts of results, the pull request's issue as the caller read it, which
// Ready judges after the head's checks: the design gate, whether the results were read, the
// acceptance, and the before_merge checks, but for those NoBranchNoResult names.
func issueReadiness(results IssueResults) Readiness {
	if results.DesignGateNotOpen {
		return Readiness{Reason: LeftOutDesignGateNotOpen}
	}
	if !results.Read {
		return notRead(LeftOutFactIssueResults)
	}
	if results.AcceptanceRequired && !results.AcceptancePassed {
		return Readiness{Reason: LeftOutIssueAcceptanceNotPassed}
	}
	if slices.ContainsFunc(results.Failing, func(check string) bool { return !slices.Contains(results.NoBranchNoResult, check) }) {
		return Readiness{Reason: LeftOutIssueResultsNotPassed}
	}
	return Readiness{Ready: true}
}

// RunningHolds is whether the bot would take pr once the facts that wait for the CI of its head
// pass (spec R12, "Running holders"), with the window's own verdict of pr taken as free, as WouldTake
// asks: the default branch was read, pr is no draft and names an issue that exists, its rank and its
// queue place were read, the window's facts of it make it a running holder
// (mergewindow.RunningHolder), and of results every fact Ready reads holds but the before_merge
// checks whose answer at the head waits for its CI alone (IssueResults.NotCompleted), which pass a
// running holder. Ready still refuses such a pull request: the bot takes it only once its checks
// pass.
func RunningHolds(pr mergewindow.PullRequest, results IssueResults, required []string, apps map[string][]int64, defaultBranch string, approval mergewindow.ApprovalCheck) bool {
	if defaultBranch == "" || pr.Draft || pr.ClaimIssueMissing || !pr.Rank.Known || mergewindow.QueuePlaceUnread(pr) {
		return false
	}
	if _, ok := mergewindow.RunningHolder(pr, required, mergewindow.RequiredHeadChecks(required), apps, approval); !ok {
		return false
	}
	results.Failing = slices.DeleteFunc(slices.Clone(results.Failing), func(check string) bool { return slices.Contains(results.NotCompleted, check) })
	return issueReadiness(results).Ready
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
