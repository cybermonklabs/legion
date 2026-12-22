package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
	"log"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The run of a saved mix's replay (mix_replay.go): its requests, open loop at the entries' rates,
// each GET of a person with that person's last validator; its document sockets; the messages
// addressed to one in twenty of its sessions; and its record in summary.json's mix.

// mixTags are the validators of the replay's people: per simulated person and per path with its
// query, the ETag of their last 2xx answer, which their next request of that path sends in
// If-None-Match, as a browser's HTTP cache does. Agents send none: neither envoy-client's Dispatch
// client nor the daemon's sets If-None-Match, so the replay's agent reads are unconditional (the
// draw's conditional). A 304 keeps the tag, a 2xx with another tag replaces it, and a 2xx with
// none leaves the path unconditional.
type mixTags struct {
	mu   sync.Mutex
	tags map[[2]string]string
}

func newMixTags() *mixTags { return &mixTags{tags: map[[2]string]string{}} }

// ifNoneMatch is the tag reader last got on path, "" for none.
func (t *mixTags) ifNoneMatch(reader, path string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tags[[2]string{reader, path}]
}

// observe keeps what an answer of status with etag tells reader's next request of path.
func (t *mixTags) observe(reader, path string, status int, etag string) {
	if status/100 != 2 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := [2]string{reader, path}
	if etag == "" {
		delete(t.tags, key)
		return
	}
	t.tags[key] = etag
}

// mixSuccess says an answer of the replay succeeded: a 2xx, or a 304 to a conditional read. Any
// other 3xx is not.
func mixSuccess(status int) bool { return status/100 == 2 || status == http.StatusNotModified }

// mixEntryCounts are one entry's arrivals in the window and those the in-flight cap dropped, and,
// for an entry of the search family, its 2xx answers in the window that list their items, those
// that list at least one, and those that list none at all (searchItemsFound).
type mixEntryCounts struct {
	offered, dropped                         atomic.Int64
	searchAnswers, searchFound, searchNoList atomic.Int64
}

// mixWrite is one write the replay sent: its marker, entry, status, project, primary event type and
// whether it was in the window.
type mixWrite struct {
	marker   int64
	entry    string
	status   int
	inWindow bool
	// project is the project the write's body named (its target), "" for a write that names none.
	project string
	// eventType is the primary event the write's route appends with its marker (mixWriteEventType),
	// the commit rows of which are the write's own copies; "" for a route with no known primary
	// event, left out of lost and doubled.
	eventType string
}

// mixRun is a run's replay state.
type mixRun struct {
	setup *mixSetup
	tags  *mixTags
	// inflightCap is the requests the step holds open at once (maxRequestsInFlight); a request
	// over it is dropped, never sent.
	inflightCap int64
	counts      map[string]*mixEntryCounts
	// numbers are the issue numbers the run's creates were answered with, by project, for
	// effects.number_gaps.
	numbers  *collector[effectsNumber]
	writes   *collector[mixWrite]
	remapped atomic.Int64
	// uploads and uploadBytes are the in-window uploads the run sent and their files' bytes.
	uploads     atomic.Int64
	uploadBytes atomic.Int64
	docs        mixSocketCounts
	docOpen     atomic.Int64
	docReconn   atomic.Int64
	messages    mixMessageCounts
	msgSent     atomic.Int64
	msgOK       atomic.Int64
	lg          *log.Logger
}

func newMixRun(s *mixSetup, lg *log.Logger) *mixRun {
	mr := &mixRun{setup: s, tags: newMixTags(), inflightCap: maxRequestsInFlight, counts: map[string]*mixEntryCounts{},
		writes: newCollector[mixWrite](1 << 14), numbers: newCollector[effectsNumber](1 << 10), lg: lg}
	for _, e := range s.entries {
		mr.counts[e.Name] = &mixEntryCounts{}
	}
	return mr
}

// newMixStep lays out a mix run's one population: the sessions the mix registers, which follow no
// issue topic, and no event generator, since the mix's writes are entries of its own.
func newMixStep(cfg runConfig, lg *log.Logger, nonce int64) *step {
	s := cfg.mixReplay
	p := &population{name: populationBaseline, mix: cfg.mix, routes: cfg.routes, requests: s.totalPerSecond(),
		eventStream: eventStream, requestStream: requestStream, sessions: make([]session, s.sessions)}
	return &step{cfg: cfg, lg: lg, nonce: nonce, pops: []*population{p}, ids: s.sessionIDs()}
}

