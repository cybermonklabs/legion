package mergewindow

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func (w *window) world(facts []replayFact, values []int, ranks []DeliveryRank, rankValues []DeliveryRank, stacks [][]StackPlace, a Answers) (*window, Answers) {
	v := *w
	v.readiness = slices.Clone(w.readiness)
	// The world shares w's pull requests until a fact changes one (pr), so a world of answers,
	// offers or readiness alone copies none, unless a reading makes a pull request a draft or no draft.
	copiedPrs := false
	pr := func(i int) *PullRequest {
		if !copiedPrs {
			v.prs, copiedPrs = slices.Clone(w.prs), true
		}
		return &v.prs[i]
	}
	if len(ranks) > 0 {
		for i := range v.prs {
			pr(i).Rank = ranks[i]
		}
	}
	var copiedQueue, copiedOffers, copiedAnswers, copiedReads bool
	var replayedReadiness map[int]bool
	var byHeadRef map[string]int
	var entered, placedAt []int
	for k, fact := range facts {
		if fact.key.kind != replayQueue && (fact.key.kind != replayEntry || values[k] == 0) {
			continue
		}
		for _, i := range fact.members {
			p := pr(i)
			placedAt = append(placedAt, i)
			p.Queued = values[k] != 0
			p.QueueHead = ""
			p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadQueue })
			if p.Queued {
				v.readiness[i] = Readiness{Ready: true, Basis: "queued"}
				if !v.recorded(p.Number) {
					entered = append(entered, i)
				}
			} else if w.strictQueueUnread[i] || w.readiness[i].Fact == UnreadQueue {
				base := v.bases[p.BaseRef]
				r := GitHubAdmission(*p, base, v.s.Producer, v.s.Admission)
				if awaitsAnswer(r) {
					r = GitHubAdmission(p.withBestAnswers(r), base, v.s.Producer, v.s.Admission)
				}
				v.readiness[i] = r
			}
		}
	}
	for k, fact := range facts {
		value := values[k]
		if fact.key.kind == replayConflict {
			if !copiedAnswers {
				a = maps.Clone(a)
				if a == nil {
					a = Answers{}
				}
				copiedAnswers = true
			}
			key := fact.key.question
			a[key] = conflicts.Answer{Verdict: [3]conflicts.Verdict{conflicts.VerdictClean, conflicts.VerdictConflict, conflicts.VerdictChangeConflictsBase}[value]}
			continue
		}
		for _, i := range fact.members {
			switch fact.key.kind {
			case replayReady, replayState:
				if v.queued(i) {
					continue
				}
				if replayedReadiness == nil {
					replayedReadiness = map[int]bool{}
				}
				replayedReadiness[i] = true
				if QueuePlaceUnread(w.prs[i]) && !QueuePlaceUnread(v.prs[i]) {
					base := v.bases[v.prs[i].BaseRef]
					if r := GitHubAdmission(v.prs[i], base, w.s.Producer, w.s.Admission); !r.Ready && r.Unread == "" {
						v.readiness[i] = r
						continue
					}
				}
				r := value
				if fact.key.kind == replayState {
					if value == 0 {
						pr(i).Draft = true
						v.readiness[i] = Readiness{}
						continue
					}
					r--
				}
				v.readiness[i] = Readiness{Ready: r != 0}
				if r != 0 && w.prs[i].Draft && w.unreadLayer[i].Fact == UnreadState {
					pr(i).Draft = false
				}
			case replayRank:
				pr(i).Rank = rankValues[value]
			case replayOffer:
				if !copiedOffers {
					bot := *v.s.Bot
					bot.Takes = maps.Clone(bot.Takes)
					if bot.Takes == nil {
						bot.Takes = map[int]BotTake{}
					}
					v.s.Bot, copiedOffers = &bot, true
				}
				v.s.Bot.Takes[v.prs[i].Number] = BotTake{Take: value != 0, Running: value != 0}
			case replayStack:
				if byHeadRef == nil {
					byHeadRef = layersByHeadRef(v.prs)
					v.trunk, v.trunkKnown = slices.Clone(w.trunk), slices.Clone(w.trunkKnown)
					v.chain, v.reach = slices.Clone(w.chain), slices.Clone(w.reach)
				}
				p := pr(i)
				p.StackKnown, p.Stack = true, nil
				if value != 0 {
					p.Stack = &stacks[k][value-1]
				}
				p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
				v.trunk[i], v.trunkKnown[i] = trunkOf(*p, v.s.DefaultBranch)
				if w.queued(i) && v.s.DefaultBranch != "" {
					v.trunk[i], v.trunkKnown[i] = v.s.DefaultBranch, true
				}
				v.chain[i], v.reach[i] = v.walk(i, byHeadRef)
				if w.readinessNeedsStack(i) && !v.queued(i) {
					if !copiedReads {
						v.unreadLayer, v.strictQueueUnread, v.running = slices.Clone(w.unreadLayer), slices.Clone(w.strictQueueUnread), slices.Clone(w.running)
						copiedReads = true
					}
					replayed := v.readiness[i]
					v.readFacts(i)
					if replayedReadiness[i] {
						v.readiness[i] = replayed
					}
				}
			}
		}
	}
	for _, i := range entered {
		if v.trunkKnown[i] && v.trunk[i] != v.s.DefaultBranch {
			continue
		}
		if !copiedQueue {
			v.s.Queue, copiedQueue = slices.Clone(v.s.Queue), true
		}
		v.s.Queue = append(v.s.Queue, QueueEntry{Number: v.prs[i].Number, Head: v.prs[i].Head})
	}
	copiedPlaced := false
	for _, i := range placedAt {
		if v.unreadLayer[i].Fact != UnreadQueue || v.queued(i) {
			continue
		}
		if !copiedPlaced {
			v.placed, copiedPlaced = map[int]Readiness{}, true
		}
		p := v.prs[i]
		_, v.placed[i] = v.readLayer(&p, WindowReadiness(p, v.bases[p.BaseRef], v.s.Producer, v.s.Admission))
	}
	v.refreshRanks()
	return &v, a
}

