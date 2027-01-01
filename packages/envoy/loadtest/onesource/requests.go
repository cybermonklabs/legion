package onesource

import (
	"cmp"
	"maps"
	"slices"
)

// Route is a route of the server with the family to which its requests belong.
type Route struct {
	Name   string `json:"name"`
	Family string `json:"family"`
}

// Taken is what one request takes when it runs alone: how often it runs each statement, and what one
// call of it takes then. What the triggers run at the end of a transaction counts too. Commits are the
// statements by which it ends one. RequestMs is the time of the whole request, which also holds what no
// statement shows.
type Taken struct {
	Route     Route              `json:"route,omitzero"`
	Calls     map[string]float64 `json:"calls"`
	Alone     map[string]Cost    `json:"alone,omitempty"`
	Commits   []string           `json:"commits,omitempty"`
	RequestMs float64            `json:"request_ms,omitempty"`
}

// Cost is what one call of a statement takes, without the reads from disk and the waits for locks.
type Cost struct {
	Pages  float64 `json:"pages"`
	WorkMs float64 `json:"work_ms"`
}

// together is the one request that these make, each as often as its weight says.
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
	}
	for id, cost := range sum.Alone {
		sum.Alone[id] = Cost{cost.Pages / alone[id], cost.WorkMs / alone[id]}
	}
	return sum
}

// Request is what one request takes of the database in both builds: the calls that it makes when it
// runs alone, each with the pages and the time that one call takes on average under the load. A commit,
// and a statement that several families send, counts with what it takes where the request runs alone:
// the many cheap calls of the others would hide a dear one. Share is the part of a family's requests
// that it stands for. The two times of the whole request decide nothing. Uncounted says that it would
// pass if it took nothing for a statement of the head of which nobody knows what it takes.
type Request struct {
	Of             Word    `json:"of"`
	Pass           bool    `json:"pass"`
	Uncounted      bool    `json:"uncounted,omitempty"`
	Share          float64 `json:"share,omitempty"`
	PagesOriginal  float64 `json:"pages_original"`
	PagesHead      float64 `json:"pages_head"`
	WorkOriginalMs float64 `json:"work_original_ms"`
	WorkHeadMs     float64 `json:"work_head_ms"`

	RequestOriginalMs float64 `json:"request_original_ms,omitempty"`
	RequestHeadMs     float64 `json:"request_head_ms,omitempty"`

	Differ []Pair `json:"differ,omitempty"`
}

// Pair is one statement that the two builds do not send or run alike.
type Pair struct {
	ID       string `json:"id"`
	Why      Word   `json:"why"`
	Original *Sends `json:"original,omitempty"`
	Head     *Sends `json:"head,omitempty"`
}

// Sends is how one build sends a statement: how often for one request, and what one call takes.
type Sends struct {
	Calls  float64  `json:"calls"`
	Pages  float64  `json:"pages"`
	WorkMs float64  `json:"work_ms"`
	Alone  bool     `json:"alone,omitempty"`
	Plans  []string `json:"plans,omitempty"`

	uncounted bool
}

const (
	onlyOriginal Word = "only the original build sends it"
	onlyHead     Word = "only the head sends it"
	anotherPlan  Word = "it runs another plan"
	dearerCall   Word = "one call of it takes over a tenth more"
	moreCalls    Word = "one request sends it more often"
	moreTogether Word = "its calls of one request take over a tenth more together"
	neverCounted Word = "a request of the head sends it, and nobody knows what it takes"

	wholeDatabase Word = "every statement of the database"

	// tooLittle is the share of all statements under which one statement is not asked by itself.
	tooLittle = 0.001

	// nearlyAll is the share of a family's requests that the program has to send to speak for it.
	nearlyAll  = 0.9
	atRounding = 1e-9
)

func (s Sends) takes() (pages, work float64) { return s.Calls * s.Pages, s.Calls * s.WorkMs }

func (s Sends) and(more Sends) Sends {
	pages, work := s.takes()
	morePages, moreWork := more.takes()
	return Sends{Calls: 1, Pages: pages + morePages, WorkMs: work + moreWork}
}

