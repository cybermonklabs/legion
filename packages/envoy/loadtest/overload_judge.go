package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	overloadFewRequests    = 10000
	overloadKeepsShare     = 0.90
	overloadRefusalWithin  = 2 * time.Second
	overloadLateShare      = 1.0 / 1000
	overloadRecoversAfter  = time.Minute
	overloadLeftOutShare   = 1.0 / 1000
	overloadPartBusy       = 0.80
	overloadWorkerCPUs     = 9
	overloadOutsideCPU     = 0.02
	overloadOutsideWrites  = 60e6
	overloadListedAnswers  = 10
	overloadAnswerFilePart = "overload-judge"
)

// overloadTry is one try of a request: what its client saw, and its own request line at the server.
type overloadTry struct {
	entry       int
	sent        int64
	ms          float32
	serverMs    float32
	waitMs      int32
	firstWaitMs int32
	laterWaitMs int32
	afterCommit int32
	dbMs        int32
	status      int16
	line        int16
	server      int8
	code        string
	lineCode    string
	failure     string
	aborted     bool
	first       bool
	again       bool
}

func (t overloadTry) refusedAtStart() bool { return t.code == codeOverloaded }

func (t overloadTry) refusedAfterStart() bool { return t.code == codeDatabaseBusy }

// refusedInLine reports whether a refusal that says DATABASE_BUSY came to a request that had no
// connection of its own yet: its line has the wait for a first connection and no later one, before
// or after a commit.
func (t overloadTry) refusedInLine() bool {
	return t.refusedAfterStart() && t.serverMs >= 0 && t.firstWaitMs > 0 && t.laterWaitMs == 0 && t.afterCommit == 0
}

// startRefusalMs is the time to the refusal of a request that had not started, also where its client
// had left before the refusal went out: such a try has the server's own time.
func (t overloadTry) startRefusalMs() (float64, bool) {
	switch {
	case t.refusedAtStart():
		return float64(t.ms), true
	case t.lineCode == codeOverloaded:
		return float64(max(t.ms, t.serverMs)), true
	}
	return 0, false
}

func (t overloadTry) refused() bool {
	return t.refusedAtStart() || t.refusedAfterStart() || t.code == codeEditQueueFull
}

func (t overloadTry) superseded() bool { return t.failure == superseded }

func (t overloadTry) failed() bool {
	return !t.superseded() && (t.failure != "" || t.aborted || t.status == 0 || t.status >= 500 || t.refused())
}

func (t overloadTry) answeredAt() int64 { return t.sent + int64(float64(t.ms)*1e6) }

type overloadEntry struct {
	method, route string
	class         routeClass
	perDay        float64
	leftOut       bool
}

func (e overloadEntry) name() string { return e.method + " " + e.route }

type overloadData struct {
	dir      string
	entries  []overloadEntry
	byName   map[string]int
	tries    []overloadTry
	steps    []overloadStep
	stalls   []overloadStall
	closed   *overloadReconnect
	live     *liveCloses
	stored   *effectsInput
	events   []podEvent
	samples  []overloadSample
	pools    []poolReading
	servers  []string
	dropped  int64
	unsent   map[string]int64
	unnamed  []mixLeftOut
	perDay   float64
	failOnly map[string]bool
	shared   bool
	// waited holds the fields of waits that a line of this run has. A build leaves one out where the
	// wait is 0, so a line without it counts as 0 once another line has it.
	waited map[string]bool
}

type tryKey struct {
	id  int64
	try int
}

func (d *overloadData) entry(method, route string) int {
	name := method + " " + route
	if i, ok := d.byName[name]; ok {
		return i
	}
	d.byName[name] = len(d.entries)
	d.entries = append(d.entries, overloadEntry{method: method, route: route, class: classifyRoute(method, route)})
	return len(d.entries) - 1
}

func readJSONLines[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<22)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var row T
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, row)
	}
	return out, sc.Err()
}

func (d *overloadData) readTries(path string) (agent string, index map[tryKey]int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	if !sc.Scan() || sc.Text() != strings.Join(attemptColumns, "\t") {
		return "", nil, fmt.Errorf("%s does not begin with the columns this command writes", path)
	}
	index = map[tryKey]int{}
	for n := 2; sc.Scan(); n++ {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != len(attemptColumns) {
			return "", nil, fmt.Errorf("%s line %d holds %d columns", path, n, len(f))
		}
		id, err1 := strconv.ParseInt(f[0], 10, 64)
		try, err2 := strconv.Atoi(f[1])
		sent, err3 := strconv.ParseInt(f[6], 10, 64)
		ms, err4 := strconv.ParseFloat(f[7], 32)
		status, err5 := strconv.ParseInt(f[8], 10, 16)
		if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
			return "", nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		if agent == "" {
			agent = strings.TrimSuffix(f[12], "/"+f[0]+"."+f[1])
		}
		index[tryKey{id, try}] = len(d.tries)
		d.tries = append(d.tries, overloadTry{entry: d.entry(f[4], f[5]), sent: sent, ms: float32(ms), status: int16(status),
			code: strings.Clone(f[9]), failure: strings.Clone(f[10]), first: try == 1, again: f[11] == "true", serverMs: -1, server: -1})
	}
	return agent, index, sc.Err()
}

func (d *overloadData) readServerLog(path string, server int, agent string, index map[tryKey]int) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<22)
	for sc.Scan() {
		text := sc.Text()
		if !strings.Contains(text, agent+"/") {
			continue
		}
		fields, err := parseLineFields(strings.TrimSpace(text))
		if err != nil {
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			continue
		}
		rest, ours := strings.CutPrefix(line.UserAgent, agent+"/")
		idText, tryText, dotted := strings.Cut(rest, ".")
		id, idErr := strconv.ParseInt(idText, 10, 64)
		try, tryErr := strconv.Atoi(tryText)
		if !ours || !dotted || idErr != nil || tryErr != nil {
			continue
		}
		i, ok := index[tryKey{id, try}]
		if !ok {
			continue
		}
		t := &d.tries[i]
		t.server, t.serverMs, t.line, t.dbMs = int8(server), float32(line.ElapsedMS), int16(line.Status), int32(min(line.DBMs, math.MaxInt32))
		for _, field := range fields {
			switch field.Key {
			case fieldWaits, fieldFirstWait, fieldLaterWait, fieldWaitAfterCommit:
				n, _ := strconv.ParseInt(field.Value, 10, 32)
				*t.wait(field.Key) = int32(n)
				d.waited[field.Key] = true
			case "code":
				t.lineCode = strings.Clone(field.Value)
			case "aborted":
				t.aborted = field.Value == "true"
			}
		}
	}
	return sc.Err()
}

