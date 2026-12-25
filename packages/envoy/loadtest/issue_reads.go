package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// loadgen issue-reads sends every executable variant of the workload file at its configured
// Poisson rate, or exactly variantMinRequests evenly spread requests when its expected count in
// the run is lower. Each request uses its variant's user agent and weighted target draw, and the v1
// issue read's requests split between the present and a cut (partShares), each part under a user
// agent of its own. It writes the configured rates, applied run floors and actual per-variant,
// per-part and per-cohort request counts to issue-reads-driver.json, and the window to meta.json,
// which the report reads with dispatch.log.
// The window ends at -duration, or earlier when the file -until-file names appears: the fill
// window's length is the backlink count's fill's, which no run knows before it ends.

// issueReadsPerson is the person the stack's header sign-in names for a variant sent under a
// person's credential.
const issueReadsPerson = "person-issue-reads"

// variantMinRequests is the per-run floor, independent of the rate builder's floors and the
// cohort's minimum number of v1 issue reads.
const variantMinRequests = 30

// issueReadsTargets is targets.json, which the Job writes after the seed from the stack's API:
// each seeded issue, each seeded artifact by its placeholder with its stack id, and each document
// the writes created that no shape holds (added).
type issueReadsTargets struct {
	Issues    map[string]seededIssue    `json:"issues"`
	Artifacts map[string]seededArtifact `json:"artifacts"`
	// Added is each document loadgen issue-reads-writes created that no shape holds (a coverage
	// target's serving documents and plan, a live state's scratch document), by its owner, the name
	// it was uploaded under and the slug and id the upload answered: Artifacts keys each artifact
	// by its slug alone, so the plan-md of two issues is one entry there.
	Added []addedArtifact `json:"added"`
}