// prepareMix reads the copy's own pools the replay draws from (its ids, the question-map sources
// of the issues the issue read's spread names, the words of its titles) and plans the replay over
// them, before the window opens.
func (st *step) prepareMix(ctx context.Context) error {
	s := st.cfg.mixReplay
	pools, err := loadMixPools(ctx, st.cfg.ep.pg, s)
	if err != nil {
		return err
	}
	planned, err := planMixSetup(s.opt, s.doc, s.mixSHA, s.copy, s.copySHA, pools)
	if err != nil {
		return err
	}
	st.mix = newMixRun(planned, st.lg)
	st.lg.Printf("mix: %d entries at %.1f requests/s (r %g, hour %s), %d sessions polling %.1f/s (s %g), %d live and %d document sockets, %d left out; pools: %d words, sources of %d issues, %d uploads of the mix's day (%d bytes)",
		len(planned.entries), planned.totalPerSecond()-planned.pollsPerSecond, s.opt.rate, s.opt.hour, planned.sessions, planned.pollsPerSecond, s.opt.sessions,
		planned.liveSockets, planned.docSockets, len(planned.leftOut), len(pools.words), len(pools.sources), len(pools.uploadSizes), sumSizes(pools.uploadSizes))
	return nil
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
		rows, err := conn.Query(ctx, `select size from public.artifact_versions where size is not null and markdown is null and created_at >= $1 and created_at < $2 limit $3`,
			s.doc.Source.From, s.doc.Source.To, mixPoolLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: the uploads of the mix's day: %w", err)
		}
		if p.uploadSizes, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return p, fmt.Errorf("mix pools: the uploads of the mix's day: %w", err)
		}
	}
	for _, owned := range mixPlannedOwnedPools(s) {
		if err := loadMixOwned(ctx, conn, &p, owned); err != nil {
			return p, fmt.Errorf("mix pools: the rows of %s: %w", owned.table.pool(), err)
		}
	}
	// The handoffs, documents of two versions and deployed repositories a read's query names
	// (correlate, modeledQuery), read only where a read names them.
	if keys := queryKeys(s, drawHandoffIDs); len(keys) > 0 {
		if err := loadMixHandoffs(ctx, conn, &p, keys); err != nil {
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
func loadMixOwned(ctx context.Context, conn *pgx.Conn, p *mixPools, owned mixOwnedPool) error {
	t := owned.table
	where := ""
	if t.Where != "" {
		where = " and " + t.Where
	}
	// The tables, columns, expressions and conditions are mixUUIDTables', never input.
	rows, err := conn.Query(ctx, `select `+t.Column+`::text, `+t.Issue+` from public.`+t.Table+` where `+t.Issue+` is not null`+where+
		` order by (`+t.Column+`::text = any($1)) desc, md5(`+t.Column+`::text) limit $2`, owned.top, mixPoolLimit)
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

// plannedQuery is whether a read's query template holds draw (mixQueryReads).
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

// loadMixHandoffs reads the handoff ids of the issues keys names.
func loadMixHandoffs(ctx context.Context, conn *pgx.Conn, p *mixPools, keys []string) error {
	rows, err := conn.Query(ctx, `select issue_key, array_agg(id::text order by md5(id::text)) from public.handoffs where issue_key = any($1) group by issue_key order by issue_key`, keys)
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

// loadMixPhases reads each issue's handoff phases.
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

// loadMixPairs reads q's two text columns into pairs, bounded by mixDocPairLimit.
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

// runMix sends the replay's requests open loop at the entries' rates together, each arrival
// drawing its entry and its request from the population's request stream; done closes once every
// request has returned. An arrival over the in-flight cap is dropped and counted. In the
// pre-window phase (-phase-copies M) each arrival is a write sent M times at its offset, copy k to
// replica k of its item (drawCopies), and an arrival is dropped whole.
func (st *step) runMix(ctx context.Context, a *api, p *population) (load *requestLoad, done <-chan struct{}) {
	mr := st.mix
	load = &requestLoad{recs: newCollector[reqRec](1 << 16), pace: st.newPacer()}
	d := newMixDrawer(mr.setup, st.ids, st.nonce, func() int64 { return st.marker.Add(1) })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		var wg sync.WaitGroup
		defer wg.Wait()
		st.openLoop(ctx, p.requestStream, mr.setup.drawnPerSecond(), load.pace, func(r *rand.Rand, at time.Time, in bool) {
			load.pace.record(at, time.Now())
			var reqs []mixRequest
			if mr.setup.opt.phaseCopies > 0 {
				reqs = d.drawCopies(r.Uint64())
			} else {
				reqs = []mixRequest{d.draw(r)}
			}
			c := mr.counts[reqs[0].entry.Name]
			if in {
				c.offered.Add(int64(len(reqs)))
			}
			if st.inflight.Load()+int64(len(reqs)) > mr.inflightCap {
				if in {
					c.dropped.Add(int64(len(reqs)))
					load.dropped.Add(int64(len(reqs)))
				}
				return
			}
			for _, req := range reqs {
				st.inflight.Add(1)
				wg.Go(func() {
					defer st.inflight.Add(-1)
					mr.send(ctx, a, req, in, load.recs)
				})
			}
		})
	}()
	return load, closed
}

// send sends one request with its reader's validator, keeps what its answer tells the next, and
// records it when it is in the window.
func (mr *mixRun) send(ctx context.Context, a *api, req mixRequest, in bool, recs *collector[reqRec]) {
	opts := sendOptions{anonymous: req.anonymous}
	if req.conditional {
		opts.ifNoneMatch = mr.tags.ifNoneMatch(req.reader, req.path)
	}
	var res callResult
	if contentType, payload, err := requestPayload(req.body); err != nil {
		res = callResult{err: err}
	} else {
		res = a.send(ctx, req.method, req.path, req.who, contentType, payload, "", opts)
	}
	if up, ok := req.body.(mixUpload); ok && in {
		mr.uploads.Add(1)
		mr.uploadBytes.Add(int64(up.Size))
	}
	if req.conditional && res.err == nil {
		mr.tags.observe(req.reader, req.path, res.status, res.etag)
	}
	if req.marker > 0 {
		mr.writes.add(mixWrite{marker: req.marker, entry: req.entry.Name, status: res.status, inWindow: in, project: req.target, eventType: mixWriteEventType[req.entry.Method+" "+req.entry.Route]})
		if in && res.status/100 == 2 && req.entry.Method == http.MethodPost && req.entry.Route == "/api/v1/issues" {
			if project, number, ok := createdIssue(res.body); ok {
				mr.numbers.add(effectsNumber{Project: project, Number: number})
			}
		}
	}
	if !in {
		return
	}
	if req.entry.Family == familySearch && res.err == nil && res.status/100 == 2 {
		c := mr.counts[req.entry.Name]
		switch found, listed := searchItemsFound(res.body); {
		case !listed:
			c.searchNoList.Add(1)
		case found:
			c.searchAnswers.Add(1)
			c.searchFound.Add(1)
		default:
			c.searchAnswers.Add(1)
		}
	}
	mr.remapped.Add(int64(req.remapped))
	recs.add(reqRec{
		route: req.entry.Name, status: res.status, code: res.code, connFailure: res.connFailure,
		transport: res.err != nil,
		tolerated: res.err == nil && res.status == http.StatusNotModified,
		at:        res.start,
		latency:   time.Duration(res.end - res.arrival()),
		connWait:  res.connWait,
	})
}

// searchItemsFound reads a search answer's list of items: an array, as the related-items check
// answers, or an object's results or items, as the search routes answer. listed is false for an
// answer that holds no such list, and found whether the list holds at least one item.
func searchItemsFound(body []byte) (found, listed bool) {
	var list []json.RawMessage
	if json.Unmarshal(body, &list) == nil {
		return len(list) > 0, true
	}
	var page struct {
		Results *[]json.RawMessage `json:"results"`
		Items   *[]json.RawMessage `json:"items"`
	}
	if json.Unmarshal(body, &page) != nil {
		return false, false
	}
	switch {
	case page.Results != nil:
		return len(*page.Results) > 0, true
	case page.Items != nil:
		return len(*page.Items) > 0, true
	}
	return false, false
}

// markers are the counters of the replay's writes in the window, whose commit rows the run reads.
func (mr *mixRun) markers() []int64 {
	var out []int64
	for _, w := range mr.writes.snapshot() {
		if w.inWindow {
			out = append(out, w.marker)
		}
	}
	return out
}

// createdIssue reads the project and issue number of a POST /api/v1/issues 2xx answer from the
// created issue's key (e.g. "ACME-11" is project ACME, number 11); ok is false when the answer
// names no key of that shape.
func createdIssue(body []byte) (project string, number int, ok bool) {
	var ans struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(body, &ans) != nil {
		return "", 0, false
	}
	i := strings.LastIndex(ans.Key, "-")
	if i <= 0 || i == len(ans.Key)-1 {
		return "", 0, false
	}
	n, err := strconv.Atoi(ans.Key[i+1:])
	if err != nil {
		return "", 0, false
	}
	return ans.Key[:i], n, true
}

// mixWriteEventType maps every mix write route (method and mount, the keys of mixBodyGens) to the
// one event its handler appends that carries the write's marker, or "" for a route whose write
// carries no marker into any committed event. Counting the commit rows of a write's own event type,
// not every row of its marker, tells a lost write (none) from a doubled one (more than one) without
// counting the other marker-carrying events a write may append (an issue create's spec artifact). A
// "" route's writes are left out of lost and doubled. Every route mixBodyGens serves has an entry
// (TestEveryMixWriteRouteHasAnEventTypeEntry), each citing the handler it was read from.
var mixWriteEventType = map[string]string{
	// createIssue appends issue.created, whose payload carries the title and spec the marker is in
	// (internal/dispatch/api/issue_create.go:655).
	"POST /api/v1/issues": evIssueCreated,
	// writeComment appends comment.created, carrying the body the marker is in
	// (internal/dispatch/api/comment_create.go:1423).
	"POST /api/v1/issues/{key}/comments": evCommentCreated,
	// openAsk appends ask.opened, carrying the question the marker is in
	// (internal/dispatch/api/asks.go:404).
	"POST /api/v1/issues/{key}/asks": evAskOpened,
	// createMessage appends message.created for a message with no in_reply_to, carrying the body the
	// marker is in; the agent and issue message routes share it (internal/dispatch/api/messages.go:473).
	"POST /api/v1/agents/{session_id}/messages": evMessageCreated,
	"POST /api/v1/issues/{key}/messages":        evMessageCreated,
	// patchIssue appends issue.updated for a non-closing write, naming the issue the marker's title
	// is in (internal/dispatch/api/issue_patch.go:917).
	"PATCH /api/v1/issues/{key}": evIssueUpdated,
	// storeUpload appends artifact.created for a newly uploaded document, which the replay always
	// uploads (a document named for the marker), carrying its name and content
	// (internal/dispatch/api/artifacts.go:1052).
	"POST /api/v1/issues/{key}/artifacts":   evArtifactCreated,
	"POST /api/v1/projects/{key}/artifacts": evArtifactCreated,
	// recordHandoff appends handoff.recorded, carrying the handoff the marker is in
	// (internal/dispatch/api/handoffs.go:137).
	"POST /api/v1/issues/{key}/handoffs/{phase}": "handoff.recorded",
	// recordResult appends result.recorded, carrying the observed text the marker is in
	// (internal/dispatch/api/results.go:653).
	"POST /api/v1/issues/{key}/results": "result.recorded",
	// retractResult appends result.retracted, carrying the reason the marker is in
	// (internal/dispatch/api/results_retract.go:170).
	"POST /api/v1/results/{id}/retract": "result.retracted",
	// editComment appends comment.edited, carrying the new body the marker is in
	// (internal/dispatch/api/comment_actions.go:360).
	"PATCH /api/v1/comments/{id}": evCommentEdited,
	// the ask.answered transition carries the answer text the marker is in
	// (internal/dispatch/api/ask_transitions.go:86).
	"POST /api/v1/asks/{id}/answer": evAskAnswered,

	// The routes whose write carries no marker into any committed event, left out of lost and doubled:
	//   - genClaim, genDesignGates and genRoleHolders send an actor-only or empty body with no
	//     marker (mix_replay.go), so the events they append carry none.
	"POST /api/v1/issues/{key}/claim":       "",
	"PUT /api/v1/issues/{key}/design-gates": "",
	"PUT /api/v1/issues/{key}/role-holders": "",
	//   - genPlanRecord and genPlanReview send a fixed body with no marker (mix_replay.go).
	"PUT /api/v1/issues/{key}/plans/{id}":      "",
	"POST /api/v1/artifacts/{id}/plan-reviews": "",
	//   - steps.go appends no event at all, so a step record and its rating emit none, marker or not.
	"PUT /api/v1/issues/{key}/steps/{id}":        "",
	"PUT /api/v1/issues/{key}/steps/{id}/rating": "",
	//   - a dry-run result records nothing (internal/dispatch/api/results.go), so it appends no event.
	"POST /api/v1/issues/{key}/results/dry-run": "",
	//   - an approval request's ask.opened event carries the fixed approval question, not the summary
	//     the marker is in (internal/dispatch/api/reviews.go:40-47, asks.go:404).
	"POST /api/v1/artifacts/{id}/approval-requests": "",
	//   - genArtifactEdit sends no ops, so the edit changes nothing and writes no artifact.version
	//     event its summary could ride (internal/dispatch/api/artifacts.go:2024, mix_replay.go).
	"POST /api/v1/artifacts/{id}/edits": "",
	//   - genDeploy names a commit as a hex digest of the marker, not the marker itself (mix_replay.go).
	"POST /api/v1/deploys": "",
	//   - the markdown round-trips write nothing (mix_replay.go).
	"POST /api/v1/markdown/round-trip":      "",
	"POST /api/v1/markdown/file-round-trip": "",
	//   - the me/* read marks and the inbox dismiss send a mark with no marker (mix_replay.go).
	"PUT /api/v1/me/documents/{id}/read": "",
	"PUT /api/v1/me/issues/{key}/state":  "",
	"PUT /api/v1/me/threads/{id}/read":   "",
	"POST /api/v1/me/inbox/dismiss":      "",
}

// effects is the run's effects.json record (effectsInput): its acknowledged in-window writes whose
// route appends a marker-carrying event (mixWriteEventType), each with the count of commit rows the
// database holds of its marker and that event type (commits, read back by readCommits with no second
// query); the issue numbers its creates were answered with; and the live subscribers' missed and
// out-of-order frames (frames). A write whose route appends no such event is left out, as its route's
// entry records. The replay creates no blocked_by link, so effectsInput.Links is empty. nonce names
// the run's markers.
func (mr *mixRun) effects(nonce int64, commits []commitRow, frames mixFrames) effectsInput {
	// One write can append several events that all carry its marker, so a copy of the write is a
	// commit row of its marker and its own primary event type, not any row of its marker.
	type markerType struct {
		marker int64
		typ    string
	}
	count := map[markerType]int{}
	for _, c := range commits {
		count[markerType{c.Marker, c.Type}]++
	}
	var writes []effectsWrite
	for _, w := range mr.writes.snapshot() {
		if !w.inWindow || w.status/100 != 2 || w.eventType == "" {
			continue
		}
		writes = append(writes, effectsWrite{Kind: w.entry, Ref: markerTag(nonce, w.marker), Project: w.project, DBCount: count[markerType{w.marker, w.eventType}]})
	}
	return effectsInput{Writes: writes, Numbers: mr.numbers.snapshot(), Subscribers: framesSubscribers(frames)}
}

// framesSubscribers re-expresses the run's live-frame tally (frames) as effectsInput subscribers so
// loadgen effects and the judge read effects.missed_frames and effects.out_of_order from
// effects.json alone: one owner owed the frames it missed and got the rest, and one owner per
// out-of-order frame whose two got seqs stand out of order. A run whose sockets were owed no frame
// at all (Expected 0) has no subscriber, so the two frame measures are unmeasured, not a pass.
func framesSubscribers(f mixFrames) []effectsSubscriber {
	if f.Expected == 0 {
		return nil
	}
	s := effectsSubscriber{Name: "live", Owed: map[string][]int64{}, Got: map[string][]int64{}}
	owed := make([]int64, f.Missed+1)
	for i := range owed {
		owed[i] = int64(i + 1)
	}
	s.Owed["frames"] = owed
	s.Got["frames"] = []int64{int64(f.Missed + 1)}
	for i := range f.OutOfOrder {
		s.Got[fmt.Sprintf("out-of-order-%d", i)] = []int64{2, 1}
	}
	return []effectsSubscriber{s}
}

// startDocSockets opens the replay's document sockets on /ws/doc/{room}, each on a room the
// mix's room spread draws (an artifact of the copy by K4's id rule), as person-doc-<i>, and
// reopens each that ends until ctx does.
func (st *step) startDocSockets(ctx context.Context) *sync.WaitGroup {
	mr := st.mix
	var wg sync.WaitGroup
	n := mr.setup.docSockets
	mr.docs.Registered = n
	if n == 0 {
		return &wg
	}
	base := "ws" + strings.TrimPrefix(st.cfg.ep.dispatch, "http")
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	creatable := strconv.Itoa(pmdoc.SchemaCreatable())
	rooms := mr.setup.docRooms(n)
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second, EnableCompression: true}
	for i, room := range rooms {
		url := base + "/ws/doc/" + room + "?schema_version=" + schema + "&schema_creatable=" + creatable
		person := fmt.Sprintf("person-doc-%d", i)
		wg.Go(func() {
			opened := false
			for ctx.Err() == nil {
				header, err := personHeader(ctx, url, person)
				if err != nil {
					sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
					continue
				}
				conn, _, err := dialer.DialContext(ctx, url, header)
				if err != nil {
					sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
					continue
				}
				if opened {
					mr.docReconn.Add(1)
				}
				opened = true
				mr.docOpen.Add(1)
				// The server keeps a socket that sends the editor's opening handshake; a reader
				// that only reads is dropped (mixDocHandshake).
				if err := mixDocHandshake(conn, room, schema); err != nil {
					_ = conn.Close()
					mr.docOpen.Add(-1)
					sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
					continue
				}
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						break
					}
				}
				stop()
				_ = conn.Close()
				mr.docOpen.Add(-1)
				sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
			}
		})
	}
	return &wg
}

