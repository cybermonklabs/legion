package githubfake_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

type graphQLRef struct {
	Name   string `json:"name"`
	Target struct {
		OID string `json:"oid"`
	} `json:"target"`
}

type graphQLParents struct {
	TotalCount int `json:"totalCount"`
	Nodes      []struct {
		OID string `json:"oid"`
	} `json:"nodes"`
}

func (p graphQLParents) oids() []string {
	oids := []string{}
	for _, node := range p.Nodes {
		oids = append(oids, node.OID)
	}
	return oids
}

// GraphQL answers the fields the readiness sweep reads from a told history, as GitHub does: the
// repository's default branch by its own name and tip; a pull request's base as the branch the
// history names for it, or the default branch where it names none, at that branch's tip; an open
// pull request's test merge commit with its base's tip as its first parent and its head as its
// second, both following a move of the base; and a commit's parents as the history holds them,
// none for a root.
func TestAToldHistoryAnswersTheReadinessFieldsFromIt(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	root := b.add("root")
	b.add("a", "root")
	b.add("t", "a")
	b.add("s1", "a")
	merge := b.add("merge s1", "t", "s1")
	release := b.add("r", "root")
	moved := b.add("r2", "r")
	p1 := b.add("p1", "r")
	q1 := b.add("q1", "a")
	intoRelease := githubfake.Pull{Number: 7, Title: "WID-7: change", Author: "bob", HeadRef: "wid-7", BaseRef: "release", Commits: []string{p1}, State: "open"}
	intoDefault := githubfake.Pull{Number: 8, Title: "WID-8: change", Author: "eve", HeadRef: "wid-8", Commits: []string{q1}, State: "open"}
	history := githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "trunk", Commits: b.commits,
		Branches: map[string]string{"trunk": merge, "release": release}, Pulls: []githubfake.Pull{intoRelease, intoDefault},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, history)
	token := mint(t, base, "acme/widgets")

	defaultBranch := graphQLData[struct {
		Repository struct {
			DefaultBranchRef graphQLRef `json:"defaultBranchRef"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { defaultBranchRef { name target { oid } } } }`).Repository.DefaultBranchRef
	if want := history.Branches[history.DefaultBranch]; defaultBranch.Name != history.DefaultBranch || defaultBranch.Target.OID != want {
		t.Errorf("GraphQL's defaultBranchRef is %s at %s; want %s at %s", defaultBranch.Name, defaultBranch.Target.OID, history.DefaultBranch, want)
	}

	type pullBase struct {
		BaseRef              graphQLRef `json:"baseRef"`
		PotentialMergeCommit struct {
			OID     string         `json:"oid"`
			Parents graphQLParents `json:"parents"`
		} `json:"potentialMergeCommit"`
	}
	readPull := func(number int) pullBase {
		t.Helper()
		return graphQLData[struct {
			Repository struct {
				PullRequest pullBase `json:"pullRequest"`
			} `json:"repository"`
		}](t, base, token, `{ repository(owner: "acme", name: "widgets") { pullRequest(number: `+strconv.Itoa(number)+
			`) { baseRef { name target { oid } } potentialMergeCommit { oid parents(first: 2) { nodes { oid } } } } } }`).Repository.PullRequest
	}
	checkPull := func(when string, told githubfake.Pull, baseName, baseTip string) {
		t.Helper()
		got := readPull(told.Number)
		if got.BaseRef.Name != baseName || got.BaseRef.Target.OID != baseTip {
			t.Errorf("%s GraphQL answered #%d's baseRef as %s at %s; want %s at %s", when, told.Number, got.BaseRef.Name, got.BaseRef.Target.OID, baseName, baseTip)
		}
		head := told.Commits[len(told.Commits)-1]
		if parents := got.PotentialMergeCommit.Parents.oids(); !slices.Equal(parents, []string{baseTip, head}) {
			t.Errorf("%s GraphQL answered #%d's potentialMergeCommit %s with the parents %v; want [%s %s], %s's tip and the head",
				when, told.Number, got.PotentialMergeCommit.OID, parents, baseTip, head, baseName)
		}
	}
	checkPull("before any move", intoRelease, intoRelease.BaseRef, history.Branches[intoRelease.BaseRef])
	checkPull("before any move", intoDefault, history.DefaultBranch, history.Branches[history.DefaultBranch])
	tellMove(t, base, githubfake.Move{Repository: "acme/widgets", Branch: intoRelease.BaseRef, Tip: moved})
	checkPull("after release moved", intoRelease, intoRelease.BaseRef, moved)

	for _, sha := range []string{merge, p1, root} {
		got := graphQLData[struct {
			Repository struct {
				Object struct {
					OID     string         `json:"oid"`
					Parents graphQLParents `json:"parents"`
				} `json:"object"`
			} `json:"repository"`
		}](t, base, token, `{ repository(owner: "acme", name: "widgets") { object(oid: "`+sha+`") { ... on Commit { oid parents(first: 5) { totalCount nodes { oid } } } } } }`).Repository.Object
		want := b.commit(sha).Parents
		if parents := got.Parents.oids(); !slices.Equal(parents, want) || got.Parents.TotalCount != len(want) {
			t.Errorf("GraphQL answered the parents of %s as %v (totalCount %d); want %v, as the history holds them", sha[:7], parents, got.Parents.TotalCount, want)
		}
	}
}
