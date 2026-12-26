package delivery

import "testing"

// The order a pull request's rows decide its reason in: a record that holds it first, then its
// state, then its review decision. Two readers of these rows must name the same reason, so the
// order is pinned here rather than left to each caller.
func TestHeldByDecidesOneReasonInOneOrder(t *testing.T) {
	reviewer := "ann"
	for _, c := range []struct {
		name      string
		draft     bool
		failed    []string
		changes   int
		approvals int
		dropped   int
		want      HeldReason
		detail    string
	}{
		{name: "a failing check holds it before anything else", failed: []string{"build"}, changes: 1,
			dropped: 1, draft: true, approvals: 1, want: HeldByFailingCheck, detail: "build"},
		{name: "a requested change holds it before the queue and the draft", changes: 1, dropped: 1,
			draft: true, approvals: 1, want: HeldByChangesRequested, detail: reviewer},
		{name: "a queue removal holds a draft", dropped: 1, draft: true, want: HeldOutOfQueue},
		{name: "a draft with nothing else is a draft", draft: true, approvals: 1, want: HeldAsDraft},
		{name: "an approval with nothing holding it waits to merge", approvals: 1, want: HeldApprovedNotMerged},
		{name: "no approval recorded and nothing holding it", want: HeldNoApproval},
	} {
		t.Run(c.name, func(t *testing.T) {
			held := heldBy(&c.draft, c.failed, c.changes, &reviewer, c.approvals, c.dropped)
			if held.Reason != c.want {
				t.Errorf("reason = %q, want %q", held.Reason, c.want)
			}
			if c.detail != "" && held.Detail != c.detail {
				t.Errorf("detail = %q, want %q", held.Detail, c.detail)
			}
		})
	}
}

// A failure read against an older head is no hold: the statement reads the checks row of the
// pull request's current head_sha, so an empty failed list is a pull request nothing fails on.
func TestNoFailedCheckOnTheCurrentHeadHoldsNothing(t *testing.T) {
	if held := heldBy(new(false), nil, 0, nil, 1, 0); held.Reason != HeldApprovedNotMerged {
		t.Errorf("reason = %q, want the approval: no check fails on this head", held.Reason)
	}
}

func TestAnUnreadDraftStateDoesNotBecomeReadyToMerge(t *testing.T) {
	if held := heldBy(nil, nil, 0, nil, 1, 0); held.Reason != HeldReasonUnknown || held.Detail == "" {
		t.Errorf("hold = %+v, want an unknown draft state with an explanation", held)
	}
}