func byFamily(name string, taken Taken) string { return cmp.Or(taken.Route.Family, name) }

func byRoute(name string, taken Taken) string { return cmp.Or(taken.Route.Name, name) }

// commonOf are the statements whose mean over an hour says nothing about one of those that send them:
// each commit, and each that the requests of two families send, or of two routes where one of these is
// judged. A list that no route reads is a family and a route of its own.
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

// sendsOf gives each statement the pages and the time of one call.
func sendsOf(hours []Hour, taken Taken, common map[string]bool, plans func(Hour, string) []string) map[string]Sends {
	each := map[string]Sends{}
	for id, often := range taken.Calls {
		var all Use
		var shapes []string
		for _, hour := range hours {
			all, shapes = all.plus(hour.Every[id].Use), append(shapes, plans(hour, id)...)
		}
		alone, known := taken.Alone[id]
		one := Sends{Calls: often, Plans: slices.Compact(slices.Sorted(slices.Values(shapes)))}
		switch {
		case known && (common[id] || all.Calls == 0):
			one.Pages, one.WorkMs, one.Alone = alone.Pages, alone.WorkMs, true
		case all.Calls > 0:
			one.Pages, one.WorkMs = all.pagesEach(), all.workEach()
		default:
			one.uncounted = true
		}
		each[id] = one
	}
	return each
}

type sent struct {
	each      map[string]Sends
	requestMs float64
}

func compared(of Word, before, after sent) Request {
	r := Request{Of: of, RequestOriginalMs: before.requestMs, RequestHeadMs: after.requestMs}
	ids := slices.Concat(slices.Collect(maps.Keys(before.each)), slices.Collect(maps.Keys(after.each)))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		original, there := before.each[id]
		head, here := after.each[id]
		pages, work := original.takes()
		r.PagesOriginal, r.WorkOriginalMs = r.PagesOriginal+pages, r.WorkOriginalMs+work
		pages, work = head.takes()
		r.PagesHead, r.WorkHeadMs = r.PagesHead+pages, r.WorkHeadMs+work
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
	r.Uncounted = slices.ContainsFunc(r.Differ, func(pair Pair) bool { return pair.Why == neverCounted })
	r.Pass = len(before.each) > 0 && len(after.each) > 0 && r.PagesHead <= (1+tenth)*r.PagesOriginal && r.WorkHeadMs <= (1+tenth)*r.WorkOriginalMs
	r.Pass, r.Uncounted = r.Pass && !r.Uncounted, r.Pass && r.Uncounted
	return r
}

func differ(original, head Sends, there, here bool) Word {
	switch {
	case here && head.uncounted:
		return neverCounted
	case !here:
		return onlyOriginal
	case !there:
		return onlyHead
	case !samePlans(original.Plans, head.Plans):
		return anotherPlan
	case head.Calls > (1+tenth)*original.Calls:
		return moreCalls
	case head.Pages > (1+tenth)*original.Pages || head.WorkMs > (1+tenth)*original.WorkMs:
		return dearerCall
	}
	pages, work := original.takes()
	if pagesHead, workHead := head.takes(); pagesHead > (1+tenth)*pages || workHead > (1+tenth)*work {
		return moreTogether
	}
	return ""
}

// weighed is the request that the parts make together, each as often as its weight says.
func weighed(hours []Hour, weights map[string]float64, common map[string]bool) sent {
	var parts []Taken
	var often []float64
	for _, subject := range slices.Sorted(maps.Keys(weights)) {
		parts, often = append(parts, hours[len(hours)-1].Requests[subject]), append(often, weights[subject])
	}
	one := together(parts, often)
	return sent{requestMs: one.RequestMs, each: sendsOf(hours, one, common, func(hour Hour, id string) []string {
		for subject := range weights {
			if one, known := hour.Statements[subject][id]; known && len(one.Plans) > 0 {
				return one.Plans
			}
		}
		return hour.Every[id].Plans
	})}
}

