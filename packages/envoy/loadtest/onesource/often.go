package onesource

import (
	"maps"
	"math"
	"math/bits"
	"slices"
	"strings"
)

// Often is how often a build sends one statement of a write, over all runs: in how many of them it came, its
// calls for one request and the pages of one call in the middle of all of these, and what it read for one request
// in each round. Aside is what the server sends in that time without the answer needing it.
type Often struct {
	Runs  int       `json:"runs"`
	Of    int       `json:"of"`
	Calls float64   `json:"calls"`
	Each  float64   `json:"pages_each"`
	Pages []float64 `json:"pages_in_each_round"`
	Aside bool      `json:"aside,omitempty"`
}

func (b *Bench) often(turn *Turn, texts map[string]string, taken Taken) map[string]Often {
	type kind struct{ skip, aside, less bool }
	kinds, all, runs := map[string]kind{}, map[string]Often{}, 0
	for n, one := range turn.parts {
		for i, run := range one.uses {
			runs++
			for id, use := range run {
				known, seen := kinds[id]
				if !seen {
					_, own := turn.plans[id]
					_, counts := taken.Calls[id]
					sends := !own && !commits.MatchString(texts[id]) && b.Tap.sends(texts[id])
					known = kind{!own && strings.Contains(texts[id], "pg_stat_statements"), sends && !counts, sends && counts}
					kinds[id] = known
				}
				calls := use.Calls
				if known.less {
					calls -= one.sent[i][withoutValues(texts[id])]
				}
				if known.skip || calls < 1 {
					continue
				}
				got := all[id]
				if got.Pages == nil {
					got.Pages, got.Aside = make([]float64, len(turn.parts)), known.aside
				}
				pages := use.Pages * calls / use.Calls
				got.Runs, got.Calls, got.Each = got.Runs+1, got.Calls+calls, got.Each+pages
				got.Pages[n] += pages / float64(len(one.uses))
				all[id] = got
			}
		}
	}
	for id, got := range all {
		got.Of, got.Each, got.Calls = runs, got.Each/got.Calls, got.Calls/float64(runs)
		all[id] = got
	}
	return all
}

// Sometimes is a statement that one of two builds sends for some requests of a write and not for all, or that
// only one of them sends. More says that the later build sends it in more requests than chance explains. Counts
// says that it is part of what the two builds are compared by.
type Sometimes struct {
	Subject string `json:"subject"`
	Item    string `json:"item"`
	ID      string `json:"id"`
	Before  Often  `json:"before"`
	After   Often  `json:"after"`
	More    bool   `json:"more_than_chance"`
	Counts  bool   `json:"counts"`
}

const oneOfAHundred = 0.01

