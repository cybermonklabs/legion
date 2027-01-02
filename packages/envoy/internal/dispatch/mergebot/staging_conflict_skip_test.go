package mergebot_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const conflictSkipRepo = "o/r"

type conflictSkipRig struct {
	*stagingRig
	o      *mergewindowtest.Origin
	work   string
	base   string
	worker *conflicts.Client
}

func newConflictSkipRig(t *testing.T) *conflictSkipRig {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base := o.Commit(t, work, o.SHA("main"), "staging base", map[string]string{"a.txt": "one\ntwo\nthree\n"})
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(server.Close)
	r := &conflictSkipRig{stagingRig: newStagingRig(t), o: o, work: work, base: base, worker: conflicts.NewClient(server.URL, server.Client())}
	r.b.Modes = mergebot.Modes{conflictSkipRepo: mergebot.ModeStage}
	r.b.Builder = r.worker
	r.g.noRuns = true
	return r
}

func (r *conflictSkipRig) member(t *testing.T, number int, parent, message string, files map[string]string) mergebot.Member {
	t.Helper()
	return mergebot.Member{Number: number, Head: r.o.Commit(t, r.work, parent, message, files)}
}

func (r *conflictSkipRig) stageAlone(t *testing.T, members ...mergebot.Member) conflicts.StageAnswer {
	t.Helper()
	req := conflicts.StageRequest{Repo: conflictSkipRepo, Base: r.base}
	for _, m := range members {
		below := ""
		if m.Lower != 0 {
			i := slices.IndexFunc(members, func(l mergebot.Member) bool { return l.Number == m.Lower })
			below = members[i].Head
		}
		req.Members = append(req.Members, conflicts.StageMember{Number: m.Number, Head: m.Head, Below: below})
	}
	answer, err := r.worker.Stage(t.Context(), req)
	if err != nil || answer.Conflict != nil || answer.SHA == "" {
		t.Fatalf("control: the staging of %+v alone = %+v, %v", members, answer, err)
	}
	return answer
}

func (r *conflictSkipRig) stage(t *testing.T, members ...mergebot.Member) {
	t.Helper()
	r.group.Repo, r.group.BaseSHA, r.group.Members = conflictSkipRepo, r.base, members
	r.recordGroup(t)
	r.step(t)
}

