package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"time"
)

const (
	mixCloseSuffix   = " close"
	mixClosesGiven   = "given"
	mixClosesCounted = "counted"
	mixDoneStatus    = "done"
	mixCloseRoutes   = mixBoardMoveRoute + " and PUT /api/v2/issues/{key}/state"
)

const (
	mixClosesFlag       = "closes"
	mixCloseShareFlag   = "close-share"
	mixClosesGitHubFlag = "closes-github-share"
)

var mixCloseFields = map[mixKey]string{
	{"PATCH", "/api/v1/issues/{key}"}:     "status",
	{"PUT", "/api/v2/issues/{key}/state"}: "state",
}

const mixClosesSQL = `with span as (
  select date_trunc('hour', now(), 'UTC') as until
), closes as (
  select date_trunc('hour', e.created_at, 'UTC') as hour, count(*) as closes
  from public.events e cross join span
  where e.type = '` + evIssueClosed + `' and e.created_at >= span.until - interval '504 hours' and e.created_at < span.until
  group by 1
)
select jsonb_build_object('from', until - interval '504 hours', 'to', until, 'hours',
  coalesce((select jsonb_agg(jsonb_build_object('hour', hour, 'closes', closes) order by hour) from closes), '[]'))
from span`

type mixClosesFile struct {
	From  time.Time       `json:"from"`
	To    time.Time       `json:"to"`
	Hours []mixClosesHour `json:"hours"`
}

type mixClosesHour struct {
	Hour   time.Time `json:"hour"`
	Closes int64     `json:"closes"`
}

func readMixClosesFile(path string) (*mixClosesFile, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("-%s: %w", mixClosesFlag, err)
	}
	var f mixClosesFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, "", fmt.Errorf("-%s %s is not what the statement of mix-agents -h prints: %w", mixClosesFlag, path, err)
	}
	whole := func(at time.Time) bool { return at.Equal(at.Truncate(time.Hour)) }
	if f.From.IsZero() || !f.From.Before(f.To) || !whole(f.From) || !whole(f.To) || f.Hours == nil {
		return nil, "", fmt.Errorf("-%s %s names no span of whole hours (from %s, to %s) with its hours", mixClosesFlag, path, f.From.Format(time.RFC3339), f.To.Format(time.RFC3339))
	}
	seen := map[time.Time]bool{}
	for _, h := range f.Hours {
		at := h.Hour.UTC()
		if !whole(at) || at.Before(f.From) || !at.Before(f.To) || h.Closes < 0 || seen[at] {
			return nil, "", fmt.Errorf("-%s %s: %d closes in the hour %s are not one count of a whole hour of its span", mixClosesFlag, path, h.Closes, at.Format(time.RFC3339))
		}
		seen[at] = true
	}
	return &f, sha256Hex(b), nil
}

