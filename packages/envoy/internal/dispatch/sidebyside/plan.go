package sidebyside

import (
	"cmp"
	"maps"
	"math"
	"slices"
)

// PlanForm is the version of a plan's file.
const PlanForm = 1

// Plan is what the recorder is told of production's requests (INFRA-7159's mix): for each route the
// shares its requests were made in, and none of the values they named. Every text of it is one of a
// closed set that this program holds.
type Plan struct {
	Form int `json:"form"`
	// Mix is the sha256 of the mix's file.
	Mix    string      `json:"mix_sha256"`
	Routes []PlanRoute `json:"routes"`
	// Mixed counts the mix's routes.
	Mixed   int     `json:"mixed_routes"`
	LeftOut LeftOut `json:"left_out"`
}

// LeftOut counts what a mix holds and its plan does not. It names none of it: a text that no
// declaration holds can be a production value.
type LeftOut struct {
	// Routes are those that neither the checkout's API documents nor MixedElsewhere hold, and Answers
	// the answers the mix counts of them.
	Routes  int `json:"routes"`
	Answers int `json:"answers"`
	// PathValues are the values the mix names of its wildcards, of which the plan keeps the weights.
	PathValues int `json:"path_values"`
	// Wildcards, CallerKinds, SearchShapes and StatusClasses are those that no closed set holds, each
	// counted once for each route: the plan keeps their share under Other.
	Wildcards     int `json:"wildcards"`
	CallerKinds   int `json:"caller_kinds"`
	SearchShapes  int `json:"search_shapes"`
	StatusClasses int `json:"status_classes"`
	// QueryForms are the forms of a route's query, which the plan does not hold: each request carries
	// the query of the route's own valid request.
	QueryForms int `json:"query_forms"`
}

// PlanRoute is one route's shares, each a part of 1.
type PlanRoute struct {
	Method  string     `json:"method"`
	Pattern string     `json:"pattern"`
	Holes   []PlanHole `json:"holes,omitempty"`
	// Callers are the shares of MixCallers, and Searches those of MixSearches.
	Callers     map[string]float64 `json:"callers"`
	Searches    map[string]float64 `json:"searches,omitempty"`
	NotModified float64            `json:"not_modified"`
	// Statuses counts the answers by status class.
	Statuses map[string]int `json:"statuses"`
}

// Name is the route's "METHOD pattern".
func (r PlanRoute) Name() string { return r.Method + " " + r.Pattern }

// PlanHole is one wildcard of the pattern: Weights are the shares of the values named most, the
// first the most, and Rest the share of all others.
type PlanHole struct {
	Name    string    `json:"name"`
	Weights []float64 `json:"weights"`
	Rest    float64   `json:"rest_weight"`
}

// Other stands, in a plan, for each text of a mix that is in no closed set of the plan's.
const Other = "other"

// MixCallers is, for each caller kind a mix names, the callers of the worlds that can stand for it: the
// first of them that the route answers does. A mix's kind says how a request proved its caller, and not
// what the credential may do, so a route that only a daemon's or a CI job's token may call takes that.
var MixCallers = map[string][]string{
	"user":         {"cookie", "iap"},
	"session":      {"session-own", "daemon"},
	"token":        {"personal-person", "personal-person-approve"},
	"broker-token": {"session-own", "daemon", "results", "read-only", "roster-reader", "service-only"},
	"service":      {"service-account-listed"},
	"shared-token": {"shared"},
	"anonymous":    {CallerNone},
}

// MixSearch is what a search of one of a mix's shapes asks: keywords alone, within a project, at a
// past time, or no words at all.
type MixSearch struct{ Keywords, Scoped, Past, NoWords bool }

// MixSearches are the search shapes a mix names. A search that was answered by keywords alone because
// no embedding came asked no less than one that was not.
var MixSearches = map[string]MixSearch{
	"keyword":              {Keywords: true},
	"keyword-degraded":     {},
	"meaning-every":        {},
	"meaning-scoped":       {Scoped: true},
	"meaning-as-of":        {Past: true},
	"meaning-as-of-scoped": {Past: true, Scoped: true},
	"none":                 {NoWords: true},
}

// MixStatuses are the status classes a mix counts.
var MixStatuses = []string{"1xx", "2xx", "3xx", "4xx", "5xx"}

