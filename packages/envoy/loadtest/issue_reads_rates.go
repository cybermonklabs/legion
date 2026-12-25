package main

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The issue-read run (dispatch://INFRA-7290, plan task 6) drives Dispatch's issue reads at ten
// times production's rates of the baseline day over a copy of production's issues. Its workload
// file (issue-reads-workload.json) names each variant of R1's reads, its rate, and the targets its
// requests go to with their weights; loadgen issue-reads-rates writes it from the capture's
// access lines and the census (P3, P4, P2), and loadgen issue-reads sends it (issue_reads.go).

// issueReadsWorkload is the workload file.
type issueReadsWorkload struct {
	Baseline struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Source string `json:"source"`
	} `json:"baseline"`
	Factor   float64           `json:"factor"`
	Cohort   []string          `json:"cohort"`
	Variants []workloadVariant `json:"variants"`
}

// workloadVariant is one variant of a read: one route sent in one way. Path holds the
// placeholders {key}, {project}, {session}, {doc} (the document's reference as its weight's target
// spells it, its slug or its filename), {id} and {number}, each filled from a weight's target. A
// variant whose HiddenQuery is true is a route whose logged lines kept no query, so each target's
// traffic is sent in the one of Forms that the dry pass measured slowest there (P10, forms.json);
// a form's {cut} is the cut the dry pass chose for the target. NarrowingFilters are the members
// of the route's query that only narrow what the unfiltered form reads, which no form takes. A
// variant whose HiddenQuery is false is sent with Query as it is.
type workloadVariant struct {
	Name             string         `json:"name"`
	Method           string         `json:"method"`
	Route            string         `json:"route"`
	Path             string         `json:"path"`
	Query            string         `json:"query"`
	HiddenQuery      bool           `json:"hidden_query"`
	Forms            []string       `json:"forms"`
	NarrowingFilters []string       `json:"narrowing_filters"`
	Credential       string         `json:"credential"`
	UserAgent        string         `json:"user_agent"`
	RatePerSecond    float64        `json:"rate_per_second"`
	ExpectedStatus   int            `json:"expected_status"`
	TargetKind       string         `json:"target_kind"`
	Weights          []targetWeight `json:"weights"`
	// CallerForms is, for the v1 issue read, the query each caller of its lines sends, at the head
	// and at the base (v1IssueReadCallerForms), which each target's reads take by its callers'
	// shares (targetWeight.Callers).
	CallerForms map[string]callerForm `json:"caller_forms,omitempty"`
	// Count is the window the rate was counted over: the baseline day, the newest window for a
	// route the day holds no line of, or the census's targets for a route neither window holds a
	// line of, and whether the rate was raised to the floor.
	Count *variantCount `json:"count,omitempty"`
}

// variantCount is the window of a variant's count (the architect's decision on a route with no
// line of the baseline day, dispatch://INFRA-7290/comment/c381be50-c52c-4d97-a92b-76077602e951).
type variantCount struct {
	Window  string  `json:"window"`
	From    string  `json:"from,omitempty"`
	To      string  `json:"to,omitempty"`
	Lines   float64 `json:"weighted_lines"`
	Floored bool    `json:"floored,omitempty"`
}

// The windows a variant's count is read over.
const (
	windowBaseline = "the baseline day"
	windowRecent   = "the newest window"
	windowCensus   = "the census's targets, no line in either window"
	// windowCensusMisses is a project document route whose newest-window lines are all misses:
	// it reads the census's project documents at the floor, and its misses keep their own rate.
	windowCensusMisses = "the census's project documents, every newest-window line a miss"
	windowNone         = "no line in either window"
)

// targetWeight is one target of a variant and its weighted count, and, for the v1 issue read,
// each caller's share of the target's reads (callerShares).
type targetWeight struct {
	Target  readTarget         `json:"target"`
	Weight  float64            `json:"weight"`
	Callers map[string]float64 `json:"callers,omitempty"`
}

// callerForm is the query a caller of the v1 issue read sends at the head and at the base, "" for
// none.
type callerForm struct {
	Head string `json:"head"`
	Base string `json:"base"`
}

// The callers of the v1 issue read.
const (
	callerTodaysPage = "todays-page"
	callerNewPage    = "new-page"
	callerDispatch   = "dispatch"
	callerOther      = "other"
)

// v1IssueReadCallerForms is the query each caller of the v1 issue read sends. The pages' are the web
// app's (issuePageQuery in packages/dispatch/web/src/api/queries.ts at the head, issueQuery at the
// base): today's page reads its documents with their newest version alone at both builds and names
// its count form at the head; the new page reads the whole issue and names its own. The dispatch
// command asks for no count at either, and every other caller sends no query.
var v1IssueReadCallerForms = map[string]callerForm{
	callerTodaysPage: {Head: "artifacts=documents&referenced_by_count=stored_or_live&versions=latest", Base: "artifacts=documents&versions=latest"},
	callerNewPage:    {Head: "referenced_by_count=stored"},
	callerDispatch:   {Head: "referenced_by_count=none", Base: "referenced_by_count=none"},
	callerOther:      {},
}

// callerShares is the callers a v1 issue read line of user-agent class (userAgentClass) stands
// for, each with its share of the line: a person's browser half today's issue page and half the
// new page, since no access line tells the two pages apart (the new page is the same browser with
// issue_page=new in the page's own address, which the read's line does not keep), so each page
// sends its own form at half the browsers' rate; the dispatch command's class the dispatch
// command; every other class the caller that sends no form.
func callerShares(class string) map[string]float64 {
	switch class {
	case "browser":
		return map[string]float64{callerTodaysPage: 0.5, callerNewPage: 0.5}
	case "dispatch":
		return map[string]float64{callerDispatch: 1}
	}
	return map[string]float64{callerOther: 1}
}

// withCallers gives the v1 issue read v its callers' forms, and each of its targets its callers'
// shares of its reads from entries, the rate entries of v's window, each line's class split by
// callerShares; a target no entry names (a cohort issue the floor added) takes the shares of
// every entry of v.
func withCallers(v *workloadVariant, entries []rateEntry) {
	byTarget := map[readTarget]map[string]float64{}
	every := map[string]float64{}
	for _, e := range entries {
		if e.Variant != v.Name || e.Window != v.Count.Window {
			continue
		}
		if byTarget[e.Target] == nil {
			byTarget[e.Target] = map[string]float64{}
		}
		for caller, share := range callerShares(e.UAClass) {
			byTarget[e.Target][caller] += e.Weight * share
			every[caller] += e.Weight * share
		}
	}
	v.CallerForms = v1IssueReadCallerForms
	for index := range v.Weights {
		weights, held := byTarget[v.Weights[index].Target]
		if !held {
			weights = every
		}
		total := 0.0
		for _, weight := range weights {
			total += weight
		}
		v.Weights[index].Callers = map[string]float64{}
		for caller, weight := range weights {
			if share := math.Round(weight/total*10000) / 10000; share > 0 {
				v.Weights[index].Callers[caller] = share
			}
		}
	}
}

