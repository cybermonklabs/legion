package main

import (
	"cmp"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The replay of a saved mix (Part C of dispatch://INFRA-7159's plan): loadgen run -source mix
// sends a named day's routes (mix.go, K3) at the rate of one hour of that day times
// -rate-multiple, open loop, against a copy whose record (copy.go, K4) says how its keys and
// ids map to the clone's. This file is the plan of such a run: the entries and their rates, the
// populations, the changes, the items each request names and the bodies of its writes. It sends
// nothing; mix_replay_run.go sends it and loadgen replay-plan -source mix counts it dry.

// sourceMix is run's request source for a saved mix.
const sourceMix = "mix"

// The -mix-hour forms that name no UTC hour.
const (
	mixHourDay  = "day"
	mixHourPeak = "peak"
)

// mixRefuseAbove is the requests a day above which a route the replay cannot send (a placeholder
// with no resolver, a write with no body generator, a write whose body names a target copy.json's
// write_targets do not split) refuses the run, naming it. A rarer such route is left out and named
// in the record (mixRecord.LeftOut).
const mixRefuseAbove = 100

// mixUnmeasuredBelow is the share of its offered requests under which a route's sent count marks
// the run unmeasured: the generator, not the server, held the load back.
const mixUnmeasuredBelow = 0.95

// mixMessageEvery is how many registered sessions share one addressed message: one in twenty gets
// a message during the run, so some of its answers polls answer non-empty.
const mixMessageEvery = 20

// mixPersonKind is the caller kind the request line gives a person; anonymous is a request with no
// credential. Every other kind (session, token, shared-token, service, broker-token) is an agent
// route, sent under the stack's shared bearer as routes.go sends one.
const (
	mixPersonKind    = "user"
	mixAnonymousKind = "anonymous"
)

// mixReplayOptions are the replay's inputs: the saved mix and the copy record, the two multiples,
// the hour, the changes and the one entry -mix-only runs alone ("" for all).
type mixReplayOptions struct {
	mixPath, copyPath string
	rate, sessions    float64
	hour              string
	changes           []string
	only              string
	rngSeed           uint64
}

// mixChangeFlags is the repeatable -mix-change.
type mixChangeFlags []string

func (f *mixChangeFlags) String() string { return strings.Join(*f, "; ") }

func (f *mixChangeFlags) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// mixFlags are the replay's flags, shared by loadgen run and loadgen replay-plan -source mix.
type mixFlags struct {
	mix, copy, hour, only *string
	rate, sessions        *float64
	changes               *mixChangeFlags
}

func registerMixFlags(fs *flag.FlagSet) *mixFlags {
	f := &mixFlags{
		mix:      fs.String("mix", "", "the saved mix, mix-<day>.json of loadgen mix-fetch (required with -source mix)"),
		copy:     fs.String("copy", "", "the copy record, copy.json of loadgen copy (required with -source mix)"),
		hour:     fs.String("mix-hour", mixHourPeak, "the hour of the mix whose rates the replay sends: day (the day's mean), peak (its busiest hour) or HH (a UTC hour, 00 to 23)"),
		only:     fs.String("mix-only", "", "run this one entry of the mix alone, by its name in summary.json mix.entries (\"GET /api/v2/issues/{key}?exclude=artifacts\")"),
		rate:     fs.Float64("rate-multiple", 1, "r: every route of the mix at its rate of -mix-hour times r"),
		sessions: fs.Float64("session-multiple", 1, "s: the live sessions, the answers polls and the browser and document sockets times s"),
		changes:  &mixChangeFlags{},
	}
	fs.Var(f.changes, "mix-change", "a change of the mix, repeatable: 'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>' or 'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>]'")
	return f
}

// options validates the flags, each refusal naming its input.
func (f *mixFlags) options(rngSeed uint64) (mixReplayOptions, error) {
	o := mixReplayOptions{mixPath: *f.mix, copyPath: *f.copy, rate: *f.rate, sessions: *f.sessions, hour: *f.hour,
		changes: slices.Clone(*f.changes), only: *f.only, rngSeed: rngSeed}
	switch {
	case o.mixPath == "":
		return o, fmt.Errorf("-mix is required with -source %s", sourceMix)
	case o.copyPath == "":
		return o, fmt.Errorf("-copy is required with -source %s", sourceMix)
	case !finite(o.rate) || o.rate <= 0:
		return o, fmt.Errorf("-rate-multiple must be more than 0, not %g", o.rate)
	case !finite(o.sessions) || o.sessions <= 0:
		return o, fmt.Errorf("-session-multiple must be more than 0, not %g", o.sessions)
	}
	if _, err := parseMixHour(o.hour); err != nil {
		return o, err
	}
	return o, nil
}

// mixFlagNames are the replay's own flags, which run refuses without -source mix.
func mixFlagNames() []string {
	return []string{"mix", "copy", "mix-hour", "mix-only", "rate-multiple", "session-multiple", "mix-change"}
}

// parseMixHour is -mix-hour's hour: -1 for day, -2 for peak, else the UTC hour.
func parseMixHour(s string) (int, error) {
	switch s {
	case mixHourDay:
		return -1, nil
	case mixHourPeak:
		return -2, nil
	}
	h, err := strconv.Atoi(s)
	if err != nil || len(s) != 2 || h < 0 || h > 23 {
		return 0, fmt.Errorf("-mix-hour %q is neither day, peak nor a UTC hour 00 to 23", s)
	}
	return h, nil
}

// mixEntry is one entry of the replay's effective mix: a route, or one form or variant of it,
// with its rate by caller kind. Its name is its method, its mount pattern and the query it is
// sent with; the server's series name the pattern alone, so the harness times each entry itself.
type mixEntry struct {
	Name   string
	Method string
	Route  string
	// Query is the template's query, sent before any modeled query: a form's (summary=true) or a
	// variant's (exclude=artifacts).
	Query  string
	Family routeFamily
	Kind   routeKind
	// rates are the requests a second by caller kind, after the multiples and the changes.
	rates map[string]float64
	// perDay is the requests a day of the named day the entry stands for after the changes: its
	// route's, or its form's, less what a move took from it and plus what a change gave it. The
	// judge reads it to judge each route over routeDailyJudged a day the run sends.
	perDay float64
	// source is the mix's route whose spreads, answer bytes and search shapes the entry draws by.
	source *mixRoute
	// poll is the answers poll, offered over the registered sessions in turn and with no
	// validator.
	poll bool
	// cum are the caller kinds in order with their cumulative rates, built by finish.
	kinds []string
	cum   []float64
	total float64
	// routeHoles are the route's wildcards in order; segments the route split on "/"; searchKeys
	// the sorted keys of the source's search shapes. All are fixed per entry and cached by
	// planHoles, not recomputed per drawn request.
	routeHoles []string
	segments   []string
	searchKeys []string
}

func (e *mixEntry) finish() {
	e.kinds, e.cum, e.total = nil, nil, 0
	for _, kind := range sortedKeys(e.rates) {
		if e.rates[kind] <= 0 {
			continue
		}
		e.total += e.rates[kind]
		e.kinds = append(e.kinds, kind)
		e.cum = append(e.cum, e.total)
	}
}

// callerKind draws a caller kind in proportion to the entry's rates.
func (e *mixEntry) callerKind(u float64) string {
	x := u * e.total
	for i, c := range e.cum {
		if x < c {
			return e.kinds[i]
		}
	}
	if len(e.kinds) == 0 {
		return "session"
	}
	return e.kinds[len(e.kinds)-1]
}

// sortedKeys are m's keys in order.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	return slices.Sorted(maps.Keys(m))
}

// mixEntryName is an entry's name: its method, pattern and template query.
func mixEntryName(method, route, query string) string {
	if query == "" {
		return method + " " + route
	}
	return method + " " + route + "?" + query
}

// mixLeftOut is a route the replay does not send, and why.
type mixLeftOut struct {
	Name           string  `json:"name"`
	RequestsPerDay float64 `json:"requests_per_day"`
	Why            string  `json:"why"`
}

// mixChange is one -mix-change: traffic added at a share of a source route's caller cohort, or a
// share of that cohort moved to another route; Callers "" is every caller of the source.
type mixChange struct {
	Text    string  `json:"text"`
	Op      string  `json:"op"`
	Share   float64 `json:"share"`
	Source  string  `json:"source"`
	Target  string  `json:"target"`
	Callers string  `json:"callers,omitempty"`
	// target's parts
	method, route, query string
}

// parseMixChange reads one -mix-change.
func parseMixChange(text string) (mixChange, error) {
	f := strings.Fields(text)
	c := mixChange{Text: text}
	fail := func(why string) (mixChange, error) {
		return mixChange{}, fmt.Errorf("-mix-change %q: %s; give 'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>' or 'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>]'", text, why)
	}
	var rest []string
	switch {
	case len(f) >= 6 && f[0] == "add" && f[3] == "like":
		c.Op = "add"
		c.method, c.route, c.query = f[1], f[2], ""
		c.Source = f[4] + " " + f[5]
		rest = f[6:]
	case len(f) >= 7 && f[0] == "move" && f[4] == "->":
		c.Op = "move"
		share, err := strconv.ParseFloat(f[1], 64)
		if err != nil || !finite(share) || share <= 0 || share > 1 {
			return fail(fmt.Sprintf("the share %q is not a number more than 0 and at most 1", f[1]))
		}
		c.Share = share
		c.Source = f[2] + " " + f[3]
		c.method, c.route = f[5], f[6]
		rest = f[7:]
	default:
		return fail("it is neither an add nor a move")
	}
	if path, query, ok := strings.Cut(c.route, "?"); ok {
		c.route, c.query = path, query
	}
	if strings.Contains(c.Source, "?") {
		return fail("the source route names a query; a source is a route of the mix, by its pattern")
	}
	for _, kv := range rest {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case ok && k == "callers" && v != "":
			c.Callers = v
		case ok && k == "share" && c.Op == "add":
			share, err := strconv.ParseFloat(v, 64)
			if err != nil || !finite(share) || share <= 0 {
				return fail(fmt.Sprintf("share %q is not a number more than 0", v))
			}
			c.Share = share
		default:
			return fail(fmt.Sprintf("%q is not callers=<kind>%s", kv, map[bool]string{true: " or share=<f>"}[c.Op == "add"]))
		}
	}
	if c.Op == "add" && c.Share == 0 {
		return fail("an add needs share=<f>")
	}
	if classifyRoute(c.method, c.route).Family == familyNone {
		return fail(fmt.Sprintf("%s %s is no workload route of the classifier (families.go)", c.method, c.route))
	}
	c.Target = mixEntryName(c.method, c.route, c.query)
	return c, nil
}

// mixSetup is a replay's plan: what it reads and what it sends.
type mixSetup struct {
	opt     mixReplayOptions
	doc     mixDocument
	copy    copyRecord
	mixSHA  string
	copySHA string
	// hour is the chosen UTC hour, -1 for day; -mix-hour as given is opt.hour.
	hour    int
	entries []*mixEntry
	changes []mixChange
	leftOut []mixLeftOut
	// sessions are the live sessions registered on the listener, pollsPerSecond the answers
	// polls a second over them, liveSockets and docSockets the browser sockets on /ws/live and
	// /ws/doc/{room}, and sockets the socket routes of the mix the replay holds sockets of.
	sessions       int
	pollsPerSecond float64
	liveSockets    int
	docSockets     int
	sockets        []mixSocketPlan
	// spans are copy.json's N_P by project, projects them sorted with spanCum their cumulative
	// issues, for a draw of a project by its issues.
	spans    map[string]int
	projects []string
	spanCum  []int
	// holes are each entry's draws of each path hole, by entry name.
	holes map[string][]*mixHoleDraw
	// issueRead is the issue read's key hole, which the question-map poll and the list routes
	// that name a key draw by.
	issueRead *mixHoleDraw
	// createTargets are the write_targets of each body-target write's event type.
	createTargets map[string][]copyWriteTarget
	pools         mixPools
	// questionFallback is the first non-empty question-source list of the pools, in sorted-key
	// order, computed once: the source a question-map poll of an issue with none falls back to.
	questionFallback []mixSourceRef
}