func (f *mixClosesFile) between(from, to time.Time) (float64, error) {
	if from.Before(f.From) || to.After(f.To) {
		return 0, fmt.Errorf("-%s holds the closes from %s to %s, and the mix needs those from %s to %s; run its statement again", mixClosesFlag,
			f.From.UTC().Format(time.RFC3339), f.To.UTC().Format(time.RFC3339), from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}
	var n int64
	for _, h := range f.Hours {
		if !h.Hour.Before(from) && h.Hour.Before(to) {
			n += h.Closes
		}
	}
	return float64(n), nil
}

type mixClosesFlags struct {
	path          *string
	share, github *float64
	fs            *flag.FlagSet
}

func registerMixClosesFlags(fs *flag.FlagSet) *mixClosesFlags {
	return &mixClosesFlags{fs: fs,
		path: fs.String(mixClosesFlag, "", "the closes of issues in each hour, which give the share of the requests of "+mixBoardMoveRoute+" that close an issue: the larger of the share in the hour that is sent and the share over the counted days. "+
			"The file is the one JSON value that this statement gives on production's database, read only (psql -XAt):\n"+mixClosesSQL+"\nThis or -"+mixCloseShareFlag+" is required"),
		share:  fs.Float64(mixCloseShareFlag, 0, "in place of -"+mixClosesFlag+", for a rehearsal: the share of those requests that close an issue, from 0 to 1. A run at 0 sends no close, and passes no load"),
		github: fs.Float64(mixClosesGitHubFlag, 0, "the share of production's closes whose request line has github_calls over 0, from 0 to 1, which the report gives beside the run's; without it the report says that it is not known"),
	}
}

type mixClosesInput struct {
	given  *float64
	file   *mixClosesFile
	sha256 string
	github *float64
}

func (f *mixClosesFlags) read() (mixClosesInput, error) {
	var in mixClosesInput
	f.fs.Visit(func(set *flag.Flag) {
		switch set.Name {
		case mixCloseShareFlag:
			in.given = f.share
		case mixClosesGitHubFlag:
			in.github = f.github
		}
	})
	for _, share := range []struct {
		name  string
		value *float64
	}{{mixCloseShareFlag, in.given}, {mixClosesGitHubFlag, in.github}} {
		if share.value != nil && !mixIsShare(*share.value) {
			return in, fmt.Errorf("-%s must be from 0 to 1, not %g", share.name, *share.value)
		}
	}
	switch {
	case *f.path != "" && in.given != nil:
		return in, fmt.Errorf("-%s and -%s both give the share of the closes; give one of them", mixClosesFlag, mixCloseShareFlag)
	case *f.path == "" && in.given == nil:
		return in, fmt.Errorf("-%s or -%s is required: the share of the requests of %s that close an issue; -%s 0 says that the run sends no close", mixClosesFlag, mixCloseShareFlag, mixBoardMoveRoute, mixCloseShareFlag)
	case *f.path == "":
		return in, nil
	}
	var err error
	in.file, in.sha256, err = readMixClosesFile(*f.path)
	return in, err
}

func mixIsShare(f float64) bool { return finite(f) && f >= 0 && f <= 1 }

type mixCloses struct {
	Share       float64        `json:"share"`
	Source      string         `json:"source"`
	SHA256      string         `json:"sha256,omitempty"`
	Hour        *mixCloseCount `json:"hour,omitempty"`
	Days        *mixCloseCount `json:"days,omitempty"`
	GitHubShare *float64       `json:"github_share,omitempty"`
}

type mixCloseCount struct {
	Closes   float64 `json:"closes"`
	Requests float64 `json:"requests"`
	Share    float64 `json:"share"`
}

func (c *mixCloses) check() error {
	switch {
	case c == nil:
		return fmt.Errorf("the block agents names no closes, so the file does not say how many of the requests of %s close an issue; make it again with loadgen mix-agents -%s or -%s", mixBoardMoveRoute, mixClosesFlag, mixCloseShareFlag)
	case !mixIsShare(c.Share):
		return fmt.Errorf("agents.closes.share %g is not from 0 to 1", c.Share)
	case c.Source != mixClosesGiven && (c.Source != mixClosesCounted || c.Hour == nil || c.Days == nil):
		return fmt.Errorf("agents.closes.source %q is not %s, or %s with the counts of the hour and of the days", c.Source, mixClosesGiven, mixClosesCounted)
	}
	return nil
}

func (c *mixCloses) text() string {
	if c.Source == mixClosesGiven {
		return fmt.Sprintf("%.4g%% of the requests that change an issue close it, the share that -%s gave", 100*c.Share, mixCloseShareFlag)
	}
	return fmt.Sprintf("%.4g%% of the requests that change an issue close it: the larger of %.4g%% in the hour that is sent (%.0f closes of %.0f requests) and %.4g%% over the counted days (%.0f of %.0f)",
		100*c.Share, 100*c.Hour.Share, c.Hour.Closes, c.Hour.Requests, 100*c.Days.Share, c.Days.Closes, c.Days.Requests)
}

func (d *mixDerivation) closes(in mixClosesInput, routes []mixRoute) (*mixCloses, error) {
	hour := d.agents.Hour.UTC()
	out := &mixCloses{Source: mixClosesGiven, GitHubShare: in.github}
	switch {
	case in.given != nil:
		out.Share = *in.given
	case in.file == nil:
		return nil, errors.New("the mix was given no share of closes")
	default:
		out.Source, out.SHA256, out.Hour, out.Days = mixClosesCounted, in.sha256, &mixCloseCount{}, &mixCloseCount{}
		var err error
		if out.Hour.Closes, err = in.file.between(hour, hour.Add(time.Hour)); err != nil {
			return nil, err
		}
		days := 0.0
		for _, day := range d.agents.Days {
			if !day.Counted {
				continue
			}
			closes, err := in.file.between(day.Day, day.Day.Add(mixDay))
			if err != nil {
				return nil, err
			}
			days++
			out.Days.Closes += closes
		}
		for key := range mixCloseFields {
			out.Hour.Requests += d.requests(key)
			out.Days.Requests += days * d.week[key].MeanDay.Requests
		}
		for _, count := range []struct {
			of string
			*mixCloseCount
		}{{"the hour that is sent", out.Hour}, {"the counted days", out.Days}} {
			if count.Closes > count.Requests {
				return nil, fmt.Errorf("-%s has %.0f closes in %s, and the week's file %.0f requests of %s, so the two do not belong together", mixClosesFlag, count.Closes, count.of, count.Requests, mixCloseRoutes)
			}
			if count.Requests > 0 {
				count.Share = count.Closes / count.Requests
			}
		}
		out.Share = max(out.Hour.Share, out.Days.Share)
	}
	sent := slices.ContainsFunc(routes, func(r mixRoute) bool {
		return mixCloseFields[mixKey{r.Method, r.Route}] != "" && r.RequestsPerHour[hour.Hour()] > 0
	})
	if out.Share > 0 && !sent {
		return nil, fmt.Errorf("the closes are %.4g%% of the requests of %s, and the hour from %s has none of them", 100*out.Share, mixCloseRoutes, hour.Format(time.RFC3339))
	}
	return out, nil
}

func (s *mixSetup) closeShare() float64 {
	if s.doc.Agents == nil || s.doc.Agents.Closes == nil {
		return 0
	}
	return s.doc.Agents.Closes.Share
}

func (s *mixSetup) planCloses() {
	share := s.closeShare()
	if share == 0 {
		return
	}
	for _, e := range slices.Clone(s.entries) {
		if e.oneProject || mixCloseFields[mixKey{e.Method, e.Route}] == "" {
			continue
		}
		var all, named float64
		for kind, rate := range e.rates {
			all += rate
			if kind != mixAnonymousKind {
				named += rate
			}
		}
		if named <= 0 {
			continue
		}
		part := min(1, share*all/named)
		c := &mixEntry{Name: e.Name + mixCloseSuffix, Method: e.Method, Route: e.Route, Query: e.Query, Family: e.Family, Kind: e.Kind,
			rates: map[string]float64{}, callerDays: map[string]float64{}, callerHours: map[string]mixHours{}, source: e.source, closes: true}
		for kind, rate := range e.rates {
			if kind == mixAnonymousKind {
				continue
			}
			c.rates[kind], e.rates[kind] = rate*part, rate*(1-part)
			day := e.callerDays[kind]
			c.callerDays[kind], e.callerDays[kind] = day*part, day*(1-part)
			c.perDay, e.perDay = c.perDay+day*part, e.perDay-day*part
			hours, rest := mixHours{}, e.callerHours[kind]
			for h, n := range rest {
				hours[h], rest[h] = n*part, n*(1-part)
				c.perHour[h], e.perHour[h] = c.perHour[h]+n*part, e.perHour[h]-n*part
			}
			c.callerHours[kind], e.callerHours[kind] = hours, rest
		}
		s.entries = append(s.entries, c)
	}
}

func (s *mixSetup) closeEntries() []*mixEntry {
	return slices.DeleteFunc(slices.Clone(s.entries), func(e *mixEntry) bool { return !e.closes })
}

func genClose(_ *mixSetup, e *mixEntry, _ *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{mixCloseFields[mixKey{e.Method, e.Route}]: mixDoneStatus}, in.session), ""
}

func (d mixDocument) plannedCloses(changes []string, share float64) (float64, error) {
	parsed, err := parseMixChanges(changes)
	if err != nil {
		return 0, err
	}
	a, hour := d.Agents, d.Agents.Hour.UTC()
	s := &mixSetup{opt: mixReplayOptions{rate: a.Multiple, share: share, sessions: a.Multiple, hour: hour.Format("15")}, doc: d, hour: hour.Hour()}
	if err := s.planLoad(parsed); err != nil {
		return 0, err
	}
	var perSecond float64
	for _, e := range s.closeEntries() {
		for _, kind := range sortedKeys(e.rates) {
			perSecond += e.rates[kind]
		}
	}
	return perSecond, nil
}
