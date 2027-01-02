package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	mixGroupAgents   = "agents"
	mixGroupDaemon   = "daemon"
	mixGroupUnknown  = "unknown"
	mixGroupBrowsers = "browsers"
	mixGroupOnce     = "once"
)

func mixClientGroup(agent mixAgent, once []string) string {
	name := mixClientName(agent.Product)
	switch {
	case slices.ContainsFunc(once, func(client string) bool { return mixClientName(client) == name }):
		return mixGroupOnce
	case browserProduct(agent.Product):
		return mixGroupBrowsers
	}
	switch name {
	case "pi-envoy", "claude-envoy", "codex-envoy", "dispatch":
		return mixGroupAgents
	case "legion-daemon":
		return mixGroupDaemon
	}
	return mixGroupUnknown
}

func mixClientName(product string) string {
	name, _, _ := strings.Cut(product, " (@")
	return name
}

func checkMixOnce(once []string) error {
	for _, client := range once {
		if client == "" {
			return errors.New("-once needs a client's name, the product of its user agent")
		}
		if group := mixClientGroup(mixAgent{Product: client}, nil); group != mixGroupUnknown {
			return fmt.Errorf("-once %s: its requests belong to the group %s, which has a scale of its own", client, group)
		}
	}
	return nil
}

const mixBrowserMultiple = 10

type mixClientCounts struct {
	Agents   float64 `json:"agents"`
	Browsers float64 `json:"browsers"`
	Once     float64 `json:"once"`
}

func (c *mixClientCounts) add(group string, n float64) {
	switch group {
	case mixGroupBrowsers:
		c.Browsers += n
	case mixGroupOnce:
		c.Once += n
	default:
		c.Agents += n
	}
}

func (c mixClientCounts) of(group string) float64 {
	switch group {
	case mixGroupBrowsers:
		return c.Browsers
	case mixGroupOnce:
		return c.Once
	}
	return c.Agents
}

func (c mixClientCounts) sum() float64 { return c.Agents + c.Browsers + c.Once }

func (c mixClientCounts) scaled(by float64) mixClientCounts {
	return mixClientCounts{Agents: c.Agents * by, Browsers: c.Browsers * by, Once: c.Once * by}
}

func mixCountsOf(agents []mixAgent, once []string) mixClientCounts {
	var c mixClientCounts
	for _, agent := range agents {
		c.add(mixClientGroup(agent, once), agent.Requests)
	}
	return c
}

type mixAgents struct {
	Target           int               `json:"target"`
	Connected        float64           `json:"connected"`
	Multiple         float64           `json:"multiple"`
	Registered       int               `json:"registered"`
	Hour             time.Time         `json:"hour"`
	ChosenBy         string            `json:"chosen_by,omitempty"`
	JudgedHour       time.Time         `json:"judged_hour,omitzero"`
	DBMsPerAgent     float64           `json:"db_ms_per_agent"`
	MostRequestsHour time.Time         `json:"most_requests_hour"`
	Page             mixAgentsPage     `json:"page"`
	WeekSHA256       string            `json:"week_sha256"`
	HourSHA256       string            `json:"hour_sha256"`
	CaptureSHA256    []string          `json:"capture_sha256"`
	ScheduleSHA256   string            `json:"schedule_sha256,omitempty"`
	Days             []mixWeekDay      `json:"days"`
	Hours            []mixWeekHour     `json:"hours"`
	Groups           []mixAgentGroup   `json:"groups"`
	Sockets          []mixAgentSocket  `json:"sockets"`
	Differs          []mixCountDiffers `json:"differs,omitempty"`
	LogUsed          mixLogUsed        `json:"log_used"`
	SearchErrors     mixSearchErrors   `json:"search_errors"`
	NoAddress        []mixNoAddress    `json:"no_address"`
	Closes           *mixCloses        `json:"closes,omitempty"`
}

type mixNoAddress struct {
	Route     string          `json:"route"`
	InHour    mixClientCounts `json:"in_hour"`
	PerSecond float64         `json:"per_second"`
}

type mixLogUsed struct {
	Hour []mixCountDiffers `json:"hour"`
	Days []mixWeekLogUsed  `json:"days"`
}

type mixSearchErrors struct {
	Hour    mixErrorShare `json:"hour"`
	MeanDay mixErrorShare `json:"mean_day"`
}

type mixAgentsPage struct {
	Rules string `json:"rules"`
	Rates string `json:"rates,omitempty"`
}

type mixAgentSocket struct {
	Method   string          `json:"method"`
	Route    string          `json:"route"`
	MustHave float64         `json:"must_have"`
	InHour   mixClientCounts `json:"in_hour"`
}

type mixAgentGroup struct {
	Name             string   `json:"name"`
	Clients          []string `json:"clients"`
	RequestsInHour   float64  `json:"requests_in_hour"`
	PlannedPerSecond float64  `json:"planned_per_second"`
	PlannedShare     float64  `json:"planned_share"`
}

type mixCountDiffers struct {
	Method  string  `json:"method"`
	Route   string  `json:"route"`
	Counter float64 `json:"counter"`
	Log     float64 `json:"log"`
}

func (a *mixAgents) chosenBy() string { return cmp.Or(a.ChosenBy, mixChosenByDBTime) }

func (a *mixAgents) afterJudgedHour() bool { return a.chosenBy() != mixChosenByDBTime }

func (a *mixAgents) hourName() string {
	if a.afterJudgedHour() {
		return "the hour of the most " + a.ChosenBy
	}
	return "the peak hour"
}

func (a *mixAgents) searchErrors() string {
	e := a.SearchErrors
	names := make([]string, 0, len(mixSearchRoutes))
	for _, key := range mixSearchRoutes {
		names = append(names, mixEntryName(key.method, key.route, ""))
	}
	return fmt.Sprintf("production answered 5xx to %.2f%% of the %.0f requests of %s in %s, and to %.2f%% of %.0f on the mean day",
		100*e.Hour.Share, e.Hour.Requests, strings.Join(names, " and "), a.hourName(), 100*e.MeanDay.Share, e.MeanDay.Requests)
}

