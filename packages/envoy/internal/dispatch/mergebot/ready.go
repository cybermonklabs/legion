package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// CIOKCheck is the name of the check run that reports the whole of a head's CI
// (.github/workflows/ci.yaml). The cutover takes it out of the repository's required checks and
// keeps it a fact the bot reads: no pull request enters a group without a success for it at its
// current head (dispatch://INFRA-7964/spec, "Required checks and the one writer").
const CIOKCheck = "ci-ok"

// IssueResults is what the caller read of one pull request's Dispatch issue: the acceptance and
// before_merge results of the checks of its Verification document, which
// GET /api/v1/issues/{key}/results answers (api.listCheckResults, from api.loadCheckResults over
// the issue's Verification document). Read is whether the caller read them at all, and Failing
// names each acceptance or before_merge check of the issue whose result does not pass, by the
// block id its Verification document gives it. A pull request whose issue holds no such check,
// and one with no Dispatch issue, has Read true and no failing check: there is nothing to fail.
// The bot reads no result of an after_merge check, which cannot pass before the merge. The
// group's record names no failing check: a block id is the issue's own, and the record answers
// readers who may not see the issue.
type IssueResults struct {
	Read    bool
	Failing []string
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

// Ready is whether the bot takes pr into a group at its current head (R1,
// dispatch://INFRA-7964/spec#b-r-ready), at the pass whose admission of pr is admission, with
// results its issue's check results and required the repository's required checks
// (Snapshot.RequiredChecks). Every fact is read at the head the pull request has now; nothing a
// tree writes is a fact here, so a READY comment proves nothing
// (dispatch://INFRA-7964/ask/b6b5e741-c662-4a3c-8fab-fa5fe75df6fd). The facts are asked in this
// order, and the first that does not hold is the answer's code:
//
//   - Its tree has not turned it back into a draft (LeftOutDraft), and the window frees it at this
//     pass (admission.Kind is mergewindow.Free): those two are the explicit holds, and the bot
//     keeps no store of holds of its own (spec, "Holds"). A head the window holds is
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
//     (LeftOutFactReviews, LeftOutFactApprovalCarry), an approval stands at the head or at a
//     commit it carries by forward merges alone (LeftOutNotApproved), the checks were read
//     (LeftOutFactChecks), and no required check failed there (LeftOutCIOKNotPassed for ci-ok,
//     LeftOutCheckNotPassed with its name for any other). The queued basis of mergewindow.Ready
//     is no part of it.
//   - GitHub answers that its merge adds no conflict (mergewindow.MergeableYes): an UNKNOWN
//     answer, and a head GitHub has not answered, are not that answer (LeftOutNotMergeable).
//   - Its checks were read at this head (LeftOutFactChecks), and a success stands there for ci-ok
//     (LeftOutCIOKNotPassed) and for each required check (LeftOutCheckNotPassed, the check in
//     Check) but the two Dispatch posts of its own judgement: the window's check
//     (mergewindow.CheckRunName), and the bot's (mergewindow.BotCheckRunName), which passes on a
//     head only after that head's group passed, so no read before a group counts it (correction 1
//     of dispatch://INFRA-7964/artifact/plan-md). The window's own verdict of this pass, which the
//     admission carries, is the same judgement as its check run and is fresher than it. A check
//     still running, one the record holds no conclusion of, a skipped one and a cancelled one are
//     no success (delivery.windowPassedChecks).
//   - Its issue's acceptance and before_merge results pass, and the caller read them
//     (LeftOutIssueResultsNotPassed).
func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, required []string) Readiness {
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
	if r := mergewindow.ApprovalReadiness(pr, required); !r.Ready {
		switch {
		case r.Fact != "":
			return notRead(r.Fact)
		case r.Reason != "":
			// The window's one refusal in words: GitHub answers the head CONFLICTING.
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
	for _, name := range requiredSuccesses(required) {
		if !slices.Contains(pr.PassedChecks, name) {
			return notPassed(name)
		}
	}
	if !results.Read || len(results.Failing) > 0 {
		return Readiness{Reason: LeftOutIssueResultsNotPassed}
	}
	return Readiness{Ready: true}
}

// requiredSuccesses are the checks a success must stand for at the head: ci-ok, which the cutover
// keeps as a fact and not as a required check, and each of the repository's required checks but
// the window's own and the bot's own.
func requiredSuccesses(required []string) []string {
	names := []string{CIOKCheck}
	for _, name := range required {
		if name == mergewindow.CheckRunName || name == mergewindow.BotCheckRunName || name == CIOKCheck {
			continue
		}
		names = append(names, name)
	}
	return names
}

// notPassed is the answer for a head at which the check name has not passed.
func notPassed(name string) Readiness {
	if name == CIOKCheck {
		return Readiness{Reason: LeftOutCIOKNotPassed}
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: name}
}

// notRead is the answer for a pull request whose fact, one of the LeftOutFact names, was not
// read.
func notRead(fact string) Readiness {
	return Readiness{Reason: LeftOutFactNotRead, Fact: fact}
}
