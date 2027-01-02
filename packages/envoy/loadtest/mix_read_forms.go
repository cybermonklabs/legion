package main

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	mixPlainForm      = "plain"
	mixFormsOfHour    = "hour"
	mixFormsOfDay     = "day"
	mixFormsHourLines = 100
)

var mixFormFields = map[string][]string{
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": {"blocks", "download", "task-identities"},
	"GET /api/v1/artifacts/{id}/text":                                    {"blocks"},
	"GET /api/v1/artifacts/{id}/versions/{number}":                       {"blocks", "download", "task-identities"},
	"GET /api/v1/issues/{key}":                                           {"artifacts", "referenced_by_count", "versions"},
	"GET /api/v1/issues/{key}/artifacts":                                 {"include_deleted", "versions"},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                     {"blocks"},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        {"blocks", "download", "task-identities"},
	"GET /api/v1/issues/{key}/references":                                {"counts", "direction", "limit", "offset", "versions"},
	"GET /api/v1/projects/{key}/artifacts":                               {"include_deleted", "unlinked"},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                   {"blocks"},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      {"blocks", "download", "task-identities"},
	"GET /api/v1/references":                                             {"view"},
	"GET /api/v2/agents/{session_id}/artifacts":                          {"limit", "slug"},
	"GET /api/v2/artifacts/{id}":                                         {"include"},
	"GET /api/v2/artifacts/{id}/versions/{number}":                       {"download", "include", "task-identities"},
	"GET /api/v2/issues/{key}":                                           {"exclude", "include"},
	"GET /api/v2/issues/{key}/artifacts":                                 {"include", "include_deleted", "limit", "slug"},
	"GET /api/v2/issues/{key}/references":                                {"limit", "offset", "relation"},
	"GET /api/v2/issues/{key}/steps":                                     {"limit"},
	"GET /api/v2/me/inbox":                                               {"shape"},
	"GET /api/v2/projects/{key}/artifacts":                               {"include", "include_deleted", "issue", "limit", "reference", "slug"},
}

type mixFormLines struct {
	Client    string             `json:"client"`
	Requests  float64            `json:"requests"`
	ReadForms map[string]float64 `json:"read_forms,omitempty"`
}

type mixFormsDay struct {
	Method  string         `json:"method"`
	Route   string         `json:"route"`
	Clients []mixFormLines `json:"clients"`
}

type mixReadForms struct {
	Span  string         `json:"span"`
	Lines float64        `json:"lines"`
	Forms []mixFormShare `json:"forms"`
}

type mixFormShare struct {
	Form  string  `json:"form"`
	Share float64 `json:"share"`
}

func (f *mixReadForms) check() error {
	if f == nil {
		return nil
	}
	if f.Span != mixFormsOfHour && f.Span != mixFormsOfDay {
		return fmt.Errorf("read_forms.span %q is not %s or %s", f.Span, mixFormsOfHour, mixFormsOfDay)
	}
	var sum float64
	for _, form := range f.Forms {
		if !finite(form.Share) || form.Share <= 0 {
			return fmt.Errorf("the form %q of read_forms has the share %g, which is not above 0", form.Form, form.Share)
		}
		sum += form.Share
	}
	if !mixSame(sum, 1) {
		return fmt.Errorf("the shares of read_forms add up to %g, not to 1", sum)
	}
	return nil
}

func (d *mixHourDocument) readFormsOfDay(read func(what, filter string, each func(requestLine)) error) error {
	day := d.Hour.Truncate(24 * time.Hour)
	for _, name := range d.readsShortOfLines() {
		method, route, _ := strings.Cut(name, " ")
		clients := map[string]*mixFormLines{}
		filter := requestFilter + " " + routeFilter(method, route) + " " + timeFilter(day, day.Add(24*time.Hour))
		err := read("the day's lines of "+name+", for its forms,", filter, func(line requestLine) {
			if !mountMatches(method, route, line.Method, line.Route) {
				return
			}
			client := parseUserAgent(line.UserAgent).Product
			if clients[client] == nil {
				clients[client] = &mixFormLines{Client: client, ReadForms: map[string]float64{}}
			}
			clients[client].Requests++
			if line.ReadShape != "" {
				clients[client].ReadForms[line.ReadShape]++
			}
		})
		if err != nil {
			return err
		}
		of := mixFormsDay{Method: method, Route: route, Clients: []mixFormLines{}}
		for _, client := range sortedKeys(clients) {
			of.Clients = append(of.Clients, *clients[client])
		}
		d.ReadFormsDay = append(d.ReadFormsDay, of)
	}
	return nil
}

