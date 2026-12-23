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

func VerdictJobName(hasCIOK, onlyCI bool) string {
	return contracts.CIVerdictJob(hasCIOK, onlyCI)
}

const PrivateNamesCheck = "private-names"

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
}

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
