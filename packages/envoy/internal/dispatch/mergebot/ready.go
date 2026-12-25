package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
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

// CheckProducer is the check identity the merge bot publishes.
func CheckProducer() mergewindow.AdmissionProducer {
	return mergewindow.AdmissionProducer{App: mergewindow.MergeBotApp, Check: checknames.MergeBotCheck}
}

type IssueResults struct {
	Read               bool
	AcceptanceRequired bool
	AcceptancePassed   bool
	Failing            []string
	NoBranchNoResult   []string
	NoCIRecord         []string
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

func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, defaultBranch, base string) Readiness {
	if r := readyBeforeIssue(pr, &admission, defaultBranch, base); !r.Ready {
		return r
	}
	return readyWithIssue(pr.Rank.HasIssue, results)
}

func readyBeforeIssue(pr mergewindow.PullRequest, admission *mergewindow.Admission, defaultBranch, base string) Readiness {
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
	}
	if pr.Draft {
		return Readiness{Reason: LeftOutDraft}
	}
	if pr.ClaimIssueMissing {
		return Readiness{Reason: LeftOutDispatchClaimUnknownIssue}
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
	if failing := slices.DeleteFunc(slices.Clone(results.Failing), func(check string) bool { return slices.Contains(results.NoBranchNoResult, check) }); len(failing) > 0 {
		if !slices.ContainsFunc(failing, func(check string) bool { return !slices.Contains(results.NoCIRecord, check) }) {
			return notRead(LeftOutFactChecks)
		}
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

func refusedOnMissingCIRecord(r Readiness) Readiness {
	if r.Reason == LeftOutFactNotRead && r.Fact == LeftOutFactChecks {
		return Readiness{Reason: LeftOutIssueResultsNotPassed}
	}
	return r
}
