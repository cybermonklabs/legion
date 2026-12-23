package mergegroupcancel_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/mergegroupcancel"
)

func TestDecideStarted(t *testing.T) {
	const (
		oldBranch   = "gh-readonly-queue/main/pr-42-abcdef0"
		newBranch   = "gh-readonly-queue/main/pr-42-abcdef1"
		otherBranch = "gh-readonly-queue/main/pr-43-abcdef0"
	)
	now := time.Unix(1800000000, 0)
	head := strings.Repeat("a", 40)
	old := mergegroupcancel.Run{ID: 1, HeadBranch: oldBranch, HeadSha: head, Status: "in_progress", CreatedAt: now}
	newer := mergegroupcancel.Run{ID: 2, HeadBranch: newBranch, Status: "in_progress", CreatedAt: now.Add(time.Minute)}
	other := mergegroupcancel.Run{ID: 3, HeadBranch: otherBranch, Status: "queued", CreatedAt: now}
	newest := mergegroupcancel.Run{ID: 4, HeadBranch: newBranch, Status: "in_progress", CreatedAt: now.Add(2 * time.Minute)}
	completed := old
	completed.Status = "completed"
	replacement := mergegroupcancel.Run{
		ID: 5, HeadBranch: oldBranch, HeadSha: head, Status: "pending", CreatedAt: now.Add(time.Second),
		Event: "workflow_dispatch", Actor: "github-actions[bot]",
		DisplayTitle: "CI replacement: run 1, work envoy-go_5, attempt 2, head " + head,
	}
	lateReplacement := replacement
	lateReplacement.CreatedAt = now.Add(2 * time.Minute)
	missingParent := replacement
	missingParent.DisplayTitle = "CI replacement: run 99, work envoy-go_5, attempt 2, head " + head
	wrongHead := replacement
	wrongHead.DisplayTitle = "CI replacement: run 1, work envoy-go_5, attempt 2, head " + strings.Repeat("b", 40)
	longOld, longNew := old, newer
	longOld.HeadBranch = oldBranch + strings.Repeat("a", 57)
	longNew.HeadBranch = newBranch + strings.Repeat("a", 57)
	longOld.HeadSha = strings.Repeat("a", 64)

	for _, tc := range []struct {
		name string
		self mergegroupcancel.Run
		runs []mergegroupcancel.Run
		want []int64
	}{
		{"older group of same pull request only", newer, []mergegroupcancel.Run{newer, old, other}, []int64{1}},
		{"64-digit queue branch", longNew, []mergegroupcancel.Run{longOld, longNew}, []int64{1}},
		{"asking run missing", newer, []mergegroupcancel.Run{old, other}, nil},
		{"newer group first in list", newer, []mergegroupcancel.Run{newest, newer}, nil},
		{"completed group", newer, []mergegroupcancel.Run{completed, newer}, nil},
		{"old event arrives after newer groups", old, []mergegroupcancel.Run{newest, newer, old}, nil},
		{"newest event cancels both older groups", newest, []mergegroupcancel.Run{newer, newest, old}, []int64{1, 2}},
		{"valid replacement", newer, []mergegroupcancel.Run{replacement, newer, old}, []int64{1, 5}},
		{"replacement is newer than the asking run", newer, []mergegroupcancel.Run{old, lateReplacement, newer}, []int64{1}},
		{"replacement of completed group", newer, []mergegroupcancel.Run{completed, newer, replacement}, []int64{5}},
		{"replacement names a missing parent", newer, []mergegroupcancel.Run{missingParent, old, newer}, []int64{1}},
		{"replacement names a different head", newer, []mergegroupcancel.Run{old, wrongHead, newer}, []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.runs)
			got := mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: tc.self.ID, HeadBranch: tc.self.HeadBranch}, tc.runs)
			checkDecision(t, before, got, tc.want, false)
			if !slices.Equal(tc.runs, before) {
				t.Error("decision changed the input runs")
			}
		})
	}
}