const mixCountsApart = 0.01

func mixAgentsMultiple(target int, connected float64) (float64, error) {
	if !finite(connected) || connected <= 0 {
		return 0, fmt.Errorf("the hour has %g connected agents, so no multiple of it is -target %d", connected, target)
	}
	multiple := math.Ceil(float64(target)/connected*1e4-1e-6) / 1e4
	if sessions := math.Round(connected * multiple); sessions != float64(target) {
		return 0, fmt.Errorf("%g connected agents times %.4f, the multiple rounded up to 4 decimals, is %.0f sessions, not -target %d", connected, multiple, sessions, target)
	}
	return multiple, nil
}

func (a *mixAgents) weight(group string) float64 {
	switch group {
	case mixGroupBrowsers:
		return mixBrowserMultiple / a.Multiple
	case mixGroupOnce:
		return 1 / a.Multiple
	}
	return 1
}

func (a *mixAgents) value(c mixClientCounts) float64 {
	return c.Agents + c.Browsers*a.weight(mixGroupBrowsers) + c.Once*a.weight(mixGroupOnce)
}

func (a *mixAgents) required(c mixClientCounts) float64 {
	return c.Agents/a.Connected*float64(a.Target) + mixBrowserMultiple*c.Browsers + c.Once
}

func (a *mixAgents) checkMultiple(flag string, given float64) error {
	if given != a.Multiple {
		return fmt.Errorf("%s %g: -mix holds a load by agents, whose multiple is %g; give %s %g", flag, given, a.Multiple, flag, a.Multiple)
	}
	return nil
}

const mixShareUsage = "with a load by agents: a number more than 0 and at most 1, which every planned rate is multiplied by, those that -mix-change adds among them"

func checkMixShare(share float64) error {
	if math.IsNaN(share) || share <= 0 || share > 1 {
		return fmt.Errorf("-share must be more than 0 and at most 1, not %g", share)
	}
	return nil
}

func (d *mixDocument) checkShare(share float64) error {
	if d.Agents == nil && cmp.Or(share, 1) != 1 {
		return fmt.Errorf("-share %g: -mix holds a capture (schema %d), whose -rate-multiple is free and says the same; -share is for a load by agents (schema %d)", share, mixSchema, mixAgentsSchema)
	}
	return nil
}

func (d *mixDocument) recordedShare(share float64) float64 {
	if d.Agents == nil {
		return 0
	}
	return cmp.Or(share, 1)
}

func (a *mixAgents) resolveHour(flag, given string) (int, error) {
	hour := a.Hour.UTC()
	if given != mixHourPeak && given != hour.Format("15") {
		return 0, fmt.Errorf("%s %s: -mix holds a load by agents of the one hour %s; give %s %s or %s", flag, given, hour.Format(time.RFC3339), flag, hour.Format("15"), mixHourPeak)
	}
	return hour.Hour(), nil
}

func (a *mixAgents) checkPhase(copies int) error {
	if copies > 0 {
		return fmt.Errorf("-phase-copies %d: the pre-window phase replays the capture (schema %d), and -mix holds a load by agents (schema %d)", copies, mixSchema, mixAgentsSchema)
	}
	return nil
}

func (a *mixAgents) checkReplay(o mixReplayOptions) (int, error) {
	if err := a.checkPhase(o.phaseCopies); err != nil {
		return 0, err
	}
	if o.schedule == nil && !o.meanRate && a.ScheduleSHA256 != "" {
		return 0, fmt.Errorf("-schedule is required: -mix holds a load by agents that the schedule of SHA-256 %s shapes", a.ScheduleSHA256)
	}
	if err := a.checkMultiple("-rate-multiple", o.rate); err != nil {
		return 0, err
	}
	if err := a.checkMultiple("-session-multiple", o.sessions); err != nil {
		return 0, err
	}
	if o.registered != 0 {
		return 0, fmt.Errorf("-registered-session-multiple %g: -mix holds a load by agents, which registers %d sessions; give 0 or leave it out", o.registered, a.Registered)
	}
	return a.resolveHour("-mix-hour", o.hour)
}

func mixSame(a, b float64) bool { return math.Abs(a-b) <= 1e-9*max(math.Abs(a), math.Abs(b)) }