type overloadPaths struct {
	run, events, samples, pools string
	logs                        []string
	leftOut, failOnly           []string
}

func readOverloadData(p overloadPaths) (*overloadData, error) {
	d := &overloadData{dir: p.run, byName: map[string]int{}, servers: p.logs, failOnly: map[string]bool{}, unsent: map[string]int64{}, waited: map[string]bool{}}
	for _, family := range p.failOnly {
		d.failOnly[family] = true
	}
	var sum struct {
		Requests struct {
			Dropped int64 `json:"dropped_inflight_cap"`
		} `json:"requests"`
		Mix *mixRecord `json:"mix"`
	}
	if err := readJSONFile(filepath.Join(p.run, "summary.json"), &sum); err != nil {
		return nil, err
	}
	if err := readJSONFile(filepath.Join(p.run, overloadStepsFile), &d.steps); err != nil {
		return nil, err
	}
	if err := readJSONFile(filepath.Join(p.run, overloadStallsFile), &d.stalls); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := readJSONFile(filepath.Join(p.run, overloadReconnectFile), &d.closed); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := readJSONFile(filepath.Join(p.run, overloadLiveClosesFile), &d.live); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := readJSONFile(filepath.Join(p.run, effectsInputFile), &d.stored); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	agent, index, err := d.readTries(filepath.Join(p.run, attemptsFile))
	if err != nil {
		return nil, err
	}
	d.dropped = sum.Requests.Dropped
	if sum.Mix != nil {
		for _, e := range sum.Mix.Entries {
			i := d.entry(e.Method, e.Route)
			d.entries[i].perDay += e.RequestsPerDay
			d.entries[i].class = routeClass{Family: e.Family, Kind: e.Kind}
			d.perDay += e.RequestsPerDay
			if !slices.Contains(p.leftOut, e.Method+" "+e.Route) && !slices.Contains(p.leftOut, e.Name) && e.Family != familyWebsockets && e.Unsent > 0 {
				d.unsent[e.Name] += e.Unsent
			}
		}
		for _, l := range sum.Mix.LeftOut {
			d.perDay += l.RequestsPerDay
			if !slices.Contains(p.leftOut, l.Name) {
				d.unnamed = append(d.unnamed, l)
			}
		}
	}
	for i := range d.entries {
		d.entries[i].leftOut = slices.Contains(p.leftOut, d.entries[i].name())
	}
	for i, path := range p.logs {
		if err := d.readServerLog(path, i, agent, index); err != nil {
			return nil, err
		}
	}
	if d.events, err = readJSONLines[podEvent](p.events); err != nil {
		return nil, err
	}
	if d.samples, err = readJSONLines[overloadSample](p.samples); err != nil {
		return nil, err
	}
	if p.pools != "" {
		if d.pools, err = readJSONLines[poolReading](p.pools); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// overloadLimit is one limit of the response times over one window.
type overloadLimit struct {
	Of       string  `json:"of"`
	Requests int     `json:"requests"`
	Failed   int     `json:"failed"`
	P95      float64 `json:"p95_ms"`
	P99      float64 `json:"p99_ms"`
	Lost     int     `json:"without_a_line"`
	Holds    bool    `json:"holds"`
	Why      string  `json:"why,omitempty"`
}

type limitGroup struct {
	name     string
	family   string
	p95, p99 float64
	times    []float64
	failed   int
	requests int
	lost     int
	// overtaken counts the first asks that a second one overtook. Their time counts where the family's
	// times are judged; where its failures alone are judged, each is a failure.
	overtaken int
}

func (g *limitGroup) add(t overloadTry) {
	g.requests++
	if t.superseded() {
		g.overtaken++
	}
	if t.failed() {
		g.failed++
	}
	if t.serverMs < 0 {
		if !t.superseded() {
			g.lost++
		}
		g.times = append(g.times, math.Inf(1))
		return
	}
	g.times = append(g.times, float64(t.serverMs))
}

func (g *limitGroup) judge(timed bool, share float64) overloadLimit {
	if !timed {
		g.failed += g.overtaken
	}
	slices.Sort(g.times)
	out := overloadLimit{Of: g.name, Requests: g.requests, Failed: g.failed, Lost: g.lost, Holds: true}
	if len(g.times) > 0 {
		out.P95, out.P99 = finiteOr(nearestRankOf(g.times, 0.95)), finiteOr(nearestRankOf(g.times, 0.99))
	}
	var why []string
	if timed && g.p95 > 0 {
		if v := nearestRankOf(g.times, 0.95); v > g.p95*1000 {
			why = append(why, fmt.Sprintf("p95 %s over %g ms", millis(v), g.p95*1000))
		}
		if v := nearestRankOf(g.times, 0.99); v > g.p99*1000 {
			why = append(why, fmt.Sprintf("p99 %s over %g ms", millis(v), g.p99*1000))
		}
	}
	if float64(g.failed) > share*float64(g.requests) {
		why = append(why, fmt.Sprintf("%d of %d failed, over 1 in %.0f", g.failed, g.requests, 1/share))
	}
	out.Holds, out.Why = len(why) == 0, strings.Join(why, "; ")
	return out
}

func nearestRankOf(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(0, int(math.Ceil(q*float64(len(sorted))))-1)]
}

func finiteOr(v float64) float64 {
	if math.IsInf(v, 1) {
		return -1
	}
	return v
}

func millis(v float64) string {
	if math.IsInf(v, 1) {
		return "of requests without a line"
	}
	return fmt.Sprintf("%.0f ms", v)
}

const legacyDocumentList = "GET /api/v1/projects/{key}/artifacts"

// limits judges the tries that were sent from from to to: each family, each route with enough
// requests in the whole step around them, the small ones by their failures together, and all of them.
// The first ask of a read that a second one overtook counts with its time, and where no time is judged
// as a failure.
func (d *overloadData) limits(from, to time.Time, step overloadStep) []overloadLimit {
	inStep := map[string]int{}
	families, routes, small := map[string]*limitGroup{}, map[string]*limitGroup{}, map[string]*limitGroup{}
	all := &limitGroup{name: "all families"}
	group := func(m map[string]*limitGroup, name, family string, class routeClass) *limitGroup {
		g := m[name]
		if g == nil {
			g = &limitGroup{name: name, family: family}
			g.p95, g.p99 = percentileLimitsFor(class.Family, class.Kind)
			m[name] = g
		}
		return g
	}
	for _, t := range d.tries {
		e := d.entries[t.entry]
		if e.leftOut || e.class.Family == familyNone || e.class.Family == familyWebsockets {
			continue
		}
		family := familyName(e.class)
		if t.sent >= step.From.UnixNano() && t.sent < step.To.UnixNano() {
			inStep[family]++
			inStep[e.name()]++
		}
		if t.sent < from.UnixNano() || t.sent >= to.UnixNano() {
			continue
		}
		all.add(t)
		group(families, family, family, e.class).add(t)
		if e.perDay > routeDailyJudged && e.name() != legacyDocumentList {
			group(routes, e.name(), family, e.class).add(t)
		}
	}
	var out []overloadLimit
	for _, m := range []map[string]*limitGroup{families, routes} {
		for _, name := range sortedKeys(m) {
			g := m[name]
			if inStep[name] >= overloadFewRequests {
				out = append(out, g.judge(!d.failOnly[g.family], errorShareLimitFamily))
				continue
			}
			kind := "read"
			if !strings.HasPrefix(g.family, string(familySearch)) && strings.HasSuffix(g.family, string(kindWrite)) {
				kind = "write"
			}
			level := "families"
			if name != g.family {
				level = "routes"
			}
			key := fmt.Sprintf("%s of kind %s with under %d requests in the step", level, kind, overloadFewRequests)
			s := small[key]
			if s == nil {
				s = &limitGroup{name: key}
				small[key] = s
			}
			s.requests, s.failed, s.lost, s.overtaken = s.requests+g.requests, s.failed+g.failed, s.lost+g.lost, s.overtaken+g.overtaken
		}
	}
	for _, key := range sortedKeys(small) {
		out = append(out, small[key].judge(false, errorShareLimitFamily))
	}
	for name, g := range families {
		if inStep[name] >= overloadFewRequests && !d.failOnly[name] {
			all.overtaken -= g.overtaken
		}
	}
	total := all.judge(false, errorShareLimitGlobal)
	if all.requests == 0 {
		total.Holds, total.Why = false, "no request was sent"
	}
	return append(out, total)
}

func familyName(c routeClass) string {
	if c.Family == familySearch {
		return string(familySearch)
	}
	return string(c.Family) + " " + string(c.Kind)
}

func limitsHold(limits []overloadLimit) (bool, string) {
	var missed []string
	for _, l := range limits {
		if !l.Holds {
			missed = append(missed, l.Of+": "+l.Why)
		}
	}
	return len(missed) == 0, strings.Join(missed, " | ")
}

// overloadLine is one line of the verdict, by the letter that the check gives it.
type overloadLine struct {
	Line   string          `json:"line"`
	Step   string          `json:"step"`
	Pass   bool            `json:"pass"`
	Says   string          `json:"says"`
	Limits []overloadLimit `json:"limits,omitempty"`
	Named  []string        `json:"named,omitempty"`
}

type overloadMinute struct {
	At         time.Time          `json:"at"`
	Step       string             `json:"step"`
	OK         int                `json:"ok"`
	Sent       int                `json:"sent"`
	Refused    int                `json:"refused_at_start"`
	Late       int                `json:"refused_after_start"`
	Failed     int                `json:"failed"`
	ByServer   []int              `json:"by_server"`
	CPUs       map[string]float64 `json:"cpus"`
	InUse      map[string]int     `json:"sessions_in_use_most"`
	OutsideCPU float64            `json:"outside_cpus"`
	OutsideMBs float64            `json:"outside_mb_s"`
	Unread     string             `json:"unread,omitempty"`
}

func (d *overloadData) minutes() []overloadMinute {
	if len(d.steps) == 0 {
		return nil
	}
	start, end := d.steps[0].From, d.steps[len(d.steps)-1].To
	out := make([]overloadMinute, int(end.Sub(start)/time.Minute))
	for i := range out {
		at := start.Add(time.Duration(i) * time.Minute)
		out[i] = overloadMinute{At: at, Step: d.stepAt(at), ByServer: make([]int, len(d.servers)), CPUs: map[string]float64{}, InUse: map[string]int{}}
	}
	minute := func(ns int64) *overloadMinute {
		i := (ns - start.UnixNano()) / int64(time.Minute)
		if ns < start.UnixNano() || i >= int64(len(out)) {
			return nil
		}
		return &out[i]
	}
	for _, t := range d.tries {
		if t.superseded() || d.entries[t.entry].leftOut {
			continue
		}
		if m := minute(t.sent); m != nil {
			m.Sent++
			if t.server >= 0 {
				m.ByServer[t.server]++
			}
		}
		m := minute(t.answeredAt())
		if m == nil {
			continue
		}
		switch {
		case t.refusedAtStart():
			m.Refused++
		case t.refusedAfterStart():
			m.Late++
		}
		if t.failed() {
			m.Failed++
		} else if mixSuccess(int(t.status)) {
			m.OK++
		}
	}
	for i := range out {
		d.readMinute(&out[i])
	}
	return out
}

func (d *overloadData) readMinute(m *overloadMinute) {
	var first, last *overloadSample
	for i := range d.samples {
		s := &d.samples[i]
		if s.At.Before(m.At) || s.At.After(m.At.Add(time.Minute)) {
			continue
		}
		if first == nil {
			first = s
		}
		last = s
		m.Unread = cmp.Or(m.Unread, s.Error)
		for name, n := range s.InUse {
			m.InUse[name] = max(m.InUse[name], n)
		}
	}
	if first == nil || first == last {
		return
	}
	span := last.At.Sub(first.At).Seconds()
	for part, seconds := range last.CPUSeconds {
		m.CPUs[part] = max(0, seconds-first.CPUSeconds[part]) / span
	}
	m.OutsideCPU = max(0, (last.MachineCPU-first.MachineCPU)-(last.OwnCPU-first.OwnCPU)) / span
	m.OutsideMBs = max(0, float64((last.MachineWrite-first.MachineWrite)-(last.OwnWrites-first.OwnWrites))) / span / 1e6
}

func (d *overloadData) stepAt(at time.Time) string {
	for _, s := range d.steps {
		if !at.Before(s.From) && at.Before(s.To) {
			return s.Name
		}
	}
	return ""
}

func (d *overloadData) step(name string) (overloadStep, bool) {
	i := slices.IndexFunc(d.steps, func(s overloadStep) bool { return s.Name == name })
	if i < 0 {
		return overloadStep{}, false
	}
	return d.steps[i], true
}

const (
	stepReference = "reference"
	stepBurst     = "burst"
	stepOverload  = "overload"
	stepSearch    = "search"
)

// changesBack are the moments from which the limits have to hold again a minute later: the end of a
// step whose rate falls, and the end of each stall.
func (d *overloadData) changesBack() []overloadStep {
	var out []overloadStep
	for i, s := range d.steps[1:] {
		if s.Factor < d.steps[i].Factor {
			end := s.To
			for _, stall := range d.stalls {
				if stall.From.After(s.From) && stall.From.Before(end) {
					end = stall.From
				}
			}
			out = append(out, overloadStep{Name: "after " + d.steps[i].Name, From: s.From, To: end})
		}
	}
	for _, stall := range d.stalls {
		end := d.steps[len(d.steps)-1].To
		for _, other := range d.stalls {
			if other.From.After(stall.To) && other.From.Before(end) {
				end = other.From
			}
		}
		out = append(out, overloadStep{Name: "after the stall of " + stall.Kind, From: stall.To, To: end})
	}
	return out
}

// around is the step in which at stands.
func (d *overloadData) around(at time.Time) overloadStep {
	for _, s := range d.steps {
		if !at.Before(s.From) && at.Before(s.To) {
			return s
		}
	}
	return overloadStep{}
}

const (
	lineRefusals = "refusals"
	lineKeeps    = "90 % of the answers"
)

func (d *overloadData) judge(minutes []overloadMinute) []overloadLine {
	var out []overloadLine
	judgeLimits := func(line, name string, from, to time.Time) {
		if !to.After(from) {
			out = append(out, overloadLine{Line: line, Step: name, Says: "the step is too short to judge"})
			return
		}
		limits := d.limits(from, to, d.around(from))
		holds, missed := limitsHold(limits)
		says := fmt.Sprintf("the limits hold from %s to %s", from.Format(time.TimeOnly), to.Format(time.TimeOnly))
		if !holds {
			says = "missed: " + missed
		}
		out = append(out, overloadLine{Line: line, Step: name, Pass: holds, Says: says, Limits: limits})
	}
	for _, s := range d.steps {
		switch {
		case s.Name == stepReference || strings.HasPrefix(s.Name, stepSearch):
			judgeLimits("a", s.Name, s.From, s.To)
		case s.Name == stepBurst:
			judgeLimits("b", s.Name, s.From, s.To)
			out = append(out, d.lateRefusals(s))
		case s.Name == stepOverload:
			out = append(out, d.keepsAnswering(s, minutes)...)
			out = append(out, d.lateRefusals(s))
		}
		if quick, refused := d.refusesQuickly(s); refused || s.Name == stepOverload {
			out = append(out, quick)
		}
	}
	for _, back := range d.changesBack() {
		judgeLimits("e", back.Name, back.From.Add(overloadRecoversAfter), back.To)
	}
	if d.closed != nil {
		end := d.around(d.closed.At).To
		for _, stall := range d.stalls {
			if stall.From.After(d.closed.At) && stall.From.Before(end) {
				end = stall.From
			}
		}
		out = append(out, overloadLine{Line: "live", Step: "the pages that reconnect", Pass: d.closed.Sockets > 0 && d.closed.Sockets >= d.closed.Wanted,
			Says: fmt.Sprintf("%d live pages lost their socket at once, of %d asked for", d.closed.Sockets, d.closed.Wanted)})
		first := d.closed.At.Add(time.Minute)
		judgeLimits("live", "the minute after the pages lost their socket", d.closed.At, first)
		judgeLimits("live", "from there to the stall", first, end)
	}
	out = append(out, d.judgeLivePages()...)
	if d.stored != nil {
		out = append(out, d.storesOnce())
	}
	return append(out, d.servesOn())
}

// storesOnce reads how often each answered write stands in the database, the tries of one write together.
func (d *overloadData) storesOnce() overloadLine {
	out := overloadLine{Line: "h", Step: "the whole run"}
	lost := 0
	for _, w := range d.stored.Writes {
		switch {
		case w.DBCount > 1:
			out.Named = append(out.Named, fmt.Sprintf("%s at %s stands %d times", w.Kind, w.AckedAt.Format(time.TimeOnly), w.DBCount))
		case w.DBCount == 0:
			lost++
		}
	}
	out.Pass = len(d.stored.Writes) > 0 && len(out.Named) == 0
	out.Says = fmt.Sprintf("%d of %d answered writes are stored more than once, and %d are not found", len(out.Named), len(d.stored.Writes), lost)
	if len(out.Named) > 0 {
		out.Says += ": " + strings.Join(out.Named[:min(len(out.Named), overloadListedAnswers)], "; ")
	}
	return out
}

// unjudged names the steps that no line reads for their limits.
func (d *overloadData) unjudged() []string {
	var out []string
	for i, s := range d.steps {
		falls := i > 0 && s.Factor < d.steps[i-1].Factor
		if s.Name != stepReference && s.Name != stepBurst && s.Name != stepOverload && !strings.HasPrefix(s.Name, stepSearch) && !falls {
			out = append(out, s.Name)
		}
	}
	return out
}

func (d *overloadData) keepsAnswering(s overloadStep, minutes []overloadMinute) []overloadLine {
	most, least, refusals, answers := 0, math.MaxInt, 0, 0
	for _, m := range minutes {
		most = max(most, m.OK)
		if m.Step == s.Name {
			least = min(least, m.OK)
			refusals += m.Refused + m.Late
			answers += m.OK + m.Failed
		}
	}
	share := float64(least) / float64(max(1, most))
	return []overloadLine{
		{Line: "c", Step: s.Name + ": " + lineRefusals, Pass: refusals > 0, Says: fmt.Sprintf("%d refusals %s or %s, %.1f %% of the answers", refusals, codeOverloaded, codeDatabaseBusy, 100*float64(refusals)/float64(max(1, answers)))},
		{Line: "c", Step: s.Name + ": " + lineKeeps, Pass: most > 0 && share >= overloadKeepsShare,
			Says: fmt.Sprintf("the slowest minute answered %.1f/s, %.1f %% of the fastest minute's %.1f/s", float64(least)/60, 100*share, float64(most)/60)},
	}
}

func (d *overloadData) refusesQuickly(s overloadStep) (overloadLine, bool) {
	var times []float64
	unheard := 0
	for _, t := range d.tries {
		if t.sent < s.From.UnixNano() || t.sent >= s.To.UnixNano() {
			continue
		}
		if ms, refused := t.startRefusalMs(); refused {
			times = append(times, ms)
			if !t.refusedAtStart() {
				unheard++
			}
		}
	}
	slices.Sort(times)
	p99 := nearestRankOf(times, 0.99)
	return overloadLine{Line: "d", Step: s.Name, Pass: len(times) > 0 && p99 <= float64(overloadRefusalWithin.Milliseconds()),
		Says: fmt.Sprintf("%d refusals before a start, p99 %.0f ms, limit %d ms; the client of %d of them had left", len(times), p99, overloadRefusalWithin.Milliseconds(), unheard)}, len(times) > 0
}

func (d *overloadData) lateRefusals(s overloadStep) overloadLine {
	answers, late, inLine := 0, 0, 0
	out := overloadLine{Line: "g", Step: s.Name}
	for _, t := range d.tries {
		if t.sent < s.From.UnixNano() || t.sent >= s.To.UnixNano() || t.status == 0 {
			continue
		}
		answers++
		switch {
		case t.refusedInLine():
			inLine++
		case t.refusedAfterStart():
			late++
			out.Named = append(out.Named, fmt.Sprintf("%s at %s after %.0f ms, %d ms of them waiting for a connection, the longest later wait %d ms", d.entries[t.entry].name(), time.Unix(0, t.sent).UTC().Format(time.TimeOnly), t.ms, t.waitMs, t.laterWaitMs))
		}
	}
	out.Pass = answers > 0 && float64(late) <= overloadLateShare*float64(answers)
	out.Says = fmt.Sprintf("%d of %d answers refused a request that had started", late, answers)
	if inLine > 0 {
		out.Says += fmt.Sprintf(" (%d more say %s to one that had not)", inLine, codeDatabaseBusy)
	}
	if late > 0 {
		out.Says += ": " + strings.Join(out.Named[:min(late, overloadListedAnswers)], "; ")
	}
	return out
}

func (d *overloadData) servesOn() overloadLine {
	from, to := d.steps[0].From, d.steps[len(d.steps)-1].To
	var broke []string
	for _, e := range d.events {
		if e.At.Before(from) || e.At.After(to) || e.Event == podReady || e.Aside && e.Event == podNotReady {
			continue
		}
		if e.Event == podNotReady && !d.leavesUnderLoad(e) {
			continue
		}
		broke = append(broke, fmt.Sprintf("%s %s in %s at %s (%s)", e.Pod, e.Event, d.stepAt(e.At), e.At.Format(time.TimeOnly), e.Cause))
	}
	for _, s := range d.steps {
		if s.Name != stepBurst && s.Name != stepOverload {
			continue
		}
		in := map[string]bool{}
		for _, e := range d.events {
			if !e.At.After(s.From) && !e.Aside {
				in[e.Pod] = e.Event == podReady
			}
		}
		for _, pod := range sortedKeys(in) {
			if !in[pod] {
				broke = append(broke, pod+" was not behind the address when "+s.Name+" began")
			}
		}
	}
	out := overloadLine{Line: "f", Step: "the whole run", Pass: len(broke) == 0, Says: "no server and no worker ended or started again, and no server left the address where it may not"}
	if len(broke) > 0 {
		out.Says = strings.Join(broke, "; ")
	}
	return out
}

// leavesUnderLoad says whether a server that left the address stopped answering in the burst or the
// overload: Kubernetes takes it out some probes later, which can be in the next step.
func (d *overloadData) leavesUnderLoad(e podEvent) bool {
	since := e.Since
	if since.IsZero() {
		since = e.At
	}
	return slices.ContainsFunc(d.steps, func(s overloadStep) bool {
		return (s.Name == stepBurst || s.Name == stepOverload) && since.Before(s.To) && !e.At.Before(s.From)
	})
}

// leftOut names what the generator did not send. The record holds no time of a request that it could
// not make, so all of them may stand in the smallest step.
func (d *overloadData) leftOut() []string {
	var out []string
	smallest, name := math.MaxInt, ""
	for _, s := range d.steps {
		n := 0
		for _, t := range d.tries {
			if t.first && t.sent >= s.From.UnixNano() && t.sent < s.To.UnixNano() {
				n++
			}
		}
		if n < smallest {
			smallest, name = n, s.Name
		}
	}
	var unsent int64
	var named []string
	for _, entry := range sortedKeys(d.unsent) {
		unsent += d.unsent[entry]
		named = append(named, fmt.Sprintf("%s %d", entry, d.unsent[entry]))
	}
	if float64(unsent) > overloadLeftOutShare*float64(smallest) {
		out = append(out, fmt.Sprintf("the generator left out %d requests for another reason than its cap, more than 1 in 1,000 of the %d of step %s, in which all of them may stand: %s", unsent, smallest, name, strings.Join(named, ", ")))
	}
	var perDay float64
	named = nil
	for _, l := range d.unnamed {
		perDay += l.RequestsPerDay
		named = append(named, l.Name)
	}
	if perDay > overloadLeftOutShare*d.perDay {
		out = append(out, fmt.Sprintf("the mix holds entries that the rig cannot send and that nobody named before the first run, 1 in %.0f of its requests: %s", d.perDay/perDay, strings.Join(named, ", ")))
	}
	return out
}

// tooFewCPUs names each helper that used more than its share of its CPUs in a minute. Such a run sets
// the highest load by the helper, so every run is made again with more of them. A worker with
// production's CPUs is not among them.
func (d *overloadData) tooFewCPUs(minutes []overloadMinute, cpus map[string]float64) (short, told []string) {
	for _, part := range []string{partGenerator, partAddress, partProxy, partWorker} {
		name := part
		if part == partWorker {
			name = partServerPrefix + partWorker
		}
		given := cpus[part]
		var most float64
		var at time.Time
		for _, m := range minutes {
			if m.CPUs[name] > most {
				most, at = m.CPUs[name], m.At
			}
		}
		if given == 0 || most <= overloadPartBusy*given {
			continue
		}
		says := fmt.Sprintf("%s: the %s used %.1f of its %g CPUs", at.Format(time.TimeOnly), part, most, given)
		if part == partWorker && given >= overloadWorkerCPUs {
			told = append(told, says+", as many as production's has")
			continue
		}
		short = append(short, says)
	}
	return short, told
}

// void names what makes a run void. A run that dropped requests at the generator's cap and fails a
// line all the same is no void run: it failed on less than the full load.
func (d *overloadData) void(minutes []overloadMinute, cpus map[string]float64, failed bool) []string {
	var out []string
	if d.dropped > 0 && !failed {
		out = append(out, fmt.Sprintf("the generator dropped %d requests at its cap", d.dropped))
	}
	out = append(out, d.leftOut()...)
	var own float64
	for _, n := range cpus {
		own += n
	}
	for _, m := range minutes {
		at := m.At.Format(time.TimeOnly)
		if len(m.CPUs) == 0 {
			out = append(out, at+": no reading of the machine")
			continue
		}
		if m.Unread != "" {
			out = append(out, at+": a reading of the machine failed: "+m.Unread)
		}
		if d.shared {
			continue
		}
		if own > 0 && m.OutsideCPU > overloadOutsideCPU*own {
			out = append(out, fmt.Sprintf("%s: work outside the run used %.1f CPUs", at, m.OutsideCPU))
		}
		if m.OutsideMBs > overloadOutsideWrites/1e6 {
			out = append(out, fmt.Sprintf("%s: work outside the run wrote %.0f MB/s", at, m.OutsideMBs))
		}
	}
	return out
}

type overloadFacts struct {
	Slowest       []string `json:"slowest_answers"`
	AfterGivingUp []string `json:"answers_after_the_client_gave_up"`
	LongestWait   string   `json:"longest_wait_for_a_connection"`
	Codes         []string `json:"failures_by_code"`
	InUse         []string `json:"connection_time_by_application"`
	WithoutALine  int      `json:"answers_without_a_line"`
}

func (d *overloadData) facts() overloadFacts {
	var out overloadFacts
	order := make([]int, 0, len(d.tries))
	late, codes := map[string]int{}, map[string]int{}
	waited := -1
	from, to := d.steps[0].From, d.steps[len(d.steps)-1].To
	for i, t := range d.tries {
		if t.sent < from.UnixNano() || t.sent >= to.UnixNano() {
			continue
		}
		name := d.entries[t.entry].name()
		if t.serverMs >= 0 {
			order = append(order, i)
			if waited < 0 || t.waitMs > d.tries[waited].waitMs {
				waited = i
			}
		} else if t.status != 0 {
			out.WithoutALine++
		}
		if t.failure == responseTimeout && t.line != 0 {
			late[fmt.Sprintf("%s: HTTP %d", name, t.line)]++
		}
		if t.failed() {
			codes[fmt.Sprintf("%s: %s", name, cmp.Or(t.code, t.failure, strconv.Itoa(int(t.status))))]++
		}
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(d.tries[b].serverMs, d.tries[a].serverMs) })
	for _, i := range order[:min(len(order), overloadListedAnswers)] {
		t := d.tries[i]
		out.Slowest = append(out.Slowest, fmt.Sprintf("%s: %.1f s, HTTP %d, %.1f s of them waiting for a connection, at %s", d.entries[t.entry].name(), t.serverMs/1000, t.line, float64(t.waitMs)/1000, time.Unix(0, t.sent).UTC().Format(time.TimeOnly)))
	}
	if waited >= 0 {
		t := d.tries[waited]
		out.LongestWait = fmt.Sprintf("%d ms, %s", t.waitMs, d.entries[t.entry].name())
	}
	out.AfterGivingUp, out.Codes = topCounts(late), topCounts(codes)
	inUse, held := map[string]float64{}, 0.0
	for _, s := range d.samples {
		if s.At.Before(from) || s.At.After(to) {
			continue
		}
		for name, n := range s.InUse {
			inUse[name] += float64(n)
			held += float64(n)
		}
	}
	for _, name := range topKeys(inUse) {
		out.InUse = append(out.InUse, fmt.Sprintf("%s: %.1f %%", name, 100*inUse[name]/max(held, 1)))
	}
	return out
}