func (w *window) stackCompletions(facts []replayFact, relevant []bool) [][]StackPlace {
	stacks := make([][]StackPlace, len(facts))
	if !slices.ContainsFunc(facts, func(f replayFact) bool { return f.key.kind == replayStack }) {
		return stacks
	}
	var read []StackPlace
	seen := make(map[StackPlace]bool)
	for i, needed := range relevant {
		if stack, ok := w.nativeStack(i); needed && ok && stack.Trunk == w.s.DefaultBranch && !seen[stack] {
			seen[stack] = true
			read = append(read, stack)
		}
	}
	count := 0
	for k, f := range facts {
		if f.key.kind != replayStack {
			continue
		}
		i := f.members[0]
		var below []StackPlace
		for _, layer := range w.chain[i] {
			if stack, ok := w.nativeStack(layer); ok && layer != i && !slices.Contains(below, stack) {
				below = append(below, stack)
			}
		}
		if len(below) == 0 {
			count++
			continue
		}
		if len(below) == 1 && below[0].Trunk == w.s.DefaultBranch {
			stacks[k] = append(stacks[k], below[0])
		}
		for _, stack := range read {
			if !slices.Contains(stacks[k], stack) {
				stacks[k] = append(stacks[k], stack)
			}
		}
		stacks[k] = append(stacks[k], StackPlace{Number: -1, Trunk: w.s.DefaultBranch})
	}
	shared := slices.Clone(read)
	for n := range count {
		shared = append(shared, StackPlace{Number: -n - 1, Trunk: w.s.DefaultBranch})
	}
	for k, f := range facts {
		if f.key.kind == replayStack && stacks[k] == nil {
			stacks[k] = shared
		}
	}
	return stacks
}

