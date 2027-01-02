package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/mergestate"
)

type mergeStateGitHub struct{ asked []string }

func (g *mergeStateGitHub) MergeStates(_ context.Context, _ int64, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	out := map[mergestate.PullRequest]mergestate.Answer{}
	for _, p := range pulls {
		g.asked = append(g.asked, p.Number)
		out[p] = mergestate.Answer{PullRequest: p, State: "OPEN", Head: "head-" + p.Number, Base: "main", Mergeable: mergestate.Mergeable}
	}
	return mergestate.Read{Answers: out, Sent: true}, nil
}
