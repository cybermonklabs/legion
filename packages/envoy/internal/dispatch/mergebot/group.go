package mergebot

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type PersonOrderPlacement struct {
	Head string
	Next bool
	Link string
}

// Input is one pass of the merge window that judged a repository, as the bot reads it. It holds
// every fact the group is decided from, so Build reads no database and no GitHub and asks no
// clock: the caller, which runs inside the window's lease right after the window evaluates
// (mergewindow.Evaluator.OnEvaluation), fills it.
//
// Repo is the repository, ID the group's own id, a UUIDv7 the caller mints, Now the time of the
// pass (Group.PassAt) and Mode the bot's configured mode for the repository. Snapshot and
// Evaluation are the window's own: the snapshot the pass judged, which carries the base the group
// is built on, the repository's required checks and each pull request's facts, and the evaluation
// it gave, which carries the admission list and each head's verdict. Results are the issue's
// owner-acceptance and before_merge facts, by pull request number; one the map does not hold
// was not read, and the bot takes no such pull request. Size is the repository's configured
// maximum group size N for this pass, and QueueSettings the merge_queue rule's two settings as
// the window's last complete read of the repository's rules recorded them.
type Input struct {
	Repo          string
	ID            uuid.UUID
	Now           time.Time
	Mode          string
	Snapshot      mergewindow.Snapshot
	Evaluation    mergewindow.Evaluation
	Results       map[int]IssueResults
	Size          int
	PersonOrders  map[int]PersonOrderPlacement
	Excluded      map[int][]string // number -> excluded heads
	QueueSettings QueueSettings
}