// readTarget is what a request reads, by its variant's target kind: an issue; an owner's list
// (OwnerKind issue, project or session, and the owner); an owner's document by reference (Ref, in
// the Spelling its line used, slug or filename, and the version Number where the route names one);
// or an artifact by its placeholder (resolved to the stack's uuid through targets.json). Every
// value is a placeholder.
type readTarget struct {
	Issue     string `json:"issue,omitempty"`
	OwnerKind string `json:"owner_kind,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Spelling  string `json:"spelling,omitempty"`
	Artifact  string `json:"artifact,omitempty"`
	Number    int    `json:"number,omitempty"`
}

// The target kinds.
const (
	targetIssue     = "issue"
	targetOwnerList = "owner_list"
	targetOwnerRef  = "owner_ref"
	targetArtifact  = "artifact"
)

// The credentials a variant is sent under: the stack's agent token, as the shared token
// production's callers send, or the stack's header sign-in as a person, for the routes whose read
// needs a person's scope.
const (
	credentialAgent  = "agent"
	credentialPerson = "person"
)

// issueReadsAgentProduct is the product of every user agent the driver sends, so each variant's
// lines are told apart by theirs (P5): loadgen-issue-reads/<variant>.
const issueReadsAgentProduct = "loadgen-issue-reads"

// cutPlaceholder is a form's cut, which the dry pass fills for each target (P10).
const cutPlaceholder = "{cut}"

// issueReadV2Includes is every include= member of GET /api/v2/issues/{key} (issueReadV2Query): a
// member that only adds a part to the answer, taken all together and none (P10).
const issueReadV2Includes = "blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion"

// variantSpec is one variant as the builder knows it, before the lines give it a rate and
// targets.
type variantSpec struct {
	name, route, path, query string
	forms, narrowing         []string
	credential, kind         string
	// daemon marks a variant fed by the lines of GET /api/v1/issues/{key} whose user agent starts
	// legion-daemon/: the daemon's boot read and children read, which did not exist on the
	// baseline day and take the reads #6661 moved to them (P3).
	daemon bool
}

// The forms of P10, by the members each route declares: a cut of a route that answers one; the
// v1 text and version reads' blocks=true and a version's download; the version reads' blocks with
// their plan tasks' identities, as the Legion daemon reads a plan; the v2 rows' include= members
// in each combination; a page at its default, at its largest, and the page after its largest (a
// deep offset is read and passed over before the page); a versions list in its one sort; an issue's
// document list with each document's newest version alone, as the web app reads it; an issue's or a
// project's document list with its deleted documents (include_deleted=true).
var (
	formsAtACut       = []string{"", "as_of=" + cutPlaceholder}
	formsListAtACut   = []string{"", "as_of=" + cutPlaceholder, "include_deleted=true"}
	formsIssueList    = []string{"", "versions=latest", "as_of=" + cutPlaceholder, "include_deleted=true"}
	formsTextV1       = []string{"", "blocks=true"}
	formsVersionV1    = []string{"", "blocks=true", "blocks=true&task-identities=true", "download=true"}
	formsV2ListPage   = []string{"", "limit=200", "limit=200&offset=200", "include=text&limit=20", "include=blocks&limit=20", "include=text,blocks&limit=20", "include_deleted=true"}
	formsV2PlainPage  = []string{"", "limit=200", "limit=200&offset=200"}
	formsV2Versions   = []string{"", "limit=200", "limit=200&offset=200", "sort=number"}
	formsTextV1AtACut = []string{"", "blocks=true", "as_of=" + cutPlaceholder, "blocks=true&as_of=" + cutPlaceholder}
	formsVersionAtCut = []string{"", "blocks=true", "blocks=true&task-identities=true", "download=true", "as_of=" + cutPlaceholder,
		"blocks=true&as_of=" + cutPlaceholder, "blocks=true&task-identities=true&as_of=" + cutPlaceholder, "download=true&as_of=" + cutPlaceholder}
)

// issueReadVariants are R1's reads (dispatch://INFRA-7290/spec#b-r-issue-read-limits): the v1 and
// v2 issue reads, the daemon's boot and children reads, the document row, list, version and text
// reads in v1 and v2 for each owner, and the summary, steps and coverage reads. Each route's lines
// feed its one variant; a line whose target the census answers as no artifact or no version feeds
// that variant's recorded miss (<name>-miss). The v2 row's forms carry include=text, the v2 text
// read, which is the v1 text route's successor.
var issueReadVariants = []variantSpec{
	{name: "v1-issue-read", route: "/api/v1/issues/{key}", path: "/api/v1/issues/{key}", forms: formsAtACut, kind: targetIssue},
	{name: "v1-issue-summary", route: "/api/v1/issues/{key}/summary", path: "/api/v1/issues/{key}/summary", kind: targetIssue},
	{name: "v1-issue-steps", route: "/api/v1/issues/{key}/steps", path: "/api/v1/issues/{key}/steps", kind: targetIssue},
	{name: "v1-issue-coverage", route: "/api/v1/issues/{key}/coverage", path: "/api/v1/issues/{key}/coverage", kind: targetIssue},
	{name: "v2-issue-read", route: "/api/v2/issues/{key}", path: "/api/v2/issues/{key}", kind: targetIssue,
		forms: []string{"", "include=" + issueReadV2Includes, "exclude=artifacts", "exclude=artifacts&include=" + issueReadV2Includes}},
	{name: "v2-boot-read", route: "/api/v2/issues/{key}", path: "/api/v2/issues/{key}", query: "exclude=artifacts", kind: targetIssue, daemon: true},
	{name: "v2-children-read", route: "/api/v2/issues/{key}", path: "/api/v2/issues/{key}", query: "exclude=artifacts&include=children", kind: targetIssue, daemon: true},

	{name: "v1-issue-artifacts", route: "/api/v1/issues/{key}/artifacts", path: "/api/v1/issues/{key}/artifacts", forms: formsIssueList, kind: targetOwnerList},
	{name: "v1-project-artifacts", route: "/api/v1/projects/{key}/artifacts", path: "/api/v1/projects/{project}/artifacts", forms: formsListAtACut, narrowing: []string{"unlinked"}, kind: targetOwnerList},
	{name: "v1-session-artifacts", route: "/api/v1/agents/{session_id}/artifacts", path: "/api/v1/agents/{session}/artifacts", credential: credentialPerson, kind: targetOwnerList},
	{name: "v2-issue-artifacts", route: "/api/v2/issues/{key}/artifacts", path: "/api/v2/issues/{key}/artifacts", forms: formsV2ListPage, narrowing: []string{"slug"}, kind: targetOwnerList},
	{name: "v2-project-artifacts", route: "/api/v2/projects/{key}/artifacts", path: "/api/v2/projects/{project}/artifacts", forms: formsV2ListPage, narrowing: []string{"issue", "slug"}, kind: targetOwnerList},
	{name: "v2-session-artifacts", route: "/api/v2/agents/{session_id}/artifacts", path: "/api/v2/agents/{session}/artifacts", forms: formsV2PlainPage, narrowing: []string{"slug"}, credential: credentialPerson, kind: targetOwnerList},

	{name: "v1-issue-artifact", route: "/api/v1/issues/{key}/artifacts/{slug}", path: "/api/v1/issues/{key}/artifacts/{doc}", forms: formsAtACut, kind: targetOwnerRef},
	{name: "v1-project-artifact", route: "/api/v1/projects/{key}/artifacts/{slug}", path: "/api/v1/projects/{project}/artifacts/{doc}", forms: formsAtACut, kind: targetOwnerRef},
	{name: "v1-session-artifact", route: "/api/v1/agents/{session_id}/artifacts/{slug}", path: "/api/v1/agents/{session}/artifacts/{doc}", forms: formsAtACut, kind: targetOwnerRef},
	{name: "v1-issue-artifact-text", route: "/api/v1/issues/{key}/artifacts/{slug}/text", path: "/api/v1/issues/{key}/artifacts/{doc}/text", forms: formsTextV1, kind: targetOwnerRef},
	{name: "v1-project-artifact-text", route: "/api/v1/projects/{key}/artifacts/{slug}/text", path: "/api/v1/projects/{project}/artifacts/{doc}/text", forms: formsTextV1, kind: targetOwnerRef},
	{name: "v1-issue-artifact-version", route: "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", path: "/api/v1/issues/{key}/artifacts/{doc}/versions/{number}", forms: formsVersionV1, kind: targetOwnerRef},
	{name: "v1-project-artifact-version", route: "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}", path: "/api/v1/projects/{project}/artifacts/{doc}/versions/{number}", forms: formsVersionV1, kind: targetOwnerRef},
	{name: "v1-session-artifact-version", route: "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", path: "/api/v1/agents/{session}/artifacts/{doc}/versions/{number}", forms: formsVersionV1, kind: targetOwnerRef},

	{name: "v1-artifact", route: "/api/v1/artifacts/{id}", path: "/api/v1/artifacts/{id}", forms: formsAtACut, kind: targetArtifact},
	{name: "v1-artifact-text", route: "/api/v1/artifacts/{id}/text", path: "/api/v1/artifacts/{id}/text", forms: formsTextV1AtACut, kind: targetArtifact},
	{name: "v1-artifact-version", route: "/api/v1/artifacts/{id}/versions/{number}", path: "/api/v1/artifacts/{id}/versions/{number}", forms: formsVersionAtCut, kind: targetArtifact},
	{name: "v2-artifact", route: "/api/v2/artifacts/{id}", path: "/api/v2/artifacts/{id}", kind: targetArtifact,
		forms: []string{"", "include=text", "include=blocks", "include=text,blocks"}},
	{name: "v2-artifact-versions", route: "/api/v2/artifacts/{id}/versions", path: "/api/v2/artifacts/{id}/versions", forms: formsV2Versions, kind: targetArtifact},
	{name: "v2-artifact-version", route: "/api/v2/artifacts/{id}/versions/{number}", path: "/api/v2/artifacts/{id}/versions/{number}", kind: targetArtifact,
		forms: []string{"", "include=blocks", "include=blocks&task-identities=true", "download=true"}},
}

// publishedDayCounts are the baseline's published counts of the routes of R1 it publishes, per
// day (dispatch://INFRA-6722/artifact/baseline-md, "Main routes"; summary and steps from its
// "Other" row). A route's recomputed total within the sample's measured error (publishedBand: its
// controls were 10% low on the lines of 1 s or more and 8% high on the 5xx) is scaled to the
// published count; one outside it is a finding for the architect, and the build stops (P3).
var publishedDayCounts = map[string]float64{
	"GET /api/v1/issues/{key}":         670477,
	"GET /api/v1/issues/{key}/summary": 761360,
	"GET /api/v1/issues/{key}/steps":   454680,
	"GET /api/v1/artifacts/{id}/text":  103402,
}

var publishedBand = [2]float64{0.85, 1.15}

// The sample's weights (dispatch://INFRA-6722/artifact/baseline-md, "Requests, latency and
// errors"): one random 5 s window in each 15 minutes of the day, so a sampled line under 1 s that is
// not 5xx stands for 180; the exact scans give every line of 1 s or more and every 5xx line, each
// standing for itself, so no line is counted twice.
const (
	sampleWeight   = 180
	slowElapsedMs  = 1000
	cohortMinReads = 30
	// cohortFloorReads is the expected count of v1 issue reads the builder gives each cohort issue
	// in cohortWindow at least, so that the seeded schedule's draw holds cohortMinReads for every
	// one of them (issue-reads refuses a schedule that does not): P(Poisson(60) < 30) is 2e-5.
	cohortFloorReads = 60
	cohortWindow     = 30 * time.Minute
	// routeFloorRequests is the floor of requests in cohortWindow of a route the baseline day holds
	// no line of: its count over the newest window raised to it where it falls under, and every
	// target the census names of an agent route neither window holds a line of at it.
	routeFloorRequests = 600
)

// The capture's three sources of lines of the baseline day, each line <timestamp>\t<window index
// or ->\t<line> (or <timestamp>\t<line>), and the newest window's lines (sourceRecent), each read
// exactly.
const (
	sourceSample = "sample"
	sourceSlow   = "slow"
	source5xx    = "5xx"
	sourceRecent = "recent"
)

var status5xx = regexp.MustCompile(`^5[0-9][0-9]$`)

// lineWeight is what one line of source counts for: a sampled line under 1 s that is not 5xx
// weighs 180 and every other sampled line 0; a slow-scan line that is not 5xx weighs 1 (its 5xx
// lines are the 5xx scan's); a 5xx-scan line weighs 1 when it is 5xx; a line of the newest
// window, an exact read of every line, weighs 1.
func lineWeight(l accessLine, source string) (float64, error) {
	is5xx := status5xx.MatchString(l.get("status"))
	switch source {
	case sourceSample:
		elapsed, err := l.intField("elapsed_ms")
		if err != nil {
			return 0, err
		}
		if is5xx || elapsed >= slowElapsedMs {
			return 0, nil
		}
		return sampleWeight, nil
	case sourceSlow:
		if is5xx {
			return 0, nil
		}
		return 1, nil
	case source5xx:
		if !is5xx {
			return 0, nil
		}
		return 1, nil
	case sourceRecent:
		return 1, nil
	}
	return 0, fmt.Errorf("unknown source %q", source)
}

// userAgentClass is the user-agent class the rates name (the capture's accessline.ua_class):
// legion-daemon for a user agent that starts legion-daemon/, browser for a signed-in person, else
// the user agent's product before its first / or space, (none) for none.
func userAgentClass(userAgent, callerKind string) string {
	switch {
	case strings.HasPrefix(userAgent, "legion-daemon/"):
		return "legion-daemon"
	case callerKind == "user":
		return "browser"
	}
	if token := strings.FieldsFunc(userAgent, func(r rune) bool { return r == '/' || r == ' ' }); len(token) > 0 {
		return token[0]
	}
	return "(none)"
}

// routeCount is one route's weighted total, by source, and the window it was counted over.
type routeCount struct {
	Method     string  `json:"method"`
	Route      string  `json:"route"`
	Window     string  `json:"window"`
	From       string  `json:"from"`
	To         string  `json:"to"`
	Total      float64 `json:"weighted_total"`
	FromSample float64 `json:"from_sample"`
	FromSlow   float64 `json:"from_slow"`
	From5xx    float64 `json:"from_5xx"`
	FromRecent float64 `json:"from_recent,omitempty"`
	Published  float64 `json:"published,omitempty"`
	Ratio      float64 `json:"ratio,omitempty"`
	Scale      float64 `json:"scale,omitempty"`
}

// rateKey is one variant's weighted count of one target by one user-agent class.
type rateKey struct {
	variant, uaClass string
	target           readTarget
}

// ratesBuild is the build of the rates from the capture's lines: each line's route, variant and
// target, read through the census and named by its placeholders.
type ratesBuild struct {
	census *issueCensus
	ph     *placeholders
	specs  map[string]variantSpec
	daemon []variantSpec
	routes map[string]*routeCount
	counts map[rateKey]float64
	// misses are the recorded-miss variants the lines made, each with its parent and status.
	misses map[string]missVariant
	// skipped is each GET route the workload does not read, by its weighted total.
	skipped map[string]float64
	// published are the counts each route's total is held to (publishedDayCounts).
	published map[string]float64
	// recent is the build of the newest window's lines (withRecent), read for a route the
	// baseline day holds no line of; nil where no such window is given.
	recent               *ratesBuild
	recentFrom, recentTo time.Time
	// floor is the requests in cohortWindow a route counted from the newest window, or from the
	// census's targets, takes at least.
	floor float64
	// shapes is the census as the shapes read it, which gives each session file its newest
	// version, for the agent routes' census targets; nil where none is given.
	shapes *shapesCensus
}

type missVariant struct {
	parent variantSpec
	status int
}

func newRatesBuild(census *issueCensus, ph *placeholders) *ratesBuild {
	b := &ratesBuild{census: census, ph: ph, specs: map[string]variantSpec{}, routes: map[string]*routeCount{},
		counts: map[rateKey]float64{}, misses: map[string]missVariant{}, skipped: map[string]float64{},
		published: publishedDayCounts, floor: routeFloorRequests}
	for _, s := range issueReadVariants {
		if s.daemon {
			b.daemon = append(b.daemon, s)
		} else {
			b.specs[s.route] = s
		}
	}
	return b
}

// withRecent gives the build the newest window from to, whose lines (b.recent) count for a
// route the baseline day holds no line of.
func (b *ratesBuild) withRecent(from, to time.Time) {
	b.recent = newRatesBuild(b.census, b.ph)
	b.recent.published = nil
	b.recentFrom, b.recentTo = from, to
}

// add counts one line of source at weight. A GET line of a route of the workload reaches its
// variant and its target; one whose target the census does not hold stops the build, naming the
// target, since a dropped line would take its weight from the run.
func (b *ratesBuild) add(l accessLine, weight float64, source string) error {
	if weight == 0 {
		return nil
	}
	method, route := l.get("method"), l.get("route")
	rc := b.routes[method+" "+route]
	if rc == nil {
		rc = &routeCount{Method: method, Route: route}
		b.routes[method+" "+route] = rc
	}
	rc.Total += weight
	switch source {
	case sourceSample:
		rc.FromSample += weight
	case sourceSlow:
		rc.FromSlow += weight
	case source5xx:
		rc.From5xx += weight
	case sourceRecent:
		rc.FromRecent += weight
	}
	if method != "GET" {
		return nil
	}
	spec, ok := b.specs[route]
	if !ok {
		b.skipped[route] += weight
		return nil
	}
	target, miss, err := b.target(spec, l.get("path"))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, route, err)
	}
	class := userAgentClass(l.get("user_agent"), l.get("caller_kind"))
	fed := []variantSpec{spec}
	if spec.name == "v1-issue-read" && class == "legion-daemon" {
		fed = append(fed, b.daemon...)
	}
	for _, s := range fed {
		name := s.name
		if miss {
			status, err := l.intField("status")
			if err != nil {
				return err
			}
			if status < 400 {
				return fmt.Errorf("%s %s: the census answers no target for %s, and production answered it %d", method, route, targetText(target), status)
			}
			name = missName(s.name, status)
			b.misses[name] = missVariant{parent: s, status: status}
		}
		b.counts[rateKey{variant: name, uaClass: class, target: target}] += weight
	}
	return nil
}

// missName is the name of a variant's recorded miss of status: <name>-miss for a 404, the one
// P10 names, and <name>-miss-<status> for another refusal.
func missName(name string, status int) string {
	if status == 404 {
		return name + "-miss"
	}
	return name + "-miss-" + strconv.Itoa(status)
}

// target is what a line of spec's route reads, through the census: an issue, an owner, an owner's
// document or an artifact, each named by its placeholder. miss is true where the census answers
// that the target does not resolve (an issue it does not find, a reference or an id no artifact
// holds, a version number the artifact does not hold): such a line is a recorded miss, a target of
// its own sent to answer what production answered. A target the census holds no answer for at
// all is an error naming it.
func (b *ratesBuild) target(spec variantSpec, escaped string) (readTarget, bool, error) {
	vals, ok := routeValues(spec.route, escaped)
	if !ok {
		return readTarget{}, false, fmt.Errorf("path %s does not align with its route", escaped)
	}
	for k, v := range vals {
		raw, err := url.PathUnescape(v)
		if err != nil {
			return readTarget{}, false, fmt.Errorf("path %s: %w", escaped, err)
		}
		vals[k] = raw
	}
	number := 0
	if v, has := vals["number"]; has {
		n, err := strconv.Atoi(v)
		if err != nil {
			return readTarget{}, false, fmt.Errorf("path %s: a version number that is no number", escaped)
		}
		number = n
	}
	switch spec.kind {
	case targetIssue:
		found, held := b.census.issues[vals["key"]]
		if !held {
			return readTarget{}, false, fmt.Errorf("the census holds no issue %s", vals["key"])
		}
		return readTarget{Issue: b.ph.issue(vals["key"])}, !found, nil
	case targetOwnerList:
		owner := ownerOf(spec.route, vals)
		found, held := b.ownerFound(owner)
		if !held {
			return readTarget{}, false, fmt.Errorf("the census holds no %s %s", owner.ownerKind, owner.owner)
		}
		return readTarget{OwnerKind: owner.ownerKind, Owner: b.ph.ownerPlaceholder(owner)}, !found, nil
	case targetOwnerRef:
		r := ownerOf(spec.route, vals)
		r.ref = vals["slug"]
		answer, held := b.census.refs[r]
		answer = b.census.everyRead(answer)
		if !held {
			return readTarget{}, false, fmt.Errorf("the census holds no answer for the reference %q of %s %s", r.ref, r.ownerKind, r.owner)
		}
		t := readTarget{OwnerKind: r.ownerKind, Owner: b.ph.ownerPlaceholder(r), Number: number}
		if answer.id == "" {
			t.Ref, t.Spelling = b.ph.ref(r), spellingOf(r.ref)
			return t, true, nil
		}
		ph := b.ph.artifact(answer.id)
		t.Ref, t.Spelling = ph.Name, "slug"
		if answer.by == "filename" {
			t.Ref, t.Spelling = ph.Filename, "filename"
		}
		miss, err := versionMiss(answer, number, spec)
		if err != nil {
			err = fmt.Errorf("the reference %q of %s %s: %w", r.ref, r.ownerKind, r.owner, err)
		}
		return t, miss, err
	case targetArtifact:
		answer, held := b.census.idAnswer(vals["id"])
		if !held {
			return readTarget{}, false, fmt.Errorf("the census holds no answer for the artifact id %s", vals["id"])
		}
		if answer.id == "" {
			return readTarget{}, false, fmt.Errorf("the census finds no artifact of the id %s: a recorded miss of an id names no artifact the driver can send it to", vals["id"])
		}
		miss, err := versionMiss(answer, number, spec)
		if err != nil {
			err = fmt.Errorf("the artifact id %s: %w", vals["id"], err)
		}
		return readTarget{Artifact: b.ph.artifact(answer.id).Name, Number: number}, miss, err
	}
	return readTarget{}, false, fmt.Errorf("variant %s: unknown target kind %q", spec.name, spec.kind)
}

// versionMiss is whether a route's version number is one its artifact does not hold (a miss), for
// a route that names one: a number below 1, which no version holds (versions are numbered from 1),
// or one the census found the artifact does not hold. A number the census was not asked for is an
// error.
func versionMiss(answer censusAnswer, number int, spec variantSpec) (bool, error) {
	if !strings.Contains(spec.route, "{number}") {
		return false, nil
	}
	if number < 1 {
		return true, nil
	}
	exists, asked := answer.versions[number]
	if !asked {
		return false, fmt.Errorf("the census holds no answer for its version %d", number)
	}
	return !exists, nil
}

// spellingOf is how a reference names its document: by its slug, or else by its filename.
func spellingOf(ref string) string {
	if slugGrammar.MatchString(ref) {
		return "slug"
	}
	return "filename"
}

// ownerOf is the owner a route's values name: a session's {session_id}, a project's {key} under
// /projects/, else an issue's {key}.
func ownerOf(route string, vals map[string]string) ownerRef {
	if s, ok := vals["session_id"]; ok {
		return ownerRef{ownerKind: "session", owner: s}
	}
	if strings.Contains(route, "/projects/{key}") {
		return ownerRef{ownerKind: "project", owner: vals["key"]}
	}
	return ownerRef{ownerKind: "issue", owner: vals["key"]}
}

func (b *ratesBuild) ownerFound(o ownerRef) (found, held bool) {
	switch o.ownerKind {
	case "issue":
		found, held = b.census.issues[o.owner]
	case "project":
		found, held = b.census.projects[o.owner]
	case "session":
		found, held = b.census.sessions[o.owner]
	}
	return found, held
}

// ownerPlaceholder is an owner's placeholder.
func (p *placeholders) ownerPlaceholder(o ownerRef) string {
	switch o.ownerKind {
	case "project":
		return p.project(o.owner)
	case "session":
		return p.session(o.owner)
	}
	return p.issue(o.owner)
}

// targetText names a target for a message.
func targetText(t readTarget) string {
	b, _ := json.Marshal(t)
	return string(b)
}

// ratesFile is rates-2026-11-30.json: each route's weighted total and the window it was counted
// over, beside the baseline's published count and the scale that holds it there; each variant's
// window, count and rate; and each variant's weighted counts by user-agent class and target,
// every target a placeholder.
type ratesFile struct {
	Day struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"day"`
	Recent *ratesWindow `json:"recent,omitempty"`
	// Floor is the requests in 30 minutes a route counted from the newest window or from the
	// census's targets takes at least.
	Floor    float64       `json:"floor_requests_in_30_minutes"`
	Method   string        `json:"method"`
	Routes   []routeCount  `json:"routes"`
	Skipped  []routeCount  `json:"skipped_get_routes"`
	Variants []variantRate `json:"variants"`
	Entries  []rateEntry   `json:"entries"`
}

type ratesWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// variantRate is one variant's count, the window it was read over and the rate it gives.
type variantRate struct {
	Variant       string  `json:"variant"`
	Window        string  `json:"window"`
	From          string  `json:"from,omitempty"`
	To            string  `json:"to,omitempty"`
	Lines         float64 `json:"weighted_lines"`
	RatePerSecond float64 `json:"rate_per_second"`
	Floored       bool    `json:"floored,omitempty"`
	Targets       int     `json:"targets"`
}

type rateEntry struct {
	Variant string     `json:"variant"`
	Window  string     `json:"window"`
	UAClass string     `json:"ua_class"`
	Target  readTarget `json:"target"`
	Weight  float64    `json:"weight"`
}

// cohortInput is where the cohort of P2 comes from: ranking.json's 20 issues of the most server
// time of the v1 issue read over the 24 hours before the capture, the census's largest issue of each
// of R1's dimensions, and the issues the spec names.
type cohortInput struct {
	ranking []string
	named   []string
}

// finish scales each published route, builds the cohort and the workload: each variant of
// issueReadVariants in its order, each recorded miss after its parent. A variant of a route the
// baseline day holds a line of takes the factor times its day's count over the day's length; one
// of a route the day holds no line of, the factor times its count over the newest window's
// length, raised to the floor of b.floor requests in 30 minutes; an agent route neither window
// holds a line of, the floor over every target the census names (censusSessionTargets). Any
// other route neither holds a line of has no rate, and says so.
func (b *ratesBuild) finish(factor float64, from, to time.Time, cohort cohortInput) (issueReadsWorkload, ratesFile, error) {
	var w issueReadsWorkload
	var rates ratesFile
	w.Baseline.From, w.Baseline.To = from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)
	rates.Day.From, rates.Day.To = w.Baseline.From, w.Baseline.To
	rates.Floor = b.floor
	rates.Method = "GET lines of the routes of R1 by variant, user-agent class and target: on the baseline day a sampled line under 1 s and not 5xx weighs 180, a slow-scan line not 5xx 1, a 5xx-scan line 1, and each published route's total is scaled to its published count; a route the day holds no line of is counted over the newest window, every line weighing 1, and takes the floor where its rate gives fewer requests in 30 minutes; an agent route neither window holds a line of takes the floor over the census's targets"
	w.Factor = factor
	day := to.Sub(from).Seconds()
	if day <= 0 {
		return w, rates, errors.New("the baseline day ends before it starts")
	}
	var recentFrom, recentTo string
	recentSeconds := 0.0
	if b.recent != nil {
		recentFrom, recentTo = b.recentFrom.UTC().Format(time.RFC3339), b.recentTo.UTC().Format(time.RFC3339)
		rates.Recent = &ratesWindow{From: recentFrom, To: recentTo}
		if recentSeconds = b.recentTo.Sub(b.recentFrom).Seconds(); recentSeconds <= 0 {
			return w, rates, errors.New("the newest window ends before it starts")
		}
	}
	scale := map[string]float64{}
	var findings []string
	for _, rc := range sortedRoutes(b.routes) {
		rc.Window, rc.From, rc.To = windowBaseline, w.Baseline.From, w.Baseline.To
		if pub, ok := b.published[rc.Method+" "+rc.Route]; ok {
			rc.Published, rc.Ratio = pub, rc.Total/pub
			if rc.Ratio < publishedBand[0] || rc.Ratio > publishedBand[1] {
				findings = append(findings, fmt.Sprintf("%s %s: recomputed %.0f against the published %.0f (ratio %.4f), outside the sample's error %.2f to %.2f", rc.Method, rc.Route, rc.Total, pub, rc.Ratio, publishedBand[0], publishedBand[1]))
			} else {
				rc.Scale = pub / rc.Total
				scale[rc.Route] = rc.Scale
			}
		}
		if _, ok := b.skipped[rc.Route]; ok && rc.Method == "GET" {
			rates.Skipped = append(rates.Skipped, *rc)
		} else {
			rates.Routes = append(rates.Routes, *rc)
		}
	}
	for _, pub := range slices.Sorted(maps.Keys(b.published)) {
		if b.routes[pub] == nil {
			findings = append(findings, pub+": no line of it, against a published count of "+strconv.FormatFloat(b.published[pub], 'f', 0, 64))
		}
	}
	byVariant := b.entries(&rates, windowBaseline, scale)
	recentByVariant := map[string]map[readTarget]float64{}
	if b.recent != nil {
		for _, rc := range sortedRoutes(b.recent.routes) {
			if b.routes[rc.Method+" "+rc.Route] != nil || b.recent.skipped[rc.Route] > 0 {
				continue
			}
			rc.Window, rc.From, rc.To = windowRecent, recentFrom, recentTo
			rates.Routes = append(rates.Routes, *rc)
		}
		recentByVariant = b.recent.entries(&rates, windowRecent, nil)
	}
	slices.SortFunc(rates.Entries, func(a, c rateEntry) int {
		return cmp.Or(cmp.Compare(a.Variant, c.Variant), cmp.Compare(a.Window, c.Window), cmp.Compare(c.Weight, a.Weight), cmp.Compare(targetText(a.Target), targetText(c.Target)), cmp.Compare(a.UAClass, c.UAClass))
	})
	if len(findings) > 0 {
		return w, rates, fmt.Errorf("findings for the architect before any run (P3):\n  %s", strings.Join(findings, "\n  "))
	}
	var err error
	if w.Cohort, err = b.cohort(cohort); err != nil {
		return w, rates, err
	}
	floorRate := b.floor / cohortWindow.Seconds()
	for _, s := range issueReadVariants {
		var v workloadVariant
		misses, missWeights, seconds := b.misses, byVariant, day
		count := &variantCount{Window: windowBaseline, From: w.Baseline.From, To: w.Baseline.To}
		switch held := "GET " + linesRoute(s); {
		case b.routes[held] != nil:
			v = variantOf(s, byVariant[s.name], factor, day)
		case b.recent != nil && b.recent.routes[held] != nil:
			v = variantOf(s, recentByVariant[s.name], factor, recentSeconds)
			count = &variantCount{Window: windowRecent, From: recentFrom, To: recentTo}
			if len(v.Weights) == 0 && strings.Contains(s.path, "{project}") {
				// The window read the route only for documents that are not there: the floor
				// goes to the documents the census names, as for a route no window reads.
				v = variantOf(s, b.censusProjectDocumentTargets(s), factor, day)
				count = &variantCount{Window: windowCensusMisses, From: recentFrom, To: recentTo}
			}
			if len(v.Weights) > 0 && v.RatePerSecond < floorRate {
				v.RatePerSecond, count.Floored = floorRate, true
			}
			misses, missWeights, seconds = b.recent.misses, recentByVariant, recentSeconds
		case strings.Contains(s.path, "{session}"):
			v = variantOf(s, b.censusSessionTargets(s), factor, day)
			count = &variantCount{Window: windowCensus}
			if len(v.Weights) > 0 {
				v.RatePerSecond, count.Floored = floorRate, true
			}
		default:
			v = variantOf(s, nil, factor, day)
			count = &variantCount{Window: windowNone}
		}
		if count.Window != windowCensus && count.Window != windowCensusMisses {
			for _, weight := range weightsIn(byVariant, recentByVariant, s.name, count.Window) {
				count.Lines += weight
			}
		}
		v.Count = count
		if s.name == "v1-issue-read" {
			if v.Weights, err = floorCohort(v.Weights, w.Cohort, v.RatePerSecond); err != nil {
				return w, rates, err
			}
			withCallers(&v, rates.Entries)
		}
		w.Variants = append(w.Variants, v)
		for _, name := range slices.Sorted(maps.Keys(misses)) {
			if m := misses[name]; m.parent.name == s.name {
				// A miss is no form (P10): it is sent as its parent's plain read.
				miss := s
				miss.name, miss.forms, miss.narrowing = name, nil, nil
				mv := variantOf(miss, missWeights[name], factor, seconds)
				mv.ExpectedStatus = m.status
				mv.Count = &variantCount{Window: count.Window, From: count.From, To: count.To}
				if count.Window == windowCensusMisses {
					mv.Count.Window = windowRecent
				}
				for _, weight := range missWeights[name] {
					mv.Count.Lines += weight
				}
				w.Variants = append(w.Variants, mv)
			}
		}
	}
	for _, v := range w.Variants {
		rates.Variants = append(rates.Variants, variantRate{Variant: v.Name, Window: v.Count.Window, From: v.Count.From, To: v.Count.To,
			Lines: v.Count.Lines, RatePerSecond: v.RatePerSecond, Floored: v.Count.Floored, Targets: len(v.Weights)})
	}
	return w, rates, nil
}

