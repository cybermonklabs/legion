package mergebot

import (
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Input is one pass of the merge window that judged a repository, as the bot reads it. It holds
// every fact the group is decided from, so Build reads no database and no GitHub and asks no
// clock: the caller, which runs inside the window's lease right after the window evaluates
// (mergewindow.Evaluator.OnEvaluation), fills it.
//
// Repo is the repository, ID the group's own id, a UUIDv7 the caller mints, Now the time of the
// pass (Group.PassAt) and Mode the bot's mode for the repository (ModePrint). Snapshot and
// Evaluation are the window's own: the snapshot the pass judged, which carries the base the group
// is built on, the repository's required checks and each pull request's facts, and the evaluation
// it gave, which carries the admission list and each head's verdict. Results are the issue check
// results of each pull request of that list, by pull request number; one the map does not hold
// was not read, and the bot takes no such pull request. Outcomes are the bot's records of the last
// pull-request heads that ended, newest first (Store.LastOutcomes), which the group size is read
// from.
type Input struct {
	Repo       string
	ID         uuid.UUID
	Now        time.Time
	Mode       string
	Snapshot   mergewindow.Snapshot
	Evaluation mergewindow.Evaluation
	Results    map[int]IssueResults
	Outcomes   []Outcome
}

// Build is the group the bot would build at this pass: the first Size ready pull requests of the
// window's admission list, in the order the group applies them (Order, R2), each ready by every
// fact of R1 at its current head (Ready), with Size the group size the failure rate gives
// (GroupSize, R4). Every other pull request of the admission list has one row in LeftOut, in the
// order the bot judged them, with its rank and the code of the one fact that keeps it out: Ready's
// code, LeftOutBeyondSize for a ready one after the first Size, and LeftOutWaitsForLayer for a
// layer of a stack whose lower layer the group does not hold.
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
	rate, sample := FailureRate(in.Outcomes)
	size := GroupSize(rate, sample)
	group := Group{Repo: in.Repo, ID: in.ID, PassAt: in.Now, BaseSHA: in.Snapshot.BaseSHA,
		Size: size, FailureRate: rate, Sample: sample, Mode: in.Mode}
	prs := make(map[int]mergewindow.PullRequest, len(in.Snapshot.PullRequests))
	for _, p := range in.Snapshot.PullRequests {
		prs[p.Number] = p
	}
	byHeadRef := headRefs(in.Snapshot.PullRequests)
	ordered := Order(in.Evaluation.Admissions, in.Snapshot.PullRequests)
	admitted := make(map[int]mergewindow.Admission, len(ordered))
	for _, a := range ordered {
		admitted[a.Number] = a
	}
	lowers := lowerLayers(in.Evaluation)
	judged := make(map[int]bool, len(ordered))
	member := make(map[int]bool, size)
	var judge func(admission mergewindow.Admission)
	judge = func(admission mergewindow.Admission) {
		if judged[admission.Number] {
			return
		}
		judged[admission.Number] = true
		pr, held := prs[admission.Number]
		left := func(out LeftOut) {
			out.Number, out.Rank = admission.Number, pr.Rank
			group.LeftOut = append(group.LeftOut, out)
		}
		if !held {
			// The admission list and the snapshot are one pass's, so this is a caller that
			// mixed two passes: no fact of the pull request was judged.
			left(LeftOut{Reason: LeftOutNotJudged})
			return
		}
		readiness := Ready(pr, admission, in.Results[admission.Number], in.Snapshot.RequiredChecks, in.Snapshot.ApprovalCheck)
		if !readiness.Ready {
			out := LeftOut{Reason: readiness.Reason, Check: readiness.Check, Fact: readiness.Fact}
			if out.Reason == LeftOutWaitsForLayer {
				out.Behind = lowers[admission.Number]
			}
			left(out)
			return
		}
		if pr.BaseRef != in.Snapshot.DefaultBranch {
			lower, found := byHeadRef[pr.BaseRef]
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
		if len(group.Members) == size {
			left(LeftOut{Reason: LeftOutBeyondSize})
			return
		}
		// The head the facts were judged at, which is the head the window admitted: both come
		// from this pass's one snapshot.
		member[pr.Number] = true
		group.Members = append(group.Members, Member{Number: pr.Number, Head: pr.Head, Rank: pr.Rank})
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

// lowerLayers is, for each pull request the window's verdict makes wait for a lower layer of its
// stack (mergewindow.WaitsForLayer), the number of that layer (PullRequestVerdict.LowerLayer).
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
