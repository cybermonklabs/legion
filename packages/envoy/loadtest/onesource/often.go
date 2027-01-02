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

func (i Item) averaged(other Item) (Item, []float64) {
	if i.Takes != nil && other.Takes != nil && len(i.Takes.Often) > 0 && len(other.Takes.Often) > 0 {
		return i.onAverage(other)
	}
	rounds, runs, pages := pagesOf(i), 0, 0.0
	for n, round := range i.Rounds {
		runs, pages = runs+round.Runs, pages+rounds[n]*float64(round.Runs)
	}
	if runs == 0 {
		return i, nil
	}
	i.Pages = pages / float64(runs)
	return i, rounds
}

const (
	onAverage   Word = "on average its runs read over a tenth and over ten pages more, and the middle one does not"
	ofOnePlan   Word = "with one set of statistics it reads over a tenth and over ten pages more, by another plan for the same statement"
	ofOneSet    Word = "with one set of statistics alone it reads over a tenth and over ten pages more, by the same plans"
	ofOneUnseen Word = "with one set of statistics it reads over a tenth and over ten pages more, by a statement whose plan nobody sees"
	notTold     Word = "it reads over a tenth and over ten pages more, and its rounds do not tell the two builds apart"
)

const (
	roundsToTell   = 9
	roundsToDecide = 12
	oneOfEighty    = 1.0 / 80
)

type reading int

const (
	withinLimit reading = iota
	overOnce
	untold
	overLimit
)

func readsMore(before, after Item, pages func(Sends) float64) (Loss, reading) {
	once, found := withOneSet(before, after, pages)
	middle := morePagesThan(before, after)
	was, wasRounds := before.averaged(after)
	is, isRounds := after.averaged(before)
	average := wasRounds != nil && isRounds != nil && morePagesThan(was, is)
	most := min(len(before.Rounds), len(after.Rounds))
	if !middle && !average {
		if found == untold && most >= roundsToDecide {
			found = overOnce
		}
		return once, found
	}
	loss := Loss{Why: morePages, Before: before.Pages, After: after.Pages, Most: grown(before, after, pages), Within: deeper(before, after)}
	if !middle {
		loss = Loss{Why: onAverage, Before: was.Pages, After: is.Pages, Most: grown(was, is, pages), Within: deeper(before, after)}
	}
	if found != withinLimit {
		loss.Set, loss.Most, loss.Within = once.Set, once.Most, once.Within
	}
	if len(before.Rounds)+len(after.Rounds) < roundsToTell || most >= roundsToDecide || middle && tellsOver(pagesOf(before), pagesOf(after), before.Pages) ||
		average && tellsOver(wasRounds, isRounds, was.Pages) || eachRoundOver(before, after) || slices.ContainsFunc(sometimes(before, after), func(one Sometimes) bool { return one.Counts && one.More }) {
		return loss, overLimit
	}
	loss.Why = notTold
	return loss, untold
}

func withOneSet(before, after Item, pages func(Sends) float64) (worst Loss, found reading) {
	for _, set := range slices.Sorted(maps.Keys(after.Sets)) {
		was, both := before.Sets[set]
		is := after.Sets[set]
		if was, is = was.beside(is), is.beside(was); !both || !morePagesThan(was, is) {
			continue
		}
		why, how := byItsPlan(was, is)
		if how > found || how == found && is.Pages-was.Pages > worst.After-worst.Before {
			worst, found = Loss{Why: why, Set: set, Before: was.Pages, After: is.Pages, Most: grown(was, is, pages), Within: deeper(was, is)}, how
		}
	}
	return worst, found
}

func byItsPlan(before, after Item) (Word, reading) {
	var other, unseen [2]float64
	earlier := before.each()
	for id, now := range after.each() {
		then := earlier[id]
		was, _ := then.takes()
		is, _ := now.takes()
		kind := &other
		switch {
		case is <= was:
			continue
		case len(then.Plans) == 0 || len(now.Plans) == 0:
			kind = &unseen
		case samePlans(then.Plans, now.Plans):
			continue
		}
		kind[0], kind[1] = kind[0]+was, kind[1]+is
	}
	switch {
	case overPages(other[0], other[1]):
		return ofOnePlan, overLimit
	case overPages(other[0]+unseen[0], other[1]+unseen[1]):
		return ofOneUnseen, untold
	}
	return ofOneSet, overOnce
}

func pagesOf(item Item) []float64 {
	pages := make([]float64, len(item.Rounds))
	for i, round := range item.Rounds {
		pages[i] = round.Pages + item.added
	}
	return pages
}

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

func tellsOver(before, after []float64, pages float64) bool {
	after = slices.Clone(after)
	for i := range after {
		after[i] -= max(pagesMargin, tenth*pages)
	}
	return toldApart(before, after)
}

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
