package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type causeReads struct {
	mergebot.GitHubReads
	cancelled, unread bool
}

func (r causeReads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	f, err := r.GitHubReads.FailedTargets(ctx, repo, run)
	f.Cancelled = r.cancelled
	return f, err
}
func (r causeReads) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	if r.unread {
		return mergebot.MemberChange{}, errors.New("injected change read failure")
	}
	return r.GitHubReads.Changes(ctx, repo, number, head)
}

func TestRunCauseKeepsVerdictMembersTestsAndCancellation(t *testing.T) {
	t.Parallel()
	t.Run("named members obey the verdict constraint", func(t *testing.T) {
		t.Parallel()
		rows := []storetest.CheckRow{
			{Name: "lands without named members", Values: map[string]any{"verdict": "lands", "named": []int{}}, Go: true},
			{Name: "lands with named members", Values: map[string]any{"verdict": "lands", "named": []int{1}}, Go: false},
			{Name: "leaves without named members", Values: map[string]any{"verdict": "leaves", "named": []int{}}, Go: true},
			{Name: "leaves with named members", Values: map[string]any{"verdict": "leaves", "named": []int{1}}, Go: true},
			{Name: "splits without named members", Values: map[string]any{"verdict": "splits", "named": []int{}}, Go: true},
			{Name: "splits with named members", Values: map[string]any{"verdict": "splits", "named": []int{1, 2}}, Go: true},
			{Name: "runs again without named members", Values: map[string]any{"verdict": "runs_again", "named": []int{}}, Go: true},
			{Name: "runs again with named members", Values: map[string]any{"verdict": "runs_again", "named": []int{1}}, Go: false},
			{Name: "unknown without named members", Values: map[string]any{"verdict": "unknown", "named": []int{}}, Go: true},
			{Name: "unknown with named members", Values: map[string]any{"verdict": "unknown", "named": []int{1}}, Go: false},
		}
		database := storetest.Open(t)
		storetest.HoldCheckRows(t, database, "merge_bot_run_causes_check", rows)
	})
	for _, row := range []struct {
		name, path, verdict                       string
		shared, cancelled, truncated, unexplained bool
		missing, labelsOnly                       bool
		named                                     []int
	}{
		{name: "own failure", path: "a/a.go", verdict: "leaves", named: []int{1}},
		{name: "shared failure", path: "a/a.go", shared: true, verdict: "splits", named: []int{1, 2}},
		{name: "unrelated failure", path: "b/b.go", verdict: "lands"},
		{name: "cancelled sibling", path: "b/b.go", cancelled: true, verdict: "runs_again"},
		{name: "labels only with refused changes", path: "a/a.go", labelsOnly: true, verdict: "splits"},
		{name: "truncated changes", path: "a/a.go", truncated: true, verdict: "unknown"},
		{name: "unexplained job", path: "a/a.go", unexplained: true, verdict: "unknown"},
		{name: "missing members", missing: true, verdict: "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			members := []int{1}
			if row.truncated {
				gh.changes[1] = mergebot.MemberChange{Number: 1, Files: []string{row.path}, Truncated: true}
			} else {
				gh.changes[1] = change(1, row.path)
			}
			if row.shared {
				members = append(members, 2)
				gh.changes[2] = change(2, "a/a.go")
			}
			if row.missing {
				members = nil
			}
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, members...))
			gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-time.Minute)}}
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			if row.labelsOnly {
				gh.files[21] = [][]byte{[]byte(`{"version":2,"targets_only":true,"oom_kills":{"machine":0},"targets":[{"label":"//a:a_test","status":"FAILED"}]}`)}
			}
			if row.unexplained {
				gh.files[21] = append(gh.files[21], nil)
			}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: causeReads{GitHubReads: gh, cancelled: row.cancelled, unread: row.labelsOnly}, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			got, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(got) != 1 {
				t.Fatalf("cause record: %+v, %v", got, err)
			}
			c := got[0]
			if c.Verdict != row.verdict || !slices.Equal(c.Named, row.named) || !slices.Equal(c.Tests, []string{"//a:a_test"}) || c.Cancelled != row.cancelled || c.GroupSHA != "g" {
				t.Fatalf("cause = %+v; want verdict=%s named=%v tests=[//a:a_test] cancelled=%t", c, row.verdict, row.named, row.cancelled)
			}
		})
	}
}

type failCauseOnce struct {
	mergebot.BotStore
	fail bool
}

func (s *failCauseOnce) RecordRunCause(ctx context.Context, c mergebot.RunCause) (bool, error) {
	if s.fail {
		s.fail = false
		return false, errors.New("injected cause record failure")
	}
	return s.BotStore.RecordRunCause(ctx, c)
}
func TestFailedRunCauseRecordRetriesBeforeItsOutcome(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute))
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: botPassAt.Add(-30 * time.Minute)}
	gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-31 * time.Minute)}}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = change(1, "a/a.go")
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: &failCauseOnce{BotStore: s, fail: true}, GitHub: gh, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("outcome recorded before cause: %v", got)
	}
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 1 || len(recordedOutcomes(t, s)) != 1 {
		t.Fatalf("failed cause record was not retried: %+v, %v", causes, err)
	}
}
