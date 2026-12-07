package mergewindow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// queuePlaceUnread is whether pr's queue place was not read at Head. The loader marks UnreadQueue
// while a queued row's queue_head differs from Head; a QueueHead that is not "" and differs from
// Head is unread on its own too, so a snapshot that carries it without that mark is still unread.
func queuePlaceUnread(pr PullRequest) bool {
	return slices.Contains(pr.Unread, UnreadQueue) || pr.QueueHead != "" && pr.QueueHead != pr.Head
}

func queuedAndRead(pr PullRequest) bool {
	return pr.Queued && !queuePlaceUnread(pr)
}

// checkMode is whether a repository whose rules require required takes its approval from approval,
// the deployment's approval check: one is configured and the rules require it. Else it is in
// review mode, and approval is a standing approving review. Each caller reads the mode from its
// arguments, so a repository's cutover takes effect at the next evaluation.
func checkMode(required []string, approval ApprovalCheck) bool {
	return approval.Name != "" && slices.Contains(required, approval.Name)
}

// Ready applies the spec's rule of a ready pull request with required, the repository's required
// checks, and approval, the deployment's approval check, which with required decides the
// repository's mode (checkMode). A queued pull request is ready on the "queued" basis whatever
// else is known, its checks and its approval included, in both modes, since queued work lands,
// but only while its queue place was read: a queue place that was not read is never that basis.
// Otherwise a draft is not ready, and a state fact that was not read at the head answers Unread
// rather than a verdict. A pull request GitHub answered CONFLICTING at its head and base
// (Conflicting) is then not ready, whatever its approval, so it holds nothing.
//
// In review mode a reviews fact that was not read then answers Unread. An approval counts only
// with a ready Approval.Proof: the evaluator proves independent resolution reads and a clean
// suffix to Head. The pull request is ready since the earliest of those standing approvals that a
// record dates (Approval.At); a historical read alone (ApprovalReads) makes it neither ready nor
// ready since any time.
//
// In check mode approval is only the approval check's run by its App at Head, concluded success
// (PullRequest.ApprovalCheck), and the pull request is ready since that run completed. Reviews,
// their proofs and their history supply nothing, and an unread reviews fact holds nothing, while
// an unread approval check answers Unread. No approval carries across a merge of the base: the
// check's writer posts the check at the resulting head.
//
// With an approval, in either mode, a checks fact must have been read at Head, since a view of an
// older head says nothing of it, and every name of required but CheckRunName and, in check mode,
// the approval check must have passed there (requiredChecksRefusal). A pull request not ready by
// its approval, a draft and a conflicting one included, answers Unread while its queue place was
// not read, since it may be queued.
func Ready(pr PullRequest, required []string, approval ApprovalCheck) Readiness {
	if queuedAndRead(pr) {
		return Readiness{Ready: true, Basis: "queued"}
	}
	var readiness Readiness
	if !pr.Draft {
		readiness = approvalReadiness(pr, required, approval)
	}
	if !readiness.Ready && readiness.Unread == "" && queuePlaceUnread(pr) {
		return Readiness{Unread: fmt.Sprintf("the queue of #%d", pr.Number)}
	}
	return readiness
}

// approvalReadiness is Ready's rule for a pull request that is not ready by its queue place: the
// head's state and GitHub's conflict answer, then the approval of the repository's mode (review
// mode's reviewApproval, check mode's checkApproval), then the checks at Head.
func approvalReadiness(pr PullRequest, required []string, approval ApprovalCheck) Readiness {
	short := pr.Head[:min(7, len(pr.Head))]
	if pr.FactsHead != pr.Head || slices.Contains(pr.Unread, UnreadState) {
		return Readiness{Unread: fmt.Sprintf("the state of #%d at %s", pr.Number, short)}
	}
	if pr.Conflicting {
		return Readiness{Reason: fmt.Sprintf("GitHub answers that #%d at %s conflicts with %s", pr.Number, short, pr.BaseRef)}
	}
	var approved Readiness
	approvalCheck := "" // the approval check's name in check mode, which checkApproval reads
	if checkMode(required, approval) {
		approved, approvalCheck = checkApproval(pr, approval, short), approval.Name
	} else {
		approved = reviewApproval(pr)
	}
	if !approved.Ready {
		return approved
	}
	if pr.ChecksHead == "" || pr.ChecksHead != pr.Head || slices.Contains(pr.Unread, UnreadChecks) {
		return Readiness{Unread: fmt.Sprintf("the checks of #%d at %s", pr.Number, short)}
	}
	if refusal := requiredChecksRefusal(pr, required, approvalCheck); refusal != "" {
		return Readiness{Reason: refusal + " at " + short}
	}
	return approved
}

