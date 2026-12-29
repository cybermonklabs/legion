package mergebot_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestFinalUnknownMemberRemainsUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                 string
		other                                mergebot.QueueEntry
		conclusion, namedPath, verdict, kind string
		merged                               bool
	}{
		{name: "control fully known membership", other: mergebot.QueueEntry{Number: 2, Head: botHead(2), Position: 1}, conclusion: "failure", namedPath: "a/a.go", verdict: "leaves", kind: mergebot.OutcomeLeftOwnFailure},
		{name: "unnamed tested member while named head ends", other: mergebot.QueueEntry{Position: 1}, conclusion: "failure", namedPath: "a/a.go", verdict: "unknown", kind: mergebot.OutcomeLeftOther},
		{name: "tested member head unread", other: mergebot.QueueEntry{Number: 2, Position: 1}, conclusion: "failure", namedPath: "a/a.go", verdict: "unknown", kind: mergebot.OutcomeLeftOther},
		{name: "tested member number unread", other: mergebot.QueueEntry{Head: botHead(2), Position: 1}, conclusion: "failure", namedPath: "a/a.go", verdict: "unknown", kind: mergebot.OutcomeLeftOther},
		{name: "unknown member can reach a target the named member misses", other: mergebot.QueueEntry{Position: 1}, conclusion: "failure", namedPath: "b/else.go", verdict: "unknown", kind: mergebot.OutcomeLeftOther},
		{name: "control fully known unrelated failure", other: mergebot.QueueEntry{Number: 2, Head: botHead(2), Position: 1}, conclusion: "failure", namedPath: "b/else.go", verdict: "lands", kind: mergebot.OutcomeLeftOther},
		{name: "unnamed member group passed", other: mergebot.QueueEntry{Position: 1}, conclusion: "success", kind: mergebot.OutcomeLeftOther},
		{name: "unnamed member group passed and named head merged", other: mergebot.QueueEntry{Position: 1}, conclusion: "success", kind: mergebot.OutcomeLanded, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			entries := []mergebot.QueueEntry{tc.other, {Number: 1, Head: botHead(1), Position: 2}}
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), mergebot.QueueGroup{GroupSHA: "g", Entries: entries})
			queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute))
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1), Merged: tc.merged, MergedAt: botPassAt.Add(-31 * time.Minute)}
			gh.pulls[2] = mergebot.PullRequestState{Head: botHead(2)}
			gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: tc.conclusion, CompletedAt: botPassAt.Add(-31 * time.Minute)}}
			wantRun := int64(0)
			if tc.conclusion == "failure" {
				gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: botPassAt.Add(-30 * time.Minute)}
				wantRun = 21
			}
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			gh.changes[1] = change(1, tc.namedPath)
			gh.changes[2] = change(2, "b/b.go")
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil {
				t.Fatal(err)
			}
			var named mergebot.Outcome
			for _, o := range outcomes {
				if o.Number == 0 || o.Head == "" {
					t.Fatalf("unnamed member received its own outcome: %+v", o)
				}
				if o.Number == 1 {
					named = o
				}
			}
			if named.Kind != tc.kind || named.Run != wantRun {
				t.Fatalf("unknown tested member was erased before attribution: outcome=%+v want kind=%s run=%d", named, tc.kind, wantRun)
			}
			causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil {
				t.Fatal(err)
			}
			if tc.conclusion == "success" {
				if len(causes) != 0 {
					t.Fatalf("passing group received a failure cause: %+v", causes)
				}
				return
			}
			if len(causes) != 1 || causes[0].Verdict != tc.verdict {
				t.Fatalf("unknown tested member was erased before attribution: outcome=%+v causes=%+v want verdict=%s", named, causes, tc.verdict)
			}
			if tc.verdict == "unknown" && (len(causes[0].Named) != 0 || named.Test != "") {
				t.Fatalf("unknown cause still assigns blame: %+v, %+v", causes[0], named)
			}
		})
	}
}
