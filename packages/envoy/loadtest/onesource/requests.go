package onesource

import (
	"cmp"
	"maps"
	"math"
	"slices"
)

// Route is a route of the server with the family to which its requests belong.
type Route struct {
	Name   string `json:"name"`
	Family string `json:"family"`
}

// Taken is what one request takes when it runs alone: how often it runs each statement, and what one
// call of it takes then. What the triggers run at the end of a transaction counts too. Commits are the
// statements by which it ends one. Aside is what the server sends in that time without the answer
// needing it, which counts only where the other build's answer does need it. RequestMs is the time of the whole request, which also holds what no
// statement shows.
type Taken struct {
	Route     Route              `json:"route,omitzero"`
	Calls     map[string]float64 `json:"calls"`
	Alone     map[string]Cost    `json:"alone,omitempty"`
	Commits   []string           `json:"commits,omitempty"`
	Aside     map[string]Sends   `json:"aside,omitempty"`
	RequestMs float64            `json:"request_ms,omitempty"`
	Within    map[string]Inner   `json:"within,omitempty"`
	Often     map[string]Often   `json:"often,omitempty"`
}

// Inner is a statement that runs within those of a request, as in a trigger, where the database counts such
// statements: what it reads for one request, which its outer statement counts too, and its verbs and the names of
// the tables and functions in it.
type Inner struct {
	Pages float64 `json:"pages"`
	Said  Word    `json:"said,omitempty"`
}

// Cost is what one call of a statement takes, without the reads from disk and the waits for locks.
type Cost struct {
	Pages  float64 `json:"pages"`
	WorkMs float64 `json:"work_ms"`
}

func together(all []Taken, weights []float64) Taken {
	sum, alone := Taken{Calls: map[string]float64{}, Alone: map[string]Cost{}}, map[string]float64{}
	for i, one := range all {
		sum.RequestMs += weights[i] * one.RequestMs
		for id, calls := range one.Calls {
			calls *= weights[i]
			sum.Calls[id] += calls
			if cost, known := one.Alone[id]; known {
				was := sum.Alone[id]
				sum.Alone[id] = Cost{was.Pages + calls*cost.Pages, was.WorkMs + calls*cost.WorkMs}
				alone[id] += calls
			}
		}
		for _, id := range one.Commits {
			if !slices.Contains(sum.Commits, id) {
				sum.Commits = append(sum.Commits, id)
			}
		}
		for id, aside := range one.Aside {
			if sum.Aside == nil {
				sum.Aside = map[string]Sends{}
			}
			was := sum.Aside[id]
			calls := was.Calls + weights[i]*aside.Calls
			mean := func(before, more float64) float64 { return (was.Calls*before + weights[i]*aside.Calls*more) / calls }
			sum.Aside[id] = Sends{Calls: calls, Pages: mean(was.Pages, aside.Pages), WorkMs: mean(was.WorkMs, aside.WorkMs)}
		}
	}
	for id, cost := range sum.Alone {
		sum.Alone[id] = Cost{cost.Pages / alone[id], cost.WorkMs / alone[id]}
	}
	return sum
}

