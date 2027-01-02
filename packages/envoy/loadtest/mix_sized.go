package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	mixSizedStream  = 0x73697a6564
	mixSizedDraws   = 64
	mixSizedPaths   = 6
	mixSizedValues  = 16
	mixSizedPeople  = 3
	mixSizedReaders = 60
	mixSizedNear    = 1.1
	mixSizedTrials  = 2000
	mixSizedAskers  = 8
)

const (
	sizedProject      = "{project}"
	sizedParent       = "{parent}"
	sizedSession      = "{session}"
	sizedUpdatedFrom  = "{updated_from}"
	sizedReads        = "{reads}"
	sizedLimit        = "{limit}"
	sizedOffset       = "{offset}"
	sizedPage         = "limit={limit}&offset={offset}"
	sizedInboxThreads = "kind=reply%2Cagent"
)

type mixSizedRead struct {
	forms    []string
	limits   []int
	pages    int
	personal bool
	people   string
}

var (
	mixSizedIssueLimits = []int{1, 3, 10, 30, 100, contracts.MaxIssuePageLimit}
	mixSizedChanged     = mixSizedRead{forms: []string{"updated_from=" + sizedUpdatedFrom + "&" + sizedPage, sizedPage}, limits: mixSizedIssueLimits, pages: 1}
)

func mixSizedHistory(people string) mixSizedRead {
	return mixSizedRead{forms: []string{sizedPage}, limits: []int{50, 100, 200}, pages: 8, personal: true, people: people}
}

var mixSizedReads = map[string]mixSizedRead{
	"GET /api/v1/asks/open": {forms: []string{"author_session=" + sizedSession, "project=" + sizedProject}},
	"GET /api/v1/issues": {forms: []string{"parent=" + sizedParent, "project=" + sizedProject, "project=" + sizedProject + "&" + sizedPage},
		limits: mixSizedIssueLimits, pages: 1},
	"GET /api/v1/me/answers": mixSizedHistory(`select login, count(*) as held from public.person_answers group by login`),
	"GET /api/v1/me/replies": {forms: []string{sizedInboxThreads + "&limit=1", sizedInboxThreads + "&state=inbox"}, personal: true},
	"GET /api/v1/me/reviews": mixSizedHistory(`select public.user_threads_login(actor->>'id') as login, count(*) as held from public.artifact_reviews
		where kind = 'person' and ask_id is null and actor->>'kind' = 'user' group by 1`),
	"GET /api/v1/people/{login}/nodes":  mixSizedHistory(""),
	"GET /api/v1/reference-reads":       {forms: []string{sizedReads}},
	"GET /api/v2/issues":                mixSizedChanged,
	"GET /api/v2/projects/{key}/issues": mixSizedChanged,
}

type mixSizes struct {
	P50 int64 `json:"p50"`
	P90 int64 `json:"p90,omitempty"`
	P95 int64 `json:"p95,omitempty"`
}

func (sizes mixSizes) at(u float64) float64 {
	shares, points := []float64{0, .5}, []float64{float64(sizes.P50) / 2, float64(sizes.P50)}
	for _, upper := range []struct {
		share float64
		bytes int64
	}{{.9, sizes.P90}, {.95, sizes.P95}} {
		if upper.bytes > 0 {
			shares, points = append(shares, upper.share), append(points, max(float64(upper.bytes), points[len(points)-1]))
		}
	}
	shares, points = append(shares, 1), append(points, 2*points[len(points)-1])
	i := 1
	for i < len(shares)-1 && u > shares[i] {
		i++
	}
	part := (u - shares[i-1]) / (shares[i] - shares[i-1])
	return points[i-1] * math.Pow(points[i]/points[i-1], part)
}

func (s *mixSetup) productionSizes(e *mixEntry) mixSizes {
	if s.opt.items != nil {
		for _, key := range []mixKey{{e.source.Method, e.source.Route}, {e.Method, e.Route}} {
			if r := s.opt.items.routes[key]; r != nil && r.Answers.Lines > 0 && r.Answers.P50 > 0 {
				return mixSizes{P50: r.Answers.P50, P90: r.Answers.P90, P95: r.Answers.P95}
			}
		}
	}
	return mixSizes{P50: e.source.AnswerBytes.P50, P95: e.source.AnswerBytes.P95}
}

func (s *mixSetup) drawsBySize(e *mixEntry) bool {
	_, sized := mixSizedReads[e.Method+" "+e.Route]
	return sized && e.total > 0 && !e.oneProject && !e.poll && e.Query == "" && s.drawn(e) && s.productionSizes(e).P50 > 0
}

func (s *mixSetup) sizedForm(placeholder string) bool {
	return slices.ContainsFunc(s.entries, func(e *mixEntry) bool {
		return s.drawsBySize(e) && slices.ContainsFunc(mixSizedReads[e.Method+" "+e.Route].forms, func(form string) bool { return strings.Contains(form, placeholder) })
	})
}