// mixDocHandshake sends a document socket's opening frames the editor sends
// (packages/dispatch/web/src/features/doc/connection.ts): the Hocuspocus auth token, the page's
// schema version, and sync step 1, so the server admits the socket and answers the room's sync.
// The socket is read-only: the replay observes the room and never writes an update to it.
func mixDocHandshake(conn *websocket.Conn, room, schema string) error {
	auth := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(hocuspocusAuthToken)
		e.WriteVarString(schema)
	})
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteMessage(websocket.BinaryMessage, hocuspocusFrame(room, hocuspocusAuth, auth)); err != nil {
		return err
	}
	return conn.WriteMessage(websocket.BinaryMessage, hocuspocusFrame(room, hocuspocusSync, ygsync.EncodeSyncStep1(crdt.New())))
}

// docRooms are n rooms: the room hole's source values by its spread, each mapped to a replica,
// else the copy's own ids of the room's table.
func (s *mixSetup) docRooms(n int) []string {
	r := rand.New(rand.NewPCG(s.opt.rngSeed, 0x646f63))
	_, room := holeResolver(mixDocSocketRoute, "room")
	held, _ := room.held()
	var h *mixHoleDraw
	for _, route := range s.doc.Routes {
		if route.Route == mixDocSocketRoute {
			for _, k := range route.Keys {
				if k.Hole == "room" {
					h = s.newHoleDraw(route.Route, k)
				}
			}
		}
	}
	out := make([]string, 0, n)
	for len(out) < n {
		src, pooled := "", false
		if h != nil {
			src, pooled = h.draw(r)
		}
		if src == "" {
			if ids := s.pools.ids[room.pool()]; len(ids) > 0 {
				src = ids[r.IntN(len(ids))]
				pooled = true
			}
		}
		if !pooled && held == mixIDReplicated {
			src = copyReplicaID(src, r.IntN(s.copy.Multiple))
		}
		out = append(out, src)
	}
	return out
}

