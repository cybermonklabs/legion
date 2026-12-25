package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

type mixSourceRef struct {
	Kind string
	ID   string
}

type mixPools struct {
	ids           map[string][]string
	sources       map[string][]mixSourceRef
	words         []string
	docs          map[string][]mixDoc
	docStand      map[string]string
	docIssues     []string
	docProjects   []string
	phases        map[string][]string
	phaseIssues   []string
	handoffs      map[string][]string
	handoffIssues []string
	blockPairs    [][2]string
	changePairs   [][2]string
	repos         [][2]string
	deployRepos   []string
	owned         map[string]map[string]string
	uploadSizes   []int
	targets       map[string]*mixTargetPool
	specs         []string
	specNext      *atomic.Uint64
	forcedCreates float64
	openIssues    map[string]bool
	openSources   map[string][]string
	dry           bool
	read          bool
}

type mixDoc struct {
	slug     string
	versions []string
}

func mixIDPools() []mixIDTable {
	seen := map[string]bool{}
	var out []mixIDTable
	var candidates []mixIDTable
	for _, segment := range sortedKeys(mixUUIDTables) {
		candidates = append(candidates, mixUUIDTables[segment])
	}
	for _, mount := range sortedKeys(mixBodyGens) {
		_, route, _ := strings.Cut(mount, " ")
		if !slices.Contains(routeHoles(route), "id") {
			continue
		}
		if resolver, table := holeResolver(route, "id"); resolver == resolveUUID {
			candidates = append(candidates, table)
		}
	}
	for _, table := range candidates {
		if how, _ := table.held(); how == "" || seen[table.pool()] {
			continue
		}
		seen[table.pool()] = true
		out = append(out, table)
	}
	slices.SortFunc(out, func(a, b mixIDTable) int { return cmp.Compare(a.pool(), b.pool()) })
	return out
}

var mixSourceTables = []struct{ Kind, Table string }{
	{"artifact", "artifacts"},
	{"ask", "asks"},
	{"comment", "comments"},
	{"message", "messages"},
}

func dryMixPools(n int) mixPools {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, dry: true}
	for ti, table := range mixIDPools() {
		for i := range n {
			p.ids[table.pool()] = append(p.ids[table.pool()], fmt.Sprintf("00000000-0000-4000-a%03d-%012d", ti, i+1))
		}
	}
	for i := range 64 {
		p.words = append(p.words, fmt.Sprintf("word%d", i+1))
	}
	p.uploadSizes = []int{1 << 10, 64 << 10, 1 << 20}
	return p
}

const mixPoolLimit = 50000