// Request is what one request takes of the database in both builds: the calls that it makes when it
// runs alone, each with the pages and the time that one call takes on average in an hour of the load.
// Its statements are added up within each hour, and the median of the three sums counts. A commit, a
// statement that several families send, and one that came clearly more often than the known requests
// send it, counts with what it takes where the request runs alone: the many cheap calls of the others
// would hide a dear one. Share is the part of a family's requests that it stands for. LeftOut are the
// routes of the rest, and Confirmed those of which a person has said that they touch no table of ours. The two times of the whole request decide nothing. Uncounted says that it
// would pass if it took nothing for a statement of the head of which nobody knows what it takes. Aside
// is what the server sends in that time without the answer needing it, which the sums leave out.
type Request struct {
	Of             Word     `json:"of"`
	Pass           bool     `json:"pass"`
	Uncounted      bool     `json:"uncounted,omitempty"`
	Share          float64  `json:"share,omitempty"`
	LeftOut        []string `json:"routes_left_out,omitempty"`
	Confirmed      []string `json:"routes_confirmed,omitempty"`
	PagesOriginal  float64  `json:"pages_original"`
	PagesHead      float64  `json:"pages_head"`
	WorkOriginalMs float64  `json:"work_original_ms"`
	WorkHeadMs     float64  `json:"work_head_ms"`

	RequestOriginalMs float64 `json:"request_original_ms,omitempty"`
	RequestHeadMs     float64 `json:"request_head_ms,omitempty"`

	Differ []Pair `json:"differ,omitempty"`
	Aside  []Pair `json:"aside,omitempty"`

	Alone     bool `json:"by_the_rule_for_requests_alone,omitempty"`
	Longer    bool `json:"over_a_tenth_longer,omitempty"`
	MorePages bool `json:"over_a_tenth_more_pages,omitempty"`
	both      bool
}

// Pair is one statement that the two builds do not send or run alike.
type Pair struct {
	ID       string `json:"id"`
	Why      Word   `json:"why,omitempty"`
	Original *Sends `json:"original,omitempty"`
	Head     *Sends `json:"head,omitempty"`

	AtStart Word `json:"with_the_statistics_of_the_start,omitempty"`
}

// Sends is how one build sends a statement: how often for one request, and what one call takes, the
// median of the hours. Hours is in how many of them the database counted it.
type Sends struct {
	Calls  float64  `json:"calls"`
	Pages  float64  `json:"pages"`
	WorkMs float64  `json:"work_ms"`
	Alone  bool     `json:"alone,omitempty"`
	Hours  int      `json:"hours,omitempty"`
	Plans  []string `json:"plans,omitempty"`

	caused    *Cost
	uncounted bool
}

const (
	onlyOriginal Word = "only the original build sends it"
	onlyHead     Word = "only the head sends it"
	anotherPlan  Word = "it runs another plan"
	dearerPlan   Word = "it runs another plan, and its calls of one request take over a tenth more together"
	dearerCall   Word = "one call of it takes over a tenth more"
	moreCalls    Word = "one request sends it more often"
	moreTogether Word = "its calls of one request take over a tenth more together"
	neverCounted Word = "a request of the head sends it, and nobody knows what it takes"
	notEachHour  Word = "not each hour counted it"

	wholeDatabase Word = "every statement of the database"

	nearlyAll  = 0.9
	atRounding = 1e-9
)

func (s Sends) takes() (pages, work float64) {
	if s.caused != nil {
		return s.caused.Pages, s.caused.WorkMs
	}
	return s.Calls * s.Pages, s.Calls * s.WorkMs
}

func dearer(original, head Sends) bool {
	pages, work := original.takes()
	pagesHead, workHead := head.takes()
	return pagesHead > (1+tenth)*pages || workHead > (1+tenth)*work
}

func (s Sends) and(more Sends) Sends {
	pages, work := s.takes()
	morePages, moreWork := more.takes()
	return Sends{Calls: 1, Pages: pages + morePages, WorkMs: work + moreWork}
}

func byFamily(name string, taken Taken) string { return cmp.Or(taken.Route.Family, name) }

func byRoute(name string, taken Taken) string { return cmp.Or(taken.Route.Name, name) }

func commonOf(of func(string, Taken) string, hours ...Hour) map[string]bool {
	common, first := map[string]bool{}, map[string]string{}
	for _, hour := range hours {
		for name, taken := range hour.Requests {
			sender := of(name, taken)
			for id := range taken.Calls {
				if was, known := first[id]; known && was != sender {
					common[id] = true
				}
				first[id] = sender
			}
			for _, id := range taken.Commits {
				common[id] = true
			}
		}
	}
	return common
}

