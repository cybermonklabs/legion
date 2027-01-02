package mergewindow

import (
	"maps"
	"slices"
)

type replaySet struct {
	inputs   []replayFact
	relevant []bool
	stacks   [][]StackPlace
	worlds   []replayWorld
}

func (w *window) reusableHeads(x completionIndex, raw map[string]headJudgement, inputs []replayFact) func(string, []int) (headJudgement, bool) {
	changed := make([]bool, len(w.prs))
	var answers []ConflictKey
	for _, f := range inputs {
		if f.key.kind == replayConflict {
			answers = append(answers, f.key.question)
			continue
		}
		for _, i := range f.members {
			changed[i] = true
			if head := w.prs[i].Head; head != "" {
				for _, m := range w.atHead[head] {
					changed[m] = true
				}
			}
		}
	}
	lower := slices.Clone(changed)
	for u := range w.prs {
		for k := range w.reach[u] {
			if k != u && lower[k] {
				changed[u] = true
				break
			}
		}
	}
	touched := func(i int) bool {
		return changed[i] || slices.ContainsFunc(x.lenders[i], func(l int) bool { return changed[l] }) ||
			slices.ContainsFunc(w.sources[i].holds, func(s int) bool { return changed[s] })
	}
	affected := func(i int) bool {
		if touched(i) || slices.ContainsFunc(w.chain[i], touched) ||
			slices.ContainsFunc(x.questions[i], func(q question) bool {
				return touched(q.q) || slices.Contains(answers, q.key)
			}) {
			return true
		}
		below := ""
		for _, layer := range w.chain[i] {
			head := w.prs[layer].Head
			if slices.ContainsFunc(answers, func(q ConflictKey) bool { return q.Below == below && q.Head == head }) {
				return true
			}
			below = head
		}
		return false
	}
	reuse := make(map[string]headJudgement, len(raw))
	for head, h := range raw {
		if !slices.ContainsFunc(h.members, affected) {
			reuse[head] = h
		}
	}
	return func(head string, members []int) (headJudgement, bool) {
		j, ok := reuse[head]
		if ok && slices.Equal(j.members, members) {
			j.judged, j.shared = slices.Clone(j.judged), slices.Clone(j.shared)
			return j, true
		}
		return headJudgement{}, false
	}
}

func (w *window) replayWorlds(cache map[[maxCompletionFacts]replayKey][]replaySet, inputs []replayFact, relevant []bool,
	a Answers, base map[landingChange]bool, x completionIndex, raw map[string]headJudgement, head string) []replayWorld {
	if len(inputs) > maxCompletionFacts {
		return nil
	}
	var key [maxCompletionFacts]replayKey
	for k, f := range inputs {
		key[k] = f.key
	}
	local := w.s.QueueCap == 0
	stacks := w.stackCompletions(inputs, relevant)
	if !local {
		hasRank := slices.ContainsFunc(inputs, func(f replayFact) bool { return f.key.kind == replayRank })
		for _, entry := range cache[key] {
			if (!hasRank || slices.Equal(relevant, entry.relevant)) && slices.EqualFunc(stacks, entry.stacks, slices.Equal[[]StackPlace]) &&
				slices.EqualFunc(inputs, entry.inputs, func(a, b replayFact) bool {
					return slices.Equal(a.members, b.members)
				}) {
				return entry.worlds
			}
		}
	}
	var reuse func(string, []int) (headJudgement, bool)
	if !local {
		reuse = w.reusableHeads(x, raw, inputs)
	}
	var worlds []replayWorld
	judged := 0
	limit := maxCompletionWorlds
	if w.replayed >= replayBudget {
		limit = baseCompletionWorlds
	}
	w.eachCompletion(inputs, stacks, relevant, a, limit, func(v *window, answers Answers, values [maxCompletionFacts]int) {
		conflicts := base
		copied := false
		for k, f := range inputs {
			if f.key.kind == replayConflict && values[k] == 2 {
				if !copied {
					conflicts = maps.Clone(base)
					if conflicts == nil {
						conflicts = make(map[landingChange]bool)
					}
					copied = true
				}
				conflicts[landingChange{f.key.question.Below, f.key.question.Head}] = true
			}
		}
		var heads []headJudgement
		if local {
			var members []int
			for _, i := range v.atHead[head] {
				if v.subject(i) {
					members = append(members, i)
				}
			}
			if len(members) > 0 {
				heads = append(heads, v.judgeHead(head, members, answers, conflicts))
				judged += len(members)
			}
		} else {
			heads = v.judgeHeads(answers, conflicts, reuse)
			judged += len(v.prs)
		}
		admissions := v.admit(heads)
		worlds = append(worlds, replayWorld{values, heads, admissions})
	})
	w.replayed += judged
	if !local {
		cache[key] = append(cache[key], replaySet{inputs, relevant, stacks, worlds})
	}
	return worlds
}

