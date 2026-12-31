package onesource

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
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

// Judged is what loadgen judge says of one hour.
type Judged struct {
	Numbers    []Number            `json:"numbers"`
	Unread     []string            `json:"unread,omitempty"`
	Processors map[string]*float64 `json:"processors"`
}

var (
	familyMeasure    = regexp.MustCompile(`\Afamily\.([a-z0-9_-]+)\.(read|write)\.(p95|p99)\z`)
	processorMeasure = map[string]string{"db.cpu.p95_1m": "p95", "db.cpu.max_1m": "max"}
)

// FamilyName is how the hours name a family of routes, of which kind is read or write.
func FamilyName(family, kind string) string { return "the routes of " + family + ", " + kind }

// ReadJudged reads the report of loadgen judge.
func ReadJudged(raw []byte) (Judged, error) {
	var report struct {
		Measures []struct {
			ID    string   `json:"id"`
			Value *float64 `json:"value"`
			Unit  string   `json:"unit"`
			Limit *float64 `json:"limit"`
			Gated bool     `json:"gated"`
		} `json:"measures"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return Judged{}, Fail("the report of the judge", err)
	}
	judged := Judged{Processors: map[string]*float64{}}
	for _, m := range report.Measures {
		if which, known := processorMeasure[m.ID]; known {
			judged.Processors[which] = m.Value
		}
		found := familyMeasure.FindStringSubmatch(m.ID)
		if found == nil || !m.Gated {
			continue
		}
		family := FamilyName(found[1], found[2])
		name := found[3] + " of " + family
		if m.Value == nil {
			judged.Unread = append(judged.Unread, name)
			continue
		}
		if m.Unit != "s" || m.Limit == nil {
			return Judged{}, Refuse("the judge gives a family another unit, or no limit")
		}
		const inSeconds = 1000
		judged.Numbers = append(judged.Numbers, Number{Name: name, Subject: family, Limit: *m.Limit * inSeconds, Value: *m.Value * inSeconds})
	}
	if len(judged.Numbers) == 0 {
		return Judged{}, Refuse("the judge gives no number of a family")
	}
	return judged, nil
}

// With adds the families to an hour that measured the lists. The statements of a family are those
// of its lists and writes, by which a first hour that is too long can be explained.
func (h *Hour) With(log *Log, judged Judged) {
	h.Numbers, h.Unread = append(judged.Numbers, h.Numbers...), append(h.Unread, judged.Unread...)
	for _, n := range judged.Numbers {
		for subject, family := range h.Families {
			if family != n.Subject {
				continue
			}
			for id, statement := range h.Statements[subject] {
				if h.Statements[family] == nil {
					h.Statements[family] = map[string]Statement{}
				}
				h.Statements[family][id] = statement
			}
		}
	}
	for _, name := range judged.Unread {
		log.Say("the judge has no number for a family in this hour", Name("number", Word(name)))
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
// {warm}, {hour}, {dir} and {clone} stand for those of the hour.
type Commands struct {
	Load        []string   `json:"load"`
	Window      string     `json:"window"`
	Judge       [][]string `json:"judge"`
	Report      string     `json:"report"`
	Environment []string   `json:"environment"`

	Dir   string        `json:"-"`
	Clone string        `json:"-"`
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
	c.fill = strings.NewReplacer("{name}", name, "{server}", base, "{warm}", warm.String(), "{hour}", long.String(), "{dir}", c.Dir, "{clone}", c.Clone)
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

func (c *Commands) wait(ctx context.Context, process *Process) error {
	err := process.Wait(ctx)
	if err != nil && ctx.Err() == nil {
		c.Log.Say("a command of the load ended with an error", Name("command", process.name), Failure("why", err))
		return nil
	}
	return err
}

// Finish waits for the load, runs the judge and reads its report.
func (c *Commands) Finish(ctx context.Context) (Judged, error) {
	if err := c.wait(ctx, c.process); err != nil {
		return Judged{}, err
	}
	for _, args := range c.Judge {
		process, err := c.start("judge", args)
		if err != nil {
			return Judged{}, err
		}
		if err := c.wait(ctx, process); err != nil {
			return Judged{}, err
		}
	}
	raw, err := os.ReadFile(c.fill.Replace(c.Report))
	if err != nil {
		return Judged{}, Fail("the report of the judge", err)
	}
	return ReadJudged(raw)
}
