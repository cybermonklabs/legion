package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type mixChangeFlags []string

func (f *mixChangeFlags) String() string { return strings.Join(*f, "; ") }

func (f *mixChangeFlags) Set(v string) error {
	*f = append(*f, v)
	return nil
}

const (
	mixRedrawOp   = "redraw"
	mixLeaveOutOp = "leave-out"
)

const mixLeftOutOnPurpose = "left out on purpose by a -mix-change of the run"

const mixChangeForms = "'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>', " +
	"'add " + mixSpecRoute + "|" + mixBoardMoveRoute + " like <METHOD> <route> [callers=<kind>] one-project[=<KEY>] per-hour=<n>|share=<f>', " +
	"'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>|without=<field>[,<field>]]', '" + mixLeaveOutOp + " <METHOD> <route>' or 'redraw <METHOD> <route> max-bytes=<n>|max-issues=<n>'"

type mixChange struct {
	Text                 string         `json:"text"`
	Op                   string         `json:"op"`
	Share                float64        `json:"share"`
	PerHour              float64        `json:"per_hour,omitempty"`
	Source               string         `json:"source"`
	Target               string         `json:"target"`
	Callers              string         `json:"callers,omitempty"`
	OneProject           *mixOneProject `json:"one_project,omitempty"`
	Without              []string       `json:"without,omitempty"`
	Moved                *mixMoved      `json:"moved,omitempty"`
	MaxBytes             int            `json:"max_bytes,omitempty"`
	MaxIssues            int            `json:"max_issues,omitempty"`
	Redraw               *mixRedraw     `json:"redraw,omitempty"`
	method, route, query string
}

const (
	mixRedrawGiven      = "given"
	mixRedrawMeasured   = "measured"
	mixRedrawUnmeasured = "unmeasured"
)

const mixRedrawProbeIssues = 2000

const mixRedrawStream = 0x726564726177

type mixRedraw struct {
	N             int       `json:"n,omitempty"`
	Source        string    `json:"source"`
	Reason        string    `json:"reason,omitempty"`
	Project       string    `json:"project,omitempty"`
	Bytes         int       `json:"bytes,omitempty"`
	Issues        int       `json:"issues,omitempty"`
	BytesPerIssue float64   `json:"bytes_per_issue,omitempty"`
	ReadAt        time.Time `json:"read_at,omitzero"`
	projects      []string
	cum           []int
}