// startMessages addresses one message to one in twenty of the registered sessions, each at a time
// of the window drawn from its own stream, as a person, so some answers polls answer non-empty. A
// message whose time a window end file's early end passes is not sent.
func (st *step) startMessages(ctx context.Context, a *api) *sync.WaitGroup {
	mr := st.mix
	var wg sync.WaitGroup
	targets := mixMessageSessions(st.ids)
	mr.messages.Sessions = len(targets)
	r := rand.New(rand.NewPCG(st.cfg.rngSeed, 0x6d7367))
	window := st.winEnd.Sub(st.winStart)
	for _, id := range targets {
		at := st.winStart.Add(time.Duration(r.Float64() * float64(window)))
		marker := st.marker.Add(1)
		body := map[string]any{"body": markerTag(st.nonce, marker) + " a message to the session from the load test", "delivery": "btw"}
		wg.Go(func() {
			if !st.windowEnd.waitBefore(ctx, at) {
				return
			}
			mr.msgSent.Add(1)
			res := a.callMix(ctx, http.MethodPost, "/api/v1/agents/"+id+"/messages", who{person: "person-0"}, body, sendOptions{})
			mr.writes.add(mixWrite{marker: marker, entry: "message to a session", status: res.status, inWindow: true})
			if res.ok() {
				mr.msgOK.Add(1)
			} else if res.err == nil {
				mr.lg.Printf("mix: message to %s: %d %s", id, res.status, trunc(res.body))
			}
		})
	}
	return &wg
}

