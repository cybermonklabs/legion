package githubfake_test

import (
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// A merge group of a told pull request makes the commit GitHub's merge queue tests it with: its
// first parent the tip of the pull request's base at the call and its second the pull request's
// head, held as the queue's branch gh-readonly-queue/<base>/pr-<number>-<base's tip>, its refs and
// shas named as a merge_group delivery names them. It moves no branch and adds no move; asked after
// the base moved, it is made on the new tip; asked again on the same tip, it is the same commit. A
// merge group of a repository the fake holds no history of, of a pull request the history does
// not hold, or on a branch that is not the pull request's base, is refused, as is another method.
func TestAMergeGroupIsMadeOnItsBasesTip(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	a := b.add("a", "root")
	release := b.add("r", "root")
	moved := b.add("r2", "r")
	p1 := b.add("p1", "r")
	q1 := b.add("q1", "a")
	intoRelease := githubfake.Pull{Number: 7, Title: "WID-7: change", Author: "bob", HeadRef: "wid-7", BaseRef: "release", Commits: []string{p1}, State: "open"}
	intoDefault := githubfake.Pull{Number: 8, Title: "WID-8: change", Author: "eve", HeadRef: "wid-8", Commits: []string{q1}, State: "open"}
	history := githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "trunk", Commits: b.commits,
		Branches: map[string]string{"trunk": a, "release": release}, Pulls: []githubfake.Pull{intoRelease, intoDefault},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, history)
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	moves := func() []githubfake.MoveRecord {
		t.Helper()
		_, body := call(t, http.MethodGet, base+githubfake.MovesPath, "", nil, nil)
		return decode[[]githubfake.MoveRecord](t, body)
	}
	ask := func(group githubfake.MergeGroup) githubfake.MergeGroupCommit {
		t.Helper()
		response, body := call(t, http.MethodPost, base+githubfake.MergeGroupsPath, "", group, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("POST %s %+v answered %d %s; want 200", githubfake.MergeGroupsPath, group, response.StatusCode, body)
		}
		return decode[githubfake.MergeGroupCommit](t, body)
	}
	check := func(when string, told githubfake.Pull, baseName, baseTip string, got githubfake.MergeGroupCommit) {
		t.Helper()
		queue := "gh-readonly-queue/" + baseName + "/pr-" + strconv.Itoa(told.Number) + "-" + baseTip
		if got.BaseSHA != baseTip || got.BaseRef != "refs/heads/"+baseName || got.HeadRef != "refs/heads/"+queue || !wholeSHA.MatchString(got.HeadSHA) {
			t.Errorf("%s the merge group of #%d answered %+v; want base %s at %s and the head ref refs/heads/%s", when, told.Number, got, baseName, baseTip, queue)
		}
		head := told.Commits[len(told.Commits)-1]
		if commit, err := client.GitCommit(t.Context(), token, "acme", "widgets", got.HeadSHA); err != nil || !slices.Equal(commit.Parents, []string{baseTip, head}) {
			t.Errorf("%s the server read the merge group commit of #%d as %+v, %v; want the parents [%s %s], %s's tip and the head", when, told.Number, commit, err, baseTip, head, baseName)
		}
		_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/git/ref/heads/"+queue, token, nil, nil)
		if ref := decode[struct {
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}](t, body); ref.Object.SHA != got.HeadSHA {
			t.Errorf("%s the queue's branch %s is at %s; want the merge group commit %s", when, queue, ref.Object.SHA, got.HeadSHA)
		}
		if tip := branchSHA(t, base, token, "acme/widgets", baseName); tip != baseTip {
			t.Errorf("%s %s is at %s; want it unmoved at %s", when, baseName, tip, baseTip)
		}
	}

	first := ask(githubfake.MergeGroup{Repository: "acme/widgets", Base: intoRelease.BaseRef, Number: intoRelease.Number})
	check("before any move", intoRelease, intoRelease.BaseRef, release, first)
	if again := ask(githubfake.MergeGroup{Repository: "acme/widgets", Base: intoRelease.BaseRef, Number: intoRelease.Number}); again != first {
		t.Errorf("a second merge group of #%d on the same tip answered %+v; want %+v", intoRelease.Number, again, first)
	}
	onDefault := ask(githubfake.MergeGroup{Repository: "acme/widgets", Base: history.DefaultBranch, Number: intoDefault.Number})
	check("before any move", intoDefault, history.DefaultBranch, a, onDefault)
	if got := moves(); len(got) != 0 {
		t.Errorf("after the merge groups the fake lists the moves %+v; want none", got)
	}
	tellMove(t, base, githubfake.Move{Repository: "acme/widgets", Branch: intoRelease.BaseRef, Tip: moved})
	afterMove := ask(githubfake.MergeGroup{Repository: "acme/widgets", Base: intoRelease.BaseRef, Number: intoRelease.Number})
	check("after release moved", intoRelease, intoRelease.BaseRef, moved, afterMove)
	if afterMove.HeadSHA == first.HeadSHA {
		t.Errorf("the merge group of #%d after release moved is %s, the commit made on the old tip", intoRelease.Number, afterMove.HeadSHA)
	}
	if got := moves(); len(got) != 1 || got[0].Tip != moved {
		t.Errorf("after one move and the merge groups the fake lists the moves %+v; want the one move to %s", got, moved)
	}

	for _, refused := range []any{
		githubfake.MergeGroup{Repository: "acme/gadgets", Base: "main", Number: intoRelease.Number},
		githubfake.MergeGroup{Repository: "acme/widgets", Base: history.DefaultBranch, Number: 99},
		githubfake.MergeGroup{Repository: "acme/widgets", Base: history.DefaultBranch, Number: intoRelease.Number},
		githubfake.MergeGroup{Repository: "acme/widgets", Number: intoRelease.Number},
		map[string]any{"repo": "acme/widgets", "base": intoRelease.BaseRef, "number": intoRelease.Number, "head": p1},
	} {
		if response, body := call(t, http.MethodPost, base+githubfake.MergeGroupsPath, "", refused, nil); response.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s %+v answered %d %s; want 400", githubfake.MergeGroupsPath, refused, response.StatusCode, body)
		}
	}
	if response, body := call(t, http.MethodGet, base+githubfake.MergeGroupsPath, "", nil, nil); response.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET %s answered %d %s; want 405", githubfake.MergeGroupsPath, response.StatusCode, body)
	}
}
