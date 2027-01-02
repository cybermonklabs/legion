package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type mixSourceRef struct {
	Kind string
	ID   string
}

type mixPools struct {
	ids           map[string][]string
	idReplicas    map[string]map[string][]string
	search        *searchPools
	sources       map[string][]mixSourceRef
	words         []string
	docs          map[string][]mixDoc
	docRoutes     map[string]mixSources
	docSlugs      map[string]mixSources
	docJoint      map[string]*mixDocCoupling
	docIssues     []string
	docProjects   []string
	deletes       map[string]int64
	phases        map[string][]string
	phaseIssues   []string
	handoffs      map[string][]string
	handoffIssues []string
	blockPairs    [][2]string
	changePairs   [][2]string
	repos         [][2]string
	deployRepos   []string
	deployPairs   [][2]string
	deployCum     []float64
	owned         map[string]map[string]string
	uploadSizes   []int
	uploadWords   []bool
	weights       *mixWriteWeights
	targets       map[string]*mixTargetPool
	specs         []string
	specNext      *atomic.Uint64
	lineSpecNext  *atomic.Uint64
	forcedCreates float64
	openIssues    map[string]bool
	visibleIssues map[string]bool
	openSources   map[string][]string
	board         mixBoardIssues
	closes        *mixCloseHold
	personClaims  *mixPersonClaims
	personalOwner string
	people        []string
	itemRows      map[string]map[string]string
	referenced    map[string][]mixReferencedNode
	eventPages    map[mixEventWant]mixEventPage
	eventPolls    map[string]mixEventPolls
	newestEvent   int64
	sized         map[string][]string
	editSizes     map[string]int64
	answered      map[string]bool
	dry           bool
	read          bool
	mixReadItems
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
		if table.Table == "artifacts" {
			p.ids[mixPlainIDTable(mixDocSocketRoute, "room").pool()] = p.ids[table.pool()]
		}
	}
	for i := range 64 {
		p.words = append(p.words, fmt.Sprintf("word%d", i+1))
	}
	for i := range n {
		p.people = append(p.people, fmt.Sprintf("person-%d", i))
	}
	p.uploadSizes = []int{1 << 10, 64 << 10, 1 << 20}
	return p
}

const mixPoolLimit = 50000