func unexplained(hours []Hour) map[string]bool {
	counted, explained := map[string]float64{}, map[string]float64{}
	for _, hour := range hours {
		for id, one := range hour.Every {
			counted[id] += one.Use.Calls
		}
		own, many := map[string]float64{}, map[string]float64{}
		for _, n := range hour.Numbers {
			own[n.Subject] = max(own[n.Subject], float64(n.Requests))
		}
		for _, taken := range hour.Requests {
			many[taken.Route.Name]++
		}
		for name, taken := range hour.Requests {
			requests := own[name] + float64(hour.Asked[taken.Route.Name])/many[taken.Route.Name]
			for id, calls := range taken.Calls {
				explained[id] += requests * calls
			}
		}
	}
	return setOf(counted, func(id string, calls float64) bool {
		return calls > (1+tenth)*explained[id] || explained[id] > (1+tenth)*calls
	})
}

func setOf[V any](all map[string]V, in func(string, V) bool) map[string]bool {
	set := map[string]bool{}
	for id, value := range all {
		if in(id, value) {
			set[id] = true
		}
	}
	return set
}

func usesOf(hours []Hour, id string) (all Use, each []Use, many int) {
	for _, hour := range hours {
		use := hour.Every[id].Use
		if slices.Contains(hour.Forgot, id) {
			use = Use{}
		}
		if use.Calls > 0 {
			many++
		}
		all, each = all.plus(use), append(each, use)
	}
	return all, each, many
}

type sent struct {
	each        map[string]Sends
	aside       map[string]Sends
	pages, work float64
	requestMs   float64
}

func medianCost(costs []Cost) Cost {
	var pages, work []float64
	for _, cost := range costs {
		pages, work = append(pages, cost.Pages), append(work, cost.WorkMs)
	}
	return Cost{Median(pages), Median(work)}
}

func summed(each map[string]Sends, costs map[string][]Cost, hours int) sent {
	sums := make([]Cost, hours)
	for _, id := range slices.Sorted(maps.Keys(costs)) {
		for i, cost := range costs[id] {
			sums[i] = Cost{sums[i].Pages + cost.Pages, sums[i].WorkMs + cost.WorkMs}
		}
	}
	middle := medianCost(sums)
	return sent{each: each, pages: middle.Pages, work: middle.WorkMs}
}

func sendsOf(hours []Hour, taken Taken, common map[string]bool, plans func(Hour, string) []string) sent {
	each, caused := map[string]Sends{}, map[string][]Cost{}
	for id, often := range taken.Calls {
		var shapes []string
		for _, hour := range hours {
			shapes = append(shapes, plans(hour, id)...)
		}
		all, uses, many := usesOf(hours, id)
		alone, known := taken.Alone[id]
		one := Sends{Calls: often, Hours: many, Plans: slices.Compact(slices.Sorted(slices.Values(shapes)))}
		if !known && all.Calls == 0 {
			one.uncounted = true
			each[id] = one
			continue
		}
		one.Alone = known && (common[id] || all.Calls == 0)
		costs := make([]Cost, len(hours))
		for i, use := range uses {
			switch {
			case one.Alone:
				costs[i] = alone
			case use.Calls > 0:
				costs[i] = Cost{use.pagesEach(), use.workEach()}
			default:
				costs[i] = Cost{all.pagesEach(), all.workEach()}
			}
		}
		middle := medianCost(costs)
		one.Pages, one.WorkMs = middle.Pages, middle.WorkMs
		each[id] = one
		for i := range costs {
			costs[i] = Cost{often * costs[i].Pages, often * costs[i].WorkMs}
		}
		caused[id] = costs
	}
	return summed(each, caused, len(hours))
}

