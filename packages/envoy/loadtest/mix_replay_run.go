package main

import (
	"context"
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

// mixWrite is one write the replay sent: its marker, entry, status and whether it was in the
// window.
type mixWrite struct {
	marker   int64
	entry    string
	status   int
	inWindow bool
}

// mixRun is a run's replay state.
type mixRun struct {
	setup *mixSetup
	tags  *mixTags
	// inflightCap is the requests the step holds open at once (maxRequestsInFlight); a request
	// over it is dropped, never sent.
	inflightCap int64
	counts      map[string]*mixEntryCounts
	writes      *collector[mixWrite]
	remapped    atomic.Int64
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
		writes: newCollector[mixWrite](1 << 14), lg: lg}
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

// prepareMix holds the copy's priority projection to its base tables (checkMixPriorityMembers),
// reads the copy's own pools the replay draws from (its ids, the question-map sources of the
// issues the issue read's spread names, the words of its titles) and plans the replay over them,
// before the window opens.
func (st *step) prepareMix(ctx context.Context) error {
	s := st.cfg.mixReplay
	conn, err := pgx.Connect(ctx, st.cfg.ep.pg)
	if err != nil {
		return fmt.Errorf("mix pools: %w", err)
	}
	defer conn.Close(context.Background())
	if err := checkMixPriorityMembers(ctx, conn); err != nil {
		return err
	}
	pools, err := loadMixPools(ctx, conn, s)
	if err != nil {
		return err
	}
	planned, err := planMixSetup(s.opt, s.doc, s.mixSHA, s.copy, s.copySHA, pools)
	if err != nil {
		return err
	}
	st.mix = newMixRun(planned, st.lg)
	st.lg.Printf("mix: %d entries at %.1f requests/s (r %g, hour %s), %d sessions polling %.1f/s (s %g), %d live and %d document sockets, %d left out; pools: %d words, sources of %d issues",
		len(planned.entries), planned.totalPerSecond()-planned.pollsPerSecond, s.opt.rate, s.hourName, planned.sessions, planned.pollsPerSecond, s.opt.sessions,
		planned.liveSockets, planned.docSockets, len(planned.leftOut), len(pools.words), len(pools.sources))
	return nil
}

// checkMixPriorityMembers refuses a copy whose projection differs from the base tables.
// An older copy can lack the projection; check the catalog before referring to it in SQL.
func checkMixPriorityMembers(ctx context.Context, conn *pgx.Conn) error {
	var present bool
	if err := conn.QueryRow(ctx, `
		select to_regclass('public.priority_members') is not null
		   and to_regprocedure('public.priority_members_expected()') is not null
	`).Scan(&present); err != nil {
		return fmt.Errorf("mix preflight: find priority_members: %w", err)
	}
	if !present {
		return nil
	}
	// Compare both directions in one statement, so they see the same snapshot and compute
	// the expected rows only once.
	var unexpected, missing int64
	if err := conn.QueryRow(ctx, `
		with expected as materialized (select * from public.priority_members_expected())
		select
			(select count(*) from (select * from public.priority_members except all select * from expected) unexpected),
			(select count(*) from (select * from expected except all select * from public.priority_members) missing)
	`).Scan(&unexpected, &missing); err != nil {
		return fmt.Errorf("mix preflight: compare priority_members with priority_members_expected(): %w", err)
	}
	if unexpected != 0 || missing != 0 {
		return fmt.Errorf("mix preflight: priority_members has %d unexpected rows and %d missing rows; run select public.priority_members_rebuild(); on the copy database with no writers", unexpected, missing)
	}
	return nil
}

// mixPoolLimit bounds the ids read of each table.
const mixPoolLimit = 50000

// loadMixPools reads the pools of s from the copy's database.
func loadMixPools(ctx context.Context, conn *pgx.Conn, s *mixSetup) (mixPools, error) {
	p := mixPools{ids: map[string][]string{}, sources: map[string][]mixSourceRef{}, docs: map[string][]mixDoc{}, phases: map[string][]string{}}
	strs := func(q string, args ...any) ([]string, error) {
		rows, err := conn.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	for _, table := range []string{"artifacts", "comments", "asks", "messages"} {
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
	if h := s.issueReadDraw(); h != nil {
		keys = append(slices.Clone(h.top), h.rest...)
	}
	if len(keys) > 0 {
		for _, src := range []struct{ kind, table string }{{"artifact", "artifacts"}, {"ask", "asks"}, {"comment", "comments"}, {"message", "messages"}} {
			rows, err := conn.Query(ctx, `select issue_key, id::text from public.`+src.table+` where issue_key = any($1)`, keys)
			if err != nil {
				return p, fmt.Errorf("mix pools: the question sources of %s: %w", src.table, err)
			}
			var key, id string
			_, err = pgx.ForEachRow(rows, []any{&key, &id}, func() error {
				p.sources[key] = append(p.sources[key], mixSourceRef{Kind: src.kind, ID: id})
				return nil
			})
			if err != nil {
				return p, fmt.Errorf("mix pools: the question sources of %s: %w", src.table, err)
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

// issueReadDraw is the issue read's key hole as the setup plans it, nil without one.
func (s *mixSetup) issueReadDraw() *mixHoleDraw {
	if s.issueRead != nil {
		return s.issueRead
	}
	for _, r := range s.doc.Routes {
		if r.Method == "GET" && r.Route == "/api/v1/issues/{key}" {
			for _, k := range r.Keys {
				if k.Hole == "key" {
					return s.newHoleDraw(r.Route, k)
				}
			}
		}
	}
	return nil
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
		mr.writes.add(mixWrite{marker: req.marker, entry: req.entry.Name, status: res.status, inWindow: in})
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
					sleepUntil(ctx, time.Now().Add(time.Second))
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
					sleepUntil(ctx, time.Now().Add(time.Second))
					continue
				}
				go func() {
					<-ctx.Done()
					_ = conn.Close()
				}()
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						break
					}
				}
				_ = conn.Close()
				mr.docOpen.Add(-1)
				sleepUntil(ctx, time.Now().Add(time.Second))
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
	frame := func(tag uint64, payload []byte) []byte {
		return encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarString(room)
			e.WriteVarUint(tag)
			e.WriteRaw(payload)
		})
	}
	auth := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(hocuspocusAuthToken)
		e.WriteVarString(schema)
	})
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteMessage(websocket.BinaryMessage, frame(hocuspocusAuth, auth)); err != nil {
		return err
	}
	return conn.WriteMessage(websocket.BinaryMessage, frame(hocuspocusSync, ygsync.EncodeSyncStep1(crdt.New())))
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
		src := ""
		if h != nil {
			src = h.draw(r)
		}
		if src == "" {
			if ids := s.pools.ids["artifacts"]; len(ids) > 0 {
				src = ids[r.IntN(len(ids))]
			}
		}
		out = append(out, copyReplicaID(src, r.IntN(s.copy.Multiple)))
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
// frame's of the same owner on the same connection. Part D's effects.missed_frames and
// effects.out_of_order read them.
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
	out := &mixRecord{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.hourName, RateMultiple: s.opt.rate,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, Only: s.opt.only,
		Remapped: mr.remapped.Load(), Sessions: s.sessions, PollsPerSecond: s.pollsPerSecond,
		LiveSockets: live,
		DocSockets:  mixSocketCounts{Registered: mr.docs.Registered, Open: mr.docOpen.Load(), Reconnected: mr.docReconn.Load()},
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
