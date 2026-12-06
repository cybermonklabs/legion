package main

import "time"

// The mix document (K3 of dispatch://INFRA-7159's plan): one named day of production's requests,
// written by mix-fetch from the request-log view and read by run -source mix, the judge and the
// access probe. It holds no caller login, session id, address, host or query text: keys and uuids
// only. The JSON is uploaded as a file artifact; its markdown rendering (MIX.md) holds the tables
// and names the JSON's sha256.

// mixSchema is the version of mixDocument's shape.
const mixSchema = 1

// The sample mix-fetch reads the day's shape from: one window of mixSampleWindow at a random
// offset in each slot of mixSampleSlot, drawn from mixSampleSeed.
const (
	mixSampleWindows = 96
	mixSampleWindow  = 60 * time.Second
	mixSampleSlot    = 15 * time.Minute
	mixSampleSeed    = 20261201
)

// mixMarkdownMax is the bound of MIX.md's bytes.
const mixMarkdownMax = 1 << 20

// mixDocument is mix-<day>.json.
type mixDocument struct {
	Schema int `json:"schema"`
	// FamiliesVersion is the version of the classifier's table (familiesVersion) that classed
	// each route.
	FamiliesVersion int         `json:"families_version"`
	Source          mixSource   `json:"source"`
	Totals          mixTotals   `json:"totals"`
	Hours           mixHours    `json:"hours"`
	Routes          []mixRoute  `json:"routes"`
	Sockets         []mixSocket `json:"sockets"`
	Sessions        mixSessions `json:"sessions"`
}

// mixHours are a count for each UTC hour, index 0 for 00Z.
type mixHours [24]float64

// mixSource is what the mix was read from and how much of it was read.
type mixSource struct {
	// View is the request-log view's resource name.
	View string `json:"view"`
	// From and To are the day's UTC bounds, [From, To).
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Filter string    `json:"filter"`
	Sample mixSample `json:"sample"`
	// PagesRead and LinesRead are what every read of the day read, the exact counts' reads
	// included.
	PagesRead int64 `json:"pages_read"`
	LinesRead int64 `json:"lines_read"`
	// Complete is whether every page of every window was read; a mix with it false is no mix a
	// run reads.
	Complete bool `json:"complete"`
	// SHA256 is the hex sha256 of the document's canonical JSON with this field empty.
	SHA256 string `json:"sha256"`
}

// mixSample is the sample of windows the day's shape comes from.
type mixSample struct {
	Windows       int   `json:"windows"`
	WindowSeconds int   `json:"window_seconds"`
	SlotSeconds   int   `json:"slot_seconds"`
	Seed          int64 `json:"seed"`
	// Starts are the windows' starts, in order.
	Starts []time.Time `json:"starts"`
	// Weight is the day's length over the sampled length: a sampled line stands for Weight lines.
	Weight float64 `json:"weight"`
}

// mixTotals are the day's two totals, each with its own denominator (F-dispatch-server-419).
type mixTotals struct {
	// RequestLines is the day's estimated request lines: the sample's lines times its weight.
	RequestLines float64 `json:"request_lines"`
	// LogEntries is the container's log entries of every kind over the same day, from Cloud
	// Monitoring's LogEntriesMetric.
	LogEntries       int64  `json:"log_entries"`
	LogEntriesMetric string `json:"log_entries_metric"`
}

// mixBasis is where a route's daily count comes from.
type mixBasis string

const (
	// mixBasisSample is the sample's lines times its weight.
	mixBasisSample mixBasis = "sample"
	// mixBasisExact is a read of every request line of the route over the whole day, made for a
	// route whose sampled estimate is under mixExactBelow a day.
	mixBasisExact mixBasis = "exact"
)

// mixExactBelow is the sampled daily estimate under which mix-fetch counts a route exactly.
const mixExactBelow = 3000

// mixRoute is one (method, route) of the day.
type mixRoute struct {
	Method string `json:"method"`
	// Route is the mount's pattern, as the request line names it.
	Route  string      `json:"route"`
	Family routeFamily `json:"family"`
	Kind   routeKind   `json:"kind"`
	// RequestsPerDay is the day's count, from Basis; RequestsPerHour the same by UTC hour.
	RequestsPerDay  float64  `json:"requests_per_day"`
	Basis           mixBasis `json:"basis"`
	RequestsPerHour mixHours `json:"requests_per_hour"`
	// Statuses are the day's requests by status class ("1xx" to "5xx"); NotModifiedShare is the
	// share of them answered 304.
	Statuses         map[string]float64 `json:"statuses"`
	NotModifiedShare float64            `json:"not_modified_share"`
	// Conditional is whether production answered the route 304 in the day.
	Conditional bool `json:"conditional"`
	// CallerKinds are the day's requests by the line's caller_kind (user, session, token,
	// service, broker-token, shared-token, anonymous).
	CallerKinds map[string]float64 `json:"caller_kinds"`
	// UserAgents are the day's requests by user-agent product and version.
	UserAgents []mixAgent `json:"user_agents"`
	Peers      mixPeers   `json:"peers"`
	// Keys are the key spread of each hole of the route's path.
	Keys []mixKeySpread `json:"keys,omitempty"`
	// AnswerBytes are the quantiles of the bytes the route answered.
	AnswerBytes mixBytes `json:"answer_bytes"`
	// Forms are the counts of each form of a route whose forms differ in cost and share one label
	// (routeForms).
	Forms []mixForm `json:"forms,omitempty"`
	// Modeled are the facts the line does not hold and the replay models for the route.
	Modeled []mixModeled `json:"modeled,omitempty"`
	// SearchShapes are a search route's requests by the line's search_shape; its search_key is
	// never kept.
	SearchShapes map[string]float64 `json:"search_shapes,omitempty"`
}