// addedArtifact is one document the writes created that no shape holds.
type addedArtifact struct {
	OwnerKind string `json:"owner_kind"`
	Owner     string `json:"owner"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	ID        string `json:"id"`
}

type seededIssue struct {
	Project string `json:"project"`
}

type seededArtifact struct {
	ID        string `json:"id"`
	OwnerKind string `json:"owner_kind"`
	Owner     string `json:"owner"`
	Slug      string `json:"slug"`
	Filename  string `json:"filename"`
	Newest    int    `json:"newest"`
	Kind      string `json:"kind"`
}

// issueReadsForms is forms.json: the dry pass's choice of each hidden-query target's form (P10),
// the query its traffic is sent with, its cut filled, and each target's measured forms, whose cut a
// split variant's reads at a cut take (prepareIssueReads).
type issueReadsForms struct {
	Choices []formChoice  `json:"choices"`
	Targets []formsTarget `json:"targets"`
}

type formChoice struct {
	Variant string     `json:"variant"`
	Target  readTarget `json:"target"`
	Query   string     `json:"query"`
}

// driverVariant is one variant ready to send: each target's request path and query, the
// cumulative weights its draw reads, the cohort issue each target reads, -1 for none, and the part
// each request of a split variant is of, "" for any other's.
type driverVariant struct {
	workloadVariant
	requests   []string
	cumulative []float64
	cohortOf   []int
	parts      []string
}

func (v *driverVariant) add(path, query, part string, cumulative float64, cohort int) {
	if query != "" {
		path += "?" + query
	}
	v.requests = append(v.requests, path)
	v.cumulative = append(v.cumulative, cumulative)
	v.cohortOf = append(v.cohortOf, cohort)
	v.parts = append(v.parts, part)
}

func (v *driverVariant) partOf(target int32) string {
	if v.parts == nil {
		return ""
	}
	return v.parts[target]
}

// agent is the user agent a request is sent under: its variant's, and for a split variant the
// request's part after it, since the access line keeps no query to tell the parts apart by.
func (v *driverVariant) agent(target int32) string {
	if part := v.partOf(target); part != "" {
		return v.UserAgent + "." + part
	}
	return v.UserAgent
}

// The parts of the v1 issue read: a read at the present, which reads the issue's backlink count in
// the form its caller sends, and a read at a cut, at which the server reads no count.
const (
	partPresent = "present"
	partCut     = "cut"
)

// partShares is the share of a caller's v1 issue reads each part takes: an issue page never sends
// a cut, and every other caller's reads split evenly.
func partShares(caller string) map[string]float64 {
	switch caller {
	case callerTodaysPage, callerNewPage:
		return map[string]float64{partPresent: 1}
	}
	return map[string]float64{partCut: 0.5, partPresent: 0.5}
}

// The builds a run drives, whose callers send the forms of referenced_by_count each names
// (callerForm).
const (
	buildHead = "head"
	buildBase = "base"
)

// prepareIssueReads resolves each variant's targets into requests: the path filled from the
// target and targets.json, the query its variant's or, for a hidden-query variant, the form the
// dry pass chose for that target. A variant whose callers name their forms (the v1 issue read) is
// split instead (partShares): each target gets a request for each caller and part at its share of
// the target's weight, in the form that caller sends at build, a read at a cut at the cut the dry
// pass measured for the target. It refuses, before any request, a variant of no known kind or
// credential, a target it cannot fill, a hidden-query target forms.json chose no form for, a form
// whose cut is unfilled, a target of a split variant that names no caller, a caller whose form the
// variant does not name or no measured cut where a caller reads at one, and a variant with a rate
// and no weight.
func prepareIssueReads(w issueReadsWorkload, targets issueReadsTargets, forms issueReadsForms, build string) ([]driverVariant, error) {
	if build != buildHead && build != buildBase {
		return nil, fmt.Errorf("the build is %q, and a run drives the head or the base", build)
	}
	chosen := map[string]string{}
	for _, c := range forms.Choices {
		chosen[c.Variant+" "+targetText(c.Target)] = c.Query
	}
	cuts := map[string]string{}
	for _, t := range forms.Targets {
		for _, f := range t.Forms {
			if strings.Contains(f.Candidate, cutPlaceholder) && f.Refused == "" {
				cuts[t.Variant+" "+targetText(t.Target)] = f.Query
			}
		}
	}
	cohort := map[string]int{}
	for i, key := range w.Cohort {
		cohort[key] = i
	}
	cohortAt := func(owner string) int {
		if at, ok := cohort[owner]; ok {
			return at
		}
		return -1
	}
	var out []driverVariant
	seen := map[string]bool{}
	for _, v := range w.Variants {
		if seen[v.Name] {
			return nil, fmt.Errorf("variant %s: named twice", v.Name)
		}
		seen[v.Name] = true
		if v.Method != http.MethodGet {
			return nil, fmt.Errorf("variant %s: method %s: the run sends reads only", v.Name, v.Method)
		}
		if v.Credential != credentialAgent && v.Credential != credentialPerson {
			return nil, fmt.Errorf("variant %s: unknown credential %q", v.Name, v.Credential)
		}
		if v.RatePerSecond < 0 {
			return nil, fmt.Errorf("variant %s: a negative rate", v.Name)
		}
		dv := driverVariant{workloadVariant: v}
		total := 0.0
		for _, tw := range v.Weights {
			if tw.Weight < 0 {
				return nil, fmt.Errorf("variant %s: target %s: a negative weight", v.Name, targetText(tw.Target))
			}
			path, owner, err := fillPath(v.Path, v.TargetKind, tw.Target, targets)
			if err != nil {
				return nil, fmt.Errorf("variant %s: target %s: %w", v.Name, targetText(tw.Target), err)
			}
			query := v.Query
			if v.HiddenQuery {
				var ok bool
				if query, ok = chosen[v.Name+" "+targetText(tw.Target)]; !ok {
					return nil, fmt.Errorf("variant %s: target %s: forms.json chose no form for it", v.Name, targetText(tw.Target))
				}
			}
			if strings.Contains(query, cutPlaceholder) {
				return nil, fmt.Errorf("variant %s: target %s: its query %q holds an unfilled cut", v.Name, targetText(tw.Target), query)
			}
			callers := map[string]float64{"": 1}
			if len(v.CallerForms) > 0 {
				callers = tw.Callers
				if len(callers) == 0 {
					return nil, fmt.Errorf("variant %s: target %s: it names no caller, and the variant's callers each send their own form", v.Name, targetText(tw.Target))
				}
			}
			shares := 0.0
			for _, share := range callers {
				shares += share
			}
			for _, caller := range slices.Sorted(maps.Keys(callers)) {
				weight := tw.Weight * callers[caller] / shares
				if len(v.CallerForms) == 0 {
					total += weight
					dv.add(path, query, "", total, cohortAt(owner))
					continue
				}
				form, named := v.CallerForms[caller]
				if !named {
					return nil, fmt.Errorf("variant %s: target %s: its caller %s sends no form the variant names", v.Name, targetText(tw.Target), caller)
				}
				parts := partShares(caller)
				for _, part := range slices.Sorted(maps.Keys(parts)) {
					at := ""
					if part == partCut {
						var ok bool
						if at, ok = cuts[v.Name+" "+targetText(tw.Target)]; !ok {
							return nil, fmt.Errorf("variant %s: target %s: forms.json measured no read of it at a cut", v.Name, targetText(tw.Target))
						}
					}
					total += weight * parts[part]
					dv.add(path, joinQuery(at, form.at(build)), part, total, cohortAt(owner))
				}
			}
		}
		if v.RatePerSecond > 0 && total <= 0 {
			return nil, fmt.Errorf("variant %s: a rate of %g/s and no target weight", v.Name, v.RatePerSecond)
		}
		out = append(out, dv)
	}
	return out, nil
}

// at is the form the caller sends at build.
func (f callerForm) at(build string) string {
	if build == buildBase {
		return f.Base
	}
	return f.Head
}

// joinQuery is two queries as one, either of which may be empty.
func joinQuery(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "&" + b
}

// fillPath is a variant's path with each placeholder filled from target: {key} its issue (or its
// owner where that is an issue), {project} and {session} its owner, {doc} its reference as it is
// spelled, {id} its artifact's stack id from targets.json and {number} its version. owner is the
// issue the target reads, "" for none: its own issue, its owner where that is an issue, or its
// artifact's owner where that is an issue.
func fillPath(template, kind string, t readTarget, targets issueReadsTargets) (path, owner string, err error) {
	values := map[string]string{}
	switch kind {
	case targetIssue:
		values["key"], owner = t.Issue, t.Issue
	case targetOwnerList, targetOwnerRef:
		switch t.OwnerKind {
		case "issue":
			values["key"], owner = t.Owner, t.Owner
		case "project":
			values["project"] = t.Owner
		case "session":
			values["session"] = t.Owner
		default:
			return "", "", fmt.Errorf("unknown owner kind %q", t.OwnerKind)
		}
		if kind == targetOwnerRef {
			if t.Ref == "" || (t.Spelling != "slug" && t.Spelling != "filename") {
				return "", "", errors.New("a document target needs its reference and its spelling, slug or filename")
			}
			values["doc"] = t.Ref
		}
	case targetArtifact:
		a, ok := targets.Artifacts[t.Artifact]
		if !ok || a.ID == "" {
			return "", "", fmt.Errorf("targets.json holds no artifact %s", t.Artifact)
		}
		values["id"] = a.ID
		if a.OwnerKind == "issue" {
			owner = a.Owner
		}
	default:
		return "", "", fmt.Errorf("unknown target kind %q", kind)
	}
	// A version route's target always names its number: production's recorded miss of a version
	// below 1 (/versions/0, answered 400) is the number 0, which JSON's omitempty leaves out.
	values["number"] = strconv.Itoa(t.Number)
	var b strings.Builder
	for rest := template; rest != ""; {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			b.WriteString(rest)
			break
		}
		end := strings.IndexByte(rest[open:], '}')
		if end < 0 {
			return "", "", fmt.Errorf("path %s: an unclosed placeholder", template)
		}
		name := rest[open+1 : open+end]
		value, ok := values[name]
		if !ok {
			return "", "", fmt.Errorf("path %s: the target fills no {%s}", template, name)
		}
		b.WriteString(rest[:open])
		b.WriteString(url.PathEscape(value))
		rest = rest[open+end+1:]
	}
	return b.String(), owner, nil
}

// pick is the index of the target a draw u in [0, 1) lands on, each target taking a share of the
// draws equal to its share of the weights.
func (v *driverVariant) pick(u float64) int {
	total := v.cumulative[len(v.cumulative)-1]
	i := sort.SearchFloat64s(v.cumulative, u*total)
	for i < len(v.cumulative)-1 && v.cumulative[i] <= u*total {
		i++
	}
	return i
}

// plannedArrival is one planned request: its time from the run's start and its target.
type plannedArrival struct {
	at     time.Duration
	target int32
}

// runFloorRequests is the floor applied to an executable variant in this run, or zero when its
// configured rate already expects enough requests or it has no weighted target to send.
func (v *driverVariant) runFloorRequests(duration time.Duration) int {
	if duration > 0 && len(v.requests) > 0 && v.cumulative[len(v.cumulative)-1] > 0 &&
		v.RatePerSecond*duration.Seconds() < variantMinRequests {
		return variantMinRequests
	}
	return 0
}

// planIssueReads plans each variant without a clock, on its own stream of rngSeed (its place in
// the workload, from 1). Below the expected-count floor it spaces exactly variantMinRequests
// arrivals over [0, duration), drawing only their targets. Otherwise openLoopPlan draws each
// Poisson arrival and then its target as before. The seed, workload and duration fix the plan,
// so it can be judged before the clock starts.
func planIssueReads(variants []driverVariant, rngSeed uint64, duration time.Duration) [][]plannedArrival {
	start := time.Unix(0, 0)
	plans := make([][]plannedArrival, len(variants))
	for i := range variants {
		v := &variants[i]
		if floor := v.runFloorRequests(duration); floor > 0 {
			r := rand.New(rand.NewPCG(rngSeed, uint64(i+1)))
			plans[i] = make([]plannedArrival, floor)
			interval, remainder := duration/time.Duration(floor), duration%time.Duration(floor)
			for j := range floor {
				// Split the product to avoid overflowing duration*j; round each offset down to ns.
				at := interval*time.Duration(j) + remainder*time.Duration(j)/time.Duration(floor)
				plans[i][j] = plannedArrival{at: at, target: int32(v.pick(r.Float64()))}
			}
			continue
		}
		if v.RatePerSecond <= 0 || len(v.requests) == 0 {
			continue
		}
		plan := []rateSegment{{from: start, rate: v.RatePerSecond}}
		openLoopPlan(rngSeed, uint64(i+1), plan, start, start.Add(duration), func(r *rand.Rand, next time.Time, _ bool) bool {
			plans[i] = append(plans[i], plannedArrival{at: next.Sub(start), target: int32(v.pick(r.Float64()))})
			return true
		})
	}
	return plans
}

// cohortShortfall names each cohort issue the plan gives fewer than cohortMinReads v1 issue
// reads, which P3 holds each to: the run refuses such a plan before it sends anything.
func cohortShortfall(w issueReadsWorkload, variants []driverVariant, plans [][]plannedArrival) []string {
	counts := make([]int, len(w.Cohort))
	for i, v := range variants {
		if v.Name != "v1-issue-read" {
			continue
		}
		for _, a := range plans[i] {
			if c := v.cohortOf[a.target]; c >= 0 {
				counts[c]++
			}
		}
	}
	var short []string
	for i, key := range w.Cohort {
		if counts[i] < cohortMinReads {
			short = append(short, fmt.Sprintf("%s: %d", key, counts[i]))
		}
	}
	return short
}

// sendCounts is what happened to one variant's requests, or to one cohort issue's of a variant.
type sendCounts struct {
	offered, sent, answered, dropped, transport atomic.Int64
}

func (c *sendCounts) record() requestCounts {
	return requestCounts{Offered: c.offered.Load(), Sent: c.sent.Load(), Answered: c.answered.Load(),
		Dropped: c.dropped.Load(), TransportFailed: c.transport.Load()}
}

// requestCounts is sendCounts as issue-reads-driver.json holds them.
type requestCounts struct {
	Offered         int64 `json:"offered"`
	Sent            int64 `json:"sent"`
	Answered        int64 `json:"answered"`
	Dropped         int64 `json:"dropped_at_in_flight_cap"`
	TransportFailed int64 `json:"failed_on_transport"`
}

// driverFile is issue-reads-driver.json.
type driverFile struct {
	WindowStart string `json:"window_start"`
	WindowEnd   string `json:"window_end"`
	DrainedAt   string `json:"drained_at"`
	// HealthyAt is the server's first healthy answer, where the run waited for it (-wait-healthy).
	HealthyAt   string          `json:"healthy_at,omitempty"`
	RNGSeed     uint64          `json:"rng_seed"`
	MaxInFlight int             `json:"max_in_flight"`
	Variants    []driverRecord  `json:"variants"`
	Cohort      []cohortRecord  `json:"cohort"`
	Statuses    []variantStatus `json:"statuses"`
}

type driverRecord struct {
	Name           string  `json:"name"`
	Route          string  `json:"route"`
	UserAgent      string  `json:"user_agent"`
	RatePerSecond  float64 `json:"rate_per_second"`
	ExpectedStatus int     `json:"expected_status"`
	// RunFloorRequests records the applied per-run floor, never a replacement for RatePerSecond.
	// Older drivers recorded no floor.
	RunFloorRequests int `json:"run_floor_requests,omitempty"`
	requestCounts
	// Parts is a split variant's counts by part (partShares), nil for any other variant.
	Parts map[string]requestCounts `json:"parts,omitempty"`
}

type cohortRecord struct {
	Issue     string                   `json:"issue"`
	ByVariant map[string]requestCounts `json:"by_variant"`
	// PlannedParts is how many reads of each part the plan held for the issue up to the window's end,
	// which -until-file can bring before -duration, a part with none among them, nil where no variant
	// splits.
	PlannedParts map[string]int `json:"planned_parts,omitempty"`
}

func plannedParts(variants []driverVariant, plans [][]plannedArrival, cohort int, window time.Duration) map[string]int {
	var planned map[string]int
	for i, v := range variants {
		if len(v.CallerForms) == 0 {
			continue
		}
		if planned == nil {
			planned = map[string]int{partCut: 0, partPresent: 0}
		}
		for _, a := range plans[i] {
			if a.at < window && v.cohortOf[a.target] == cohort {
				planned[v.parts[a.target]]++
			}
		}
	}
	return planned
}

// variantStatus counts the statuses a variant's answers carried.
type variantStatus struct {
	Name     string         `json:"name"`
	Statuses map[string]int `json:"statuses"`
}

// issueReadsSender sends the planned requests.
type issueReadsSender struct {
	base, token string
	client      *http.Client
	inFlight    chan struct{}
	variants    []driverVariant
	counts      []sendCounts
	// cohort is each cohort issue's counts of each variant, by variant then cohort index.
	cohort [][]sendCounts
	// parts is each split variant's counts by part, an empty map for any other variant.
	parts    []map[string]*sendCounts
	statusMu sync.Mutex
	statuses []map[int]int
	work     sync.WaitGroup
}

// send walks one variant's planned arrivals from start, sleeping until each, until arrivals ends.
// Each request it sends runs under requests, which only a signal ends, so a window that ends early
// (-until-file) lets the requests in flight finish.
func (s *issueReadsSender) send(arrivals, requests context.Context, start time.Time, i int, plan []plannedArrival) {
	v := &s.variants[i]
	for _, a := range plan {
		if !sleepUntil(arrivals, start.Add(a.at)) {
			return
		}
		s.count(i, a.target, func(c *sendCounts) { c.offered.Add(1) })
		select {
		case s.inFlight <- struct{}{}:
		default:
			s.count(i, a.target, func(c *sendCounts) { c.dropped.Add(1) })
			continue
		}
		s.count(i, a.target, func(c *sendCounts) { c.sent.Add(1) })
		s.work.Go(func() {
			defer func() { <-s.inFlight }()
			status, err := s.request(requests, v, a.target)
			if err != nil {
				s.count(i, a.target, func(c *sendCounts) { c.transport.Add(1) })
				return
			}
			s.count(i, a.target, func(c *sendCounts) { c.answered.Add(1) })
			s.statusMu.Lock()
			s.statuses[i][status]++
			s.statusMu.Unlock()
		})
	}
}

// untilFilePoll is how often the driver looks for its -until-file.
const untilFilePoll = 100 * time.Millisecond

// endWhenFileAppears looks for path every untilFilePoll until ctx ends, calls end at the first look
// that finds it and answers that moment; the zero time where ctx ended first.
func endWhenFileAppears(ctx context.Context, path string, end context.CancelFunc) time.Time {
	ticker := time.NewTicker(untilFilePoll)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			seen := time.Now()
			end()
			return seen
		}
		select {
		case <-ctx.Done():
			return time.Time{}
		case <-ticker.C:
		}
	}
}

func (s *issueReadsSender) count(variant int, target int32, add func(*sendCounts)) {
	v := &s.variants[variant]
	add(&s.counts[variant])
	if c := v.cohortOf[target]; c >= 0 {
		add(&s.cohort[variant][c])
	}
	if part := v.partOf(target); part != "" {
		add(s.parts[variant][part])
	}
}

// request sends one of a variant's reads under its credential and user agent and reads its whole
// answer, so the server's time covers the body it wrote.
func (s *issueReadsSender) request(ctx context.Context, v *driverVariant, target int32) (int, error) {
	req, err := http.NewRequestWithContext(ctx, v.Method, s.base+v.requests[target], nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", v.agent(target))
	if v.Credential == credentialPerson {
		req.Header.Set("X-Dispatch-User", issueReadsPerson)
	} else {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0, err
	}
	return resp.StatusCode, nil
}

// healthyPoll is how long firstHealthyAnswer waits between two reads of /healthz.
const healthyPoll = 20 * time.Millisecond

// firstHealthyAnswer is when the server at base first answered /healthz with ok and nats true, which
// is what stack.sh's reset waits for (dispatch_healthy). A server that does not listen yet is one
// more read.
func firstHealthyAnswer(ctx context.Context, base string, within time.Duration) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second}
	healthy := func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/healthz", nil)
		if err != nil {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var health struct {
			OK   bool `json:"ok"`
			NATS bool `json:"nats"`
		}
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&health) == nil && health.OK && health.NATS
	}
	for !healthy() {
		if !sleepUntil(ctx, time.Now().Add(healthyPoll)) {
			return time.Time{}, fmt.Errorf("%s/healthz gave no healthy answer within %s", redactURL(base), within)
		}
	}
	return time.Now(), nil
}

// runIssueReads is loadgen issue-reads.
func runIssueReads(args []string) error {
	fs := flag.NewFlagSet("issue-reads", flag.ExitOnError)
	var ep endpointFlags
	ep.register(fs)
	workloadFile := fs.String("workload", "", "the workload file (loadtest/issue-reads-workload.json)")
	targetsFile := fs.String("targets", "", "targets.json: each seeded issue and artifact, written after the seed")
	formsFile := fs.String("forms", "", "forms.json: the dry pass's form for each hidden-query target (loadgen issue-reads-forms)")
	duration := fs.Duration("duration", 30*time.Minute, "how long to send")
	out := fs.String("out", "", "the step directory: issue-reads-driver.json and meta.json")
	rngSeed := fs.Uint64("rng-seed", 1, "the seed of every variant's schedule and draws")
	maxInFlight := fs.Int("max-in-flight", 512, "requests in flight at most; an arrival past it is dropped and counted")
	build := fs.String("build", "", "the build the stack runs, head or base: each caller of the v1 issue read sends the query it sends at that build (required)")
	untilFile := fs.String("until-file", "", "a file whose appearance ends the window early: from the moment the driver sees it (it looks every 100 ms) it sends no arrival, lets each request in flight finish and records that moment as the window's end (the fill window, which ends when the fill does)")
	waitHealthy := fs.Duration("wait-healthy", 0, "start with the server: once the run is planned, wait up to this long for the stack's /healthz to answer ok with NATS, and start the window at that answer, which issue-reads-driver.json records as healthy_at (0: the server already runs)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *workloadFile == "" || *targetsFile == "" || *formsFile == "" || *out == "" || *build == "" {
		return errors.New("-workload, -targets, -forms, -out and -build are required")
	}
	if *duration <= 0 || *maxInFlight <= 0 {
		return errors.New("-duration and -max-in-flight must be positive")
	}
	var w issueReadsWorkload
	var targets issueReadsTargets
	var forms issueReadsForms
	for _, f := range []struct {
		path string
		v    any
	}{{*workloadFile, &w}, {*targetsFile, &targets}, {*formsFile, &forms}} {
		if err := readJSONFile(f.path, f.v); err != nil {
			return err
		}
	}
	variants, err := prepareIssueReads(w, targets, forms, *build)
	if err != nil {
		return err
	}
	plans := planIssueReads(variants, *rngSeed, *duration)
	if short := cohortShortfall(w, variants, plans); len(short) > 0 {
		return fmt.Errorf("-rng-seed %d plans fewer than %d v1 issue reads in %s for these cohort issues (P3), so the run would not judge them; give another -rng-seed: %s", *rngSeed, cohortMinReads, *duration, strings.Join(short, ", "))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e, err := ep.resolve()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	var healthyAt time.Time
	if *waitHealthy > 0 {
		if healthyAt, err = firstHealthyAnswer(ctx, e.dispatch, *waitHealthy); err != nil {
			return err
		}
	}
	if err := checkStack(ctx, e); err != nil {
		return err
	}
	s := &issueReadsSender{
		base: strings.TrimRight(e.dispatch, "/"), token: e.token, variants: variants,
		inFlight: make(chan struct{}, *maxInFlight),
		client: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			MaxIdleConns:        *maxInFlight,
			MaxIdleConnsPerHost: *maxInFlight,
			IdleConnTimeout:     90 * time.Second,
		}},
		counts: make([]sendCounts, len(variants)), cohort: make([][]sendCounts, len(variants)),
		parts: make([]map[string]*sendCounts, len(variants)), statuses: make([]map[int]int, len(variants)),
	}
	for i := range variants {
		s.cohort[i] = make([]sendCounts, len(w.Cohort))
		s.parts[i] = map[string]*sendCounts{}
		for _, part := range variants[i].parts {
			if part != "" && s.parts[i][part] == nil {
				s.parts[i][part] = &sendCounts{}
			}
		}
		s.statuses[i] = map[int]int{}
	}
	planned := 0
	for _, p := range plans {
		planned += len(p)
	}
	arrivals, endArrivals := context.WithCancel(ctx)
	defer endArrivals()
	var seen time.Time
	var watcher sync.WaitGroup
	if *untilFile != "" {
		watcher.Go(func() { seen = endWhenFileAppears(arrivals, *untilFile, endArrivals) })
	}
	start := time.Now()
	end := start.Add(*duration)
	fmt.Printf("issue-reads: %d variants, %d requests planned over %s from %s\n", len(variants), planned, *duration, start.UTC().Format(time.RFC3339Nano))
	var senders sync.WaitGroup
	for i := range variants {
		senders.Go(func() { s.send(arrivals, ctx, start, i, plans[i]) })
	}
	senders.Wait()
	endArrivals()
	watcher.Wait()
	s.work.Wait()
	if !seen.IsZero() && seen.Before(end) {
		end = seen
		if end.Before(start) {
			end = start
		}
		fmt.Printf("issue-reads: the window ended at %s, when %s appeared\n", end.UTC().Format(time.RFC3339Nano), *untilFile)
	}
	drained := time.Now()
	rec := driverFile{
		WindowStart: start.UTC().Format(time.RFC3339Nano), WindowEnd: end.UTC().Format(time.RFC3339Nano),
		DrainedAt: drained.UTC().Format(time.RFC3339Nano), RNGSeed: *rngSeed, MaxInFlight: *maxInFlight,
		Cohort: []cohortRecord{},
	}
	if !healthyAt.IsZero() {
		rec.HealthyAt = healthyAt.UTC().Format(time.RFC3339Nano)
	}
	for i, v := range variants {
		dr := driverRecord{Name: v.Name, Route: v.Route, UserAgent: v.UserAgent,
			RatePerSecond: v.RatePerSecond, ExpectedStatus: v.ExpectedStatus, RunFloorRequests: v.runFloorRequests(*duration),
			requestCounts: s.counts[i].record()}
		for part, counts := range s.parts[i] {
			if dr.Parts == nil {
				dr.Parts = map[string]requestCounts{}
			}
			dr.Parts[part] = counts.record()
		}
		rec.Variants = append(rec.Variants, dr)
		st := variantStatus{Name: v.Name, Statuses: map[string]int{}}
		for status, n := range s.statuses[i] {
			st.Statuses[strconv.Itoa(status)] = n
		}
		rec.Statuses = append(rec.Statuses, st)
	}
	for c, key := range w.Cohort {
		cr := cohortRecord{Issue: key, ByVariant: map[string]requestCounts{}, PlannedParts: plannedParts(variants, plans, c, end.Sub(start))}
		for i, v := range variants {
			if counts := s.cohort[i][c].record(); counts.Offered > 0 {
				cr.ByVariant[v.Name] = counts
			}
		}
		rec.Cohort = append(rec.Cohort, cr)
	}
	slices.SortFunc(rec.Statuses, func(a, b variantStatus) int { return strings.Compare(a.Name, b.Name) })
	if err := writeJSONOut(filepath.Join(*out, "issue-reads-driver.json"), rec, false); err != nil {
		return err
	}
	meta := map[string]string{"window_start": rec.WindowStart, "window_end": rec.WindowEnd}
	if err := writeJSONOut(filepath.Join(*out, "meta.json"), meta, false); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return fmt.Errorf("stopped by a signal before the window's end; the counts are of what was offered until then")
	}
	fmt.Printf("issue-reads: done; %s\n", filepath.Join(*out, "issue-reads-driver.json"))
	return nil
}