func parseMixChange(text string) (mixChange, error) {
	f := strings.Fields(text)
	c := mixChange{Text: text}
	fail := func(why string) (mixChange, error) {
		return mixChange{}, fmt.Errorf("-mix-change %q: %s; give %s", text, why, mixChangeForms)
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
	case len(f) >= 3 && f[0] == mixRedrawOp:
		c.Op = mixRedrawOp
		c.method, c.route = f[1], f[2]
		rest = f[3:]
	case len(f) == 3 && f[0] == mixLeaveOutOp:
		c.Op = mixLeaveOutOp
		c.method, c.route = f[1], f[2]
		c.Source = f[1] + " " + f[2]
	default:
		return fail("it is neither an add, a move, a leave-out nor a redraw")
	}
	if path, query, ok := strings.Cut(c.route, "?"); ok {
		c.route, c.query = path, query
	}
	if strings.Contains(c.Source, "?") {
		return fail("the source route names a query; a source is a route of the mix, by its pattern")
	}
	if c.Op == mixRedrawOp && c.query != "" {
		return fail("a redraw names its route by its pattern, with no query")
	}
	for _, kv := range rest {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case c.Op == mixRedrawOp && ok && (k == "max-bytes" || k == "max-issues"):
			n, err := strconv.Atoi(v)
			switch {
			case c.MaxBytes > 0 || c.MaxIssues > 0:
				return fail("a redraw takes one bound")
			case err != nil || n <= 0:
				return fail(fmt.Sprintf("%s %q is not a whole number above 0", k, v))
			case k == "max-bytes":
				c.MaxBytes = n
			default:
				c.MaxIssues = n
			}
		case c.Op == mixRedrawOp:
			return fail(fmt.Sprintf("%q is not max-bytes=<n> or max-issues=<n>", kv))
		case ok && k == "callers" && v != "":
			c.Callers = v
		case ok && k == "without" && c.Op == "move":
			c.Without = strings.Split(v, ",")
		case ok && k == "share" && c.Op == "add":
			share, err := strconv.ParseFloat(v, 64)
			if err != nil || !finite(share) || share <= 0 {
				return fail(fmt.Sprintf("share %q is not a number more than 0", v))
			}
			c.Share = share
		case ok && k == "per-hour" && c.Op == "add":
			perHour, err := strconv.ParseFloat(v, 64)
			if err != nil || !finite(perHour) || perHour <= 0 {
				return fail(fmt.Sprintf("per-hour %q is not a number more than 0", v))
			}
			c.PerHour = perHour
		case k == "one-project" && c.Op == "add":
			c.OneProject = &mixOneProject{Project: v, Source: mixOneProjectGiven}
			switch {
			case ok && v == "":
				return fail("one-project= names no project; give one-project=<KEY>, or one-project alone for the project with the most creates")
			case !ok:
				c.OneProject.Source = mixOneProjectMostCreates
			}
		default:
			return fail(fmt.Sprintf("%q is not callers=<kind>%s", kv, map[string]string{"add": ", share=<f>, per-hour=<n> or one-project[=<KEY>]", "move": " or without=<field>[,<field>]"}[c.Op]))
		}
	}
	if c.Op == "add" {
		if why := c.addGap(); why != "" {
			return fail(why)
		}
	}
	if len(c.Without) > 0 {
		if why := c.withoutGap(); why != "" {
			return fail(why)
		}
	}
	if c.Op == mixRedrawOp {
		if c.MaxBytes == 0 && c.MaxIssues == 0 {
			return fail("a redraw needs max-bytes=<n> or max-issues=<n>")
		}
		if !slices.Contains(projectListRoutes(), c.method+" "+c.route) {
			return fail(fmt.Sprintf("the query the replay sends to %s %s draws no %s", c.method, c.route, drawProject))
		}
	}
	if classifyRoute(c.method, c.route).Family == familyNone {
		return fail(fmt.Sprintf("%s %s is no workload route of the classifier (families.go)", c.method, c.route))
	}
	c.Target = mixEntryName(c.method, c.route, c.query)
	if c.OneProject != nil {
		c.Target = mixOneProjectNames[c.Target]
	}
	if len(c.Without) > 0 {
		c.Target += mixMovedSuffix
	}
	return c, nil
}

func (s *mixSetup) leaveOut(changes []mixChange) error {
	for _, c := range changes {
		if c.Op != mixLeaveOutOp {
			continue
		}
		for _, other := range changes {
			if (other.Op == "add" || other.Op == "move") && (other.method == c.method && other.route == c.route || len(other.Without) > 0 && other.Source == c.Source) {
				return fmt.Errorf("-mix-change %q: the change %q sends or splits the requests of %s", c.Text, other.Text, c.Source)
			}
		}
		of := func(e *mixEntry) bool { return e.Method == c.method && e.Route == c.route }
		var perDay float64
		before := len(s.entries)
		for _, e := range s.entries {
			switch {
			case !of(e):
			case e.poll:
				return fmt.Errorf("-mix-change %q: the answers poll follows the sessions and cannot be left out", c.Text)
			default:
				perDay += e.perDay
			}
		}
		s.entries = slices.DeleteFunc(s.entries, of)
		if len(s.entries) == before {
			return fmt.Errorf("-mix-change %q: %s is no entry of the mix", c.Text, c.Source)
		}
		s.leftOut = append(s.leftOut, mixLeftOut{Name: c.Source, RequestsPerDay: perDay, Why: mixLeftOutOnPurpose})
	}
	return nil
}

func (s *mixSetup) apply(c *mixChange) error {
	if c.Op == mixRedrawOp || c.Op == mixLeaveOutOp {
		return nil
	}
	src := s.entry(c.Source)
	if src == nil {
		return fmt.Errorf("-mix-change %q: the source %s is no entry of the mix", c.Text, c.Source)
	}
	if src.poll {
		return fmt.Errorf("-mix-change %q: the answers poll follows the sessions, not a share", c.Text)
	}
	kinds := sortedKeys(src.callerDays)
	if c.Callers != "" {
		if src.callerDays[c.Callers] <= 0 {
			return fmt.Errorf("-mix-change %q: %s has no callers of kind %s", c.Text, c.Source, c.Callers)
		}
		kinds = []string{c.Callers}
	}
	dst := s.entry(c.Target)
	if dst != nil && len(c.Without) > 0 {
		return fmt.Errorf("-mix-change %q: another line moves requests to %s by the fields of their query; give one such line for each target", c.Text, mixEntryName(c.method, c.route, c.query))
	}
	if dst == nil {
		class := classifyRoute(c.method, c.route)
		dst = &mixEntry{Name: c.Target, Method: c.method, Route: c.route, Query: c.query, Family: class.Family, Kind: class.Kind,
			rates: map[string]float64{}, callerDays: map[string]float64{}, callerHours: map[string]mixHours{}, source: src.source, oneProject: c.OneProject != nil}
		s.entries = append(s.entries, dst)
	}
	if c.PerHour > 0 {
		return s.applyPerHour(*c, src, dst, kinds)
	}
	c.shift(src, dst, kinds)
	return nil
}