func TestDecideRemoval(t *testing.T) {
	const branch = "gh-readonly-queue/main/pr-42-abcdef0"
	head := strings.Repeat("a", 40)
	otherHead := strings.Repeat("b", 40)
	removed := mergegroupcancel.Removed{Ref: branch, HeadSha: head}
	run := mergegroupcancel.Run{ID: 1, HeadBranch: branch, HeadSha: head, Status: "in_progress"}
	other := mergegroupcancel.Run{ID: 2, HeadBranch: branch, HeadSha: otherHead, Status: "in_progress"}
	unrelated := mergegroupcancel.Run{ID: 3, HeadBranch: "gh-readonly-queue/main/pr-43-abcdef0", HeadSha: head, Status: "in_progress"}
	completed := run
	completed.Status = "completed"
	replacement := mergegroupcancel.Run{
		ID: 4, HeadBranch: branch, HeadSha: head, Status: "pending",
		Event: "workflow_dispatch", Actor: "github-actions[bot]",
		DisplayTitle: "CI replacement: run 1, work envoy-go_5, attempt 2, head " + head,
	}
	unrelatedDispatch := replacement
	unrelatedDispatch.DisplayTitle = "Run checks manually"
	gone := mergegroupcancel.Read{BaseTip: "base"}
	present := mergegroupcancel.Read{BaseTip: "base", BranchTip: head}
	recreated := mergegroupcancel.Read{BaseTip: "base", BranchTip: otherHead}
	absent := [2]mergegroupcancel.Read{gone, gone}
	for _, tc := range []struct {
		name, reason string
		runs         []mergegroupcancel.Run
		reads        [2]mergegroupcancel.Read
		merged       []string
		want         []int64
		unknown      bool
	}{
		{"gone in both reads", "", []mergegroupcancel.Run{unrelated, run}, absent, nil, []int64{1}, false},
		{"gone then back", "", []mergegroupcancel.Run{run}, [2]mergegroupcancel.Read{gone, present}, nil, nil, false},
		{"present then gone", "", []mergegroupcancel.Run{run}, [2]mergegroupcancel.Read{present, gone}, nil, nil, false},
		{"recreated branch", "", []mergegroupcancel.Run{other, run}, [2]mergegroupcancel.Read{recreated, recreated}, nil, []int64{1}, false},
		{"run completed", "", []mergegroupcancel.Run{completed}, absent, nil, nil, false},
		{"missing base does not establish removal", "", []mergegroupcancel.Run{run}, [2]mergegroupcancel.Read{gone, {}}, nil, nil, true},
		{"merged reason needs no evidence of branch removal", "merged", []mergegroupcancel.Run{run}, [2]mergegroupcancel.Read{}, nil, nil, false},
		{"merged reason overrides complete evidence of branch removal", "merged", []mergegroupcancel.Run{run}, absent, nil, nil, false},
		{"a reused branch's different head is kept even when the branch is absent", "", []mergegroupcancel.Run{other, run}, absent, nil, []int64{1}, false},
		{"valid replacement", "", []mergegroupcancel.Run{replacement, run}, absent, nil, []int64{1, 4}, false},
		{"unrelated manual run", "", []mergegroupcancel.Run{unrelated, unrelatedDispatch, run}, absent, nil, []int64{1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := removed
			event.Reason = tc.reason
			before := slices.Clone(tc.runs)
			got := mergegroupcancel.DecideRemoval(event, tc.runs, tc.reads, tc.merged)
			checkDecision(t, before, got, tc.want, tc.unknown)
			if !slices.Equal(tc.runs, before) {
				t.Error("decision changed the input runs")
			}
		})
	}

	for _, reason := range []string{"", "dequeued", "invalidated", "unrecognized"} {
		event := removed
		event.Reason = reason
		t.Run("non-merge reason="+reason, func(t *testing.T) {
			runs := []mergegroupcancel.Run{run}
			checkDecision(t, runs, mergegroupcancel.DecideRemoval(event, runs, absent, nil), []int64{1}, false)
			checkDecision(t, runs, mergegroupcancel.DecideRemoval(event, runs, absent, []string{head}), nil, false)
			checkDecision(t, runs, mergegroupcancel.DecideRemoval(event, runs, [2]mergegroupcancel.Read{present, gone}, nil), nil, false)
		})
	}
}

func checkDecision(t *testing.T, runs []mergegroupcancel.Run, got mergegroupcancel.Decision, wantCancels []int64, wantUnknown bool) {
	t.Helper()
	var cancels, kept, wantKept []int64
	for _, run := range runs {
		if !slices.Contains(wantCancels, run.ID) {
			wantKept = append(wantKept, run.ID)
		}
	}
	for _, verdict := range got.Cancels {
		cancels = append(cancels, verdict.Run.ID)
	}
	for _, verdict := range got.Kept {
		kept = append(kept, verdict.Run.ID)
	}
	slices.Sort(cancels)
	slices.Sort(kept)
	slices.Sort(wantKept)
	if !slices.Equal(cancels, wantCancels) || !slices.Equal(kept, wantKept) || got.Unknown != wantUnknown {
		t.Errorf("cancel %v, keep %v, unknown %t; want cancel %v, keep %v, unknown %t",
			cancels, kept, got.Unknown, wantCancels, wantKept, wantUnknown)
	}
	for _, verdicts := range [][]mergegroupcancel.Verdict{got.Cancels, got.Kept} {
		for _, verdict := range verdicts {
			if verdict.Reason == "" {
				t.Errorf("run %d has no reason", verdict.Run.ID)
			}
		}
	}
}