// mixSocketCounts are one socket route's sockets: those the run opens, those open at the window's
// end, and the reopenings after a socket ended.
type mixSocketCounts struct {
	Registered  int   `json:"registered"`
	Open        int64 `json:"open"`
	Reconnected int64 `json:"reconnected"`
}

// mixMessageCounts are the messages addressed to sessions: the sessions, the messages sent and
// those answered 2xx.
type mixMessageCounts struct {
	Sessions int   `json:"sessions"`
	Sent     int64 `json:"sent"`
	OK       int64 `json:"ok"`
}

// mixRecord is summary.json's mix: the base mix, the copy, the multiples and the changes, and per
// entry what was offered, sent, answered and dropped, with the replay's 304 share beside the
// mix's. The judge (Part D) marks the run unmeasured when an entry sent less than
// mixUnmeasuredBelow of what it was offered (Unmeasured). The planned entries and Sockets, the
// socket routes the run held sockets of, are what judge-input judges the families and the routes
// over routeDailyJudged a day by.
type mixRecord struct {
	MixSHA256       string           `json:"mix_sha256"`
	CopySHA256      string           `json:"copy_sha256"`
	MixHour         string           `json:"mix_hour"`
	RateMultiple    float64          `json:"rate_multiple"`
	Tenfold         mixTenfold       `json:"tenfold"`
	SessionMultiple float64          `json:"session_multiple"`
	CorpusMultiple  int              `json:"corpus_multiple"`
	Changes         []mixChange      `json:"changes,omitempty"`
	Only            string           `json:"only,omitempty"`
	Entries         []mixEntryRecord `json:"entries"`
	Sockets         []mixSocketPlan  `json:"sockets,omitempty"`
	Unmeasured      bool             `json:"unmeasured"`
	// UnmeasuredEntries name the entries that sent less than mixUnmeasuredBelow of their offer.
	UnmeasuredEntries []string `json:"unmeasured_entries,omitempty"`
	// Remapped counts the in-window requests' keys the copy does not hold, drawn again from their
	// project.
	Remapped int64 `json:"remapped"`
	// Uploads are the run's uploads beside the copy's uploads of the mix's day, whose sizes they
	// were drawn from.
	Uploads        mixUploadCounts `json:"uploads"`
	Sessions       int             `json:"sessions"`
	PollsPerSecond float64         `json:"polls_per_second"`
	// LiveSockets are the browser sockets the run opened on /ws/live, the dashboard's own
	// (startDashboard): registered, open at the window's end and reopened after an earlier socket
	// ended; DocSockets the document sockets counted the same way.
	LiveSockets mixSocketCounts  `json:"live_sockets"`
	DocSockets  mixSocketCounts  `json:"doc_sockets"`
	Messages    mixMessageCounts `json:"messages"`
	// Writes are the marked writes of the window, Committed those whose event the commit rows
	// hold, CommitTimes those rows with a commit time (none with track_commit_timestamp off).
	Writes      int          `json:"writes"`
	Committed   int          `json:"committed"`
	CommitTimes int          `json:"commit_times"`
	LeftOut     []mixLeftOut `json:"left_out,omitempty"`
	Frames      mixFrames    `json:"frames"`
}