// readMixFile reads a saved mix and its sha256, refusing one a run cannot read.
func readMixFile(path string) (mixDocument, string, error) {
	var doc mixDocument
	b, err := os.ReadFile(path)
	if err != nil {
		return doc, "", fmt.Errorf("-mix: %w", err)
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return doc, "", fmt.Errorf("-mix %s: %w", path, err)
	}
	switch {
	case doc.Schema != mixSchema:
		return doc, "", fmt.Errorf("-mix %s has schema %d; this loadgen reads schema %d", path, doc.Schema, mixSchema)
	case doc.FamiliesVersion != familiesVersion:
		return doc, "", fmt.Errorf("-mix %s was classed by families version %d; this loadgen's is %d", path, doc.FamiliesVersion, familiesVersion)
	case !doc.Source.Complete:
		return doc, "", fmt.Errorf("-mix %s is not complete (source.complete false): a page of its sample was not read", path)
	}
	return doc, sha256Hex(b), nil
}

// readCopyRecordPath reads copy.json and its sha256.
func readCopyRecordPath(path string) (copyRecord, string, error) {
	var rec copyRecord
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, "", fmt.Errorf("-copy: %w", err)
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, "", fmt.Errorf("-copy %s: %w", path, err)
	}
	switch {
	case rec.Schema != copySchema:
		return rec, "", fmt.Errorf("-copy %s has schema %d; this loadgen reads schema %d", path, rec.Schema, copySchema)
	case rec.Multiple < 1:
		return rec, "", fmt.Errorf("-copy %s has multiple %d", path, rec.Multiple)
	case len(rec.ProjectSpans) == 0:
		return rec, "", fmt.Errorf("-copy %s names no project span", path)
	}
	return rec, sha256Hex(b), nil
}

// newMixSetup reads the mix and the copy record and plans the replay over pools (dryMixPools for
// a plan that sends nothing, loadMixPools for a run).
func newMixSetup(o mixReplayOptions, pools mixPools) (*mixSetup, error) {
	doc, mixSHA, err := readMixFile(o.mixPath)
	if err != nil {
		return nil, err
	}
	rec, copySHA, err := readCopyRecordPath(o.copyPath)
	if err != nil {
		return nil, err
	}
	return planMixSetup(o, doc, mixSHA, rec, copySHA, pools)
}

// planMixSetup plans the replay of doc on the copy rec.
func planMixSetup(o mixReplayOptions, doc mixDocument, mixSHA string, rec copyRecord, copySHA string, pools mixPools) (*mixSetup, error) {
	hour, err := parseMixHour(o.hour)
	if err != nil {
		return nil, err
	}
	if hour == -2 {
		hour = busiestHour(doc.Hours)
	}
	s := &mixSetup{opt: o, doc: doc, copy: rec, mixSHA: mixSHA, copySHA: copySHA, hour: hour,
		spans: map[string]int{}, holes: map[string][]*mixHoleDraw{}, createTargets: map[string][]copyWriteTarget{}, pools: pools}
	for _, span := range rec.ProjectSpans {
		if span.Issues > 0 {
			s.spans[span.Project] = span.Issues
		}
	}
	s.projects = sortedKeys(s.spans)
	total := 0
	for _, p := range s.projects {
		total += s.spans[p]
		s.spanCum = append(s.spanCum, total)
	}
	for _, t := range rec.WriteTargets.Targets {
		s.createTargets[t.EventType] = append(s.createTargets[t.EventType], t)
	}
	s.planPopulations()
	s.planEntries()
	for _, text := range o.changes {
		c, err := parseMixChange(text)
		if err != nil {
			return nil, err
		}
		if err := s.apply(c); err != nil {
			return nil, err
		}
		s.changes = append(s.changes, c)
	}
	var refused []string
	kept := s.entries[:0]
	for _, e := range s.entries {
		e.finish()
		if why := s.gap(e); why != "" {
			perDay := e.total * mixDay.Seconds()
			if e.source != nil {
				perDay = e.source.RequestsPerDay
			}
			if perDay > mixRefuseAbove {
				refused = append(refused, fmt.Sprintf("%s (%.0f a day): %s", e.Name, perDay, why))
			} else {
				s.leftOut = append(s.leftOut, mixLeftOut{Name: e.Name, RequestsPerDay: perDay, Why: why})
			}
			continue
		}
		kept = append(kept, e)
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("the mix holds routes the replay cannot send:\n  %s", strings.Join(refused, "\n  "))
	}
	s.entries = kept
	if o.only != "" {
		var only *mixEntry
		for _, e := range s.entries {
			if e.Name == o.only {
				only = e
			}
		}
		if only == nil {
			names := make([]string, len(s.entries))
			for i, e := range s.entries {
				names[i] = e.Name
			}
			return nil, fmt.Errorf("-mix-only %q is no entry of the mix; its entries are %s", o.only, strings.Join(names, ", "))
		}
		s.entries = []*mixEntry{only}
		// -mix-only runs one entry alone. A poll route's rate is its own, not the aggregate the
		// answers poll shares across every poll route; every other entry leaves no poll loop.
		s.pollsPerSecond = 0
		if only.poll {
			s.pollsPerSecond = only.total
		}
		// planEntries keeps no websocket route as an entry, so only is never a socket route and
		// the run opens none under -mix-only.
		s.liveSockets, s.docSockets, s.sockets = 0, 0, nil
	}
	for _, key := range sortedKeys(s.pools.sources) {
		if len(s.pools.sources[key]) > 0 {
			s.questionFallback = s.pools.sources[key]
			break
		}
	}
	s.planHoles()
	return s, nil
}

// busiestHour is the UTC hour of the most requests.

func busiestHour(h mixHours) int {
	best := 0
	for i, n := range h {
		if n > h[best] {
			best = i
		}
	}
	return best
}

// perSecond is a count of the day and of each hour as the chosen hour's rate.
func (s *mixSetup) perSecond(perDay float64, perHour mixHours) float64 {
	if s.hour < 0 {
		return perDay / mixDay.Seconds()
	}
	return perHour[s.hour] / time.Hour.Seconds()
}

// sessionStat is the sessions' statistics of the chosen hour: the day's for day.
func (s *mixSetup) sessionStat() mixSessionStat {
	if s.hour < 0 {
		return s.doc.Sessions.Day
	}
	return s.doc.Sessions.Hours[s.hour]
}

// socketsOf is a websocket route's sockets: the day's mean concurrent times s.
func (s *mixSetup) socketsOf(route string) int {
	for _, sock := range s.doc.Sockets {
		if sock.Route == route {
			return int(math.Round(sock.MeanConcurrent * s.opt.sessions))
		}
	}
	return 0
}

// mixDocSocketRoute is the document socket's route. The replay holds sockets of it and of the live
// socket (accesslog.LiveSocketRoute), each a population of the plan, not an entry.
const mixDocSocketRoute = "/ws/doc/{room}"

// heldSockets is how many sockets of route the replay holds, and whether it holds sockets of that
// route at all.
func (s *mixSetup) heldSockets(route string) (int, bool) {
	switch route {
	case accesslog.LiveSocketRoute:
		return s.liveSockets, true
	case mixDocSocketRoute:
		return s.docSockets, true
	}
	return 0, false
}

// mixSocketPlan is one socket route the replay holds sockets of: the sockets, and the
// connections a day of the named day that the judge judges the route by.
type mixSocketPlan struct {
	Method         string      `json:"method"`
	Route          string      `json:"route"`
	Family         routeFamily `json:"family"`
	Kind           routeKind   `json:"kind"`
	Sockets        int         `json:"sockets"`
	RequestsPerDay float64     `json:"requests_per_day"`
}

// planPopulations sets the sessions, the polls and the sockets: the registered sessions are the
// peak live sessions of the chosen hour (the day's for day and peak) times s, the answers polls
// the chosen hour's polls a second times s, spread over them, and each socket route the day's
// mean concurrent times s.
func (s *mixSetup) planPopulations() {
	peak := s.doc.Sessions.Day.Peak
	if s.opt.hour != mixHourDay && s.opt.hour != mixHourPeak {
		peak = s.doc.Sessions.Hours[s.hour].Peak
	}
	s.sessions = int(math.Round(peak * s.opt.sessions))
	s.pollsPerSecond = s.sessionStat().AnswersPollsPerSecond * s.opt.sessions
	s.liveSockets = s.socketsOf(accesslog.LiveSocketRoute)
	s.docSockets = s.socketsOf(mixDocSocketRoute)
}

// planEntries lays out the mix's entries: each route at its rate of the chosen hour times r, a
// route of forms as one entry per form, the answers polls at the hour's aggregate rate times s
// shared by the poll routes by their requests, no entry for a route of no workload, and for a
// socket route the replay holds sockets of a socket plan rather than an entry. Any other socket
// route becomes an entry, which gap leaves out by name.
func (s *mixSetup) planEntries() {
	var pollRoutes []*mixRoute
	var pollRequests float64
	for i := range s.doc.Routes {
		r := &s.doc.Routes[i]
		name := mixEntryName(r.Method, r.Route, "")
		switch r.Family {
		case familyNone:
			s.leftOut = append(s.leftOut, mixLeftOut{Name: name, RequestsPerDay: r.RequestsPerDay, Why: "no workload route (family none)"})
			continue
		case familyWebsockets:
			if n, held := s.heldSockets(r.Route); held {
				if n > 0 {
					s.sockets = append(s.sockets, mixSocketPlan{Method: r.Method, Route: r.Route, Family: r.Family, Kind: r.Kind,
						Sockets: n, RequestsPerDay: r.RequestsPerDay})
				}
				continue
			}
		case familyAnswersPoll:
			pollRoutes = append(pollRoutes, r)
			pollRequests += s.perSecond(r.RequestsPerDay, r.RequestsPerHour)
			continue
		}
		if forms := routeForms[r.Method+" "+r.Route]; forms != nil && len(r.Forms) > 0 {
			for _, form := range forms {
				for _, counted := range r.Forms {
					if counted.Form == form.Name {
						s.addEntry(r, form.Query, s.perSecond(counted.PerDay, counted.PerHour)*s.opt.rate, counted.PerDay)
					}
				}
			}
			continue
		}
		s.addEntry(r, "", s.perSecond(r.RequestsPerDay, r.RequestsPerHour)*s.opt.rate, r.RequestsPerDay)
	}
	for _, r := range pollRoutes {
		share := 1 / float64(len(pollRoutes))
		if pollRequests > 0 {
			share = s.perSecond(r.RequestsPerDay, r.RequestsPerHour) / pollRequests
		}
		e := s.addEntry(r, "", s.pollsPerSecond*share, r.RequestsPerDay)
		e.poll = true
	}
}

// addEntry adds the entry of route r with query at rate, split by the route's caller kinds, which
// stands for perDay requests of the named day.
func (s *mixSetup) addEntry(r *mixRoute, query string, rate, perDay float64) *mixEntry {
	e := &mixEntry{Name: mixEntryName(r.Method, r.Route, query), Method: r.Method, Route: r.Route, Query: query,
		Family: r.Family, Kind: r.Kind, rates: map[string]float64{}, perDay: perDay, source: r}
	for kind, share := range callerShares(r) {
		e.rates[kind] = rate * share
	}
	s.entries = append(s.entries, e)
	return e
}

// callerShares are a route's requests by caller kind as shares; a route with none is a session's.
func callerShares(r *mixRoute) map[string]float64 {
	var sum float64
	for _, n := range r.CallerKinds {
		sum += n
	}
	if sum <= 0 {
		return map[string]float64{"session": 1}
	}
	out := map[string]float64{}
	for kind, n := range r.CallerKinds {
		if n > 0 {
			out[kind] = n / sum
		}
	}
	return out
}

// entry is the entry named name, nil when there is none.
func (s *mixSetup) entry(name string) *mixEntry {
	for _, e := range s.entries {
		if e.Name == name {
			return e
		}
	}
	return nil
}