func everySent(hours []Hour) sent {
	each, caused := map[string]Sends{}, map[string][]Cost{}
	ids := map[string]bool{}
	for _, hour := range hours {
		for id := range hour.Every {
			ids[id] = true
		}
	}
	for id := range ids {
		all, uses, many := usesOf(hours, id)
		if all.Calls == 0 {
			continue
		}
		requests, plans := 0.0, []string(nil)
		for i, hour := range hours {
			plans = append(plans, hour.Every[id].Plans...)
			if uses[i].Calls > 0 {
				requests += max(1, float64(hour.Sent))
			}
		}
		var often []float64
		costs, calls := make([]Cost, len(hours)), make([]Cost, len(hours))
		for i, use := range uses {
			of := max(1, float64(hours[i].Sent))
			if use.Calls == 0 {
				use, of = all, requests
			}
			often = append(often, use.Calls/of)
			calls[i] = Cost{use.pagesEach(), use.workEach()}
			costs[i] = Cost{use.Pages / of, use.work() / of}
		}
		middle, together := medianCost(calls), medianCost(costs)
		each[id] = Sends{Calls: Median(often), Pages: middle.Pages, WorkMs: middle.WorkMs, Hours: many, Plans: slices.Compact(slices.Sorted(slices.Values(plans))), caused: &together}
		caused[id] = costs
	}
	return summed(each, caused, len(hours))
}

func compared(of Word, before, after sent) Request {
	r := Request{
		Of: of, RequestOriginalMs: before.requestMs, RequestHeadMs: after.requestMs,
		PagesOriginal: before.pages, PagesHead: after.pages, WorkOriginalMs: before.work, WorkHeadMs: after.work, Aside: asideOf(before, after),
	}
	ids := slices.Concat(slices.Collect(maps.Keys(before.each)), slices.Collect(maps.Keys(after.each)))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		original, there := before.each[id]
		head, here := after.each[id]
		if why := differ(original, head, there, here); why != "" {
			pair := Pair{ID: id, Why: why}
			if there {
				pair.Original = &original
			}
			if here {
				pair.Head = &head
			}
			r.Differ = append(r.Differ, pair)
		}
	}
	r.both = len(before.each) > 0 && len(after.each) > 0
	r.Longer, r.MorePages = r.WorkHeadMs > (1+tenth)*r.WorkOriginalMs, r.PagesHead > (1+tenth)*r.PagesOriginal
	return r.judged(!r.Longer && !r.MorePages)
}

func (r Request) judged(within bool) Request {
	uncounted := slices.ContainsFunc(r.Differ, func(pair Pair) bool { return pair.Why == neverCounted })
	r.Pass, r.Uncounted = r.both && within && !uncounted, r.both && within && uncounted
	return r
}

func (r Request) ranAlone() Request {
	r.Alone = true
	return r.judged(!worseAlone(r.PagesOriginal, r.PagesHead, r.WorkOriginalMs, r.WorkHeadMs))
}

func worseAlone(pages, pagesHead, work, workHead float64) bool {
	return overPages(pages, pagesHead) || longerThan(work, workHead)
}

func differ(original, head Sends, there, here bool) Word {
	switch {
	case here && head.uncounted:
		return neverCounted
	case !here:
		return onlyOriginal
	case !there:
		return onlyHead
	case !samePlans(original.Plans, head.Plans) && dearer(original, head):
		return dearerPlan
	case !samePlans(original.Plans, head.Plans):
		return anotherPlan
	case head.Calls > (1+tenth)*original.Calls:
		return moreCalls
	case head.Pages > (1+tenth)*original.Pages || head.WorkMs > (1+tenth)*original.WorkMs:
		return dearerCall
	case dearer(original, head):
		return moreTogether
	case original.Hours < countedRuns || head.Hours < countedRuns:
		return notEachHour
	}
	return ""
}

const (
	thenOriginals Word = "with the statistics that the original build began with it runs the plan of the original build"
	thenAnother   Word = "with the statistics that the original build began with it runs a third plan"
	thenTheSame   Word = "with the statistics that the original build began with it runs the plan that it runs now"
	thenUnasked   Word = "nobody asked for its plan with the statistics that the original build began with"
)

