package mergebot_test

import (
	"fmt"
	"testing"
)

// A staging push whose answer was lost leaves its push row with no sent_at, and the next step sends
// that push again: to the ref the row names, which is the staging's and the push's own, and at the
// staging's commit, its last member's. The worker's empty lease makes a push sent again to that ref
// create it or find it at the commit, so it moves no ref; a push sent anywhere else would make a
// second ref and start a second CI run, and one that asks for another commit ends the staging as
// changed before its CI starts. Here the builder gives each member a commit of its own, takes the
// first push and answers an error, and the run listing shows no run, so the run the first push
// started moves the staging no further than its push. Negative controls: a push sent to a ref other
// than the one its row names, or asking for the first member's commit, fails the test at its first
// send.
func TestAStagingPushWhoseAnswerWasLostIsSentAgainToItsOwnRefAtTheStagingsCommit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.builder.memberCommits, r.builder.stopAfterSend = true, true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || len(r.builder.sent) != 1 {
		t.Fatalf("the push whose answer was lost = %+v, sent %d times; want one push with no sent_at, sent once", s.Pushes, len(r.builder.sent))
	}
	if len(s.Commits) < 2 || s.SHA != s.Commits[len(s.Commits)-1] || s.SHA == s.Commits[0] {
		t.Fatalf("the staging's commits = %q at %q, want two or more, the staging's commit last and not the first", s.Commits, s.SHA)
	}

	r.step(t)

	ref := fmt.Sprintf("automation/merge-bot/%s/1", s.ID)
	if len(r.builder.sent) != 2 {
		t.Fatalf("the push was sent %d times, want twice: %+v", len(r.builder.sent), r.builder.sent)
	}
	for i, sent := range r.builder.sent {
		if sent.Ref != s.Pushes[0].Ref || sent.Ref != ref || sent.ExpectSHA != s.SHA {
			t.Fatalf("send %d went to %q at %q, want the push's own ref %q (its row names %q) at the staging's commit %q (the first member's is %q)",
				i+1, sent.Ref, sent.ExpectSHA, ref, s.Pushes[0].Ref, s.SHA, s.Commits[0])
		}
	}
	if got := r.first(t); len(got.Pushes) != 1 || got.Pushes[0].SentAt.IsZero() || got.Pushes[0].Ref != ref {
		t.Fatalf("the staging's pushes = %+v, want the one push, sent", got.Pushes)
	}
}
