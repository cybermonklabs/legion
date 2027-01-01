//go:build testhooks

package mergewindow

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type windowHooks struct {
	judgedOnly bool
}

func (h windowHooks) runBeforePublishBaseSettled(published *bool) {
	if h.judgedOnly {
		*published = false
	}
}

// Evaluate is the window's judgement of s, with a in place of the conflict worker.
func Evaluate(s Snapshot, a Answers) Evaluation { return newWindow(s).evaluate(a) }

// Needed is the union of conflict questions of the possible readings of the snapshot.
func Needed(s Snapshot) []conflicts.Question { return newWindow(s).needed() }

func (w *window) needed() []conflicts.Question {
	var needed []conflicts.Question
	seen := map[conflicts.Question]bool{}
	for _, g := range w.subjectSets() {
		for _, q := range g.questions {
			if !seen[q] {
				seen[q] = true
				needed = append(needed, q)
			}
		}
	}
	return needed
}

// LoadAnswered is the repository's snapshot as a pass judges it: Load's, with the answer of
// Dispatch's git worker for each pull request's conflict with main that the pass asks for
// (askBase), as a test reads readiness from the same facts as the pass.
func (e *Evaluator) LoadAnswered(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		return s, err
	}
	by := e.clock().Now().Add(askTimeout)
	ctx, cancel := e.clock().WithDeadlineCause(ctx, by, errPassDeadline)
	defer cancel()
	fetch := ""
	if e.Worker != nil && len(s.PullRequests) > 0 && s.BaseSHA != "" {
		owner, name, _ := strings.Cut(repo, "/")
		if fetch, err = e.repoToken(ctx, owner, name, repo, &e.fetchTokens, e.GitHub.RepositoryContentsToken); err != nil {
			return s, err
		}
	}
	s, _, _ = e.askBase(ctx, repo, fetch, by, newWindow(s), &passCost{})
	return s, nil
}