// weightsIn is a variant's weights by target in the window its count was read over.
func weightsIn(baseline, recent map[string]map[readTarget]float64, name, window string) map[readTarget]float64 {
	if window == windowRecent {
		return recent[name]
	}
	return baseline[name]
}

// entries adds the build's counts to rates as entries of window, each route's scale applied, and
// answers each variant's weights by target.
func (b *ratesBuild) entries(rates *ratesFile, window string, scale map[string]float64) map[string]map[readTarget]float64 {
	byVariant := map[string]map[readTarget]float64{}
	for k, weight := range b.counts {
		s := b.parentOf(k.variant)
		weight *= cmp.Or(scale[linesRoute(s)], 1)
		rates.Entries = append(rates.Entries, rateEntry{Variant: k.variant, Window: window, UAClass: k.uaClass, Target: k.target, Weight: weight})
		if byVariant[k.variant] == nil {
			byVariant[k.variant] = map[readTarget]float64{}
		}
		byVariant[k.variant][k.target] += weight
	}
	return byVariant
}

// censusSessionTargets are the targets the census names of an agent route, each at weight 1:
// every session it pages for a session's list, and every file of those sessions by its slug for a
// session's document read, at its newest version for a version read.
func (b *ratesBuild) censusSessionTargets(s variantSpec) map[readTarget]float64 {
	out := map[readTarget]float64{}
	switch s.kind {
	case targetOwnerList:
		for _, id := range slices.Sorted(maps.Keys(b.census.sessions)) {
			if b.census.sessions[id] {
				out[readTarget{OwnerKind: "session", Owner: b.ph.session(id)}] = 1
			}
		}
	case targetOwnerRef:
		if b.shapes == nil {
			return out
		}
		for _, id := range b.shapes.order {
			row := b.shapes.artifacts[id].row
			if row.OwnerKind != "session" || row.Slug == "" {
				continue
			}
			t := readTarget{OwnerKind: "session", Owner: b.ph.session(row.Owner), Ref: b.ph.artifact(id).Name, Spelling: "slug"}
			if strings.Contains(s.route, "{number}") {
				if row.Newest == 0 {
					continue
				}
				t.Number = row.Newest
			}
			out[t] = 1
		}
	}
	return out
}