func (d *mixHourDocument) readsShortOfLines() []string {
	neverOnce := []string{mixGroupAgents, mixGroupDaemon}
	names := map[string]bool{}
	for name := range mixFormFields {
		names[name] = true
	}
	for i := range d.Routes {
		r := &d.Routes[i]
		name := mixEntryName(r.Method, r.Route, "")
		var lines float64
		named := false
		for _, c := range r.Clients {
			named = named || len(c.ReadForms) > 0
			if slices.Contains(neverOnce, mixClientGroup(mixAgent{Product: c.Client}, nil)) {
				lines += c.Requests
			}
		}
		switch {
		case lines >= mixFormsHourLines:
			delete(names, name)
		case named:
			names[name] = true
		}
	}
	return sortedKeys(names)
}

func (r *mixHourRoute) formLines() []mixFormLines {
	out := make([]mixFormLines, 0, len(r.Clients))
	for _, c := range r.Clients {
		out = append(out, mixFormLines{Client: c.Client, Requests: c.Requests, ReadForms: c.ReadForms})
	}
	return out
}

func agentsForms(clients []mixFormLines, once []string) (lines float64, forms map[string]float64) {
	forms = map[string]float64{}
	for _, c := range clients {
		if group := mixClientGroup(mixAgent{Product: c.Client}, once); group == mixGroupBrowsers || group == mixGroupOnce {
			continue
		}
		lines += c.Requests
		plain := c.Requests
		for form, n := range c.ReadForms {
			forms[form] += n
			plain -= n
		}
		if plain > 0 {
			forms[mixPlainForm] += plain
		}
	}
	return lines, forms
}

func (d *mixDerivation) readForms(key mixKey) *mixReadForms {
	if d.formsDay == nil {
		return nil
	}
	out := &mixReadForms{Span: mixFormsOfHour}
	var inHour []mixFormLines
	if counted := d.counted[key]; counted != nil {
		inHour = counted.formLines()
	}
	lines, forms := agentsForms(inHour, d.once)
	if lines < mixFormsHourLines {
		out.Span = mixFormsOfDay
		lines, forms = agentsForms(d.formsDay[key], d.once)
	}
	_, answersInForms := mixFormFields[mixEntryName(key.method, key.route, "")]
	if lines == 0 || !answersInForms && forms[mixPlainForm] == lines {
		return nil
	}
	out.Lines = lines
	for form, n := range forms {
		out.Forms = append(out.Forms, mixFormShare{Form: form, Share: n / lines})
	}
	slices.SortFunc(out.Forms, func(a, b mixFormShare) int {
		return cmp.Or(cmp.Compare(b.Share, a.Share), cmp.Compare(a.Form, b.Form))
	})
	return out
}

func mixFormQuery(mount, form string) (query, why string) {
	if form == mixPlainForm {
		return "", ""
	}
	var pairs []string
	for part := range strings.SplitSeq(form, ";") {
		if part == "unlinked=set" {
			part = "unlinked=true"
		}
		name, value, valued := strings.Cut(part, "=")
		switch {
		case value == "set":
			return "", fmt.Sprintf("the log does not hold the value of `%s`", name)
		case !valued || !slices.Contains(mixFormFields[mount], name):
			return "", fmt.Sprintf("the replay knows no query field `%s` of this read", name)
		}
		pairs = append(pairs, name+"="+url.QueryEscape(value))
	}
	return strings.Join(pairs, "&"), ""
}

var mixUnnotedForms = map[string]string{"GET /api/v1/issues/{key}/references": "versions=latest"}

type mixFormDraw struct {
	query string
	upTo  float64
}

func (e *mixEntry) plannedForms() []mixFormDraw {
	held := e.heldForms()
	if e.Kind != kindRead || e.poll || e.Query != "" || e.source.Method != e.Method || e.source.Route != e.Route {
		return nil
	}
	if query := mixUnnotedForms[e.Method+" "+e.Route]; query != "" && !slices.ContainsFunc(held, func(form mixFormShare) bool { return form.Form != mixPlainForm }) {
		return []mixFormDraw{{query: query, upTo: 1}}
	}
	if len(held) == 0 {
		return nil
	}
	out := make([]mixFormDraw, 0, len(held))
	upTo := 0.0
	for _, form := range held {
		upTo += form.Share
		query, _ := mixFormQuery(e.Method+" "+e.Route, form.Form)
		out = append(out, mixFormDraw{query: query, upTo: upTo})
	}
	return out
}

