package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The pools of a saved mix's replay: the copy's own values a request draws that copy.json does
// not hold, read from the copy's database before the window, or made up for a dry plan.

// mixSourceRef is one source a question can be asked on: its kind and id.
type mixSourceRef struct {
	Kind string
	ID   string
}

// mixPools are the copy's own values a request draws that copy.json does not hold: the ids of each
// table an id hole names, by its pool name (mixIDTable.pool), the question-map sources of each
// clone issue (replica 0), the words of its text, the documents, handoffs, blocks, versions and
// repositories a document, handoff, block, version or github route names, the handoffs,
// documents of two versions and deployed repositories a read's query names, and the issue each
// row of a table of rows part of one issue is part of (correlate). A dry plan makes its own
// (dryMixPools). read is whether loadMixPools read them from the copy, the one state in which
// what they lack leaves a route out (gap).
type mixPools struct {
	ids     map[string][]string
	sources map[string][]mixSourceRef
	words   []string
	// docs is each owner's documents, keyed by the owner the route names: an issue by its source
	// (replica 0) key, since a replica issue holds the same slugs, or a project by its key, whose
	// slugs already hold the replica suffix K4 gives a project document.
	docs          map[string][]mixDoc
	docIssues     []string            // issue source keys that hold a document
	docProjects   []string            // project keys that hold a document
	phases        map[string][]string // issue source key -> its handoff phases
	phaseIssues   []string
	handoffs      map[string][]string // issue source key -> its handoff ids
	handoffIssues []string
	blockPairs    [][2]string // (artifact id, block id) the copy holds
	versionPairs  [][2]string // (artifact id, version number) the copy holds
	changePairs   [][2]string // (artifact id, its newest version number, 2 or more) the copy holds
	repos         [][2]string // (owner, repo) the copy holds
	deployRepos   []string    // owner/repo of the copy's deploys
	// owned is, by the pool name of a table whose rows are each part of one issue
	// (mixIDTable.Issue), the source key of each row's issue by the row's id; ids holds the same
	// rows' ids in the order a draw takes them.
	owned map[string]map[string]string
	// uploadSizes are the sizes of the copy's file versions an upload of the replay draws its
	// size from: the uploads of the mix's day, or on a copy of the seed its own (uploadWindow).
	uploadSizes []int
	dry         bool
	read        bool
}

// mixDoc is one document of an owner: its slug and the version numbers it holds.
type mixDoc struct {
	slug     string
	versions []string
}

// mixIDPools are the tables of mixUUIDTables whose rows the copy holds, each once and in a stable
// order: the pools of the copy's own ids an id hole's rest draws from. A table's index names it in
// a dry plan's made-up ids.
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

// mixSourceTables pair a question source's kind with its table: the pools loadMixPools reads and the
// dry question source draws from.
var mixSourceTables = []struct{ Kind, Table string }{
	{"artifact", "artifacts"},
	{"ask", "asks"},
	{"comment", "comments"},
	{"message", "messages"},
}

// dryMixPools are the pools of a plan that sends nothing: made-up ids, n of each table, and words.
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

// mixPoolLimit bounds the ids read of each table.
const mixPoolLimit = 50000