func (w *window) differingReplayFacts(inputs []replayFact, worlds []replayWorld, differ func(m, n int) bool) facts {
	unread := w.decidingReplayFacts(inputs, worlds, differ)
	if len(unread.names) == 0 {
		for _, f := range inputs {
			w.nameReplayFact(&unread, f)
		}
		slices.SortFunc(unread.names, compareFacts)
	}
	return unread
}

func (w *window) decidingReplayFacts(inputs []replayFact, worlds []replayWorld, differ func(m, n int) bool) facts {
	var unread facts
	for k, f := range inputs {
		decides := false
		for m, world := range worlds {
			left := world.choices
			left[k] = 0
			for n, other := range worlds[:m] {
				right := other.choices
				right[k] = 0
				if left == right && differ(m, n) {
					decides = true
					break
				}
			}
		}
		if decides {
			w.nameReplayFact(&unread, f)
		}
	}
	slices.SortFunc(unread.names, compareFacts)
	return unread
}

func (w *window) nameReplayFact(unread *facts, f replayFact) {
	if f.key.kind != replayQueue {
		unread.add(f.key.name, f.cause, f.pull)
		return
	}
	for _, i := range f.members {
		p := &w.prs[i]
		unread.add(queueFactName(p.Number), p.UnreadCauses[UnreadQueue], p.Number)
	}
}

func sameNames(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(name string) bool { return !slices.Contains(b, name) })
}

func (w *window) replayAsked(x completionIndex, i int, inputs []replayFact, worlds []replayWorld, unread facts, held, named [][]int) map[string]int {
	var asked map[string]int
	for k, f := range inputs {
		if w.ownFact(x, i, f) || !slices.Contains(unread.names, f.key.name) {
			continue
		}
		owns := func(number int) bool {
			return slices.ContainsFunc(f.members, func(m int) bool { return w.prs[m].Number == number })
		}
		chosen := 0
		choose := func(number int) {
			if q := w.byNumber(number); q < 0 || w.ruledOut(q) || !w.mayHold(q) && !w.mayTakeOnceStacked(q) && !w.mayHoldOnceUndrafted(q) {
				return
			}
			if chosen == 0 || owns(number) && !owns(chosen) || owns(number) == owns(chosen) && number < chosen {
				chosen = number
			}
		}
		for m, world := range worlds {
			left := world.choices
			left[k] = 0
			for n, other := range worlds {
				right := other.choices
				right[k] = 0
				if n == m || left != right {
					continue
				}
				for _, number := range held[m] {
					if !slices.Contains(held[n], number) {
						choose(number)
					}
				}
				for _, number := range named[m] {
					if !slices.Contains(held[m], number) && !slices.Contains(held[n], number) && !slices.Contains(named[n], number) {
						choose(number)
					}
				}
			}
		}
		if chosen != 0 {
			asked = recordAsked(asked, chosen, f.key.name)
		}
	}
	return asked
}

func (w *window) mayHoldOnceUndrafted(q int) bool {
	p := w.prs[q]
	return p.Draft && StateUnread(p) && w.unreadLayer[q].Unread != "" && w.mayLandOnDefault(q)
}

func (w *window) ownFact(x completionIndex, i int, f replayFact) bool {
	if f.key.kind == replayConflict {
		return true
	}
	return slices.ContainsFunc(f.members, func(m int) bool {
		return w.prs[m].Head == w.prs[i].Head || slices.ContainsFunc(w.chain[i], func(layer int) bool {
			return m == layer || slices.Contains(x.lenders[layer], m)
		})
	})
}

func holderNumbers(j judgement) []int {
	var numbers []int
	for _, h := range slices.Concat(j.holders, j.confirmed) {
		if !slices.Contains(numbers, h.Number) {
			numbers = append(numbers, h.Number)
		}
	}
	return numbers
}

func namedHolders(j judgement) []int {
	var numbers []int
	for _, fact := range j.unread.names {
		if n, asked := j.asked[fact]; asked && !slices.Contains(numbers, n) {
			numbers = append(numbers, n)
		}
	}
	return numbers
}

func (w *window) samePeerReads(i int, original judgement, unread facts, inputs []replayFact) bool {
	if !original.peerReadOnly && (original.kind != Free || !w.canDeferPeerRead(i)) || len(unread.names) == 0 {
		return false
	}
	for _, name := range unread.names {
		if slices.Contains(original.unread.names, name) {
			continue
		}
		if !slices.ContainsFunc(inputs, func(f replayFact) bool {
			if f.key.name != name || len(f.members) != 1 {
				return false
			}
			q := f.members[0]
			switch f.key.kind {
			case replayOffer:
				fact := w.unreadLayer[q].Unread
				return w.botUnread(q) == "" && (slices.Contains(original.unread.names, fact) ||
					w.mayHoldOnceUndrafted(q) && slices.Contains(unread.names, fact))
			case replayReady:
				return w.mayHoldOnceUndrafted(q)
			}
			return false
		}) {
			return false
		}
	}
	return true
}