func (e *mixEntry) drawForm(r *rand.Rand, browser bool) string {
	switch {
	case browser || len(e.forms) == 0:
		return ""
	case len(e.forms) == 1:
		return e.forms[0].query
	}
	u := r.Float64()
	for _, form := range e.forms {
		if u < form.upTo {
			return form.query
		}
	}
	return e.forms[len(e.forms)-1].query
}

type mixFormSentPlain struct {
	Name  string  `json:"name"`
	Form  string  `json:"form"`
	Share float64 `json:"share"`
	Lines float64 `json:"lines"`
	Span  string  `json:"span"`
	Why   string  `json:"why"`
}

func (s *mixSetup) holdsReadForms() bool {
	return slices.ContainsFunc(s.doc.Routes, func(r mixRoute) bool { return r.ReadForms != nil })
}

func (s *mixSetup) formsSentPlain() []mixFormSentPlain {
	var out []mixFormSentPlain
	named := map[string]bool{}
	for _, e := range s.entries {
		mount := mixEntryName(e.Method, e.Route, "")
		if len(e.forms) == 0 || named[mount] {
			continue
		}
		named[mount] = true
		held := e.source.ReadForms
		if held == nil {
			continue
		}
		for _, form := range held.Forms {
			sent := slices.ContainsFunc(e.heldForms(), func(f mixFormShare) bool { return f.Form == form.Form })
			if _, why := mixFormQuery(mount, form.Form); why != "" && sent {
				out = append(out, mixFormSentPlain{Name: mount, Form: form.Form, Share: form.Share, Lines: held.Lines, Span: held.Span, Why: why})
			}
		}
	}
	return out
}

const mixMovedSuffix = " moved"

type mixMoved struct {
	Forms   []mixFormShare `json:"forms"`
	Offered int64          `json:"offered"`
	Sent    int64          `json:"sent"`
}

type mixPart struct {
	from     string
	forms    []mixFormShare
	browsers float64
}

func (e *mixEntry) heldForms() []mixFormShare {
	switch {
	case e.part != nil:
		return e.part.forms
	case e.source.ReadForms != nil:
		return e.source.ReadForms.Forms
	}
	return nil
}

func (e *mixEntry) browsersOfPeople() float64 {
	if e.part != nil {
		return e.part.browsers
	}
	return e.source.browserPeopleShare()
}

func (c *mixChange) withoutGap() string {
	for _, field := range c.Without {
		if !slices.Contains(mixFormFields[c.Source], field) {
			return fmt.Sprintf("the replay knows no form of %s that names the query field %q", c.Source, field)
		}
	}
	mount := c.method + " " + c.route
	switch {
	case c.Callers != "":
		return "without=<field> moves the requests of every caller kind; leave callers=<kind> out"
	case c.method != http.MethodGet:
		return fmt.Sprintf("without=<field> moves reads, and %s is none", mount)
	case mount == c.Source && c.takes(c.query):
		return "its target names none of the fields of without=<field>, so it has the form that the line moves"
	case !slices.Equal(routeHoles(c.Source), routeHoles(c.route)):
		return fmt.Sprintf("a moved request keeps the values of its path, and %s does not have the placeholders of %s", mount, c.Source)
	}
	return ""
}

func (c *mixChange) takes(queries ...string) bool {
	return !slices.ContainsFunc(c.Without, func(field string) bool {
		return slices.ContainsFunc(queries, func(query string) bool { return queryNames(query, field) })
	})
}

