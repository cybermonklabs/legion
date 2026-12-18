package api

import (
	"slices"
)

// tourHolders is the set the tour publishes: two roles, in workflow order.
var tourHolders = []issueRoleHolder{
	{Role: "implementer", Session: "ses-tour-implementer"},
	{Role: "tester", Session: "ses-tour-tester"},
}

// tourSessionHolders is the by-session set the tour publishes to issue's session-set route. Two
// sessions hold the tester: ses-tour-tester-a works the step by its claim, so the fold names it
// over ses-tour-tester-z, which wins the session tie-break; the lock-held test asserts the fold
// names the works-step session.
func tourSessionHolders(issue tourIssue) []issueRoleHolderSetEntry {
	return []issueRoleHolderSetEntry{
		{Role: "implementer", Session: "ses-tour-implementer"},
		{Role: "tester", Session: "ses-tour-tester-a", Claim: claimTokenOf(issue.Key, "tester"), WorksStep: true},
		{Role: "tester", Session: "ses-tour-tester-z"},
	}
}

// reversedTour is holders in the opposite order, holders itself left as it was.
func reversedTour[T any](holders []T) []T {
	turned := slices.Clone(holders)
	slices.Reverse(turned)
	return turned
}

// roleHolderPublication is the publication of holders on issue as its project's Legion daemon sends
// it: the shared token, naming the daemon's session in actor. holders is a v1 set or a by-session
// set, whichever the route takes.
func roleHolderPublication[T any](issue tourIssue, holders []T) tourRequest {
	return tourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"holders": holders,
			"actor":   map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
		},
		As: tourBearer("agent-token"),
	}
}

// sameRoleHolderSetAnswer reports whether two by-session answers name one issue and one set, each
// pair recorded at one instant, with its claim and works_step (the members putChangesNothing, the
// no-op check, compares).
func sameRoleHolderSetAnswer(left, right issueRoleHolderSet) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b issueRoleHolderSetRecord) bool {
		return a.Role == b.Role && a.Session == b.Session && a.Claim == b.Claim && a.WorksStep == b.WorksStep && a.RecordedAt.Equal(b.RecordedAt)
	})
}

// sameRoleHolderAnswer reports whether two answers name one issue and one set, each pair recorded
// at one instant (sameRoleHolders, which a write compares by, reads the pairs alone).
func sameRoleHolderAnswer(left, right issueRoleHolders) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b issueRoleHolderRecord) bool {
		return a.Role == b.Role && a.Session == b.Session && a.RecordedAt.Equal(b.RecordedAt)
	})
}
