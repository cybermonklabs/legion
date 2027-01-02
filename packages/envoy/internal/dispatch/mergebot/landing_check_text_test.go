package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const causeMarker = "CAUSE-MARKER-dial tcp 10.0.0.7:5432"

type notSentWithCause struct{ *landingGitHub }

func (g notSentWithCause) MergeStack(_ context.Context, _ string, top int, head, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", &mergebot.MergeNotSent{Reason: causeMarker}
}

// TestALandingFailurePostsTheFactAndLogsItsCause plants a cause that holds a marker in each failure
// whose error reached the merge-bot check run. The check runs of the pull requests are public: each
// names the member and the fact, and the cause is in the server log alone.
func TestALandingFailurePostsTheFactAndLogsItsCause(t *testing.T) {
	for _, row := range []struct {
		name, fact string
		leaves     int
		fails      bool
		start      func(t *testing.T) (*stagingRig, *landingGitHub)
	}{
		{"a member's issue facts are unreadable", "member #2 issue facts are unreadable", 2, false, func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g, _ := newIssueLandingRig(t, 3)
			var firstMerged atomic.Bool
			r.b.Results = func(_ context.Context, _, _, _, _ string, number int) (mergebot.IssueResults, error) {
				if number == 2 && firstMerged.Load() {
					return mergebot.IssueResults{}, errors.New(causeMarker)
				}
				return acceptedIssueResults(), nil
			}
			g.onMerge = func() { firstMerged.Store(true) }
			return r, g
		}},
		{"a stack merge call did not reach GitHub", "the merge call did not reach GitHub", 0, false, func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g := newLandingRig(t, 2, 3)
			r.b.Writes = notSentWithCause{g}
			return r, g
		}},
		{"a stack merge's outcome is unknown", "the merge's outcome is unknown, and it did not merge", 0, false, func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g := newLandingRig(t, 2, 3)
			r.b.Writes = stackOutcomeUnknown{g}
			holdNewStagings(r)
			return r, g
		}},
		{"a stack merge has no recorded request", "the stack merge of #3 has no recorded request", 0, true, func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g := newLandingRig(t, 2, 3)
			r.b.Stagings = stackRequestUnrecorded{landingStore: r.s}
			holdNewStagings(r)
			return r, g
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := row.start(t)
			var posted []githubapp.CheckRunPost
			g.onPost = func(post githubapp.CheckRunPost) { posted = append(posted, post) }
			r.landSteps(t, g, 2)
			g.mu.Lock()
			posts := slices.Clone(posted)
			g.mu.Unlock()
			named := false
			for _, post := range posts {
				if strings.Contains(post.Title+post.Summary, causeMarker) {
					t.Fatalf("the merge-bot check run on %s shows the cause: %q / %q", post.HeadSHA, post.Title, post.Summary)
				}
				named = named || post.Conclusion == "failure" && strings.Contains(post.Title, row.fact)
			}
			left := departures(t, r, r.first(t).ID)
			for number, d := range left {
				if strings.Contains(d.test, causeMarker) {
					t.Fatalf("the departure of #%d shows the cause: %+v", number, d)
				}
			}
			switch d, ok := left[row.leaves]; {
			case row.leaves != 0:
				if !ok || d.reason != mergebot.LeftNotReady || d.test != row.fact {
					t.Fatalf("#%d's departure = %+v (%t); want not_ready naming %q; posts=%+v staging=%+v calls=%v", row.leaves, d, ok, row.fact, posts, r.first(t), g.calls)
				}
			case row.fails:
				if failure := landingFailure(t, r); failure != row.fact || landed(t, r) {
					t.Fatalf("the landing failure = %q; want %q; posts=%+v staging=%+v calls=%v", failure, row.fact, posts, r.first(t), g.calls)
				}
			default:
				if !named || landed(t, r) || landingFailure(t, r) != "" {
					t.Fatalf("no merge-bot failure names %q while the landing waits: posts=%+v staging=%+v calls=%v", row.fact, posts, r.first(t), g.calls)
				}
			}
			if !strings.Contains(r.logs.String(), causeMarker) {
				t.Fatalf("the server log lacks the cause of %q; logs=%s", row.fact, r.logs.String())
			}
		})
	}
}

type stackOutcomeUnknown struct{ *landingGitHub }

func (g stackOutcomeUnknown) MergeStack(_ context.Context, _ string, top int, head, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", errors.New(causeMarker)
}

type stackRequestUnrecorded struct{ landingStore }

func (stackRequestUnrecorded) RecordStackMerge(context.Context, int64, string) error {
	return errors.New(causeMarker)
}