// Started-mode listings can omit Event. Incomplete dispatch metadata is kept.
func TestTypedInputsKeepBashParity(t *testing.T) {
	branch := "gh-readonly-queue/main/pr-42-abcdef0"
	head := strings.Repeat("a", 40)
	created := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	original := mergegroupcancel.Run{ID: 1, HeadBranch: branch, HeadSha: head, Status: "waiting", CreatedAt: created}
	asking := mergegroupcancel.Run{ID: 10, HeadBranch: branch, HeadSha: head, Status: "in_progress", CreatedAt: created.Add(time.Minute)}
	title := "CI replacement: run 1, work envoy-go_5, attempt 2, head " + head
	for _, tc := range []struct {
		name, event, actor, title, head string
		want                            []int64
	}{
		{"omitted event", "", "", "", head, []int64{1, 2}},
		{"valid replacement", "workflow_dispatch", "github-actions[bot]", title, head, []int64{1, 2}},
		{"missing actor", "workflow_dispatch", "", title, head, []int64{1}},
		{"wrong actor", "workflow_dispatch", "octocat", title, head, []int64{1}},
		{"missing title", "workflow_dispatch", "github-actions[bot]", "", head, []int64{1}},
		{"missing head", "workflow_dispatch", "github-actions[bot]", title, "", []int64{1}},
		{"final newline", "workflow_dispatch", "github-actions[bot]", title + "\n", head, []int64{1}},
		{"another event", "push", "github-actions[bot]", title, head, []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := mergegroupcancel.Run{
				ID: 2, HeadBranch: branch, HeadSha: tc.head, Status: "pending", CreatedAt: created.Add(time.Second),
				Event: tc.event, Actor: tc.actor, DisplayTitle: tc.title,
			}
			runs := []mergegroupcancel.Run{asking, candidate, original}
			reads := [2]mergegroupcancel.Read{{BaseTip: head}, {BaseTip: head}}
			for mode, got := range map[string]mergegroupcancel.Decision{
				"started": mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: asking.ID, HeadBranch: branch}, runs),
				"removal": mergegroupcancel.DecideRemoval(mergegroupcancel.Removed{Ref: branch}, runs, reads, nil),
			} {
				var ids []int64
				for _, verdict := range got.Cancels {
					ids = append(ids, verdict.Run.ID)
				}
				want := slices.Clone(tc.want)
				if mode == "removal" {
					want = append(want, asking.ID)
				}
				if !slices.Equal(ids, want) || got.Unknown {
					t.Errorf("%s cancels = %v, unknown = %t; want %v, false", mode, ids, got.Unknown, want)
				}
			}
		})
	}
}

// A SHA-256 repository's queue branch ends in a 64-digit parent and its replacement's title names
// a 64-digit head. A parent longer than the longest id names no queue branch, and a head that is
// no full id names no replacement.
func TestAQueueBranchAndAReplacementOfA64DigitIDAreRead(t *testing.T) {
	created := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		parent, titled int
		want           []int64
	}{
		{"a 64-digit parent and head", 64, 64, []int64{1, 2}},
		{"a 65-digit parent", 65, 64, nil},
		{"a replacement title of a 63-digit head", 64, 63, []int64{1}},
		{"a replacement title of a 65-digit head", 64, 65, []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "gh-readonly-queue/main/pr-42-" + strings.Repeat("b", tc.parent)
			head := strings.Repeat("a", 64)
			original := mergegroupcancel.Run{ID: 1, HeadBranch: branch, HeadSha: head, Status: "waiting", CreatedAt: created}
			replacement := mergegroupcancel.Run{
				ID: 2, HeadBranch: branch, HeadSha: head, Status: "pending", CreatedAt: created.Add(time.Second),
				Event: "workflow_dispatch", Actor: "github-actions[bot]",
				DisplayTitle: "CI replacement: run 1, work envoy-go_5, attempt 2, head " + strings.Repeat("a", tc.titled),
			}
			asking := mergegroupcancel.Run{ID: 10, HeadBranch: branch, HeadSha: head, Status: "in_progress", CreatedAt: created.Add(time.Minute)}
			got := mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: asking.ID, HeadBranch: branch},
				[]mergegroupcancel.Run{asking, replacement, original})
			var ids []int64
			for _, verdict := range got.Cancels {
				ids = append(ids, verdict.Run.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("cancels = %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestDecideStartedKeepsRunsCreatedInTheSameSecond(t *testing.T) {
	branch := "gh-readonly-queue/main/pr-42-abcdef0"
	created := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	var runs []mergegroupcancel.Run
	for _, entry := range []struct {
		id    int64
		after time.Duration
	}{
		{10, 2900 * time.Millisecond},
		{1, 100 * time.Millisecond},
		{3, 0},
		{5, -500 * time.Millisecond},
		{6, 2100 * time.Millisecond},
		{2, 110 * time.Millisecond},
		{4, -500 * time.Millisecond},
	} {
		runs = append(runs, mergegroupcancel.Run{
			ID: entry.id, HeadBranch: branch, Status: "in_progress", CreatedAt: created.Add(entry.after),
		})
	}
	got := mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: 10, HeadBranch: branch}, runs)
	checkDecision(t, runs, got, []int64{1, 2, 3, 4, 5}, false)
}
