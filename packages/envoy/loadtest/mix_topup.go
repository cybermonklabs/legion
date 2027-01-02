package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type mixTopUpSource struct {
	Day          string    `json:"day"`
	Hour         time.Time `json:"hour"`
	MixSHA256    string    `json:"mix_sha256"`
	CountsSHA256 string    `json:"counts_sha256"`
	CountSource  string    `json:"count_source"`
	Multiple     float64   `json:"multiple"`
}

type mixTopUpRoute struct {
	Method    string   `json:"method"`
	Route     string   `json:"route"`
	PerSecond float64  `json:"per_second"`
	Count     float64  `json:"count,omitempty"`
	Basis     mixBasis `json:"basis"`
	Entry     mixRoute `json:"entry"`
}

type mixTopUpDocument struct {
	Schema int             `json:"schema"`
	Source mixTopUpSource  `json:"source"`
	Routes []mixTopUpRoute `json:"routes"`
}

type mixTopUpInput struct {
	name, sha256 string
	doc          mixTopUpDocument
}

type mixTopUpRate struct {
	Method          string   `json:"method"`
	Route           string   `json:"route"`
	Basis           mixBasis `json:"basis"`
	MixPerSecond    float64  `json:"mix_per_second"`
	GivenPerSecond  float64  `json:"given_per_second"`
	PerSecond       float64  `json:"per_second"`
	Offered         int64    `json:"offered"`
	Sent            int64    `json:"sent"`
	LeftOut         string   `json:"left_out,omitempty"`
	Query           string   `json:"query,omitempty"`
	Note            string   `json:"note,omitempty"`
	TargetCapacity  *int     `json:"target_capacity,omitempty"`
	TargetShortfall *float64 `json:"target_shortfall,omitempty"`
}

type mixTopUpRecord struct {
	Name             string         `json:"name"`
	SHA256           string         `json:"sha256"`
	Source           mixTopUpSource `json:"source"`
	Routes           []mixTopUpRate `json:"routes"`
	LeftOutPerSecond float64        `json:"left_out_per_second"`
	LeftOutShare     float64        `json:"left_out_share"`
}

func readMixTopUp(path string) (*mixTopUpInput, error) {
	b, sha, err := neighbourProfileBytes(path)
	if err != nil {
		return nil, fmt.Errorf("-mix-top-up: %w", err)
	}
	var doc mixTopUpDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("-mix-top-up %s: %w", path, err)
	}
	if err := doc.check(); err != nil {
		return nil, fmt.Errorf("-mix-top-up %s: %w", path, err)
	}
	return &mixTopUpInput{name: filepath.Base(path), sha256: sha, doc: doc}, nil
}

func (d mixTopUpDocument) check() error {
	if d.Schema != 1 {
		return fmt.Errorf("schema is %d, not 1", d.Schema)
	}
	s := d.Source
	if s.Hour.IsZero() || !s.Hour.Equal(s.Hour.Truncate(time.Hour)) || s.Hour.Format("2006-01-02") != s.Day || s.Multiple != 10 || s.CountSource == "" {
		return fmt.Errorf("source must name its day, whole UTC hour, count_source and multiple 10")
	}
	seen := map[string]bool{}
	for _, r := range d.Routes {
		name := r.Method + " " + r.Route
		if seen[name] {
			return fmt.Errorf("%s is named twice", name)
		}
		seen[name] = true
		if !finite(r.PerSecond) || r.PerSecond <= 0 {
			return fmt.Errorf("%s per_second must be a positive finite number, not %g", name, r.PerSecond)
		}
		if r.Method == "" || !strings.HasPrefix(r.Route, "/") || strings.ContainsAny(r.Route, "? \t\r\n") {
			return fmt.Errorf("%s must name a method and route pattern without a query", name)
		}
		if r.Basis != mixBasisExact && r.Basis != mixBasisSample {
			return fmt.Errorf("%s basis must be exact or sample", name)
		}
		if r.Entry.Method != r.Method || r.Entry.Route != r.Route {
			return fmt.Errorf("%s entry must describe the same method and route", name)
		}
	}
	return nil
}