func loadMixPools(ctx context.Context, pgURL string, s *mixSetup) (mixPools, error) {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, docs: map[string][]mixDoc{}, docStand: map[string]string{},
		phases: map[string][]string{}, handoffs: map[string][]string{}, owned: map[string]map[string]string{}, targets: map[string]*mixTargetPool{}, read: true}
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	strs := func(q string, args ...any) ([]string, error) {
		rows, err := conn.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	for _, table := range mixPlannedIDPools(s) {
		where := ""
		if table.Where != "" {
			where = " where " + table.Where
		}
		ids, err := strs(`select `+table.Column+`::text from public.`+table.Table+where+` order by md5(`+table.Column+`::text) limit $1`, mixPoolLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: the ids of %s: %w", table.pool(), err)
		}
		p.ids[table.pool()] = ids
	}
	titles, err := strs(`select title from public.issues order by md5(key) limit 2000`)
	if err != nil {
		return p, fmt.Errorf("mix pools: the issues' titles: %w", err)
	}
	p.words = mixWords(titles)
	var keys []string
	if h := s.issueRead; h != nil {
		keys = append(slices.Clone(h.top), h.rest...)
	}
	if len(keys) > 0 {
		for _, src := range mixSourceTables {
			rows, err := conn.Query(ctx, `select issue_key, id::text from public.`+src.Table+` where issue_key = any($1)`, keys)
			if err != nil {
				return p, fmt.Errorf("mix pools: the question sources of %s: %w", src.Table, err)
			}
			var key, id string
			_, err = pgx.ForEachRow(rows, []any{&key, &id}, func() error {
				p.sources[key] = append(p.sources[key], mixSourceRef{Kind: src.Kind, ID: id})
				return nil
			})
			if err != nil {
				return p, fmt.Errorf("mix pools: the question sources of %s: %w", src.Table, err)
			}
		}
	}
	issueDocKeys, projectDocKeys, phaseKeys := docRouteKeys(s.doc.Routes)
	if err := loadMixDocs(ctx, conn, &p, s, issueDocKeys, false); err != nil {
		return p, fmt.Errorf("mix pools: issue documents: %w", err)
	}
	if err := loadMixDocs(ctx, conn, &p, s, projectDocKeys, true); err != nil {
		return p, fmt.Errorf("mix pools: project documents: %w", err)
	}
	if err := loadMixPhases(ctx, conn, &p, phaseKeys); err != nil {
		return p, fmt.Errorf("mix pools: handoff phases: %w", err)
	}
	planned := map[mixCorrelation]bool{}
	for _, e := range s.entries {
		planned[e.correlation] = true
	}
	if planned[correlateBlock] {
		if p.blockPairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, block_id from public.document_block_texts order by md5(artifact_id::text) limit $1`); err != nil {
			return p, fmt.Errorf("mix pools: document blocks: %w", err)
		}
	}
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		if e.correlation != correlateVersion || p.targets[mount] != nil {
			continue
		}
		pool, err := loadMixTargetPool(ctx, conn, s, e, mixVersionSpec, holeSpread(e.source.Keys, mixVersionSpec.hole).Distinct)
		if err != nil {
			return p, fmt.Errorf("mix pools: document versions: %w", err)
		}
		if pool != nil {
			p.targets[mount] = pool
		}
	}
	if planned[correlateRepo] || plannedQuery(s, drawRepo) {
		repoStrs, err := strs(`select repo from (select repo from public.spec_sources union select repo from public.deploys) r limit $1`, mixDocPairLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: repositories: %w", err)
		}
		for _, rp := range repoStrs {
			if owner, name, ok := strings.Cut(rp, "/"); ok && owner != "" && name != "" {
				p.repos = append(p.repos, [2]string{owner, name})
			}
		}
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return mixUploads[e.Method+" "+e.Route] }) {
		of, from, to := s.uploadWindow()
		form, err := versionForm(ctx, conn)
		if err != nil {
			return p, fmt.Errorf("mix pools: the uploads of %s: %w", mixUploadsWords[of], err)
		}
		rows, err := conn.Query(ctx, `select v.size from public.artifact_versions v where v.size is not null and not `+form.IsDocument("v")+` and v.created_at >= $1 and v.created_at < $2 limit $3`,
			from, to, mixPoolLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: the uploads of %s: %w", mixUploadsWords[of], err)
		}
		if p.uploadSizes, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return p, fmt.Errorf("mix pools: the uploads of %s: %w", mixUploadsWords[of], err)
		}
	}
	for _, owned := range mixPlannedOwnedPools(s) {
		if err := loadMixOwned(ctx, conn, &p, owned, s.spans); err != nil {
			return p, fmt.Errorf("mix pools: the rows of %s: %w", owned.table.pool(), err)
		}
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return mixOpenIssueWrites[e.Method+" "+e.Route] }) {
		open, err := strs(`select key from public.issues where closed_at is null order by md5(key)`)
		if err != nil {
			return p, fmt.Errorf("mix pools: the open issues: %w", err)
		}
		p.openIssues, p.openSources = map[string]bool{}, map[string][]string{}
		for _, key := range open {
			p.openIssues[key] = true
			if project, number, err := splitIssueKey(key); err == nil && number <= s.spans[project] {
				p.openSources[project] = append(p.openSources[project], key)
			}
		}
	}
	if err := loadMixTargets(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: the writes' targets: %w", err)
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return e.Method+" "+e.Route == mixSpecRoute }) {
		if err := loadMixSpecs(ctx, conn, &p, s); err != nil {
			return p, fmt.Errorf("mix pools: the issues' specs: %w", err)
		}
		if err := loadMixForcedCreates(ctx, conn, &p, s); err != nil {
			return p, fmt.Errorf("mix pools: the creates' share of force: %w", err)
		}
	}
	switch keys := queryKeys(s, drawHandoffIDs); {
	case s.seeded() && plannedQuery(s, drawHandoffIDs):
		if err := loadMixHandoffs(ctx, conn, &p, mixSourceIssue("issue_key", 1), s.spans); err != nil {
			return p, fmt.Errorf("mix pools: handoffs of the seed's issues: %w", err)
		}
	case len(keys) > 0:
		if err := loadMixHandoffs(ctx, conn, &p, `issue_key = any($1)`, keys); err != nil {
			return p, fmt.Errorf("mix pools: handoffs: %w", err)
		}
	}
	if plannedQuery(s, drawFromVersion) {
		if p.changePairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, max(number)::text from public.artifact_versions group by artifact_id having max(number) >= 2 order by md5(artifact_id::text) limit $1`); err != nil {
			return p, fmt.Errorf("mix pools: documents of two versions: %w", err)
		}
	}
	if plannedQuery(s, drawRepo) {
		if p.deployRepos, err = strs(`select distinct repo from public.deploys order by repo limit $1`, mixDocPairLimit); err != nil {
			return p, fmt.Errorf("mix pools: deployed repositories: %w", err)
		}
	}
	return p, nil
}