// censusProjectDocumentTargets are the census's project documents of a project document route,
// each at weight 1, by its slug, at its newest version for a version read: the members of every
// project whose list a line read.
func (b *ratesBuild) censusProjectDocumentTargets(s variantSpec) map[readTarget]float64 {
	out := map[readTarget]float64{}
	if s.kind != targetOwnerRef || b.shapes == nil {
		return out
	}
	for _, id := range b.shapes.order {
		row := b.shapes.artifacts[id].row
		if row.OwnerKind != "project" || row.Kind != "doc" || row.Slug == "" {
			continue
		}
		t := readTarget{OwnerKind: "project", Owner: b.ph.ownerPlaceholder(ownerRef{ownerKind: "project", owner: row.Owner}), Ref: b.ph.artifact(id).Name, Spelling: "slug"}
		if strings.Contains(s.route, "{number}") {
			if row.Newest == 0 {
				continue
			}
			t.Number = row.Newest
		}
		out[t] = 1
	}
	return out
}

// parentOf is the spec a variant name of the counts belongs to: its own, or its miss's parent.
func (b *ratesBuild) parentOf(name string) variantSpec {
	if m, ok := b.misses[name]; ok {
		return m.parent
	}
	for _, s := range issueReadVariants {
		if s.name == name {
			return s
		}
	}
	return variantSpec{}
}