// overloadWaitBounds are the waits for a connection that the requests of a step are counted against.
// The first three are the values among which the bound of a request that has not started is chosen.
var overloadWaitBounds = []time.Duration{500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 2 * time.Second}

const (
	waitsAll         = "all of its waits, added up"
	waitsFirst       = "its first wait"
	waitsLater       = "its longest later wait before a commit"
	waitsAfterCommit = "its longest wait after its commit"

	fieldWaits           = "db_wait_ms"
	fieldFirstWait       = "db_first_wait_ms"
	fieldLaterWait       = "db_later_wait_ms"
	fieldWaitAfterCommit = "db_wait_after_commit_ms"
)

// overloadWait is how long the requests of a step waited for connections. A build that does not
// give the first wait of a request in its request line has no row for it. NoLine counts the
// requests without a request line, whose waits nothing says, so each of them may be above a bound.
type overloadWait struct {
	Step     string   `json:"step"`
	Of       string   `json:"of"`
	Requests int      `json:"requests"`
	NoLine   int      `json:"without_a_line"`
	P99Ms    float64  `json:"p99_ms"`
	P999Ms   float64  `json:"p99_9_ms"`
	Longest  float64  `json:"longest_ms"`
	Above    []int    `json:"above"`
	Routes   []string `json:"routes_above_the_shortest"`
}