const mixDocPairLimit = 20000

func mixPlannedIDPools(s *mixSetup) []mixIDTable {
	named := map[string]bool{}
	if s.docSockets > 0 {
		_, room := holeResolver(mixDocSocketRoute, "room")
		named[room.pool()] = true
	}
	for _, e := range s.entries {
		for _, hole := range routeHoles(e.Route) {
			res, table := holeResolver(e.Route, hole)
			if res != resolveUUID || e.correlation.fills(hole) || e.correlation == correlateOwned || spreadRest(holeSpread(e.source.Keys, hole)) == 0 {
				continue
			}
			named[table.pool()] = true
		}
	}
	var out []mixIDTable
	for _, table := range mixIDPools() {
		if named[table.pool()] {
			out = append(out, table)
		}
	}
	return out
}

type mixOwnedPool struct {
	table mixIDTable
	top   []string
}

func mixPlannedOwnedPools(s *mixSetup) []mixOwnedPool {
	byPool := map[string]*mixOwnedPool{}
	for _, e := range s.entries {
		if e.correlation != correlateOwned {
			continue
		}
		_, table := holeResolver(e.Route, "id")
		pool := byPool[table.pool()]
		if pool == nil {
			pool = &mixOwnedPool{table: table}
			byPool[table.pool()] = pool
		}
		for _, kw := range holeSpread(e.source.Keys, "id").Top {
			pool.top = append(pool.top, kw.Key)
		}
	}
	var out []mixOwnedPool
	for _, name := range sortedKeys(byPool) {
		out = append(out, *byPool[name])
	}
	return out
}

func loadMixOwned(ctx context.Context, conn *pgx.Conn, p *mixPools, owned mixOwnedPool, spans map[string]int) error {
	t := owned.table
	where := ""
	if t.Where != "" {
		where = " and " + t.Where
	}
	rows, err := conn.Query(ctx, `select `+t.Column+`::text, `+t.Issue+` from public.`+t.Table+` where `+t.Issue+` is not null`+where+
		` and `+mixSourceIssue(t.Issue, 3)+
		` order by (`+t.Column+`::text = any($1)) desc, md5(`+t.Column+`::text) limit $2`, owned.top, mixPoolLimit, spans)
	if err != nil {
		return err
	}
	pool := t.pool()
	p.owned[pool] = map[string]string{}
	var id, issue string
	_, err = pgx.ForEachRow(rows, []any{&id, &issue}, func() error {
		p.ids[pool] = append(p.ids[pool], id)
		p.owned[pool][id] = issue
		return nil
	})
	return err
}

type mixQueryRead struct {
	query mixReadQuery
	keys  []mixKeySpread
}

func mixQueryReads(s *mixSetup) []mixQueryRead {
	var out []mixQueryRead
	for i := range s.doc.Routes {
		r := &s.doc.Routes[i]
		out = append(out, mixQueryRead{query: mixReadQueries[r.Method+" "+r.Route], keys: r.Keys})
	}
	for _, e := range s.entries {
		out = append(out, mixQueryRead{query: mixReadQueries[e.Method+" "+e.Route], keys: e.source.Keys})
	}
	return out
}

func plannedQuery(s *mixSetup, draw mixQueryDraw) bool {
	return slices.ContainsFunc(mixQueryReads(s), func(read mixQueryRead) bool { return read.query.uses(draw) })
}

func queryKeys(s *mixSetup, draw mixQueryDraw) []string {
	var keys []string
	for _, read := range mixQueryReads(s) {
		if !read.query.uses(draw) {
			continue
		}
		for _, kw := range holeSpread(read.keys, "key").Top {
			keys = append(keys, kw.Key)
		}
	}
	return keys
}

func mixSourceIssue(expr string, param int) string {
	return fmt.Sprintf(`exists (select 1 from jsonb_each_text($%d::jsonb) span where split_part(%s, '-', 1) = span.key and split_part(%s, '-', 2)::bigint between 1 and span.value::bigint)`,
		param, expr, expr)
}

