package main

import (
	"fmt"
	"strconv"
	"strings"
)

type mixChangeFlags []string

func (f *mixChangeFlags) String() string { return strings.Join(*f, "; ") }

func (f *mixChangeFlags) Set(v string) error {
	*f = append(*f, v)
	return nil
}

type mixChange struct {
	Text                 string  `json:"text"`
	Op                   string  `json:"op"`
	Share                float64 `json:"share"`
	Source               string  `json:"source"`
	Target               string  `json:"target"`
	Callers              string  `json:"callers,omitempty"`
	method, route, query string
}

func parseMixChange(text string) (mixChange, error) {
	f := strings.Fields(text)
	c := mixChange{Text: text}
	fail := func(why string) (mixChange, error) {
		return mixChange{}, fmt.Errorf("-mix-change %q: %s; give 'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>' or 'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>]'", text, why)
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
	default:
		return fail("it is neither an add nor a move")
	}
	if path, query, ok := strings.Cut(c.route, "?"); ok {
		c.route, c.query = path, query
	}
	if strings.Contains(c.Source, "?") {
		return fail("the source route names a query; a source is a route of the mix, by its pattern")
	}
	for _, kv := range rest {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case ok && k == "callers" && v != "":
			c.Callers = v
		case ok && k == "share" && c.Op == "add":
			share, err := strconv.ParseFloat(v, 64)
			if err != nil || !finite(share) || share <= 0 {
				return fail(fmt.Sprintf("share %q is not a number more than 0", v))
			}
			c.Share = share
		default:
			return fail(fmt.Sprintf("%q is not callers=<kind>%s", kv, map[bool]string{true: " or share=<f>"}[c.Op == "add"]))
		}
	}
	if c.Op == "add" && c.Share == 0 {
		return fail("an add needs share=<f>")
	}
	if classifyRoute(c.method, c.route).Family == familyNone {
		return fail(fmt.Sprintf("%s %s is no workload route of the classifier (families.go)", c.method, c.route))
	}
	c.Target = mixEntryName(c.method, c.route, c.query)
	return c, nil
}

func (s *mixSetup) apply(c mixChange) error {
	src := s.entry(c.Source)
	if src == nil {
		return fmt.Errorf("-mix-change %q: the source %s is no entry of the mix", c.Text, c.Source)
	}
	if src.poll {
		return fmt.Errorf("-mix-change %q: the answers poll follows the sessions, not a share", c.Text)
	}
	var srcRate float64
	for _, kind := range sortedKeys(src.rates) {
		srcRate += src.rates[kind]
	}
	shares := map[string]float64{}
	if srcRate > 0 {
		for kind, rate := range src.rates {
			shares[kind] = rate / srcRate
		}
	} else if src.source != nil {
		shares = callerShares(src.source)
	}
	kinds := sortedKeys(shares)
	if c.Callers != "" {
		if shares[c.Callers] <= 0 {
			return fmt.Errorf("-mix-change %q: %s has no callers of kind %s", c.Text, c.Source, c.Callers)
		}
		kinds = []string{c.Callers}
	}
	dst := s.entry(c.Target)
	if dst == nil {
		class := classifyRoute(c.method, c.route)
		dst = &mixEntry{Name: c.Target, Method: c.method, Route: c.route, Query: c.query, Family: class.Family, Kind: class.Kind,
			rates: map[string]float64{}, source: src.source}
		s.entries = append(s.entries, dst)
	}
	var fraction float64
	for _, kind := range kinds {
		fraction += c.Share * shares[kind]
		moved := c.Share * src.rates[kind]
		dst.rates[kind] += moved
		if c.Op == "move" {
			src.rates[kind] -= moved
		}
	}
	if fraction > 0 {
		perDay := src.perDay * fraction
		dst.perDay += perDay
		if c.Op == "move" {
			src.perDay -= perDay
		}
		for h := range src.perHour {
			perHour := src.perHour[h] * fraction
			dst.perHour[h] += perHour
			if c.Op == "move" {
				src.perHour[h] -= perHour
			}
		}
	}
	return nil
}
