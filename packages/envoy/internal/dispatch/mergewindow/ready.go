package mergewindow

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// QueuePlaceUnread is whether pr's queue place was not read at Head: it may be in the merge queue
// though no read says so. The loader marks UnreadQueue while a queued row's queue_head differs
// from Head; a QueueHead that is not "" and differs from Head is unread on its own too, so a
// snapshot that carries it without that mark is still unread.
func QueuePlaceUnread(pr PullRequest) bool {
	return slices.Contains(pr.Unread, UnreadQueue) || pr.QueueHead != "" && pr.QueueHead != pr.Head
}

func queuedAndRead(pr PullRequest) bool {
	return pr.Queued && !QueuePlaceUnread(pr)
}

// Ready applies the spec's rule of a ready pull request with required, the repository's required
// checks, and approval, the deployment's approval check, which with required decides the
// repository's mode (ApprovalCheck.CheckMode). A queued pull request is ready on the "queued"
// basis whatever else is known, its checks and its approval included, in both modes, since queued
// work lands, but only while its queue place was read: a queue place that was not read is never
// that basis. Otherwise a draft is not ready, and a state fact that was not read at the head
// answers Unread rather than a verdict. A pull request GitHub answered CONFLICTING at its head and
// base (MergeableConflicting) is then not ready, whatever its approval, so it holds nothing.
//
// In review mode a reviews fact that was not read then answers Unread. An approval counts only
// with a ready Approval.Proof: the evaluator proves that every commit since it merges the base,
// including merges that resolved conflicts. The pull request is ready since the earliest of
// those standing approvals that a record dates (Approval.At).
//
// In check mode approval is only the approval check's run by its App at Head, concluded success
// (PullRequest.ApprovalCheck), and the pull request is ready since that run completed. Reviews
// and their proofs supply nothing, and an unread reviews fact holds nothing, while an unread
// approval check answers Unread. No approval carries across a merge of the base: the
// check's writer posts the check at the resulting head.
//
// With an approval, in either mode, a checks fact must have been read at Head, since a view of an
// older head says nothing of it, and every name of required but CheckRunName, BotCheckRunName and,
// in check mode, the approval check must have passed there (requiredChecksRefusal). A pull request
// not ready by its approval, a draft and a conflicting one included, answers Unread while its
// queue place was not read, since it may be queued.
func Ready(pr PullRequest, required []string, approval ApprovalCheck) Readiness {
	return ReadyWithChecks(pr, required, required, approval)
}

// ReadyWithChecks uses the ruleset to select the approval source and checks for head readiness.
func ReadyWithChecks(pr PullRequest, rules, checks []string, approval ApprovalCheck) Readiness {
	if queuedAndRead(pr) {
		return Readiness{Ready: true, Basis: "queued"}
	}
	var readiness Readiness
	if !pr.Draft {
		readiness = ApprovalReadinessWithChecks(pr, rules, checks, approval)
	}
	if !readiness.Ready && readiness.Unread == "" && QueuePlaceUnread(pr) {
		return pr.unreadAs(UnreadQueue, fmt.Sprintf("the queue of #%d", pr.Number))
	}
	return readiness
}

func (pr PullRequest) unreadAs(fact, text string) Readiness {
	return Readiness{Unread: text, Fact: fact, Cause: pr.UnreadCauses[fact]}
}

// ApprovalReadiness is Ready's rule without its queued basis, which the merge bot also uses:
// the head's state and GitHub's conflict answer, the approval of the repository's mode, then
// the checks at Head. Fact identifies an unread fact and Failed a required check that did not pass.
func ApprovalReadiness(pr PullRequest, required []string, approval ApprovalCheck) Readiness {
	return ApprovalReadinessWithChecks(pr, required, required, approval)
}

// ApprovalReadinessWithChecks keeps approval-source selection tied to the ruleset.
func ApprovalReadinessWithChecks(pr PullRequest, rules, checks []string, approval ApprovalCheck) Readiness {
	short := pr.Head[:min(7, len(pr.Head))]
	if pr.FactsHead != pr.Head || slices.Contains(pr.Unread, UnreadState) {
		return pr.unreadAs(UnreadState, fmt.Sprintf("the state of #%d at %s", pr.Number, short))
	}
	if pr.Mergeable == MergeableConflicting {
		return Readiness{Reason: fmt.Sprintf("GitHub answers that #%d at %s conflicts with %s", pr.Number, short, pr.BaseRef)}
	}
	var approved Readiness
	approvalCheck := "" // the approval check's name in check mode, which requiredChecksRefusal skips
	if approval.CheckMode(rules) {
		approved, approvalCheck = checkApproval(pr, approval, short), approval.Name
	} else {
		approved = reviewApproval(pr)
	}
	if !approved.Ready {
		return approved
	}
	if pr.ChecksHead == "" || pr.ChecksHead != pr.Head || slices.Contains(pr.Unread, UnreadChecks) {
		return pr.unreadAs(UnreadChecks, fmt.Sprintf("the checks of #%d at %s", pr.Number, short))
	}
	if name, refusal := requiredChecksRefusal(pr, checks, approvalCheck); refusal != "" {
		return Readiness{Reason: refusal + " at " + short, Failed: name}
	}
	return approved
}