func (s *mixSetup) applyTopUp() error {
	in := s.opt.topUp
	if in == nil || len(in.doc.Routes) == 0 {
		return nil
	}
	s.topUp = &mixTopUpRecord{Name: in.name, SHA256: in.sha256, Source: in.doc.Source}
	share := cmp.Or(s.opt.share, 1)
	var refused []string
	for i := range in.doc.Routes {
		r := in.doc.Routes[i]
		r.PerSecond *= share
		if slices.ContainsFunc(s.leftOut, func(l mixLeftOut) bool { return l.Name == r.Method+" "+r.Route && l.Why == mixLeftOutOnPurpose }) {
			s.topUp.Routes = append(s.topUp.Routes, mixTopUpRate{Method: r.Method, Route: r.Route, Basis: r.Basis, GivenPerSecond: in.doc.Routes[i].PerSecond, LeftOut: mixLeftOutOnPurpose})
			s.topUp.LeftOutPerSecond += r.PerSecond
			continue
		}
		var templates []*mixEntry
		var baseline float64
		note := ""
		for _, e := range s.recorded() {
			if e.part != nil && e.part.from == r.Method+" "+r.Route {
				e.finish()
				baseline += e.total
				note = "a -mix-change sends requests of this route as " + e.Name + ", and offered and sent do not count them"
				continue
			}
			if e.Method == r.Method && e.Route == r.Route && !e.toppedUp && !e.oneProject {
				e.finish()
				baseline += e.total
				if !e.closes && (e.part == nil || e.part.from == "") {
					templates = append(templates, e)
				}
			}
		}
		line := mixTopUpRate{Method: r.Method, Route: r.Route, Basis: r.Basis, MixPerSecond: baseline, GivenPerSecond: in.doc.Routes[i].PerSecond, PerSecond: math.Max(baseline, r.PerSecond), Note: note}
		if r.Route == "/api/v1/me/answers" {
			line.Query = "limit=50, offset=0 (server defaults; source query values unavailable)"
		}
		if r.Entry.Family == familyWebsockets && (s.liveOpens == nil || s.liveOpens.Route != r.Route) {
			for _, own := range s.doc.Routes {
				if own.Method == r.Method && own.Route == r.Route {
					baseline = s.perSecond(own.RequestsPerDay, own.RequestsPerHour) * s.opt.multiple()
				}
			}
			line.MixPerSecond, line.PerSecond = baseline, baseline
			if baseline >= r.PerSecond {
				line.Note = "sockets follow the session multiple"
				s.topUp.Routes = append(s.topUp.Routes, line)
				continue
			}
		}
		absent := len(templates) == 0
		start := len(s.entries)
		if absent {
			s.addRouteEntries(&in.doc.Routes[i].Entry)
			templates = slices.Clone(s.entries[start:])
			s.entries = s.entries[:start]
		}
		var why []string
		if classifyRoute(r.Method, r.Route).Family == familyNone {
			why = append(why, "no workload route")
		}
		for _, e := range templates {
			if e == s.liveOpens {
				continue
			}
			if gap := s.gap(e); gap != "" {
				why = append(why, gap)
			}
		}
		if len(why) > 0 {
			reason := strings.Join(why, "; ")
			perDay := in.doc.Routes[i].PerSecond / in.doc.Source.Multiple * mixDay.Seconds()
			if perDay > mixRefuseAbove {
				refused = append(refused, fmt.Sprintf("%s %s (%g requests/s given): %s", r.Method, r.Route, r.PerSecond, reason))
			} else {
				line.LeftOut, line.PerSecond = reason, 0
				s.topUp.LeftOutPerSecond += r.PerSecond
				s.leftOut = append(s.leftOut, mixLeftOut{Name: r.Method + " " + r.Route, RequestsPerDay: perDay, Why: fmt.Sprintf("top-up %g requests/s: %s", r.PerSecond, reason)})
			}
			s.topUp.Routes = append(s.topUp.Routes, line)
			continue
		}
		added := max(0, r.PerSecond-baseline)
		var weight float64
		for _, e := range templates {
			weight += e.total
		}
		useDay := weight == 0
		if useDay {
			for _, e := range templates {
				weight += e.perDay
			}
		}
		if s.liveOpens != nil && len(templates) == 1 && templates[0] == s.liveOpens {
			if added > 0 {
				refused = append(refused, fmt.Sprintf("%s %s (%g requests/s given): socket arrivals cannot take another caller mix", r.Method, r.Route, r.PerSecond))
			}
			s.topUp.Routes = append(s.topUp.Routes, line)
			continue
		}
		if added > 0 {
			for _, base := range templates {
				part := 1 / float64(len(templates))
				if weight > 0 {
					part = base.total / weight
					if useDay {
						part = base.perDay / weight
					}
				}
				source := *base.source
				if absent {
					source = r.Entry
				} else {
					source.CallerKinds, source.Peers, source.Statuses = r.Entry.CallerKinds, r.Entry.Peers, r.Entry.Statuses
					source.NotModifiedShare, source.Conditional = r.Entry.NotModifiedShare, r.Entry.Conditional
				}
				e := s.addEntry(&source, base.Query, added*part, added*part*mixDay.Seconds()/s.opt.multiple(), mixHours{})
				e.Name = base.Name + " (top-up)"
				e.poll, e.toppedUp = base.poll || source.Family == familyAnswersPoll, true
				e.finish()
				if e.poll {
					s.pollsPerSecond += e.total
				}
			}
		}
		s.topUp.Routes = append(s.topUp.Routes, line)
	}
	if len(refused) > 0 {
		return fmt.Errorf("the top-up holds routes the replay cannot send:\n  %s", strings.Join(refused, "\n  "))
	}
	return nil
}