// reviewApproval is review mode's approval of pr, ready with its basis and since: the basis names
// Head where an approval at Head stands, else the commit of the first standing approval and that
// it carries across merges of the base (BaseRef, "the base" where it is not known), so a line says
// why an approval of an earlier head counts.
func reviewApproval(pr PullRequest) Readiness {
	if slices.Contains(pr.Unread, UnreadReviews) {
		return Readiness{Unread: fmt.Sprintf("the reviews of #%d", pr.Number)}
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
			return Readiness{Unread: unread}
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
// by its App at Head (PullRequest.ApprovalCheck), concluded success. A run of another App, a run at
// an older head and a run that has not passed supply none, and the refusal names the check, the
// App or the run's state, and Head (short).
func checkApproval(pr PullRequest, approval ApprovalCheck, short string) Readiness {
	if slices.Contains(pr.Unread, UnreadApprovalCheck) {
		return Readiness{Unread: fmt.Sprintf("the approval check of #%d at %s", pr.Number, short)}
	}
	run := pr.ApprovalCheck
	switch {
	case run == nil || run.Head != pr.Head || run.AppID != approval.AppID:
		return Readiness{Reason: fmt.Sprintf("no run of the approval check %s by App %d at %s", approval.Name, approval.AppID, short)}
	case run.Conclusion == "":
		return Readiness{Reason: fmt.Sprintf("the approval check %s is still running at %s", approval.Name, short)}
	case run.Conclusion != "success":
		return Readiness{Reason: fmt.Sprintf("the approval check %s concluded %s at %s", approval.Name, run.Conclusion, short)}
	}
	return Readiness{Ready: true, Basis: fmt.Sprintf("approval check %s passed at %s", approval.Name, short), Since: run.CompletedAt}
}

// requiredChecksRefusal names the first name of required, in its order, that has not passed at
// pr's ChecksHead, and how it stands there: failed, still running, or with no passing run, which
// is a name with no run there at all or one whose run concluded without passing. Each required
// check's own result counts, not the end of all the head's checks: a check that is not required
// holds nothing, also while it runs. CheckRunName, the window's own check run, is never one of
// them, and neither is approvalCheck, the approval check's name in check mode ("" in review
// mode): checkApproval reads that check by its App, while the CI record keys runs by name alone.
// It answers "" when each one passed.
func requiredChecksRefusal(pr PullRequest, required []string, approvalCheck string) string {
	for _, name := range required {
		var stands string
		switch {
		case name == CheckRunName, approvalCheck != "" && name == approvalCheck:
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
		return "the required check " + name + " " + stands
	}
	return ""
}

// normalizedLogin compares the account spellings GitHub gives reviews and commits.
// Reviews can name an App without the [bot] suffix that the same App's commit actor carries.
func normalizedLogin(login string) string {
	return strings.TrimSuffix(strings.ToLower(login), "[bot]")
}

// approvalRefusal names merge m where its actors do not permit this source approval.
// A missing account link is a settled refusal, not a failed read that a later pass can answer.
func approvalRefusal(m conflictMerge, approval Approval) string {
	short := m.Commit[:min(7, len(m.Commit))]
	if m.Author == "" || m.Committer == "" {
		return fmt.Sprintf("merge %s resolved a conflict, and GitHub links its author or committer to no account", short)
	}
	if reviewer := normalizedLogin(approval.Reviewer); reviewer == normalizedLogin(m.Author) || reviewer == normalizedLogin(m.Committer) {
		return fmt.Sprintf("approved at %s by %s, who made merge %s, which resolved a conflict", approval.Commit[:min(7, len(approval.Commit))], approval.Reviewer, short)
	}
	return ""
}