func (d *mixDocument) checkAgents() error {
	a := d.Agents
	hour := a.Hour.UTC()
	switch {
	case !hour.Equal(hour.Truncate(time.Hour)) || hour.Before(d.Source.From) || !hour.Before(d.Source.To):
		return fmt.Errorf("agents.hour %s is no whole hour of its day, %s to %s", hour.Format(time.RFC3339Nano), d.Source.From.Format(time.RFC3339), d.Source.To.Format(time.RFC3339))
	case !finite(a.Multiple) || a.Multiple <= 0 || a.Connected <= 0 || math.Round(a.Connected*a.Multiple) != float64(a.Target):
		return fmt.Errorf("agents.connected %g times agents.multiple %g is not agents.target %d", a.Connected, a.Multiple, a.Target)
	case a.Registered < 1 || a.Registered > a.Target:
		return fmt.Errorf("agents.registered %d is not from 1 to agents.target %d", a.Registered, a.Target)
	case a.Page.Rules == "":
		return errors.New("agents.page.rules names no version of the measurement page")
	case !slices.Contains([]string{mixChosenByDBTime, mixChosenByWrites, mixChosenBySearches}, a.chosenBy()):
		return fmt.Errorf("agents.chosen_by %q is not %s, %s or %s", a.ChosenBy, mixChosenByDBTime, mixChosenByWrites, mixChosenBySearches)
	case a.afterJudgedHour() && a.ScheduleSHA256 != "":
		return fmt.Errorf("agents.chosen_by is %s, whose hour is sent at its mean rate, and agents.schedule_sha256 names a schedule", a.ChosenBy)
	case a.afterJudgedHour() == a.JudgedHour.IsZero():
		return fmt.Errorf("agents.chosen_by is %s and agents.judged_hour %s: the file of a step after the judged hour names that hour, and the judged hour's own file does not", a.chosenBy(), a.JudgedHour.UTC().Format(time.RFC3339))
	}
	if err := a.Closes.check(); err != nil {
		return err
	}
	for i := range d.Routes {
		r := &d.Routes[i]
		name := mixEntryName(r.Method, r.Route, "")
		if r.InHour == nil {
			return fmt.Errorf("%s holds no in_hour", name)
		}
		if err := a.checkHighestDay(r); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := r.ReadForms.check(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for h, n := range r.RequestsPerHour {
			if h != hour.Hour() && n != 0 {
				return fmt.Errorf("%s holds %g requests in hour %02d; a load by agents holds hour %s alone", name, n, h, hour.Format("15"))
			}
		}
		value := r.RequestsPerHour[hour.Hour()]
		if want := a.value(*r.InHour); !mixSame(value, want) {
			return fmt.Errorf("%s holds %g requests in its hour, and its in_hour gives %g", name, value, want)
		}
		if value == 0 {
			continue
		}
		var kinds, agents, forms, shapes float64
		for _, n := range r.CallerKinds {
			kinds += n
		}
		for _, agent := range r.UserAgents {
			agents += agent.Requests
		}
		for _, form := range r.Forms {
			forms += form.PerHour[hour.Hour()]
		}
		for _, n := range r.SearchShapes {
			shapes += n
		}
		switch {
		case !mixSame(kinds, value):
			return fmt.Errorf("the caller_kinds of %s add up to %g, not to its hour's %g", name, kinds, value)
		case !mixSame(agents, value):
			return fmt.Errorf("the user_agents of %s add up to %g, not to its hour's %g", name, agents, value)
		case len(r.Forms) > 0 && !mixSame(forms, value):
			return fmt.Errorf("the forms of %s add up to %g, not to its hour's %g", name, forms, value)
		case shapes > value && !mixSame(shapes, value):
			return fmt.Errorf("the search_shapes of %s add up to %g, above its hour's %g", name, shapes, value)
		}
	}
	return nil
}

func (a *mixAgents) checkHighestDay(r *mixRoute) error {
	if r.MeanInHour == nil && r.HighestDay.IsZero() {
		return nil
	}
	if r.MeanInHour == nil || r.HighestDay.IsZero() || r.Basis != mixBasisAverage {
		return fmt.Errorf("highest_day and mean_in_hour stand together, in a route of the basis %s alone", mixBasisAverage)
	}
	if highest, mean := a.required(*r.InHour), a.required(*r.MeanInHour); highest < mean && !mixSame(highest, mean) {
		return fmt.Errorf("its highest day %s gives %g requests an hour at this load, under the mean day's %g", r.HighestDay.Format(time.DateOnly), highest, mean)
	}
	return nil
}

func (r *mixRoute) requiredInHour() mixClientCounts {
	if r.MeanInHour != nil {
		return *r.MeanInHour
	}
	return *r.InHour
}

type mixPlannedRoute struct {
	Method, Route     string
	PerSecond         float64
	RequiredPerSecond float64
	Average           bool
	HighestDay        time.Time
	Added             bool
}

func (d mixDocument) plannedRoutes(changes []string, share float64) ([]mixPlannedRoute, error) {
	a := d.Agents
	if a == nil {
		return nil, fmt.Errorf("a mix of schema %d holds no load by agents, so it plans no route's rate; that is schema %d", d.Schema, mixAgentsSchema)
	}
	parsed, err := parseMixChanges(changes)
	if err != nil {
		return nil, err
	}
	hour := a.Hour.UTC()
	s := &mixSetup{opt: mixReplayOptions{rate: a.Multiple, share: share, sessions: a.Multiple, hour: hour.Format("15")}, doc: d, hour: hour.Hour()}
	if err := s.planLoad(parsed); err != nil {
		return nil, err
	}
	planned := map[mixKey]*mixPlannedRoute{}
	at := func(key mixKey) *mixPlannedRoute {
		if planned[key] == nil {
			planned[key] = &mixPlannedRoute{Method: key.method, Route: key.route}
		}
		return planned[key]
	}
	for _, e := range s.recorded() {
		p := at(mixKey{e.Method, e.Route})
		for _, kind := range sortedKeys(e.rates) {
			p.PerSecond += e.rates[kind]
		}
	}
	for i := range d.Routes {
		r := &d.Routes[i]
		if p := planned[mixKey{r.Method, r.Route}]; p != nil {
			p.RequiredPerSecond, p.Average, p.HighestDay = a.required(r.requiredInHour())*share/time.Hour.Seconds(), r.Basis == mixBasisAverage, r.HighestDay
		}
	}
	for _, c := range parsed {
		if c.Op != mixRedrawOp && c.Op != mixLeaveOutOp {
			at(mixKey{c.method, c.route}).Added = true
		}
		if len(c.Without) > 0 {
			s.moveRequired(c, at)
		}
	}
	out := make([]mixPlannedRoute, 0, len(planned))
	for _, p := range planned {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b mixPlannedRoute) int {
		return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method))
	})
	return out, nil
}

type mixCapture struct {
	path, sha256 string
	doc          mixDocument
}

type mixAgentsInput struct {
	week               mixWeek
	weekSHA256         string
	hour               mixHourDocument
	hourSHA256         string
	captures           []mixCapture
	schedule           *mixScheduleInput
	page               mixAgentsPage
	target, registered int
	once, judged       []string
	acceptAbsentOnce   bool
	highestDay         bool
	closes             mixClosesInput
}

