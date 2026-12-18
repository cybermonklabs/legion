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

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The run of a saved mix's replay (mix_replay.go): its requests, open loop at the entries' rates,
// each GET with its reader's last validator; its document sockets; the messages addressed to one
// in twenty of its sessions; and its record in summary.json's mix.

// mixTags are the validators of the replay's readers: per simulated reader and per path with its
// query, the ETag of its last 2xx answer, which the next request of that reader and path sends in
// If-None-Match. A 304 keeps the tag, a 2xx with another tag replaces it, and a 2xx with none
// leaves the path unconditional.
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

// mixEntryCounts are one entry's arrivals in the window and those the in-flight cap dropped.
type mixEntryCounts struct {
	offered, dropped atomic.Int64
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
	numbers   *collector[effectsNumber]
	writes    *collector[mixWrite]
	remapped  atomic.Int64
	docs      mixSocketCounts
	docOpen   atomic.Int64
	docReconn atomic.Int64
	messages  mixMessageCounts
	msgSent   atomic.Int64
	msgOK     atomic.Int64
	lg        *log.Logger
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

// prepareMix holds the copy's priority_members to its walk (checkMixPriorityMembers), reads the
// copy's own pools the replay draws from (its ids, the question-map sources of the issues the issue
// read's spread names, the words of its titles) and plans the replay over them, before the window
// opens.
func (st *step) prepareMix(ctx context.Context) error {
	s := st.cfg.mixReplay
	census, err := checkMixPriorityMembers(ctx, st.cfg.ep.pg)
	if err != nil {
		return err
	}
	st.lg.Printf("mix preflight: priority_members equals its walk:\n%s", census)
	pools, err := loadMixPools(ctx, st.cfg.ep.pg, s)
	if err != nil {
		return err
	}
	planned, err := planMixSetup(s.opt, s.doc, s.mixSHA, s.copy, s.copySHA, pools)
	if err != nil {
		return err
	}
	st.mix = newMixRun(planned, st.lg)
	st.lg.Printf("mix: %d entries at %.1f requests/s (r %g, hour %s), %d sessions polling %.1f/s (s %g), %d live and %d document sockets, %d left out; pools: %d words, sources of %d issues",
		len(planned.entries), planned.totalPerSecond()-planned.pollsPerSecond, s.opt.rate, s.opt.hour, planned.sessions, planned.pollsPerSecond, s.opt.sessions,
		planned.liveSockets, planned.docSockets, len(planned.leftOut), len(pools.words), len(pools.sources))
	return nil
}

// mixPriorityMembersRefill is how the preflight tells the operator to write a copy's
// priority_members again: the table emptied and the progress rows of its fills set back to their
// start, as cmd/dispatch's two-build test does before its fills (emptyForTheFill), then a server of
// this build started on the copy, whose boot fills recompute every issue's rows, and the wait for
// those fills that seed-finish makes (seedProjectionFills).
const mixPriorityMembersRefill = "to write it again, with no writer on the copy's database run " +
	"`delete from public.priority_members;` and set the progress row of each of its fills the copy " +
	"holds back to its start (`update public.<fill> set cursor = '', done = false, completed_at = null;` " +
	"for priority_members_fill, priority_members_fields_fill and priority_members_chain_fill), then " +
	"start a Dispatch server of this build on it, whose boot fills write every issue's rows again, " +
	"and wait until each fill records itself done (loadgen seed-finish) before the replay"

// mixPriorityMembersFills are the progress tables of the fills of priority_members whose records
// the priorities read waits for before it reads the table alone (api/priority_queries.go): the
// fills of its membership, of the issue values each row stores and of each row's chain of projects.
var mixPriorityMembersFills = [...]string{"priority_members_fill", "priority_members_fields_fill", "priority_members_chain_fill"}

// mixFillsNotDone names each fill of mixPriorityMembersFills whose record on db does not read done,
// a missing progress row among them. A copy with no progress table of a fill was migrated by a
// build older than that fill, whose read waits for no such record, so it owes none.
func mixFillsNotDone(ctx context.Context, db pgSession) ([]string, error) {
	var notDone []string
	for _, table := range mixPriorityMembersFills {
		present := "select to_regclass('public." + table + "') is not null"
		var exists bool
		if err := db.QueryRow(ctx, present).Scan(&exists); err != nil {
			return nil, fmt.Errorf("%s: %w", present, err)
		}
		if !exists {
			continue
		}
		read := "select coalesce((select done from public." + table + "), false)"
		var done bool
		if err := db.QueryRow(ctx, read).Scan(&done); err != nil {
			return nil, fmt.Errorf("%s: %w", read, err)
		}
		if !done {
			notDone = append(notDone, table)
		}
	}
	return notDone, nil
}

// checkMixPriorityMembers holds the copy's priority_members at pgURL to what the replay's
// priorities reads need of it (api/priority_queries.go). Until the fills of its membership, of the
// issue values it stores and of its chains of projects have each recorded itself done, those reads
// walk the issues, or take the stored values from issues, rather than read the table alone, so the
// run would measure another read than production's: the preflight refuses such a copy before its
// window, naming each fill not done (mixFillsNotDone). Then it takes the census of the table
// against the walk over priority_tuples and issues (graphcensus.CensusPriorityMembers): its pairs,
// the issue values each row stores and, on a build that stores them, each row's chain of projects,
// which the census compares once the chain fill reads done. It refuses a copy whose table differs
// from its walk, on which the reads would not answer as production's do, and one whose census
// cannot be read. Each refusal names how to write the table again (mixPriorityMembersRefill). It
// answers the census as its Write prints it.
func checkMixPriorityMembers(ctx context.Context, pgURL string) (string, error) {
	database, err := store.Open(ctx, pgURL)
	if err != nil {
		return "", fmt.Errorf("mix preflight: open the copy's database: %w", err)
	}
	defer database.Pool.Close()
	notDone, err := mixFillsNotDone(ctx, database.Pool)
	if err != nil {
		return "", fmt.Errorf("mix preflight: the records of the fills of priority_members cannot be read (%w); %s",
			err, mixPriorityMembersRefill)
	}
	if len(notDone) > 0 {
		return "", fmt.Errorf("mix preflight: these fills of priority_members have not recorded themselves done: %s; until each has, the replay's priorities reads walk the issues, or take the stored values from issues, rather than read the table alone. A Dispatch server of this build on the copy runs them: wait until each records itself done (loadgen seed-finish), or, %s",
			strings.Join(notDone, ", "), mixPriorityMembersRefill)
	}
	report, err := graphcensus.CensusPriorityMembers(ctx, database)
	if err != nil {
		return "", fmt.Errorf("mix preflight: the census of priority_members cannot be read (%w); a copy this build migrated holds the table; %s",
			err, mixPriorityMembersRefill)
	}
	var census strings.Builder
	report.Write(&census)
	if !report.Equal() {
		return census.String(), fmt.Errorf("mix preflight: priority_members differs from its walk (%d difference(s)), so the replay's priorities reads would not answer as production's do; %s:\n%s",
			report.Differences(), mixPriorityMembersRefill, census.String())
	}
	return census.String(), nil
}

// mixPoolLimit bounds the ids read of each table.
const mixPoolLimit = 50000

// loadMixPools reads the pools of s from the copy's database at pgURL.
func loadMixPools(ctx context.Context, pgURL string, s *mixSetup) (mixPools, error) {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, docs: map[string][]mixDoc{}, phases: map[string][]string{}}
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
	for _, table := range mixIDTables {
		// The tables are this list's, never input.
		ids, err := strs(`select id::text from public.`+table+` order by md5(id::text) limit $1`, mixPoolLimit)
		if err != nil {
			return p, fmt.Errorf("mix pools: the ids of %s: %w", table, err)
		}
		p.ids[table] = ids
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
	if p.blockPairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, block_id from public.document_block_texts order by md5(artifact_id::text) limit $1`); err != nil {
		return p, fmt.Errorf("mix pools: document blocks: %w", err)
	}
	if p.versionPairs, err = loadMixPairs(ctx, conn, `select artifact_id::text, number::text from public.artifact_versions order by md5(artifact_id::text) limit $1`); err != nil {
		return p, fmt.Errorf("mix pools: document versions: %w", err)
	}
	repoStrs, err := strs(`select repo from (select repo from public.spec_sources union select repo from public.deploys) r limit $1`, mixDocPairLimit)
	if err != nil {
		return p, fmt.Errorf("mix pools: repositories: %w", err)
	}
	for _, rp := range repoStrs {
		if owner, name, ok := strings.Cut(rp, "/"); ok && owner != "" && name != "" {
			p.repos = append(p.repos, [2]string{owner, name})
		}
	}
	return p, nil
}

// mixDocPairLimit bounds the (artifact, block), (artifact, version) and repository rows read.
const mixDocPairLimit = 20000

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
// request has returned. An arrival over the in-flight cap is dropped and counted.
func (st *step) runMix(ctx context.Context, a *api, p *population) (load *requestLoad, done <-chan struct{}) {
	mr := st.mix
	load = &requestLoad{recs: newCollector[reqRec](1 << 16), pace: newPacer(st.start, st.winStart, st.winEnd)}
	d := newMixDrawer(mr.setup, st.ids, st.nonce, func() int64 { return st.marker.Add(1) })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		var wg sync.WaitGroup
		defer wg.Wait()
		openLoop(ctx, st.cfg.rngSeed, p.requestStream, st.ratePlan(mr.setup.totalPerSecond()), st.winStart, st.winEnd, func(r *rand.Rand, at time.Time, in bool) {
			load.pace.record(at, time.Now())
			req := d.draw(r)
			c := mr.counts[req.entry.Name]
			if in {
				c.offered.Add(1)
			}
			if st.inflight.Load() >= mr.inflightCap {
				if in {
					c.dropped.Add(1)
					load.dropped.Add(1)
				}
				return
			}
			st.inflight.Add(1)
			wg.Go(func() {
				defer st.inflight.Add(-1)
				mr.send(ctx, a, req, in, load.recs)
			})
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
	res := a.callMix(ctx, req.method, req.path, req.who, req.body, opts)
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
		header := http.Header{"X-Dispatch-User": {fmt.Sprintf("person-doc-%d", i)}}
		wg.Go(func() {
			opened := false
			for ctx.Err() == nil {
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
// else the copy's artifacts.
func (s *mixSetup) docRooms(n int) []string {
	r := rand.New(rand.NewPCG(s.opt.rngSeed, 0x646f63))
	var h *mixHoleDraw
	for _, route := range s.doc.Routes {
		if route.Route == "/ws/doc/{room}" {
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
			if ids := s.pools.ids["artifacts"]; len(ids) > 0 {
				src = ids[r.IntN(len(ids))]
				pooled = true
			}
		}
		if !pooled {
			src = copyReplicaID(src, r.IntN(s.copy.Multiple))
		}
		out = append(out, src)
	}
	return out
}

// startMessages addresses one message to one in twenty of the registered sessions, each at a time
// of the window drawn from its own stream, as a person, so some answers polls answer non-empty.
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
			if !sleepUntil(ctx, at) {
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
// mixUnmeasuredBelow of what it was offered (Unmeasured).
type mixRecord struct {
	MixSHA256       string           `json:"mix_sha256"`
	CopySHA256      string           `json:"copy_sha256"`
	MixHour         string           `json:"mix_hour"`
	RateMultiple    float64          `json:"rate_multiple"`
	SessionMultiple float64          `json:"session_multiple"`
	CorpusMultiple  int              `json:"corpus_multiple"`
	Changes         []mixChange      `json:"changes,omitempty"`
	Only            string           `json:"only,omitempty"`
	Entries         []mixEntryRecord `json:"entries"`
	Unmeasured      bool             `json:"unmeasured"`
	// UnmeasuredEntries name the entries that sent less than mixUnmeasuredBelow of their offer.
	UnmeasuredEntries []string `json:"unmeasured_entries,omitempty"`
	// Remapped counts the in-window requests' keys the copy does not hold, drawn again from their
	// project.
	Remapped       int64   `json:"remapped"`
	Sessions       int     `json:"sessions"`
	PollsPerSecond float64 `json:"polls_per_second"`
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
	Offered   int64       `json:"offered"`
	Sent      int64       `json:"sent"`
	Answered  int64       `json:"answered"`
	Dropped   int64       `json:"dropped"`
	OK        int64       `json:"ok"`
	// NotModifiedShare is the replay's share of answered requests that were 304, MixNotModified
	// the mix's.
	NotModifiedShare    float64 `json:"not_modified_share"`
	MixNotModifiedShare float64 `json:"mix_not_modified_share"`
	Unmeasured          bool    `json:"unmeasured"`
	// LatencyMs is the harness's own latency of the entry, a diagnostic beside the server's series
	// of its route, which the entries that share a label share.
	LatencyMs stat `json:"latency_ms"`
}

// record is the run's mixRecord from its in-window request records and the commit rows read.
func (mr *mixRun) record(recs []reqRec, commits []commitRow, frames []liveFrame, live mixSocketCounts) *mixRecord {
	s := mr.setup
	out := &mixRecord{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.opt.hour, RateMultiple: s.opt.rate,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, Only: s.opt.only,
		Remapped: mr.remapped.Load(), Sessions: s.sessions, PollsPerSecond: s.pollsPerSecond,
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
			Offered: c.offered.Load(), Dropped: c.dropped.Load(), MixNotModifiedShare: e.source.NotModifiedShare}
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