func loadMixSized(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	type sizedList struct{ key, name, sql string }
	var lists []sizedList
	for _, list := range []sizedList{
		{sizedParent, "issues with children", `select i.key from public.issues i
			join (select parent_key, count(*) as children from public.issues where parent_key is not null group by parent_key) child on child.parent_key = i.key
			where ` + mixSharedTokenIssue + ` order by child.children desc, md5(i.key) limit $1`},
		{sizedSession, "sessions that asked", `select asked.session from (select k.author->>'id' as session, count(*) filter (where k.state = 'open') as open
			from public.asks k where k.author->>'kind' = 'session' and k.author->>'id' <> '' group by k.author->>'id') asked
			order by asked.open desc, md5(asked.session) limit $1`},
	} {
		if s.sizedForm(list.key) {
			lists = append(lists, list)
		}
	}
	for _, mount := range sortedKeys(mixSizedReads) {
		people := mixSizedReads[mount].people
		if people != "" && slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return e.Method+" "+e.Route == mount && s.drawsBySize(e) }) {
			lists = append(lists, sizedList{mount, "people with the longest history of " + mount, `select p.email from public.people p
				join (` + people + `) history on history.login = public.user_threads_login(p.email) order by history.held desc, p.email limit $1`})
		}
	}
	p.sized = map[string][]string{}
	for _, list := range lists {
		done := s.listing("the " + list.name)
		rows, err := conn.Query(ctx, s.listText.of(list.sql), mixPoolLimit)
		if err != nil {
			return fmt.Errorf("the %s: %w", list.name, err)
		}
		if p.sized[list.key], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("the %s: %w", list.name, err)
		}
		done(len(p.sized[list.key]))
	}
	return nil
}

func spreadValues(list []string, n int) []string {
	if len(list) <= n {
		return list
	}
	ranks := map[int]bool{}
	for rank := 1; rank <= len(list) && len(ranks) < n/2; rank *= 2 {
		ranks[rank-1] = true
	}
	even := n - len(ranks)
	for i := range even {
		ranks[i*(len(list)-1)/max(even-1, 1)] = true
	}
	out := make([]string, 0, len(ranks))
	for i, value := range list {
		if ranks[i] {
			out = append(out, value)
		}
	}
	return out
}

func (s *mixSetup) sizedValues(placeholder, mount string) []string {
	switch placeholder {
	case sizedProject:
		projects := slices.Clone(s.projects)
		slices.SortStableFunc(projects, func(a, b string) int { return cmp.Compare(s.spans[b], s.spans[a]) })
		return spreadValues(projects, mixSizedValues)
	case sizedUpdatedFrom:
		_, from, _ := s.heldDay()
		return []string{from.UTC().Format(time.RFC3339)}
	case sizedReads:
		var out []string
		for _, query := range spreadValues(s.pools.itemQueries[mount], mixSizedValues) {
			reads := strings.Split(query, "&")
			for n := 1; n < len(reads); n *= 4 {
				out = append(out, strings.Join(reads[:n], "&"))
			}
			out = append(out, query)
		}
		return out
	}
	return spreadValues(s.pools.sized[placeholder], mixSizedValues)
}

func (s *mixSetup) sizedQueries(form, mount string) []string {
	for _, placeholder := range []string{sizedProject, sizedParent, sizedSession, sizedUpdatedFrom, sizedReads} {
		if !strings.Contains(form, placeholder) {
			continue
		}
		var out []string
		for _, value := range s.sizedValues(placeholder, mount) {
			if placeholder != sizedReads {
				value = url.QueryEscape(value)
			}
			out = append(out, strings.ReplaceAll(form, placeholder, value))
		}
		return out
	}
	return []string{form}
}

func sizedOffsets(total, limit, pages int) []int {
	last := (total - 1) / limit
	var out []int
	for i := 1; i < pages; i++ {
		if page := i * last / max(pages-1, 1); page > 0 && (len(out) == 0 || page*limit > out[len(out)-1]) {
			out = append(out, page*limit)
		}
	}
	return out
}

type mixSizedAnswer struct {
	query, person  string
	bytes, decoded int64
}

func (a mixSizedAnswer) sent(plain bool) int64 {
	if plain {
		return a.decoded
	}
	return a.bytes
}

type mixSizedDraw struct {
	read       mixSizedRead
	production mixSizes
	answers    map[string][]mixSizedAnswer
	first      string
}

func (read mixSizedRead) asked(req mixRequest, path string) string {
	if !read.personal {
		return path
	}
	return path + " " + cmp.Or(req.who.person, req.credentialKey(), req.caller)
}

