package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The replay of a saved mix: loadgen run -source mix sends a named day's routes (mix.go) at the
// rate of one hour of that day times -rate-multiple, open loop, against a copy whose record
// (copy.go) says how its keys and ids map to the clone's. This file is the plan of such a run: its
// entries and their rates and its populations. The plan sends nothing: mix_replay_run.go sends it,
// and loadgen replay-plan -source mix counts it dry (mix_plan.go).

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
// credential. Every other kind is an agent's, sent with the copy's credential of that kind
// (mix_credentials.go).
const (
	mixPersonKind    = accesslog.KindUser
	mixAnonymousKind = accesslog.KindAnonymous
)

// mixReplayOptions are the replay's inputs: the saved mix and the copy record, the two multiples,
// the hour, the changes, the one entry -mix-only runs alone ("" for all), the pre-window phase's
// copies of each write (0 for a window), and the files of the copy's credential of each agent
// caller kind by kind, with the broker token's key.
type mixReplayOptions struct {
	mixPath, copyPath      string
	rate, sessions         float64
	hour                   string
	changes                []string
	only                   string
	rngSeed                uint64
	phaseCopies            int
	credentialFiles        map[string]string
	brokerKeyFile          string
	daemonBrokerTokensFile string
}

// mixFlags are the replay's flags, shared by loadgen run and loadgen replay-plan -source mix.
type mixFlags struct {
	mix, copy, hour, only  *string
	rate, sessions         *float64
	changes                *mixChangeFlags
	phaseCopies            *int
	credentialFiles        map[string]*string
	brokerKeyFile          *string
	daemonBrokerTokensFile *string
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
		phaseCopies: fs.Int("phase-copies", 0, "the pre-window phase's multiple M: send the mix's writes alone, each arrival M times at its offset, "+
			"copy k to replica k of its item with a marker of its own (1 writes to replica 0 alone); 0, the default, replays a window"),
		credentialFiles: map[string]*string{},
	}
	fs.Var(f.changes, "mix-change", "a change of the mix, repeatable: 'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>' or 'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>]'")
	for _, c := range mixCredentialFiles {
		f.credentialFiles[c.kind] = fs.String(c.flag, "", "file holding "+c.holds+", which each request the named day's line names caller kind "+
			c.kind+", or names a session under a "+c.kind+" credential, presents; a run whose mix holds such requests and no such file is refused")
	}
	f.brokerKeyFile = fs.String(mixBrokerKeyFlag, "", "file holding the PEM (EC PRIVATE KEY or PRIVATE KEY) of the P-256 key -broker-token-file's token is bound to, which signs each request's DPoP proof")
	f.daemonBrokerTokensFile = fs.String(mixDaemonTokensFlag, "", "JSON object mapping each copy project to its daemon's broker token, bound to -broker-key-file; required for daemon-only session writes that the mix names under broker-token")
	return f
}

// options validates the flags, each refusal naming its input.
func (f *mixFlags) options(rngSeed uint64) (mixReplayOptions, error) {
	o := mixReplayOptions{mixPath: *f.mix, copyPath: *f.copy, rate: *f.rate, sessions: *f.sessions, hour: *f.hour,
		changes: slices.Clone(*f.changes), only: *f.only, rngSeed: rngSeed, phaseCopies: *f.phaseCopies,
		credentialFiles: map[string]string{}, brokerKeyFile: *f.brokerKeyFile, daemonBrokerTokensFile: *f.daemonBrokerTokensFile}
	for kind, path := range f.credentialFiles {
		o.credentialFiles[kind] = *path
	}
	switch {
	case o.mixPath == "":
		return o, fmt.Errorf("-mix is required with -source %s", sourceMix)
	case o.copyPath == "":
		return o, fmt.Errorf("-copy is required with -source %s", sourceMix)
	case !finite(o.rate) || o.rate <= 0:
		return o, fmt.Errorf("-rate-multiple must be more than 0, not %g", o.rate)
	case !finite(o.sessions) || o.sessions <= 0:
		return o, fmt.Errorf("-session-multiple must be more than 0, not %g", o.sessions)
	case o.phaseCopies < 0:
		return o, fmt.Errorf("-phase-copies must be at least 1, or 0 for a window, not %d", o.phaseCopies)
	}
	if _, err := parseMixHour(o.hour); err != nil {
		return o, err
	}
	return o, nil
}