// reviewApproval is review mode's approval of pr, ready with its basis and since: the basis names
// Head where an approval at Head stands, else the commit of the first standing approval and that
// it carries across merges of the base (BaseRef, "the base" where it is not known), so a line says
// why an approval of an earlier head counts.
func reviewApproval(pr PullRequest) Readiness {
	if slices.Contains(pr.Unread, UnreadReviews) {
		return pr.unreadAs(UnreadReviews, fmt.Sprintf("the reviews of #%d", pr.Number))
	}
	var approved, reason, unread string
	var since time.Time
	for _, a := range pr.Approvals {
		if !a.Proof.Ready {
			if a.Proof.Unread != "" {
				unread = a.Proof.Unread
			}
			if reason == "" {
				reason = a.Proof.Reason
			}
			continue
		}
		if approved == "" || a.Commit == pr.Head {
			approved = a.Commit
		}
		if !a.At.IsZero() && (since.IsZero() || a.At.Before(since)) {
			since = a.At
		}
	}
	if approved == "" {
		if unread != "" {
			return Readiness{Unread: unread, Fact: UnreadCarry}
		}
		return Readiness{Reason: reason}
	}
	basis := "approved at " + approved[:min(7, len(approved))]
	if approved != pr.Head {
		basis += ", carried across merges of " + cmp.Or(pr.BaseRef, "the base")
	}
	return Readiness{Ready: true, Basis: basis, Since: since}
}

// checkApproval is check mode's approval of pr, ready since its run completed: the run of approval
// by its App at Head (PullRequest.ApprovalCheck), whose conclusion's class is a pass
// (cievidence.Conclusion.Class), as success alone is. A run of another App, a run at an older head
// and a run that has not passed supply none, and the refusal names the check, the App or the run's
// state, and Head (short): still running for a conclusion that has not completed, the conclusion
// for any other.
func checkApproval(pr PullRequest, approval ApprovalCheck, short string) Readiness {
	if slices.Contains(pr.Unread, UnreadApprovalCheck) {
		return pr.unreadAs(UnreadApprovalCheck, fmt.Sprintf("the approval check of #%d at %s", pr.Number, short))
	}
	run := pr.ApprovalCheck
	if run == nil || run.Head != pr.Head || run.AppID != approval.AppID {
		return Readiness{Reason: fmt.Sprintf("no run of the approval check %s by App %d at %s", approval.Name, approval.AppID, short)}
	}
	switch cievidence.Conclusion(run.Conclusion).Class() {
	case cievidence.ClassPass:
		return Readiness{Ready: true, Basis: fmt.Sprintf("approval check %s passed at %s", approval.Name, short), Since: run.CompletedAt}
	case cievidence.ClassNotCompleted:
		return Readiness{Reason: fmt.Sprintf("the approval check %s is still running at %s", approval.Name, short)}
	default:
		return Readiness{Reason: fmt.Sprintf("the approval check %s concluded %s at %s", approval.Name, run.Conclusion, short)}
	}
}

// requiredChecksRefusal names the first name of required, in its order, that has not passed at
// pr's ChecksHead, and how it stands there: failed, still running, or with no passing run, which
// is a name with no run there at all or one whose run concluded without passing. Each required
// check's own result counts, not the end of all the head's checks: a check that is not required
// holds nothing, also while it runs. The window's and bot's own check runs never hold readiness.
// Neither does approvalCheck, the approval check's name in check mode ("" in review mode):
// checkApproval reads that check by its App, while the CI record keys runs by name alone.
// It answers two empty strings when each required check passed.
func requiredChecksRefusal(pr PullRequest, required []string, approvalCheck string) (string, string) {
	for _, name := range required {
		var stands string
		switch {
		case name == CheckRunName, name == BotCheckRunName, approvalCheck != "" && name == approvalCheck:
			continue
		case slices.Contains(pr.FailedChecks, name):
			stands = "failed"
		case slices.Contains(pr.PassedChecks, name):
			continue
		case slices.Contains(pr.RunningChecks, name):
			stands = "is still running"
		default:
			stands = "has no passing run"
		}
		return name, "the required check " + name + " " + stands
	}
	return "", ""
}