// mixAgent is the requests of one user-agent product and version, and how many callers sent
// them.
type mixAgent struct {
	Product  string  `json:"product"`
	Version  string  `json:"version"`
	Requests float64 `json:"requests"`
	Callers  int     `json:"callers"`
}

// mixCount is a count of requests and of the distinct callers that sent them.
type mixCount struct {
	Requests float64 `json:"requests"`
	Callers  int     `json:"callers"`
}

// mixAvailability says whether a source of the named day records a fact.
type mixAvailability string

// mixUnavailable marks a fact no source of the named day records.
const mixUnavailable mixAvailability = "unavailable"

// mixPeers are the route's peers (P-dispatch-server-195 item 6).
type mixPeers struct {
	// Agents are by user-agent product and version: the CLI, Oh My Pi, pi-envoy, the daemon, the
	// listener.
	Agents []mixAgent `json:"agents"`
	// CallerKinds are by the line's caller_kind; Credentials by its credential cut to the kind
	// before its first colon, since the rest names a holder (accesslog.Note).
	CallerKinds map[string]mixCount `json:"caller_kinds"`
	Credentials map[string]mixCount `json:"credentials"`
	// RoomSchema is the room clients' schema_version and schema_creatable of the /ws/doc/{room}
	// query, and Issuer a credential's issuer: the request line holds the path without its query
	// and names no issuer, so both are mixUnavailable for a day the line was the source of.
	RoomSchema mixAvailability `json:"room_schema"`
	Issuer     mixAvailability `json:"issuer"`
}

// mixKeySpread is the spread of the keys one hole of a path took: the top keys with their
// weights, then how many keys were distinct and the weight of the rest.
type mixKeySpread struct {
	// Hole is the path's wildcard ("key", "id", "session_id").
	Hole       string         `json:"hole"`
	Top        []mixKeyWeight `json:"top"`
	Distinct   int            `json:"distinct"`
	RestWeight float64        `json:"rest_weight"`
}

// mixKeyWeight is one key (an issue key or a uuid) and its share of the hole's requests.
type mixKeyWeight struct {
	Key    string  `json:"key"`
	Weight float64 `json:"weight"`
}

// mixBytes are quantiles of answer bytes.
type mixBytes struct {
	P50 int64 `json:"p50"`
	P95 int64 `json:"p95"`
}

// mixForm is the count of one form of a route, for the day and for each UTC hour.
type mixForm struct {
	Form    string   `json:"form"`
	PerDay  float64  `json:"per_day"`
	PerHour mixHours `json:"per_hour"`
}

// mixModeled is a fact of a request the line does not hold, which the replay models.
type mixModeled string

const (
	mixModeledQuery      mixModeled = "query"
	mixModeledBody       mixModeled = "body"
	mixModeledSearchText mixModeled = "search_text"
)

// mixSocket is one websocket route's connections over the day.
type mixSocket struct {
	Route string `json:"route"`
	// EndedPerDay is the connections whose line, written as each ends, falls in the day.
	EndedPerDay float64 `json:"ended_per_day"`
	// MeanConcurrent is the sum of their lifetimes over the day's length.
	MeanConcurrent     float64 `json:"mean_concurrent"`
	LifetimeP50Seconds float64 `json:"lifetime_p50_seconds"`
	LifetimeP95Seconds float64 `json:"lifetime_p95_seconds"`
}

// mixSessionsMetric is the Cloud Monitoring series mixSessions reads, of the listener's job
// envoy-listener.
const mixSessionsMetric = "prometheus.googleapis.com/envoy_active_sessions/gauge"

// mixSessions are the live sessions and the answers polls of the day and of each UTC hour.
type mixSessions struct {
	Metric string             `json:"metric"`
	Day    mixSessionStat     `json:"day"`
	Hours  [24]mixSessionStat `json:"hours"`
}

// mixSessionStat is the live sessions' mean and peak over a span, and the answers polls a second.
type mixSessionStat struct {
	Mean                  float64 `json:"mean"`
	Peak                  float64 `json:"peak"`
	AnswersPollsPerSecond float64 `json:"answers_polls_per_second"`
}