func plansAtStart(verdicts []Verdict, items []Item) {
	asked, then := map[string]bool{}, map[string][]string{}
	for _, item := range items {
		if item.Otherwise == nil {
			continue
		}
		for id := range item.Plans {
			asked[id] = true
		}
		for id, shape := range item.Otherwise {
			then[id] = append(then[id], shape)
		}
	}
	for _, verdict := range verdicts {
		for _, request := range verdict.Requests {
			for i, pair := range request.Differ {
				if pair.Why != anotherPlan && pair.Why != dearerPlan {
					continue
				}
				why := thenTheSame
				switch shapes := then[pair.ID]; {
				case !asked[pair.ID]:
					why = thenUnasked
				case slices.ContainsFunc(shapes, func(shape string) bool { return slices.Contains(pair.Original.Plans, shape) }):
					why = thenOriginals
				case len(shapes) > 0:
					why = thenAnother
				}
				request.Differ[i].AtStart = why
			}
		}
	}
}

func asideOf(before, after sent) (all []Pair) {
	ids := slices.Concat(slices.Collect(maps.Keys(before.aside)), slices.Collect(maps.Keys(after.aside)))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		pair := Pair{ID: id}
		original, there := before.aside[id]
		if there {
			pair.Original = &original
		}
		head, here := after.aside[id]
		if here {
			pair.Head = &head
		}
		switch {
		case !there:
			pair.Why = onlyHead
		case !here:
			pair.Why = onlyOriginal
		case dearer(original, head):
			pair.Why = moreTogether
		}
		all = append(all, pair)
	}
	return all
}

func (p Pair) dearer() bool { return p.Why == onlyHead || p.Why == moreTogether }

func dearerIn(aside []Pair) bool { return slices.ContainsFunc(aside, Pair.dearer) }

func (r Request) dearerAside() bool {
	if !r.Alone {
		return dearerIn(r.Aside)
	}
	return worseAside(r.Aside)
}

func worseAside(aside []Pair) bool {
	var was, is Sends
	for _, pair := range aside {
		if pair.Original != nil {
			was = was.and(*pair.Original)
		}
		if pair.Head != nil {
			is = is.and(*pair.Head)
		}
	}
	pages, work := was.takes()
	pagesHead, workHead := is.takes()
	return worseAlone(pages, pagesHead, work, workHead)
}

// Rare counts the families that the hours held no request of, and in which of them the later build takes over a
// tenth longer, or the original one, and in which the later build reads over a tenth more pages.
type Rare struct {
	Families  int `json:"families"`
	Longer    int `json:"over_a_tenth_longer"`
	Shorter   int `json:"over_a_tenth_shorter"`
	MorePages int `json:"over_a_tenth_more_pages"`
}

func rareIn(verdicts []Verdict) (rare Rare) {
	seen := map[Word]bool{}
	for _, v := range verdicts {
		for _, one := range v.Requests {
			if !one.Alone || seen[one.Of] {
				continue
			}
			seen[one.Of] = true
			rare.Families++
			if one.Longer {
				rare.Longer++
			}
			if one.WorkOriginalMs > (1+tenth)*one.WorkHeadMs {
				rare.Shorter++
			}
			if one.MorePages {
				rare.MorePages++
			}
		}
	}
	return rare
}

func (r Rare) byChance() bool {
	n, share, ways := r.Longer+r.Shorter, 0.0, 1.0
	for k := range n + 1 {
		if k >= r.Longer {
			share += ways
		}
		ways *= float64(n-k) / float64(k+1)
	}
	return share >= rareByChance*math.Pow(2, float64(n))
}

const rareByChance = 0.01

func weighed(hours []Hour, weights map[string]float64, common map[string]bool) sent {
	var parts []Taken
	var often []float64
	for _, subject := range slices.Sorted(maps.Keys(weights)) {
		parts, often = append(parts, hours[len(hours)-1].Requests[subject]), append(often, weights[subject])
	}
	one := together(parts, often)
	all := sendsOf(hours, one, common, func(hour Hour, id string) []string {
		for subject := range weights {
			if one, known := hour.Statements[subject][id]; known && len(one.Plans) > 0 {
				return one.Plans
			}
		}
		return hour.Every[id].Plans
	})
	all.requestMs, all.aside = one.RequestMs, maps.Clone(one.Aside)
	maps.DeleteFunc(all.aside, func(id string, _ Sends) bool { _, counts := one.Calls[id]; return counts })
	return all
}

