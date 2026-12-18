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
// the window's last complete read of the repository's rules recorded them. StacksProven is
// whether the repository's stack route is proven (Stacks): until it is, land mode takes no layer
// of a GitHub stack.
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
	StacksProven  bool
}

// Build is the group the bot would build at this pass: the first ready units of the window's
// admission list that fit its room, in the order the group applies them (Order), each pull request
// ready by every required fact at its current head (Ready). A unit is one pull request, or a
// stack's layers from the lowest unmerged one up to the highest layer that is ready with every
// layer below it ready, bottom first, and each layer counts one place. A unit of one pull request
// goes in while the group then holds at most Size, the configured maximum N; a unit of more layers
// goes in while the group then holds at most N plus half of N, the room GitHub's own queue gives a
// stack, so each group is one GitHub's queue would also build; a unit of more layers than that is
// a group of its own. Neither goes in past the smaller of the merge_queue rule's two settings
// (QueueSettings), since GitHub builds and merges no more entries at once than either allows; N is
// the bot's own and never changes with them. The first unit that does not go in closes the group,
// so no lower-ranked unit takes the room it leaves; a unit larger than either setting starts no
// group, so it waits and closes none. While either setting is unread no unit goes in, so no stale
// larger group stays the latest. Every other pull request of the admission list has one row in
// LeftOut, in judgement order, with its rank and the code of the one fact that keeps it out:
// Ready's code, LeftOutLeftStaging for an excluded head, LeftOutBeyondSize for a ready one whose
// unit does not go in, LeftOutFactNotRead with LeftOutFactQueueSettings for a ready one while a
// setting is unread, and LeftOutWaitsForLayer for a layer whose lower layer the group does not
// hold.
//
// The bot takes a pull request whose trunk is the default branch, read as the window reads a stack
// (mergewindow.Trunks): one based on it, or a layer of a GitHub stack whose trunk it is, on the run
// of layers the stack shows down to it now. A pull request whose trunk is another branch merges
// into that branch, not through the bot, so it has no row. One whose trunk or run was not read,
// or whose lower layer another pull request of the list also stands on, is left out with its
// stack not read (LeftOutFactStack). A ready layer has the layers below it judged first, at its
// own place, as the window's order lends a ready upper layer's rank to the layers below it
// (mergewindow, lend); a layer below it that is not ready, or not on the list, makes it and each
// layer between them wait (LeftOutWaitsForLayer, the layer below in Behind). In land mode, until
// the repository's stack route is proven (StacksProven), every layer of a GitHub stack, its bottom
// included, is left out (LeftOutStackNotProven) whatever its other facts, and the other pull
// requests go as before; stage and print take stacks whatever StacksProven says.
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
	trunks := mergewindow.Trunks(in.Snapshot)
	uppers := upperLayers(trunks, admitted)
	judged := make(map[int]bool, len(ordered))
	ready := make(map[int]bool, len(ordered))
	decided := make(map[int]bool, len(ordered))
	closed := false
	left := func(number int, out LeftOut) {
		pr := prs[number]
		out.Number, out.Head, out.Rank = number, pr.Head, pr.Rank
		group.LeftOut = append(group.LeftOut, out)
		decided[number] = true
	}
	// own judges the facts of admission's pull request alone, once: whether the bot may take it
	// into a unit. One it may not take has its row, unless it is not the bot's.
	own := func(admission mergewindow.Admission) bool {
		number := admission.Number
		if judged[number] {
			return ready[number]
		}
		judged[number] = true
		pr, held := prs[number]
		if !held {
			left(number, LeftOut{Reason: LeftOutNotJudged})
			return false
		}
		trunk := trunks[number]
		if trunk.Known && in.Snapshot.DefaultBranch != "" && trunk.Branch != in.Snapshot.DefaultBranch {
			decided[number] = true
			return false
		}
		if in.Mode == ModeLand && !in.StacksProven && (pr.Stack != nil || len(trunk.Run) > 1 || len(uppers[number]) > 0) {
			left(number, LeftOut{Reason: LeftOutStackNotProven})
			return false
		}
		if in.Mode == ModeLand {
			if order, ok := in.PersonOrders[number]; ok && order.Head == pr.Head && liftsHold(in.Evaluation, admission, order) {
				admission.Kind = mergewindow.Free
			}
		}
		readiness := Ready(pr, admission, in.Results[number], in.Snapshot.RequiredChecks, in.Snapshot.DefaultBranch, in.Snapshot.ApprovalCheck)
		if !readiness.Ready {
			out := LeftOut{Reason: readiness.Reason, Check: readiness.Check, Fact: readiness.Fact}
			if out.Reason == LeftOutWaitsForLayer {
				out.Behind = lowers[number]
			}
			left(number, out)
			return false
		}
		if slices.Contains(in.Excluded[number], pr.Head) {
			left(number, LeftOut{Reason: LeftOutLeftStaging})
			return false
		}
		if run := trunk.Run; !trunk.Known || run == nil || len(run) > 1 && len(uppers[run[len(run)-2]]) > 1 {
			left(number, LeftOut{Reason: LeftOutFactNotRead, Fact: LeftOutFactStack})
			return false
		}
		ready[number] = true
		return true
	}
	place := func(unit []int) {
		limit := size
		if len(unit) > 1 {
			limit = size + size/2
		}
		smaller := in.QueueSettings.smaller()
		out := LeftOut{Reason: LeftOutBeyondSize}
		switch held, k := len(group.Members), len(unit); {
		case !in.QueueSettings.read():
			out = LeftOut{Reason: LeftOutFactNotRead, Fact: LeftOutFactQueueSettings}
		case k > smaller || size <= 0 || closed:
		case k > limit && held > 0, k <= limit && held+k > min(limit, smaller):
			closed = true
		default:
			closed = k > limit
			for _, number := range unit {
				decided[number] = true
				group.Members = append(group.Members, memberOf(in, prs[number], trunks[number].Run))
			}
			return
		}
		for _, number := range unit {
			left(number, out)
		}
	}
	for _, admission := range ordered {
		if decided[admission.Number] || !own(admission) {
			continue
		}
		run := trunks[admission.Number].Run
		below := -1
		for j := len(run) - 1; j >= 0 && below < 0; j-- {
			if a, listed := admitted[run[j]]; !listed || decided[run[j]] || !own(a) {
				below = j
			}
		}
		if below >= 0 {
			for j := below + 1; j < len(run); j++ {
				if !decided[run[j]] {
					left(run[j], LeftOut{Reason: LeftOutWaitsForLayer, Behind: run[j-1]})
				}
			}
			continue
		}
		unit := slices.Clone(run)
		for top := admission.Number; len(uppers[top]) == 1; top = uppers[top][0] {
			if above := uppers[top][0]; decided[above] || !own(admitted[above]) {
				break
			}
			unit = append(unit, uppers[top][0])
		}
		place(unit)
	}
	return group
}

// memberOf is pr as a member of the group, on the layer below it in its run, with the person's
// order land mode follows at its head.
func memberOf(in Input, pr mergewindow.PullRequest, run []int) Member {
	m := Member{Number: pr.Number, Head: pr.Head, Rank: pr.Rank}
	if len(run) > 1 {
		m.Lower = run[len(run)-2]
	}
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
	return m
}

// upperLayers is, by layer, the pull requests of the admission list whose run stands on it: the
// layer right below each one in its run. A layer two of them stand on is a fork no GitHub stack
// makes, so neither is a layer of its unit.
func upperLayers(trunks map[int]mergewindow.Trunk, admitted map[int]mergewindow.Admission) map[int][]int {
	uppers := map[int][]int{}
	for number, t := range trunks {
		if _, listed := admitted[number]; listed && len(t.Run) > 1 {
			lower := t.Run[len(t.Run)-2]
			uppers[lower] = append(uppers[lower], number)
		}
	}
	return uppers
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