// mixFlagNames are the replay's own flags, which run refuses without -source mix.
func mixFlagNames() []string {
	names := []string{"mix", "copy", "mix-hour", "mix-only", "rate-multiple", "session-multiple", "mix-change", "phase-copies", mixBrokerKeyFlag, mixDaemonTokensFlag}
	for _, c := range mixCredentialFiles {
		names = append(names, c.flag)
	}
	return names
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
	// perHour is the entry's requests of each UTC hour of the named day, its route's or its form's
	// before any change, which R2's rate multiple sums (tenfoldRateMultipleOf).
	perHour mixHours
	// source is the mix's route whose spreads, answer bytes and search shapes the entry draws by.
	source *mixRoute
	// poll is the answers poll, offered over the registered sessions in turn and with no
	// validator.
	poll bool
	// kinds are the caller kinds in order with their cumulative rates cum, built by finish.
	kinds []string
	cum   []float64
	total float64
	// credentials are the credentials the route's session requests named their session under, in
	// order, with their cumulative requests credentialCum, built by finish.
	credentials   []string
	credentialCum []float64
	// Cached per entry so draws do not parse route patterns.
	routeHoles  []string
	segments    []string
	searchKeys  []string
	correlation mixCorrelation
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
	e.credentials, e.credentialCum = nil, nil
	shares := e.sessionCredentials()
	acc := 0.0
	for _, credential := range sortedKeys(shares) {
		acc += shares[credential]
		e.credentials = append(e.credentials, credential)
		e.credentialCum = append(e.credentialCum, acc)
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
		return accesslog.KindSession
	}
	return e.kinds[len(e.kinds)-1]
}