// apply applies one change. An add sends the target at share of the source's cohort rate, beside
// the source; a move takes share of the source's cohort rate from it to the target, so the total
// stays. The target draws its items by the source's spreads, and keeps its template's query. The
// requests a day the change gives the target are the same part of the source's as its rate.
func (s *mixSetup) apply(c mixChange) error {
	src := s.entry(c.Source)
	if src == nil {
		return fmt.Errorf("-mix-change %q: the source %s is no entry of the mix", c.Text, c.Source)
	}
	if src.poll {
		return fmt.Errorf("-mix-change %q: the answers poll follows the sessions, not a share", c.Text)
	}
	kinds := sortedKeys(src.rates)
	if c.Callers != "" {
		if src.rates[c.Callers] <= 0 {
			return fmt.Errorf("-mix-change %q: %s has no callers of kind %s", c.Text, c.Source, c.Callers)
		}
		kinds = []string{c.Callers}
	}
	dst := s.entry(c.Target)
	if dst == nil {
		class := classifyRoute(c.method, c.route)
		dst = &mixEntry{Name: c.Target, Method: c.method, Route: c.route, Query: c.query, Family: class.Family, Kind: class.Kind,
			rates: map[string]float64{}, source: src.source}
		s.entries = append(s.entries, dst)
	}
	var srcRate, movedRate float64
	for _, kind := range sortedKeys(src.rates) {
		srcRate += src.rates[kind]
	}
	for _, kind := range kinds {
		moved := c.Share * src.rates[kind]
		movedRate += moved
		dst.rates[kind] += moved
		if c.Op == "move" {
			src.rates[kind] -= moved
		}
	}
	if srcRate > 0 {
		perDay := src.perDay * movedRate / srcRate
		dst.perDay += perDay
		if c.Op == "move" {
			src.perDay -= perDay
		}
	}
	return nil
}

// The resolvers of a path's holes.
const (
	resolveIssue   = "issue"
	resolveProject = "project"
	resolveSession = "session"
	resolveNumber  = "number"
	resolveUUID    = "uuid"
	resolveText    = "text"
)

// mixIDTable is the stored row an id hole names: its table, the column its value is and Where the
// rows of that table of the hole's kind ("" for every row); or no Table, and Why the replay can
// name no such row of the copy.
type mixIDTable struct {
	Table, Column, Where string
	Why                  string
}

// pool names the pool of the copy's own ids of t (mixPools.ids).
func (t mixIDTable) pool() string {
	if t.Where == "" {
		return t.Table
	}
	return t.Table + " where " + t.Where
}

// How the copy holds the rows an id hole names, by its rule (copyRules): each replica writes its
// own row under the replica's id (copyReplicaID), or the copy keeps the clone's row once, under
// the id production gave it.
const (
	mixIDReplicated = "replicated"
	mixIDOnce       = "once"
)

// held is how the copy holds t's rows, mixIDReplicated or mixIDOnce, or "" and why it holds none
// a request could name.
func (t mixIDTable) held() (how, why string) {
	if t.Table == "" {
		return "", t.Why
	}
	rule, ok := copyRules[t.Table]
	switch {
	case !ok:
		return "", t.Table + ", which no copy rule names"
	case rule.Table == copyRuleGlobal:
		return mixIDOnce, ""
	case rule.Table != copyRuleReplicate:
		return "", fmt.Sprintf("%s, which the copy holds no row of (its rule is %s)", t.Table, rule.Table)
	case rule.ReplicaWhere == "" && (slices.Contains(rule.UUIDCols, t.Column) || slices.Contains(rule.IDCols, t.Column)):
		return mixIDReplicated, ""
	}
	// The copy writes the column as the clone holds it, so the production value names the clone's
	// row.
	return mixIDOnce, ""
}

// mixUUIDTables are what each id hole ({id}, {room} or {block_id}) names, by the path segment
// before it. TestEveryIDHoleOfTheServerNamesATable holds it to every such hole of the server's
// workload routes and to the kind each route states its {id} is.
var mixUUIDTables = map[string]mixIDTable{
	"agent-tokens": {Table: "agent_tokens", Column: "id"},
	"artifacts":    {Table: "artifacts", Column: "id"},
	"asks":         {Table: "asks", Column: "id"},
	"blocks":       {Table: "document_block_texts", Column: "block_id"},
	"broadcasts":   {Table: "broadcasts", Column: "id"},
	"comments":     {Table: "comments", Column: "id"},
	// The secrets broker holds credential grants and requests, machine logins and sign-ins, in a
	// database the copy does not hold; Dispatch relays these routes to it.
	"credential-grants":   {Why: "a credential grant, which the secrets broker holds outside Dispatch's database"},
	"credential-requests": {Why: "a credential request, which the secrets broker holds outside Dispatch's database"},
	"decisions":           {Table: "document_block_texts", Column: "block_id"},
	"definitions":         {Table: "definitions", Column: "id"},
	"deploy-runs":         {Table: "delivery_runs", Column: "run_id"},
	"doc":                 {Table: "artifacts", Column: "id"},
	"documents":           {Table: "artifacts", Column: "id"},
	"going-requests":      {Table: "going_requests", Column: "id"},
	"handoffs":            {Table: "handoffs", Column: "id"},
	"machine-logins":      {Why: "a machine login, which the secrets broker holds outside Dispatch's database"},
	"messages":            {Table: "messages", Column: "id"},
	"near-copy-checks":    {Table: "near_copy_checks", Column: "id"},
	"nodes":               {Table: "graph_nodes", Column: "id"},
	"plans":               {Table: "graph_nodes", Column: "id", Where: "kind = 'plan'"},
	"priorities":          {Table: "priority_nodes", Column: "id"},
	"requests":            {Table: "going_requests", Column: "id"},
	"results":             {Table: "check_results", Column: "id"},
	"runs":                {Table: "delivery_runs", Column: "run_id"},
	"search-records":      {Table: "search_records", Column: "id"},
	"session-groups":      {Table: "delivery_session_groups", Column: "id"},
	"signins":             {Why: "a sign-in, which the secrets broker holds outside Dispatch's database"},
	"steps":               {Table: "graph_nodes", Column: "id", Where: "kind = 'step'"},
	"threads":             {Table: "user_threads", Column: "thread_id"},
	"{kind}":              {Why: "an item of whatever kind the path's {kind} names"},
}

// holeResolver is how a hole of route is filled: the resolver and, for an id, the row it names;
// "" for a hole with no resolver.
func holeResolver(route, hole string) (resolver string, table mixIDTable) {
	segments := strings.Split(strings.TrimPrefix(route, "/"), "/")
	prev := ""
	for _, seg := range segments {
		if seg == "{"+hole+"}" {
			break
		}
		prev = seg
	}
	switch hole {
	case "key":
		if prev == "projects" {
			return resolveProject, mixIDTable{}
		}
		return resolveIssue, mixIDTable{}
	case "session_id":
		return resolveSession, mixIDTable{}
	case "number":
		return resolveNumber, mixIDTable{}
	case "id", "room", "block_id":
		table, ok := mixUUIDTables[prev]
		if !ok {
			table.Why = fmt.Sprintf("an id under %q, which mixUUIDTables names no table for", prev)
		}
		return resolveUUID, table
	case "slug", "phase", "owner", "repo":
		// A hole the mix keeps as a placeholder (keyOrUUID is false, mix_redact.go): a document
		// slug, a handoff phase, a GitHub owner or repository. The replay sends the placeholder
		// the spread drew; the real value was redacted and cannot be recovered.
		return resolveText, mixIDTable{}
	}
	return "", mixIDTable{}
}

// redactedHole is whether the spread of route r's hole holds a placeholder the redactor wrote for
// a value that was no key, id or number (mix_redact.go), which names nothing of the copy.
func redactedHole(r *mixRoute, hole string) bool {
	if r == nil {
		return false
	}
	for _, k := range r.Keys {
		if k.Hole != hole {
			continue
		}
		for _, top := range k.Top {
			if n, ok := strings.CutPrefix(top.Key, hole+"-"); ok && numberShape.MatchString(n) {
				return true
			}
		}
	}
	return false
}

// routeHoles are the wildcards of a pattern, in order.
func routeHoles(route string) []string {
	var out []string
	for _, seg := range strings.Split(route, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}"))
		}
	}
	return out
}

