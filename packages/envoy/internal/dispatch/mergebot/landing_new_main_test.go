package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type landingGit struct {
	mergebot.StagingBuilder
	g         *landingGitHub
	conflicts map[int][]string
}

func (b landingGit) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if req.Push {
		return b.StagingBuilder.Stage(ctx, req)
	}
	numbers := make([]string, len(req.Members))
	for i, m := range req.Members {
		numbers[i] = fmt.Sprintf("#%d", m.Number)
	}
	b.g.mu.Lock()
	b.g.record("git check %s on %s", strings.Join(numbers, ","), req.Base)
	b.g.mu.Unlock()
	for _, m := range req.Members {
		if files, ok := b.conflicts[m.Number]; ok {
			return conflicts.StageAnswer{Conflict: &conflicts.StageConflict{Number: m.Number, Files: files, FileCount: len(files)}}, nil
		}
	}
	return b.StagingBuilder.Stage(ctx, req)
}

func withLandingGit(r *stagingRig, g *landingGitHub, conflicting map[int][]string) {
	r.b.Builder = landingGit{StagingBuilder: r.builder, g: g, conflicts: conflicting}
}

func readsPulls(g *landingGitHub) {
	g.onPullRead = func(number int) { g.record("read #%d", number) }
}

func callIndex(calls []string, call string, from int) int {
	if i := slices.Index(calls[from:], call); i >= 0 {
		return from + i
	}
	return -1
}

func requireLanded(t *testing.T, r *stagingRig, g *landingGitHub, want ...string) {
	t.Helper()
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("merges = %v, want %v; staging = %+v failure = %q calls = %v logs = %s",
			got, want, r.first(t), landingFailure(t, r), g.calls, r.logs.String())
	}
}

func requireDeparture(t *testing.T, r *stagingRig, number int, reason, test string) {
	t.Helper()
	d, ok := departures(t, r, r.first(t).ID)[number]
	if !ok || d.reason != reason || d.test != test {
		t.Fatalf("#%d departure = %+v (%t); want %s naming %q", number, d, ok, reason, test)
	}
}

const shiftCallEnd = `failure_plan=case when failure_plan->>'call_ended_at' is null then failure_plan
	else jsonb_set(failure_plan,'{call_ended_at}',to_jsonb((failure_plan->>'call_ended_at')::timestamptz-$3::int*interval '1 second')) end`

func moveMergeCallsBack(t *testing.T, r *stagingRig, seconds int) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set intended_at=intended_at-$3::int*interval '1 second',
		failure_posted_at=failure_posted_at-$3::int*interval '1 second',`+shiftCallEnd+` where repo=$1 and staging=$2`,
		stagingRepo, r.first(t).ID, seconds); err != nil {
		t.Fatal(err)
	}
}

func moveMergeCallEndsBack(t *testing.T, r *stagingRig, seconds int) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set intended_at=intended_at-$3::int*interval '1 second',`+shiftCallEnd+`
		where repo=$1 and staging=$2`, stagingRepo, r.first(t).ID, seconds); err != nil {
		t.Fatal(err)
	}
}

func moveMergeIntentsBack(t *testing.T, r *stagingRig, seconds int) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set intended_at=intended_at-$3::int*interval '1 second' where repo=$1 and staging=$2`,
		stagingRepo, r.first(t).ID, seconds); err != nil {
		t.Fatal(err)
	}
}

func outsidePush(g *landingGitHub) string {
	g.commitN++
	sha := fmt.Sprintf("outside-%d", g.commitN)
	g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
	g.main = sha
	return sha
}

type departureWrites struct {
	landingStore
	sets *[][]int
}

func (s departureWrites) RecordLandingDeparture(ctx context.Context, left ...mergebot.StagingLeft) error {
	numbers := make([]int, len(left))
	for i, l := range left {
		numbers[i] = l.Number
	}
	*s.sets = append(*s.sets, numbers)
	return s.landingStore.RecordLandingDeparture(ctx, left...)
}

// noCallEnd fails each write of the end of a merge call that GitHub did not take.
type noCallEnd struct{ landingStore }

func (noCallEnd) RecordMergeCallNotTaken(context.Context, int64) error {
	return errors.New("the write of the call end failed")
}

func moveRefusalsBack(t *testing.T, r *stagingRig, seconds int) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set intended_at=intended_at-$3::int*interval '1 second',
		refused_at=refused_at-$3::int*interval '1 second', failure_posted_at=failure_posted_at-$3::int*interval '1 second'
		where repo=$1 and staging=$2`, stagingRepo, r.first(t).ID, seconds); err != nil {
		t.Fatal(err)
	}
}

