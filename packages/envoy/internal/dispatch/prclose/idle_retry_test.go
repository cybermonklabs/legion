package prclose

import (
	"net/http"
	"testing"
	"time"
)

// GitHub moves a pull request's updated_at when a comment lands on it, and the moved time can be
// a second after the comment's own created_at with nothing else in the pull request's timeline
// (cybermonklabs/legion#6335: comment 7340448682 created and updated at 09:08:55Z, the pull
// request's updated_at 09:08:56Z). An idle close whose comment landed and whose close did not
// (a refused PATCH, or a POST whose answer was lost) must still close at a later pass, with no
// second comment: the second change is GitHub's answer to Dispatch's own comment, not a person's.
func TestAnIdleCloseRetriedAfterItsCommentClosesWhenGitHubMovedTheUpdateTimeByASecond(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fault func(*rulesGitHub)
	}{
		{name: "the close was refused after the comment", fault: func(f *rulesGitHub) { f.patchRefusal = http.StatusBadGateway }},
		{name: "the comment's answer was lost", fault: func(f *rulesGitHub) { f.loseCommentAnswer = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			key := r.issue("ACME", 1, nil, nil)
			r.move(key, "in_progress", r.now.Add(-9*24*time.Hour), true)
			r.priority(key, false)
			old := r.now.Add(-8 * 24 * time.Hour)
			r.pull(1, key, old, old, testRepo)
			r.github.mu.Lock()
			tc.fault(r.github)
			r.github.mu.Unlock()

			r.pass()
			r.assertGitHubState(1, "open")
			r.github.mu.Lock()
			if len(r.github.comments[1]) != 1 {
				r.github.mu.Unlock()
				t.Fatalf("first pass left %d comments on GitHub, want 1", len(r.github.comments[1]))
			}
			commented := r.github.comments[1][0].CreatedAt
			r.github.mu.Unlock()
			r.github.amendPull(1, func(p *rulesPull) { p.updated = commented.Add(time.Second) })

			r.now = r.now.Add(5 * time.Minute)
			r.pass()
			r.assertGitHubState(1, "closed")
			r.assertCloseCounts(1, key, 1, 1, 1)

			// Nor does the stuck attempt come back as a new idle entry once its moved time is 7 days old.
			r.now = r.now.Add(8 * 24 * time.Hour)
			r.pass()
			posts := 0
			for _, req := range r.github.pullRequests(1) {
				if req.method == http.MethodPost {
					posts++
				}
			}
			if posts != 1 {
				t.Errorf("comment POSTs = %d over three passes, want 1", posts)
			}
		})
	}
}