func partsOf(hour Hour, subject string) (weights map[string]float64, routes map[string]float64) {
	many, all := map[string]float64{}, 0.0
	for _, taken := range hour.Requests {
		many[taken.Route.Name]++
	}
	routes = map[string]float64{}
	for route, asked := range hour.Asked {
		if hour.Families[route] == subject {
			routes[route], all = float64(asked), all+float64(asked)
		}
	}
	for route := range routes {
		if all == 0 {
			routes[route] = 1 / float64(len(routes))
			continue
		}
		if routes[route] /= all; routes[route] == 0 {
			delete(routes, route)
		}
	}
	weights = map[string]float64{}
	for name, taken := range hour.Requests {
		if part := routes[taken.Route.Name]; taken.Route.Name == subject {
			weights[name] = 1 / many[subject]
		} else if part > 0 {
			weights[name] = part / many[taken.Route.Name]
		}
	}
	return weights, routes
}

func inBoth(one, other []Hour) []Hour {
	one = slices.Clone(one)
	last, requests := len(one)-1, other[len(other)-1].Requests
	one[last].Requests = maps.Clone(one[last].Requests)
	for name, taken := range one[last].Requests {
		if theirs, known := requests[name]; known {
			one[last].Requests[name] = taken.with(theirs)
		}
	}
	return one
}

func requestsOf(original, head []Hour, subject string, confirmed map[string]string) []Request {
	one, known := requestOf(original, head, subject, confirmed)
	if known && one.Share+atRounding >= nearlyAll {
		return []Request{one}
	}
	all := []Request{everyRequest(original, head)}
	if known {
		all = append([]Request{one}, all...)
	}
	return all
}

func requestOf(original, head []Hour, subject string, confirmed map[string]string) (one Request, known bool) {
	original, head = inBoth(original, head), inBoth(head, original)
	before, after := original[len(original)-1], head[len(head)-1]
	sender, weights, routes := byRoute, map[string]float64{subject: 1}, map[string]float64{}
	if _, own := after.Requests[subject]; !own {
		if after.Families[subject] == "" {
			sender = byFamily
		}
		weights, routes = partsOf(after, subject)
	}
	maps.DeleteFunc(weights, func(name string, _ float64) bool { _, sent := before.Requests[name]; return !sent })
	if len(weights) == 0 {
		return Request{}, false
	}
	common := commonOf(sender, before, after)
	maps.Copy(common, unexplained(original))
	maps.Copy(common, unexplained(head))
	was, is := weighed(original, weights, common), weighed(head, weights, common)
	if len(was.each)+len(is.each) == 0 {
		return Request{}, false
	}
	one = compared(Word(subject), was, is)
	for _, name := range slices.Sorted(maps.Keys(weights)) {
		one.Share += weights[name]
		delete(routes, after.Requests[name].Route.Name)
	}
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		if confirmed[route] == "" {
			one.LeftOut = append(one.LeftOut, route)
			continue
		}
		one.Share, one.Confirmed = one.Share+routes[route], append(one.Confirmed, route)
	}
	return one, true
}

func everyRequest(original, head []Hour) Request {
	before, after := everySent(original), everySent(head)
	all := compared(wholeDatabase, before, after)
	all.Pass = len(before.each) > 0 && len(after.each) > 0
	var without, added Sends
	all.Differ = slices.DeleteFunc(all.Differ, func(pair Pair) bool {
		switch {
		case pair.Original == nil:
			added = added.and(*pair.Head)
		case pair.Head == nil:
			without = without.and(*pair.Original)
		case dearer(*pair.Original, *pair.Head):
			all.Pass = false
		default:
			return pair.Why != dearerCall && pair.Why != anotherPlan && pair.Why != notEachHour
		}
		return false
	})
	all.Pass = all.Pass && !dearer(without, added)
	return all
}