func (c *mixChange) shift(src, dst *mixEntry, kinds []string) {
	shareOf := func(string) float64 { return c.Share }
	if len(c.Without) > 0 {
		shareOf = c.part(src, dst)
	}
	for _, kind := range kinds {
		share := shareOf(kind)
		moved := share * src.rates[kind]
		perDay := share * src.callerDays[kind]
		dst.rates[kind] += moved
		dst.callerDays[kind] += perDay
		dst.perDay += perDay
		srcHours, dstHours := src.callerHours[kind], dst.callerHours[kind]
		for h, n := range srcHours {
			perHour := share * n
			dstHours[h] += perHour
			dst.perHour[h] += perHour
			if c.Op == "move" {
				srcHours[h] -= perHour
				src.perHour[h] -= perHour
			}
		}
		dst.callerHours[kind] = dstHours
		if c.Op == "move" {
			src.rates[kind] -= moved
			src.callerDays[kind] -= perDay
			src.perDay -= perDay
			src.callerHours[kind] = srcHours
		}
	}
}

func (s *mixSetup) planRedraws() error {
	s.redraws = map[string]*mixRedraw{}
	for i := range s.changes {
		c := &s.changes[i]
		if c.Op != mixRedrawOp {
			continue
		}
		mount := c.method + " " + c.route
		switch {
		case s.redraws[mount] != nil:
			return fmt.Errorf("-mix-change %q: %s is redrawn twice", c.Text, mount)
		case s.mountEntry(mount) == nil:
			return fmt.Errorf("-mix-change %q: no entry of the mix reads %s", c.Text, mount)
		}
		c.Redraw = &mixRedraw{Source: mixRedrawMeasured}
		switch {
		case c.MaxIssues > 0:
			c.Redraw.Source = mixRedrawGiven
			if err := s.boundRedraw(c, c.MaxIssues); err != nil {
				return err
			}
		case s.pools.dry:
			c.Redraw.Source, c.Redraw.Reason = mixRedrawUnmeasured, "a dry plan lists no project of the copy"
		}
		s.redraws[mount] = c.Redraw
	}
	return nil
}

func (s *mixSetup) mountEntry(mount string) *mixEntry {
	for _, e := range s.entries {
		if e.Method+" "+e.Route == mount {
			return e
		}
	}
	return nil
}

func (s *mixSetup) measureRedraws(ctx context.Context, a *api, lg *log.Logger) error {
	for i := range s.changes {
		c := &s.changes[i]
		if c.Op != mixRedrawOp || c.MaxBytes == 0 {
			continue
		}
		mount := c.method + " " + c.route
		e := s.mountEntry(mount)
		if e == nil {
			c.Redraw.Source, c.Redraw.Reason = mixRedrawUnmeasured, "the run draws no request of "+mount
			continue
		}
		project := s.redrawProject()
		req := e.drawCaller(rand.New(rand.NewPCG(s.opt.rngSeed, mixRedrawStream)), nil, s.pools.people)
		query := strings.ReplaceAll(mixReadQueries[mount].Query, string(drawProject), url.QueryEscape(project))
		if e.Query != "" {
			query = e.Query + "&" + query
		}
		list := mixRequest{entry: e, method: e.Method, path: e.Route + "?" + query}
		list.move()
		path := list.path
		res := a.send(ctx, list.method, path, req.who, "", nil, "", sendOptions{anonymous: req.anonymous, credential: s.credentials[req.credentialKey()]})
		switch {
		case res.err != nil:
			return fmt.Errorf("-mix-change %q: list %s %s as %s: %w", c.Text, e.Method, path, req.caller, res.err)
		case res.status != http.StatusOK:
			return fmt.Errorf("-mix-change %q: %s %s as %s answered %d: %s", c.Text, e.Method, path, req.caller, res.status, trunc(res.body))
		}
		issues, err := answerItems(res.body)
		switch {
		case err != nil:
			return fmt.Errorf("-mix-change %q: %s %s: %w", c.Text, e.Method, path, err)
		case issues == 0:
			return fmt.Errorf("-mix-change %q: %s %s lists no issue, so it gives no bytes an issue", c.Text, e.Method, path)
		}
		b := c.Redraw
		b.Project, b.Bytes, b.Issues, b.ReadAt = project, len(res.body), issues, time.Unix(0, res.start).UTC()
		b.BytesPerIssue = float64(b.Bytes) / float64(issues)
		if err := s.boundRedraw(c, int(math.Floor(float64(c.MaxBytes)/b.BytesPerIssue))); err != nil {
			return err
		}
		lg.Printf("mix: %s", c.reportText())
	}
	return nil
}

