package main

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

type mixSuccessor struct {
	To     string
	Holes  map[string]string
	Query  string
	InBody []string
}

var mixAddresses = map[string]mixSuccessor{
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}":                       {To: "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"},
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}":                         {To: "DELETE /api/v2/issues/{key}/subscribers/{session_id}"},
	"GET /api/v1/access/person":                                                    {To: "GET /api/v2/access/person"},
	"GET /api/v1/agents/pods":                                                      {To: "GET /api/v2/agents/pods"},
	"GET /api/v1/agents/states":                                                    {To: "GET /api/v2/agents/states"},
	"GET /api/v1/agents/{session_id}/stream/history":                               {To: "GET /api/v2/agents/{session_id}/stream/history"},
	"GET /api/v1/asks/{id}/rewrites/stream":                                        {To: "GET /api/v2/asks/{id}/rewrites/stream"},
	"GET /api/v1/broadcasts":                                                       {To: "GET /api/v2/broadcasts"},
	"GET /api/v1/ci-reconcile/passes":                                              {To: "GET /api/v2/ci-reconcile-passes"},
	"GET /api/v1/comments/{id}/followers":                                          {To: "GET /api/v2/comments/{id}/followers"},
	"GET /api/v1/issues/{key}/attestations":                                        {To: "GET /api/v2/issues/{key}/attestations"},
	"GET /api/v1/issues/{key}/legion":                                              {To: "GET /api/v2/issues/{key}", Query: "include=legion"},
	"GET /api/v1/issues/{key}/map":                                                 {To: "GET /api/v2/issues/{key}/map"},
	"GET /api/v1/me/asks/by-session":                                               {To: "GET /api/v2/me/asks/by-session"},
	"GET /api/v1/me/asks/waiting-count":                                            {To: "GET /api/v2/me/asks/waiting-count"},
	"GET /api/v1/me/github-account":                                                {To: "GET /api/v2/me/github-account"},
	"GET /api/v1/members":                                                          {To: "GET /api/v2/members"},
	"GET /api/v1/projects/{key}/access":                                            {To: "GET /api/v2/projects/{key}/access"},
	"GET /api/v1/projects/{key}/asks/waiting-count":                                {To: "GET /api/v2/projects/{key}/asks/waiting-count"},
	"GET /api/v1/projects/{key}/controller":                                        {To: "GET /api/v2/projects/{key}/controller"},
	"GET /api/v1/projects/{key}/legion/board":                                      {To: "GET /api/v2/projects/{key}/legion/board"},
	"GET /api/v1/projects/{key}/legion/daemon":                                     {To: "GET /api/v2/projects/{key}/legion/daemon"},
	"GET /api/v1/projects/{key}/legion/observations":                               {To: "GET /api/v2/projects/{key}/legion/observations"},
	"GET /api/v1/projects/{key}/membership":                                        {To: "GET /api/v2/projects/{key}/membership"},
	"GET /api/v1/projects/{key}/privacy-state":                                     {To: "GET /api/v2/projects/{key}/privacy-state"},
	"GET /api/v1/projects/{key}/related":                                           {To: "POST /api/v2/projects/{key}/related-searches", InBody: []string{"title", "text"}},
	"GET /api/v1/reference-reads":                                                  {To: "GET /api/v2/reference-reads"},
	"GET /api/v1/repositories/{owner}/{repo}/snippet":                              {To: "GET /api/v2/repositories/{owner}/{repo}/snippet"},
	"GET /api/v1/schema/blocks":                                                    {To: "GET /api/v2/block-schema"},
	"GET /api/v1/search-records":                                                   {To: "GET /api/v2/search-records"},
	"GET /api/v1/search/coverage":                                                  {To: "GET /api/v2/search-coverage"},
	"GET /api/v1/server-processes":                                                 {To: "GET /api/v2/server-processes"},
	"GET /api/v1/settings/delivery":                                                {To: "GET /api/v2/settings/delivery"},
	"POST /api/v1/asks/{id}/rewrites":                                              {To: "POST /api/v2/asks/{id}/rewrites"},
	"POST /api/v1/delivery-rank":                                                   {To: "POST /api/v2/delivery-rank"},
	"POST /api/v1/deploys":                                                         {To: "POST /api/v2/deploys"},
	"POST /api/v1/issues/{key}/lenses":                                             {To: "POST /api/v2/issues/{key}/lenses"},
	"POST /api/v1/issues/{key}/result-carries":                                     {To: "POST /api/v2/issues/{key}/result-carries"},
	"POST /api/v1/issues/{key}/result-carries/dry-run":                             {To: "POST /api/v2/issues/{key}/result-carries/dry-run"},
	"POST /api/v1/projects/{key}/delivery-rank":                                    {To: "POST /api/v2/projects/{key}/delivery-rank"},
	"POST /api/v1/search-records/{id}/opened-hits":                                 {To: "POST /api/v2/search-records/{id}/opened-hits"},
	"POST /api/v2/rum/forward":                                                     {To: "POST /api/internal/rum/forward"},
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": {To: "PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"},
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                               {To: "PUT /api/v2/issues/{key}/steps/{id}/commit-set"},
	"PUT /api/v1/me/asks/{id}/snooze":                                              {To: "PATCH /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "ask"}},
	"PUT /api/v1/projects/{key}/controller":                                        {To: "PUT /api/v2/projects/{key}/controller"},
}