type mixDerivation struct {
	agents   *mixAgents
	inHour   func(mixWeekRoute) float64
	once     []string
	judged   []string
	highest  bool
	week     map[mixKey]mixWeekRoute
	counted  map[mixKey]*mixHourRoute
	formsDay map[mixKey][]mixFormLines
	day      map[mixKey]*mixRoute
	other    map[mixKey]*mixRoute
}

const mixUnmatchedRoute = "unmatched"

func deriveMixAgents(in mixAgentsInput) (mixDocument, error) {
	hour := in.hour.Hour.UTC()
	choice, err := in.week.choiceOf(hour)
	switch {
	case err != nil:
		return mixDocument{}, fmt.Errorf("-hour-count counts the hour %s, and %w", hour.Format(time.RFC3339), err)
	case choice.by == mixChosenByDBTime && in.schedule == nil:
		return mixDocument{}, errors.New("-schedule is required: the schedule that shapes the peak hour")
	case choice.by != mixChosenByDBTime && in.schedule != nil:
		return mixDocument{}, fmt.Errorf("-schedule %s: %s, and its mix is sent at the hour's mean rate; leave -schedule out", in.schedule.name, choice)
	}
	doc, captures, err := captureOfHour(in.captures, in.week.CaptureSHA256, hour)
	if err != nil {
		return mixDocument{}, err
	}
	if err := in.checkOnce(); err != nil {
		return mixDocument{}, err
	}
	i := slices.IndexFunc(in.week.Hours, func(h mixWeekHour) bool { return h.Hour.Equal(hour) })
	if i < 0 {
		return mixDocument{}, fmt.Errorf("-week holds no reading of the hour %s", hour.Format(time.RFC3339))
	}
	reading := in.week.Hours[i]
	multiple, err := mixAgentsMultiple(in.target, reading.Connected)
	if err != nil {
		return mixDocument{}, err
	}
	d := &mixDerivation{once: in.once, judged: in.judged, highest: in.highestDay, week: map[mixKey]mixWeekRoute{}, counted: map[mixKey]*mixHourRoute{},
		day: map[mixKey]*mixRoute{}, other: map[mixKey]*mixRoute{}, inHour: choice.requests,
		agents: &mixAgents{Target: in.target, Connected: reading.Connected, Multiple: multiple, Registered: in.registered, Hour: hour, ChosenBy: choice.by,
			DBMsPerAgent: reading.DBMsPerAgent, MostRequestsHour: in.week.MostRequestsHour, Page: in.page, Days: in.week.Days, Hours: in.week.Hours,
			WeekSHA256: in.weekSHA256, HourSHA256: in.hourSHA256,
			NoAddress: []mixNoAddress{}, LogUsed: mixLogUsed{Hour: []mixCountDiffers{}, Days: in.week.LogUsed}, SearchErrors: mixSearchErrors{MeanDay: in.week.SearchErrors}}}
	if d.agents.afterJudgedHour() {
		d.agents.JudgedHour = in.week.PeakHour.UTC()
	}
	keys := map[mixKey]bool{}
	for _, r := range in.week.Routes {
		keys[mixKey{r.Method, r.Route}] = true
		d.week[mixKey{r.Method, r.Route}] = r
	}
	for i := range in.hour.Routes {
		r := &in.hour.Routes[i]
		keys[mixKey{r.Method, r.Route}] = true
		d.counted[mixKey{r.Method, r.Route}] = r
	}
	if in.hour.ReadFormsDay != nil {
		d.formsDay = map[mixKey][]mixFormLines{}
		for _, r := range in.hour.ReadFormsDay {
			d.formsDay[mixKey{r.Method, r.Route}] = r.Clients
		}
	}
	for i, c := range captures {
		d.agents.CaptureSHA256 = append(d.agents.CaptureSHA256, c.sha256)
		for j := range c.doc.Routes {
			r := &c.doc.Routes[j]
			key := mixKey{r.Method, r.Route}
			switch {
			case i == 0:
				keys[key] = true
				d.day[key] = r
			case d.other[key] == nil:
				d.other[key] = r
			}
		}
	}
	for _, name := range in.judged {
		method, route, ok := strings.Cut(name, " ")
		if !ok || !keys[mixKey{method, route}] {
			return mixDocument{}, fmt.Errorf("-judged-route %q: no request of it is in -week, in -hour-count or in the capture of the hour's day; give '<METHOD> <route>'", name)
		}
	}

	doc.Schema, doc.Agents, doc.Hours, doc.Routes = mixAgentsSchema, d.agents, mixHours{}, []mixRoute{}
	if in.schedule != nil {
		d.agents.ScheduleSHA256 = in.schedule.sha256
		if err := in.schedule.checkDay(doc); err != nil {
			return mixDocument{}, err
		}
	}
	for key := range keys {
		if key.route == mixUnmatchedRoute || key.route == accesslog.RefusedRoute {
			continue
		}
		r, err := d.route(key)
		if err != nil {
			return mixDocument{}, err
		}
		doc.Routes = append(doc.Routes, r)
	}
	slices.SortFunc(doc.Routes, func(a, b mixRoute) int {
		return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method))
	})
	for _, r := range doc.Routes {
		doc.Hours[hour.Hour()] += r.RequestsPerHour[hour.Hour()]
		key := mixKey{r.Method, r.Route}
		if differs := d.differs(key); differs != nil {
			d.agents.Differs = append(d.agents.Differs, *differs)
		}
		if counter, requests := d.inHour(d.week[key]), d.requests(key); requests > counter {
			d.agents.LogUsed.Hour = append(d.agents.LogUsed.Hour, mixCountDiffers{Method: r.Method, Route: r.Route, Counter: counter, Log: requests})
		}
	}
	for _, key := range mixSearchRoutes {
		if counted := d.counted[key]; counted != nil {
			for _, c := range counted.Clients {
				d.agents.SearchErrors.Hour.add(c.Requests, c.Statuses["5xx"])
			}
		}
	}
	for _, name := range []string{mixUnmatchedRoute, accesslog.RefusedRoute} {
		left := mixNoAddress{Route: name}
		for _, counted := range in.hour.Routes {
			if counted.Route != name {
				continue
			}
			for _, c := range counted.Clients {
				left.InHour.add(mixClientGroup(mixAgent{Product: c.Client}, d.once), c.Requests)
			}
		}
		if left.InHour.sum() > 0 {
			left.PerSecond = d.agents.required(left.InHour) / time.Hour.Seconds()
			d.agents.NoAddress = append(d.agents.NoAddress, left)
		}
	}
	doc.Sockets = slices.Clone(doc.Sockets)
	for _, s := range in.hour.Sockets {
		held := mixAgentSocket{Method: s.Method, Route: s.Route}
		for _, c := range s.Clients {
			held.InHour.add(mixClientGroup(mixAgent{Product: c.Client}, d.once), c.MeanOpen)
		}
		held.MustHave = d.agents.required(held.InHour)
		d.agents.Sockets = append(d.agents.Sockets, held)
		for i := range doc.Sockets {
			if doc.Sockets[i].Route == s.Route {
				doc.Sockets[i].MeanConcurrent = d.agents.value(held.InHour)
			}
		}
	}
	doc.Sessions = mixSessionsOf(in.week.Queries["connected"], []promPoint{{At: hour, Value: reading.Connected}}, doc.Routes)
	d.agents.Groups = d.groups(doc.Routes)
	if d.agents.Closes, err = d.closes(in.closes, doc.Routes); err != nil {
		return mixDocument{}, err
	}
	if doc.Source.SHA256, err = mixCanonicalSHA256(doc); err != nil {
		return mixDocument{}, err
	}
	return doc, doc.checkAgents()
}