func (c *mixChange) part(src, dst *mixEntry) func(kind string) float64 {
	mount := src.Method + " " + src.Route
	q := mixReadQueries[mount]
	forms := src.heldForms()
	if forms == nil {
		forms = []mixFormShare{{Form: mixPlainForm, Share: 1}}
	}
	kept, moved, old := []mixFormShare{}, []mixFormShare{}, 0.0
	for _, form := range forms {
		query, _ := mixFormQuery(mount, form.Form)
		if !c.takes(src.Query, q.Query, query) {
			kept = append(kept, form)
			continue
		}
		moved = append(moved, form)
		old += form.Share
		if c.Share < 1 {
			kept = append(kept, mixFormShare{Form: form.Form, Share: form.Share * (1 - c.Share)})
		}
	}
	if len(moved) > 0 && len(moved) == len(forms) {
		old = 1
	}
	for i := range moved {
		moved[i].Share /= old
	}
	agents := c.Share * old
	for i := range kept {
		kept[i].Share /= 1 - agents
	}
	browsers, inBrowser := src.browsersOfPeople(), 0.0
	if c.takes(src.Query, cmp.Or(q.Browser, q.Query)) {
		inBrowser = c.Share
	}
	people := browsers*inBrowser + (1-browsers)*agents
	src.part, dst.part = &mixPart{forms: kept}, &mixPart{from: mount}
	if people < 1 {
		src.part.browsers = browsers * (1 - inBrowser) / (1 - people)
	}
	if people > 0 {
		dst.part.browsers = browsers * inBrowser / people
	}
	c.Moved = &mixMoved{Forms: moved}
	return func(kind string) float64 {
		if kind == mixPersonKind || kind == mixAnonymousKind {
			return people
		}
		return agents
	}
}

func (s *mixSetup) moveTopUp(changes []mixChange) {
	for i := range changes {
		c := &changes[i]
		if len(c.Without) == 0 {
			continue
		}
		if src := s.entry(c.Source + " (top-up)"); src != nil {
			c.shift(src, s.entry(c.Target), sortedKeys(src.callerDays))
		}
	}
}

func (s *mixSetup) moveRequired(c mixChange, at func(mixKey) *mixPlannedRoute) {
	var moved float64
	dst := s.entry(c.Target)
	for _, kind := range sortedKeys(dst.rates) {
		moved += dst.rates[kind]
	}
	if moved == 0 {
		return
	}
	method, route, _ := strings.Cut(c.Source, " ")
	from, to := at(mixKey{method, route}), at(mixKey{c.method, c.route})
	required := from.RequiredPerSecond * (moved / (from.PerSecond + moved))
	from.RequiredPerSecond -= required
	to.RequiredPerSecond += required
}

func checkMovedRoutes(ctx context.Context, a *api, changes []mixChange) error {
	for _, c := range changes {
		if len(c.Without) == 0 {
			continue
		}
		path := c.route
		for _, hole := range routeHoles(c.route) {
			path = strings.ReplaceAll(path, "{"+hole+"}", "0")
		}
		res := a.send(ctx, c.method, path, who{}, "", nil, "", sendOptions{anonymous: true})
		if res.err != nil {
			return fmt.Errorf("-mix-change %q: ask the server whether it has %s %s: %w", c.Text, c.method, c.route, res.err)
		}
		why := notServedBy(res.status, res.body)
		if why == notServedNoRoute || why == notServedEnded && len(mixAddresses[c.method+" "+c.route]) == 0 {
			return fmt.Errorf("-mix-change %q: the server has no route %s %s, so the run sends no load; give a build that has the route, or leave the line out", c.Text, c.method, c.route)
		}
	}
	return nil
}

func movedCounts(changes []mixChange, counted func(name string) (offered, sent int64)) []mixChange {
	out := slices.Clone(changes)
	for i := range out {
		if out[i].Moved == nil {
			continue
		}
		moved := *out[i].Moved
		moved.Offered, moved.Sent = counted(out[i].Target)
		out[i].Moved = &moved
	}
	return out
}

func (c mixChange) movedText() string {
	target := strings.TrimSuffix(c.Target, mixMovedSuffix)
	if len(c.Moved.Forms) == 0 {
		return fmt.Sprintf("the mix holds no request of %s whose query names none of %s, so none went to %s", c.Source, strings.Join(c.Without, ", "), target)
	}
	forms := make([]string, len(c.Moved.Forms))
	for i, form := range c.Moved.Forms {
		forms[i] = fmt.Sprintf("%s %.3g%%", form.Form, 100*form.Share)
	}
	return fmt.Sprintf("%d requests sent to %s in place of %s, of %d offered: those whose query names none of %s. By the mix's shares their forms were %s",
		c.Moved.Sent, target, c.Source, c.Moved.Offered, strings.Join(c.Without, ", "), strings.Join(forms, ", "))
}