// loadMixPools reads the pools of s from the copy's database at pgURL: those a draw of s's
// entries takes a value from, and those a read's query of its mix names.
func loadMixPools(ctx context.Context, pgURL string, s *mixSetup) (mixPools, error) {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, docs: map[string][]mixDoc{}, phases: map[string][]string{},
		handoffs: map[string][]string{}, owned: map[string]map[string]string{}, read: true}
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
		// The tables, columns and conditions are mixUUIDTables', never input.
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
	// The documents, handoffs, blocks, versions and repositories the slug, phase, block, version
	// and github routes name, so each path points at an item the copy holds (correlate).
	issueDocKeys, projectDocKeys, phaseKeys := docRouteKeys(s.doc.Routes)
	if err := loadMixDocs(ctx, conn, &p, issueDocKeys, false); err != nil {
		return p, fmt.Errorf("mix pools: issue documents: %w", err)
	}
	if err := loadMixDocs(ctx, conn, &p, projectDocKeys, true); err != nil {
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
	if planned[correlateVersion] {
		if p.versionPairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, number::text from public.artifact_versions order by md5(artifact_id::text) limit $1`); err != nil {
			return p, fmt.Errorf("mix pools: document versions: %w", err)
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
	// The handoffs, documents of two versions and deployed repositories a read's query names
	// (correlate, modeledQuery), read only where a read names them. A copy of the seed holds none of
	// the issues the mix names, so there the handoffs are those of the seed's own issues.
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

// mixDocPairLimit bounds the (artifact, block), (artifact, version) and repository rows read.
const mixDocPairLimit = 20000

// mixPlannedIDPools are the tables whose ids a draw of the planned entries or the document sockets
// takes from the copy, each once, in mixIDPools' order: an id hole drawn by its spread's rest, but
// one correlate fills with an item of the copy, and the {id} of a row part of an issue, which
// loadMixPools reads with that issue (mixPlannedOwnedPools).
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

// mixOwnedPool is a table whose rows are each part of one issue (mixIDTable.Issue) that planned
// entries name an {id} of beside the issue, and the ids their spreads name as top, which
// loadMixPools reads first.
type mixOwnedPool struct {
	table mixIDTable
	top   []string
}

// mixPlannedOwnedPools are the owned pools of the planned entries (correlateOwned), by pool name.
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

// loadMixOwned reads up to mixPoolLimit rows of owned's table with the source key of each one's
// issue, the ids its spreads name first.
func loadMixOwned(ctx context.Context, conn *pgx.Conn, p *mixPools, owned mixOwnedPool, spans map[string]int) error {
	t := owned.table
	where := ""
	if t.Where != "" {
		where = " and " + t.Where
	}
	// The tables, columns, expressions and conditions are mixUUIDTables', never input.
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

// mixQueryRead is a read whose query the step reads the pools of, and the spreads it draws its
// holes by.
type mixQueryRead struct {
	query mixReadQuery
	keys  []mixKeySpread
}

// mixQueryReads are every route of s's mix, which a plan made before the pools are read holds as
// an entry whatever they lack, and every entry of s, a -mix-change target drawn by its source's
// spreads among them.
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

// queryKeys are the top {key} values of the reads whose query template holds draw
// (mixQueryReads), so loadMixPools reads what those issues hold.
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

// mixSourceIssue is the condition that the issue key expr names is a source issue of the copy, of
// replica 0: its number is within its project's span, which the jsonb parameter $param holds by
// project (mixSetup.spans).
func mixSourceIssue(expr string, param int) string {
	return fmt.Sprintf(`exists (select 1 from jsonb_each_text($%d::jsonb) span where split_part(%s, '-', 1) = span.key and split_part(%s, '-', 2)::bigint between 1 and span.value::bigint)`,
		param, expr, expr)
}

// loadMixHandoffs reads the handoff ids of each issue cond keeps, cond's one parameter $1 arg.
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

// docRouteKeys are the top {key} values of the mix's slug, phase, project-document and github
// routes, by owner kind, so loadMixPools reads those owners' documents and handoffs.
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

// loadMixDocs reads the documents (their slug and version numbers) of the owners keys names: an
// issue by issue_key, or a project by project_key with no issue.
func loadMixDocs(ctx context.Context, conn *pgx.Conn, p *mixPools, keys []string, project bool) error {
	if len(keys) == 0 {
		return nil
	}
	owner, cond := "issue_key", "a.issue_key = any($1)"
	if project {
		owner, cond = "project_key", "a.project_key = any($1) and a.issue_key is null"
	}
	rows, err := conn.Query(ctx, `select a.`+owner+`, a.slug,
		coalesce(array_agg(av.number::text order by av.number) filter (where av.number is not null), '{}')
		from public.artifacts a left join public.artifact_versions av on av.artifact_id = a.id
		where a.kind = 'doc' and `+cond+`
		group by a.id, a.`+owner+`, a.slug`, keys)
	if err != nil {
		return err
	}
	var own, slug string
	var versions []string
	_, err = pgx.ForEachRow(rows, []any{&own, &slug, &versions}, func() error {
		if _, ok := p.docs[own]; !ok {
			if project {
				p.docProjects = append(p.docProjects, own)
			} else {
				p.docIssues = append(p.docIssues, own)
			}
		}
		p.docs[own] = append(p.docs[own], mixDoc{slug: slug, versions: slices.Clone(versions)})
		return nil
	})
	return err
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

// mixWords are the distinct words of four letters or more of texts, lower case, in order.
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
