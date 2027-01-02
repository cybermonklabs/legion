package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	CIOKCheck = contracts.CIOKJob
	CICheck   = contracts.CIJob
)

func VerdictJobName(hasCIOK, onlyCI bool) string {
	return contracts.CIVerdictJob(hasCIOK, onlyCI)
}

// CheckProducer is the check identity the merge bot publishes.
func CheckProducer() mergewindow.AdmissionProducer {
	return mergewindow.AdmissionProducer{App: mergewindow.MergeBotApp, Check: checknames.MergeBotCheck}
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
	GroupTargets       []GroupTargetCheck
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

	NamesKnown bool
}

// Ready decides whether the bot takes pr at its current head and admission pass, at base, the
// head of its target branch. The first fact that does not hold is the answer's code: the default
// branch was read (LeftOutFactDefaultBranch); the head branch is not in a fork (LeftOutFromFork);
// it is not a draft (LeftOutDraft; a draft flag whose state is not read now, because the last read
// failed or a read it owes is past GitHubReadBound (mergewindow.StateUnread), is that fact not
// read, LeftOutFactState); its Dispatch claim names a known issue; the window frees it at
// this pass (LeftOutHeld, LeftOutWaitsForCap, LeftOutWaitsForLayer, LeftOutNotJudged otherwise);
// its rank and queue place were read; GitHub's review decision, conflict result and effective
// required checks, except the bot's own check and `merge-window` from dispatchApp, hold at the head
// and base, with a required `Dispatch verification` only from dispatchApp, Dispatch's own App (the
// window snapshot's Producer.DispatchApp) (mergewindow.GitHubAdmission; LeftOutNotApproved,
// LeftOutNotMergeable, LeftOutCIOKNotPassed, LeftOutCheckNotPassed, or the fact not read); its own
// ci holds (R16); a Legion pull request's issue is design-ready: work started with any required
// first approval for an issue whose work runs as tasks, an open design gate for any other issue
// (LeftOutDesignGateNotOpen); and its issue's acceptance and before_merge results pass at the head.
func Ready(pr mergewindow.PullRequest, admission mergewindow.Admission, results IssueResults, defaultBranch, base string, dispatchApp int64) Readiness {
	if r := readyBeforeIssue(pr, &admission, defaultBranch, base, dispatchApp); !r.Ready {
		return r
	}
	return readyWithIssue(pr, results)
}

func readyBeforeIssue(pr mergewindow.PullRequest, admission *mergewindow.Admission, defaultBranch, base string, dispatchApp int64) Readiness {
	if defaultBranch == "" {
		return notRead(LeftOutFactDefaultBranch)
	}
	refusal := mergewindow.BotRefuses(pr)
	if refusal == mergewindow.BotRefusesFork {
		return Readiness{Reason: LeftOutReason(refusal), NamesKnown: true}
	}
	if pr.Draft {
		if mergewindow.StateUnread(pr) {
			return notRead(LeftOutFactState)
		}
		return Readiness{Reason: LeftOutDraft, NamesKnown: true}
	}
	if refusal != "" {
		return Readiness{Reason: LeftOutReason(refusal), NamesKnown: true}
	}
	if admission != nil {
		switch admission.Kind {
		case mergewindow.Free:
		case mergewindow.Held:
			return Readiness{Reason: LeftOutHeld, NamesKnown: true}
		case mergewindow.WaitsForCap:
			return Readiness{Reason: LeftOutWaitsForCap, NamesKnown: true}
		case mergewindow.WaitsForLayer:
			return Readiness{Reason: LeftOutWaitsForLayer, NamesKnown: true}
		default:
			return Readiness{Reason: LeftOutNotJudged, NamesKnown: true}
		}
	}
	switch {
	case !pr.Rank.Known:
		return notRead(LeftOutFactRank)
	case mergewindow.QueuePlaceUnread(pr):
		return notRead(LeftOutFactQueue)
	}
	producer := CheckProducer()
	producer.DispatchApp = dispatchApp
	if r := mergewindow.GitHubAdmission(pr, base, producer, mergewindow.RequireHeadCIOK); !r.Ready {
		switch {
		case r.Fact != "":
			return notRead(r.Fact)
		case r.Failed != "":
			return notPassed(r.Failed)
		case pr.GitHubReadiness != nil && pr.GitHubReadiness.Conflict == mergewindow.MergeableConflicting:
			return Readiness{Reason: LeftOutNotMergeable, NamesKnown: true}
		default:
			return Readiness{Reason: LeftOutNotApproved, NamesKnown: true}
		}
	}
	return Readiness{Ready: true, NamesKnown: true}
}

func readyWithIssue(pr mergewindow.PullRequest, results IssueResults) Readiness {
	if r, refused := ownCIReadiness(results.CI, ciRequired(pr)); refused {
		return r
	}
	return issueReadiness(pr.Rank.HasIssue, results)
}

func issueReadiness(claimed bool, results IssueResults) Readiness {
	return issueReadinessWithWait(claimed, results, false)
}

func issueReadinessWithWait(claimed bool, results IssueResults, allowWaiting bool) Readiness {
	if results.DesignGateNotOpen {
		return Readiness{Reason: LeftOutDesignGateNotOpen, NamesKnown: true}
	}
	if !results.Read {
		return notRead(LeftOutFactIssueResults)
	}
	if claimed && (!results.AcceptanceRequired || !results.AcceptancePassed) {
		return Readiness{Reason: LeftOutIssueAcceptanceNotPassed, NamesKnown: true}
	}
	if failing := slices.DeleteFunc(slices.Clone(results.Failing), func(check string) bool {
		return slices.Contains(results.NoBranchNoResult, check) || allowWaiting && slices.Contains(results.NotCompleted, check)
	}); len(failing) > 0 {
		if !slices.ContainsFunc(failing, func(check string) bool { return !slices.Contains(results.RecordUndecided, check) }) {
			return notRead(LeftOutFactChecks)
		}
		return Readiness{Reason: LeftOutIssueResultsNotPassed, NamesKnown: true}
	}
	return Readiness{Ready: true, NamesKnown: true}
}

func requiredChecksWhileRunning(pr mergewindow.PullRequest, s mergewindow.Snapshot, base string) ([]mergewindow.RunningCheck, bool) {
	if s.DefaultBranch == "" || mergewindow.BotRefuses(pr) != "" || !pr.Rank.Known {
		return nil, false
	}
	producer := CheckProducer()
	producer.DispatchApp = s.Producer.DispatchApp
	return mergewindow.RunningHolder(pr, base, producer, mergewindow.RequireHeadCIOK)
}

func gitHubRequired(pr mergewindow.PullRequest) []string {
	if o := pr.GitHubReadiness; o != nil && o.Rules != nil {
		return o.Rules.Required
	}
	return nil
}

func notPassed(name string) Readiness {
	if name == CIOKCheck {
		return Readiness{Reason: LeftOutCIOKNotPassed}
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: name}
}

func notRead(fact string) Readiness {
	return Readiness{Reason: LeftOutFactNotRead, Fact: fact, NamesKnown: true}
}

func refusedOnMissingCIRecord(r Readiness) Readiness {
	if r.Reason == LeftOutFactNotRead && r.Fact == LeftOutFactChecks {
		return Readiness{Reason: LeftOutIssueResultsNotPassed, NamesKnown: true}
	}
	return r
}

func ciRequired(pr mergewindow.PullRequest) bool {
	o := pr.GitHubReadiness
	return o != nil && o.Rules != nil && slices.Contains(o.Rules.Required, CICheck)
}
