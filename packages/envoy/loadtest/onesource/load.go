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
// one than it was to be, and Besides those that this program does not judge and that did not pass.
type Judged struct {
	Numbers    []Number            `json:"numbers"`
	Errors     []Number            `json:"errors"`
	Middle     map[string]float64  `json:"middle_ms"`
	Unread     []string            `json:"unread,omitempty"`
	Unlike     []string            `json:"unlike,omitempty"`
	Besides    []string            `json:"besides,omitempty"`
	Processors map[string]*float64 `json:"processors"`

	Sent  int64            `json:"sent"`
	Asked map[string]int64 `json:"asked,omitempty"`
}

const (
	sentOfAll    = "load.sent_over_offered"
	errorsOfAll  = "errors.all.5xx_rate"
	everyRoute   = "every route"
	errorShare   = "5xx_rate"
	passedByName = "pass"
	inSeconds    = 1000
)

var (
	familyMeasure    = regexp.MustCompile(`\Afamily\.([a-z0-9_-]+)\.(read|write)\.(p50|p95|p99|5xx_rate)\z`)
	routeMeasure     = regexp.MustCompile(`\Aroute\.((?:GET|POST|PUT|PATCH|DELETE) /[A-Za-z0-9/_{}.:-]*)\.(p50|p95|p99|5xx_rate)\z`)
	entryMeasure     = regexp.MustCompile(`\Areplay\.((?:GET|POST|PUT|PATCH|DELETE) /[A-Za-z0-9/_{}.:-]*)(?:[? ].*)?\.answered\z`)
	plainMeasure     = regexp.MustCompile(`\A[a-z0-9_]+(\.[a-z0-9_]+)*`)
	processorMeasure = map[string]string{"db.cpu.p95_1m": "p95", "db.cpu.max_1m": "max"}
	passes           = []string{passedByName, "pass, not yet explained: lighter than production", "accepted_exception"}
	ofTheLoad        = []string{sentOfAll, "load.share", "load.one_project"}
	gaveAVerdict     = []int{1, 2}
)

func (j *Judged) kind(name, which string, value, limit *float64, unit string, gated bool) error {
	said := which + " of " + name
	switch {
	case which == "p50":
		if value != nil && unit == "s" {
			j.Middle[name] = *value * inSeconds
		}
	case !gated:
	case value == nil:
		if which != errorShare {
			j.Unread = append(j.Unread, said)
		}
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
	if !slices.ContainsFunc(j.Errors, func(one Number) bool { return one.Subject == everyRoute }) {
		return Refuse("the judge gives no share of the errors of all routes")
	}
	if j.Sent == 0 {
		return Refuse("the judge does not say how many requests the load sent")
	}
	return nil
}

// FamilyName is how the hours name a family of routes, of which kind is read or write.
func FamilyName(family, kind string) string { return "the routes of " + family + ", " + kind }

// ReadJudged reads the report of loadgen judge. Judged are each family of routes, and alone each route
// that more than a thousand requests a day ask for: route_daily of the report holds no other one.
func ReadJudged(raw []byte) (Judged, error) {
	var report struct {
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
		Daily map[string]int64 `json:"route_daily"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return Judged{}, Fail("the report of the judge", err)
	}
	judged := Judged{Processors: map[string]*float64{}, Middle: map[string]float64{}, Asked: map[string]int64{}}
	sent := false
	for _, m := range report.Measures {
		sent = sent || m.ID == sentOfAll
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
		if found := routeMeasure.FindStringSubmatch(m.ID); found != nil && report.Daily[found[1]] > 0 {
			if err := judged.kind(found[1], found[2], m.Value, m.Limit, m.Unit, m.Gated); err != nil {
				return Judged{}, err
			}
			continue
		}
		if found := entryMeasure.FindStringSubmatch(m.ID); found != nil && m.Value != nil {
			judged.Asked[found[1]] += int64(*m.Value)
			continue
		}
		if m.ID == errorsOfAll && m.Value != nil && m.Limit != nil {
			judged.Errors, judged.Sent = append(judged.Errors, shareOfErrors(everyRoute, *m.Value, *m.Limit)), m.Basis.Total
			continue
		}
		if slices.Contains(passes, m.State) || !m.Gated && !slices.Contains(ofTheLoad, m.ID) {
			continue
		}
		name := plainMeasure.FindString(m.ID)
		if strings.HasPrefix(m.ID, "load.") {
			judged.Unlike = append(judged.Unlike, name)
		} else if !strings.HasPrefix(m.ID, "route.") {
			judged.Besides = append(judged.Besides, name)
		}
	}
	if !sent {
		judged.Unlike = append(judged.Unlike, sentOfAll)
	}
	return judged, judged.whole()
}

const unlikeLoad Word = "the load was not the one that was ordered"

// With adds the families and the routes to an hour that measured the lists.
func (h *Hour) With(log *Log, judged Judged, family func(method, path string) Route) {
	h.Numbers, h.Unread, h.Errors = append(judged.Numbers, h.Numbers...), append(h.Unread, judged.Unread...), judged.Errors
	h.Sent, h.Asked, h.Families = judged.Sent, judged.Asked, map[string]string{}
	for name := range judged.Asked {
		if method, path, two := strings.Cut(name, " "); two && family != nil {
			h.Families[name] = family(method, path).Family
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
