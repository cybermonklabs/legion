package main

import (
	"context"
	_ "embed"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const defaultRouteMixName = "routes-2026-10-26-1719Z.txt"

//go:embed routes-2026-10-26-1719Z.txt
var defaultRouteMixText string

type route struct {
	Name        string
	Weight      float64
	Caller      string
	Identity    identity
	Conditional bool
	Trees       bool
	Template    string
	holes       []string
	lits        []string
	need        loopNeed
	clock       clock.Clock
}

// treesWord ends a route line that sends Dispatch-Trees: 1, the web app's ask for display trees.
const treesWord = "trees"

type identity string

const (
	identityPerson identity = "person"
	identityAgent  identity = "agent"
	identityToken  identity = "token"
)

var routePeople = len(listSeedSizes().People)

type routeMix struct {
	Source string
	Routes []route
	total  float64
}

type routeMixError struct {
	Source string
	Line   int
	Reason string
}

func (e *routeMixError) Error() string {
	return fmt.Sprintf("route mix %s line %d: %s", e.Source, e.Line, e.Reason)
}

type pollsSource struct {
	name   string
	values func(*pollsSeed) []string
}

var pollsPlaceholders = []pollsSource{
	{"qmap_doc_blocks", func(ps *pollsSeed) []string { return ps.QmapDocBlocks }},
	{"qmap_doc_copies", func(ps *pollsSeed) []string { return ps.QmapDocCopies }},
	{"qmap_doc_plain", func(ps *pollsSeed) []string { return ps.QmapDocPlain }},
	{"qmap_ask", func(ps *pollsSeed) []string { return ps.QmapAsk }},
	{"qmap_comment", func(ps *pollsSeed) []string { return ps.QmapComment }},
	{"qmap_message", func(ps *pollsSeed) []string { return ps.QmapMessage }},
	{"answers_session_empty", func(ps *pollsSeed) []string { return ps.AnswersSessionEmpty }},
	{"answers_session_full", func(ps *pollsSeed) []string { return ps.AnswersSessionFull }},
}

func pollsSourceOf(name string) *pollsSource {
	for i := range pollsPlaceholders {
		if pollsPlaceholders[i].name == name {
			return &pollsPlaceholders[i]
		}
	}
	return nil
}

var routePlaceholders = func() []string {
	names := []string{"key", "project", "artifact_id", "key_ref", "event_head", "roster_middle",
		"roster_end", "part_artifact_id", "part_slug", "review_page_artifact_id",
		"review_index_artifact_id", "search_term", "status_term"}
	for _, p := range pollsPlaceholders {
		names = append(names, p.name)
	}
	return names
}()

const eventHeadHole = "event_head"

const (
	rosterMiddleHole = "roster_middle"
	rosterEndHole    = "roster_end"
	rosterMiddleBack = rosterFrontSpreadMs / 2 * time.Millisecond
	rosterEndBack    = (rosterFrontFixtureLagMs + rosterFrontSpreadMs) * time.Millisecond
)

const rosterPositionLayout = "2006-01-02T15:04:05.000Z07:00"

var loopPlaceholders = map[string]loopNeed{
	"artifact_id":              loopNeedPart,
	"part_artifact_id":         loopNeedPart,
	"part_slug":                loopNeedPart,
	"review_page_artifact_id":  loopNeedReviewPage,
	"review_index_artifact_id": loopNeedReviewIndex,
	"search_term":              loopNeedAny,
	"status_term":              loopNeedAny,
}

var seedPlaceholders = []string{"key", "project", "artifact_id", "key_ref"}

func loadRouteMix(path string) (routeMix, error) {
	if path == "" {
		return parseRouteMix(defaultRouteMixName+" (embedded)", defaultRouteMixText)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return routeMix{}, fmt.Errorf("read route mix: %w", err)
	}
	return parseRouteMix(path, string(b))
}

func parseRouteMix(source, text string) (routeMix, error) {
	m := routeMix{Source: source}
	seen := map[string]int{}
	for i, line := range strings.Split(text, "\n") {
		n := i + 1
		fail := func(format string, args ...any) (routeMix, error) {
			return routeMix{}, &routeMixError{Source: source, Line: n, Reason: fmt.Sprintf(format, args...)}
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 5 && len(f) != 6 {
			return fail("has %d fields, want 5 or 6: <weight> <caller> <person|agent|token> <GET|GET-IF> <path template> [trees]", len(f))
		}
		if len(f) == 6 && f[5] != treesWord {
			return fail("%q after the path template is not %s", f[5], treesWord)
		}
		w, err := strconv.ParseFloat(f[0], 64)
		if err != nil || !finite(w) || w <= 0 {
			return fail("weight %q is not a positive number", f[0])
		}
		ident := identity(f[2])
		switch ident {
		case identityPerson, identityAgent, identityToken:
		default:
			return fail("identity %q is none of person, agent and token", f[2])
		}
		if f[3] != http.MethodGet && f[3] != conditionalMethod {
			return fail("method %q is refused: only GET and %s routes are requests (writes are the event generator's)", f[3], conditionalMethod)
		}
		lits, holes, err := checkTemplate(f[4])
		if err != nil {
			return fail("%v", err)
		}
		need, err := templateNeed(holes)
		if err != nil {
			return fail("%v", err)
		}
		r := route{Name: f[1] + " " + f[3] + " " + f[4], Weight: w, Caller: f[1], Identity: ident,
			Conditional: f[3] == conditionalMethod, Trees: len(f) == 6, Template: f[4], holes: holes, lits: lits, need: need}
		if first, dup := seen[r.Name]; dup {
			return fail("repeats route %q of line %d", r.Name, first)
		}
		seen[r.Name] = n
		m.Routes = append(m.Routes, r)
		m.total += w
	}
	if len(m.Routes) == 0 {
		return routeMix{}, fmt.Errorf("route mix %s has no routes", source)
	}
	return m, nil
}

func checkTemplate(t string) (lits, holes []string, err error) {
	if !strings.HasPrefix(t, "/") {
		return nil, nil, fmt.Errorf("path template %q does not start with /", t)
	}
	rest := t
	for {
		open := strings.IndexAny(rest, "{}")
		if open < 0 {
			return append(lits, rest), holes, nil
		}
		if rest[open] == '}' {
			return nil, nil, fmt.Errorf("path template %q has a } with no {", t)
		}
		end := strings.IndexByte(rest[open:], '}')
		if end < 0 {
			return nil, nil, fmt.Errorf("path template %q has an unclosed {", t)
		}
		name := rest[open+1 : open+end]
		if !slices.Contains(routePlaceholders, name) {
			return nil, nil, fmt.Errorf("unknown placeholder {%s}; placeholders are {%s}", name, strings.Join(routePlaceholders, "}, {"))
		}
		lits = append(lits, rest[:open])
		holes = append(holes, name)
		rest = rest[open+end+1:]
	}
}

func templateNeed(holes []string) (loopNeed, error) {
	need, from := loopNeedAny, ""
	for _, name := range holes {
		h, ok := loopPlaceholders[name]
		if !ok || h == loopNeedAny {
			continue
		}
		if need != loopNeedAny && h != need {
			return loopNeedAny, fmt.Errorf("uses {%s} and {%s}, which need different records of one proposal; a route reads one", from, name)
		}
		need, from = h, name
	}
	return need, nil
}

func (r route) usesPolls() bool {
	for _, name := range r.holes {
		if pollsSourceOf(name) != nil {
			return true
		}
	}
	return false
}

func (m routeMix) usesPolls() bool {
	for _, rt := range m.Routes {
		if rt.usesPolls() {
			return true
		}
	}
	return false
}

func checkRouteMixSeed(m routeMix, ls *loopSeed) error {
	for _, rt := range m.Routes {
		for _, name := range rt.holes {
			if ls != nil && pollsSourceOf(name) != nil {
				return fmt.Errorf("route mix %s: %s uses {%s}, which polls-seed.json fills and cannot be used with -loop-seed", m.Source, rt.Name, name)
			}
			need, drawn := loopPlaceholders[name]
			if !drawn {
				continue
			}
			if ls == nil {
				if slices.Contains(seedPlaceholders, name) {
					continue
				}
				return fmt.Errorf("route mix %s: %s uses {%s}, which only the loop's own seed fills: give -loop-seed", m.Source, rt.Name, name)
			}
			if ls.servingProposals(need) == 0 {
				return fmt.Errorf("route mix %s: %s uses {%s}, and no proposal of the loop seed holds %s", m.Source, rt.Name, name, loopNeedNames[need])
			}
		}
	}
	return nil
}

func checkRouteMixPolls(m routeMix, ps *pollsSeed) error {
	for _, rt := range m.Routes {
		for _, name := range rt.holes {
			if pollsSourceOf(name) == nil {
				continue
			}
			if ps == nil {
				return fmt.Errorf("route mix %s: %s uses {%s}, which only polls-seed.json fills: run `stack.sh seed --polls` or give -polls-seed", m.Source, rt.Name, name)
			}
			if len(ps.values(name)) == 0 {
				return fmt.Errorf("route mix %s: %s uses {%s}, and polls-seed.json holds no ids for %s", m.Source, rt.Name, name, name)
			}
		}
	}
	return nil
}

func (r route) render(is seedIssue, project, eventHead string) string {
	var b strings.Builder
	b.Grow(len(r.Template) + 64)
	for i, lit := range r.lits {
		b.WriteString(lit)
		if i >= len(r.holes) {
			break
		}
		switch name := r.holes[i]; name {
		case "key":
			b.WriteString(is.Key)
		case "project":
			b.WriteString(project)
		case "artifact_id":
			b.WriteString(is.ArtifactID)
		case "key_ref":
			b.WriteString(url.QueryEscape("dispatch://" + is.Key))
		case eventHeadHole:
			b.WriteString(eventHead)
		case rosterMiddleHole:
			b.WriteString(r.rosterPosition(rosterMiddleBack))
		case rosterEndHole:
			b.WriteString(r.rosterPosition(rosterEndBack))
		default:
			b.WriteString("{" + name + "}")
		}
	}
	return b.String()
}

func (r route) rosterPosition(back time.Duration) string {
	clk := r.clock
	if clk == nil {
		clk = clock.Real()
	}
	return clk.Now().Add(-back).UTC().Format(rosterPositionLayout) + ","
}

func (r route) renderPolls(is seedIssue, project string, ps *pollsSeed, rng *rand.Rand, eventHead string) string {
	var b strings.Builder
	b.Grow(len(r.Template) + 64)
	for i, lit := range r.lits {
		b.WriteString(lit)
		if i >= len(r.holes) {
			break
		}
		name := r.holes[i]
		switch name {
		case "key":
			b.WriteString(is.Key)
		case "project":
			b.WriteString(project)
		case "artifact_id":
			b.WriteString(is.ArtifactID)
		case "key_ref":
			b.WriteString(url.QueryEscape("dispatch://" + is.Key))
		case eventHeadHole:
			b.WriteString(eventHead)
		case rosterMiddleHole:
			b.WriteString(r.rosterPosition(rosterMiddleBack))
		case rosterEndHole:
			b.WriteString(r.rosterPosition(rosterEndBack))
		default:
			if vals := ps.values(name); len(vals) > 0 {
				b.WriteString(vals[rng.IntN(len(vals))])
			}
		}
	}
	return b.String()
}

func (r route) renderLoop(ls *loopSeed, at int, rng *rand.Rand, eventHead string) string {
	pr := &ls.Proposals[at]
	var part loopSeedPart
	if n := len(pr.Parts); n > 0 {
		part = pr.Parts[rng.IntN(n)]
	}
	page := ""
	if n := len(pr.ReviewPages); n > 0 {
		page = pr.ReviewPages[rng.IntN(n)].ArtifactID
	}
	search, status := ls.searchTerm(rng), ls.statusTerm(rng)
	var b strings.Builder
	b.Grow(len(r.Template) + 64)
	for i, lit := range r.lits {
		b.WriteString(lit)
		if i >= len(r.holes) {
			break
		}
		switch r.holes[i] {
		case "key":
			b.WriteString(pr.Key)
		case "project":
			b.WriteString(ls.Project)
		case "artifact_id", "part_artifact_id":
			b.WriteString(part.ArtifactID)
		case "key_ref":
			b.WriteString(url.QueryEscape("dispatch://" + pr.Key))
		case "part_slug":
			b.WriteString(part.Slug)
		case "review_page_artifact_id":
			b.WriteString(page)
		case "review_index_artifact_id":
			b.WriteString(pr.ReviewIndex)
		case "search_term":
			b.WriteString(search)
		case "status_term":
			b.WriteString(status)
		case eventHeadHole:
			b.WriteString(eventHead)
		case rosterMiddleHole:
			b.WriteString(r.rosterPosition(rosterMiddleBack))
		case rosterEndHole:
			b.WriteString(r.rosterPosition(rosterEndBack))
		}
	}
	return b.String()
}

func routesAny(match func(route) bool, mixes ...routeMix) bool {
	for _, m := range mixes {
		if slices.ContainsFunc(m.Routes, match) {
			return true
		}
	}
	return false
}

func readEventHead(ctx context.Context, pgURL string) (string, error) {
	h := &eventHead{url: pgURL}
	defer h.close()
	head, err := h.read(ctx)
	if err != nil {
		return "", fmt.Errorf("read the event log's head for {%s}: %w", eventHeadHole, err)
	}
	return strconv.FormatInt(head, 10), nil
}
func (m routeMix) pick(x float64) *route {
	x *= m.total
	for i := range m.Routes {
		if x < m.Routes[i].Weight {
			return &m.Routes[i]
		}
		x -= m.Routes[i].Weight
	}
	return &m.Routes[len(m.Routes)-1]
}