func (r *conflictSkipRig) stagings(t *testing.T) []mergebot.Staging {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	all, err := r.s.DayStagings(t.Context(), conflictSkipRepo, now)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

type conflictSkipLeft struct {
	Number       int
	Head, Reason string
	Test         string
}

func (r *conflictSkipRig) left(t *testing.T) []conflictSkipLeft {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select number,head,reason,test,files,named_pull_requests from merge_bot_staging_left where repo=$1 order by number`, conflictSkipRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []conflictSkipLeft
	for rows.Next() {
		var l mergebot.StagingLeft
		if err := rows.Scan(&l.Number, &l.Head, &l.Reason, &l.Test, &l.Files, &l.Named); err != nil {
			t.Fatal(err)
		}
		out = append(out, conflictSkipLeft{Number: l.Number, Head: l.Head, Reason: l.Reason, Test: l.Evidence()})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *conflictSkipRig) requireRest(t *testing.T, want []mergebot.Member, alone conflicts.StageAnswer) {
	t.Helper()
	all := r.stagings(t)
	if len(all) != 1 || all[0].Verdict != "" || !all[0].EndedAt.IsZero() {
		t.Fatalf("stagings = %+v; want one staging, still in flight; %s", all, r.logs.String())
	}
	s := all[0]
	if !slices.EqualFunc(s.Members, want, func(a, b mergebot.Member) bool { return a.Number == b.Number && a.Head == b.Head }) {
		t.Fatalf("staging members = %+v; want %+v", s.Members, want)
	}
	if s.SHA != alone.SHA || s.Tree != alone.Tree || !slices.Equal(s.Commits, alone.Commits) {
		t.Fatalf("staging commit %s at tree %s with commits %v; want the staging of the rest alone, %s at tree %s with commits %v",
			s.SHA, s.Tree, s.Commits, alone.SHA, alone.Tree, alone.Commits)
	}
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() {
		t.Fatalf("staging pushes = %+v; want its first push sent; %s", s.Pushes, r.logs.String())
	}
	if got := r.o.Git(t, r.work, "ls-remote", "origin", "refs/heads/"+s.Pushes[0].Ref); got != alone.SHA+"\trefs/heads/"+s.Pushes[0].Ref {
		t.Fatalf("origin ref %s = %q, want %s", s.Pushes[0].Ref, got, alone.SHA)
	}
}

// Two members of one staging conflict with each other. The later one leaves with the conflict and
// its files, the staging commit is built from the other members, and the staging goes on to its
// push and takes the run on its ref: one conflict no longer ends the staging of the whole group.
func TestMergeBotStagingAConflictingMemberLeavesAndTheRestRun(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	clash := r.member(t, 2, r.base, "second member, in conflict with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	third := r.member(t, 3, r.base, "third member", map[string]string{"b.txt": "third\n"})
	alone := r.stageAlone(t, first, third)

	r.stage(t, first, clash, third)

	r.requireRest(t, []mergebot.Member{first, third}, alone)
	if got, want := r.left(t), []conflictSkipLeft{{2, clash.Head, mergebot.LeftConflict, "a.txt"}}; !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
	ref := r.stagings(t)[0].Pushes[0].Ref
	r.g.noRuns = false
	r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1}, Branch: ref}}
	r.step(t)
	s := r.stagings(t)[0]
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || len(s.Members) != 2 || s.SHA != alone.SHA {
		t.Fatalf("staging = %+v; want the run on %s taken for the commit of the rest; %s", s, ref, r.logs.String())
	}
}

// A stack layer above a member that does not merge leaves with it, and the members outside the
// stack still run.
func TestMergeBotStagingALayerAboveAConflictingMemberLeavesWithIt(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	lower := r.member(t, 2, r.base, "lower layer", map[string]string{"lower.txt": "lower\n"})
	clash := r.member(t, 3, lower.Head, "second layer, in conflict with the first member", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	clash.Lower = lower.Number
	upper := r.member(t, 4, clash.Head, "third layer", map[string]string{"upper.txt": "upper\n"})
	upper.Lower = clash.Number
	top := r.member(t, 5, upper.Head, "fourth layer", map[string]string{"top.txt": "top\n"})
	top.Lower = upper.Number
	last := r.member(t, 6, r.base, "last member", map[string]string{"b.txt": "last\n"})
	alone := r.stageAlone(t, first, lower, last)

	r.stage(t, first, lower, clash, upper, top, last)

	r.requireRest(t, []mergebot.Member{first, lower, last}, alone)
	want := []conflictSkipLeft{{3, clash.Head, mergebot.LeftConflict, "a.txt"}, {4, upper.Head, mergebot.LeftLayerBelow, "#3"}, {5, top.Head, mergebot.LeftLayerBelow, "#4"}}
	if got := r.left(t); !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
}

func TestMergeBotStagingDistinguishesTwoPullRequestsAtTheSameHead(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	clash := r.member(t, 2, r.base, "conflict", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	skipped := r.member(t, 3, clash.Head, "undo the conflicting change and add a file", map[string]string{"a.txt": "one\ntwo\nthree\n", "b.txt": "added\n"})
	skipped.Lower = clash.Number
	independent := mergebot.Member{Number: 4, Head: skipped.Head}
	upper := r.member(t, 5, independent.Head, "layer of the independent pull request", map[string]string{"upper.txt": "upper\n"})
	upper.Lower = independent.Number
	alone := r.stageAlone(t, first, independent, upper)

	r.stage(t, first, clash, skipped, independent, upper)

	r.requireRest(t, []mergebot.Member{first, independent, upper}, alone)
	want := []conflictSkipLeft{{2, clash.Head, mergebot.LeftConflict, "a.txt"}, {3, skipped.Head, mergebot.LeftLayerBelow, "#2"}}
	if got := r.left(t); !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
}

// The staging ends in conflict only where no member merges.
func TestMergeBotStagingEndsInConflictOnlyWhereNoMemberMerges(t *testing.T) {
	r := newConflictSkipRig(t)
	clash := r.member(t, 1, r.o.SHA("main"), "member in conflict with the base", map[string]string{"a.txt": "uno\n"})
	upper := r.member(t, 2, clash.Head, "layer above it", map[string]string{"upper.txt": "upper\n"})
	upper.Lower = clash.Number

	r.stage(t, clash, upper)

	all := r.stagings(t)
	if len(all) != 1 || all[0].Verdict != mergebot.StagingConflict || all[0].SHA != "" || len(all[0].Pushes) != 0 {
		t.Fatalf("stagings = %+v; want one staging that ended in conflict with no commit; %s", all, r.logs.String())
	}
	want := []conflictSkipLeft{{1, clash.Head, mergebot.LeftConflict, "a.txt"}, {2, upper.Head, mergebot.LeftLayerBelow, "#1"}}
	if got := r.left(t); !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
}

type oldWorkerPushConflict struct{ mergebot.StagingBuilder }

func (w oldWorkerPushConflict) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if req.Push {
		return conflicts.StageAnswer{Conflict: &conflicts.StageConflict{Number: req.Members[0].Number, Files: []string{"a.txt"}, FileCount: 1}}, nil
	}
	return w.StagingBuilder.Stage(ctx, req)
}

func TestMergeBotStagingEndsBuildChangedOnOldWorkerPushConflict(t *testing.T) {
	r := newConflictSkipRig(t)
	member := r.member(t, 1, r.base, "member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	r.b.Builder = oldWorkerPushConflict{StagingBuilder: r.worker}

	r.stage(t, member)

	all := r.stagings(t)
	if len(all) != 1 || all[0].Verdict != mergebot.StagingBuildChanged || len(all[0].Pushes) != 1 || !all[0].Pushes[0].SentAt.IsZero() {
		t.Fatalf("stagings = %+v; want one ended with build_changed and an unsent push; %s", all, r.logs.String())
	}
	if got := r.left(t); len(got) != 0 {
		t.Fatalf("push conflict wrote departures %+v", got)
	}
}

func TestMergeBotRebuildsPartialStagingAfterStoppingBeforeRecord(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	clash := r.member(t, 2, r.base, "conflict", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	last := r.member(t, 3, r.base, "last", map[string]string{"last.txt": "last\n"})
	stop := &stagingStop{at: "after_build_answer"}
	r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: stop}

	r.stage(t, first, clash, last)

	before := r.stagings(t)
	if !stop.hit || len(before) != 1 || before[0].SHA != "" || len(before[0].Members) != 3 || len(r.left(t)) != 0 {
		t.Fatalf("interrupted staging = %+v, stop hit = %t; want all members and no recorded build or departures", before, stop.hit)
	}
	r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.worker,
		Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log, Rules: r.b.Rules}
	r.step(t)

	r.requireRest(t, []mergebot.Member{first, last}, r.stageAlone(t, first, last))
	if got, want := r.left(t), []conflictSkipLeft{{2, clash.Head, mergebot.LeftConflict, "a.txt"}}; !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
}