func readMixCapture(flag, path string) (mixDocument, string, error) {
	doc, sha256, err := readCompleteMix(flag, path)
	if err == nil && doc.Agents != nil {
		return doc, "", fmt.Errorf("%s %s has schema %d, a load by agents; give a capture of loadgen mix-fetch, schema %d", flag, path, doc.Schema, mixSchema)
	}
	return doc, sha256, err
}

func captureOfHour(given []mixCapture, week []string, hour time.Time) (mixDocument, []mixCapture, error) {
	captures := slices.Clone(given)
	days := map[time.Time]string{}
	day := -1
	for i, c := range captures {
		from := c.doc.Source.From.UTC()
		switch {
		case !slices.Contains(week, c.sha256):
			return mixDocument{}, nil, fmt.Errorf("-capture %s (SHA-256 %s) is no capture that -week was made from", c.path, c.sha256)
		case days[from] != "":
			return mixDocument{}, nil, fmt.Errorf("-capture %s and -capture %s are of one day, %s", days[from], c.path, from.Format(time.RFC3339))
		}
		days[from] = c.path
		if !hour.Before(from) && hour.Before(c.doc.Source.To) {
			day = i
		}
	}
	if day < 0 {
		return mixDocument{}, nil, fmt.Errorf("no -capture is of the day of the hour %s", hour.Format(time.RFC3339))
	}
	captures[0], captures[day] = captures[day], captures[0]
	return captures[0].doc, captures, nil
}

func (in *mixAgentsInput) checkOnce() error {
	if err := checkMixOnce(in.once); err != nil {
		return err
	}
	if mine, week := slices.Sorted(slices.Values(in.once)), slices.Sorted(slices.Values(in.week.Once)); !slices.Equal(mine, week) {
		return fmt.Errorf("-once names %q, and -week was made with %q", mine, week)
	}
	for _, client := range in.once {
		held := slices.ContainsFunc(in.hour.Routes, func(r mixHourRoute) bool {
			return slices.ContainsFunc(r.Clients, func(c mixHourClient) bool {
				return mixClientGroup(mixAgent{Product: c.Client}, []string{client}) == mixGroupOnce
			})
		})
		if !held && !in.acceptAbsentOnce {
			return fmt.Errorf("-once %s: -hour-count holds no request of this client; correct its name, or give -accept-absent-once", client)
		}
	}
	return nil
}

func (d *mixDerivation) differs(key mixKey) *mixCountDiffers {
	out := &mixCountDiffers{Method: key.method, Route: key.route, Counter: d.inHour(d.week[key])}
	if counted := d.counted[key]; counted != nil {
		out.Log = counted.Requests
	}
	if math.Abs(out.Log-out.Counter) <= mixCountsApart*out.Counter {
		return nil
	}
	return out
}

func (d *mixDerivation) requests(key mixKey) float64 {
	counter, counted := d.inHour(d.week[key]), d.counted[key]
	if counted == nil || slices.Contains(mixSocketRoutes(), key) {
		return counter
	}
	return max(counter, counted.Requests)
}

