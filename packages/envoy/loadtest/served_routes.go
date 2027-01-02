package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
)

const (
	notServedNoRoute  = "no route"
	notServedEnded    = "route ended"
	notServedQueryKey = "QUERY_KEY_UNKNOWN"
)

func notServedBy(status int, body []byte) string {
	var answer struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if status/100 != 4 || json.Unmarshal(body, &answer) != nil {
		return ""
	}
	switch {
	case status == http.StatusNotFound && (answer.Code == "NO_ROUTE" || strings.HasPrefix(answer.Error, "no route for ")):
		return notServedNoRoute
	case status == http.StatusGone && (answer.Code == "API_V1_ENDED" || answer.Code == "API_ROUTE_ENDED"):
		return notServedEnded
	case answer.Code == notServedQueryKey:
		return notServedQueryKey
	}
	return ""
}

type routeSet map[mountedRoute]bool

var routeIndexes = []string{"/api/v2", "/api/v1"}

var routesInNoIndex = []mountedRoute{rumForward, {Method: http.MethodPost, Pattern: "/api/internal/rum/forward"}}

func unnamedHoles(route string) string {
	segments := strings.Split(route, "/")
	for i, segment := range segments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			segments[i] = "{}"
		}
	}
	return strings.Join(segments, "/")
}

func newRouteSet(mounts ...string) routeSet {
	s := routeSet{}
	for _, mount := range mounts {
		method, route, _ := strings.Cut(mount, " ")
		s[mountedRoute{Method: method, Pattern: unnamedHoles(route)}] = true
	}
	return s
}

func (s routeSet) has(method, route string) bool {
	return s[mountedRoute{Method: method, Pattern: unnamedHoles(route)}]
}

func (s routeSet) lists(route string) bool {
	if slices.ContainsFunc(routeIndexes, func(index string) bool { return route == index || strings.HasPrefix(route, index+"/") }) {
		return true
	}
	for known := range s {
		if known.Pattern == unnamedHoles(route) {
			return true
		}
	}
	return false
}

func servedRoutes(ctx context.Context, a *api) (routeSet, error) {
	served := routeSet{}
	asking := &api{base: a.base, token: a.token, client: a.client, forms: a.forms}
	for _, index := range routeIndexes {
		res := asking.send(ctx, http.MethodGet, index, who{}, "", nil, "", sendOptions{anonymous: true})
		if res.err != nil {
			return nil, fmt.Errorf("ask the server which routes it serves, GET %s: %w", index, res.err)
		}
		if notServedBy(res.status, res.body) != "" {
			continue
		}
		type route struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		}
		var answer struct {
			Items  []route `json:"items"`
			Routes []route `json:"routes"`
			Total  int     `json:"total"`
			Next   string  `json:"next"`
		}
		if res.status != http.StatusOK {
			return nil, fmt.Errorf("ask the server which routes it serves: GET %s answered HTTP %d %s", index, res.status, res.code)
		}
		if err := json.Unmarshal(res.body, &answer); err != nil {
			return nil, fmt.Errorf("ask the server which routes it serves: read the answer of GET %s: %w", index, err)
		}
		listed := slices.Concat(answer.Items, answer.Routes)
		if len(listed) == 0 || len(listed) < answer.Total || answer.Next != "" {
			return nil, fmt.Errorf("ask the server which routes it serves: GET %s answered %d routes, which is not its whole list", index, len(listed))
		}
		for _, r := range listed {
			served[mountedRoute{Method: r.Method, Pattern: unnamedHoles(r.Path)}] = true
		}
	}
	for _, route := range routesInNoIndex {
		res := asking.send(ctx, route.Method, route.Pattern, who{}, "", nil, "", sendOptions{anonymous: true})
		if res.err != nil {
			return nil, fmt.Errorf("ask the server whether it serves %s: %w", mountPattern(route), res.err)
		}
		served[route] = notServedBy(res.status, res.body) == ""
	}
	return served, nil
}