func answerItems(body []byte) (int, error) {
	var list []json.RawMessage
	if json.Unmarshal(body, &list) == nil {
		return len(list), nil
	}
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil || page.Items == nil {
		return 0, errors.New("the answer is neither a list nor a page of items")
	}
	return len(page.Items), nil
}

func (s *mixSetup) redrawProject() string {
	best := ""
	for _, p := range s.projects {
		if s.spans[p]*s.copy.Multiple <= mixRedrawProbeIssues && (best == "" || s.spans[p] > s.spans[best]) {
			best = p
		}
	}
	return cmp.Or(best, s.smallestProject())
}

func (s *mixSetup) smallestProject() string {
	smallest := ""
	for _, p := range s.projects {
		if smallest == "" || s.spans[p] < s.spans[smallest] {
			smallest = p
		}
	}
	return smallest
}

func (s *mixSetup) boundRedraw(c *mixChange, n int) error {
	b := c.Redraw
	b.N, b.projects, b.cum = n, nil, nil
	total := 0
	for _, p := range s.projects {
		if s.spans[p]*s.copy.Multiple <= n {
			total += s.spans[p]
			b.projects = append(b.projects, p)
			b.cum = append(b.cum, total)
		}
	}
	if total == 0 {
		p := s.smallestProject()
		return fmt.Errorf("-mix-change %q: no project of the copy lists at most %d issues; the smallest, %s, lists %d (%d at the multiple %d)",
			c.Text, n, p, s.spans[p]*s.copy.Multiple, s.spans[p], s.copy.Multiple)
	}
	return nil
}

func (s *mixSetup) listProject(r *rand.Rand, mount string) string {
	p := s.project(r)
	b := s.redraws[mount]
	if b == nil || len(b.cum) == 0 || s.spans[p]*s.copy.Multiple <= b.N {
		return p
	}
	x := r.IntN(b.cum[len(b.cum)-1])
	i, _ := slices.BinarySearch(b.cum, x+1)
	return b.projects[i]
}

func (c mixChange) reportText() string {
	callers := "every caller kind"
	if c.Callers != "" {
		callers = "callers of kind " + c.Callers
	}
	b := c.Redraw
	switch {
	case c.Moved != nil:
		return c.Text + ": " + c.movedText()
	case c.Op == "move":
		return fmt.Sprintf("%s: share %g of %s's requests from %s moved to %s", c.Text, c.Share, c.Source, callers, c.Target)
	case c.PerHour > 0:
		return fmt.Sprintf("%s: %s added at %g requests an hour from %s, shared as %s's; -share multiplies this rate and -rate-multiple does not; the project is %s",
			c.Text, c.Target, c.PerHour, callers, c.Source, c.OneProject.text())
	case c.OneProject != nil:
		return fmt.Sprintf("%s: %s added at share %g of %s's requests from %s; the project is %s", c.Text, c.Target, c.Share, c.Source, callers, c.OneProject.text())
	case c.Op == "add":
		return fmt.Sprintf("%s: %s added at share %g of %s's requests from %s", c.Text, c.Target, c.Share, c.Source, callers)
	case b == nil:
		return c.Text
	case b.Source == mixRedrawGiven:
		return fmt.Sprintf("%s: N %d, given", c.Text, b.N)
	case b.Source == mixRedrawUnmeasured:
		return fmt.Sprintf("%s: no N, unmeasured: %s", c.Text, b.Reason)
	}
	return fmt.Sprintf("%s: N %d, measured: B %g bytes an issue, from %s's %d issues in %d bytes read at %s",
		c.Text, b.N, b.BytesPerIssue, b.Project, b.Issues, b.Bytes, b.ReadAt.Format(time.RFC3339))
}