var overloadWaitKinds = []struct{ of, field string }{
	{waitsAll, fieldWaits}, {waitsFirst, fieldFirstWait}, {waitsLater, fieldLaterWait}, {waitsAfterCommit, fieldWaitAfterCommit},
}

func (t *overloadTry) wait(field string) *int32 {
	switch field {
	case fieldFirstWait:
		return &t.firstWaitMs
	case fieldLaterWait:
		return &t.laterWaitMs
	case fieldWaitAfterCommit:
		return &t.afterCommit
	}
	return &t.waitMs
}

func (d *overloadData) waits() []overloadWait {
	var out []overloadWait
	for _, s := range d.steps {
		for _, kind := range overloadWaitKinds {
			if kind.of != waitsAll && !d.waited[kind.field] {
				continue
			}
			w := overloadWait{Step: s.Name, Of: kind.of, Above: make([]int, len(overloadWaitBounds))}
			var waits []float64
			routes := map[string]int{}
			for i := range d.tries {
				t := &d.tries[i]
				if t.sent < s.From.UnixNano() || t.sent >= s.To.UnixNano() {
					continue
				}
				if t.serverMs < 0 {
					w.NoLine++
					continue
				}
				ms := *t.wait(kind.field)
				waits = append(waits, float64(ms))
				for i, bound := range overloadWaitBounds {
					if int64(ms) > bound.Milliseconds() {
						w.Above[i]++
						if i == 0 {
							routes[d.entries[t.entry].name()]++
						}
					}
				}
			}
			if w.Requests = len(waits); w.Requests == 0 {
				continue
			}
			slices.Sort(waits)
			w.P99Ms, w.P999Ms, w.Longest = nearestRankOf(waits, 0.99), nearestRankOf(waits, 0.999), waits[len(waits)-1]
			w.Routes = topCounts(routes)
			out = append(out, w)
		}
	}
	return out
}