// partsOf are the requests of a family or of a route that the program sends itself, each with its share
// of what the load sends there, and the share of all of them. Several lists of one route share what the
// route has.
func partsOf(hour Hour, subject string) (weights map[string]float64, share float64) {
	many, all := map[string]float64{}, 0.0
	for _, taken := range hour.Requests {
		many[taken.Route.Name]++
	}
	for route, asked := range hour.Asked {
		if hour.Families[route] == subject {
			all += float64(asked)
		}
	}
	weights = map[string]float64{}
	for name, taken := range hour.Requests {
		switch asked := hour.Asked[taken.Route.Name]; {
		case taken.Route.Name == subject:
			weights[name] = 1 / many[subject]
		case taken.Route.Family == subject && asked > 0:
			weights[name] = float64(asked) / all / many[taken.Route.Name]
		}
		share += weights[name]
	}
	return weights, share
}

// requestsOf are the requests by which a number is judged that the original build misses. For a list
// or a write it is its own request. For a route it is the one that its lists make together, and for a
// family the one that the routes which the program sends itself make together, each by its share of the
// load. Where these are less than nine tenths of the family, each statement that the database counted
// speaks for the rest.
func requestsOf(original, head []Hour, subject string) []Request {
	before, after := original[len(original)-1], head[len(head)-1]
	if _, own := after.Requests[subject]; own {
		common := commonOf(byRoute, before, after)
		one := map[string]float64{subject: 1}
		return []Request{compared(Word(subject), weighed(original, one, common), weighed(head, one, common))}
	}
	common := commonOf(byFamily, before, after)
	if after.Families[subject] != "" {
		common = commonOf(byRoute, before, after)
	}
	weights, share := partsOf(after, subject)
	for name := range weights {
		if _, known := before.Requests[name]; !known {
			share -= weights[name]
			delete(weights, name)
		}
	}
	var all []Request
	if len(weights) > 0 {
		one := compared(Word(subject), weighed(original, weights, common), weighed(head, weights, common))
		one.Share = share
		all = append(all, one)
	}
	if share+atRounding >= nearlyAll {
		return all
	}
	return append(all, everyRequest(original, head))
}

// everyRequest holds each statement that the database counted to the rule for one request: its calls
// for each request of the load, with their pages and their time. Those that only one build sends
// count together as one. What takes less than a trace of what all take is not asked.
func everyRequest(original, head []Hour) Request {
	counted := func(hours []Hour) map[string]Sends {
		each, requests := map[string]float64{}, 0.0
		for _, hour := range hours {
			requests += float64(hour.Sent)
			for id, one := range hour.Every {
				each[id] += one.Use.Calls
			}
		}
		for id := range each {
			each[id] /= max(1, requests)
		}
		return sendsOf(hours, Taken{Calls: each}, nil, func(hour Hour, id string) []string { return hour.Every[id].Plans })
	}
	before, after := counted(original), counted(head)
	all := compared(wholeDatabase, sent{each: before}, sent{each: after})
	pages, work := tooLittle*all.PagesOriginal, tooLittle*all.WorkOriginalMs
	over := func(was, is Sends) bool {
		pagesWas, workWas := was.takes()
		pagesIs, workIs := is.takes()
		return pagesIs > (1+tenth)*pagesWas+pages || workIs > (1+tenth)*workWas+work
	}
	all.Pass = len(before) > 0 && len(after) > 0
	var without, added Sends
	differ := all.Differ
	all.Differ = nil
	for _, pair := range differ {
		was, is := before[pair.ID], after[pair.ID]
		switch {
		case pair.Original == nil:
			added = added.and(is)
		case pair.Head == nil:
			without = without.and(was)
		case over(was, is):
			all.Pass = false
			all.Differ = append(all.Differ, pair)
			continue
		}
		if (pair.Original == nil || pair.Head == nil) && (over(Sends{}, was) || over(Sends{}, is)) {
			all.Differ = append(all.Differ, pair)
		}
	}
	all.Pass = all.Pass && !over(without, added)
	slices.SortStableFunc(all.Differ, func(a, b Pair) int { return cmp.Compare(a.ID, b.ID) })
	return all
}
