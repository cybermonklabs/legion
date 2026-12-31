package mergebot

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type Input struct {
	Repo         string
	ID           uuid.UUID
	Now          time.Time
	Mode         string
	Snapshot     mergewindow.Snapshot
	Evaluation   mergewindow.Evaluation
	Results      map[int]IssueResults
	Size         int
	Excluded     map[int][]string
	CoolingDown  map[int][]string // by number, each head that waits out its retry deadline (LeftOutCoolingDown)
	StacksProven bool
	EvidenceFor  []int
}

func Build(in Input) Group {
	size := in.Size
	group := Group{Repo: in.Repo, ID: in.ID, PassAt: in.Now, Judgement: in.Evaluation.Judgement, BaseSHA: in.Snapshot.BaseSHA,
		Size: size, Mode: in.Mode}
	if in.Mode == ModeLand && !rulesetCutOver(in.Snapshot) {
		group.Waits = WaitsRulesetNotCutOver
	}
	prs := make(map[int]mergewindow.PullRequest, len(in.Snapshot.PullRequests))
	for _, p := range in.Snapshot.PullRequests {
		prs[p.Number] = p
	}
	ordered := Order(in.Evaluation.Admissions, in.Snapshot.PullRequests)
	admitted := make(map[int]mergewindow.Admission, len(ordered))
	for _, a := range ordered {
		admitted[a.Number] = a
	}
	lowers := lowerLayers(in.Evaluation)
	trunks := mergewindow.Trunks(in.Snapshot)
	uppers := upperLayers(trunks, admitted)
	ready := make(map[int]bool, len(ordered))
	decided := make(map[int]bool, len(ordered))
	closed := false
	left := func(number int, out LeftOut) {
		pr := prs[number]
		out.Number, out.Head, out.Rank = number, pr.Head, pr.Rank
		group.LeftOut = append(group.LeftOut, out)
		decided[number] = true
	}
	// waits says that a pull request waits out a retry deadline at its head (Input.CoolingDown).
	waits := func(number int) bool { return slices.Contains(in.CoolingDown[number], prs[number].Head) }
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
		readiness := Ready(pr, admission, in.Results[number], in.Snapshot.RequiredChecks, in.Snapshot.Rules.CheckApps, in.Snapshot.DefaultBranch, in.Snapshot.ApprovalCheck)
		switch run := trunk.Run; {
		case !readiness.Ready:
		case slices.Contains(in.Excluded[number], pr.Head):
			readiness = Readiness{Reason: LeftOutLeftStaging}
		case !trunk.Known || run == nil || len(run) > 1 && len(uppers[run[len(run)-2]]) > 1:
			readiness = notRead(LeftOutFactStack)
		}
		stackNotProven := in.Mode == ModeLand && !in.StacksProven && readiness.Reason != LeftOutFromFork &&
			(pr.Stack != nil || len(trunk.Run) > 1 || len(uppers[number]) > 0)
		if !readiness.Ready || stackNotProven {
			out := LeftOut{Reason: readiness.Reason, Check: readiness.Check, Fact: readiness.Fact, NamesKnown: !readiness.Copied}
			if out.Reason == LeftOutWaitsForLayer {
				out.Behind = lowers[number]
			}
			if stackNotProven {
				out.Reason = LeftOutStackNotProven
				out.OwnReadiness = string(readiness.Reason)
				if readiness.Ready {
					out.OwnReadiness = OwnReadinessReady
				} else if readiness.Reason == LeftOutCIOKNotPassed {
					out.Check = CIOKCheck
				}
			}
			left(number, out)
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
		closed = true
		for _, number := range unit {
			left(number, LeftOut{Reason: LeftOutBeyondSize, NamesKnown: true})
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
		// A unit takes no place from its first layer that waits: that layer and each above it are
		// left out, and a layer that does not wait itself names the one it waits behind.
		if i := slices.IndexFunc(unit, waits); i >= 0 {
			for _, number := range unit[i:] {
				out := LeftOut{Reason: LeftOutCoolingDown, NamesKnown: true}
				if !waits(number) {
					out.Behind = unit[i]
				}
				left(number, out)
			}
			unit = unit[:i]
		}
		if len(unit) > 0 {
			place(unit)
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
		if p.Draft && !p.Queued {
			v.Fact = WindowFactDraft
		} else if t.Known && in.Snapshot.DefaultBranch != "" && t.Branch != in.Snapshot.DefaultBranch {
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