// mixBodyGen writes the body of a write of entry e: the run's marker in its text.
type mixBodyGen func(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (body any, target string)

// mixBodyGens are the writes the replay has a body for, by mount; any other write has none and
// is refused or left out (mixRefuseAbove). A DELETE has none on purpose: the replay deletes
// nothing of the copy.
var mixBodyGens = map[string]mixBodyGen{
	"POST /api/v1/issues":                           genIssueCreate,
	"POST /api/v1/issues/{key}/comments":            genComment,
	"POST /api/v1/issues/{key}/asks":                genAsk,
	"POST /api/v1/agents/{session_id}/messages":     genMessage,
	"POST /api/v1/issues/{key}/messages":            genIssueMessage,
	"PATCH /api/v1/issues/{key}":                    genPatchIssue,
	"POST /api/v1/issues/{key}/artifacts":           genUploadArtifact,
	"POST /api/v1/projects/{key}/artifacts":         genUploadArtifact,
	"POST /api/v1/issues/{key}/claim":               genClaim,
	"PUT /api/v1/issues/{key}/design-gates":         genDesignGates,
	"PUT /api/v1/issues/{key}/role-holders":         genRoleHolders,
	"POST /api/v1/issues/{key}/handoffs/{phase}":    genHandoff,
	"PUT /api/v1/issues/{key}/plans/{id}":           genPlanRecord,
	"PUT /api/v1/issues/{key}/steps/{id}":           genStepRecord,
	"PUT /api/v1/issues/{key}/steps/{id}/rating":    genStepRating,
	"POST /api/v1/issues/{key}/results":             genCheckResult,
	"POST /api/v1/issues/{key}/results/dry-run":     genCheckResult,
	"POST /api/v1/results/{id}/retract":             genRetract,
	"PATCH /api/v1/comments/{id}":                   genEditComment,
	"POST /api/v1/asks/{id}/answer":                 genAnswerAsk,
	"POST /api/v1/artifacts/{id}/approval-requests": genApprovalRequest,
	"POST /api/v1/artifacts/{id}/edits":             genArtifactEdit,
	"POST /api/v1/artifacts/{id}/plan-reviews":      genPlanReview,
	"POST /api/v1/deploys":                          genDeploy,
	"POST /api/v1/markdown/round-trip":              genMarkdownRoundTrip,
	"POST /api/v1/markdown/file-round-trip":         genFileRoundTrip,
	"PUT /api/v1/me/documents/{id}/read":            genDocumentRead,
	"PUT /api/v1/me/issues/{key}/state":             genUserState,
	"PUT /api/v1/me/threads/{id}/read":              genThreadRead,
	"POST /api/v1/me/inbox/dismiss":                 genInboxDismiss,
}

// mixBodyTargets are the writes whose body, not their path, names their target, with the event
// type of copy.json's write_targets whose split by project their targets follow.
var mixBodyTargets = map[string]string{
	"POST /api/v1/issues": "issue.created",
}

// mixQueryModifiers are the query fields that page, expand, sort or time-travel a read and never
// name what it reads. A read whose declared query holds a field outside them is classed in
// mixReadQueries.
var mixQueryModifiers = []string{"limit", "offset", "as_of", "include", "sort"}

// mixReadQuery is what the replay sends in the query of one read. Subject is the declared fields
// that name what the read reads, nil where its path names that or it reads a whole collection,
// which its other fields narrow. Query is the template modeledQuery fills, "" for no query. A
// read with a Subject and no Query is left out (gap).
type mixReadQuery struct {
	Subject []string
	Query   string
}

// mixReadQueries are the workload reads whose declared query holds a field outside
// mixQueryModifiers, by mount. TestEveryReadOfTheServerSendsTheQueryItDeclares holds it to every
// such read the server mounts and to the fields each declares. The templates' draws are
// modeledQuery's: {project} a project by its issues, {key} an issue by the issue read's spread,
// {key_ref} that issue as a dispatch:// reference, {repo} a repository of the copy's deploys,
// {words} two words of the copy's text, {question} the question map's kind and id, {search} a
// search's words and shape, and the correlated {handoff_ids}, {from_version} and {to_version}.
var mixReadQueries = map[string]mixReadQuery{
	"GET /api/v1/agents/known":                                           {Subject: []string{"id"}},
	"GET /api/v1/agents/states":                                          {Subject: []string{"id", "role"}},
	"GET /api/v1/agents/{session_id}/answers":                            {},
	"GET /api/v1/agents/{session_id}/stream/history":                     {Subject: []string{"before"}},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": {},
	"GET /api/v1/artifacts/{id}/asks":                                    {},
	"GET /api/v1/artifacts/{id}/changes":                                 {Subject: []string{"from", "to"}, Query: "from={from_version}&to={to_version}"},
	"GET /api/v1/artifacts/{id}/events":                                  {},
	"GET /api/v1/artifacts/{id}/spec-form":                               {},
	"GET /api/v1/artifacts/{id}/text":                                    {},
	"GET /api/v1/artifacts/{id}/versions/{number}":                       {},
	"GET /api/v1/asks/open":                                              {Subject: []string{"author_session", "project"}, Query: "project={project}"},
	"GET /api/v1/block-links":                                            {Subject: []string{"from", "to"}},
	"GET /api/v1/ci-verification":                                        {Subject: []string{"issue", "owner", "repo", "number", "sha"}},
	"GET /api/v1/comments/{id}":                                          {},
	"GET /api/v1/comments/{id}/history":                                  {},
	"GET /api/v1/credential-grants":                                      {},
	"GET /api/v1/credential-requests":                                    {},
	"GET /api/v1/delivery/measures":                                      {},
	"GET /api/v1/delivery/pipeline":                                      {},
	"GET /api/v1/delivery/timeline":                                      {},
	"GET /api/v1/deploys":                                                {Subject: []string{"repo"}, Query: "repo={repo}"},
	"GET /api/v1/events/log":                                             {},
	"GET /api/v1/inbox":                                                  {},
	"GET /api/v1/issues":                                                 {Query: "project={project}"},
	"GET /api/v1/issues/resolve":                                         {Subject: []string{"ref"}, Query: "ref={key}"},
	"GET /api/v1/issues/{key}":                                           {},
	"GET /api/v1/issues/{key}/artifacts":                                 {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                     {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        {},
	"GET /api/v1/issues/{key}/asks":                                      {},
	"GET /api/v1/issues/{key}/comments":                                  {Query: "artifact=spec"},
	"GET /api/v1/issues/{key}/events":                                    {Query: "after=0&limit=200"},
	"GET /api/v1/issues/{key}/handoffs/bodies":                           {Subject: []string{"ids"}, Query: "ids={handoff_ids}"},
	"GET /api/v1/issues/{key}/messages":                                  {},
	"GET /api/v1/issues/{key}/references":                                {},
	"GET /api/v1/issues/{key}/results":                                   {},
	"GET /api/v1/lenses":                                                 {Subject: []string{"on"}},
	"GET /api/v1/me/agreements":                                          {},
	"GET /api/v1/me/answers":                                             {},
	"GET /api/v1/me/replies":                                             {},
	"GET /api/v1/me/reviews":                                             {},
	"GET /api/v1/messages/{id}/history":                                  {},
	"GET /api/v1/near-copy-checks":                                       {Subject: []string{"project"}, Query: "project={project}"},
	"GET /api/v1/priorities":                                             {},
	"GET /api/v1/projects/{key}/artifacts":                               {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                   {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      {},
	"GET /api/v1/projects/{key}/legion/observations":                     {Subject: []string{"from", "to"}},
	"GET /api/v1/projects/{key}/plans":                                   {},
	"GET /api/v1/projects/{key}/related":                                 {Subject: []string{"title", "text"}, Query: "title={words}"},
	"GET /api/v1/projects/{key}/results":                                 {Subject: []string{"commit"}},
	"GET /api/v1/reference-reads":                                        {Subject: []string{"read"}},
	"GET /api/v1/reference-targets":                                      {Subject: []string{"ref"}, Query: "ref={key_ref}"},
	"GET /api/v1/references":                                             {Subject: []string{"to", "from"}, Query: "to={key_ref}"},
	"GET /api/v1/references/questions":                                   {Subject: []string{"kind", "id"}, Query: "{question}"},
	"GET /api/v1/related-checks":                                         {},
	"GET /api/v1/repositories/{owner}/{repo}/snippet":                    {Subject: []string{"blob"}},
	"GET /api/v1/search":                                                 {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v1/search-records":                                         {Subject: []string{"from", "to"}},
	"GET /api/v1/search/results":                                         {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v1/words":                                                  {Subject: []string{"reader"}},
	"GET /api/v2/agents/states":                                          {Subject: []string{"id", "role"}},
	"GET /api/v2/agents/{session_id}/answers":                            {},
	"GET /api/v2/agents/{session_id}/artifacts":                          {},
	"GET /api/v2/agents/{session_id}/messages":                           {},
	"GET /api/v2/agents/{session_id}/stream/history":                     {Subject: []string{"before"}},
	"GET /api/v2/artifacts/{id}/asks":                                    {},
	"GET /api/v2/artifacts/{id}/changes":                                 {Subject: []string{"version_from", "version_to"}, Query: "version_from={from_version}&version_to={to_version}"},
	"GET /api/v2/artifacts/{id}/events":                                  {},
	"GET /api/v2/artifacts/{id}/references":                              {},
	"GET /api/v2/artifacts/{id}/versions/{number}":                       {},
	"GET /api/v2/asks":                                                   {},
	"GET /api/v2/block-links":                                            {Subject: []string{"from", "to"}},
	"GET /api/v2/ci-reconcile-passes":                                    {},
	"GET /api/v2/ci-verification":                                        {Subject: []string{"issue", "owner", "repo", "number", "sha"}},
	"GET /api/v2/comments/{id}/corrections":                              {},
	"GET /api/v2/delivery/measures":                                      {},
	"GET /api/v2/delivery/pipeline":                                      {},
	"GET /api/v2/delivery/timeline":                                      {},
	"GET /api/v2/deploys":                                                {Subject: []string{"repo"}, Query: "repo={repo}"},
	"GET /api/v2/design-gate-changes":                                    {Subject: []string{"day"}},
	"GET /api/v2/events":                                                 {},
	"GET /api/v2/events/pages":                                           {Subject: []string{"issue"}, Query: "issue={key}"},
	"GET /api/v2/issues":                                                 {Query: "project={project}"},
	"GET /api/v2/issues/{key}":                                           {},
	"GET /api/v2/issues/{key}/artifacts":                                 {},
	"GET /api/v2/issues/{key}/asks":                                      {},
	"GET /api/v2/issues/{key}/checks":                                    {},
	"GET /api/v2/issues/{key}/comments":                                  {},
	"GET /api/v2/issues/{key}/events":                                    {},
	"GET /api/v2/issues/{key}/handoffs":                                  {},
	"GET /api/v2/issues/{key}/references":                                {},
	"GET /api/v2/known-sessions":                                         {Subject: []string{"id"}},
	"GET /api/v2/lenses":                                                 {Subject: []string{"on", "chain"}},
	"GET /api/v2/me/marks":                                               {},
	"GET /api/v2/me/threads":                                             {},
	"GET /api/v2/merge-bot/groups":                                       {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/journal":                                      {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/shadow":                                       {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/staging":                                      {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/tree-checks":                                  {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-window/decisions":                                 {Subject: []string{"repo", "day"}},
	"GET /api/v2/messages/{id}/corrections":                              {},
	"GET /api/v2/nodes":                                                  {Subject: []string{"person"}},
	"GET /api/v2/priorities":                                             {},
	"GET /api/v2/projects/{key}/artifacts":                               {},
	"GET /api/v2/projects/{key}/issues":                                  {},
	"GET /api/v2/projects/{key}/legion/observations":                     {Subject: []string{"from", "to"}},
	"GET /api/v2/projects/{key}/near-copy-checks":                        {},
	"GET /api/v2/projects/{key}/plans":                                   {},
	"GET /api/v2/reference-reads":                                        {Subject: []string{"read"}},
	"GET /api/v2/reference-targets":                                      {Subject: []string{"ref"}, Query: "ref={key_ref}"},
	"GET /api/v2/references":                                             {Subject: []string{"to", "from"}, Query: "to={key_ref}"},
	"GET /api/v2/related-check-stats":                                    {},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":              {Subject: []string{"base", "from", "to"}},
	"GET /api/v2/repositories/{owner}/{repo}/snippet":                    {Subject: []string{"blob"}},
	"GET /api/v2/search-records":                                         {Subject: []string{"from", "to"}},
	"GET /api/v2/search-results":                                         {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v2/words":                                                  {Subject: []string{"reader"}},
}

// gap is why the replay cannot send e, "" when it can.
func (s *mixSetup) gap(e *mixEntry) string {
	var why []string
	if e.Family == familyWebsockets {
		why = append(why, "the replay opens no socket of this route")
	}
	for _, hole := range routeHoles(e.Route) {
		if e.poll && hole == "session_id" {
			continue
		}
		res, table := holeResolver(e.Route, hole)
		switch {
		case res == "":
			why = append(why, fmt.Sprintf("its placeholder {%s} has no resolver", hole))
		case res == resolveUUID:
			if how, none := table.held(); how == "" {
				why = append(why, fmt.Sprintf("its {%s} names %s", hole, none))
			} else if redactedHole(e.source, hole) {
				why = append(why, fmt.Sprintf("its {%s} values are placeholders the mix redacted, which name no row of %s", hole, table.Table))
			}
		}
	}
	mount := e.Method + " " + e.Route
	if e.Kind == kindRead {
		q := mixReadQueries[mount]
		switch {
		case len(q.Subject) > 0 && q.Query == "":
			why = append(why, fmt.Sprintf("its query names what it reads (%s), and the replay builds no such query", strings.Join(q.Subject, ", ")))
		case !s.pools.dry && strings.Contains(q.Query, "{handoff_ids}") && len(s.pools.handoffIssues) == 0:
			why = append(why, "its query names handoffs of its issue, and the copy holds none of an issue the mix names")
		case !s.pools.dry && strings.Contains(q.Query, "{from_version}") && len(s.pools.changePairs) == 0:
			why = append(why, "its query names two versions of its document, and the copy holds no document of two versions")
		}
	}
	if e.Kind == kindWrite {
		if mixBodyGens[mount] == nil {
			why = append(why, "the write has no body generator")
		}
		if typ, ok := mixBodyTargets[mount]; ok && len(s.createTargets[typ]) == 0 {
			why = append(why, fmt.Sprintf("its body names its target, and copy.json's write_targets hold no %s", typ))
		}
	}
	return strings.Join(why, "; ")
}

// mixRouteGaps names each route of more than mixRefuseAbove requests a day that the replay of doc
// on rec cannot send, and why: the inventory of TestEveryRouteOfTheMixHasAResolverAndAGenerator.
func mixRouteGaps(doc mixDocument, rec copyRecord) []string {
	s := &mixSetup{opt: mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay}, doc: doc, copy: rec, hour: -1,
		createTargets: map[string][]copyWriteTarget{}, pools: mixPools{dry: true}}
	for _, t := range rec.WriteTargets.Targets {
		s.createTargets[t.EventType] = append(s.createTargets[t.EventType], t)
	}
	s.planPopulations()
	s.planEntries()
	var out []string
	for _, e := range s.entries {
		if e.source.RequestsPerDay <= mixRefuseAbove {
			continue
		}
		if why := s.gap(e); why != "" {
			out = append(out, e.Name+": "+why)
		}
	}
	return out
}

// mixHoleDraw draws one hole's source values by the mix's spread: a top key by its weight, else a
// value of the rest's pool, which holds as many values as the spread names beyond its top. An id
// hole's table is the row it names and held how the copy holds that row (mixIDTable.held).
type mixHoleDraw struct {
	hole     string
	resolver string
	table    mixIDTable
	held     string
	top      []string
	cum      []float64
	rest     []string
}

// draw is one source value and whether it was drawn from the rest pool, "" for a hole whose spread
// holds none. For an id hole the rest pool holds the copy's own ids, which must be sent as drawn;
// a top key is a production id, which names one of its replicas where the copy replicates its row.
func (h *mixHoleDraw) draw(r *rand.Rand) (value string, pooled bool) {
	u := r.Float64()
	for i, c := range h.cum {
		if u < c {
			return h.top[i], false
		}
	}
	if len(h.rest) > 0 {
		return h.rest[r.IntN(len(h.rest))], true
	}
	if len(h.top) > 0 {
		return h.top[len(h.top)-1], false
	}
	return "", false
}

// planHoles builds the draws of every entry's holes.
func (s *mixSetup) planHoles() {
	for _, r := range s.doc.Routes {
		if r.Method == "GET" && r.Route == "/api/v1/issues/{key}" {
			for _, k := range r.Keys {
				if k.Hole == "key" {
					s.issueRead = s.newHoleDraw(r.Route, k)
				}
			}
		}
	}
	for _, e := range s.entries {
		e.routeHoles = routeHoles(e.Route)
		e.segments = strings.Split(strings.TrimPrefix(e.Route, "/"), "/")
		e.searchKeys = sortedKeys(e.source.SearchShapes)
		for _, hole := range e.routeHoles {
			var spread mixKeySpread
			for _, k := range e.source.Keys {
				if k.Hole == hole {
					spread = k
				}
			}
			spread.Hole = hole
			s.holes[e.Name] = append(s.holes[e.Name], s.newHoleDraw(e.Route, spread))
		}
	}
}

func (s *mixSetup) newHoleDraw(route string, spread mixKeySpread) *mixHoleDraw {
	h := &mixHoleDraw{hole: spread.Hole}
	h.resolver, h.table = holeResolver(route, spread.Hole)
	if h.resolver == resolveUUID {
		h.held, _ = h.table.held()
	}
	acc := 0.0
	for _, k := range spread.Top {
		acc += k.Weight
		h.top = append(h.top, k.Key)
		h.cum = append(h.cum, acc)
	}
	restN := spread.Distinct - len(spread.Top)
	if restN <= 0 || spread.RestWeight <= 0 {
		return h
	}
	switch h.resolver {
	case resolveIssue:
		h.rest = s.restKeys(restN, h.top)
	case resolveProject:
		for _, p := range s.projects {
			if !slices.Contains(h.top, p) && len(h.rest) < restN {
				h.rest = append(h.rest, p)
			}
		}
	case resolveUUID:
		pool := s.pools.ids[h.table.pool()]
		for _, id := range pool {
			if len(h.rest) == restN {
				break
			}
			if !slices.Contains(h.top, id) {
				h.rest = append(h.rest, id)
			}
		}
	case resolveNumber:
		for n := 1; len(h.rest) < restN; n++ {
			if v := strconv.Itoa(n); !slices.Contains(h.top, v) {
				h.rest = append(h.rest, v)
			}
		}
	}
	return h
}

// restKeys are n distinct issue keys of the copy's source issues (replica 0), none of top, drawn
// by the projects' issues from a stream of their own.
func (s *mixSetup) restKeys(n int, top []string) []string {
	total := 0
	if len(s.spanCum) > 0 {
		total = s.spanCum[len(s.spanCum)-1]
	}
	n = min(n, total-len(top))
	if n <= 0 {
		return nil
	}
	r := rand.New(rand.NewPCG(s.opt.rngSeed, 0x6d6978))
	seen := map[string]bool{}
	for _, k := range top {
		seen[k] = true
	}
	var out []string
	for tries := 0; len(out) < n && tries < 20*n+1000; tries++ {
		key := s.sourceKey(r)
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// sourceKey is a clone issue drawn by the projects' issues: a project by its N_P, an issue of it
// evenly.
func (s *mixSetup) sourceKey(r *rand.Rand) string {
	p := s.project(r)
	return p + "-" + strconv.Itoa(1+r.IntN(s.spans[p]))
}

// project draws a project by its issues.
func (s *mixSetup) project(r *rand.Rand) string {
	if len(s.projects) == 0 {
		return ""
	}
	x := r.IntN(s.spanCum[len(s.spanCum)-1])
	i, _ := slices.BinarySearch(s.spanCum, x+1)
	return s.projects[min(i, len(s.projects)-1)]
}

// replicaKey maps a source key to one of its m replicas evenly (decision 3's key rule, K4):
// replica r of P-n is P-(n + r*N_P). A key the copy does not hold (its project has no span, or n
// is past it) draws an issue of the same project, or of the copy when its project is not held,
// and is remapped.
func (s *mixSetup) replicaKey(source string, r *rand.Rand) (key string, remapped bool) {
	key, _, remapped = s.replicaKeyOf(source, r)
	return key, remapped
}

// replicaKeyOf is replicaKey with the replica it drew, whose ids a row of the issue's carries
// (copyReplicaID).
func (s *mixSetup) replicaKeyOf(source string, r *rand.Rand) (key string, replica int, remapped bool) {
	project, num, err := splitIssueKey(source)
	span := s.spans[project]
	if err != nil || span == 0 || num > span {
		remapped = true
		if span == 0 {
			project = s.project(r)
			span = s.spans[project]
		}
		if span == 0 {
			return source, 0, true
		}
		num = s.remapIssueNumber(span, r)
	}
	replica = r.IntN(s.copy.Multiple)
	return project + "-" + strconv.Itoa(num+replica*span), replica, remapped
}

// copyReplicaID is replica r of a uuid (K4's id rule): md5(id || ':' || r)::uuid, the id itself for
// replica 0.
func copyReplicaID(id string, replica int) string {
	if replica == 0 {
		return id
	}
	sum := md5.Sum([]byte(id + ":" + strconv.Itoa(replica)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// remapIssueNumber draws an issue number in 1..span for a key the copy does not hold, by the
// copy's issue sizes (K4's issue_bytes quantiles): a request is remapped more often to a larger
// issue, as production reads larger issues more (the plan's "Items", "by the copy's issue sizes").
// K4 holds the aggregate quantiles, not each held issue's bytes, so this models an issue's bytes
// by its rank through the quantile curve (sizeWeightedRank); per-issue sizes in K4 would let it
// weight each held issue by its own bytes.
func (s *mixSetup) remapIssueNumber(span int, r *rand.Rand) int {
	if span <= 1 || s.copy.Census.Sizes.Copy.IssueBytes.Max <= 0 {
		return 1 + r.IntN(span)
	}
	rank := sizeWeightedRank(s.copy.Census.Sizes.Copy.IssueBytes, r.Float64())
	return 1 + min(int(rank*float64(span)), span-1)
}

// sizeWeightedRank draws a rank in [0,1) from a density proportional to the issue size at that
// rank: it models an issue's bytes at normalized rank x as sizeFrom(d, x), the quantile curve, and
// draws x by inverse-transform over the area under that curve, piecewise linear between the
// quantile points. A right-skewed size distribution draws a higher rank more often.
func sizeWeightedRank(d copyDistribution, u float64) float64 {
	pts := []struct{ q, v float64 }{{0, 0}, {0.5, d.P50}, {0.9, d.P90}, {0.95, d.P95}, {0.99, d.P99}, {1, d.Max}}
	areas := make([]float64, len(pts)-1)
	var total float64
	for i := 1; i < len(pts); i++ {
		areas[i-1] = (pts[i].q - pts[i-1].q) * (pts[i-1].v + pts[i].v) / 2
		total += areas[i-1]
	}
	if total <= 0 {
		return u
	}
	target := u * total
	for i := 1; i < len(pts); i++ {
		if target <= areas[i-1] || i == len(pts)-1 {
			frac := 0.0
			if areas[i-1] > 0 {
				frac = min(target/areas[i-1], 1)
			}
			return pts[i-1].q + frac*(pts[i].q-pts[i-1].q)
		}
		target -= areas[i-1]
	}
	return u
}

// mixSourceRef is one source a question can be asked on: its kind and id.
type mixSourceRef struct {
	Kind string
	ID   string
}

// mixPools are the copy's own values a request draws that copy.json does not hold: the ids of each
// table an id hole names, by its pool name (mixIDTable.pool), the question-map sources of each
// clone issue (replica 0), the words of its text, the documents, handoffs, blocks, versions and
// repositories a document, handoff, block, version or github route names, and the handoffs,
// documents of two versions and deployed repositories a read's query names (correlate). A dry plan
// makes its own (dryMixPools).
type mixPools struct {
	ids     map[string][]string
	sources map[string][]mixSourceRef
	words   []string
	// docs is each owner's documents, keyed by the owner the route names: an issue by its source
	// (replica 0) key, since a replica issue holds the same slugs, or a project by its key, whose
	// slugs already hold the replica suffix K4 gives a project document.
	docs          map[string][]mixDoc
	docIssues     []string            // issue source keys that hold a document
	docProjects   []string            // project keys that hold a document
	phases        map[string][]string // issue source key -> its handoff phases
	phaseIssues   []string
	handoffs      map[string][]string // issue source key -> its handoff ids
	handoffIssues []string
	blockPairs    [][2]string // (artifact id, block id) the copy holds
	versionPairs  [][2]string // (artifact id, version number) the copy holds
	changePairs   [][2]string // (artifact id, its newest version number, 2 or more) the copy holds
	repos         [][2]string // (owner, repo) the copy holds
	deployRepos   []string    // owner/repo of the copy's deploys
	dry           bool
}

// mixDoc is one document of an owner: its slug and the version numbers it holds.
type mixDoc struct {
	slug     string
	versions []string
}

// mixIDPools are the tables of mixUUIDTables whose rows the copy holds, each once and in a stable
// order: the pools of the copy's own ids an id hole's rest draws from. A table's index names it in
// a dry plan's made-up ids.
func mixIDPools() []mixIDTable {
	seen := map[string]bool{}
	var out []mixIDTable
	for _, segment := range sortedKeys(mixUUIDTables) {
		table := mixUUIDTables[segment]
		if how, _ := table.held(); how == "" || seen[table.pool()] {
			continue
		}
		seen[table.pool()] = true
		out = append(out, table)
	}
	slices.SortFunc(out, func(a, b mixIDTable) int { return cmp.Compare(a.pool(), b.pool()) })
	return out
}

// mixSourceTables pair a question source's kind with its table: the pools loadMixPools reads and the
// dry question source draws from.
var mixSourceTables = []struct{ Kind, Table string }{
	{"artifact", "artifacts"},
	{"ask", "asks"},
	{"comment", "comments"},
	{"message", "messages"},
}

// dryMixPools are the pools of a plan that sends nothing: made-up ids, n of each table, and words.
func dryMixPools(n int) mixPools {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, dry: true}
	for ti, table := range mixIDPools() {
		for i := range n {
			p.ids[table.pool()] = append(p.ids[table.pool()], fmt.Sprintf("00000000-0000-4000-a%03d-%012d", ti, i+1))
		}
	}
	for i := range 64 {
		p.words = append(p.words, fmt.Sprintf("word%d", i+1))
	}
	return p
}

// correlate draws a document, handoff, block, version or repository of the copy for a route whose
// holes name one, so its path points at an item the copy holds rather than a redacted placeholder
// (the slug, phase, owner, repo and block holes mix-fetch cannot keep), and the handoffs or the
// versions a read's query names with the item its path names. It returns each hole's value and
// source value, each query draw's value by its placeholder ({handoff_ids}), how many draws the
// copy could not pair (remapped), and the issue key the path names; nil for a route that names no
// such item, which the per-hole resolvers fill.
func (d *mixDrawer) correlate(r *rand.Rand, e *mixEntry) (vals, srcs map[string]string, remapped int, issueKey string) {
	s := d.s
	holes := e.routeHoles
	has := func(h string) bool { return slices.Contains(holes, h) }
	query := mixReadQueries[e.Method+" "+e.Route].Query
	switch {
	case has("owner") && has("repo"):
		o, p := s.drawRepo(r)
		return map[string]string{"owner": o, "repo": p}, map[string]string{"owner": o, "repo": p}, 0, ""
	case has("block_id"):
		id, blk := s.drawBlock(r)
		return map[string]string{"id": id, "block_id": blk}, map[string]string{"id": id, "block_id": blk}, 0, ""
	case has("slug"):
		return d.correlateDoc(r, e, has("number"))
	case has("phase"):
		return d.correlatePhase(r, e)
	case has("number") && has("id"):
		id, num := s.drawVersion(r)
		return map[string]string{"id": id, "number": num}, map[string]string{"id": id, "number": num}, 0, ""
	case strings.Contains(query, "{handoff_ids}"):
		return d.correlateHandoffs(r, e)
	case strings.Contains(query, "{from_version}"):
		id, from, to := s.drawChange(r)
		return map[string]string{"id": id, "{from_version}": from, "{to_version}": to}, map[string]string{"id": id}, 0, ""
	}
	return nil, nil, 0, ""
}

// mixHandoffIDsMax is the most handoff ids one read of their bodies names
// (GET /api/v1/issues/{key}/handoffs/bodies takes 1 to 20).
const mixHandoffIDsMax = 20

// correlateHandoffs draws the issue e's key spread names and the ids of its handoffs, those of the
// replica the key names, redrawing a key the copy holds no handoff of from the issues that hold one
// (remapped).
func (d *mixDrawer) correlateHandoffs(r *rand.Rand, e *mixEntry) (map[string]string, map[string]string, int, string) {
	s := d.s
	src := ""
	if h := s.keyHole(e); h != nil {
		src, _ = h.draw(r)
	}
	if s.pools.dry {
		source := cmp.Or(src, s.sourceKey(r))
		key, replica, _ := s.replicaKeyOf(source, r)
		id := copyReplicaID(fmt.Sprintf("00000000-0000-4000-c000-%012d", 1+r.IntN(1000)), replica)
		return map[string]string{"key": key, "{handoff_ids}": id}, map[string]string{"key": source}, 0, key
	}
	remapped := 0
	ids := s.pools.handoffs[src]
	if len(ids) == 0 {
		if len(s.pools.handoffIssues) > 0 {
			src = s.pools.handoffIssues[r.IntN(len(s.pools.handoffIssues))]
			ids = s.pools.handoffs[src]
		}
		remapped++
	}
	if len(ids) == 0 {
		return nil, nil, 0, ""
	}
	key, replica, _ := s.replicaKeyOf(src, r)
	named := make([]string, 0, min(len(ids), mixHandoffIDsMax))
	for _, id := range ids[:min(len(ids), mixHandoffIDsMax)] {
		named = append(named, copyReplicaID(id, replica))
	}
	return map[string]string{"key": key, "{handoff_ids}": strings.Join(named, ",")}, map[string]string{"key": src}, remapped, key
}

// drawChange draws a document of two versions or more the copy holds and its two newest version
// numbers, older first; a made-up document in a dry plan.
func (s *mixSetup) drawChange(r *rand.Rand) (id, from, to string) {
	if !s.pools.dry && len(s.pools.changePairs) > 0 {
		p := s.pools.changePairs[r.IntN(len(s.pools.changePairs))]
		if n, err := strconv.Atoi(p[1]); err == nil && n >= 2 {
			return p[0], strconv.Itoa(n - 1), p[1]
		}
	}
	return fmt.Sprintf("00000000-0000-4000-8002-%012d", 1+r.IntN(1000)), "1", "2"
}

// deployRepo is a repository the copy's deploys name, as owner/repo; one drawRepo draws in a dry
// plan or a copy with no deploy.
func (s *mixSetup) deployRepo(r *rand.Rand) string {
	if !s.pools.dry && len(s.pools.deployRepos) > 0 {
		return s.pools.deployRepos[r.IntN(len(s.pools.deployRepos))]
	}
	owner, repo := s.drawRepo(r)
	return owner + "/" + repo
}

// keyHole is entry e's {key} hole draw, nil when it has none.
func (s *mixSetup) keyHole(e *mixEntry) *mixHoleDraw {
	for _, h := range s.holes[e.Name] {
		if h.hole == "key" {
			return h
		}
	}
	return nil
}

// correlateDoc draws a document of the owner e's key spread names (a project when its {key} is a
// project, else an issue), and a version number when withNumber: an issue by its source key among
// the issues that hold a document, then one of that issue's slugs, which a replica issue holds the
// same; a project the same over its documents, whose slugs already hold the replica suffix. A key
// the copy cannot pair with a document is redrawn from the owners that hold one, and counted
// remapped.
func (d *mixDrawer) correlateDoc(r *rand.Rand, e *mixEntry, withNumber bool) (map[string]string, map[string]string, int, string) {
	s := d.s
	res, _ := holeResolver(e.Route, "key")
	project := res == resolveProject
	src := ""
	if h := s.keyHole(e); h != nil {
		src, _ = h.draw(r)
	}
	if s.pools.dry {
		key := src
		var source string
		if project {
			if key == "" || s.spans[key] == 0 {
				key = s.project(r)
			}
			source = key
		} else {
			source = cmp.Or(src, s.sourceKey(r))
			key, _ = s.replicaKey(source, r)
		}
		slug := "slug-" + strconv.Itoa(1+r.IntN(50))
		vals := map[string]string{"key": key, "slug": slug}
		srcs := map[string]string{"key": source, "slug": slug}
		if withNumber {
			vals["number"], srcs["number"] = "1", "1"
		}
		return vals, srcs, 0, key
	}
	remapped := 0
	docs := s.pools.docs[src]
	if len(docs) == 0 {
		pool := s.pools.docIssues
		if project {
			pool = s.pools.docProjects
		}
		if len(pool) > 0 {
			src = pool[r.IntN(len(pool))]
			docs = s.pools.docs[src]
		}
		remapped++
	}
	if len(docs) == 0 {
		return nil, nil, 0, ""
	}
	doc := docs[r.IntN(len(docs))]
	key := src
	if project {
		if s.spans[src] == 0 {
			key = s.project(r)
			remapped++
		}
	} else {
		key, _ = s.replicaKey(src, r)
	}
	vals := map[string]string{"key": key, "slug": doc.slug}
	srcs := map[string]string{"key": src, "slug": doc.slug}
	if withNumber {
		num := "1"
		if len(doc.versions) > 0 {
			num = doc.versions[r.IntN(len(doc.versions))]
		}
		vals["number"], srcs["number"] = num, num
	}
	return vals, srcs, remapped, key
}

// correlatePhase draws a handoff phase of the issue e's key spread names, redrawing a key the copy
// holds no handoff of from the issues that hold one (remapped).
func (d *mixDrawer) correlatePhase(r *rand.Rand, e *mixEntry) (map[string]string, map[string]string, int, string) {
	s := d.s
	src := ""
	if h := s.keyHole(e); h != nil {
		src, _ = h.draw(r)
	}
	if s.pools.dry {
		source := cmp.Or(src, s.sourceKey(r))
		key, _ := s.replicaKey(source, r)
		phase := "phase-" + strconv.Itoa(1+r.IntN(4))
		return map[string]string{"key": key, "phase": phase}, map[string]string{"key": source, "phase": phase}, 0, key
	}
	remapped := 0
	phases := s.pools.phases[src]
	if len(phases) == 0 {
		if len(s.pools.phaseIssues) > 0 {
			src = s.pools.phaseIssues[r.IntN(len(s.pools.phaseIssues))]
			phases = s.pools.phases[src]
		}
		remapped++
	}
	if len(phases) == 0 {
		return nil, nil, 0, ""
	}
	key, _ := s.replicaKey(src, r)
	phase := phases[r.IntN(len(phases))]
	return map[string]string{"key": key, "phase": phase}, map[string]string{"key": src, "phase": phase}, remapped, key
}

// drawRepo draws a repository the copy holds as owner and repo; a made-up one in a dry plan or an
// empty pool.
func (s *mixSetup) drawRepo(r *rand.Rand) (owner, repo string) {
	if !s.pools.dry && len(s.pools.repos) > 0 {
		p := s.pools.repos[r.IntN(len(s.pools.repos))]
		return p[0], p[1]
	}
	return "owner-" + strconv.Itoa(1+r.IntN(4)), "repo-" + strconv.Itoa(1+r.IntN(20))
}

// drawBlock draws an artifact and one of its block ids the copy holds; a made-up pair otherwise.
func (s *mixSetup) drawBlock(r *rand.Rand) (id, block string) {
	if !s.pools.dry && len(s.pools.blockPairs) > 0 {
		p := s.pools.blockPairs[r.IntN(len(s.pools.blockPairs))]
		return p[0], p[1]
	}
	return fmt.Sprintf("00000000-0000-4000-8001-%012d", 1+r.IntN(1000)), fmt.Sprintf("b%d", 1+r.IntN(50))
}

// drawVersion draws an artifact and one of its version numbers the copy holds; a made-up pair
// otherwise.
func (s *mixSetup) drawVersion(r *rand.Rand) (id, number string) {
	if !s.pools.dry && len(s.pools.versionPairs) > 0 {
		p := s.pools.versionPairs[r.IntN(len(s.pools.versionPairs))]
		return p[0], p[1]
	}
	return fmt.Sprintf("00000000-0000-4000-8001-%012d", 1+r.IntN(1000)), strconv.Itoa(1 + r.IntN(5))
}

// mixRequest is one request the replay sends.
type mixRequest struct {
	entry *mixEntry
	// method and path are what is sent, the path with its query.
	method, path string
	who          who
	anonymous    bool
	// reader is the simulated reader whose validators the request keeps.
	reader string
	// conditional is whether the request sends and keeps validators: a GET other than the
	// answers poll.
	conditional bool
	body        any
	// marker is the write's counter (markerTag), 0 for a read; target the project its body names.
	marker int64
	target string
	// remapped counts the keys of the request the copy does not hold; sources are each hole's
	// source values in order, which the plan counts the spreads by.
	remapped int
	sources  []string
}

// mixDrawer draws requests of the setup: one stream, an entry by its rate and then what the
// request names, so one -rng-seed gives one schedule.
type mixDrawer struct {
	s     *mixSetup
	cum   []float64
	total float64
	ids   []string
	// pollNext is the next session the answers poll takes, in turn.
	pollNext int
	nonce    int64
	marker   func() int64
}

// newMixDrawer draws over the setup's entries for the registered sessions ids; marker gives each
// write its counter.
func newMixDrawer(s *mixSetup, ids []string, nonce int64, marker func() int64) *mixDrawer {
	d := &mixDrawer{s: s, ids: ids, nonce: nonce, marker: marker}
	for _, e := range s.entries {
		d.total += e.total
		d.cum = append(d.cum, d.total)
	}
	return d
}

// pick is the entry at u in [0, 1), by rate.
func (d *mixDrawer) pick(u float64) *mixEntry {
	x := u * d.total
	for i, c := range d.cum {
		if x < c {
			return d.s.entries[i]
		}
	}
	return d.s.entries[len(d.s.entries)-1]
}

// draw is the next request: its entry, then its caller, reader, holes, query and body.
func (d *mixDrawer) draw(r *rand.Rand) mixRequest {
	s := d.s
	e := d.pick(r.Float64())
	req := mixRequest{entry: e, method: e.Method, conditional: e.Method == "GET" && !e.poll}
	switch kind := e.callerKind(r.Float64()); kind {
	case mixPersonKind:
		callers := 1
		if c, ok := e.source.Peers.CallerKinds[mixPersonKind]; ok && c.Callers > 0 {
			callers = c.Callers
		}
		req.who = who{person: "person-" + strconv.Itoa(r.IntN(callers))}
		req.reader = req.who.person
	case mixAnonymousKind:
		req.anonymous = true
		req.reader = mixAnonymousKind
	default:
		req.reader = "agent"
		if len(d.ids) > 0 {
			req.reader = d.ids[r.IntN(len(d.ids))]
		}
	}
	var b strings.Builder
	holes := s.holes[e.Name]
	hi := 0
	cvals, csrcs, crem, issueKey := d.correlate(r, e)
	req.remapped += crem
	for _, seg := range e.segments {
		b.WriteByte('/')
		if !strings.HasPrefix(seg, "{") {
			b.WriteString(seg)
			continue
		}
		h := holes[hi]
		hi++
		if e.poll && h.hole == "session_id" {
			id := ""
			if len(d.ids) > 0 {
				id = d.ids[d.pollNext%len(d.ids)]
				d.pollNext++
			}
			req.reader = id
			req.sources = append(req.sources, id)
			b.WriteString(id)
			continue
		}
		if v, ok := cvals[h.hole]; ok {
			req.sources = append(req.sources, csrcs[h.hole])
			b.WriteString(url.PathEscape(v))
			continue
		}
		src, pooled := h.draw(r)
		req.sources = append(req.sources, src)
		var value string
		switch h.resolver {
		case resolveIssue:
			var remapped bool
			value, remapped = s.replicaKey(src, r)
			if remapped {
				req.remapped++
			}
			issueKey = value
		case resolveProject:
			value = src
			if s.spans[value] == 0 {
				value = s.project(r)
				req.remapped++
			}
		case resolveUUID:
			value = src
			if !pooled && h.held == mixIDReplicated {
				value = copyReplicaID(src, r.IntN(s.copy.Multiple))
			}
		case resolveText:
			value = src
		case resolveNumber:
			value = cmp.Or(src, "1")
		case resolveSession:
			if len(d.ids) > 0 {
				value = d.ids[r.IntN(len(d.ids))]
			}
		}
		b.WriteString(url.PathEscape(value))
	}
	query := e.Query
	if modeled := d.modeledQuery(r, e, issueKey, cvals); modeled != "" {
		if query != "" {
			query += "&"
		}
		query += modeled
	}
	req.path = b.String()
	if query != "" {
		req.path += "?" + query
	}
	if e.Kind == kindWrite {
		if gen := mixBodyGens[e.Method+" "+e.Route]; gen != nil {
			if d.marker != nil {
				req.marker = d.marker()
			}
			session := ""
			if req.who.person == "" && !req.anonymous {
				session = req.reader
			}
			req.body, req.target = gen(s, e, r, markerTag(d.nonce, req.marker), session)
		}
	}
	return req
}

// modeledQuery is the query the request line does not hold and the replay models: the template of
// e's read (mixReadQueries) with each draw filled, those correlate drew beside the item the path
// names first.
func (d *mixDrawer) modeledQuery(r *rand.Rand, e *mixEntry, issueKey string, correlated map[string]string) string {
	s := d.s
	query := mixReadQueries[e.Method+" "+e.Route].Query
	if query == "" {
		return ""
	}
	for _, name := range sortedKeys(correlated) {
		if strings.HasPrefix(name, "{") {
			query = strings.ReplaceAll(query, name, url.QueryEscape(correlated[name]))
		}
	}
	key := func() string {
		if issueKey == "" {
			issueKey = s.issueKey(r)
		}
		return issueKey
	}
	for _, draw := range []struct {
		name  string
		value func() string
	}{
		{"{question}", func() string {
			kind, id := s.questionSource(r)
			return "kind=" + url.QueryEscape(kind) + "&id=" + url.QueryEscape(id)
		}},
		{"{search}", func() string { return s.searchQuery(r, e) }},
		{"{project}", func() string { return url.QueryEscape(s.project(r)) }},
		{"{key_ref}", func() string { return url.QueryEscape("dispatch://" + key()) }},
		{"{key}", func() string { return url.QueryEscape(key()) }},
		{"{repo}", func() string { return url.QueryEscape(s.deployRepo(r)) }},
		{"{words}", func() string { return url.QueryEscape(s.twoWords(r)) }},
	} {
		if strings.Contains(query, draw.name) {
			query = strings.ReplaceAll(query, draw.name, draw.value())
		}
	}
	return query
}

// issueKey is an issue of the copy drawn by the issue read's key spread.
func (s *mixSetup) issueKey(r *rand.Rand) string {
	if s.issueRead == nil {
		key, _ := s.replicaKey(s.sourceKey(r), r)
		return key
	}
	src, _ := s.issueRead.draw(r)
	key, _ := s.replicaKey(src, r)
	return key
}

// questionSource is the question-map poll's kind and id: a source of one of questionSourceKinds on
// an issue drawn by the issue read's key spread, each of that issue's sources evenly, so each kind
// in proportion to its sources; the id is the replica's.
func (s *mixSetup) questionSource(r *rand.Rand) (kind, id string) {
	source := ""
	if s.issueRead != nil {
		source, _ = s.issueRead.draw(r)
	} else {
		source = s.sourceKey(r)
	}
	replica := r.IntN(s.copy.Multiple)
	refs := s.pools.sources[source]
	if len(refs) == 0 && s.pools.dry {
		kind := mixSourceTables[r.IntN(len(mixSourceTables))].Kind
		return kind, copyReplicaID(fmt.Sprintf("00000000-0000-4000-b000-%012d", 1+r.IntN(1000)), replica)
	}
	if len(refs) == 0 {
		// The issue holds no source: the first the pool holds (questionFallback).
		refs = s.questionFallback
	}
	if len(refs) == 0 {
		return "artifact", ""
	}
	ref := refs[r.IntN(len(refs))]
	return ref.Kind, copyReplicaID(ref.ID, replica)
}

// twoWords are two words of the copy's own text.
func (s *mixSetup) twoWords(r *rand.Rand) string {
	words := s.pools.words
	if len(words) == 0 {
		return "load test"
	}
	return words[r.IntN(len(words))] + " " + words[r.IntN(len(words))]
}

// searchQuery is a search's query: two words of the copy's own text, and the parameters that give
// the day's search_shape in its share.
func (s *mixSetup) searchQuery(r *rand.Rand, e *mixEntry) string {
	route := e.source
	q := s.twoWords(r)
	shape := ""
	if len(route.SearchShapes) > 0 {
		var sum float64
		names := e.searchKeys
		for _, n := range names {
			sum += route.SearchShapes[n]
		}
		x := r.Float64() * sum
		for _, n := range names {
			if x < route.SearchShapes[n] {
				shape = n
				break
			}
			x -= route.SearchShapes[n]
		}
	}
	shape = strings.TrimSuffix(shape, "+broadened")
	out := "q=" + url.QueryEscape(q)
	switch shape {
	case "keyword":
		out += "&keywords_only=true"
	case "meaning-scoped", "meaning-joined":
		out += "&project=" + url.QueryEscape(s.project(r))
	case "none":
		out = "q=" + url.QueryEscape("the of and")
	}
	return out
}

// text is about n bytes of the copy's words after the marker.
func (s *mixSetup) text(r *rand.Rand, marker string, n int) string {
	var b strings.Builder
	b.WriteString(marker)
	words := s.pools.words
	if len(words) == 0 {
		words = []string{"load"}
	}
	for b.Len() < n {
		b.WriteByte(' ')
		b.WriteString(words[r.IntN(len(words))])
	}
	return b.String()
}

// sizeFrom draws a size from a distribution's quantiles, linear between them.
func sizeFrom(d copyDistribution, u float64) int {
	pts := []struct{ q, v float64 }{{0, 0}, {0.5, d.P50}, {0.9, d.P90}, {0.95, d.P95}, {0.99, d.P99}, {1, d.Max}}
	for i := 1; i < len(pts); i++ {
		if u <= pts[i].q {
			a, b := pts[i-1], pts[i]
			return int(a.v + (b.v-a.v)*(u-a.q)/(b.q-a.q))
		}
	}
	return int(d.Max)
}

// mixBodyMax bounds a write body's text.
const mixBodyMax = 256 << 10

// answerSize is a write's text size by its route's answer bytes, which echo what it wrote: between
// their p50 and p95.
func answerSize(e *mixEntry, r *rand.Rand) int {
	b := e.source.AnswerBytes
	n := float64(b.P50) + r.Float64()*float64(max(0, b.P95-b.P50))
	return int(min(max(n, 64), mixBodyMax))
}

// genIssueCreate is POST /api/v1/issues: its project follows the named day's split of
// issue.created by project (write_targets), its spec the copy's issue sizes.
func genIssueCreate(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	targets := s.createTargets[mixBodyTargets[e.Method+" "+e.Route]]
	var total int64
	for _, t := range targets {
		total += t.Count
	}
	project := ""
	if total > 0 {
		x := r.Int64N(total)
		for _, t := range targets {
			if x < t.Count {
				project = t.Project
				break
			}
			x -= t.Count
		}
	}
	size := min(max(sizeFrom(s.copy.Census.Sizes.Copy.IssueBytes, r.Float64()), 64), mixBodyMax)
	return map[string]any{"project": project, "title": s.text(r, marker, 40), "spec": s.text(r, marker, size)}, project
}

// genComment is a comment's body, of its route's answer size.
func genComment(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"body": s.text(r, marker, answerSize(e, r))}, ""
}

// genAsk is an ask with two options.
func genAsk(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"question": s.text(r, marker, 80), "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}}, ""
}

// genMessage is a person's message to a session: its body and its delivery, which the route
// requires (createAgentMessageInput, internal/dispatch/api/messages.go:100-102).
func genMessage(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"body": s.text(r, marker, answerSize(e, r)), "delivery": "btw"}, ""
}

// mixActor names the calling session in a write's body, as an agent write does (api.go's api
// comment); a person's request (session "") names nobody, since the identity header carries it.
func mixActor(body map[string]any, session string) map[string]any {
	if session != "" {
		body["actor"] = sessionActor(session)
	}
	return body
}

// mixHex is a 40-character hex string from marker, for a write body that names a commit.
func mixHex(marker string) string {
	sum := sha256.Sum256([]byte(marker))
	return hex.EncodeToString(sum[:20])
}

// genIssueMessage is POST /api/v1/issues/{key}/messages: its body carries the marker
// (createMessageInput, internal/dispatch/api/messages.go:29-31).
func genIssueMessage(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genPatchIssue is PATCH /api/v1/issues/{key}: a title under the cap, carrying the marker
// (updateIssueInput, internal/dispatch/api/issue_patch.go:42).
func genPatchIssue(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"title": s.text(r, marker, 40)}, ""
}

// genUploadArtifact is POST /api/v1/issues/{key}/artifacts and POST /api/v1/projects/{key}/artifacts:
// a markdown document named for the marker, its content the marker's text (jsonArtifactUpload,
// internal/dispatch/api/artifacts.go:124-135).
func genUploadArtifact(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"name": marker + ".md", "content": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genClaim is POST /api/v1/issues/{key}/claim: the calling session, no text (claimIssueInput,
// internal/dispatch/api/issue_claim.go:738-741).
func genClaim(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{}, session), ""
}

// genDesignGates is PUT /api/v1/issues/{key}/design-gates: the empty set, which the daemon
// publishes for an issue whose gates record none (issueDesignGatesInput,
// internal/dispatch/api/issue_design_gates.go:82-85).
func genDesignGates(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"gates": []any{}}, session), ""
}

// genRoleHolders is PUT /api/v1/issues/{key}/role-holders: the empty set, which the daemon
// publishes for an issue where no session holds a role (issueRoleHoldersInput,
// internal/dispatch/api/issue_role_holders.go:137-140).
func genRoleHolders(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"holders": []any{}}, session), ""
}

// genHandoff is POST /api/v1/issues/{key}/handoffs/{phase}: body is one JSON object as a string,
// carrying the marker (createHandoffInput, internal/dispatch/api/handoffs.go:45-48).
func genHandoff(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	inner, _ := json.Marshal(map[string]any{"note": s.text(r, marker, min(answerSize(e, r), 4096))})
	return mixActor(map[string]any{"body": string(inner)}, session), ""
}

// genPlanRecord is PUT /api/v1/issues/{key}/plans/{id}: the default source and one task
// (planRecordInput, internal/dispatch/api/plans.go:46-52).
func genPlanRecord(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	body := map[string]any{"generation": 1, "source": "default",
		"tasks": []any{map[string]any{"id": "task", "steps": []string{"planner"}}}}
	return mixActor(body, session), ""
}

// genStepRecord is PUT /api/v1/issues/{key}/steps/{id}: a report carrying the marker
// (stepRecordInput, internal/dispatch/api/steps.go:98-110).
func genStepRecord(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"report": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genStepRating is PUT /api/v1/issues/{key}/steps/{id}/rating: a rating and its reason, which the
// reason carries the marker (stepRatingInput, internal/dispatch/api/steps.go:141-144).
func genStepRating(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"rating": 3, "rating_reason": s.text(r, marker, 120)}, session), ""
}

// genCheckResult is POST /api/v1/issues/{key}/results and its dry run: a result naming a check, a
// commit and a verdict, its observed text carrying the marker (checkResultInput,
// internal/dispatch/api/results.go:101-115).
func genCheckResult(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	body := map[string]any{"check": "check", "commit": mixHex(marker), "verdict": "pass",
		"observed": s.text(r, marker, min(answerSize(e, r), 4096))}
	return mixActor(body, session), ""
}

// genRetract is POST /api/v1/results/{id}/retract: a reason carrying the marker
// (checkResultRetractionInput, internal/dispatch/api/results_retract.go:29-32).
func genRetract(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"reason": s.text(r, marker, 120)}, session), ""
}

// genEditComment is PATCH /api/v1/comments/{id}: a new body carrying the marker (editCommentInput,
// internal/dispatch/api/comment_actions.go:240-242).
func genEditComment(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genAnswerAsk is POST /api/v1/asks/{id}/answer: the required expected_edited_at (null, the ask
// was never edited) and a text carrying the marker (answerAskInput,
// internal/dispatch/api/ask_transitions.go:204-212).
func genAnswerAsk(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"expected_edited_at": nil, "text": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genApprovalRequest is POST /api/v1/artifacts/{id}/approval-requests: an optional summary
// carrying the marker (approvalRequestInput, internal/dispatch/api/reviews.go:631-634).
func genApprovalRequest(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"summary": s.text(r, marker, 120)}, session), ""
}

// genArtifactEdit is POST /api/v1/artifacts/{id}/edits: a summary carrying the marker and no ops,
// since the replay holds no quote of the copy's documents to anchor one (editArtifactInput,
// internal/dispatch/api/artifacts.go:1809-1812).
func genArtifactEdit(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"ops": []any{}, "summary": s.text(r, marker, 120)}, ""
}

// genPlanReview is POST /api/v1/artifacts/{id}/plan-reviews: the plan version it approves
// (createPlanReviewInput, internal/dispatch/api/reviews.go:1300-1302).
func genPlanReview(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"version": 1}, session), ""
}

// genDeploy is POST /api/v1/deploys: a program's build (deployInput,
// internal/dispatch/api/results_deploys.go:20-26).
func genDeploy(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"repo": "example/repo", "program": "dispatch", "commit": mixHex(marker)}, ""
}

// genMarkdownRoundTrip is POST /api/v1/markdown/round-trip: the text to check, carrying the marker
// (markdownRoundTripInput, internal/dispatch/api/markdown_round_trip.go:116-118). It writes nothing.
func genMarkdownRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"markdown": s.text(r, marker, answerSize(e, r))}, ""
}

// genFileRoundTrip is POST /api/v1/markdown/file-round-trip: the file bytes, which JSON encodes as
// base64 (fileRoundTripInput, internal/dispatch/api/markdown_round_trip.go:127-129). It writes nothing.
func genFileRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"file": []byte(s.text(r, marker, answerSize(e, r)))}, ""
}