func nearestAnswers(answers []mixSizedAnswer, size float64, plain bool) []mixSizedAnswer {
	off := func(a mixSizedAnswer) float64 { return math.Abs(math.Log(float64(max(a.sent(plain), 1)) / size)) }
	near := math.Log(mixSizedNear)
	if best := off(slices.MinFunc(answers, func(a, b mixSizedAnswer) int { return cmp.Compare(off(a), off(b)) })); best > near {
		near = best
	}
	var out []mixSizedAnswer
	for _, a := range answers {
		if off(a) <= near {
			out = append(out, a)
		}
	}
	return out
}

func (s *mixSetup) sizedQuery(r *rand.Rand, e *mixEntry, req mixRequest, path string) (query, person string) {
	d := s.sized[e.Name]
	if d == nil {
		return "", ""
	}
	answers := d.answers[d.read.asked(req, path)]
	if answers == nil && !d.read.personal {
		answers = d.answers[d.first]
	}
	if len(answers) == 0 {
		return "", ""
	}
	near := nearestAnswers(answers, d.production.at(r.Float64()), req.plain)
	drawn := near[r.IntN(len(near))]
	return drawn.query, drawn.person
}

type sizedReadDraw struct {
	Method     string   `json:"method"`
	Route      string   `json:"route"`
	Production mixSizes `json:"production"`
	Queries    int      `json:"queries"`
	Refused    int      `json:"refused"`
	Smallest   int64    `json:"smallest"`
	Largest    int64    `json:"largest"`
	Drawn      mixSizes `json:"drawn"`
}

func (d sizedReadDraw) text() string {
	name := mixEntryName(d.Method, d.Route, "")
	if d.Queries == 0 {
		return fmt.Sprintf("%s: none of the %d queries asked before the load was answered, so the read keeps its one form", name, d.Refused)
	}
	return fmt.Sprintf("%s: %d queries asked before the load answer with %d to %d bytes, and %d were refused; the draw gives a median of %d, a p90 of %d and a p95 of %d, production's are %d, %d and %d",
		name, d.Queries, d.Smallest, d.Largest, d.Refused, d.Drawn.P50, d.Drawn.P90, d.Drawn.P95, d.Production.P50, d.Production.P90, d.Production.P95)
}

func (s *mixSetup) sizedRequests(e *mixEntry, read mixSizedRead, ids []string) []mixRequest {
	one := *s
	one.entries = []*mixEntry{e}
	d := newMixDrawer(&one, ids, 1, nil)
	r := rand.New(rand.NewPCG(s.opt.rngSeed, mixSizedStream))
	drawn, requests := map[string]int{}, map[string]mixRequest{}
	for range mixSizedDraws {
		req, held := d.draw(r)
		if !held {
			continue
		}
		path, _, _ := strings.Cut(req.drawnPath(), "?")
		asked := read.asked(req, path)
		if drawn[asked]++; drawn[asked] == 1 {
			req.path = path
			requests[asked] = req
		}
	}
	names := sortedKeys(requests)
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(drawn[b], drawn[a]) })
	var out []mixRequest
	for _, name := range names[:min(len(names), mixSizedPaths)] {
		out = append(out, requests[name])
	}
	return out
}

func (s *mixSetup) measureSizedReads(ctx context.Context, a *api, ids []string, lg *log.Logger) error {
	s.sized, s.sizedDraws = map[string]*mixSizedDraw{}, nil
	for _, e := range s.entries {
		if !s.drawsBySize(e) {
			continue
		}
		mount := e.Method + " " + e.Route
		d := &mixSizedDraw{read: mixSizedReads[mount], production: s.productionSizes(e), answers: map[string][]mixSizedAnswer{}}
		row := sizedReadDraw{Method: e.Method, Route: e.Route, Production: d.production}
		var queries []string
		for _, form := range d.read.forms {
			queries = append(queries, s.sizedQueries(form, mount)...)
		}
		for _, base := range s.sizedRequests(e, d.read, ids) {
			asked := d.read.asked(base, base.path)
			for _, author := range s.sizedAuthors(base) {
				req := base
				req.author = author
				answers, refused := s.askSized(ctx, a, req, d.read, queries)
				d.answers[asked] = append(d.answers[asked], answers...)
				row.Refused += refused
			}
			if d.first == "" && len(d.answers[asked]) > 0 {
				d.first = asked
			}
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("mix: the answers of %s before the load: %w", mount, err)
		}
		if d.first != "" {
			s.sized[e.Name] = d
			row.count(d, s.drawnPlainShare(e), rand.New(rand.NewPCG(s.opt.rngSeed, mixSizedStream)))
		}
		s.sizedDraws = append(s.sizedDraws, row)
		lg.Printf("mix sizes: %s", row.text())
	}
	return nil
}