// mixFrames are the live sockets' frames of the run's own committed marked writes: each socket
// should get each such event once (Expected, the events times the sockets), Got those that came
// in the window, Missed the difference, and OutOfOrder those whose id was not above the previous
// frame's of the same owner on the same connection. The run re-expresses Missed and OutOfOrder as
// effects.json's subscribers (framesSubscribers), from which Part D's effects.missed_frames and
// effects.out_of_order are judged.
type mixFrames struct {
	Events     int `json:"events"`
	Expected   int `json:"expected"`
	Got        int `json:"got"`
	Missed     int `json:"missed"`
	OutOfOrder int `json:"out_of_order"`
}

// mixEntryRecord is one entry of the run.
type mixEntryRecord struct {
	Name      string      `json:"name"`
	Method    string      `json:"method"`
	Route     string      `json:"route"`
	Family    routeFamily `json:"family"`
	Kind      routeKind   `json:"kind"`
	PerSecond float64     `json:"per_second"`
	// RequestsPerDay is the requests a day of the named day the entry stands for after the
	// changes (mixEntry.perDay).
	RequestsPerDay float64 `json:"requests_per_day"`
	Offered        int64   `json:"offered"`
	Sent           int64   `json:"sent"`
	Answered       int64   `json:"answered"`
	Dropped        int64   `json:"dropped"`
	OK             int64   `json:"ok"`
	// NotModifiedShare is the replay's share of answered requests that were 304, MixNotModified
	// the mix's.
	NotModifiedShare    float64 `json:"not_modified_share"`
	MixNotModifiedShare float64 `json:"mix_not_modified_share"`
	Unmeasured          bool    `json:"unmeasured"`
	// LatencyMs is the harness's own latency of the entry, a diagnostic beside the server's series
	// of its route, which the entries that share a label share.
	LatencyMs stat `json:"latency_ms"`
	// SearchAnswers are an entry of the search family's 2xx answers in the window that list their
	// items, SearchFound those that list at least one, and SearchUnlisted its 2xx answers that list
	// none at all; each absent for any other entry.
	SearchAnswers  int64 `json:"search_answers,omitempty"`
	SearchFound    int64 `json:"search_found,omitempty"`
	SearchUnlisted int64 `json:"search_unlisted,omitempty"`
}