// genDocumentRead is PUT /api/v1/me/documents/{id}/read: the read version (documentReadInput,
// internal/dispatch/api/decisions.go:886-888).
func genDocumentRead(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"version": 1}, ""
}

// genUserState is PUT /api/v1/me/issues/{key}/state: the caller's read mark (userIssueStateInput,
// internal/dispatch/api/state.go:69-79).
func genUserState(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"last_read_seq": 1}, session), ""
}

// genThreadRead is PUT /api/v1/me/threads/{id}/read: the time the mark moves to (threadReadInput,
// internal/dispatch/api/replies.go:973-975).
func genThreadRead(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339)}, ""
}

// genInboxDismiss is POST /api/v1/me/inbox/dismiss: the empty thread set with its seen replies
// (inboxDismissRequest, internal/dispatch/api/inbox_dismiss.go:261-265).
func genInboxDismiss(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"threads": []any{}, "seen_replies": map[string]any{}}, ""
}

// mixMessageSessions are the sessions the run addresses a message to: one in mixMessageEvery.
func mixMessageSessions(ids []string) []string {
	var out []string
	for i := 0; i < len(ids); i += mixMessageEvery {
		out = append(out, ids[i])
	}
	return out
}

// mixPlanCounts is what loadgen replay-plan -source mix prints: a dry walk of the run's schedule
// over -duration, which sends nothing.
type mixPlanCounts struct {
	MixSHA256       string         `json:"mix_sha256"`
	CopySHA256      string         `json:"copy_sha256"`
	MixHour         string         `json:"mix_hour"`
	RateMultiple    float64        `json:"rate_multiple"`
	SessionMultiple float64        `json:"session_multiple"`
	CorpusMultiple  int            `json:"corpus_multiple"`
	Changes         []mixChange    `json:"changes,omitempty"`
	Only            string         `json:"only,omitempty"`
	DurationS       float64        `json:"duration_s"`
	Sessions        int            `json:"sessions"`
	PollsPerSecond  float64        `json:"polls_per_second"`
	LiveSockets     int            `json:"live_sockets"`
	DocSockets      int            `json:"doc_sockets"`
	Messages        int            `json:"messages"`
	Entries         []mixPlanEntry `json:"entries"`
	// Offered counts every planned request but the answers polls, Polls those.
	Offered int `json:"offered"`
	Polls   int `json:"polls"`
	// PollsPerSession are the fewest and the most polls one session took.
	PollsPerSessionMin int `json:"polls_per_session_min"`
	PollsPerSessionMax int `json:"polls_per_session_max"`
	Remapped           int `json:"remapped"`
	// Holes are each entry's holes: the draws, the distinct source values and the top key's share.
	Holes []mixPlanHole `json:"holes"`
	// Targets are the projects the bodies of each body-target write named.
	Targets map[string]map[string]int `json:"targets,omitempty"`
	LeftOut []mixLeftOut              `json:"left_out,omitempty"`
}