// Build is the group the bot would build at this pass: the first ready pull requests of the
// window's admission list that fit its room, in the order the group applies them (Order), each
// ready by every required fact at its current head (Ready). The room is the smallest of Size, the
// configured maximum N, and the merge_queue rule's two settings (QueueSettings), since GitHub
// builds and merges no more entries at once than either allows; N is the bot's own and never
// changes with them. While either setting is unread the room is none, so no stale larger group
// stays the latest. Every other pull request of the admission list has one row in LeftOut, in
// judgement order, with its rank and the code of the one fact that keeps it out: Ready's code,
// LeftOutLeftStaging for an excluded head, LeftOutBeyondSize for a ready one past the room,
// LeftOutFactNotRead with LeftOutFactQueueSettings for a ready one while a setting is unread, and
// LeftOutWaitsForLayer for a layer of a stack whose lower layer the group does not hold.
//
// A layer of a stack is one whose base branch is not the default branch: its change is made on
// the head branch of the layer below it, and the group applies one squash commit for each pull
// request on the default branch, so it holds a layer only right after the layer below it. A ready
// layer whose lower layer is on the admission list and not judged yet has that layer judged first,
// at its own place, as the window's order lends a ready upper layer's rank to the layers below it
// (mergewindow, lend); the layer then goes in only if the group holds the lower one, and otherwise
// waits for it (LeftOutWaitsForLayer, the lower layer in Behind). The lower layer is the one pull
// request whose head branch is the layer's base branch, as the window walks a stack
// (mergewindow, walk); a layer whose base branch no one pull request of the snapshot heads is
// left out with its stack not read (LeftOutFactStack).
//
// The group is a decision, not an action: in ModePrint the caller records it and does nothing
// else, and no part of this answers for GitHub.
func Build(in Input) Group {
	size := in.Size
	group := Group{Repo: in.Repo, ID: in.ID, PassAt: in.Now, Judgement: in.Evaluation.Judgement, BaseSHA: in.Snapshot.BaseSHA,
		Size: size, Mode: in.Mode}
	prs := make(map[int]mergewindow.PullRequest, len(in.Snapshot.PullRequests))
	for _, p := range in.Snapshot.PullRequests {
		prs[p.Number] = p
	}
	byHeadRef := headRefs(in.Snapshot.PullRequests)
	admissions := in.Evaluation.Admissions
	if in.Mode == ModeLand {
		admissions = liftedAdmissions(in.Evaluation, heldAdmissions(in.Evaluation, in.PersonOrders), in.PersonOrders, prs)
	}
	ordered := Order(admissions, in.Snapshot.PullRequests)
	if in.Mode == ModeLand {
		ordered = placePersonOrders(in, ordered, prs)
	}
	admitted := make(map[int]mergewindow.Admission, len(ordered))
	for _, a := range ordered {
		admitted[a.Number] = a
	}
	lowers := lowerLayers(in.Evaluation)
	judged := make(map[int]bool, len(ordered))
	room := in.QueueSettings.room(size)
	member := make(map[int]bool, min(room, len(ordered)))
	var judge func(admission mergewindow.Admission)
	judge = func(admission mergewindow.Admission) {
		if judged[admission.Number] {
			return
		}
		judged[admission.Number] = true
		pr, held := prs[admission.Number]
		left := func(out LeftOut) {
			out.Number, out.Head, out.Rank = admission.Number, pr.Head, pr.Rank
			group.LeftOut = append(group.LeftOut, out)
		}
		if !held {
			left(LeftOut{Reason: LeftOutNotJudged})
			return
		}
		if in.Mode == ModeLand && in.Snapshot.DefaultBranch != "" && pr.BaseRef != in.Snapshot.DefaultBranch {
			left(LeftOut{Reason: LeftOutStackedWaitsForRetarget})
			return
		}
		if in.Mode == ModeLand {
			if order, ok := in.PersonOrders[admission.Number]; ok && order.Head == pr.Head && liftsHold(in.Evaluation, admission, order) {
				admission.Kind = mergewindow.Free
			}
		}
		readiness := Ready(pr, admission, in.Results[admission.Number], in.Snapshot.RequiredChecks, in.Snapshot.DefaultBranch, in.Snapshot.ApprovalCheck)
		if !readiness.Ready {
			out := LeftOut{Reason: readiness.Reason, Check: readiness.Check, Fact: readiness.Fact}
			if out.Reason == LeftOutWaitsForLayer {
				out.Behind = lowers[admission.Number]
			}
			left(out)
			return
		}
		if slices.Contains(in.Excluded[pr.Number], pr.Head) {
			left(LeftOut{Reason: LeftOutLeftStaging})
			return
		}
		var lower int
		if pr.BaseRef != in.Snapshot.DefaultBranch {
			var found bool
			lower, found = byHeadRef[pr.BaseRef]
			if !found {
				left(LeftOut{Reason: LeftOutFactNotRead, Fact: LeftOutFactStack})
				return
			}
			if a, ok := admitted[lower]; ok {
				judge(a)
			}
			if !member[lower] {
				left(LeftOut{Reason: LeftOutWaitsForLayer, Behind: lower})
				return
			}
		}
		if len(group.Members) == room {
			if !in.QueueSettings.read() {
				left(LeftOut{Reason: LeftOutFactNotRead, Fact: LeftOutFactQueueSettings})
			} else {
				left(LeftOut{Reason: LeftOutBeyondSize})
			}
			return
		}
		member[pr.Number] = true
		m := Member{Number: pr.Number, Head: pr.Head, Rank: pr.Rank, Lower: lower}
		if order, ok := in.PersonOrders[pr.Number]; ok && order.Head == pr.Head && in.Mode == ModeLand {
			m.OrderLink = order.Link
			for _, h := range in.Evaluation.Heads {
				for _, v := range h.PullRequests {
					if v.Number == pr.Number {
						for _, holder := range v.Holders {
							m.OrderHolders = append(m.OrderHolders, holder.Number)
						}
					}
				}
			}
		}
		group.Members = append(group.Members, m)
	}
	for _, admission := range ordered {
		judge(admission)
	}
	return group
}

// headRefs is the pull request that heads each branch, by branch: only a branch one pull request
// heads, since the loader keeps a head branch only for the layer its read selected and two that
// name one branch leave which one is the layer unknown, as the window reads them (newWindow).
func headRefs(prs []mergewindow.PullRequest) map[string]int {
	byHeadRef, ambiguous := map[string]int{}, map[string]bool{}
	for _, p := range prs {
		if p.HeadRef == "" {
			continue
		}
		if _, seen := byHeadRef[p.HeadRef]; seen {
			ambiguous[p.HeadRef] = true
		}
		byHeadRef[p.HeadRef] = p.Number
	}
	for ref := range ambiguous {
		delete(byHeadRef, ref)
	}
	return byHeadRef
}

func lowerLayers(e mergewindow.Evaluation) map[int]int {
	lowers := map[int]int{}
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if v.Kind == mergewindow.WaitsForLayer {
				lowers[v.Number] = v.LowerLayer
			}
		}
	}
	return lowers
}