// record is the run's mixRecord from its in-window request records and the commit rows read.
func (mr *mixRun) record(recs []reqRec, commits []commitRow, frames []liveFrame, live mixSocketCounts) *mixRecord {
	s := mr.setup
	out := &mixRecord{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.opt.hour, RateMultiple: s.opt.rate, Tenfold: s.tenfold,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, Only: s.opt.only,
		Sockets:  s.sockets,
		Remapped: mr.remapped.Load(), Sessions: s.sessions, PollsPerSecond: s.pollsPerSecond,
		Uploads: mixUploadCounts{Sent: mr.uploads.Load(), SentBytes: mr.uploadBytes.Load(), DayFrom: s.doc.Source.From, DayTo: s.doc.Source.To,
			DayFiles: len(s.pools.uploadSizes), DayBytes: sumSizes(s.pools.uploadSizes)},
		LiveSockets: live,
		DocSockets:  mixSocketCounts{Registered: mr.docs.Registered, Open: mr.docs.Open, Reconnected: mr.docReconn.Load()},
		Messages:    mixMessageCounts{Sessions: mr.messages.Sessions, Sent: mr.msgSent.Load(), OK: mr.msgOK.Load()},
		LeftOut:     s.leftOut}
	type tally struct {
		answered, ok, notModified int64
		ms                        []float64
	}
	by := map[string]*tally{}
	for _, r := range recs {
		t := by[r.route]
		if t == nil {
			t = &tally{}
			by[r.route] = t
		}
		if r.status != 0 {
			t.answered++
		}
		if !r.transport && mixSuccess(r.status) {
			t.ok++
		}
		if r.status == http.StatusNotModified {
			t.notModified++
		}
		t.ms = append(t.ms, float64(r.latency)/1e6)
	}
	for _, e := range s.entries {
		c := mr.counts[e.Name]
		rec := mixEntryRecord{Name: e.Name, Method: e.Method, Route: e.Route, Family: e.Family, Kind: e.Kind, PerSecond: e.total,
			RequestsPerDay: e.perDay, Offered: c.offered.Load(), Dropped: c.dropped.Load(), MixNotModifiedShare: e.source.NotModifiedShare,
			SearchAnswers: c.searchAnswers.Load(), SearchFound: c.searchFound.Load(), SearchUnlisted: c.searchNoList.Load()}
		rec.Sent = rec.Offered - rec.Dropped
		if t := by[e.Name]; t != nil {
			rec.Answered, rec.OK = t.answered, t.ok
			if t.answered > 0 {
				rec.NotModifiedShare = float64(t.notModified) / float64(t.answered)
			}
			rec.LatencyMs = mkStat(t.ms)
		}
		rec.Unmeasured = rec.Offered > 0 && float64(rec.Sent) < mixUnmeasuredBelow*float64(rec.Offered)
		if rec.Unmeasured {
			out.Unmeasured = true
			out.UnmeasuredEntries = append(out.UnmeasuredEntries, e.Name)
		}
		out.Entries = append(out.Entries, rec)
	}
	committed := map[int64]bool{}
	events := map[int64]bool{}
	for _, c := range commits {
		committed[c.Marker] = true
		events[c.EventID] = true
		if c.CommitNs != 0 {
			out.CommitTimes++
		}
	}
	out.Frames.Events = len(events)
	out.Frames.Expected = len(events) * live.Registered
	for _, f := range frames {
		if f.replay || !events[f.id] {
			continue
		}
		out.Frames.Got++
		if f.ownerOutOfOrder {
			out.Frames.OutOfOrder++
		}
	}
	out.Frames.Missed = max(0, out.Frames.Expected-out.Frames.Got)
	for _, w := range mr.writes.snapshot() {
		if !w.inWindow {
			continue
		}
		out.Writes++
		if committed[w.marker] {
			out.Committed++
		}
	}
	return out
}

// mixUploadCounts are a run's uploads: the in-window uploads it sent and their files' bytes, and the
// copy's uploads of the mix's day, from DayFrom to DayTo, whose sizes it drew from, their count
// and bytes, which a reader holds beside production's file store's writes and bytes of that day.
type mixUploadCounts struct {
	Sent      int64     `json:"sent"`
	SentBytes int64     `json:"sent_bytes"`
	DayFrom   time.Time `json:"day_from"`
	DayTo     time.Time `json:"day_to"`
	DayFiles  int       `json:"day_files"`
	DayBytes  int64     `json:"day_bytes"`
}

// sumSizes is the sum of sizes.
func sumSizes(sizes []int) int64 {
	var sum int64
	for _, n := range sizes {
		sum += int64(n)
	}
	return sum
}