// mixPlanEntry is one entry's rate and planned count.
type mixPlanEntry struct {
	Name      string  `json:"name"`
	PerSecond float64 `json:"per_second"`
	Offered   int     `json:"offered"`
}

// mixPlanHole is one hole's draws.
type mixPlanHole struct {
	Entry    string  `json:"entry"`
	Hole     string  `json:"hole"`
	Draws    int     `json:"draws"`
	Distinct int     `json:"distinct"`
	TopKey   string  `json:"top_key,omitempty"`
	TopShare float64 `json:"top_share"`
}

// sessionIDs are the replay's registered sessions.
func (s *mixSetup) sessionIDs() []string {
	ids := make([]string, s.sessions)
	for i := range ids {
		ids[i] = sessionID(i)
	}
	return ids
}

// totalPerSecond is every entry's rate together.
func (s *mixSetup) totalPerSecond() float64 {
	var t float64
	for _, e := range s.entries {
		t += e.total
	}
	return t
}

// planMix walks the replay's schedule dry over duration from stream: what loadgen run would send,
// counted.
func planMix(s *mixSetup, duration time.Duration, stream uint64) mixPlanCounts {
	out := mixPlanCounts{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.opt.hour, RateMultiple: s.opt.rate,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, Only: s.opt.only,
		DurationS: duration.Seconds(), Sessions: s.sessions, PollsPerSecond: s.pollsPerSecond,
		LiveSockets: s.liveSockets, DocSockets: s.docSockets, LeftOut: s.leftOut, Targets: map[string]map[string]int{}}
	ids := s.sessionIDs()
	out.Messages = len(mixMessageSessions(ids))
	var marker int64
	d := newMixDrawer(s, ids, 0, func() int64 { marker++; return marker })
	offered := map[string]int{}
	type holeTally struct {
		draws  int
		counts map[string]int
	}
	holes := map[string][]*holeTally{}
	perSession := map[string]int{}
	start := time.Unix(0, 0).UTC()
	plan := []rateSegment{{from: start, rate: s.totalPerSecond()}}
	openLoopPlan(s.opt.rngSeed, stream, plan, start, start.Add(duration), func(r *rand.Rand, _ time.Time, in bool) bool {
		req := d.draw(r)
		e := req.entry
		offered[e.Name]++
		if e.poll {
			out.Polls++
			perSession[req.reader]++
		} else {
			out.Offered++
		}
		out.Remapped += req.remapped
		if holes[e.Name] == nil {
			for range s.holes[e.Name] {
				holes[e.Name] = append(holes[e.Name], &holeTally{counts: map[string]int{}})
			}
		}
		for i, src := range req.sources {
			holes[e.Name][i].draws++
			holes[e.Name][i].counts[src]++
		}
		if req.target != "" {
			if out.Targets[e.Name] == nil {
				out.Targets[e.Name] = map[string]int{}
			}
			out.Targets[e.Name][req.target]++
		}
		return true
	})
	for _, e := range s.entries {
		out.Entries = append(out.Entries, mixPlanEntry{Name: e.Name, PerSecond: e.total, Offered: offered[e.Name]})
		for i, h := range s.holes[e.Name] {
			ph := mixPlanHole{Entry: e.Name, Hole: h.hole}
			if t := holes[e.Name]; t != nil {
				ph.Draws, ph.Distinct = t[i].draws, len(t[i].counts)
				if len(h.top) > 0 && t[i].draws > 0 {
					ph.TopKey = h.top[0]
					ph.TopShare = float64(t[i].counts[h.top[0]]) / float64(t[i].draws)
				}
			}
			out.Holes = append(out.Holes, ph)
		}
	}
	if len(ids) > 0 && out.Polls > 0 {
		out.PollsPerSessionMin = math.MaxInt
		for _, id := range ids {
			out.PollsPerSessionMin = min(out.PollsPerSessionMin, perSession[id])
			out.PollsPerSessionMax = max(out.PollsPerSessionMax, perSession[id])
		}
	}
	return out
}

// runMixReplayPlan is loadgen replay-plan -source mix: the run's flags, and -duration, counted dry.
func runMixReplayPlan(args []string) error {
	fs := newCommandFlagSet("replay-plan", "-source mix -mix <file> -copy <file> [flags]", "Prints JSON counts of the requests, sessions, polls and live sockets a saved-mix run would send over -duration.\nReads the mix and copy records without connecting to a stack.")
	mf := registerMixFlags(fs)
	fs.String("source", sourceMix, "the request source: "+sourceMix)
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the schedule and of every draw")
	duration := fs.Duration("duration", 180*time.Second, "the measured window the plan walks")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	o, err := mf.options(*rngSeed)
	if err != nil {
		return err
	}
	s, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(planMix(s, *duration, requestStream), "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

// runReplayPlanCommand is loadgen replay-plan: a saved mix's plan under -source mix, else a replay
// bundle's (replay_plan.go).
func runReplayPlanCommand(args []string) error {
	for i, a := range args {
		if a == "-source="+sourceMix || a == "--source="+sourceMix ||
			((a == "-source" || a == "--source") && i+1 < len(args) && args[i+1] == sourceMix) {
			return runMixReplayPlan(args)
		}
	}
	return runReplayPlan(args)
}
