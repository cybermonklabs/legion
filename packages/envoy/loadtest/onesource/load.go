package onesource

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Load is what others do to the servers for an hour.
type Load interface {
	Start(ctx context.Context, name, base string, warm, long time.Duration) (Window, <-chan error, error)
	Finish(ctx context.Context) (Judged, error)
}

// Window is the hour in which a load is judged. Its warm-up comes before.
type Window struct {
	From time.Time `json:"window_start"`
	To   time.Time `json:"window_end"`
}

// Judged is what loadgen judge says of one hour. Unlike are the measures by which the load was another
// one than it was to be, Light those by which it was less than that of R1 where nobody asked for that,
// and Besides those that this program does not judge and that did not pass. LeftOut are the routes that
// the load does not send and that so few requests ask for that the judge gives them no verdict.
type Judged struct {
	Window     Window              `json:"window"`
	Commit     string              `json:"commit,omitempty"`
	Digest     string              `json:"digest,omitempty"`
	Numbers    []Number            `json:"numbers"`
	Ungated    []Ungated           `json:"ungated,omitempty"`
	Errors     []Number            `json:"errors"`
	Failures   map[string]int64    `json:"failures,omitempty"`
	Middle     map[string]float64  `json:"middle_ms"`
	Unread     []string            `json:"unread,omitempty"`
	Unlike     []string            `json:"unlike,omitempty"`
	Light      []string            `json:"light,omitempty"`
	LeftOut    []string            `json:"left_out,omitempty"`
	Besides    []string            `json:"besides,omitempty"`
	Processors map[string]*float64 `json:"processors"`

	Sent  int64            `json:"sent"`
	Asked map[string]int64 `json:"asked,omitempty"`
}

func (u Ungated) unasked() bool { return u.Why == noRequest || u.Why == notInLoad }

// Ungated is a p95 or a p99 that the judge does not hold to its limit, with the word for it. It has a
// value only where the hour held requests of it.
type Ungated struct {
	Name    string   `json:"name"`
	Subject string   `json:"subject"`
	Limit   float64  `json:"limit,omitempty"`
	Value   *float64 `json:"value,omitempty"`
	Why     Word     `json:"why"`
}

const (
	noRequest Word = "the hour held no request of it"
	byStandIn Word = "a part of the load that stands in for another service can have made it"
	noLimit   Word = "the judge gives it no limit"
	notInLoad Word = "the load leaves out every route of it"
)

const (
	sentOfAll    = "load.sent_over_offered"
	shareOfAll   = "load.share"
	liveSessions = "load.live_sessions"
	ofThePlan    = "load.plan"
	onlyReported = "load.socket_opens."
	errorsOfAll  = "errors.all.5xx_rate"
	everyRoute   = "every route"
	errorShare   = "5xx_rate"
	passedByName = "pass"
	inSeconds    = 1000
)

var (
	familyMeasure    = regexp.MustCompile(`\Afamily\.([a-z0-9_-]+)\.(read|write)\.(p50|p95|p99|5xx_rate)\z`)
	routeMeasure     = regexp.MustCompile(`\Aroute\.((?:GET|POST|PUT|PATCH|DELETE) /[A-Za-z0-9/_{}.:-]*)\.(p50|p95|p99|5xx_rate)\z`)
	ofOneOfThem      = regexp.MustCompile(`\A(?:family|route)\..*\.(?:p50|p95|p99|5xx_rate)\z`)
	entryMeasure     = regexp.MustCompile(`\Areplay\.((?:GET|POST|PUT|PATCH|DELETE) /[A-Za-z0-9/_{}.:-]*)(?:[? ].*)?\.answered\z`)
	loadedMeasure    = regexp.MustCompile(`\Aload\.route\.((?:GET|POST|PUT|PATCH|DELETE) /[A-Za-z0-9/_{}.:-]*)\z`)
	plainMeasure     = regexp.MustCompile(`\A[a-z0-9_]+(\.[a-z0-9_]+)*`)
	processorMeasure = map[string]string{"db.cpu.p95_1m": "p95", "db.cpu.max_1m": "max"}
	passes           = []string{passedByName, "pass, not yet explained: lighter than production", "accepted_exception"}
	ofTheLoad        = []string{sentOfAll, "load.one_project"}
	unmeasuredByName = "unmeasured"
	gaveAVerdict     = []int{1, 2}
)

