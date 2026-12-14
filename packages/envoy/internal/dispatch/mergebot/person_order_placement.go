package mergebot

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// windowHold is the admission of pull request number held at head as the window holds it: the
// window records a hold as the pull request's verdict at its head (Held, in Evaluation.Heads)
// and lists no admission for it. A person's order lifts only such a hold.
func windowHold(e mergewindow.Evaluation, number int, head string) (mergewindow.Admission, bool) {
	for _, h := range e.Heads {
		if h.Head != head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number == number && v.Kind == mergewindow.Held {
				return mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Held, Reason: v.Line}, true
			}
		}
	}
	return mergewindow.Admission{}, false
}

// liftsHold is whether order lifts admission's hold: the window holds the pull request at the
// head the order covers.
func liftsHold(e mergewindow.Evaluation, admission mergewindow.Admission, order PersonOrderPlacement) bool {
	_, held := windowHold(e, admission.Number, admission.Head)
	return admission.Kind == mergewindow.Held && order.Head == admission.Head && held
}

// heldAdmissions is e's admissions with the window's hold of each pull request an order covers
// that the list leaves out, so the order can lift it.
func heldAdmissions(e mergewindow.Evaluation, orders map[int]PersonOrderPlacement) []mergewindow.Admission {
	admissions := e.Admissions
	for _, number := range slices.Sorted(maps.Keys(orders)) {
		if slices.ContainsFunc(admissions, func(a mergewindow.Admission) bool { return a.Number == number }) {
			continue
		}
		if hold, held := windowHold(e, number, orders[number].Head); held {
			admissions = append(slices.Clip(admissions), hold)
		}
	}
	return admissions
}

// liftedAdmissions is admissions with each hold a person's order lifts at the pull request's
// current head set free, so Order ranks the lifted pull request by its own delivery rank among
// the free ones, also where its holder is not on the list.
func liftedAdmissions(e mergewindow.Evaluation, admissions []mergewindow.Admission, orders map[int]PersonOrderPlacement, prs map[int]mergewindow.PullRequest) []mergewindow.Admission {
	lifted := slices.Clone(admissions)
	for i, a := range lifted {
		if order, ok := orders[a.Number]; ok && prs[a.Number].Head == order.Head && liftsHold(e, a, order) {
			lifted[i].Kind = mergewindow.Free
		}
	}
	return lifted
}

// memberAdmission is the window's admission of pull request number at head, or the window's hold
// of it there, which a person's order may lift (personOrderAdmission).
func memberAdmission(e mergewindow.Evaluation, number int, head string) (mergewindow.Admission, bool) {
	if i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number && a.Head == head }); i >= 0 {
		return e.Admissions[i], true
	}
	return windowHold(e, number, head)
}

func placePersonOrders(in Input, ordered []mergewindow.Admission, prs map[int]mergewindow.PullRequest) []mergewindow.Admission {
	eligible := make(map[int]PersonOrderPlacement, len(in.PersonOrders))
	for _, a := range ordered {
		order, ok := in.PersonOrders[a.Number]
		pr, found := prs[a.Number]
		if !ok || !found || order.Head != pr.Head || a.Head != pr.Head || (a.Kind != mergewindow.Free && !liftsHold(in.Evaluation, a, order)) || slices.Contains(in.Excluded[pr.Number], pr.Head) {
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
