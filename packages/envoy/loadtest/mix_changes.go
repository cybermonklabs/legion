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

const mixChangeForms = "'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>', " +
	"'add " + mixSpecRoute + "|" + mixBoardMoveRoute + " like <METHOD> <route> [callers=<kind>] one-project[=<KEY>] per-hour=<n>|share=<f>' or " +
	"'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>]'"

type mixChange struct {
	Text                 string         `json:"text"`
	Op                   string         `json:"op"`
	Share                float64        `json:"share"`
	PerHour              float64        `json:"per_hour,omitempty"`
	Source               string         `json:"source"`
	Target               string         `json:"target"`
	Callers              string         `json:"callers,omitempty"`
	OneProject           *mixOneProject `json:"one_project,omitempty"`
	method, route, query string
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
			return fail(fmt.Sprintf("%q is not callers=<kind>%s", kv, map[bool]string{true: ", share=<f>, per-hour=<n> or one-project[=<KEY>]"}[c.Op == "add"]))
		}
	}
	if c.Op == "add" {
		if why := c.addGap(); why != "" {
			return fail(why)
		}
	}
	if classifyRoute(c.method, c.route).Family == familyNone {
		return fail(fmt.Sprintf("%s %s is no workload route of the classifier (families.go)", c.method, c.route))
	}
	c.Target = mixEntryName(c.method, c.route, c.query)
	if c.OneProject != nil {
		c.Target = mixOneProjectNames[c.Target]
	}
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
	kinds := sortedKeys(src.callerDays)
	if c.Callers != "" {
		if src.callerDays[c.Callers] <= 0 {
			return fmt.Errorf("-mix-change %q: %s has no callers of kind %s", c.Text, c.Source, c.Callers)
		}
		kinds = []string{c.Callers}
	}
	dst := s.entry(c.Target)
	if dst == nil {
		class := classifyRoute(c.method, c.route)
		dst = &mixEntry{Name: c.Target, Method: c.method, Route: c.route, Query: c.query, Family: class.Family, Kind: class.Kind,
			rates: map[string]float64{}, callerDays: map[string]float64{}, callerHours: map[string]mixHours{}, source: src.source, oneProject: c.OneProject != nil}
		s.entries = append(s.entries, dst)
	}
	if c.PerHour > 0 {
		return s.applyPerHour(c, src, dst, kinds)
	}
	for _, kind := range kinds {
		moved := c.Share * src.rates[kind]
		perDay := c.Share * src.callerDays[kind]
		dst.rates[kind] += moved
		dst.callerDays[kind] += perDay
		dst.perDay += perDay
		srcHours, dstHours := src.callerHours[kind], dst.callerHours[kind]
		for h, n := range srcHours {
			perHour := c.Share * n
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
	return nil
}

func (c mixChange) reportText() string {
	callers := "every caller kind"
	if c.Callers != "" {
		callers = "callers of kind " + c.Callers
	}
	switch {
	case c.Op == "move":
		return fmt.Sprintf("%s: share %g of %s's requests from %s moved to %s", c.Text, c.Share, c.Source, callers, c.Target)
	case c.PerHour > 0:
		return fmt.Sprintf("%s: %s added at %g requests an hour from %s, shared as %s's; -share multiplies this rate and -rate-multiple does not; the project is %s",
			c.Text, c.Target, c.PerHour, callers, c.Source, c.OneProject.text())
	case c.OneProject != nil:
		return fmt.Sprintf("%s: %s added at share %g of %s's requests from %s; the project is %s", c.Text, c.Target, c.Share, c.Source, callers, c.OneProject.text())
	}
	return fmt.Sprintf("%s: %s added at share %g of %s's requests from %s", c.Text, c.Target, c.Share, c.Source, callers)
}