func (j *Judged) kind(name, which string, value, limit *float64, unit string, gated bool) error {
	said := which + " of " + name
	switch {
	case which == "p50":
		if value != nil && unit == "s" {
			j.Middle[name] = *value * inSeconds
		}
	case which == errorShare && value == nil:
	case which != errorShare && !gated:
		one := Ungated{Name: said, Subject: name, Why: noRequest}
		if limit != nil {
			one.Limit = *limit * inSeconds
		}
		if value != nil {
			if unit != "s" {
				return Refuse("the judge gives a family or a route another unit, or no limit")
			}
			one.Value, one.Why = new(*value*inSeconds), byStandIn
			if limit == nil {
				one.Why = noLimit
			}
		}
		j.Ungated = append(j.Ungated, one)
	case value == nil:
		j.Unread = append(j.Unread, said)
	case limit == nil || unit != map[bool]string{true: "ratio", false: "s"}[which == errorShare]:
		return Refuse("the judge gives a family or a route another unit, or no limit")
	case which == errorShare:
		j.Errors = append(j.Errors, shareOfErrors(name, *value, *limit))
	default:
		j.Numbers = append(j.Numbers, Number{Name: said, Subject: name, Limit: *limit * inSeconds, Value: *value * inSeconds})
	}
	return nil
}

func shareOfErrors(of string, value, limit float64) Number {
	return Number{Name: "the share of answers 5xx of " + of, Subject: of, Limit: limit, Value: value}
}

func (j *Judged) whole() error {
	if len(j.Numbers) == 0 {
		return Refuse("the judge gives no number of a family")
	}
	for _, n := range j.Numbers {
		if !slices.ContainsFunc(j.Errors, func(one Number) bool { return one.Subject == n.Subject }) {
			return Refuse("the judge gives the times of a family or a route and no share of its errors")
		}
	}
	if j.Sent == 0 {
		return Refuse("the judge gives no share of the errors of all routes, or not of how many requests")
	}
	return nil
}

// FamilyName is how the hours name a family of routes, of which kind is read or write.
func FamilyName(family, kind string) string { return "the routes of " + family + ", " + kind }

