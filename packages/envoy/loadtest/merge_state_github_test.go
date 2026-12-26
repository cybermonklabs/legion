package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/mergestate"
)

type mergeStateGitHub struct{ asked []string }

func (g *mergeStateGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	out := map[string]mergestate.Answer{}
	for _, n := range numbers {
		g.asked = append(g.asked, n)
		out[n] = mergestate.Answer{PullRequest: mergestate.PullRequest{Owner: owner, Repo: repo, Number: n},
			State: "OPEN", Head: "head-" + n, Base: "main", Mergeable: mergestate.Mergeable}
	}
	return out, nil
}