func waitsMarkdown(waits []overloadWait) string {
	var b strings.Builder
	fmt.Fprint(&b, "\n## Waits for a connection\n\n| Step | Of each request | Requests | Without a line | p99 | p99.9 | Longest |")
	for _, bound := range overloadWaitBounds {
		fmt.Fprintf(&b, " Above %v (with those without a line) |", bound)
	}
	fmt.Fprint(&b, " Routes above the shortest |\n| --- | --- | --- | --- | --- | --- | --- |"+strings.Repeat(" --- |", len(overloadWaitBounds)+1)+"\n")
	for _, w := range waits {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %.0f ms | %.0f ms | %.0f ms |", w.Step, w.Of, w.Requests, w.NoLine, w.P99Ms, w.P999Ms, w.Longest)
		for _, n := range w.Above {
			fmt.Fprintf(&b, " %d, %.3f %% (%.3f %%) |", n, 100*float64(n)/float64(w.Requests), 100*float64(n+w.NoLine)/float64(w.Requests+w.NoLine))
		}
		fmt.Fprintf(&b, " %s |\n", mdCell(strings.Join(w.Routes, ", ")))
	}
	return b.String()
}

func topKeys[N int | float64](m map[string]N) []string {
	keys := sortedKeys(m)
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(m[b], m[a]) })
	return keys[:min(len(keys), overloadListedAnswers)]
}