// linesRoute is the route whose lines feed a spec: the v1 issue read's for the daemon's variants.
func linesRoute(s variantSpec) string {
	if s.daemon {
		return "/api/v1/issues/{key}"
	}
	return s.route
}

func variantOf(s variantSpec, weights map[readTarget]float64, factor, day float64) workloadVariant {
	v := workloadVariant{
		Name: s.name, Method: "GET", Route: s.route, Path: s.path, Query: s.query,
		HiddenQuery: len(s.forms) > 0, Forms: s.forms, NarrowingFilters: s.narrowing,
		Credential: cmp.Or(s.credential, credentialAgent), UserAgent: issueReadsAgentProduct + "/" + s.name,
		ExpectedStatus: 200, TargetKind: s.kind, Weights: []targetWeight{},
	}
	if v.Forms == nil {
		v.Forms = []string{}
	}
	if v.NarrowingFilters == nil {
		v.NarrowingFilters = []string{}
	}
	total := 0.0
	for t, weight := range weights {
		v.Weights = append(v.Weights, targetWeight{Target: t, Weight: math.Round(weight*1000) / 1000})
		total += weight
	}
	sortWeights(v.Weights)
	v.RatePerSecond = factor * total / day
	return v
}

func sortWeights(ws []targetWeight) {
	slices.SortFunc(ws, func(a, c targetWeight) int {
		return cmp.Or(cmp.Compare(c.Weight, a.Weight), cmp.Compare(targetText(a.Target), targetText(c.Target)))
	})
}