func (s *mixSetup) missingRoutes(served routeSet) error {
	perDay := map[string]float64{}
	for _, e := range s.entries {
		if e.total <= 0 {
			continue
		}
		for _, to := range e.sentTo() {
			if !served.lists(to.Pattern) || served.has(to.Method, to.Pattern) {
				continue
			}
			name := mountPattern(to)
			if inMix := e.Method + " " + e.Route; inMix != name {
				name += ", the new address of the mix's " + inMix
			}
			perDay[name] += e.perDay
		}
	}
	if len(perDay) == 0 {
		return nil
	}
	var b strings.Builder
	for _, mount := range slices.SortedFunc(slices.Values(sortedKeys(perDay)), func(x, y string) int {
		return cmp.Or(cmp.Compare(perDay[y], perDay[x]), cmp.Compare(x, y))
	}) {
		fmt.Fprintf(&b, "\n  %s (%.0f requests a day)", mount, perDay[mount])
	}
	return fmt.Errorf("the server does not serve %d routes of the planned load, so the run sends none of it:%s\ngive a build that serves them, or leave each one out on purpose with -mix-change '%s <METHOD> <route>', by its address in the mix",
		len(perDay), b.String(), mixLeaveOutOp)
}

type addressNotServed struct {
	Address         string `json:"address"`
	Reason          string `json:"reason"`
	Sent            int64  `json:"sent"`
	NotServed       int64  `json:"not_served"`
	WarmupSent      int64  `json:"warmup_sent"`
	WarmupNotServed int64  `json:"warmup_not_served"`
}

type addressCount struct{ window, warmup int64 }

func (c *addressCount) add(in bool) {
	if in {
		c.window++
	} else {
		c.warmup++
	}
}

type addressSends struct {
	sent      addressCount
	notServed map[string]*addressCount
}

type addressLedger struct {
	mu sync.Mutex
	by map[string]*addressSends
}

func (l *addressLedger) add(address, reason string, in bool) (first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.by == nil {
		l.by = map[string]*addressSends{}
	}
	sends := l.by[address]
	if sends == nil {
		sends = &addressSends{notServed: map[string]*addressCount{}}
		l.by[address] = sends
	}
	sends.sent.add(in)
	if reason == "" {
		return false
	}
	count := sends.notServed[reason]
	if count == nil {
		count, first = &addressCount{}, true
		sends.notServed[reason] = count
	}
	count.add(in)
	return first
}

func (l *addressLedger) notServed() []addressNotServed {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []addressNotServed{}
	for address, sends := range l.by {
		for reason, count := range sends.notServed {
			out = append(out, addressNotServed{Address: address, Reason: reason, Sent: sends.sent.window, NotServed: count.window,
				WarmupSent: sends.sent.warmup, WarmupNotServed: count.warmup})
		}
	}
	slices.SortFunc(out, func(a, b addressNotServed) int {
		return cmp.Or(cmp.Compare(b.NotServed, a.NotServed), cmp.Compare(b.WarmupNotServed, a.WarmupNotServed), cmp.Compare(a.Address, b.Address), cmp.Compare(a.Reason, b.Reason))
	})
	return out
}

func addressForm(route mountedRoute, address string) string {
	_, query, _ := strings.Cut(address, "?")
	var names []string
	for pair := range strings.SplitSeq(query, "&") {
		if name, _, _ := strings.Cut(pair, "="); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return mountPattern(route)
	}
	slices.Sort(names)
	return mountPattern(route) + "?" + strings.Join(slices.Compact(names), "&")
}

func (mr *mixRun) countAddress(route mountedRoute, address string, in bool, res callResult) {
	if res.wrote == 0 {
		return
	}
	reason := ""
	if res.err == nil {
		reason = notServedBy(res.status, res.body)
	}
	form := addressForm(route, address)
	if !mr.addresses.add(form, reason, in) {
		return
	}
	during := "the warm-up"
	if in {
		during = "the measured window"
	}
	mr.lg.Printf("WARNING: the server does not serve %s (%s), first seen in %s: one such request in the measured window fails the run", form, reason, during)
}