func (s *mixSetup) sizedReader(r *rand.Rand, e *mixEntry, person string) mixAuthor {
	at := slices.Index(s.pools.sized[e.Method+" "+e.Route], person)
	return mixAuthor{session: fmt.Sprintf("%s_history_%d_%d", mixBrokerSession, at+1, r.IntN(mixSizedReaders)+1), person: person}
}

func (s *mixSetup) sizedAuthors(base mixRequest) []mixAuthor {
	authors := []mixAuthor{{}}
	if base.who.person != "" || base.credentialKey() != accesslog.KindBrokerToken {
		return authors
	}
	people := s.pools.sized[base.entry.Method+" "+base.entry.Route]
	for _, person := range people[:min(len(people), mixSizedPeople)] {
		authors = append(authors, mixAuthor{session: mixBrokerSession, person: person})
	}
	return authors
}

func (s *mixSetup) askSized(ctx context.Context, a *api, base mixRequest, read mixSizedRead, queries []string) (answers []mixSizedAnswer, refused int) {
	type page struct {
		query string
		limit int
		at    int
	}
	ask := func(pages []page) []int {
		got, totals := make([]*mixSizedAnswer, len(pages)), make([]int, len(pages))
		asking := make(chan struct{}, mixSizedAskers)
		var wg sync.WaitGroup
		for i, page := range pages {
			asking <- struct{}{}
			wg.Go(func() {
				defer func() { <-asking }()
				query := strings.NewReplacer(sizedLimit, strconv.Itoa(page.limit), sizedOffset, strconv.Itoa(page.at)).Replace(page.query)
				req := mixRequest{entry: base.entry, method: base.entry.Method, path: base.path + "?" + query}
				req.move()
				res := a.send(ctx, req.method, req.path, base.who, "", nil, "", sendOptions{anonymous: base.anonymous, trees: base.trees, credential: s.credentials.of(base), unread: page.limit == 0})
				if !res.ok() {
					return
				}
				got[i] = &mixSizedAnswer{query: query, person: base.author.person, bytes: res.bytes, decoded: res.decoded}
				var list struct {
					Total int `json:"total"`
				}
				if page.limit > 0 && json.Unmarshal(res.body, &list) == nil {
					totals[i] = list.Total
				}
			})
		}
		wg.Wait()
		for _, answer := range got {
			if answer == nil {
				refused++
				continue
			}
			answers = append(answers, *answer)
		}
		return totals
	}
	var first, later []page
	for _, query := range queries {
		if !strings.Contains(query, sizedLimit) {
			first = append(first, page{query: query})
			continue
		}
		for _, limit := range read.limits {
			first = append(first, page{query: query, limit: limit})
		}
	}
	for i, total := range ask(first) {
		if first[i].limit == 0 {
			continue
		}
		for _, at := range sizedOffsets(total, first[i].limit, read.pages) {
			later = append(later, page{query: first[i].query, limit: first[i].limit, at: at})
		}
	}
	ask(later)
	return answers, refused
}

func (row *sizedReadDraw) count(d *mixSizedDraw, plainShare float64, r *rand.Rand) {
	for _, answers := range d.answers {
		row.Queries += len(answers)
		for _, a := range answers {
			if row.Smallest == 0 || a.bytes < row.Smallest {
				row.Smallest = a.bytes
			}
			row.Largest = max(row.Largest, a.bytes)
		}
	}
	sent := make([]int64, 0, mixSizedTrials)
	for range mixSizedTrials {
		plain := r.Float64() < plainShare
		near := nearestAnswers(d.answers[d.first], d.production.at(r.Float64()), plain)
		sent = append(sent, near[r.IntN(len(near))].sent(plain))
	}
	row.Drawn = mixSizes{P50: quantileInt(sent, .5), P90: quantileInt(sent, .9), P95: quantileInt(sent, .95)}
}

func renderSizedReadsMarkdown(b *strings.Builder, draws []sizedReadDraw) {
	if len(draws) == 0 {
		return
	}
	fmt.Fprint(b, "\n## Lists whose query is drawn by size\n\nProduction's log does not hold the query of these reads. Before the load the run asks the server each query of a set once, in the forms that production's clients send. "+
		"Each request then takes a query whose answer had nearly the size that production's sizes give it. Sizes are bytes as sent.\n\n"+
		"| route | queries | refused | smallest | largest | median: draw / production | p90 | p95 |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, d := range draws {
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d | %d / %d | %d / %d | %d / %d |\n", mdCell(mixEntryName(d.Method, d.Route, "")), d.Queries, d.Refused, d.Smallest, d.Largest,
			d.Drawn.P50, d.Production.P50, d.Drawn.P90, d.Production.P90, d.Drawn.P95, d.Production.P95)
	}
}