// sessionCredential draws the credential a session's request presents, in proportion to those
// the named day's session requests of the entry's route named their session under;
// mixUnnamedCredential where the mix names none, which a run refuses (credentialGaps).
func (e *mixEntry) sessionCredential(u float64) string {
	for i, c := range e.credentialCum {
		if u < c {
			return e.credentials[i]
		}
	}
	if len(e.credentials) == 0 {
		return mixUnnamedCredential
	}
	return e.credentials[len(e.credentials)-1]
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

// mixSetup is a replay's plan: what it reads and what it sends.
type mixSetup struct {
	opt     mixReplayOptions
	doc     mixDocument
	copy    copyRecord
	mixSHA  string
	copySHA string
	// hour is the chosen UTC hour, -1 for day; -mix-hour as given is opt.hour. tenfold is R2's
	// rate multiple of the mix (tenfoldRateMultipleOf), whose hour -mix-hour peak replays.
	hour    int
	tenfold mixTenfold
	entries []*mixEntry
	// liveOpens is the live socket's entry: the GET /ws/live the dashboard opens at its rate, each
	// open replacing one of its liveSockets (startLiveOpens). It is apart from entries, which the
	// request stream draws, and nil where the replay holds no live socket.
	liveOpens *mixEntry
	changes   []mixChange
	leftOut   []mixLeftOut
	// sessions are the live sessions registered on the listener, pollsPerSecond the answers
	// polls a second over them, liveSockets and docSockets the browser sockets standing on
	// /ws/live and /ws/doc/{room}, and sockets the socket routes of the mix the replay holds
	// sockets of whose opens are no entry.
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
	// pin, above 0, sends every draw to replica pin-1 of its item: the pre-window phase's copy
	// pin-1 of a write (drawReplica). The phase's draws are made one at a time, on the arrival
	// loop alone, which sets it around each copy's draw.
	pin int
	// credentials are the run's credentials of each agent caller kind; a dry plan holds none.
	credentials mixCredentials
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

// newMixSetup reads the mix and the copy record and plans the replay over pools: dryMixPools for
// a plan that sends nothing, and none for a run's first plan, whose step plans again over the
// pools loadMixPools reads (prepareMix). A run's plan also reads the credentials it presents, and
// is refused where its mix holds a caller kind it holds no credential of (credentialGaps).
func newMixSetup(o mixReplayOptions, pools mixPools) (*mixSetup, error) {
	doc, mixSHA, err := readMixFile(o.mixPath)
	if err != nil {
		return nil, err
	}
	rec, copySHA, err := readCopyRecordPath(o.copyPath)
	if err != nil {
		return nil, err
	}
	s, err := planMixSetup(o, doc, mixSHA, rec, copySHA, pools)
	if err != nil || pools.dry {
		return s, err
	}
	if s.credentials, err = readMixCredentials(o); err != nil {
		return nil, err
	}
	if err := s.credentialGaps(s.credentials); err != nil {
		return nil, err
	}
	return s, nil
}

// planMixSetup plans the replay of doc on the copy rec.
func planMixSetup(o mixReplayOptions, doc mixDocument, mixSHA string, rec copyRecord, copySHA string, pools mixPools) (*mixSetup, error) {
	hour, err := parseMixHour(o.hour)
	if err != nil {
		return nil, err
	}
	if o.phaseCopies > rec.Multiple {
		return nil, fmt.Errorf("-phase-copies %d is above the copy's multiple %d: copy k of a write goes to replica k of its item", o.phaseCopies, rec.Multiple)
	}
	// The peak is the busiest hour of the lines the replay offers, R2's hour: the plan's entries
	// say which those are, so the plan is made once to read them and again at that hour.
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
	s.tenfold = tenfoldRateMultipleOf(s.offeredEntries())
	if hour == -2 {
		s.hour = s.tenfold.Hour
		s.entries, s.liveOpens, s.leftOut, s.sockets = nil, nil, nil, nil
		s.planPopulations()
		s.planEntries()
	}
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
	if s.liveOpens != nil {
		s.liveOpens.finish()
	}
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
		// only is an entry of the request stream, never a socket route, so the run opens no
		// socket under -mix-only.
		s.liveSockets, s.docSockets, s.liveOpens, s.sockets = 0, 0, nil, nil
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

// mixTenfold is R2's rate multiple of a saved mix: the one at which the busiest hour of the lines
// the replay offers reaches tenfoldPeakOfferedRPS, rounded up to one decimal; Hour is that UTC hour
// and PerSecond its requests a second at multiple 1.
type mixTenfold struct {
	RateMultiple float64 `json:"rate_multiple"`
	Hour         int     `json:"hour"`
	PerSecond    float64 `json:"per_second"`
}

// tenfoldRateMultipleOf is R2's rate multiple over offered, the entries the replay sends before
// any change: each one's requests of each UTC hour of the named day, summed by the hour. The lines
// of a route of no workload, of a socket route the replay holds sockets of whose opens are no
// entry (mixSetup.sockets) and of a route the replay leaves out are no entry, so they count in no
// hour.
func tenfoldRateMultipleOf(offered []*mixEntry) mixTenfold {
	var hours mixHours
	for _, e := range offered {
		for h, n := range e.perHour {
			hours[h] += n
		}
	}
	busiest := busiestHour(hours)
	out := mixTenfold{Hour: busiest, PerSecond: hours[busiest] / time.Hour.Seconds()}
	if out.PerSecond > 0 {
		// The epsilon keeps a quotient that is a whole tenth in exact arithmetic at that tenth.
		out.RateMultiple = math.Ceil(tenfoldPeakOfferedRPS/out.PerSecond*10-1e-9) / 10
	}
	return out
}

// offeredEntries are the setup's entries the replay sends, those gap leaves in, and the live
// socket's opens.
func (s *mixSetup) offeredEntries() []*mixEntry {
	var out []*mixEntry
	for _, e := range s.entries {
		if s.gap(e) == "" {
			out = append(out, e)
		}
	}
	if s.liveOpens != nil {
		out = append(out, s.liveOpens)
	}
	return out
}

// recorded are the entries a run records: the request stream's and the live socket's opens.
func (s *mixSetup) recorded() []*mixEntry {
	if s.liveOpens == nil {
		return s.entries
	}
	return append(slices.Clip(s.entries), s.liveOpens)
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

// mixDocSocketRoute is the document socket's route. The replay holds sockets of it, a population
// of the plan and no entry, and of the live socket (accesslog.LiveSocketRoute), whose opens are an
// entry beside its sockets (mixSetup.liveOpens).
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
// shared by the poll routes by their requests, and no entry for a route of no workload. A socket
// route the replay holds sockets of has a socket plan rather than an entry, but for the live
// socket, whose opens are an entry at their rate times r (liveOpens), each replacing one of its
// sockets, so the window holds opens of it as the named day did. Where a held route's sockets
// times s round to none, it is left out by name: s is the run's to choose, so it refuses no plan.
// Any other socket route becomes an entry, which gap leaves out by name.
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
				switch {
				case n > 0 && r.Route == accesslog.LiveSocketRoute:
					// Every open is a viewer's, a person's (liveSockets.replace).
					s.liveOpens = &mixEntry{Name: name, Method: r.Method, Route: r.Route, Family: r.Family, Kind: r.Kind,
						rates:  map[string]float64{mixPersonKind: s.perSecond(r.RequestsPerDay, r.RequestsPerHour) * s.opt.rate},
						perDay: r.RequestsPerDay, perHour: r.RequestsPerHour, source: r}
				case n > 0:
					s.sockets = append(s.sockets, mixSocketPlan{Method: r.Method, Route: r.Route, Family: r.Family, Kind: r.Kind,
						Sockets: n, RequestsPerDay: r.RequestsPerDay})
				default:
					s.leftOut = append(s.leftOut, mixLeftOut{Name: name, RequestsPerDay: r.RequestsPerDay,
						Why: "the replay holds none of its sockets: the mix's mean concurrent sockets times -session-multiple round to none"})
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
						s.addEntry(r, form.Query, s.perSecond(counted.PerDay, counted.PerHour)*s.opt.rate, counted.PerDay, counted.PerHour)
					}
				}
			}
			continue
		}
		s.addEntry(r, "", s.perSecond(r.RequestsPerDay, r.RequestsPerHour)*s.opt.rate, r.RequestsPerDay, r.RequestsPerHour)
	}
	for _, r := range pollRoutes {
		share := 1 / float64(len(pollRoutes))
		if pollRequests > 0 {
			share = s.perSecond(r.RequestsPerDay, r.RequestsPerHour) / pollRequests
		}
		e := s.addEntry(r, "", s.pollsPerSecond*share, r.RequestsPerDay, r.RequestsPerHour)
		e.poll = true
	}
}