func topCounts(m map[string]int) []string {
	var out []string
	for _, key := range topKeys(m) {
		out = append(out, fmt.Sprintf("%s: %d", key, m[key]))
	}
	return out
}

type overloadVerdict struct {
	Run     string               `json:"run"`
	Pass    bool                 `json:"pass"`
	Void    []string             `json:"void"`
	Steps   []overloadStep       `json:"steps"`
	Stalls  []overloadStall      `json:"stalls,omitempty"`
	Lines   []overloadLine       `json:"lines"`
	Minutes []overloadMinute     `json:"minutes"`
	Facts   overloadFacts        `json:"facts"`
	Waits   []overloadWait       `json:"waits"`
	Pools   []overloadPool       `json:"pools,omitempty"`
	Live    *overloadLive        `json:"live,omitempty"`
	Routes  []overloadRouteTimes `json:"routes,omitempty"`
	NotRead []string             `json:"not_read,omitempty"`
	TooFew  []string             `json:"too_few_cpus,omitempty"`
}

func (d *overloadData) verdict(cpus map[string]float64) overloadVerdict {
	minutes := d.minutes()
	out := overloadVerdict{Run: filepath.Base(filepath.Clean(d.dir)), Pass: true, Steps: d.steps, Stalls: d.stalls, Minutes: minutes, Facts: d.facts(), Waits: d.waits(), Routes: d.routeTimes()}
	out.Pools = overloadPoolWaits(d.pools, d.steps[0].From, d.steps[len(d.steps)-1].To)
	out.Lines, out.Live = d.judge(minutes), d.liveReport()
	for _, l := range out.Lines {
		out.Pass = out.Pass && l.Pass
	}
	for _, name := range d.unjudged() {
		out.NotRead = append(out.NotRead, "no line judges the limits of step "+name)
	}
	for _, e := range d.events {
		if e.Aside && e.Event == podNotReady && !e.At.Before(d.steps[0].From) && e.At.Before(d.steps[len(d.steps)-1].To) {
			out.NotRead = append(out.NotRead, fmt.Sprintf("the worker failed its readiness probe in %s at %s (%s), which takes nothing out of the address", d.stepAt(e.At), e.At.Format(time.TimeOnly), e.Cause))
		}
	}
	unread := 0
	for _, s := range d.samples {
		if s.NoSessions != "" && !s.At.Before(d.steps[0].From) && s.At.Before(d.steps[len(d.steps)-1].To) {
			unread++
		}
	}
	if unread > 0 {
		out.NotRead = append(out.NotRead, fmt.Sprintf("%d readings of Postgres's sessions failed, so the sessions in use are those of the others", unread))
	}
	if d.dropped > 0 && !out.Pass {
		out.NotRead = append(out.NotRead, fmt.Sprintf("the generator dropped %d requests at its cap, so the server had less than the full load", d.dropped))
	}
	if d.stored == nil {
		out.NotRead = append(out.NotRead, "the run has no "+effectsInputFile+", so nothing says whether a write is stored twice")
	}
	if d.shared {
		out.NotRead = append(out.NotRead, "a trial on a shared machine: neither work outside the run nor a helper with too few CPUs voids it")
	}
	if len(cpus) == 0 {
		out.NotRead = append(out.NotRead, "without -cpus nothing says whether the generator, the address, the proxy or work outside the run was too busy")
	}
	for _, s := range d.stalls {
		if s.Error != "" {
			out.Void = append(out.Void, "the stall of "+s.Kind+" did not run as meant: "+s.Error)
		}
	}
	out.Void = append(out.Void, d.void(minutes, cpus, !out.Pass)...)
	short, told := d.tooFewCPUs(minutes, cpus)
	if out.NotRead = append(out.NotRead, told...); d.shared {
		out.NotRead = append(out.NotRead, short...)
	} else {
		out.Void, out.TooFew = append(out.Void, short...), short
	}
	return out
}