func sometimes(before, after Item) (all []Sometimes) {
	if before.Takes == nil || after.Takes == nil {
		return nil
	}
	was, is := before.Takes.Often, after.Takes.Often
	ids := map[string]bool{}
	for _, side := range []map[string]Often{was, is} {
		for id := range side {
			ids[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		one := Sometimes{Subject: after.Subject, Item: after.Item, ID: id, Before: was[id], After: is[id]}
		one.Before.Of, one.After.Of = runsOf(was), runsOf(is)
		if one.Before.Runs == one.Before.Of && one.After.Runs == one.After.Of {
			continue
		}
		one.Counts = counted(was, id) || counted(is, id)
		one.More = oftener(one.Before, one.After)
		all = append(all, one)
	}
	return all
}

func runsOf(all map[string]Often) int {
	for _, one := range all {
		return one.Of
	}
	return 0
}

func counted(all map[string]Often, id string) bool {
	one, sent := all[id]
	return sent && !one.Aside
}

func oftener(before, after Often) bool {
	return before.Of > 0 && after.Of > 0 && after.Runs*before.Of > before.Runs*after.Of && atLeast(before.Runs, before.Of, after.Runs, after.Of) <= oneOfAHundred
}

// atLeast is how likely the later side has so many of all the hits, or more, where both sides have the same share.
func atLeast(hits, of, hitsLater, ofLater int) (chance float64) {
	ways := func(n, k int) float64 {
		a, _ := math.Lgamma(float64(n + 1))
		b, _ := math.Lgamma(float64(k + 1))
		c, _ := math.Lgamma(float64(n - k + 1))
		return a - b - c
	}
	all := hits + hitsLater
	for k := hitsLater; k <= min(all, ofLater); k++ {
		if all-k <= of {
			chance += math.Exp(ways(ofLater, k) + ways(of, all-k) - ways(of+ofLater, all))
		}
	}
	return chance
}

// onAverage is an item by the mean of its runs in place of their middle, so that a statement counts as often as the
// build sends it. Rounds are the same pages in each round.
func (i Item) onAverage(other Item) (Item, []float64) {
	taken := Taken{Calls: map[string]float64{}, Alone: map[string]Cost{}, Within: i.Takes.Within}
	var rounds []float64
	for id, one := range i.Takes.Often {
		if one.Aside && !counted(other.Takes.Often, id) {
			continue
		}
		taken.Calls[id], taken.Alone[id] = one.Calls, Cost{Pages: one.Each}
		if rounds == nil {
			rounds = make([]float64, len(one.Pages))
		}
		for n, pages := range one.Pages {
			rounds[n] += pages
		}
	}
	i.Takes, i.Pages = &taken, taken.pages()
	return i, rounds
}

const (
	onAverage    Word = "on average its requests read over a tenth and over ten pages more, and the middle one does not"
	withinSpread Word = "it reads over a tenth and over ten pages more, and its rounds differ among themselves as much"
)

const (
	roundsToTell = 9
	oneOfEighty  = 1.0 / 80
)

// readsMore says whether an item reads over a tenth and over ten pages more with the later build: in the middle of
// its runs, in the middle of those with one kept set of statistics, or on average. Once the item had its additional
// rounds, chance is no reason. All rounds together have to tell the builds apart, or each later round with one set
// of statistics has to be over the limit against each earlier one, or the later build has to send a statement in more
// requests than chance explains. What is over the limit and passes by this stands in the result by name.
func readsMore(before, after Item, pages func(Sends) float64) (loss Loss, more, chance bool) {
	loss, more = inTheMiddle(before, after, pages)
	var was, is Item
	var wasRounds, isRounds []float64
	average := before.Takes != nil && after.Takes != nil && len(before.Takes.Often) > 0 && len(after.Takes.Often) > 0
	if average {
		was, wasRounds = before.onAverage(after)
		is, isRounds = after.onAverage(before)
		average = morePagesThan(was, is)
	}
	if !more && !average {
		return loss, false, false
	}
	few := len(before.Rounds)+len(after.Rounds) < roundsToTell
	if more && (few || morePagesThan(before, after) && toldApart(pagesOf(before), pagesOf(after)) || eachRoundOver(before, after)) {
		return loss, true, false
	}
	if average && (few || toldApart(wasRounds, isRounds) || slices.ContainsFunc(sometimes(before, after), func(one Sometimes) bool { return one.Counts && one.More })) {
		return Loss{Why: onAverage, Before: was.Pages, After: is.Pages, Most: grown(was, is, pages), Within: deeper(before, after)}, true, false
	}
	if !more {
		loss = Loss{Before: was.Pages, After: is.Pages, Most: grown(was, is, pages), Within: deeper(before, after)}
	}
	loss.Why = withinSpread
	return loss, false, true
}

func pagesOf(item Item) []float64 {
	pages := make([]float64, len(item.Rounds))
	for i, round := range item.Rounds {
		pages[i] = round.Pages + item.added
	}
	return pages
}

// eachRoundOver looks at each set of statistics alone. A build whose own rounds with one set differ by more than the
// limit changes its plan from round to round, so two or three rounds say nothing about a set.
func eachRoundOver(before, after Item) (over bool) {
	was, is := leastAndMost(before), leastAndMost(after)
	for _, side := range []map[int][2]float64{was, is} {
		for _, pages := range side {
			if overPages(pages[0], pages[1]) {
				return false
			}
		}
	}
	for set, pages := range is {
		earlier, both := was[set]
		over = over || set > 0 && both && overPages(earlier[1], pages[0])
	}
	return over
}

func leastAndMost(item Item) map[int][2]float64 {
	sets := map[int][2]float64{}
	for i, pages := range pagesOf(item) {
		set := item.Rounds[i].Set
		if known, seen := sets[set]; seen {
			sets[set] = [2]float64{min(known[0], pages), max(known[1], pages)}
		} else {
			sets[set] = [2]float64{pages, pages}
		}
	}
	return sets
}

// toldApart says that the later rounds read more than the earlier ones so clearly that less than one of eighty ways to
// deal the same numbers to the two builds does it as well.
func toldApart(before, after []float64) bool {
	all := slices.Concat(before, after)
	beats := func(later uint) (wins float64) {
		for i := range all {
			for j := range all {
				if later&(1<<i) != 0 && later&(1<<j) == 0 {
					switch {
					case all[i] > all[j]:
						wins++
					case all[i] == all[j]:
						wins += 0.5
					}
				}
			}
		}
		return wins
	}
	found := beats((1<<len(all) - 1) &^ (1<<len(before) - 1))
	ways, as := 0, 0
	for later := range uint(1) << len(all) {
		if bits.OnesCount(later) != len(after) {
			continue
		}
		if ways++; beats(later) >= found {
			as++
		}
	}
	return float64(as) < oneOfEighty*float64(ways)
}