func (w *window) endedStack(f replayFact) bool {
	return f.key.kind == replayStack && len(f.members) == 1 && w.prs[f.members[0]].StackUnreadEnded
}

func (w *window) staleStackWorlds(i int, inputs []replayFact, worlds []replayWorld, verdictIn func(replayWorld) (judgement, bool)) []replayWorld {
	if len(worlds) == 0 {
		return worlds
	}
	var stale [maxCompletionFacts]bool
	masked := false
	for k, f := range inputs {
		if w.endedStack(f) && !w.ownStackLayer(i, f.members[0]) {
			stale[k], masked = true, true
		}
	}
	if !masked {
		return worlds
	}
	atDefault := func(choices [maxCompletionFacts]int) [maxCompletionFacts]int {
		for k, on := range stale {
			if on {
				choices[k] = 0
			}
		}
		return choices
	}
	byChoices := make(map[[maxCompletionFacts]int]replayWorld, len(worlds))
	for _, world := range worlds {
		byChoices[world.choices] = world
	}
	var defaults []replayWorld
	for _, world := range worlds {
		at := atDefault(world.choices)
		if at == world.choices {
			defaults = append(defaults, world)
			continue
		}
		d, found := byChoices[at]
		if !found {
			return worlds
		}
		got, ok := verdictIn(world)
		want, okd := verdictIn(d)
		if !ok || !okd || staleHolds(got, want) {
			return worlds
		}
	}
	return defaults
}

func staleHolds(got, want judgement) bool {
	goesOn := func(k VerdictKind) bool { return k == Free || k == Queued || k == WaitsForCap }
	if !(goesOn(got.kind) && goesOn(want.kind)) &&
		(got.kind != want.kind || got.kind == WaitsForLayer && got.lowerLayer != want.lowerLayer) {
		return true
	}
	more := func(a, b []int) bool {
		return slices.ContainsFunc(a, func(n int) bool { return !slices.Contains(b, n) })
	}
	return more(holderNumbers(got), holderNumbers(want)) || more(namedHolders(got), namedHolders(want))
}

func (w *window) ownStackLayer(i, l int) bool {
	return i == l || w.prs[i].Head == w.prs[l].Head || slices.Contains(w.chain[l], i) || slices.Contains(w.chain[i], l)
}

func (w *window) eachCompletion(facts []replayFact, stacks [][]StackPlace, relevant []bool, a Answers, limit int, visit func(*window, Answers, [maxCompletionFacts]int)) bool {
	if len(facts) > maxCompletionFacts {
		return false
	}
	var width [maxCompletionFacts]int
	product := 1
	rankCount := 0
	for i, f := range facts {
		switch f.key.kind {
		case replayRank:
			rankCount++
			continue
		case replayState:
			width[i] = 3
		case replayConflict:
			width[i] = 3
		case replayStack:
			width[i] = 1 + len(stacks[i])
		default:
			width[i] = 2
		}
		if width[i] > limit/product {
			return false
		}
		product *= width[i]
	}
	var ranks, rankValues []DeliveryRank
	if rankCount > 0 {
		var ok bool
		ranks, rankValues, ok = completionRankDomains(w.prs, relevant, rankCount, limit/product)
		if !ok {
			return false
		}
		for i, f := range facts {
			if f.key.kind == replayRank {
				width[i] = len(rankValues)
				product *= width[i]
			}
		}
	}
	for n := range product {
		var values [maxCompletionFacts]int
		for i := range facts {
			values[i], n = n%width[i], n/width[i]
		}
		v, answers := w.world(facts, values[:len(facts)], ranks, rankValues, stacks, a)
		visit(v, answers, values)
	}
	return true
}

type replayWorld struct {
	choices    [maxCompletionFacts]int
	heads      []headJudgement
	admissions []Admission
}
