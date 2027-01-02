package main

import (
	"context"
	_ "embed"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

const defaultRouteMixName = "routes-2026-10-26-1719Z.txt"

//go:embed routes-2026-10-26-1719Z.txt
var defaultRouteMixText string

type route struct {
	Name        string
	Weight      float64
	Caller      string
	Identity    requestReader
	Trees       bool
	Conditional bool
	Group       int
	Readers     int
	person      string
	Template    string
	holes       []string
	lits        []string
	need        loopNeed
	form        *routeForm
	issueList   map[string]string
	cursor      *changedAfterLine
	cycle       *formCycle
	due         float64
	value       string
	seedIDs     *routeSeedIDs
	laterPages  []laterPage
}

type requestReader string

const (
	identityPerson requestReader = "person"
	identityAgent  requestReader = "agent"
	identityToken  requestReader = "token"
)

const routePeople = 7

func routePerson(n int) string { return fmt.Sprintf("person-%d", n) }

func isPersonLogin(login string) bool {
	n, ok := strings.CutPrefix(login, "person-")
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

type routeMix struct {
	Source string
	Routes []route
	total  float64
	groups []float64
	inTurn bool
}

const groupMarker = "group="

func (m routeMix) groupCount() int { return max(0, len(m.groups)-1) }

func parseGroupMarker(word string) (int, error) {
	value := strings.TrimPrefix(word, groupMarker)
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || strconv.Itoa(n) != value {
		return 0, fmt.Errorf("group marker %q is not %s<n>, n a whole number from 1 with no sign or leading zero", word, groupMarker)
	}
	return n, nil
}

const readersMarker = "readers="

func parseReadersMarker(word string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(word, readersMarker))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("readers marker %q is not %s<n>, n a whole number from 1", word, readersMarker)
	}
	return n, nil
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
	names := []string{"key", "project", "artifact_id", "key_ref", eventHeadHole, laterPageHole,
		"part_artifact_id", "part_slug", "review_page_artifact_id", "review_index_artifact_id",
		"search_term", "status_term"}
	for _, p := range pollsPlaceholders {
		names = append(names, p.name)
	}
	for _, field := range routeSeedPlaceholders {
		names = append(names, field.name)
	}
	return append(names, issueListPlaceholders...)
}()

const (
	eventHeadHole = "event_head"
	laterPageHole = "later_page"
)

var laterPageQuery = fmt.Sprintf("limit=%d&offset={%s}", listPageRows, laterPageHole)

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