func (d *mixDerivation) route(key mixKey) (mixRoute, error) {
	week, counted, day := d.week[key], d.counted[key], d.day[key]
	source := day
	if source == nil && counted == nil {
		source = d.other[key]
	}
	out := newMixRouteTally(mixBasisCounter).mixRoute(key)
	switch {
	case source != nil:
		out = *source
	case counted != nil:
		out.Keys, out.AnswerBytes = counted.Keys, counted.AnswerBytes
	}
	if counted != nil {
		out.Calls, out.TopCaller = counted.Calls, counted.TopCaller
	}
	out.ReadForms = d.readForms(key)
	out.Basis, out.RequestsPerDay, out.RequestsPerHour, out.InHour = mixBasisCounter, week.MeanDay.Requests, mixHours{}, &mixClientCounts{}
	out.Forms = slices.Clone(out.Forms)
	for i := range out.Forms {
		out.Forms[i].PerHour = mixHours{}
		if source != nil && source.RequestsPerDay > 0 {
			out.Forms[i].PerDay *= out.RequestsPerDay / source.RequestsPerDay
		}
	}
	name, requests := mixEntryName(key.method, key.route, ""), d.requests(key)
	switch {
	case requests > 0 && counted != nil:
		d.shapeByHour(&out, counted, requests/counted.Requests)
	case requests > 0:
		shares := mixClientCounts{Agents: 1}
		if day != nil && len(day.UserAgents) > 0 {
			shares = mixCountsOf(day.UserAgents, d.once)
		}
		*out.InHour = shares.scaled(requests / shares.sum())
		d.shapeByDay(&out, source)
	case week.MeanDay.Requests > routeDailyJudged || slices.Contains(d.judged, name):
		*out.InHour = d.hourOf(week.MeanDay)
		if out.InHour.sum() == 0 {
			return mixRoute{}, fmt.Errorf("%s is judged alone and has no request in the hour and none on the mean day of -week", name)
		}
		if d.highest {
			if len(week.Days) == 0 {
				return mixRoute{}, fmt.Errorf("-highest-day: -week gives %s no counted day of its own; make the week's file again with this loadgen's mix-week", name)
			}
			day := slices.MaxFunc(week.Days, func(a, b mixWeekRouteDay) int {
				return cmp.Compare(d.agents.required(d.hourOf(a.mixWeekMean)), d.agents.required(d.hourOf(b.mixWeekMean)))
			})
			out.MeanInHour, out.InHour, out.HighestDay = out.InHour, new(d.hourOf(day.mixWeekMean)), day.Day
		}
		out.Basis = mixBasisAverage
		d.shapeByDay(&out, source)
	case source != nil:
		out.CallerKinds, out.UserAgents = d.clientsOf(source, mixCountsOf(source.UserAgents, d.once))
	}
	if source == nil && counted == nil {
		for _, hole := range routeHoles(key.route) {
			out.Keys = append(out.Keys, mixKeySpread{Hole: hole, Top: []mixKeyWeight{}, Distinct: int(math.Ceil(out.InHour.sum())), RestWeight: 1})
		}
	}
	return out, nil
}

func (d *mixDerivation) hourOf(day mixWeekMean) mixClientCounts {
	return mixClientCounts{Agents: day.AgentsPerConnected * d.agents.Connected, Browsers: day.Browsers, Once: day.Once}.scaled(1.0 / 24)
}

func (d *mixDerivation) shapeByHour(out *mixRoute, counted *mixHourRoute, scale float64) {
	hour := d.agents.Hour.Hour()
	statuses, shapes, forms := map[string]float64{}, map[string]float64{}, map[string]float64{}
	kinds, credentials := map[string]mixCount{}, map[string]mixCount{}
	var notModified float64
	agents := []mixAgent{}
	for _, c := range counted.Clients {
		group := mixClientGroup(mixAgent{Product: c.Client}, d.once)
		out.InHour.add(group, c.Requests*scale)
		weight := scale * d.agents.weight(group)
		notModified += c.NotModified * weight
		for _, part := range []struct{ into, from map[string]float64 }{{statuses, c.Statuses}, {shapes, c.SearchShapes}, {forms, c.Forms}} {
			for name, n := range part.from {
				part.into[name] += n * weight
			}
		}
		for _, part := range []struct{ into, from map[string]mixCount }{{kinds, c.CallerKinds}, {credentials, c.Credentials}} {
			for name, n := range part.from {
				sum := part.into[name]
				part.into[name] = mixCount{Requests: sum.Requests + n.Requests*weight, Callers: sum.Callers + n.Callers}
			}
		}
		for _, agent := range c.UserAgents {
			agent.Requests *= weight
			agents = append(agents, agent)
		}
	}
	value := d.agents.value(*out.InHour)
	out.RequestsPerHour[hour] = value
	out.Statuses, out.NotModifiedShare, out.Conditional = statuses, notModified/value, out.Conditional || notModified > 0
	for i := range out.Forms {
		out.Forms[i].PerHour[hour] = forms[out.Forms[i].Form]
	}
	out.SearchShapes = nil
	if len(shapes) > 0 {
		out.SearchShapes = shapes
	}
	out.CallerKinds = map[string]float64{}
	for kind, n := range kinds {
		out.CallerKinds[kind] = n.Requests
	}
	sortAgents(agents)
	out.UserAgents = agents
	setPeers(out, kinds)
	out.Peers.Credentials = credentials
}

func (d *mixDerivation) shapeByDay(out *mixRoute, source *mixRoute) {
	hour := d.agents.Hour.Hour()
	value := d.agents.value(*out.InHour)
	out.RequestsPerHour[hour] = value
	out.CallerKinds, out.UserAgents = d.clientsOf(source, *out.InHour)
	var forms float64
	if source != nil {
		for _, form := range source.Forms {
			forms += form.PerDay
		}
	}
	if forms == 0 {
		out.Forms = nil
	}
	for i := range out.Forms {
		out.Forms[i].PerHour[hour] = value * source.Forms[i].PerDay / forms
	}
	if source != nil && len(source.SearchShapes) > 0 {
		out.SearchShapes = map[string]float64{}
		for shape, n := range source.SearchShapes {
			out.SearchShapes[shape] = value * n / source.RequestsPerDay
		}
	}
	setPeers(out, nil)
}

func setPeers(out *mixRoute, hour map[string]mixCount) {
	kinds := map[string]mixCount{}
	for kind, n := range out.CallerKinds {
		kinds[kind] = mixCount{Requests: n, Callers: cmp.Or(out.Peers.CallerKinds[kind].Callers, hour[kind].Callers)}
	}
	agents := []mixAgent{}
	for _, agent := range out.UserAgents {
		if !browserProduct(agent.Product) {
			agents = append(agents, agent)
		}
	}
	out.Peers.CallerKinds, out.Peers.Agents = kinds, agents
}