func loadMixPools(ctx context.Context, pgURL string, s *mixSetup) (mixPools, error) {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, docs: map[string][]mixDoc{},
		docRoutes: map[string]mixSources{}, docSlugs: map[string]mixSources{}, docJoint: map[string]*mixDocCoupling{},
		phases: map[string][]string{}, handoffs: map[string][]string{}, owned: map[string]map[string]string{}, targets: map[string]*mixTargetPool{}, closes: s.pools.closes, personClaims: s.pools.personClaims, read: true}
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, `set work_mem = '2GB'; set max_parallel_workers_per_gather = 8`); err != nil {
		return p, fmt.Errorf("mix pools: the list session's memory: %w", err)
	}
	if _, err := conn.Exec(ctx, copyProgressDDL); err != nil {
		return p, fmt.Errorf("mix pools: target family records: %w", err)
	}
	if s.listText, err = readMixListText(ctx, conn); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	if credential := s.credentials[accesslog.KindToken]; credential != nil {
		hash := sha256.Sum256([]byte(credential.token))
		if err := conn.QueryRow(ctx, `select coalesce((select owner from public.agent_tokens
			where token_hash = $1 and revoked_at is null and expires_at > now() and 'person' = any(scopes)), '')`, hash[:]).Scan(&p.personalOwner); err != nil {
			return p, fmt.Errorf("mix pools: the personal token's owner: %w", err)
		}
	}
	strs := func(q string, args ...any) ([]string, error) {
		rows, err := conn.Query(ctx, s.listText.of(q), args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	for _, table := range mixPlannedIDPools(s) {
		done := s.listing("the ids of " + table.pool())
		if s.seeded() {
			if err := loadMixSeedIDs(ctx, conn, &p, s, table); err != nil {
				return p, fmt.Errorf("mix pools: the seed's ids of %s: %w", table.pool(), err)
			}
			done(len(p.ids[table.pool()]))
			continue
		}
		where := ""
		if table.Where != "" {
			where = " where " + table.Where
		}
		ids, err := strs(`select `+table.Column+`::text from public.`+table.Table+where+` order by md5(`+table.Column+`::text) limit $1`, mixPoolLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: the ids of %s: %w", table.pool(), err)
		}
		p.ids[table.pool()] = ids
		done(len(ids))
	}
	if s.docSockets > 0 {
		done := s.listing("the documents' counts of deletes")
		rows, err := conn.Query(ctx, `select artifact_id::text, delete_count from public.artifact_deletions where delete_count > 0`)
		if err != nil {
			return p, fmt.Errorf("mix pools: the documents' counts of deletes: %w", err)
		}
		p.deletes = map[string]int64{}
		var id string
		var count int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &count}, func() error {
			p.deletes[id] = count
			return nil
		}); err != nil {
			return p, fmt.Errorf("mix pools: the documents' counts of deletes: %w", err)
		}
		done(len(p.deletes))
	}
	done := s.listing("the issues' titles")
	titles, err := strs(`select title from public.issues order by md5(key) limit 2000`)
	if err != nil {
		return p, fmt.Errorf("mix pools: the issues' titles: %w", err)
	}
	done(len(titles))
	p.words = mixWords(titles)
	if s.opt.searchProfile != nil {
		if s.opt.searchPoolPath != "" {
			p.search, err = readSearchPoolFile(s.opt.searchPoolPath, s.copySHA, s.opt.searchProfile.SHA256)
		} else {
			done := s.listing("the projects of the search text")
			if p.search, err = loadSearchPools(ctx, conn, s.opt.searchProfile.Profile, func(string) {}); err == nil {
				done(len(p.search.Projects))
			}
		}
		if err != nil {
			return p, fmt.Errorf("mix pools: search text: %w", err)
		}
	}
	done = s.listing("the people with an inbox")
	if p.people, err = loadMixPeople(ctx, conn, s.opt.rngSeed); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	done(len(p.people))
	var keys []string
	if h := s.issueRead; h != nil {
		keys = append(slices.Clone(h.top), h.rest...)
	}
	keys = append(keys, s.itemIssues()...)
	if len(keys) > 0 {
		for _, src := range mixSourceTables {
			done := s.listing("the question sources of " + src.Table)
			rows, err := conn.Query(ctx, `select issue_key, id::text from public.`+src.Table+` where issue_key = any($1)`, keys)
			if err != nil {
				return p, fmt.Errorf("mix pools: the question sources of %s: %w", src.Table, err)
			}
			var key, id string
			tag, err := pgx.ForEachRow(rows, []any{&key, &id}, func() error {
				p.sources[key] = append(p.sources[key], mixSourceRef{Kind: src.Kind, ID: id})
				return nil
			})
			if err != nil {
				return p, fmt.Errorf("mix pools: the question sources of %s: %w", src.Table, err)
			}
			done(int(tag.RowsAffected()))
		}
	}
	issueDocKeys, projectDocKeys, phaseKeys := docRouteKeys(s.replayRoutes())
	if err := loadMixDocs(ctx, conn, &p, s, issueDocKeys, false); err != nil {
		return p, fmt.Errorf("mix pools: issue documents: %w", err)
	}
	if err := loadMixDocs(ctx, conn, &p, s, projectDocKeys, true); err != nil {
		return p, fmt.Errorf("mix pools: project documents: %w", err)
	}
	if s.seeded() && len(phaseKeys) > 0 {
		if phaseKeys, err = strs(`select distinct issue_key from public.handoffs where `+mixSourceIssue("issue_key", 1)+` order by issue_key`, s.spans); err != nil {
			return p, fmt.Errorf("mix pools: the seed's issues with a handoff: %w", err)
		}
	}
	if len(phaseKeys) > 0 {
		done := s.listing("the handoff phases")
		if err := loadMixPhases(ctx, conn, &p, phaseKeys); err != nil {
			return p, fmt.Errorf("mix pools: handoff phases: %w", err)
		}
		done(len(p.phases))
	}
	planned := map[mixCorrelation]bool{}
	for _, e := range s.entries {
		planned[e.correlation] = true
	}
	if planned[correlateBlock] {
		done := s.listing("the document blocks")
		if p.blockPairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, block_id from public.document_block_texts order by md5(artifact_id::text) limit $1`); err != nil {
			return p, fmt.Errorf("mix pools: document blocks: %w", err)
		}
		done(len(p.blockPairs))
	}
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		if e.correlation != correlateVersion || p.targets[mount] != nil {
			continue
		}
		pool, err := loadMixTargetPool(ctx, conn, &p, s, e, mixVersionSpec, holeSpread(e.source.Keys, mixVersionSpec.hole).Distinct)
		if err != nil {
			return p, fmt.Errorf("mix pools: document versions: %w", err)
		}
		if pool != nil {
			p.targets[mount] = pool
		}
	}
	if planned[correlateRepo] || plannedQuery(s, drawRepo) {
		done := s.listing("the repositories")
		repoStrs, err := strs(`select repo from (select repo from public.spec_sources union select repo from public.deploys) r limit $1`, mixDocPairLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: repositories: %w", err)
		}
		done(len(repoStrs))
		for _, rp := range repoStrs {
			if owner, name, ok := strings.Cut(rp, "/"); ok && owner != "" && name != "" {
				p.repos = append(p.repos, [2]string{owner, name})
			}
		}
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return mixUploads[e.Method+" "+e.Route] }) {
		of, from, to := s.uploadWindow()
		done := s.listing("the uploads of " + mixUploadsWords[of])
		form, err := versionForm(ctx, conn)
		if err != nil {
			return p, fmt.Errorf("mix pools: the uploads of %s: %w", mixUploadsWords[of], err)
		}
		rows, err := conn.Query(ctx, `select v.size, coalesce(v.mime, '') from public.artifact_versions v where v.size is not null and not `+form.IsDocument("v")+` and v.created_at >= $1 and v.created_at < $2 limit $3`,
			from, to, mixPoolLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: the uploads of %s: %w", mixUploadsWords[of], err)
		}
		var size int
		var declared string
		if _, err := pgx.ForEachRow(rows, []any{&size, &declared}, func() error {
			p.uploadSizes, p.uploadWords = append(p.uploadSizes, size), append(p.uploadWords, mixTextType(declared))
			return nil
		}); err != nil {
			return p, fmt.Errorf("mix pools: the uploads of %s: %w", mixUploadsWords[of], err)
		}
		done(len(p.uploadSizes))
	}
	for _, owned := range mixPlannedOwnedPools(s) {
		done := s.listing("the rows of " + owned.table.pool())
		if err := loadMixOwned(ctx, conn, &p, owned, s.spans); err != nil {
			return p, fmt.Errorf("mix pools: the rows of %s: %w", owned.table.pool(), err)
		}
		done(len(p.owned[owned.table.pool()]))
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return mixOpenIssueWrites[e.Method+" "+e.Route] }) {
		done := s.listing("the open issues")
		open, err := strs(`select i.key from public.issues i where i.closed_at is null and ` + mixSharedTokenIssue + ` order by md5(i.key)`)
		if err != nil {
			return p, fmt.Errorf("mix pools: the open issues: %w", err)
		}
		done(len(open))
		p.openIssues, p.openSources = map[string]bool{}, map[string][]string{}
		for _, key := range p.closes.without(open) {
			p.openIssues[key] = true
			if project, number, err := splitIssueKey(key); err == nil && number <= s.spans[project] {
				p.openSources[project] = append(p.openSources[project], key)
			}
		}
	}
	if s.oneProject != nil {
		done := s.listing("the open issues of the one project")
		if p.board, err = loadMixBoardIssues(ctx, conn, s.listText, s.oneProject.Project); err != nil {
			return p, fmt.Errorf("mix pools: the open issues of the project %s: %w", s.oneProject.Project, err)
		}
		done(len(p.board.open))
		p.board = mixBoardIssues{open: p.closes.without(p.board.open), neighbours: p.closes.without(p.board.neighbours)}
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool {
		return e.Kind == kindWrite && strings.Contains(e.Route, "{key}")
	}) {
		done := s.listing("the visible issues")
		visible, err := strs(`select i.key from public.issues i where ` + mixSharedTokenIssue)
		if err != nil {
			return p, fmt.Errorf("mix pools: the visible issues: %w", err)
		}
		done(len(visible))
		p.visibleIssues = make(map[string]bool, len(visible))
		for _, key := range p.closes.without(visible) {
			p.visibleIssues[key] = true
		}
	}
	if err := loadMixTargets(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: the writes' targets: %w", err)
	}
	if err := loadMixEditSizes(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: the sizes of the documents to edit: %w", err)
	}
	if err := loadMixAnsweredSessions(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: the sessions that people wrote to: %w", err)
	}
	if err := loadMixWriteWeights(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: the weights of the writes: %w", err)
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
		done := s.listing("the handoffs of the seed's issues")
		if err := loadMixHandoffs(ctx, conn, &p, mixSourceIssue("issue_key", 1), s.spans); err != nil {
			return p, fmt.Errorf("mix pools: handoffs of the seed's issues: %w", err)
		}
		done(len(p.handoffs))
	case len(keys) > 0:
		done := s.listing("the handoffs")
		if err := loadMixHandoffs(ctx, conn, &p, `issue_key = any($1)`, keys); err != nil {
			return p, fmt.Errorf("mix pools: handoffs: %w", err)
		}
		done(len(p.handoffs))
	}
	if plannedQuery(s, drawFromVersion) {
		done := s.listing("the documents of two versions")
		if p.changePairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, max(number)::text from public.artifact_versions group by artifact_id having max(number) >= 2 order by md5(artifact_id::text) limit $1`); err != nil {
			return p, fmt.Errorf("mix pools: documents of two versions: %w", err)
		}
		done(len(p.changePairs))
	}
	if plannedQuery(s, drawRepo) {
		done := s.listing("the deployed repositories")
		if p.deployRepos, err = strs(`select distinct repo from public.deploys order by repo limit $1`, mixDocPairLimit); err != nil {
			return p, fmt.Errorf("mix pools: deployed repositories: %w", err)
		}
		done(len(p.deployRepos))
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return e.Method+" "+e.Route == "POST /api/v1/deploys" }) {
		if err := loadMixDeploys(ctx, conn, &p, s); err != nil {
			return p, fmt.Errorf("mix pools: deployed programs with live checks: %w", err)
		}
	}
	if err := loadMixReadItems(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	if err := loadMixItemRows(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	if err := loadMixReferenced(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	if err := loadMixEventPages(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	if err := loadMixEventPolls(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	if err := loadMixSized(ctx, conn, &p, s); err != nil {
		return p, fmt.Errorf("mix pools: %w", err)
	}
	return p, nil
}

func loadMixPeople(ctx context.Context, conn *pgx.Conn, rngSeed uint64) ([]string, error) {
	rows, err := conn.Query(ctx, `select distinct login from public.user_threads order by login`)
	if err != nil {
		return nil, fmt.Errorf("the logins with an inbox: %w", err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("the logins with an inbox: %w", err)
	}
	rand.New(rand.NewPCG(rngSeed, mixPeopleStream)).Shuffle(len(people), func(i, j int) { people[i], people[j] = people[j], people[i] })
	return people, nil
}

const mixDocPairLimit = 20000

var mixProjectDocumentReads = map[string]bool{
	"/api/v1/artifacts/{id}/asks":     true,
	"/api/v1/artifacts/{id}/comments": true,
	"/api/v2/artifacts/{id}/asks":     true,
	"/api/v2/artifacts/{id}/comments": true,
}

func mixPlainIDTable(route, hole string) mixIDTable {
	_, table := holeResolver(route, hole)
	switch {
	case table.Table != "artifacts":
	case mixProjectDocumentReads[route]:
		table.Where = "kind = 'doc' and issue_key is null"
	case hole == "room" || strings.Contains(route, "/documents/") || strings.HasSuffix(route, "/text") || strings.HasSuffix(route, "/spec-form") || strings.HasSuffix(route, "/blocks"):
		table.Where = "kind = 'doc' and not exists (select 1 from public.artifact_deletions d where d.artifact_id = artifacts.id and d.deleted_at is not null)"
	}
	return table
}

func mixPlannedIDPools(s *mixSetup) []mixIDTable {
	named := map[string]mixIDTable{}
	if s.docSockets > 0 {
		room := mixPlainIDTable(mixDocSocketRoute, "room")
		named[room.pool()] = room
	}
	for _, e := range s.entries {
		for _, hole := range routeHoles(e.Route) {
			res, _ := holeResolver(e.Route, hole)
			if res != resolveUUID || e.correlation.fills(hole) || e.correlation == correlateOwned ||
				(!s.seeded() && spreadRest(holeSpread(e.source.Keys, hole)) == 0) {
				continue
			}
			table := mixPlainIDTable(e.Route, hole)
			if how, _ := table.held(); how != "" {
				named[table.pool()] = table
			}
		}
	}
	var out []mixIDTable
	for _, pool := range sortedKeys(named) {
		out = append(out, named[pool])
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
	var routes []mixRoute
	sourceLimit := 0
	for _, route := range s.replayRoutes() {
		if !slices.Contains(routeHoles(route.Route), "slug") {
			continue
		}
		resolver, _ := holeResolver(route.Route, "key")
		if (resolver == resolveProject) == project && slices.Contains(routeHoles(route.Route), "key") {
			routes = append(routes, route)
			sourceLimit = max(sourceLimit, holeSpread(route.Keys, "key").Distinct)
		}
	}
	if len(routes) == 0 {
		return nil
	}
	owner, cond := "issue_key", mixSourceIssue("a.issue_key", 1)
	if project {
		owner, cond = "project_key", "a.issue_key is null and a.project_key in (select jsonb_object_keys($1::jsonb))"
	}
	done := s.listing("the documents of each " + owner)
	rows, err := conn.Query(ctx, `with eligible as materialized (
		select a.id, a.`+owner+` as owner, a.slug from public.artifacts a
		where a.kind = 'doc' and `+cond+`
			and not exists (select 1 from public.artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
	)
	select a.owner, a.slug,
		coalesce(array_agg(av.number::text order by av.number) filter (where av.number is not null), '{}')
		from (select eligible.*, dense_rank() over (order by (owner = any($2)) desc, md5(owner), owner) as place from eligible) a
		left join public.artifact_versions av on av.artifact_id = a.id
		where a.place <= $3
		group by a.id, a.owner, a.slug order by md5(a.owner), a.slug`, s.spans, keys, max(1, min(mixPoolLimit, sourceLimit+len(keys))))
	if err != nil {
		return err
	}
	var owners []string
	var own, slug string
	var versions []string
	tag, err := pgx.ForEachRow(rows, []any{&own, &slug, &versions}, func() error {
		if _, ok := p.docs[own]; !ok {
			owners = append(owners, own)
		}
		p.docs[own] = append(p.docs[own], mixDoc{slug: slug, versions: slices.Clone(versions)})
		return nil
	})
	if err != nil {
		return err
	}
	done(int(tag.RowsAffected()))
	if project {
		p.docProjects = owners
	} else {
		p.docIssues = owners
	}
	for _, route := range routes {
		spread := holeSpread(route.Keys, "slug")
		population, available := chooseMixDocs(holeSpread(route.Keys, "key"), spread, owners, p.docs)
		p.docRoutes[route.Route] = population
		p.docSlugs[route.Route] = available
		coupling, err := newMixDocCoupling(
			mixDocClasses(holeSpread(route.Keys, "key"), population.tail, func(key string) string {
				if stand, ok := population.stand[key]; ok {
					return stand
				}
				if slices.Contains(owners, key) {
					return key
				}
				return ""
			}),
			mixDocClasses(spread, available.tail, func(key string) string {
				if stand, ok := available.stand[key]; ok {
					return stand
				}
				if slices.Contains(available.list, key) {
					return key
				}
				return ""
			}), p.docs)
		if err != nil {
			return fmt.Errorf("%s %s: %w", route.Method, route.Route, err)
		}
		p.docJoint[route.Route] = coupling
	}
	return nil
}

func loadMixDeploys(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	done := s.listing("the deployed programs with live checks")
	_, from, to := s.heldDay()
	rows, err := conn.Query(ctx, `with recursive subjects as (
		select distinct candidate.issue_key as key from public.check_results r
		cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
		join public.issues i on i.key = candidate.issue_key and i.closed_at is null
		where r.check_subject in ('production', 'graph')
			and not exists (select 1 from public.check_result_retractions x where x.result_id = r.id)
	), `+refs.IssueRepoTerms+`,
	live as (
		select distinct lower(`+refs.IssueRepoResolved+`) as repo, r.check_program as program
		from public.issues i `+refs.IssueRepoJoin+`
		join public.check_results r on i.key in (r.issue_key, r.check_issue_key)
		where i.key in (select key from subjects) and i.closed_at is null
			and r.check_subject in ('production', 'graph')
			and not exists (select 1 from public.check_result_retractions x where x.result_id = r.id)
			and not `+refs.IssueRepoTooDeep+` and `+refs.IssueRepoResolved+` is not null
	), candidates as (
		select repo, program from live where program <> ''
		union
		select l.repo, d.program from live l join public.deploys d on lower(d.repo) = l.repo where l.program = ''
	)
	select c.repo, c.program, (select count(*)::double precision from public.deploys d
		where lower(d.repo) = c.repo and d.program = c.program and d.deployed_at >= $1 and d.deployed_at < $2)
	from candidates c where c.program ~ '^[a-z0-9-]{1,64}$' order by c.repo, c.program`, from, to)
	if err != nil {
		return err
	}
	var repo, program string
	var weight float64
	_, err = pgx.ForEachRow(rows, []any{&repo, &program, &weight}, func() error {
		if _, _, err := refs.ParseGitHubRepo(repo); err != nil {
			return nil
		}
		p.deployPairs = append(p.deployPairs, [2]string{repo, program})
		p.deployCum = append(p.deployCum, weight)
		return nil
	})
	if err != nil {
		return err
	}
	done(len(p.deployPairs))
	total := 0.0
	for _, weight := range p.deployCum {
		total += weight
	}
	if total == 0 {
		for i := range p.deployCum {
			p.deployCum[i] = 1
		}
		total = float64(len(p.deployCum))
	}
	cumulative := 0.0
	for i, weight := range p.deployCum {
		cumulative += weight / total
		p.deployCum[i] = cumulative
	}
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

func loadMixSeedIDs(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup, table mixIDTable) error {
	where := ""
	if table.Where != "" {
		where = " where " + table.Where
	}
	how, _ := table.held()
	replicated := how == mixIDReplicated
	multiple := max(1, s.copy.Multiple)
	if !replicated {
		multiple = 1
	}
	source, replica := "true", "source.id"
	if replicated && multiple > 1 {
		source = `exists (select 1 from loadtest_mix_ids twin where twin.id = md5(h.id || ':1')::uuid::text)`
		replica = `case when r.k = 0 then source.id else md5(source.id || ':' || r.k)::uuid::text end`
	}
	if p.idReplicas == nil {
		p.idReplicas = map[string]map[string][]string{}
	}
	pool := table.pool()
	p.idReplicas[pool] = map[string][]string{}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`create temporary table loadtest_mix_ids on commit drop as select ` + table.Column + `::text as id from public.` + table.Table + where,
			`create index on loadtest_mix_ids (id)`,
			`analyze loadtest_mix_ids`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `with source as (
			select h.id from loadtest_mix_ids h where `+source+` order by md5(h.id) limit $1
		)
		select source.id, array_agg(h.id order by r.k) from source
		cross join generate_series(0, $2::integer - 1) r(k) join loadtest_mix_ids h on h.id = `+replica+`
		group by source.id order by md5(source.id)`, mixPoolLimit, multiple)
		if err != nil {
			return err
		}
		var id string
		var replicas []string
		_, err = pgx.ForEachRow(rows, []any{&id, &replicas}, func() error {
			p.ids[pool] = append(p.ids[pool], id)
			p.idReplicas[pool][id] = slices.Clone(replicas)
			return nil
		})
		return err
	})
}
