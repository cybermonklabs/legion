package mergebot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingHalfRetirementRequiresCurrentProof(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"all_closed", "all_merged", "all_heads_moved", "one_open_unchanged", "unreadable"} {
		t.Run(kind, func(t *testing.T) {
			r := newStagingRig(t)
			split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
			r.group.Members = nil
			r.recordGroup(t)
			for _, m := range split.Members {
				head := m.Head
				if kind == "all_heads_moved" || kind == "one_open_unchanged" {
					head = "different-head"
				}
				r.g.pull[m.Number] = mergebot.PullRequestState{Head: head, Closed: kind == "all_closed", Merged: kind == "all_merged"}
			}
			want := 2
			if kind == "one_open_unchanged" {
				r.g.pull[1] = mergebot.PullRequestState{Head: "head-1"}
				r.g.pull[3] = mergebot.PullRequestState{Head: "head-3"}
				want = 0
			}
			if kind == "unreadable" {
				r.g.pullErr = errors.New("current pull request is unreadable")
				want = 0
			}
			for range 3 {
				r.step(t)
			}
			var consumed []int
			if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, split.ID).Scan(&consumed); err != nil || len(consumed) != want {
				t.Fatalf("retirement %s = %v %v; want %d proven obsolete halves", kind, consumed, err, want)
			}
		})
	}
}
func TestStagingHalfOlderThanOutcomeReachStillRunsAtUnchangedReadyHeads(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now()-interval '2 days',base_sha=$2 where id=$1`, split.ID, r.group.BaseSHA); err != nil {
		t.Fatal(err)
	}
	for _, m := range r.group.Members {
		r.g.pull[m.Number] = mergebot.PullRequestState{Head: m.Head}
	}
	for range 3 {
		r.step(t)
	}
	all := r.all(t)
	if len(all) < 3 || all[1].HalfOf != split.ID || all[2].HalfOf != split.ID {
		t.Fatalf("an outage aged pending tested work out of selection: %+v", all)
	}
}
func TestStagingHeldHalfAtTheSameHeadIsKeptForReadyAgain(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	original := r.group.Members
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = r.group.Members[2:]
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutHeld}, {Number: 2, Reason: mergebot.LeftOutDraft}}
	r.recordGroup(t)
	for _, m := range original {
		r.g.pull[m.Number] = mergebot.PullRequestState{Head: m.Head}
	}
	r.step(t)
	var consumed []int
	if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, split.ID).Scan(&consumed); err != nil || len(consumed) != 1 || consumed[0] != 2 {
		t.Fatalf("temporarily held same-head members were retired: %v %v", consumed, err)
	}
	r.group.Members = original
	r.group.LeftOut = nil
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) < 3 || all[2].HalfOf != split.ID || len(all[2].Members) != 2 || all[2].Members[0].Number != 1 {
		t.Fatalf("ready-again half did not proceed: %+v", all)
	}
}

type noFreshHalfRead struct {
	mergebot.StagingReads
	t *testing.T
}

func (g noFreshHalfRead) PullRequest(context.Context, string, int) (mergebot.PullRequestState, error) {
	g.t.Error("current recorded facts caused an unnecessary fresh read")
	return mergebot.PullRequestState{}, errors.New("fresh read forbidden")
}
func TestStagingHalfRetirementUsesCurrentRecordedFacts(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = nil
	r.recordGroup(t)
	for _, member := range split.Members {
		if _, err := r.p.Exec(t.Context(), `insert into pull_request_heads(repo,number,head_sha,state,checked_at,attribution_whole_read_at)
			values($1,$2,$3,'closed',now(),clock_timestamp())`, stagingRepo, member.Number, member.Head); err != nil {
			t.Fatal(err)
		}
	}
	r.b.StagingGitHub = noFreshHalfRead{StagingReads: r.g, t: t}
	r.step(t)
	var consumed []int
	if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, split.ID).Scan(&consumed); err != nil || len(consumed) != 2 {
		t.Fatalf("current recorded closure did not retire halves: %v %v", consumed, err)
	}
}