func (v overloadVerdict) markdown() string {
	var b strings.Builder
	word := "FAIL"
	if v.Pass {
		word = "PASS"
	}
	if len(v.Void) > 0 {
		word = "VOID"
	}
	fmt.Fprintf(&b, "# %s: %s\n\n| Line | Step | Holds | What it read |\n| --- | --- | --- | --- |\n", v.Run, word)
	for _, l := range v.Lines {
		holds := "no"
		if l.Pass {
			holds = "yes"
		}
		fmt.Fprintf(&b, "| (%s) | %s | %s | %s |\n", l.Line, l.Step, holds, mdCell(l.Says))
	}
	for _, why := range v.Void {
		fmt.Fprintf(&b, "\nVoid: %s.\n", why)
	}
	for _, what := range v.NotRead {
		fmt.Fprintf(&b, "\nNot read: %s.\n", what)
	}
	fmt.Fprint(&b, "\n## Each minute\n\n| From | Step | Sent/s | Successful/s | Refused at the start/s | Refused later/s | Failed/s | Requests/s by server | CPUs of the servers | Postgres | Generator | Address | Proxy | Sessions in use at most |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, m := range v.Minutes {
		var servers, inUse, split []string
		for _, part := range sortedKeys(m.CPUs) {
			if strings.HasPrefix(part, partServerPrefix) {
				servers = append(servers, fmt.Sprintf("%.1f", m.CPUs[part]))
			}
		}
		for _, n := range m.ByServer {
			split = append(split, fmt.Sprintf("%.0f", float64(n)/60))
		}
		for _, name := range topKeys(m.InUse) {
			if m.InUse[name] > 0 {
				inUse = append(inUse, fmt.Sprintf("%s %d", name, m.InUse[name]))
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %.0f | %.0f | %.1f | %.1f | %.1f | %s | %s | %.1f | %.1f | %.1f | %.1f | %s |\n", m.At.Format(time.TimeOnly), m.Step, float64(m.Sent)/60, float64(m.OK)/60, float64(m.Refused)/60, float64(m.Late)/60, float64(m.Failed)/60,
			strings.Join(split, " / "), strings.Join(servers, " / "), m.CPUs[partPostgres], m.CPUs[partGenerator], m.CPUs[partAddress], m.CPUs[partProxy], mdCell(strings.Join(inUse, ", ")))
	}
	fmt.Fprint(&b, v.Live.markdown(), waitsMarkdown(v.Waits), poolsMarkdown(v.Pools))
	list := func(title string, lines []string) {
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		if len(lines) == 0 {
			fmt.Fprint(&b, "None.\n")
		}
		for _, l := range lines {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	list("The slowest answers", v.Facts.Slowest)
	list("Failures", v.Facts.Codes)
	list("Answers that came after their client had given up", v.Facts.AfterGivingUp)
	fmt.Fprint(&b, routeTimesMarkdown(v.Routes))
	list("Connection time by application name, from the sessions in use", v.Facts.InUse)
	fmt.Fprintf(&b, "\nThe longest wait for a connection: %s. Answers without a request line: %d.\n", v.Facts.LongestWait, v.Facts.WithoutALine)
	return b.String()
}

func parsePartCPUs(text string) (map[string]float64, error) {
	out := map[string]float64{}
	if text == "" {
		return out, nil
	}
	for item := range strings.SplitSeq(text, ",") {
		part, value, ok := strings.Cut(item, "=")
		n, err := strconv.ParseFloat(value, 64)
		if !ok || err != nil || n <= 0 {
			return nil, fmt.Errorf("-cpus: %q is not <part>=<CPUs>", item)
		}
		out[part] = n
	}
	return out, nil
}

func runOverloadJudge(args []string) error {
	fs := newCommandFlagSet("overload-judge", "-run <dir> -pods-events <file> -samples <file> -logs <file>,... [flags]",
		"Judges one run of loadgen run -steps -repeats clients: lines (a) to (g) of the overload check, and what makes the run void.\n"+
			"It joins each try with its own request line by the User-Agent. Writes "+overloadAnswerFilePart+".json and .md beside the run.\nExit 0: every line holds. Exit 3: a line fails. Exit 4: the run is void.")
	var p overloadPaths
	fs.StringVar(&p.run, "run", "", "the run's -out directory (required)")
	fs.StringVar(&p.events, "pods-events", "", "the events file of loadgen pods (required)")
	fs.StringVar(&p.samples, "samples", "", "the readings of loadgen overload-sample (required)")
	fs.StringVar(&p.pools, "pools", "", "the readings of loadgen overload-sample -pools-out (empty: the page says nothing of the pools)")
	logs := fs.String("logs", "", "the servers' logs, comma-separated, in the order of the pods (required)")
	leftOut := fs.String("left-out", "", "entries of the mix named before the first run, as <METHOD> <route>, separated by commas, or @<file> with one on each line: no line counts them")
	failOnly := fs.String("failures-alone", "", "families that the base misses at the lowest step, as <family> <read|write> or search, separated by commas: judged on failures alone")
	shared := fs.Bool("shared-machine", false, "for a trial: work outside the run and helpers with too few CPUs void nothing")
	cpuText := fs.String("cpus", "", "the CPUs given to each part, generator=16,address=4,proxy=4,worker=9,...: above 80 % of them in a minute the run is void, but for a worker with production's 9")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	p.logs, p.leftOut, p.failOnly = splitList(*logs), splitList(*leftOut), splitList(*failOnly)
	if path, isFile := strings.CutPrefix(*leftOut, "@"); isFile {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("-left-out: %w", err)
		}
		p.leftOut = splitList(strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", ","))
	}
	if p.run == "" || p.events == "" || p.samples == "" || len(p.logs) == 0 || fs.NArg() > 0 {
		return errors.New("-run, -pods-events, -samples and -logs are required")
	}
	cpus, err := parsePartCPUs(*cpuText)
	if err != nil {
		return err
	}
	d, err := readOverloadData(p)
	if err != nil {
		return err
	}
	d.shared = *shared
	if len(d.steps) == 0 || len(d.tries) == 0 {
		return fmt.Errorf("%s holds no step or no try", p.run)
	}
	v := d.verdict(cpus)
	raw, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(p.run, overloadAnswerFilePart+".json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	text := v.markdown()
	if err := os.WriteFile(filepath.Join(p.run, overloadAnswerFilePart+".md"), []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Print(text)
	switch {
	case len(v.Void) > 0:
		return exitStatusError{4, fmt.Errorf("%s is void", v.Run)}
	case !v.Pass:
		return exitStatusError{3, fmt.Errorf("%s fails", v.Run)}
	}
	return nil
}
