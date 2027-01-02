package main

import "time"

const (
	mixSchema       = 1
	mixAgentsSchema = 2
)

const (
	mixSampleWindows = 96
	mixSampleWindow  = 60 * time.Second
	mixSampleSlot    = 15 * time.Minute
	mixSampleSeed    = 20261201
)

const mixMarkdownMax = 1 << 20

type mixDocument struct {
	Schema          int         `json:"schema"`
	FamiliesVersion int         `json:"families_version"`
	Source          mixSource   `json:"source"`
	Totals          mixTotals   `json:"totals"`
	Hours           mixHours    `json:"hours"`
	Routes          []mixRoute  `json:"routes"`
	Sockets         []mixSocket `json:"sockets"`
	Sessions        mixSessions `json:"sessions"`
	Agents          *mixAgents  `json:"agents,omitempty"`
	JudgedFrom      string      `json:"judged_from_sha256,omitempty"`
}

type mixHours [24]float64

type mixSource struct {
	View      string           `json:"view"`
	From      time.Time        `json:"from"`
	To        time.Time        `json:"to"`
	Filter    string           `json:"filter"`
	Sample    mixSample        `json:"sample"`
	PagesRead int64            `json:"pages_read"`
	LinesRead int64            `json:"lines_read"`
	Complete  bool             `json:"complete"`
	Counter   *mixCounterCheck `json:"counter,omitempty"`
	SHA256    string           `json:"sha256"`
}

type mixSample struct {
	Windows       int         `json:"windows"`
	WindowSeconds int         `json:"window_seconds"`
	SlotSeconds   int         `json:"slot_seconds"`
	Seed          int64       `json:"seed"`
	Starts        []time.Time `json:"starts"`
	Weight        float64     `json:"weight"`
}

type mixTotals struct {
	RequestLines     float64 `json:"request_lines"`
	LogEntries       int64   `json:"log_entries"`
	LogEntriesMetric string  `json:"log_entries_metric"`
}

type mixBasis string

const (
	mixBasisSample  mixBasis = "sample"
	mixBasisExact   mixBasis = "exact"
	mixBasisCounter mixBasis = "counter"
	mixBasisAverage mixBasis = "average"
)

const mixExactBelow = 3000

type mixRoute struct {
	Method           string             `json:"method"`
	Route            string             `json:"route"`
	Family           routeFamily        `json:"family"`
	Kind             routeKind          `json:"kind"`
	RequestsPerDay   float64            `json:"requests_per_day"`
	Basis            mixBasis           `json:"basis"`
	RequestsPerHour  mixHours           `json:"requests_per_hour"`
	InHour           *mixClientCounts   `json:"in_hour,omitempty"`
	HighestDay       time.Time          `json:"highest_day,omitzero"`
	MeanInHour       *mixClientCounts   `json:"mean_in_hour,omitempty"`
	Statuses         map[string]float64 `json:"statuses"`
	NotModifiedShare float64            `json:"not_modified_share"`
	Conditional      bool               `json:"conditional"`
	CallerKinds      map[string]float64 `json:"caller_kinds"`
	UserAgents       []mixAgent         `json:"user_agents"`
	Peers            mixPeers           `json:"peers"`
	Keys             []mixKeySpread     `json:"keys,omitempty"`
	AnswerBytes      mixBytes           `json:"answer_bytes"`
	Forms            []mixForm          `json:"forms,omitempty"`
	Modeled          []mixModeled       `json:"modeled,omitempty"`
	SearchShapes     map[string]float64 `json:"search_shapes,omitempty"`
	DBMs             *mixDBMs           `json:"db_ms,omitempty"`
	Calls            *mixRouteCalls     `json:"calls,omitempty"`
	ReadForms        *mixReadForms      `json:"read_forms,omitempty"`
	TopCaller        *mixTopCaller      `json:"top_caller,omitempty"`
}

type mixDBMs struct {
	Lines   int64   `json:"lines"`
	TotalMs float64 `json:"total_ms"`
}

func (r *mixRoute) browserRequests() (browser, all float64) {
	for _, agent := range r.UserAgents {
		all += agent.Requests
		if browserProduct(agent.Product) {
			browser += agent.Requests
		}
	}
	return browser, all
}

func (r *mixRoute) browserShare() float64 {
	browser, all := r.browserRequests()
	if all == 0 {
		return 0
	}
	return browser / all
}

func (r *mixRoute) browserPeopleShare() float64 {
	people := r.CallerKinds[mixPersonKind] + r.CallerKinds[mixAnonymousKind]
	if people == 0 {
		return 0
	}
	browser, _ := r.browserRequests()
	return min(1, browser/people)
}

type mixAgent struct {
	Product  string  `json:"product"`
	Version  string  `json:"version"`
	Requests float64 `json:"requests"`
	Callers  int     `json:"callers"`
}

type mixCount struct {
	Requests float64 `json:"requests"`
	Callers  int     `json:"callers"`
}

type mixAvailability string

const mixUnavailable mixAvailability = "unavailable"

type mixPeers struct {
	Agents      []mixAgent          `json:"agents"`
	CallerKinds map[string]mixCount `json:"caller_kinds"`
	Credentials map[string]mixCount `json:"credentials"`
	RoomSchema  mixAvailability     `json:"room_schema"`
	Issuer      mixAvailability     `json:"issuer"`
}

type mixKeySpread struct {
	Hole       string         `json:"hole"`
	Top        []mixKeyWeight `json:"top"`
	Distinct   int            `json:"distinct"`
	RestWeight float64        `json:"rest_weight"`
}

type mixKeyWeight struct {
	Key    string  `json:"key"`
	Weight float64 `json:"weight"`
}

type mixBytes struct {
	P50 int64 `json:"p50"`
	P95 int64 `json:"p95"`
}

type mixForm struct {
	Form    string   `json:"form"`
	PerDay  float64  `json:"per_day"`
	PerHour mixHours `json:"per_hour"`
}

type mixModeled string

const (
	mixModeledQuery      mixModeled = "query"
	mixModeledBody       mixModeled = "body"
	mixModeledSearchText mixModeled = "search_text"
)

type mixSocket struct {
	Route              string  `json:"route"`
	EndedPerDay        float64 `json:"ended_per_day"`
	MeanConcurrent     float64 `json:"mean_concurrent"`
	LifetimeP50Seconds float64 `json:"lifetime_p50_seconds"`
	LifetimeP95Seconds float64 `json:"lifetime_p95_seconds"`
}

const mixSessionsMetric = "prometheus.googleapis.com/envoy_active_sessions/gauge"

type mixSessions struct {
	Metric string             `json:"metric"`
	Day    mixSessionStat     `json:"day"`
	Hours  [24]mixSessionStat `json:"hours"`
}

type mixSessionStat struct {
	Mean                  float64 `json:"mean"`
	Peak                  float64 `json:"peak"`
	AnswersPollsPerSecond float64 `json:"answers_polls_per_second"`
}
