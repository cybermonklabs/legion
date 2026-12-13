package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func placePersonOrders(in Input, ordered []mergewindow.Admission, prs map[int]mergewindow.PullRequest) []mergewindow.Admission {
	eligible := make(map[int]PersonOrderPlacement, len(in.PersonOrders))
	for _, a := range ordered {
		order, ok := in.PersonOrders[a.Number]
		pr, found := prs[a.Number]
		if !ok || !found || order.Head != pr.Head || a.Head != pr.Head || (a.Kind != mergewindow.Held && a.Kind != mergewindow.Free) || slices.Contains(in.Excluded[pr.Number], pr.Head) {
			continue
		}
		a.Kind = mergewindow.Free
		if Ready(in.Repo, pr, a, in.Results[a.Number], in.Snapshot.RequiredChecks, in.Snapshot.DefaultBranch, in.Snapshot.ApprovalCheck).Ready {
			eligible[a.Number] = order
		}
	}
	ordered = slices.Clone(ordered)
	first := 0
	for i := range ordered {
		if order, ok := eligible[ordered[i].Number]; ok && order.Next {
			entry := ordered[i]
			copy(ordered[first+1:i+1], ordered[first:i])
			ordered[first] = entry
			first++
		}
	}
	for _, head := range in.Evaluation.Heads {
		for _, verdict := range head.PullRequests {
			order, ok := eligible[verdict.Number]
			if !ok || order.Next {
				continue
			}
			at := slices.IndexFunc(ordered, func(a mergewindow.Admission) bool { return a.Number == verdict.Number })
			if at < 0 {
				continue
			}
			before := at
			for _, holder := range verdict.Holders {
				i := slices.IndexFunc(ordered, func(a mergewindow.Admission) bool { return a.Number == holder.Number })
				if i >= first && i < before {
					before = i
				}
			}
			if before < at {
				entry := ordered[at]
				copy(ordered[before+1:at+1], ordered[before:at])
				ordered[before] = entry
			}
		}
	}
	return ordered
}