func (d *mixDerivation) clientsOf(source *mixRoute, in mixClientCounts) (map[string]float64, []mixAgent) {
	var day mixClientCounts
	var people, others float64
	kinds, agents := map[string]float64{}, []mixAgent{}
	if source != nil {
		day = mixCountsOf(source.UserAgents, d.once)
		for _, agent := range source.UserAgents {
			group := mixClientGroup(agent, d.once)
			if agent.Requests *= in.of(group); agent.Requests > 0 {
				agent.Requests *= d.agents.weight(group) / day.of(group)
				agents = append(agents, agent)
			}
		}
		for kind, n := range source.CallerKinds {
			if mixPeople(kind) {
				people += n
			} else {
				others += n
			}
		}
	}
	for _, unnamed := range []struct{ group, product string }{{mixGroupAgents, userAgentNone}, {mixGroupBrowsers, userAgentBrowser}, {mixGroupOnce, strings.Join(d.once, " ")}} {
		if n := in.of(unnamed.group); n > 0 && day.of(unnamed.group) == 0 {
			agents = append(agents, mixAgent{Product: unnamed.product, Requests: n * d.agents.weight(unnamed.group)})
		}
	}
	sortAgents(agents)

	inBrowsers := min(day.Browsers, people)
	browsersByPeople, restByPeople := 1.0, 0.0
	if day.Browsers > 0 {
		browsersByPeople = inBrowsers / day.Browsers
	}
	if rest := people + others - day.Browsers; rest > 0 {
		restByPeople = min(1, (people-inBrowsers)/rest)
	}
	browsers := in.Browsers * d.agents.weight(mixGroupBrowsers)
	rest := d.agents.value(in) - browsers
	toPeople := browsers*browsersByPeople + rest*restByPeople
	toOthers := browsers*(1-browsersByPeople) + rest*(1-restByPeople)
	if source != nil {
		for kind, n := range source.CallerKinds {
			switch {
			case n == 0:
			case mixPeople(kind):
				kinds[kind] = toPeople * n / people
			default:
				kinds[kind] = toOthers * n / others
			}
		}
	}
	if people == 0 && toPeople > 0 {
		kinds[mixPersonKind] = toPeople
	}
	if others == 0 && toOthers > 0 {
		kinds[accesslog.KindSession] = toOthers
	}
	return kinds, agents
}

func mixPeople(kind string) bool { return kind == mixPersonKind || kind == mixAnonymousKind }

func (d *mixDerivation) groups(routes []mixRoute) []mixAgentGroup {
	out := []mixAgentGroup{{Name: mixGroupAgents}, {Name: mixGroupDaemon}, {Name: mixGroupUnknown}, {Name: mixGroupBrowsers}, {Name: mixGroupOnce, Clients: slices.Clone(d.once)}}
	var planned float64
	for _, r := range routes {
		if r.Family == familyNone || r.Family == familyWebsockets || r.RequestsPerHour[d.agents.Hour.Hour()] == 0 {
			continue
		}
		for _, agent := range r.UserAgents {
			name := mixClientGroup(agent, d.once)
			g := &out[slices.IndexFunc(out, func(g mixAgentGroup) bool { return g.Name == name })]
			if !slices.Contains(g.Clients, agent.Product) {
				g.Clients = append(g.Clients, agent.Product)
			}
			perSecond := agent.Requests * d.agents.Multiple / time.Hour.Seconds()
			g.PlannedPerSecond += perSecond
			planned += perSecond
			if r.Basis != mixBasisAverage {
				g.RequestsInHour += agent.Requests / d.agents.weight(name)
			}
		}
	}
	for i := range out {
		slices.Sort(out[i].Clients)
		if out[i].Clients == nil {
			out[i].Clients = []string{}
		}
		if planned > 0 {
			out[i].PlannedShare = out[i].PlannedPerSecond / planned
		}
	}
	return out
}