type callEndThenStop struct {
	landingStore
	stop *bool
}

func (s callEndThenStop) RecordMergeCallEnd(ctx context.Context, id int64) error {
	*s.stop = true
	return s.landingStore.RecordMergeCallEnd(ctx, id)
}

func (s callEndThenStop) RecordMergeCallNotTaken(ctx context.Context, id int64) error {
	*s.stop = true
	return s.landingStore.RecordMergeCallNotTaken(ctx, id)
}

func (s callEndThenStop) Merges(ctx context.Context, repo string, staging uuid.UUID) ([]mergebot.MergeAction, error) {
	if *s.stop {
		*s.stop = false
		return nil, errors.New("the server stopped after the merge call ended")
	}
	return s.landingStore.Merges(ctx, repo, staging)
}

func stepUntilLanded(t *testing.T, r *stagingRig, steps int) {
	t.Helper()
	for range steps {
		if landed(t, r) {
			return
		}
		r.step(t)
	}
}

func TestMergeBotLandsOnTheNewMain(t *testing.T) {
	t.Parallel()
	all := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	t.Run("main_moved_before_first_merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.pushMain()
		moved := g.main
		r.step(t)
		requireLanded(t, r, g, all...)
		if first := g.commits["squash-2-of-1"]; len(first.Parents) != 1 || first.Parents[0] != moved {
			t.Fatalf("#1's squash = %+v; want it on the moved main %s", first, moved)
		}
		if i := callIndex(g.calls, "git check #1 on "+moved, 0); i < 0 || i > callIndex(g.calls, "merge #1 head-1", 0) {
			t.Fatalf("calls = %v; want git to check #1 on the moved main before its merge", g.calls)
		}
	})
	t.Run("main_moved_between_merges", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		var moved string
		g.onMerge = func() {
			if moved == "" {
				moved = outsidePush(g)
			}
		}
		r.step(t)
		requireLanded(t, r, g, all...)
		at := callIndex(g.calls, "merge #1 head-1", 0)
		if check := callIndex(g.calls, "git check #2 on "+moved, at); check < 0 || check > callIndex(g.calls, "merge #2 head-2", at) {
			t.Fatalf("calls = %v; want git to check #2 on the moved main %s before its merge", g.calls, moved)
		}
	})
	t.Run("no_new_test_for_moved_main", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		pushes := len(r.builder.sent)
		g.pushMain()
		g.onMerge = func() { g.onMerge = nil; outsidePush(g) }
		r.step(t)
		if stagings := r.all(t); len(stagings) != 1 || len(r.builder.sent) != pushes {
			t.Fatalf("stagings = %d, pushes %d -> %d; want no new test because main moved", len(stagings), pushes, len(r.builder.sent))
		}
		requireLanded(t, r, g, all...)
	})
	t.Run("member_conflict_leaves_with_layers_above", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		withLandingGit(r, g, map[int][]string{2: {"pkg/x.go"}})
		var sets [][]int
		r.b.Stagings = departureWrites{landingStore: r.s, sets: &sets}
		publishOpenGate(t, r, "NEW-3")
		upper := &r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 3 })]
		upper.Rank.HasIssue, upper.Rank.IssueKey = true, "NEW-3"
		r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return acceptedIssueResults(), nil
		}
		r.step(t)
		requireLanded(t, r, g, "merge #1 head-1", "merge #4 head-4")
		requireDeparture(t, r, 2, mergebot.LeftConflict, "pkg/x.go")
		requireDeparture(t, r, 3, mergebot.LeftLayerBelow, "#2")
		d := departures(t, r, r.first(t).ID)
		if len(d) != 2 || d[3].issue != "NEW-3" {
			t.Fatalf("departures = %+v; want #2 and #3 alone, #3 told on the issue it claims now at the same head", d)
		}
		if len(sets) != 1 || !slices.Equal(sets[0], []int{2, 3}) {
			t.Fatalf("departure writes = %v; want #2 and the layer above it in one write", sets)
		}
	})
	t.Run("refused_member_leaves_with_layers_above", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3, 4)
		withLandingGit(r, g, nil)
		g.stacks[3], g.stacks[2] = []int{2, 3}, []int{2}
		g.refuse[4], g.refuse[3] = "Approval withdrawn", "Approval withdrawn"
		stepUntilLanded(t, r, 4)
		requireLanded(t, r, g, "merge #1 head-1", "merge-async #4 head-4", "merge-async #3 head-3", "merge-async #2 head-2")
		requireDeparture(t, r, 4, mergebot.LeftRefused, "Approval withdrawn")
		requireDeparture(t, r, 3, mergebot.LeftRefused, "Approval withdrawn")
		if d := departures(t, r, r.first(t).ID); len(d) != 2 {
			t.Fatalf("departures = %+v; want #3 and the layer above it, and #2 below them merged", d)
		}
	})
	t.Run("stack_merged_in_part_refused_layer_leaves_with_layers_above", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3, 4)
		withLandingGit(r, g, nil)
		g.refuse[4] = "Approval withdrawn"
		g.onStackRefused = func() { g.onStackRefused = nil; g.apply(2) }
		stepUntilLanded(t, r, 3)
		requireDeparture(t, r, 3, mergebot.LeftRefused, "Approval withdrawn")
		requireDeparture(t, r, 4, mergebot.LeftLayerBelow, "#3")
		if d := departures(t, r, r.first(t).ID); len(d) != 2 {
			t.Fatalf("departures = %+v; want #3 and the layer above it, and #2, which merged, not told as a departure", d)
		}
	})
	// A direct merge that GitHub refuses is called once more after the wait. After the second
	// refusal the member leaves as not_ready, and the others land.
	t.Run("direct_refusal_called_once_more_then_not_ready", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.refuse[2] = "Approval withdrawn"
		r.step(t)
		if got := g.merges(); !slices.Equal(got, all[:2]) || landed(t, r) || landingFailure(t, r) != "" || g.check("head-2") != "failure" {
			t.Fatalf("merges = %v, staging %+v, failure %q, head-2 merge-bot %q; want #2 refused once, failure on head-2 and the landing waiting",
				got, r.first(t), landingFailure(t, r), g.check("head-2"))
		}
		if d, left := departures(t, r, r.first(t).ID)[2]; left {
			t.Fatalf("#2 departure = %+v after one refusal; want a second call first", d)
		}
		r.step(t)
		if got := g.merges(); len(got) != 2 {
			t.Fatalf("merges = %v; want no second call before the wait", got)
		}
		moveMergeCallEndsBack(t, r, 16)
		stepUntilLanded(t, r, 3)
		requireLanded(t, r, g, all[0], all[1], all[1], all[2], all[3])
		requireDeparture(t, r, 2, mergebot.LeftNotReady, "GitHub refused the merge of #2 twice: Approval withdrawn")
	})
	t.Run("direct_refusal_lands_on_its_second_call", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.refuse[2] = "Base branch was modified. Review and try the merge again."
		r.step(t)
		if got := g.merges(); !slices.Equal(got, all[:2]) || landed(t, r) {
			t.Fatalf("merges = %v, staging %+v; want #2 refused once and the landing waiting", got, r.first(t))
		}
		delete(g.refuse, 2)
		moveMergeCallEndsBack(t, r, 16)
		stepUntilLanded(t, r, 3)
		requireLanded(t, r, g, all[0], all[1], all[1], all[2], all[3])
		if d, left := departures(t, r, r.first(t).ID)[2]; left {
			t.Fatalf("#2 departure = %+v; want #2 merged on its second call", d)
		}
	})
	// A direct refusal whose call end was not recorded waits from GitHub's refusal: a step inside
	// that wait makes no second call.
	t.Run("direct_refusal_without_a_call_end_waits", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		r.b.Stagings = noCallEnd{landingStore: r.s}
		g.refuse[2] = "Approval withdrawn"
		r.step(t)
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(rows, func(a mergebot.MergeAction) bool { return a.RefusedKind == mergebot.RefusedByGitHub })
		if i < 0 || rows[i].FailurePlan.CallEndedAt != nil || rows[i].RefusedAt.IsZero() {
			t.Fatalf("fixture: want #2's refusal recorded with no call end; rows=%+v", rows)
		}
		r.step(t)
		if got := g.merges(); !slices.Equal(got, all[:2]) || landed(t, r) {
			t.Fatalf("merges = %v, staging %+v; want no second call of #2 inside the wait from its refusal", got, r.first(t))
		}
		moveRefusalsBack(t, r, 16)
		stepUntilLanded(t, r, 3)
		requireLanded(t, r, g, all[0], all[1], all[1], all[2], all[3])
		requireDeparture(t, r, 2, mergebot.LeftNotReady, "GitHub refused the merge of #2 twice: Approval withdrawn")
	})
	t.Run("pending_stack_request_sent_once_after_a_refusal", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		withLandingGit(r, g, nil)
		g.refuse[1] = "Approval withdrawn"
		g.pending = 2
		r.step(t)
		moveMergeCallEndsBack(t, r, 16)
		r.step(t)
		want := []string{"merge #1 head-1", "merge #1 head-1", "merge-async #3 head-3"}
		if got := g.merges(); !slices.Equal(got, want) {
			t.Fatalf("merges = %v; want #1's two refused calls and one call for the stack while its request is pending", got)
		}
		stepUntilLanded(t, r, 4)
		requireLanded(t, r, g, append(want, "merge #4 head-4")...)
		requireDeparture(t, r, 1, mergebot.LeftNotReady, "GitHub refused the merge of #1 twice: Approval withdrawn")
	})
	t.Run("refused_call_then_found_merged_at_tested_head_counts", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.refuse[2] = "Approval withdrawn"
		reads := 0
		g.onPullRead = func(number int) {
			if number != 2 || g.pulls[2].merged || !slices.Contains(g.calls, "merge #2 head-2") {
				return
			}
			if reads++; reads == 2 {
				g.apply(2)
			}
		}
		stepUntilLanded(t, r, 3)
		requireLanded(t, r, g, all...)
		if d, left := departures(t, r, r.first(t).ID)[2]; left {
			t.Fatalf("#2 departure = %+v; want #2, found merged at its tested head, counted as merged", d)
		}
	})
	t.Run("merged_into_another_branch_is_not_the_bots", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.lose[2] = true
		g.onMerge = func() {
			if g.applied[len(g.applied)-1] == 2 {
				g.onMerge = nil
				g.pulls[2].base = "release"
			}
		}
		r.step(t)
		r.step(t)
		if failure := landingFailure(t, r); !strings.Contains(failure, "#2 merged into release, not "+botBranch) {
			t.Fatalf("landing failure %q; want the landing to end on #2's merge into another branch", failure)
		}
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || slices.ContainsFunc(actions, func(a mergebot.MergeAction) bool { return a.Layers[0].Number == 2 && !a.ConfirmedAt.IsZero() }) {
			t.Fatalf("journal = %+v, %v; want no merge into another branch counted as the bot's", actions, err)
		}
	})
	t.Run("github_fault_read_then_retried", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		readsPulls(g)
		g.fail[2] = true
		r.step(t)
		if got := g.merges(); !slices.Equal(got, all[:2]) {
			t.Fatalf("merges = %v; want #1, then #2's call that ended in a fault, and nothing after it", got)
		}
		if i := callIndex(g.calls, "read #2", callIndex(g.calls, "merge #2 head-2", 0)); i < 0 {
			t.Fatalf("calls = %v; want the bot to read whether #2 merged after the fault", g.calls)
		}
		moveMergeIntentsBack(t, r, 60)
		from := len(g.calls)
		r.step(t)
		if got := g.merges(); len(got) != 2 {
			t.Fatalf("merges = %v; want no new call before the wait, counted from the end of the call that failed", got)
		}
		if slices.Contains(g.calls[from:], "read #2") {
			t.Fatalf("calls = %v; want no read of #2 while its wait runs", g.calls[from:])
		}
		moveMergeCallEndsBack(t, r, 16)
		later := time.Now().Add(time.Minute)
		r.b.Now = func() time.Time { return later }
		g.fail[2] = true
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{all[0], all[1], all[1]}) {
			t.Fatalf("merges = %v; want #2 called again after the first wait", got)
		}
		moveMergeCallEndsBack(t, r, 16)
		r.step(t)
		if got := g.merges(); len(got) != 3 {
			t.Fatalf("merges = %v; want the second wait to be longer than the first", got)
		}
		moveMergeCallEndsBack(t, r, 16)
		r.step(t)
		requireLanded(t, r, g, all[0], all[1], all[1], all[1], all[2], all[3])
	})
	t.Run("wait_counts_from_the_call_end", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.fail[2] = true
		r.step(t)
		moveMergeCallEndsBack(t, r, 16)
		later := time.Now().Add(time.Minute)
		r.b.Now = func() time.Time { return later }
		r.step(t)
		requireLanded(t, r, g, all[0], all[1], all[1], all[2], all[3])
	})
	t.Run("stack_call_github_did_not_act_on_called_again", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		withLandingGit(r, g, nil)
		g.notApplied = map[int]bool{3: true}
		r.step(t)
		want := []string{"merge #1 head-1", "merge-async #3 head-3"}
		if got, failure := g.merges(), landingFailure(t, r); !slices.Equal(got, want) || failure != "" {
			t.Fatalf("merges = %v, landing failure %q; want the stack's call GitHub did not act on, nothing after it, and no failed landing", got, failure)
		}
		r.step(t)
		if got := g.merges(); !slices.Equal(got, want) {
			t.Fatalf("merges = %v; want no new call before the wait", got)
		}
		moveMergeCallsBack(t, r, 16)
		r.step(t)
		r.step(t)
		requireLanded(t, r, g, "merge #1 head-1", "merge-async #3 head-3", "merge-async #3 head-3", "merge #4 head-4")
	})
	t.Run("stack_call_github_did_not_act_on_survives_a_stop_before_its_reads", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		withLandingGit(r, g, nil)
		var stop bool
		r.b.Stagings = callEndThenStop{landingStore: r.s, stop: &stop}
		g.notApplied = map[int]bool{3: true}
		r.step(t)
		r.step(t)
		want := []string{"merge #1 head-1", "merge-async #3 head-3"}
		if got, failure := g.merges(), landingFailure(t, r); !slices.Equal(got, want) || failure != "" {
			t.Fatalf("merges = %v, landing failure %q; want the stack's call, no new call before its wait, and no landing ended in doubt", got, failure)
		}
		moveMergeCallEndsBack(t, r, 16)
		stepUntilLanded(t, r, 3)
		requireLanded(t, r, g, "merge #1 head-1", "merge-async #3 head-3", "merge-async #3 head-3", "merge #4 head-4")
	})
	t.Run("unknown_answer_settled_before_next_merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		readsPulls(g)
		g.lose[2] = true
		r.step(t)
		if got := g.merges(); !slices.Equal(got, all[:2]) {
			t.Fatalf("merges = %v; want no merge after #2's call while its answer is unknown", got)
		}
		r.step(t)
		requireLanded(t, r, g, all...)
		lost := callIndex(g.calls, "merge #2 head-2", 0)
		if read, next := callIndex(g.calls, "read #2", lost), callIndex(g.calls, "merge #3 head-3", 0); read < 0 || read > next {
			t.Fatalf("calls = %v; want #2's merge read before #3's merge", g.calls)
		}
	})
	t.Run("found_merged_at_tested_head", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.lose[2] = true
		g.onMerge = func() {
			if g.applied[len(g.applied)-1] == 2 {
				g.onMerge = nil
				outsidePush(g)
			}
		}
		r.step(t)
		r.step(t)
		requireLanded(t, r, g, all...)
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(actions) != 4 || actions[1].ConfirmedAt.IsZero() || actions[1].Layers[0].Commit != g.pulls[2].mergeCommit {
			t.Fatalf("journal = %+v, %v; want #2's merge at its tested head confirmed as the bot's", actions, err)
		}
	})
	t.Run("found_merged_at_other_head", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.onMerge = func() {
			g.onMerge = nil
			g.pulls[2].head = "pushed-before-the-merge"
			g.apply(2)
		}
		r.step(t)
		requireLanded(t, r, g, all[0], all[2], all[3])
		requireDeparture(t, r, 2, mergebot.LeftNotReady, "#2 merged outside the landing, or at another head than head-2")
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || slices.ContainsFunc(actions, func(a mergebot.MergeAction) bool { return a.Layers[0].Number == 2 && !a.ConfirmedAt.IsZero() }) {
			t.Fatalf("journal = %+v, %v; want no merge of #2 counted as the bot's", actions, err)
		}
	})
	t.Run("stack_layer_on_an_old_base_leaves", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		withLandingGit(r, g, nil)
		g.stacks[2] = []int{2}
		g.baseOf = map[int]string{3: "old-head-2"}
		r.step(t)
		r.step(t)
		requireLanded(t, r, g, "merge #1 head-1", "merge-async #2 head-2", "merge #4 head-4")
		requireDeparture(t, r, 3, mergebot.LeftNotReady, "its base is old-head-2, not the tested head head-2 of #2")
	})
	t.Run("tree_difference_recorded", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.wrongTree = true
		r.step(t)
		requireLanded(t, r, g, all...)
		if !strings.Contains(r.logs.String(), "tree=another-tree") || !strings.Contains(r.logs.String(), "tested_tree=tree") {
			t.Fatalf("logs = %s; want the tree difference recorded", r.logs.String())
		}
		requireActualMainIntent(t, r, g, g.main)
	})
	t.Run("merges_follow_the_pass", func(t *testing.T) {
		r := newStagingRig(t)
		g := wireLandingGitHub(r)
		r.b.Modes[stagingRepo] = mergebot.ModeLand
		finish := useBuildTesterForLanding(t, r)
		withLandingGit(r, g, nil)
		r.step(t)
		if got := g.merges(); len(got) != 0 {
			t.Fatalf("merges = %v before the staging's result", got)
		}
		finish(r.first(t), nil)
		r.step(t)
		requireLanded(t, r, g, all...)
	})
}