func loadMixHandoffs(ctx context.Context, conn *pgx.Conn, p *mixPools, cond string, arg any) error {
	rows, err := conn.Query(ctx, `select issue_key, array_agg(id::text order by md5(id::text)) from public.handoffs where `+cond+` group by issue_key order by issue_key`, arg)
	if err != nil {
		return err
	}
	var key string
	var ids []string
	_, err = pgx.ForEachRow(rows, []any{&key, &ids}, func() error {
		p.handoffs[key] = slices.Clone(ids)
		p.handoffIssues = append(p.handoffIssues, key)
		return nil
	})
	return err
}

func docRouteKeys(routes []mixRoute) (issueKeys, projectKeys, phaseKeys []string) {
	for i := range routes {
		rt := &routes[i]
		holes := routeHoles(rt.Route)
		slug := slices.Contains(holes, "slug")
		phase := slices.Contains(holes, "phase")
		if !slug && !phase {
			continue
		}
		res, _ := holeResolver(rt.Route, "key")
		for _, k := range rt.Keys {
			if k.Hole != "key" {
				continue
			}
			for _, kw := range k.Top {
				switch {
				case phase:
					phaseKeys = append(phaseKeys, kw.Key)
				case res == resolveProject:
					projectKeys = append(projectKeys, kw.Key)
				default:
					issueKeys = append(issueKeys, kw.Key)
				}
			}
		}
	}
	return
}

func loadMixDocs(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup, keys []string, project bool) error {
	if len(keys) == 0 {
		return nil
	}
	owner, cond, arg := "issue_key", "a.issue_key = any($1)", any(keys)
	switch {
	case s.seeded() && project:
		owner, cond, arg = "project_key", "a.issue_key is null and a.project_key in (select jsonb_object_keys($1::jsonb))", s.spans
	case s.seeded():
		cond, arg = mixSourceIssue("a.issue_key", 1), s.spans
	case project:
		owner, cond = "project_key", "a.project_key = any($1) and a.issue_key is null"
	}
	rows, err := conn.Query(ctx, `select a.`+owner+`, a.slug,
		coalesce(array_agg(av.number::text order by av.number) filter (where av.number is not null), '{}')
		from public.artifacts a left join public.artifact_versions av on av.artifact_id = a.id
		where a.kind = 'doc' and `+cond+`
		group by a.id, a.`+owner+`, a.slug order by md5(a.`+owner+`), a.slug`, arg)
	if err != nil {
		return err
	}
	var owners mixSources
	var own, slug string
	var versions []string
	_, err = pgx.ForEachRow(rows, []any{&own, &slug, &versions}, func() error {
		if _, ok := p.docs[own]; !ok {
			owners.list = append(owners.list, own)
		}
		p.docs[own] = append(p.docs[own], mixDoc{slug: slug, versions: slices.Clone(versions)})
		return nil
	})
	if err != nil {
		return err
	}
	if project {
		p.docProjects = append(p.docProjects, owners.list...)
	} else {
		p.docIssues = append(p.docIssues, owners.list...)
	}
	var recorded mixKeySpread
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		recorded.Top = append(recorded.Top, mixKeyWeight{Key: key})
	}
	owners.spread(recorded)
	maps.Copy(p.docStand, owners.stand)
	return nil
}

func loadMixPhases(ctx context.Context, conn *pgx.Conn, p *mixPools, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	rows, err := conn.Query(ctx, `select issue_key, array_agg(distinct phase) from public.handoffs where issue_key = any($1) group by issue_key`, keys)
	if err != nil {
		return err
	}
	var key string
	var phases []string
	_, err = pgx.ForEachRow(rows, []any{&key, &phases}, func() error {
		p.phases[key] = slices.Clone(phases)
		p.phaseIssues = append(p.phaseIssues, key)
		return nil
	})
	return err
}

func loadMixPairs(ctx context.Context, conn *pgx.Conn, q string) ([][2]string, error) {
	rows, err := conn.Query(ctx, q, mixDocPairLimit)
	if err != nil {
		return nil, err
	}
	var a, b string
	var out [][2]string
	_, err = pgx.ForEachRow(rows, []any{&a, &b}, func() error {
		out = append(out, [2]string{a, b})
		return nil
	})
	return out, err
}

var mixWordShape = regexp.MustCompile(`[A-Za-z]{4,}`)

func mixWords(texts []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range texts {
		for _, w := range mixWordShape.FindAllString(t, -1) {
			w = strings.ToLower(w)
			if !seen[w] && len(out) < 5000 {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	return out
}