// addEntry adds the entry of route r with query at rate, split by the route's caller kinds, which
// stands for perDay requests of the named day, perHour of each of its UTC hours.
func (s *mixSetup) addEntry(r *mixRoute, query string, rate, perDay float64, perHour mixHours) *mixEntry {
	e := &mixEntry{Name: mixEntryName(r.Method, r.Route, query), Method: r.Method, Route: r.Route, Query: query,
		Family: r.Family, Kind: r.Kind, rates: map[string]float64{}, perDay: perDay, perHour: perHour, source: r}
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
		return map[string]float64{accesslog.KindSession: 1}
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

// gap is why the replay cannot send e, "" when it can. A route whose items the copy's pools hold
// or lack is left out for them only once the step has read the pools (mixPools.read).
func (s *mixSetup) gap(e *mixEntry) string {
	var why []string
	if e.Family == familyWebsockets {
		why = append(why, "the replay opens no socket of this route")
	}
	mount := e.Method + " " + e.Route
	q := mixReadQueries[mount]
	correlation := mixCorrelationOf(e.Route, q)
	for _, hole := range routeHoles(e.Route) {
		if e.poll && hole == "session_id" {
			continue
		}
		res, table := holeResolver(e.Route, hole)
		switch res {
		case "":
			why = append(why, fmt.Sprintf("its placeholder {%s} has no resolver", hole))
		case resolveUUID:
			if how, none := table.held(); how == "" {
				why = append(why, fmt.Sprintf("its {%s} names %s", hole, none))
			} else if !correlation.fills(hole) && redactedHole(e.source, hole) {
				why = append(why, fmt.Sprintf("its {%s} values are placeholders the mix redacted, which name no row of %s", hole, table.Table))
			}
		}
	}
	if e.Kind == kindRead && len(q.Subject) > 0 && q.Query == "" {
		why = append(why, fmt.Sprintf("its query names what it reads (%s), and the replay builds no such query", strings.Join(q.Subject, ", ")))
	}
	if s.pools.read {
		switch _, table := holeResolver(e.Route, "id"); {
		case correlation == correlateHandoffs && len(s.pools.handoffIssues) == 0:
			whose := "an issue the mix names"
			if s.seeded() {
				whose = "the seed's issues"
			}
			why = append(why, "its query names handoffs of its issue, and the copy holds none of "+whose)
		case correlation == correlateChange && len(s.pools.changePairs) == 0:
			why = append(why, "its query names two versions of its document, and the copy holds no document of two versions")
		case correlation == correlateOwned && len(s.pools.owned[table.pool()]) == 0:
			why = append(why, fmt.Sprintf("its {id} names a row of %s, each part of one issue, and the copy holds none", table.pool()))
		case mixUploads[mount] && len(s.pools.uploadSizes) == 0:
			of, from, to := s.uploadWindow()
			why = append(why, fmt.Sprintf("its file takes the size of an upload of %s, and the copy holds no file version made from %s to %s",
				mixUploadsWords[of], from.Format(time.RFC3339), to.Format(time.RFC3339)))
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

// seeded is whether the copy is of the seed, which holds nothing of the mix's day and none of its
// issues, production's.
func (s *mixSetup) seeded() bool { return s.copy.Source.Kind == copySourceSeed }

// uploadWindow is whose uploads the copy holds that an upload of the replay takes its file's size
// from (mixUploadCounts.Of), and from when to when they were made: the mix's day's; or on a copy of
// the seed, the seed's own, those of copy.json's write-target window, which a seeded run sets to
// the seed's writes, moved forward by the copy's time shift as the copy moved every time.
func (s *mixSetup) uploadWindow() (of string, from, to time.Time) {
	if !s.seeded() {
		return mixUploadsOfDay, s.doc.Source.From, s.doc.Source.To
	}
	shift := time.Duration(s.copy.TimeShiftSeconds * float64(time.Second))
	return mixUploadsOfSeed, s.copy.WriteTargets.From.Add(shift), s.copy.WriteTargets.To.Add(shift)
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