// MixedElsewhere are the routes a mix can hold that no server of the run mounts, each with why.
var MixedElsewhere = map[string]string{
	"GET unmatched":                 "a request no route takes",
	"POST unmatched":                "a request no route takes",
	"PUT unmatched":                 "a request no route takes",
	"PATCH unmatched":               "a request no route takes",
	"DELETE unmatched":              "a request no route takes",
	"GET /auth/callback":            elsewhere,
	"GET /auth/start":               elsewhere,
	"GET /auth/whoami":              elsewhere,
	"GET /api/github/rest/":         elsewhere,
	"POST /api/v2/rum/forward":      elsewhere,
	"GET /api/v1/delivery/pipeline": elsewhere,
	"GET /api/v1/delivery/timeline": elsewhere,
}

const elsewhere = "envoy-dispatch's own wiring mounts it beside package api's routes, and the run serves those alone"

// PlannedRequest is one request of a route's plan: the rank of the item each hole names, 0 for the
// one named most, the caller kind, the search's shape, and whether it repeats an earlier read under
// the tag that read was answered.
type PlannedRequest struct {
	Ranks       map[string]int
	Caller      string
	Search      string
	Conditional bool
}

// Requests splits count requests by the route's shares. Each caller kind and each search shape that
// has a share gets one request at least, and each dimension is dealt in an order of its own, so that no
// caller only ever names the item named most.
func (r PlanRoute) Requests(count int) []PlannedRequest {
	planned := make([]PlannedRequest, count)
	steps := stepsOf(count)
	dimension := 0
	deal := func(values []int, set func(request *PlannedRequest, value int)) {
		step := steps[dimension%len(steps)]
		dimension++
		for k := range planned {
			set(&planned[k], values[k*step%count])
		}
	}
	for _, hole := range r.Holes {
		deal(hole.ranks(count), func(request *PlannedRequest, rank int) {
			if request.Ranks == nil {
				request.Ranks = map[string]int{}
			}
			request.Ranks[hole.Name] = rank
		})
	}
	named := func(shares map[string]float64, set func(request *PlannedRequest, name string)) {
		names := slices.Sorted(maps.Keys(shares))
		if len(names) == 0 {
			return
		}
		weights := make([]float64, len(names))
		for k, name := range names {
			weights[k] = shares[name]
		}
		deal(spread(apportion(weights, count, true)), func(request *PlannedRequest, at int) { set(request, names[at]) })
	}
	named(r.Callers, func(request *PlannedRequest, name string) { request.Caller = name })
	named(r.Searches, func(request *PlannedRequest, name string) { request.Search = name })
	conditional := int(math.Round(r.NotModified * float64(count)))
	if r.NotModified > 0 {
		conditional = min(max(conditional, 1), count-1)
	}
	for k := count - conditional; k < count; k++ {
		planned[k].Conditional = true
	}
	return planned
}

// ranks are the ranks count requests name: the values named most in their shares, and each other
// value once.
func (h PlanHole) ranks(count int) []int {
	counts := apportion(append(slices.Clone(h.Weights), h.Rest), count, false)
	last := len(h.Weights)
	ranks := spread(counts[:last])
	for k := range counts[last] {
		ranks = append(ranks, last+k)
	}
	return ranks
}

// spread lists each index as often as its count.
func spread(counts []int) []int {
	var values []int
	for at, count := range counts {
		for range count {
			values = append(values, at)
		}
	}
	return values
}

// apportion splits count by the weights, by largest remainder; where each is set, each weight above
// 0 gets one at least. With no weight above 0 the first gets all.
func apportion(weights []float64, count int, each bool) []int {
	counts := make([]int, len(weights))
	total := 0.0
	for _, weight := range weights {
		total += max(weight, 0)
	}
	if total == 0 {
		counts[0] = count
		return counts
	}
	left := count
	remainders := make([]float64, len(weights))
	for k, weight := range weights {
		exact := max(weight, 0) / total * float64(count)
		counts[k] = int(exact)
		remainders[k] = exact - float64(counts[k])
		left -= counts[k]
	}
	order := make([]int, len(weights))
	for k := range order {
		order[k] = k
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(remainders[b], remainders[a]) })
	for k := 0; k < left; k++ {
		counts[order[k%len(order)]]++
	}
	if !each {
		return counts
	}
	for k, weight := range weights {
		if weight <= 0 || counts[k] > 0 {
			continue
		}
		most := slices.Index(counts, slices.Max(counts))
		if counts[most] > 1 {
			counts[most]--
			counts[k]++
		}
	}
	return counts
}

// stepsOf are steps that each visit every one of count places.
func stepsOf(count int) []int {
	var steps []int
	for step := 1; step < max(count, 2); step++ {
		if divisor(step, count) == 1 {
			steps = append(steps, step)
		}
	}
	return steps
}

func divisor(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}