func (s *mixSetup) moveAddresses(served routeSet) {
	s.opt.served = served
	for _, e := range s.recorded() {
		e.successor = nil
		if !served.lists(e.Route) || served.has(e.Method, e.Route) {
			continue
		}
		if to, known := mixAddresses[e.Method+" "+e.Route]; known {
			e.successor = &to
		}
	}
}

func (e *mixEntry) address() mountedRoute {
	if e.successor == nil {
		return mountedRoute{Method: e.Method, Pattern: e.Route}
	}
	method, route, _ := strings.Cut(e.successor.To, " ")
	return mountedRoute{Method: method, Pattern: route}
}

func (e *mixEntry) sentTo() []mountedRoute { return []mountedRoute{e.address()} }

func (req mixRequest) sentRoute() mountedRoute { return req.entry.address() }

func (req *mixRequest) move() {
	to := req.entry.successor
	if to == nil {
		return
	}
	path, query, _ := strings.Cut(req.path, "?")
	values := map[string]string{}
	drawn := strings.Split(path, "/")
	for i, segment := range strings.Split(req.entry.Route, "/") {
		values[segment] = drawn[i]
	}
	address := req.sentRoute()
	segments := strings.Split(address.Pattern, "/")
	for i, segment := range segments {
		segments[i] = cmp.Or(to.Holes[segment], values[segment], segment)
	}
	if len(to.InBody) > 0 {
		asked, _ := url.ParseQuery(query)
		body := map[string]any{}
		for _, name := range to.InBody {
			if asked.Has(name) {
				body[name] = asked.Get(name)
				asked.Del(name)
			}
		}
		req.body, query = body, asked.Encode()
	}
	query = strings.Trim(query+"&"+to.Query, "&")
	req.method, req.path = address.Method, strings.Join(segments, "/")
	if query != "" {
		req.path += "?" + query
	}
	req.conditional = req.conditional && req.method == http.MethodGet
}

type mixAddressMoved struct {
	From           string  `json:"from"`
	To             string  `json:"to"`
	RequestsPerDay float64 `json:"requests_per_day"`
	Offered        int64   `json:"offered"`
	Sent           int64   `json:"sent"`
}

func (mr *mixRun) movedAddresses() []mixAddressMoved {
	var out []mixAddressMoved
	for _, e := range mr.setup.recorded() {
		if e.successor == nil {
			continue
		}
		from := e.Method + " " + e.Route
		i := slices.IndexFunc(out, func(m mixAddressMoved) bool { return m.From == from })
		if i < 0 {
			i = len(out)
			to := e.address()
			out = append(out, mixAddressMoved{From: from, To: mixEntryName(to.Method, to.Pattern, e.successor.Query)})
		}
		counts := mr.counts[e.Name]
		out[i].RequestsPerDay += e.perDay
		out[i].Offered += counts.offered.Load()
		out[i].Sent += counts.sent.Load()
	}
	return out
}

func (d *mixDifferences) withAddresses(moved []mixAddressMoved) *mixDifferences {
	if len(moved) == 0 {
		return d
	}
	out := mixDifferences{}
	if d != nil {
		out = *d
	}
	out.Addresses = moved
	return &out
}

func (d *mixDifferences) movedAddresses() []mixAddressMoved {
	if d == nil {
		return nil
	}
	return d.Addresses
}

func addressesText(moved []mixAddressMoved) string {
	if len(moved) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("The server does not have these addresses of the mix, so the replay sent their requests to the address that took the place of each:\n\n")
	for _, m := range moved {
		fmt.Fprintf(&b, "- `%s` to `%s`: %d requests sent, of %d offered. The mix has %.0f a day.\n", m.From, m.To, m.Sent, m.Offered, m.RequestsPerDay)
	}
	b.WriteByte('\n')
	return b.String()
}

func (e mixEntryRecord) inMix() mountedRoute {
	method, route, _ := strings.Cut(cmp.Or(e.MovedFrom, e.Method+" "+e.Route), " ")
	return mountedRoute{Method: method, Pattern: route}
}

func movePlanned(routes []mixPlannedRoute, moved []mixAddressMoved) []mixPlannedRoute {
	routes = slices.Clone(routes)
	at := func(address string) int {
		mount, _, _ := strings.Cut(address, "?")
		return slices.IndexFunc(routes, func(r mixPlannedRoute) bool { return r.Method+" "+r.Route == mount })
	}
	for _, m := range moved {
		from, to := at(m.From), at(m.To)
		switch {
		case from < 0:
		case to < 0:
			mount, _, _ := strings.Cut(m.To, "?")
			routes[from].Method, routes[from].Route, _ = strings.Cut(mount, " ")
		default:
			routes[to].PerSecond += routes[from].PerSecond
			routes[to].RequiredPerSecond += routes[from].RequiredPerSecond
			routes = slices.Delete(routes, from, from+1)
		}
	}
	return routes
}