// ReadJudged reads the report of loadgen judge. Judged are each family of routes of the mix, and alone
// each route that more than a thousand requests a day ask for: the report has a line of no other route.
// A number that the judge does not hold to its limit stands in Ungated, so that none is lost.
func ReadJudged(raw []byte) (Judged, error) {
	var report struct {
		Run struct {
			Commit string `json:"server_commit"`
			Digest string `json:"server_image_digest"`
			Window struct {
				From time.Time `json:"from"`
				To   time.Time `json:"to"`
			} `json:"window"`
		} `json:"run"`
		Minutes []struct {
			FiveXX  int64 `json:"5xx"`
			Resets  int64 `json:"resets"`
			Aborted int64 `json:"aborted"`
		} `json:"minutes"`
		Refusals struct {
			Entries []struct {
				Codes map[string]int64 `json:"codes"`
			} `json:"entries"`
		} `json:"refusals"`
		Measures []struct {
			ID    string   `json:"id"`
			Value *float64 `json:"value"`
			Unit  string   `json:"unit"`
			Limit *float64 `json:"limit"`
			Gated bool     `json:"gated"`
			State string   `json:"state"`
			Basis struct {
				Total int64 `json:"total"`
			} `json:"basis"`
		} `json:"measures"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return Judged{}, Fail("the report of the judge", err)
	}
	judged := Judged{
		Processors: map[string]*float64{}, Middle: map[string]float64{}, Asked: map[string]int64{}, Failures: map[string]int64{},
		Window: Window{From: report.Run.Window.From, To: report.Run.Window.To}, Commit: report.Run.Commit, Digest: report.Run.Digest,
	}
	for _, minute := range report.Minutes {
		judged.Failures["5xx"] += minute.FiveXX
		judged.Failures["resets"] += minute.Resets
		judged.Failures["aborted"] += minute.Aborted
	}
	for _, entry := range report.Refusals.Entries {
		for code, many := range entry.Codes {
			if refusalCode.MatchString(code) {
				judged.Failures[code] += many
			}
		}
	}
	maps.DeleteFunc(judged.Failures, func(_ string, many int64) bool { return many == 0 })
	named := map[string]bool{}
	for _, m := range report.Measures {
		named[m.ID] = true
		if which, known := processorMeasure[m.ID]; known {
			judged.Processors[which] = m.Value
			continue
		}
		if found := familyMeasure.FindStringSubmatch(m.ID); found != nil {
			if err := judged.kind(FamilyName(found[1], found[2]), found[3], m.Value, m.Limit, m.Unit, m.Gated); err != nil {
				return Judged{}, err
			}
			continue
		}
		if found := routeMeasure.FindStringSubmatch(m.ID); found != nil {
			if err := judged.kind(found[1], found[2], m.Value, m.Limit, m.Unit, m.Gated); err != nil {
				return Judged{}, err
			}
			continue
		}
		if ofOneOfThem.MatchString(m.ID) {
			return Judged{}, Refuse("the judge names a family or a route in another form than this program reads")
		}
		if found := entryMeasure.FindStringSubmatch(m.ID); found != nil && m.Value != nil {
			judged.Asked[found[1]] += int64(*m.Value)
			continue
		}
		if m.ID == errorsOfAll && m.Value != nil && m.Limit != nil {
			judged.Errors, judged.Sent = append(judged.Errors, shareOfErrors(everyRoute, *m.Value, *m.Limit)), m.Basis.Total
			continue
		}
		if slices.Contains(passes, m.State) {
			continue
		}
		if found := loadedMeasure.FindStringSubmatch(m.ID); found != nil && !m.Gated && m.State == unmeasuredByName {
			judged.LeftOut = append(judged.LeftOut, found[1])
			continue
		}
		name, ofLoad := plainMeasure.FindString(m.ID), strings.HasPrefix(m.ID, "load.")
		switch {
		case m.ID == shareOfAll:
			judged.Light = append(judged.Light, name)
		case ofLoad && (m.Gated || slices.Contains(ofTheLoad, m.ID)):
			judged.Unlike = append(judged.Unlike, name)
		case ofLoad && !strings.HasPrefix(m.ID, onlyReported):
			judged.Light = append(judged.Light, name)
		case m.Gated:
			judged.Besides = append(judged.Besides, name)
		}
	}
	if !named[sentOfAll] {
		judged.Unlike = append(judged.Unlike, sentOfAll)
	}
	for _, name := range []string{liveSessions, ofThePlan} {
		if !named[name] {
			judged.Light = append(judged.Light, name)
		}
	}
	return judged, judged.whole()
}

const (
	unlikeLoad   Word = "the load was not the one that was ordered"
	anotherHour  Word = "the judge's report is that of another hour"
	anotherBuild Word = "the judge's report is that of another build"
)

const windowWithin = time.Second

func (w Window) is(other Window) bool {
	return w.From.Sub(other.From).Abs() <= windowWithin && w.To.Sub(other.To).Abs() <= windowWithin
}

// With adds the families and the routes to an hour that measured the lists.
func (h *Hour) With(log *Log, judged Judged, family func(method, path string) Route) {
	h.Numbers, h.Unread, h.Errors = append(judged.Numbers, h.Numbers...), append(h.Unread, judged.Unread...), judged.Errors
	h.Sent, h.Asked, h.Families = judged.Sent, judged.Asked, map[string]string{}
	h.Ungated, h.Failures, h.Light, h.LeftOut = judged.Ungated, judged.Failures, judged.Light, judged.LeftOut
	if len(judged.Numbers) > 0 && !judged.Window.is(Window{From: h.From, To: h.To}) {
		log.Say(anotherHour, At("from", judged.Window.From), At("to", judged.Window.To), At("the_hour_from", h.From), At("the_hour_to", h.To))
		h.Broken = cmp.Or(h.Broken, string(anotherHour))
	}
	for name := range judged.Asked {
		if method, path, two := strings.Cut(name, " "); two && family != nil {
			h.Families[name] = family(method, path).Family
		}
	}
	for _, name := range judged.LeftOut {
		log.Say("the load leaves this route out", Name("route", Word(name)))
		if method, path, two := strings.Cut(name, " "); two && family != nil {
			h.unheard(family(method, path).Family)
		}
	}
	if h.Middle == nil {
		h.Middle = map[string]float64{}
	}
	maps.Copy(h.Middle, judged.Middle)
	for _, name := range judged.Unlike {
		log.Say("the load was not the one that was ordered", Name("measure", Word(name)))
		h.Broken = cmp.Or(h.Broken, string(unlikeLoad))
	}
	for _, name := range judged.Light {
		log.Say("the load was less than that of R1, or nobody knows it", Name("measure", Word(name)))
	}
	for _, one := range h.Ungated {
		log.Say("the judge does not hold this number to its limit", Name("number", Word(one.Name)), Name("why", one.Why))
	}
	for _, name := range judged.Besides {
		log.Say("the judge lets a measure fail that this program does not judge", Name("measure", Word(name)))
	}
	for _, n := range judged.Errors {
		if n.Missed() {
			log.Say("the share of errors is over its limit in this hour", Name("number", Word(n.Name)), Count("value", n.Value), Count("limit", n.Limit))
		}
	}
	for _, name := range judged.Unread {
		log.Say("the judge has no number for a family or a route in this hour", Name("number", Word(name)))
	}
	for _, which := range []string{"p95", "max"} {
		if share := judged.Processors[which]; share != nil {
			log.Say("the database's processors in this hour", Name("of_the_minutes", Word(which)), Count("share", *share))
		} else {
			log.Say("nobody read the database's processors in this hour", Name("of_the_minutes", Word(which)))
		}
	}
}

func (h *Hour) unheard(subject string) {
	all := slices.Clone(h.Unread)
	for _, n := range h.Numbers {
		all = append(all, n.Name)
	}
	for _, one := range h.Ungated {
		all = append(all, one.Name)
	}
	for _, which := range []string{"p95", "p99"} {
		if name := which + " of " + subject; subject != "" && !slices.ContainsFunc(all, func(one string) bool { return strings.HasSuffix(one, " of "+subject) }) {
			h.Ungated = append(h.Ungated, Ungated{Name: name, Subject: subject, Why: notInLoad})
		}
	}
}

// Nobody is a load that sends nothing, for a trial of the program itself.
type Nobody struct{ Now func() time.Time }

// Start gives an hour after the warm-up.
func (n Nobody) Start(_ context.Context, _, _ string, warm, long time.Duration) (Window, <-chan error, error) {
	from := n.Now().Add(warm)
	return Window{From: from, To: from.Add(long)}, nil, nil
}

const everyFamily = "the times of each family of routes"

// Finish has no numbers, so nothing says that the routes keep their limits.
func (Nobody) Finish(context.Context) (Judged, error) {
	return Judged{Unread: []string{everyFamily}}, nil
}

// Commands is a load that other programs make. In each argument and each path, {name}, {server},
// {warm}, {hour}, {dir}, {clone} and {copy} stand for those of the hour.
type Commands struct {
	Load        []string   `json:"load"`
	Window      string     `json:"window"`
	Judge       [][]string `json:"judge"`
	Report      string     `json:"report"`
	Environment []string   `json:"environment"`

	Dir   string        `json:"-"`
	Clone string        `json:"-"`
	Copy  string        `json:"-"`
	Log   *Log          `json:"-"`
	Ready time.Duration `json:"-"`

	fill    *strings.Replacer
	name    Word
	process *Process
}

func (c *Commands) filled(args []string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = c.fill.Replace(arg)
	}
	return out
}

func (c *Commands) start(what Word, args []string) (*Process, error) {
	filled := c.filled(args)
	return Start(what+"-"+c.name, c.Dir, filled[0], c.Environment, filled[1:]...)
}

// Start starts the command and waits until it has written its hour.
func (c *Commands) Start(ctx context.Context, name, base string, warm, long time.Duration) (Window, <-chan error, error) {
	c.name = Word(name)
	c.fill = strings.NewReplacer("{name}", name, "{server}", base, "{warm}", warm.String(), "{hour}", long.String(), "{dir}", c.Dir, "{clone}", c.Clone, "{copy}", c.Copy)
	var err error
	if c.process, err = c.start("load", c.Load); err != nil {
		return Window{}, nil, err
	}
	var window Window
	var unread error
	waited := c.process.Until(ctx, c.Ready, func(context.Context) bool {
		window, unread = readWindow(c.fill.Replace(c.Window))
		return unread != nil || !window.From.IsZero()
	})
	if err := errors.Join(waited, unread); err != nil {
		return Window{}, nil, errors.Join(err, c.process.Stop())
	}
	ended := make(chan error, 1)
	go func() {
		<-c.process.over
		if time.Now().Before(window.To) {
			ended <- errors.Join(c.process.end, Refuse("the command of the load ended"))
		}
	}()
	return window, ended, nil
}

func readWindow(path string) (window Window, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !json.Valid(raw) {
		return Window{}, nil
	}
	if err != nil {
		return Window{}, Fail("the hour of the load", err)
	}
	if err := json.Unmarshal(raw, &window); err != nil {
		return Window{}, Fail("the hour of the load", err)
	}
	return window, nil
}

func verdictIn(err error) bool {
	var exit *exec.ExitError
	return err == nil || errors.As(err, &exit) && slices.Contains(gaveAVerdict, exit.ExitCode())
}

// Finish waits for the load, runs the judge and reads its report. The last command of the judge may
// end with the exit status of a missed limit.
func (c *Commands) Finish(ctx context.Context) (Judged, error) {
	if err := c.process.Wait(ctx); err != nil {
		return Judged{}, Fail("the command of the load", err)
	}
	for i, args := range c.Judge {
		process, err := c.start("judge", args)
		if err != nil {
			return Judged{}, err
		}
		if err := process.Wait(ctx); err != nil && (i < len(c.Judge)-1 || !verdictIn(err)) {
			return Judged{}, Fail("the judge", err)
		}
	}
	raw, err := os.ReadFile(c.fill.Replace(c.Report))
	if err != nil {
		return Judged{}, Fail("the report of the judge", err)
	}
	return ReadJudged(raw)
}
