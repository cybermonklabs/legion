package mergebot

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const (
	CIOKCheck = contracts.CIOKJob
	CICheck   = contracts.CIJob
)

func VerdictJobName(hasCIOK, onlyCI bool) string {
	return contracts.CIVerdictJob(hasCIOK, onlyCI)
}

type IssueResults struct {
	Read               bool
	DependsOnCI        bool
	AcceptanceRequired bool
	AcceptancePassed   bool
	Failing            []string
	NoBranchNoResult   []string
	NotCompleted       []string
	NotCompletedRuns   []string
	DesignGateNotOpen  bool
	StaleHead          *StaleHead
	UnreadableCIRepo   []UnreadableCIRepo
	RecordUndecided    []string
	RecordKeys         []string
	CI                 *OwnCI
	// MissingEvidence is the task evidence that the merge of the pull request lacks (R24), as
	// workflowstore's MergeEvidence decided it at EvidenceHead. Each task word in Failing is
	// the FailingName of one item. Both are empty when no task-form decision was made.
	MissingEvidence []workflowstore.MissingEvidence
	EvidenceHead    string
}

type StaleHead struct {
	Stored, Asked string
}

type UnreadableCIRepo struct {
	Check, Value string
}

type Readiness struct {
	Ready  bool
	Reason LeftOutReason
	Check  string
	Fact   string

	Copied bool
}

// Ready decides whether the bot takes pr at its current head and admission pass.
// It requires the snapshot's ruleset checks (mergewindow.RequiredHeadChecks), at a stacked head as
// at any other, each that apps, the Apps the rules take each required check from alone
// (mergewindow.BranchRules.CheckApps), pins to an App from a run of that App alone.
// Every fact is read at the head the pull request has now; nothing a tree writes is a fact here.
// The first fact that does not hold is the answer's code:
//
//   - The repository's default branch was read (LeftOutFactDefaultBranch).
//   - Its head branch is in the repository, not in a fork (LeftOutFromFork): the bot stages a
//     fork's code under no tester. GitHub's isCrossRepository says so; a pull request whose fork
//     fact no read or event has given counts as in the repository, and it cannot be ready: an
//     approval counts only where a reconcile read returned it, and that read records the fact.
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
//     excluding the window's check by either name (merge-window or Legion merge order) and the
//     bot's own merge-bot, from mergewindow.MergeBotApp or from any App where the rules name none.
//     Counting any of them as a required check would make readiness circular. Merge-bot that the
//     rules take from another App is a check the bot does not post, and it counts. A check
//     still running, one the record holds no conclusion of, a skipped one and a cancelled one are
//     no success (the strict-success output of delivery.windowCheckResults). A check that apps
//     pins to an App succeeds only by a run of that App: a commit status of its name, and a run
//     of it by another App, are no success of it (spec, "Producers"). A status of its name fails
//     it no more. A newer run of its name by another App hides no run of that App: the CI record
//     keeps the newest run of each check name per App (cistore.State.ChecksByApp), and the
//     window's view of the head carries them (mergewindow.PullRequest.CheckRuns).
//   - The fact on its own ci, where one was read (IssueResults.CI, R16): its chosen run at the
//     head passed, or stopped at its limit while ci is optional under main's rules (LeftOutCheckNotPassed
//     with ci in Check otherwise; LeftOutFactOwnCI where the fact is unread). OwnCIReader's
//     GitHub implementation passes over completed draft runs with only skipped jobs.
//   - Where the bot reads a Legion pull request's design readiness, its issue must be ready: work
//     started with any required first approval for an issue whose work runs as tasks, an open
//     design gate for any other issue (LeftOutDesignGateNotOpen).
//   - Its issue's acceptance and before_merge results were read (LeftOutFactIssueResults).
//     Its own acceptance passed and, for a Legion pull request, each planned owner acceptance
//     step also passed (LeftOutIssueAcceptanceNotPassed otherwise). Each accepted commit is
//     the current head or carries across only merges of the base.
//     The before_merge checks that apply to the pull request pass at this head (LeftOutIssueResultsNotPassed), but for those
//     NoBranchNoResult names: while the repository's switch is off, which it is for every
//     repository until the bot reads the Dispatch check's verdict, a check that names no branch
//     and has no result at the head keeps no pull request out, until any check of its issue names
//     branches (the owner's interim, dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d).
//     A check is not among them where its newest standing result at the pull request's head or
//     at a head that a push replaced (pull_request_former_heads) is a failure: a merge of the
//     base can leave a manual check with no result at the new head, and that does not clear its
//     failure (INFRA-4843). A result at a commit that is none of those heads does not decide it.
//     With DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, no check that CI does not run is among them:
//     such a check needs a result or a carry at the head.
func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, required []string, apps map[string][]int64, defaultBranch string, approval mergewindow.ApprovalCheck) Readiness {
	return readiness(pr, &admission, results, required, apps, defaultBranch, approval)
}

func readyAtSnapshot(pr mergewindow.PullRequest, admission *mergewindow.Admission, results IssueResults, s mergewindow.Snapshot) Readiness {
	return readiness(pr, admission, results, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck)
}

func readiness(pr mergewindow.PullRequest, admission *mergewindow.Admission, results IssueResults, required []string, apps map[string][]int64, defaultBranch string, approval mergewindow.ApprovalCheck) Readiness {
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
	}
	approvalRules := required
	headChecks := mergewindow.RequiredHeadChecks(required)
	refusal := mergewindow.BotRefuses(pr)
	if refusal == mergewindow.BotRefusesFork {
		return Readiness{Reason: LeftOutReason(refusal)}
	}
	if pr.Draft {
		return Readiness{Reason: LeftOutDraft}
	}
	if refusal != "" {
		return Readiness{Reason: LeftOutReason(refusal)}
	}
	if admission != nil {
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
	if r, refused := ownCIReadiness(results.CI, slices.Contains(required, CICheck)); refused {
		return r
	}
	return issueReadiness(results)
}

func issueReadiness(results IssueResults) Readiness {
	return issueReadinessWithWait(results, false)
}

func issueReadinessWithWait(results IssueResults, allowWaiting bool) Readiness {
	if results.DesignGateNotOpen {
		return Readiness{Reason: LeftOutDesignGateNotOpen}
	}
	if !results.Read {
		return notRead(LeftOutFactIssueResults)
	}
	if results.AcceptanceRequired && !results.AcceptancePassed {
		return Readiness{Reason: LeftOutIssueAcceptanceNotPassed}
	}
	if slices.ContainsFunc(results.Failing, func(check string) bool {
		return !slices.Contains(results.NoBranchNoResult, check) && !(allowWaiting && slices.Contains(results.NotCompleted, check))
	}) {
		return Readiness{Reason: LeftOutIssueResultsNotPassed}
	}
	return Readiness{Ready: true}
}

func requiredChecksWhileRunning(pr mergewindow.PullRequest, s mergewindow.Snapshot) ([]mergewindow.RunningCheck, bool) {
	if s.DefaultBranch == "" || mergewindow.BotRefuses(pr) != "" || !pr.Rank.Known {
		return nil, false
	}
	return mergewindow.RunningHolder(pr, s.RequiredChecks, mergewindow.RequiredHeadChecks(s.RequiredChecks), s.Rules.CheckApps, s.ApprovalCheck)
}

func notPassed(name string) Readiness {
	if name == CIOKCheck {
		return Readiness{Reason: LeftOutCIOKNotPassed, Copied: true}
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: name, Copied: true}
}

func notRead(fact string) Readiness {
	return Readiness{Reason: LeftOutFactNotRead, Fact: fact}
}
