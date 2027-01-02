package changeplan

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
)

func (p *planner) blocks(asked intent) error {
	ties := p.relatives("")
	about := slices.Sorted(maps.Keys(ties))
	for _, key := range p.targets {
		if ties[key] == "" {
			about = append(about, key)
		}
	}
	type pair struct{ key, other string }
	var pairs []pair
	if asked.fields["block"] {
		for index, other := range about[:len(ties)] {
			for _, key := range about[index+1:] {
				pairs = append(pairs, pair{key, other})
			}
		}
	}
	var best pair
	var doubted []pair
	strongest := likely
	state := map[string]any{}
	if len(p.created) != 0 {
		state["new_issues"] = p.newTitles()
	}
	for batch := range slices.Chunk(pairs, batchSize) {
		var shown []string
		questions := map[string]agentloop.Question{}
		page := ""
		if p.issues[p.request.Page.Issue] != nil {
			page = " Words such as this and it mean " + p.request.Page.Issue + ", also when the question does not name it."
		}
		direction := func(key, other string) {
			questions["wait:"+key+":"+other] = noul("Does `request` say that %s blocks %s, so that %s waits for it, depends on it or is to be done after it? In `A blocks B` and `make A block B`, A blocks B, also when A is the word this. In `block A on B`, `do B before A` and `B and C both block A`, B blocks A.%s %s: %s. %s: %s.",
				other, key, key, page, other, p.meaning(other), key, p.meaning(key))
		}
		for _, two := range batch {
			shown = append(shown, two.key, two.other)
			direction(two.key, two.other)
			direction(two.other, two.key)
		}
		state["issues"] = p.shown(shown)
		found, err := p.decide(state, questions)
		if err != nil {
			return err
		}
		for _, two := range batch {
			later, sooner := two.key, two.other
			if found["wait:"+sooner+":"+later].Noul > found["wait:"+later+":"+sooner].Noul {
				later, sooner = sooner, later
			}
			bar, tie := clearly, found["wait:"+later+":"+sooner].Noul
			if len(needed(later))+len(needed(sooner)) != 0 {
				bar = firmly
			}
			if tie > bar {
				p.waits[later] = append(p.waits[later], sooner)
			} else if tie > likely && bar == clearly {
				doubted = append(doubted, pair{later, sooner})
			}
			if tie > strongest {
				strongest, best = tie, pair{later, sooner}
			}
		}
	}
	if asked.fields["block"] && len(p.waits) == 0 {
		if best.key != "" {
			p.waits[best.key] = []string{best.other}
			doubted = slices.DeleteFunc(doubted, func(two pair) bool { return two == best })
		} else if !asked.fields["unblock"] {
			if err := p.source.Note(p.ctx, leftPrefix+"I could not tell which issue blocks which"); err != nil {
				return err
			}
		}
	}
	for _, two := range doubted {
		if err := p.source.Note(p.ctx, leftPrefix+"I was not sure that "+p.called(two.other)+" blocks "+p.called(two.key)); err != nil {
			return err
		}
	}
	if !asked.fields["unblock"] {
		return nil
	}
	questions := map[string]agentloop.Question{}
	for _, key := range about {
		if issue := p.issues[key]; issue != nil {
			questions["unblocked:"+key] = noul("Does `request` ask to unblock issue `issues.%s` or to remove blockers from it, whether or not it has any blockers now? Answer no when it asks only for other changes to that issue, or names it only as an issue that blocks another.", key)
			for _, other := range issue.BlockedBy {
				questions["unblock:"+key+":"+other] = noul("Does `request` ask to remove %s from the blockers of %s?", other, key)
			}
		}
	}
	if len(questions) == 0 {
		return nil
	}
	found, err := p.decide(map[string]any{"issues": p.shown(about)}, questions)
	if err != nil {
		return err
	}
	var bare []string
	for _, key := range about {
		issue := p.issues[key]
		if issue == nil || !found.yes("unblocked:"+key) {
			continue
		}
		if len(issue.BlockedBy) == 0 {
			bare = append(bare, key)
		}
		for _, other := range issue.BlockedBy {
			if found.yes("unblock:" + key + ":" + other) {
				p.freed[key] = append(p.freed[key], other)
			}
		}
	}
	switch {
	case len(bare) == 1:
		p.empty = append(p.empty, bare[0]+" has no blockers.")
	case len(bare) > 1:
		p.empty = append(p.empty, listed(bare)+" have no blockers.")
	}
	return nil
}

func (p *planner) addBlockers(key string) error {
	var blockers []string
	var needs []int
	for _, other := range slices.Sorted(slices.Values(p.waits[key])) {
		if !slices.Contains(p.issues[key].BlockedBy, other) {
			blockers = append(blockers, other)
			needs = append(needs, needed(other)...)
		}
	}
	if len(blockers) == 0 {
		return nil
	}
	return p.update(key, map[string]any{"needs_add": blockers}, needs...)
}

func needed(reference string) []int {
	if index, isNew := strings.CutPrefix(reference, "$"); isNew {
		return []int{number(index)}
	}
	return nil
}
