package mergebot_test

import (
	"fmt"
	"testing"
)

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
