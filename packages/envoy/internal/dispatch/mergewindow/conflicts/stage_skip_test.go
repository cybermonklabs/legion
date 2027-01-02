package conflicts_test

import (
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type stageSkipRig struct {
	o      *mergewindowtest.Origin
	work   string
	base   string
	client *conflicts.Client
}

func newStageSkipRig(t *testing.T) *stageSkipRig {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base := o.Commit(t, work, o.SHA("main"), "staging base", map[string]string{"a.txt": "one\ntwo\nthree\n"})
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(server.Close)
	return &stageSkipRig{o: o, work: work, base: base, client: conflicts.NewClient(server.URL, server.Client())}
}

func (r *stageSkipRig) stage(t *testing.T, members ...conflicts.StageMember) conflicts.StageAnswer {
	t.Helper()
	answer, err := r.client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: r.base, Members: members})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// A member whose change does not merge onto the commit before it is left out of the staging
// commit, with each stack layer above it, and the members after them still go in: the staging
// commit is the one that the members which merge build alone. The answer names each member that
// did not merge, with its files, and keeps the first of them in Conflict, which a bot of the
// release before reads as the end of its staging.
func TestStageLeavesOutAMemberThatDoesNotMergeWithTheLayersAboveIt(t *testing.T) {
	r := newStageSkipRig(t)
	first := conflicts.StageMember{Number: 1, Head: r.o.Commit(t, r.work, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})}
	clash := conflicts.StageMember{Number: 2, Head: r.o.Commit(t, r.work, r.base, "member that conflicts with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})}
	upper := conflicts.StageMember{Number: 3, Below: clash.Head, Head: r.o.Commit(t, r.work, clash.Head, "layer above the conflicting member", map[string]string{"upper.txt": "upper\n"})}
	last := conflicts.StageMember{Number: 4, Head: r.o.Commit(t, r.work, r.base, "last member", map[string]string{"b.txt": "last\n"})}

	rest := r.stage(t, first, last)
	if rest.Conflict != nil || len(rest.Conflicts) != 0 || len(rest.Commits) != 2 || rest.SHA != rest.Commits[1] || rest.Tree == "" {
		t.Fatalf("control: the members that merge, staged alone = %+v", rest)
	}

	got := r.stage(t, first, clash, upper, last)
	want := conflicts.StageConflict{Number: 2, Files: []string{"a.txt"}, FileCount: 1}
	if len(got.Conflicts) != 1 || !reflect.DeepEqual(got.Conflicts[0], want) || got.Conflict == nil || !reflect.DeepEqual(*got.Conflict, want) {
		t.Fatalf("conflicts = %+v, first conflict = %+v; want only %+v in both", got.Conflicts, got.Conflict, want)
	}
	if got.SHA != rest.SHA || got.Tree != rest.Tree || !slices.Equal(got.Commits, rest.Commits) {
		t.Fatalf("staging = %s at tree %s with commits %v; want the staging of #1 and #4 alone, %s at tree %s with commits %v",
			got.SHA, got.Tree, got.Commits, rest.SHA, rest.Tree, rest.Commits)
	}
}

// A staging where no member merges builds no commit: each member that did not merge is named,
// and a stack layer above one is left out with it.
func TestStageWhereNoMemberMergesBuildsNoCommit(t *testing.T) {
	r := newStageSkipRig(t)
	clash := conflicts.StageMember{Number: 1, Head: r.o.Commit(t, r.work, r.o.SHA("main"), "member that conflicts with the base", map[string]string{"a.txt": "uno\n"})}
	upper := conflicts.StageMember{Number: 2, Below: clash.Head, Head: r.o.Commit(t, r.work, clash.Head, "layer above it", map[string]string{"upper.txt": "upper\n"})}
	got := r.stage(t, clash, upper)
	want := conflicts.StageConflict{Number: 1, Files: []string{"a.txt"}, FileCount: 1}
	if len(got.Conflicts) != 1 || !reflect.DeepEqual(got.Conflicts[0], want) || got.Conflict == nil || !reflect.DeepEqual(*got.Conflict, want) ||
		len(got.Commits) != 0 || got.SHA != "" || got.Tree != "" {
		t.Fatalf("staging where no member merges = %+v; want only %+v named, and no commit", got, want)
	}
}

// A push carries the members whose commit the bot recorded. Where one of them no longer merges, the
// commit is not the one the bot asked for, so the worker pushes nothing and answers that the
// staging changed, even where the commit of the others is the expected one.
func TestStagePushesNothingWhereAMemberDoesNotMerge(t *testing.T) {
	r := newStageSkipRig(t)
	first := conflicts.StageMember{Number: 1, Head: r.o.Commit(t, r.work, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})}
	clash := conflicts.StageMember{Number: 2, Head: r.o.Commit(t, r.work, r.base, "member that conflicts with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})}
	stale := conflicts.StageMember{Number: 3, Below: first.Head, Head: r.o.Commit(t, r.work, r.base, "stale layer", map[string]string{"stale.txt": "stale\n"})}
	if _, err := r.client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: r.base, Members: []conflicts.StageMember{first, stale}}); err == nil {
		t.Fatal("control: the stale layer without an earlier conflict succeeded")
	}
	rest := r.stage(t, first)
	if rest.SHA == "" || rest.Conflict != nil {
		t.Fatalf("control: the first member alone = %+v", rest)
	}
	got, err := r.client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: r.base, Members: []conflicts.StageMember{first, clash, stale},
		Push: true, Ref: stagingRef, ExpectSHA: rest.SHA})
	if err != nil {
		t.Fatal(err)
	}
	if got.Pushed || !got.Changed || got.Conflict == nil || got.Conflict.Number != 2 {
		t.Fatalf("push with a member that does not merge = %+v; want no push, a changed staging and #2 named", got)
	}
	if refs := r.o.Git(t, r.work, "ls-remote", "--heads", "origin", "automation/merge-bot/*"); refs != "" {
		t.Fatalf("the worker pushed %s", refs)
	}
}