// cohort is P2's cohort, each issue's placeholder in the order its source names it: the ranking's
// issues, then each dimension's largest issue, then the named issues, each once. A cohort issue the
// census does not find stops the build: the run would seed no copy of it.
func (b *ratesBuild) cohort(in cohortInput) ([]string, error) {
	var keys []string
	keys = append(keys, in.ranking...)
	for _, d := range largestDimensions {
		if ranked := b.census.largest[d]; len(ranked) > 0 {
			keys = append(keys, ranked[0])
		}
	}
	keys = append(keys, in.named...)
	var out []string
	seen := map[string]bool{}
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		if !b.census.issues[key] {
			return nil, fmt.Errorf("the cohort's issue %s: the census does not find it", key)
		}
		out = append(out, b.ph.issue(key))
	}
	return out, nil
}

// floorCohort gives each cohort issue at least cohortFloorReads expected v1 issue reads in
// cohortWindow at the variant's rate, taking the share it adds from the other targets in
// proportion to theirs, so the variant's rate stays its day's and the cohort issues take the
// reads P3 holds them to.
func floorCohort(ws []targetWeight, cohort []string, rate float64) ([]targetWeight, error) {
	if len(cohort) == 0 {
		return ws, nil
	}
	if rate <= 0 {
		return nil, errors.New("the cohort's issues take v1 issue reads, and the v1 issue read has no rate")
	}
	total := 0.0
	for _, w := range ws {
		total += w.Weight
	}
	floor := cohortFloorReads / (rate * cohortWindow.Seconds())
	in := map[string]bool{}
	for _, key := range cohort {
		in[key] = true
	}
	held := map[string]bool{}
	cohortShare, otherShare := 0.0, 0.0
	for i := range ws {
		share := ws[i].Weight / total
		if in[ws[i].Target.Issue] {
			held[ws[i].Target.Issue] = true
			share = max(share, floor)
			cohortShare += share
		} else {
			otherShare += share
		}
		ws[i].Weight = share
	}
	for _, key := range cohort {
		if !held[key] {
			ws = append(ws, targetWeight{Target: readTarget{Issue: key}, Weight: floor})
			cohortShare += floor
		}
	}
	if cohortShare > 1 {
		return nil, fmt.Errorf("the cohort's %d issues need %.3f of the v1 issue read's requests to take %d each in %s", len(cohort), cohortShare, cohortFloorReads, cohortWindow)
	}
	for i := range ws {
		if !in[ws[i].Target.Issue] && otherShare > 0 {
			ws[i].Weight *= (1 - cohortShare) / otherShare
		}
		ws[i].Weight = math.Round(ws[i].Weight*total*1000) / 1000
	}
	sortWeights(ws)
	return ws, nil
}

func sortedRoutes(m map[string]*routeCount) []*routeCount {
	out := make([]*routeCount, 0, len(m))
	for _, rc := range m {
		out = append(out, rc)
	}
	slices.SortFunc(out, func(a, c *routeCount) int {
		return cmp.Or(cmp.Compare(c.Total, a.Total), cmp.Compare(a.Route, c.Route), cmp.Compare(a.Method, c.Method))
	})
	return out
}

