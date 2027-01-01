package changeplan

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

func (p *planner) meaning(key string) string {
	if meaning := p.relatives("")[key]; meaning != "" {
		return meaning
	}
	return "The existing issue " + key + ": " + p.issues[key].Title
}

func (p *planner) relatives(except string) map[string]string {
	options := map[string]string{}
	for _, key := range append(slices.Clone(p.named), p.request.Issue) {
		if key != except && p.issues[key] != nil {
			options[key] = "The existing issue " + key + ": " + p.issues[key].Title
			if key == p.request.Issue {
				options[key] += ". It is the open page's issue, which `request` can call this or it"
			}
		}
	}
	for index, issue := range p.created {
		options["$"+strconv.Itoa(index)] = "The new issue to be created: " + issue.Title
	}
	return options
}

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
	state := decisionInput{NewIssues: p.newTitles()}
	for batch := range slices.Chunk(pairs, batchSize) {
		var shown []string
		questions := map[string]agentloop.Question{}
		page := ""
		if p.issues[p.request.Issue] != nil {
			page = " Words such as this and it mean " + p.request.Issue + ", also when the question does not name it."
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
		state.Issues = p.shown(shown)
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
			if err := p.source.Note(p.ctx, "Left out: I could not tell which issue blocks which"); err != nil {
				return err
			}
		}
	}
	for _, two := range doubted {
		if err := p.source.Note(p.ctx, "Left out: I was not sure that "+p.called(two.other)+" blocks "+p.called(two.key)); err != nil {
			return err
		}
	}
	if !asked.fields["unblock"] {
		return nil
	}
	questions := map[string]agentloop.Question{}
	for _, key := range about {
		if issue := p.issues[key]; issue != nil {
			for _, other := range issue.BlockedBy {
				questions["unblock:"+key+":"+other] = noul("Does `request` ask to remove %s from the blockers of %s?", other, key)
			}
		}
	}
	if len(questions) == 0 {
		return nil
	}
	found, err := p.decide(decisionInput{Issues: p.shown(about)}, questions)
	if err != nil {
		return err
	}
	for _, key := range about {
		if issue := p.issues[key]; issue != nil {
			for _, other := range issue.BlockedBy {
				if found.yes("unblock:" + key + ":" + other) {
					p.freed[key] = append(p.freed[key], other)
				}
			}
		}
	}
	return nil
}

func (p *planner) called(reference string) string {
	if made := needed(reference); len(made) != 0 {
		return "“" + p.created[made[0]].Title + "”"
	}
	return reference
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
	return p.change("dispatch_issue_blocker_add", goingtools.Arguments{"issue": encoded(key), "blocked_by": encoded(blockers)}, needs...)
}

func needed(reference string) []int {
	if index, isNew := strings.CutPrefix(reference, "$"); isNew {
		return []int{number(index)}
	}
	return nil
}
