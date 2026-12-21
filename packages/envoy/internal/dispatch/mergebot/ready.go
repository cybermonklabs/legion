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

// LegionVerificationCheck is the former name of Dispatch's issue verification check.
// Its publication is not a replacement for a direct Dispatch issue read.
const LegionVerificationCheck = "Legion verification"

// IssueResults is what the caller read of one pull request's Dispatch issue: its planned owner
// acceptance and its Verification document's before_merge checks (api.GateReader.ResultsAt).
// Read means the reads succeeded, including a Git-history proof where needed. A check whose
// answer at this head is a read that failed (read_failed) leaves Read false, and Failing names it
// as well: whether the bot would take the pull request is not known. AcceptanceRequired
// means the newest plan has an acceptance:owner step; AcceptancePassed means every such step's
// newest run passed at this head or at an earlier head with a proved clean-base-merge-only suffix.
// A passed run without its full end commit proves no head. No plan or no such step requires none.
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
// DesignGateNotOpen is the stage- and land-mode design gate read before those results
// (Bot.readIssue): set, it leaves the results unread. A gate read that fails does not set it:
// readIssue answers the read's error instead.
type IssueResults struct {
	Read               bool
	AcceptanceRequired bool
	AcceptancePassed   bool
	Failing            []string
	NoBranchNoResult   []string
	CIHeads            int
	DesignGateNotOpen  bool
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
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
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
	if r := mergewindow.GitHubAdmission(pr, base, mergewindow.AdmissionProducer{App: MergeBotApp, Bot: true}); !r.Ready {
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

func notPassed(name string) Readiness {
	if name == CIOKCheck {
		return Readiness{Reason: LeftOutCIOKNotPassed}
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: name}
}

func notRead(fact string) Readiness {
	return Readiness{Reason: LeftOutFactNotRead, Fact: fact}
}
