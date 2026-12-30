package mergebot

import (
	"context"
	"errors"
	"testing"
	"time"
)

type finalReviewStore struct {
	BotStore
	reads     []QueueRead
	outcomes  []Outcome
	failFirst bool
	attempted []Outcome
}

func (s *finalReviewStore) OutcomesBetween(context.Context, string, time.Time, time.Time) ([]Outcome, error) {
	return append([]Outcome(nil), s.outcomes...), nil
}
func (s *finalReviewStore) QueueReadsAfter(_ context.Context, _ string, after time.Time, limit int) ([]QueueRead, error) {
	var out []QueueRead
	for _, r := range s.reads {
		if r.ReadAt.After(after) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (s *finalReviewStore) RecordOutcomes(_ context.Context, outcomes []Outcome) error {
	s.attempted = append(s.attempted, outcomes...)
	if s.failFirst {
		s.failFirst = false
		return errors.New("controlled outcome persistence failure")
	}
	s.outcomes = append(s.outcomes, outcomes...)
	return nil
}
func (s *finalReviewStore) RecordRunCause(context.Context, RunCause) (bool, error) { return true, nil }

type finalReviewReads struct {
	GitHubReads
	runs []GroupRun
}

func (g *finalReviewReads) PullRequest(context.Context, string, int) (PullRequestState, error) {
	return PullRequestState{Head: "h1"}, nil
}
func (g *finalReviewReads) MergeGroupRuns(context.Context, string, string) ([]GroupRun, error) {
	return append([]GroupRun(nil), g.runs...), nil
}
func (g *finalReviewReads) FailedTargets(context.Context, string, GroupRun) (RunFailures, error) {
	return RunFailures{Jobs: []FailedJob{{Evidence: DecodeFailedTargets([]byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","a"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`))}}}, nil
}
func (g *finalReviewReads) Changes(context.Context, string, int, string) (MemberChange, error) {
	return MemberChange{Number: 1, Files: []string{"a/a.go"}}, nil
}

// The two phases establish ordering by actual calls, not by comparing clocks:
// a complete queue history proves removal and the first full GitHub listing has
// no run. Only after that observation does the fixture create a failed run.
// Failure of the outcome write must not let that later-created run cause the
// already observed removal. The control commits the same original observation.
func TestFinalRecheckLaterRunCannotBecomeTheCauseAfterARecordRetry(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		name := "control original unbound outcome persisted"
		if retry {
			name = "record retry after a run appears outside the ended entry"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			gone := now.Add(-time.Minute)
			s := &finalReviewStore{failFirst: retry, reads: []QueueRead{
				{Repo: "acme/widgets", ReadAt: now.Add(-2 * time.Minute), Groups: []QueueGroup{{GroupSHA: "g", Entries: []QueueEntry{{Number: 1, Head: "h1", Position: 1}}}}},
				{Repo: "acme/widgets", ReadAt: gone},
			}}
			gh := &finalReviewReads{}
			b := &Bot{Store: s, GitHub: gh, Now: func() time.Time { return now }}
			b.init()
			b.recordOutcomes(t.Context(), "acme/widgets", now)
			if len(s.attempted) != 1 || s.attempted[0].Kind != OutcomeLeftOther || s.attempted[0].Run != 0 || !s.attempted[0].At.Equal(gone) {
				t.Fatalf("control did not observe an unbound removal before any run: %+v", s.attempted)
			}
			// This is a genuinely later-created run, not merely a skewed timestamp.
			gh.runs = []GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: now}}
			b.recordOutcomes(t.Context(), "acme/widgets", now)
			if len(s.outcomes) != 1 || s.outcomes[0].Kind != OutcomeLeftOther || s.outcomes[0].Run != 0 || s.outcomes[0].Test != "" || !s.outcomes[0].At.Equal(gone) {
				t.Fatalf("a later-created run reclassified an earlier proved removal after record retry: %+v; attempted=%+v", s.outcomes, s.attempted)
			}
		})
	}
}

func TestEveryReasonWhoseNoticeHasATextCanNameAnotherPullRequest(t *testing.T) {
	for reason, want := range map[string]bool{
		LeftOwnFailure: true, LeftFailedAlone: true, LeftCancelledThrice: true, LeftConflict: true, LeftNotReady: true,
		LeftLayerBelow: true, LeftUnknown: true, LeftStalled: true, LeftStaleStack: false, LeftFromFork: false,
	} {
		if got := NamesOthers(reason); got != want {
			t.Errorf("NamesOthers(%q) = %t, want %t", reason, got, want)
		}
	}
}