func (s *mixSetup) addRouteEntries(r *mixRoute) {
	if forms := routeForms[r.Method+" "+r.Route]; len(forms) > 0 && len(r.Forms) > 0 {
		for _, form := range forms {
			for _, counted := range r.Forms {
				if counted.Form == form.Name {
					s.addEntry(r, form.Query, s.perSecond(counted.PerDay, counted.PerHour)*s.opt.multiple(), counted.PerDay, counted.PerHour)
				}
			}
		}
		return
	}
	s.addEntry(r, "", s.perSecond(r.RequestsPerDay, r.RequestsPerHour)*s.opt.multiple(), r.RequestsPerDay, r.RequestsPerHour)
}

func (s *mixSetup) topUpRecord(seconds float64) *mixTopUpRecord {
	if s.topUp == nil {
		return nil
	}
	out := *s.topUp
	out.Routes = slices.Clone(out.Routes)
	var total float64
	for _, e := range s.recorded() {
		total += e.total
	}
	if total+out.LeftOutPerSecond > 0 {
		out.LeftOutShare = out.LeftOutPerSecond / (total + out.LeftOutPerSecond)
	}
	for i := range out.Routes {
		r := &out.Routes[i]
		mount := r.Method + " " + r.Route
		spec, pooled := mixTargetSpecs[mount]
		pool := s.pools.targets[mount]
		if r.LeftOut != "" || !pooled || !spec.once || pool == nil || seconds <= 0 {
			continue
		}
		pool.mu.Lock()
		capacity := 0
		for _, target := range pool.held {
			if writable(target, spec) && !pool.used[target.identity()] {
				capacity++
			}
		}
		pool.mu.Unlock()
		var wanted float64
		for _, entry := range s.entries {
			if entry.Method+" "+entry.Route == mount {
				fraction := 1.0
				if !spec.noRefusal {
					fraction -= refusedShare(entry.source)
				}
				wanted += entry.total * seconds * fraction
			}
		}
		r.TargetCapacity, r.TargetShortfall = &capacity, new(max(0, wanted-float64(capacity)))
	}
	return &out
}

func (s *mixSetup) replayRoutes() []mixRoute {
	if s.opt.topUp == nil {
		return s.doc.Routes
	}
	routes := slices.Clone(s.doc.Routes)
	for _, r := range s.opt.topUp.doc.Routes {
		if !slices.ContainsFunc(routes, func(e mixRoute) bool { return e.Method == r.Method && e.Route == r.Route }) {
			routes = append(routes, r.Entry)
		}
	}
	return routes
}

func (s *mixSetup) plannedLoadSeconds(duration time.Duration) float64 {
	if s.opt.schedule == nil {
		return duration.Seconds()
	}
	var seconds float64
	for _, minute := range s.scheduleRecord(duration).Minutes {
		seconds += minute.Seconds * minute.Factor
	}
	return seconds
}

func renderTopUpMarkdown(b *strings.Builder, r *mixTopUpRecord) {
	if r == nil {
		return
	}
	fmt.Fprintf(b, "\n## Route top-up\n\nFile `%s`, SHA-256 `%s`. Source %s, %s, at multiple %g (%s).\n\n", r.Name, r.SHA256, r.Source.Day, r.Source.Hour.UTC().Format(time.RFC3339), r.Source.Multiple, r.Source.CountSource)
	fmt.Fprintln(b, "The rate multiple and load floors use the original mix alone. Rates below are requests per second after the multiple.")
	fmt.Fprintln(b, "\n| Route | Basis | Mix | Given | Offered rate | Offered | Sent | Left out |")
	fmt.Fprintln(b, "| --- | --- | ---: | ---: | ---: | ---: | ---: | --- |")
	for _, route := range r.Routes {
		fmt.Fprintf(b, "| %s %s | %s | %.9g | %.9g | %.9g | %d | %d | %s |\n", route.Method, route.Route, route.Basis, route.MixPerSecond, route.GivenPerSecond, route.PerSecond, route.Offered, route.Sent, route.LeftOut)
	}
	for _, route := range r.Routes {
		if route.Query != "" || route.Note != "" {
			fmt.Fprintf(b, "\n%s %s: %s %s.\n", route.Method, route.Route, route.Query, route.Note)
		}
		if route.TargetShortfall != nil && *route.TargetShortfall > 0 {
			fmt.Fprintf(b, "\n%s %s: target pool holds %d unused targets, short by %.9g requests over the planned load.\n", route.Method, route.Route, *route.TargetCapacity, *route.TargetShortfall)
		}
	}
	fmt.Fprintf(b, "\nLeft out: %.9g requests/s, %.6g of the hour's requested traffic.\n", r.LeftOutPerSecond, r.LeftOutShare)
}