// addCaptureFile counts every line of one of the capture's files (gzip where its name ends .gz),
// each line <timestamp>\t<window index or ->\t<access line> or <timestamp>\t<access line>.
func (b *ratesBuild) addCaptureFile(file, source string) (lines int, err error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(file, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", file, err)
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if strings.TrimSpace(text) == "" {
			continue
		}
		fields := strings.SplitN(text, "\t", 3)
		l, err := parseAccessLine(fields[len(fields)-1])
		if err != nil {
			return lines, fmt.Errorf("%s line %d: %w", file, n, err)
		}
		weight, err := lineWeight(l, source)
		if err != nil {
			return lines, fmt.Errorf("%s line %d: %w", file, n, err)
		}
		if err := b.add(l, weight, source); err != nil {
			return lines, fmt.Errorf("%s line %d: %w", file, n, err)
		}
		lines++
	}
	return lines, sc.Err()
}

// writeJSONOut writes v to path as indented JSON, readable by its owner alone where private (the
// placeholder map, which names production's keys) and by everyone otherwise.
func writeJSONOut(path string, v any, private bool) error {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if private {
		return os.WriteFile(path, out, 0o600)
	}
	return os.WriteFile(path, out, 0o644)
}

// runIssueReadsRates is loadgen issue-reads-rates: the rates of P3, the population of P4 and the
// cohort of P2 from the capture's three files of the baseline day, the newest window's lines
// (-recent) for a route the day holds no line of, and the census (one file or several, a target
// two name read once), written as the run's rates, its map of placeholders (extended where
// -map-out exists, never renumbering a name it holds) and its workload file.
func runIssueReadsRates(args []string) error {
	fs := flag.NewFlagSet("issue-reads-rates", flag.ExitOnError)
	sample := fs.String("sample", "", "the sample's lines (sample.log.gz): every line of the 96 random 5 s windows of the baseline day")
	slow := fs.String("slow", "", "the exact scan of every line of 1 s or more of the day (slow.log.gz)")
	fivexx := fs.String("5xx", "", "the exact scan of every 5xx line of the day (5xx.log.gz)")
	recent := fs.String("recent", "", "every line of the newest window (the capture's line form), read for a route the baseline day holds no line of; each line weighs 1")
	recentFrom := fs.String("recent-from", "", "the newest window's start (RFC 3339), with -recent")
	recentTo := fs.String("recent-to", "", "the newest window's end (RFC 3339), with -recent")
	floor := fs.Float64("floor", routeFloorRequests, "the requests in 30 minutes a route counted over the newest window, or over the census's targets, takes at least")
	var censusFiles fileList
	fs.Var(&censusFiles, "census", "a census file (census.sh's JSON lines); give it once for each, every target named twice read once")
	mapOut := fs.String("map-out", "", "map.json: each production name and its placeholder, read where it exists and written back with the names this build adds (never committed)")
	ratesOut := fs.String("rates-out", "", "the rates: each route's total and window and each variant's counts by user-agent class and target")
	workloadOut := fs.String("workload-out", "", "the workload file (issue-reads-workload.json)")
	ranking := fs.String("ranking", "", "ranking.json: the 20 issues of the most v1 issue-read server time (P2)")
	named := fs.String("named", "", "comma-separated issue keys the cohort also takes (the issues the spec names)")
	source := fs.String("source", "", "the workload's baseline.source: the dispatch:// link of the rates at their version")
	factor := fs.Float64("factor", 10, "the rates' multiple of the baseline day's")
	from := fs.String("from", "2026-11-30T04:00:00Z", "the baseline day's start (RFC 3339)")
	to := fs.String("to", "2026-12-01T04:00:00Z", "the baseline day's end (RFC 3339)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	for flagName, v := range map[string]string{"-sample": *sample, "-slow": *slow, "-5xx": *fivexx, "-map-out": *mapOut, "-rates-out": *ratesOut, "-workload-out": *workloadOut, "-source": *source} {
		if v == "" {
			return fmt.Errorf("%s is required", flagName)
		}
	}
	if len(censusFiles) == 0 {
		return errors.New("-census is required")
	}
	if (*recent == "") != (*recentFrom == "") || (*recent == "") != (*recentTo == "") {
		return errors.New("-recent, -recent-from and -recent-to are given together")
	}
	if *floor < 0 {
		return errors.New("-floor is not negative")
	}
	dayFrom, err := time.Parse(time.RFC3339, *from)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	dayTo, err := time.Parse(time.RFC3339, *to)
	if err != nil {
		return fmt.Errorf("-to: %w", err)
	}
	shapes, census, err := readShapesCensus(censusFiles)
	if err != nil {
		return err
	}
	if census.failed > 0 {
		return fmt.Errorf("%s: %d batches answered an error, so their targets have no answer", censusFiles.String(), census.failed)
	}
	var in cohortInput
	if *ranking != "" {
		var r struct {
			Top []struct {
				Key string `json:"key"`
			} `json:"top20_by_sum_elapsed_ms"`
		}
		if err := readJSONFile(*ranking, &r); err != nil {
			return err
		}
		for _, t := range r.Top {
			in.ranking = append(in.ranking, t.Key)
		}
	}
	if *named != "" {
		in.named = strings.Split(*named, ",")
	}
	ph, err := readPlaceholders(*mapOut, census)
	if err != nil {
		return err
	}
	b := newRatesBuild(census, ph)
	b.shapes, b.floor = shapes, *floor
	for _, f := range []struct{ file, source string }{{*sample, sourceSample}, {*slow, sourceSlow}, {*fivexx, source5xx}} {
		n, err := b.addCaptureFile(f.file, f.source)
		if err != nil {
			return err
		}
		fmt.Printf("%s: %d lines (%s)\n", f.file, n, f.source)
	}
	if *recent != "" {
		start, err := time.Parse(time.RFC3339, *recentFrom)
		if err != nil {
			return fmt.Errorf("-recent-from: %w", err)
		}
		end, err := time.Parse(time.RFC3339, *recentTo)
		if err != nil {
			return fmt.Errorf("-recent-to: %w", err)
		}
		b.withRecent(start, end)
		n, err := b.recent.addCaptureFile(*recent, sourceRecent)
		if err != nil {
			return err
		}
		fmt.Printf("%s: %d lines (the newest window, %s to %s)\n", *recent, n, *recentFrom, *recentTo)
	}
	w, rates, err := b.finish(*factor, dayFrom, dayTo, in)
	if werr := writeJSONOut(*ratesOut, rates, false); werr != nil {
		return werr
	}
	if werr := writeJSONOut(*mapOut, ph, true); werr != nil {
		return werr
	}
	if err != nil {
		return err
	}
	w.Baseline.Source = *source
	if err := writeJSONOut(*workloadOut, w, false); err != nil {
		return err
	}
	for _, v := range w.Variants {
		note := "  (" + countWindow(v, w) + ")"
		fmt.Printf("%-34s %9.4f/s  %5d targets%s\n", v.Name, v.RatePerSecond, len(v.Weights), note)
	}
	fmt.Printf("cohort: %d issues\n", len(w.Cohort))
	return nil
}
