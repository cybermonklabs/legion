package mergewindow

import (
	"fmt"
	"slices"
)

// Ready applies the spec's rule of a ready pull request (R2) with required, the repository's
// required checks. A queued pull request is ready whatever else is known, since queued work
// lands. Otherwise a draft is not ready, and a state or reviews fact that was not read at the
// head answers Unread rather than a verdict. An approval counts at Head, or at a commit Head
// carries by forward merges alone. With one, a checks fact must have been read: a failed check
// at Head counts only when it is in required and is not CheckRunName, and a failure recorded at
// an older head, or a check still running, does not hold it.
func Ready(pr PullRequest, required []string) Readiness {
	if pr.Queued {
		return Readiness{Ready: true, Basis: "queued"}
	}
	if pr.Draft {
		return Readiness{}
	}
	short := pr.Head[:min(7, len(pr.Head))]
	if pr.FactsHead != pr.Head || slices.Contains(pr.Unread, "state") {
		return Readiness{Unread: fmt.Sprintf("the state of #%d at %s", pr.Number, short)}
	}
	if slices.Contains(pr.Unread, "reviews") {
		return Readiness{Unread: fmt.Sprintf("the reviews of #%d", pr.Number)}
	}
	var approved string
	for _, a := range pr.Approvals {
		if a.Commit == pr.Head || pr.CarriedFrom[a.Commit] {
			approved = a.Commit
			break
		}
	}
	if approved == "" {
		return Readiness{}
	}
	if pr.ChecksHead == "" || slices.Contains(pr.Unread, "checks") {
		return Readiness{Unread: fmt.Sprintf("the checks of #%d at %s", pr.Number, short)}
	}
	if pr.ChecksHead == pr.Head {
		for _, name := range pr.FailedChecks {
			if name != CheckRunName && slices.Contains(required, name) {
				return Readiness{}
			}
		}
	}
	return Readiness{Ready: true, Basis: "approved at " + approved[:min(7, len(approved))]}
}