func runMixAgents(args []string) error {
	fs := newCommandFlagSet("mix-agents", "-week <file> -hour-count <file> -capture <file> [-schedule <file>] -target <n> -registered <n> -rules-version <v> -out <dir> [flags]",
		"Makes the mix of a load set by agents (schema 2) from the week's file, the whole count of one of its hours and the captures of its days, and\n"+
			"writes mix-agents-<day>T<HH>.json. The hour is the peak hour, which the run judges its limits in, or one of the two that the run sends after it:\n"+
			"the hour in which the agents write most and the one in which they search most. The file says by what it was chosen (agents.chosen_by:\n"+
			"database time, writes or searches). The peak hour needs its schedule; the two others are sent at their mean rate and take none:\n"+
			"cluster.sh next -- window NAME --mix <file> --warmup 5m --duration 20m sends such a step on a held copy (cluster.sh -h).\n"+
			"Each route of the hour has the larger of the request counter's number and the hour's log lines, split\n"+
			"by the shares of the log; the two socket routes keep the counter's. The file names each route that takes the log's number (log_used), and the\n"+
			"share of 5xx answers on the two search routes in the hour and on the mean day (search_errors), and the requests that the replay leaves out,\n"+
			"since they go to no address of Dispatch (no_address).\n"+
			"At the multiple M that the file names, and the replay takes no other, the agents' requests come M times (-target / connected agents), the\n"+
			"browsers' ten times and those of a -once client once. A route with no line in the hour takes the shares of that day's capture.\n"+
			"A route judged alone that had no request in the hour takes its mean day / 24, or with -highest-day its highest counted day / 24, and the\n"+
			"judge requires no more than the mean day's rate of it. Each route keeps the hour's db_calls and answer bytes for loadgen judge.\n"+
			fmt.Sprintf("Each read that Dispatch answers in more than one form keeps the shares of its forms (read_forms) in the agents' log lines of the hour, or of its whole\n"+
				"UTC day where the hour has fewer than %d such lines. A browser's line and a -once client's are not counted, and a line that names no form\n"+
				"is of the plain form. Each route names the caller that alone sent more than half of its requests in the hour, by its kind and client (top_caller).", mixFormsHourLines))
	weekPath := fs.String("week", "", "the week's file, mix-week-<first day>-<last day>.json of loadgen mix-week (required)")
	hourPath := fs.String("hour-count", "", "the hour's count, mix-hour-<day>T<HH>.json of loadgen mix-fetch -whole-hour, of the week's peak_hour, most_writes_hour or most_searches_hour (required)")
	target := fs.Int("target", 0, "the connected agents of the run (required)")
	registered := fs.Int("registered", 0, "the sessions of the run that register with the listener, a fixed number that no multiple scales (required)")
	schedulePath := fs.String("schedule", "", "the schedule that shapes the peak hour, schedule-<day>T<HH>.json of loadgen mix-fetch -schedule-hours, whose SHA-256 the file keeps and the replay requires (required for the peak hour, refused for the two others)")
	rules := fs.String("rules-version", "", "the version of the measurement page whose rules this load follows (required)")
	rates := fs.String("rates-version", "", "the later version of the measurement page that gives the measured rates")
	closes := registerMixClosesFlags(fs)
	acceptAbsentOnce := fs.Bool("accept-absent-once", false, "take a -once client that has no request in the hour")
	highestDay := fs.Bool("highest-day", false, "plan each route judged alone that had no request in the hour at its highest counted day / 24, by its requests at this load, in place of its mean day; the file names the day, and the rate that the judge requires stays the mean day's")
	out := fs.String("out", "", "the directory mix-agents-<day>T<HH>.json is written to (required)")
	var captures, once, judged mixChangeFlags
	fs.Var(&captures, "capture", "a capture that -week was made from, mix-<day>.json of loadgen mix-fetch, repeatable: the hour's day is required, and another day gives the shape of a route that day lacks")
	fs.Var(&once, "once", "a client whose requests come once and not scaled, by the product of its user agent, repeatable; the same as mix-week's")
	fs.Var(&judged, "judged-route", fmt.Sprintf("a route judged alone, '<METHOD> <route>', repeatable, beside each route of more than %d requests on the mean day", routeDailyJudged))
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *weekPath == "":
		return errors.New("-week is required: the week's file of loadgen mix-week")
	case *hourPath == "":
		return errors.New("-hour-count is required: the hour's count of loadgen mix-fetch -whole-hour")
	case len(captures) == 0:
		return errors.New("-capture is required: the capture of the hour's day")
	case *target < 1:
		return errors.New("-target is required: the connected agents of the run, 1 or more")
	case *registered < 1 || *registered > *target:
		return fmt.Errorf("-registered is required, from 1 to -target %d, not %d", *target, *registered)
	case *rules == "":
		return errors.New("-rules-version is required: the version of the measurement page whose rules this load follows")
	case *out == "":
		return errors.New("-out is required: the directory the mix is written to")
	}
	in := mixAgentsInput{page: mixAgentsPage{Rules: *rules, Rates: *rates}, target: *target, registered: *registered, once: once, judged: judged, acceptAbsentOnce: *acceptAbsentOnce, highestDay: *highestDay}
	var err error
	if in.closes, err = closes.read(); err != nil {
		return err
	}
	if *schedulePath != "" {
		if in.schedule, err = readMixSchedule(*schedulePath); err != nil {
			return err
		}
	}
	if in.week, in.weekSHA256, err = readMixWeek(*weekPath); err != nil {
		return err
	}
	if in.hour, in.hourSHA256, err = readMixHour(*hourPath); err != nil {
		return err
	}
	for _, path := range captures {
		c := mixCapture{path: path}
		if c.doc, c.sha256, err = readMixCapture("-capture", path); err != nil {
			return err
		}
		in.captures = append(in.captures, c)
	}
	doc, err := deriveMixAgents(in)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	path := filepath.Join(*out, "mix-agents-"+doc.Agents.Hour.Format("2006-01-02T15")+".json")
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	var planned float64
	for _, g := range doc.Agents.Groups {
		planned += g.PlannedPerSecond
	}
	newLogger("mix-agents").Printf("wrote %s (SHA-256 %s): %d routes, %.1f requests a second for %d agents; replay it with -rate-multiple %g -session-multiple %g; the counter and the log differ by more than 1%% on %d routes; the log's number, the larger, is used for %d routes of the hour and %d of the days; %s",
		path, sha256Hex(b), len(doc.Routes), planned, doc.Agents.Target, doc.Agents.Multiple, doc.Agents.Multiple, len(doc.Agents.Differs),
		len(doc.Agents.LogUsed.Hour), len(doc.Agents.LogUsed.Days), doc.Agents.searchErrors())
	newLogger("mix-agents").Print(doc.Agents.Closes.text())
	newLogger("mix-agents").Print(doc.Agents.stepWords(in.week))
	return nil
}

func (a *mixAgents) stepWords(week mixWeek) string {
	words := "the hour was chosen by " + a.ChosenBy
	if a.afterJudgedHour() {
		words += fmt.Sprintf(", for a step after the window of the judged hour from %s, at its mean rate and with no schedule", a.JudgedHour.Format(time.RFC3339))
	}
	var also []string
	for _, other := range week.choices() {
		if other.by != a.ChosenBy && other.hour.Equal(a.Hour) {
			also = append(also, other.by)
		}
	}
	if len(also) > 0 {
		words += fmt.Sprintf("; it is also the hour chosen by %s, so this one mix answers both and no second step is needed", strings.Join(also, " and by "))
	}
	return words
}