func (m routeMix) withoutAgentLists() (routeMix, error) {
	kept := m
	kept.Routes, kept.total, kept.groups = nil, 0, make([]float64, len(m.groups))
	for _, r := range m.Routes {
		if path, _, _ := strings.Cut(r.Template, "?"); path == "/api/v1/agents" || path == "/api/v2/agents" {
			continue
		}
		kept.Routes = append(kept.Routes, r)
		kept.total += r.Weight
		kept.groups[r.Group] += r.Weight
	}
	if len(kept.Routes) == 0 {
		return routeMix{}, fmt.Errorf("route mix %s reads only the agents lists, which -without-role-service leaves out", m.Source)
	}
	for g := 1; g < len(kept.groups); g++ {
		if kept.groups[g] == 0 {
			return routeMix{}, fmt.Errorf("route mix %s: group %d reads only the agents lists, which -without-role-service leaves out", m.Source, g)
		}
	}
	return kept, nil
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
		group, readers := 0, 0
		if last := len(f) - 1; last >= 5 && strings.HasPrefix(f[last], readersMarker) {
			r, err := parseReadersMarker(f[last])
			if err != nil {
				return fail("%v", err)
			}
			readers, f = r, f[:last]
		}
		if last := len(f) - 1; last >= 5 && strings.HasPrefix(f[last], groupMarker) {
			g, err := parseGroupMarker(f[last])
			if err != nil {
				return fail("%v", err)
			}
			group, f = g, f[:last]
		}
		if len(f) < 5 || len(f) > 8 {
			return fail("has %d fields besides a group marker, want 5 to 8: <weight> <caller> <person|person:<login>|agent|token> <GET|GET-IF> <path template> [trees | identity|gzip [trees] [cycle-priority|cycle-advances] [%s]] [%s<n>|%s<n>]", len(f), wholeWord, groupMarker, readersMarker)
		}
		if i := slices.IndexFunc(f[5:], func(word string) bool { return strings.HasPrefix(word, groupMarker) }); i >= 0 {
			return fail("has the group marker %q before its last word: a row's group marker is its last word", f[5+i])
		}
		w, err := strconv.ParseFloat(f[0], 64)
		if err != nil || !finite(w) || w < 0 || (w == 0) != (readers > 0) {
			return fail("weight %q is not a positive number, or 0 on a row of %s<n>, which no schedule sends", f[0], readersMarker)
		}
		ident, person := requestReader(f[2]), ""
		if login, fixed := strings.CutPrefix(f[2], string(identityPerson)+":"); fixed {
			if !isPersonLogin(login) {
				return fail("identity %q names no login of the stack's people: person:<login> takes a login person-<n>", f[2])
			}
			ident, person = identityPerson, login
		}
		switch ident {
		case identityPerson, identityAgent, identityToken:
		default:
			return fail("identity %q is none of person, person:<login>, agent and token", f[2])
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
		options := f[5:]
		trees := len(options) == 1 && options[0] == treesWord
		if trees {
			options = nil
		}
		form, err := parseRouteForm(f[1], options)
		if err != nil {
			return fail("%v", err)
		}
		whole := form != nil && form.whole
		switch {
		case whole && templateForm(f[4]).route != issueListV1Route:
			return fail("%s is read of %s alone, whose lists are counted by SQL", wholeWord, issueListV1Route)
		case whole && slices.ContainsFunc(holes, isPagingHole):
			return fail("a row that names %s reads one list or one page of it, and takes no paging placeholder", wholeWord)
		case readers > 0 && !whole:
			return fail("%s<n> marks a row that names %s", readersMarker, wholeWord)
		case readers > 0:
			form.perSecond = slowReaderBytes
		}
		if slices.Contains(holes, laterPageHole) && (!strings.Contains(f[4], laterPageQuery) || !slices.Contains(holes, "key") && !slices.Contains(holes, "key_ref")) {
			return fail("{%s} is a page after the first of an issue's list: its row names {key} or {key_ref}, and pages by %s", laterPageHole, laterPageQuery)
		}
		conditional := f[3] == conditionalMethod
		if conditional && form != nil {
			return fail("%s cannot use an issue-list form. Use GET for explicit encoding and value cycles.", conditionalMethod)
		}
		if conditional {
			if at := slices.IndexFunc(holes, isPagingHole); at >= 0 {
				return fail("%s cannot use dynamic paging placeholder {%s}. Use GET for issue-list paging.", conditionalMethod, holes[at])
			}
		}
		r := route{Name: f[1] + " " + f[3] + " " + f[4], Weight: w, Caller: f[1], Identity: ident, Trees: trees, Group: group, Readers: readers, person: person,
			Conditional: conditional, Template: f[4], holes: holes, lits: lits, need: need, form: form}
		if err := r.initCycle(); err != nil {
			return fail("%v", err)
		}
		if first, dup := seen[r.Name]; dup {
			return fail("repeats route %q of line %d", r.Name, first)
		}
		seen[r.Name] = n
		if w > 0 {
			_, phase := math.Modf(float64(len(m.Routes)) * math.Phi)
			r.due = phase / w
		}
		m.inTurn = m.inTurn || whole
		m.Routes = append(m.Routes, r)
		m.total += w
		if group >= len(m.groups) {
			m.groups = append(m.groups, make([]float64, group+1-len(m.groups))...)
		}
		m.groups[group] += w
	}
	if m.total == 0 {
		return routeMix{}, fmt.Errorf("route mix %s has no routes", source)
	}
	if m.inTurn && m.groupCount() > 0 {
		return routeMix{}, fmt.Errorf("route mix %s: a mix with a row that names %s takes its rows in turn throughout, and none is in a group", source, wholeWord)
	}
	for g := 1; g < len(m.groups); g++ {
		if !slices.ContainsFunc(m.Routes, func(r route) bool { return r.Group == g }) {
			return routeMix{}, fmt.Errorf("route mix %s: group %d has no row, and its groups run one after another from group 1", source, g)
		}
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

const (
	issueSubscribersRoute    = "/issues/{key}/subscribers"
	documentSubscribersRoute = "/artifacts/{doc_id}/subscribers"
)

func (r route) reads(path string) bool {
	return strings.HasSuffix(routeTemplatePath(r.Template), path)
}

func bindRouteSeedIDs(m routeMix, seedPath string) error {
	var ids *routeSeedIDs
	for i := range m.Routes {
		rt := &m.Routes[i]
		for _, hole := range rt.holes {
			if !isRouteSeedID(hole) {
				continue
			}
			if seedPath == "" {
				return fmt.Errorf("route mix %s: %s uses {%s}, which needs IDs beside seed.json, not a loop seed", m.Source, rt.Name, hole)
			}
			if ids == nil {
				path := filepath.Join(filepath.Dir(seedPath), routeSeedIDsFile)
				var err error
				if ids, err = readRouteSeedIDs(path); err != nil {
					return fmt.Errorf("route mix %s: %s uses {%s}: %w", m.Source, rt.Name, hole, err)
				}
			}
			if !ids.has(hole) {
				return fmt.Errorf("route mix %s: %s uses {%s}, which %s does not fill", m.Source, rt.Name, hole, routeSeedIDsFile)
			}
			if rt.reads(documentSubscribersRoute) && !ids.hasDocTopics() {
				return fmt.Errorf("route mix %s: %s reads document subscribers, and %s does not hold a follow topic for each document: seed again with stack.sh seed --force --asks-census FILE", m.Source, rt.Name, routeSeedIDsFile)
			}
			rt.seedIDs = ids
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

const firstPageOffset = "0"

func (r route) readsLaterPages() bool { return slices.Contains(r.holes, laterPageHole) }

func (r route) laterPage(is seedIssue, rng *rand.Rand) (seedIssue, string) {
	if len(r.laterPages) == 0 {
		return is, firstPageOffset
	}
	page := r.laterPages[0]
	if rng != nil {
		page = r.laterPages[rng.IntN(len(r.laterPages))]
	}
	return page.issue, strconv.Itoa(page.offset)
}

func (r route) render(is seedIssue, project string, rng *rand.Rand, eventHead string) string {
	if len(r.holes) == 0 {
		return r.Template
	}
	is, offset := r.laterPage(is, rng)
	var drawn [drawnRouteSeedIDs]string
	var b strings.Builder
	b.Grow(len(r.Template) + 64)
	for i, hole := range r.holes {
		b.WriteString(r.lits[i])
		switch hole {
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
		case laterPageHole:
			b.WriteString(offset)
		default:
			if index, ok := routeSeedPlaceholderIndex[hole]; ok {
				b.WriteString(r.seedIDs.render(index, rng, &drawn))
			} else {
				r.writeIssueList(&b, hole)
			}
		}
	}
	b.WriteString(r.lits[len(r.holes)])
	return b.String()
}

func (r route) call(ctx context.Context, a *api, path string, id who, userAgent string) callResult {
	res, _ := a.sendRoute(ctx, &r, path, id, userAgent)
	return res
}

func (r route) renderPolls(is seedIssue, project string, ps *pollsSeed, rng *rand.Rand, eventHead string) string {
	is, offset := r.laterPage(is, rng)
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
		case laterPageHole:
			b.WriteString(offset)
		default:
			if pollsSourceOf(name) == nil {
				r.writeIssueList(&b, name)
			} else if vals := ps.values(name); len(vals) > 0 {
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
		case laterPageHole:
			b.WriteString(firstPageOffset)
		default:
			r.writeIssueList(&b, r.holes[i])
		}
	}
	return b.String()
}

func routesUse(ident requestReader, mixes ...routeMix) bool {
	for _, m := range mixes {
		for _, rt := range m.Routes {
			if rt.Identity == ident {
				return true
			}
		}
	}
	return false
}

func routesUseHole(hole string, mixes ...routeMix) bool {
	for _, m := range mixes {
		for _, rt := range m.Routes {
			if slices.Contains(rt.holes, hole) {
				return true
			}
		}
	}
	return false
}

func readEventHead(ctx context.Context, pgURL string) (string, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return "", fmt.Errorf("read the event log's head for {%s}: %w", eventHeadHole, err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var head int64
	if err := conn.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&head); err != nil {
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

func (m routeMix) nextInTurn() *route {
	var next *route
	for i := range m.Routes {
		if rt := &m.Routes[i]; rt.Readers == 0 && (next == nil || rt.due < next.due) {
			next = rt
		}
	}
	next.due += 1 / next.Weight
	return next
}

func (m routeMix) running(group int) float64 {
	if m.groupCount() == 0 {
		return m.total
	}
	w := m.groups[0]
	if group > 0 {
		w += m.groups[group]
	}
	return w
}

func (m routeMix) pickIn(x float64, group int) *route {
	if m.groupCount() == 0 {
		return m.pick(x)
	}
	x *= m.running(group)
	var last *route
	for i := range m.Routes {
		rt := &m.Routes[i]
		if rt.Group != 0 && rt.Group != group {
			continue
		}
		if x < rt.Weight {
			return rt
		}
		x -= rt.Weight
		last = rt
	}
	return last
}
