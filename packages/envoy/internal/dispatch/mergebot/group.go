package mergebot

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const stackLayers = 30

type Input struct {
	Repo        string
	ID          uuid.UUID
	Now         time.Time
	Mode        string
	Snapshot    mergewindow.Snapshot
	Evaluation  mergewindow.Evaluation
	Results     map[int]IssueResults
	Size        int
	Excluded    map[int][]string
	CoolingDown map[int][]string
	EvidenceFor []int
}

// Build is the group of in's pass: the ready pull requests in delivery-rank order, a stack's
// unbroken run of ready layers from its lowest one up as one unit, also a chain made by hand
// (mergewindow.HandChains), which the landing makes a GitHub stack in a step before it merges it.
// In land mode, a unit below layers made by hand that wait only for the review decision GitHub
// gives a layer of a GitHub stack is also a chain the bot makes a GitHub stack of before any group
// holds those layers (convertChains). So is such a unit whose own facts pass and that the window
// holds only for pull requests it judges Not judged for facts of those layers: no read gives those
// facts before the stack is made, so the bot makes it before the chain is sure to merge.
func Build(in Input) Group {
	in.Snapshot = mergewindow.HandChains(in.Snapshot)
	size := in.Size
	group := Group{Repo: in.Repo, ID: in.ID, PassAt: in.Now, Judgement: in.Evaluation.Judgement, BaseSHA: in.Snapshot.BaseSHA,
		Size: size, Mode: in.Mode}
	if in.Mode == ModeLand && !rulesetCutOver(in.Snapshot.Rules) {
		group.Waits = WaitsRulesetNotCutOver
	}
	prs := make(map[int]mergewindow.PullRequest, len(in.Snapshot.PullRequests))
	for _, p := range in.Snapshot.PullRequests {
		prs[p.Number] = p
	}
	ordered := Order(windowAdmissions(in.Snapshot, in.Evaluation), in.Snapshot.PullRequests)
	admitted := make(map[int]mergewindow.Admission, len(ordered))
	for _, a := range ordered {
		admitted[a.Number] = a
	}
	lowers := lowerLayers(in.Evaluation)
	trunks := mergewindow.Trunks(in.Snapshot)
	bases := mergewindow.BaseHeads(in.Snapshot)
	uppers := upperLayers(trunks, admitted)
	ready := make(map[int]bool, len(ordered))
	awaits := map[int]bool{}
	decided := make(map[int]bool, len(ordered))
	closed := false
	left := func(number int, out LeftOut) {
		pr := prs[number]
		out.Number, out.Head, out.Rank = number, pr.Head, pr.Rank
		group.LeftOut = append(group.LeftOut, out)
		decided[number] = true
	}
	own := func(admission mergewindow.Admission) bool {
		number := admission.Number
		if r, judged := ready[number]; judged {
			return r
		}
		ready[number] = false
		pr, held := prs[number]
		if !held {
			left(number, LeftOut{Reason: LeftOutNotJudged, NamesKnown: true})
			return false
		}
		trunk := trunks[number]
		if trunk.Known && in.Snapshot.DefaultBranch != "" && trunk.Branch != in.Snapshot.DefaultBranch {
			decided[number] = true
			return false
		}
		readiness := Ready(pr, admission, in.Results[number], in.Snapshot.DefaultBranch, bases[pr.BaseRef], in.Snapshot.Producer.DispatchApp)
		switch run := trunk.Run; {
		case !readiness.Ready:
			awaits[number] = readiness.awaitsStack && trunk.Known && run != nil &&
				!slices.Contains(in.Excluded[number], pr.Head) && !slices.Contains(in.CoolingDown[number], pr.Head)
		case slices.Contains(in.Excluded[number], pr.Head):
			readiness = Readiness{Reason: LeftOutLeftStaging}
		case !trunk.Known || run == nil || len(run) > 1 && len(uppers[run[len(run)-2]]) > 1:
			readiness = notRead(LeftOutFactStack)
		}
		if !readiness.Ready {
			out := LeftOut{Reason: readiness.Reason, Check: readiness.Check, Fact: readiness.Fact, NamesKnown: !readiness.Copied}
			if out.Reason == LeftOutWaitsForLayer {
				out.Behind = lowers[number]
			}
			left(number, out)
			return false
		}
		if slices.Contains(in.CoolingDown[number], pr.Head) {
			left(number, LeftOut{Reason: LeftOutCoolingDown, NamesKnown: true})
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
		held, k := len(group.Members), len(unit)
		if size > 0 && !closed && (held == 0 || held+k <= limit) {
			closed = k > limit
			for _, number := range unit {
				decided[number] = true
				group.Members = append(group.Members, memberOf(prs[number], trunks[number].Run))
			}
			return
		}
		for _, number := range unit {
			left(number, LeftOut{Reason: LeftOutBeyondSize, NamesKnown: true})
		}
	}
	chainAbove := func(unit []int) []int {
		chain := slices.Clone(unit)
		for top := unit[len(unit)-1]; len(uppers[top]) == 1 && len(chain) < stackLayers; top = uppers[top][0] {
			above := uppers[top][0]
			if _, judged := ready[above]; !judged && decided[above] {
				break
			}
			if own(admitted[above]); !awaits[above] {
				break
			}
			chain = append(chain, above)
		}
		return chain
	}
	convert := func(chain []int) {
		members := make([]Member, len(chain))
		for i, number := range chain {
			members[i] = Member{Number: number, Head: prs[number].Head}
		}
		group.conversions = append(group.conversions, members)
	}
	converts := false && in.Mode == ModeLand && group.Waits == ""
	convertAbove := func(unit []int) {
		if !converts {
			return
		}
		if chain := chainAbove(unit); len(chain) > len(unit) {
			convert(chain)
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
					left(run[j], LeftOut{Reason: LeftOutWaitsForLayer, Behind: run[j-1], NamesKnown: true})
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
		convertAbove(unit)
		place(unit)
	}
	if converts {
		verdicts := headVerdicts(in.Snapshot, in.Evaluation)
		heldReady := func(number int) bool {
			pr, t := prs[number], trunks[number]
			if _, listed := admitted[number]; listed || decided[number] || !t.Known || t.Run == nil ||
				in.Snapshot.DefaultBranch != "" && t.Branch != in.Snapshot.DefaultBranch ||
				len(t.Run) > 1 && len(uppers[t.Run[len(t.Run)-2]]) > 1 ||
				slices.Contains(in.Excluded[number], pr.Head) || slices.Contains(in.CoolingDown[number], pr.Head) {
				return false
			}
			free := mergewindow.Admission{Number: number, Head: pr.Head, Kind: mergewindow.Free}
			return Ready(pr, free, in.Results[number], in.Snapshot.DefaultBranch, bases[pr.BaseRef], in.Snapshot.Producer.DispatchApp).Ready
		}
		for _, p := range in.Snapshot.PullRequests {
			unit := trunks[p.Number].Run
			if len(unit) == 0 || unit[len(unit)-1] != p.Number || verdicts[p.Number].Kind != mergewindow.Held || !heldReady(p.Number) {
				continue
			}
			chain := chainAbove(unit)
			awaiting := chain[len(unit):]
			if len(awaiting) > 0 && !slices.ContainsFunc(unit, func(n int) bool { return !heldReady(n) || !heldOnlyFor(verdicts, n, awaiting) }) {
				convert(chain)
			}
		}
	}
	group.Verdicts = omittedVerdicts(in, group, trunks)
	return group
}

func omittedVerdicts(in Input, g Group, trunks map[int]mergewindow.Trunk) []WindowVerdict {
	wanted := make(map[int]bool, len(in.EvidenceFor))
	for _, number := range in.EvidenceFor {
		wanted[number] = true
	}
	for _, m := range g.Members {
		delete(wanted, m.Number)
	}
	for _, l := range g.LeftOut {
		delete(wanted, l.Number)
	}
	var out []WindowVerdict
	judged := map[int]bool{}
	for _, h := range in.Evaluation.Heads {
		for _, v := range h.PullRequests {
			if v.Kind == mergewindow.MergeGroup {
				continue
			}
			judged[v.Number] = true
			if v.Line != "" && wanted[v.Number] {
				out = append(out, WindowVerdict{Number: v.Number, Head: h.Head, Line: v.Line, Named: v.Named})
			}
		}
	}
	for _, p := range in.Snapshot.PullRequests {
		if judged[p.Number] || !wanted[p.Number] {
			continue
		}
		v := WindowVerdict{Number: p.Number, Head: p.Head, Fact: WindowFactUnjudged}
		t := trunks[p.Number]
		if t.Known && in.Snapshot.DefaultBranch != "" && t.Branch != in.Snapshot.DefaultBranch {
			v.Fact, v.Trunk, v.DefaultBranch = WindowFactOtherTrunk, t.Branch, in.Snapshot.DefaultBranch
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b WindowVerdict) int {
		return cmp.Or(cmp.Compare(a.Number, b.Number), strings.Compare(a.Head, b.Head))
	})
	return out
}

func memberOf(pr mergewindow.PullRequest, run []int) Member {
	m := Member{Number: pr.Number, Head: pr.Head, Rank: pr.Rank}
	if len(run) > 1 {
		m.Lower = run[len(run)-2]
	}
	return m
}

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
