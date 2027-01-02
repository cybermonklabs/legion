package main

import (
	"cmp"
	"fmt"
	"math/rand/v2"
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
	held := e.source.ReadForms
	if e.Kind != kindRead || e.poll || e.Query != "" || e.source.Method != e.Method || e.source.Route != e.Route {
		return nil
	}
	if query := mixUnnotedForms[e.Method+" "+e.Route]; query != "" && (held == nil || !slices.ContainsFunc(held.Forms, func(form mixFormShare) bool { return form.Form != mixPlainForm })) {
		return []mixFormDraw{{query: query, upTo: 1}}
	}
	if held == nil {
		return nil
	}
	out := make([]mixFormDraw, 0, len(held.Forms))
	upTo := 0.0
	for _, form := range held.Forms {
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
			if _, why := mixFormQuery(mount, form.Form); why != "" {
				out = append(out, mixFormSentPlain{Name: mount, Form: form.Form, Share: form.Share, Lines: held.Lines, Span: held.Span, Why: why})
			}
		}
	}
	return out
}
