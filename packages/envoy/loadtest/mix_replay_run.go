package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The run of a saved mix's replay (mix_replay.go): its requests, open loop at the entries' rates,
// each GET of a person with that person's last validator; its live socket opens and its document
// sockets; the messages addressed to one in twenty of its sessions; and its record in
// summary.json's mix.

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

// mixSuccess says an answer of the replay succeeded: a 2xx, a 304 to a conditional read, or the
// 101 that opens a live socket. Any other 3xx is not.
func mixSuccess(status int) bool {
	return status/100 == 2 || status == http.StatusNotModified || status == http.StatusSwitchingProtocols
}

// mixEntryCounts are one entry's arrivals in the window and those the in-flight cap dropped, and,
// for an entry of the search family, its 2xx answers in the window that list their items, those
// that list at least one, and those that list none at all (searchItemsFound).
type mixEntryCounts struct {
	offered, dropped                         atomic.Int64
	searchAnswers, searchFound, searchNoList atomic.Int64
}

// mixWrite is one write the replay sent: its marker, entry, status, project, primary event type,
// when it was sent and its answer read, and whether it was in the window.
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
	// sent is when the run began the write (callResult.start) and acked when it read the write's
	// answer (callResult.end), Unix ns.
	sent, acked int64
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
	// credentials are the in-window requests by what they presented (presented): a person's
	// sign-in, no credential, or an agent credential by kind. Every key a draw gives is made by
	// newMixRun, so the map is only read while the run sends.
	credentials map[string]*atomic.Int64
	// live are the dashboard's live sockets (startLiveOpens), nil where the run started none, and
	// liveOpened and liveClosed the sockets the window's opens of them started and closed.
	live                   *liveSockets
	liveOpened, liveClosed atomic.Int64
	// deadline is -receipt-deadline: a live socket a newer one closed within it of a write's
	// answer is not owed the write's frames, which may still have been on their way. The
	// dashboard's sockets read for it past winEnd (step.framesUntil), the window's end in Unix ns,
	// so a write answered at the window's last instant has it for its frames too.
	deadline time.Duration
	winEnd   int64
	lg       *log.Logger
}

func newMixRun(s *mixSetup, lg *log.Logger) *mixRun {
	mr := &mixRun{setup: s, tags: newMixTags(), inflightCap: maxRequestsInFlight, counts: map[string]*mixEntryCounts{},
		writes: newCollector[mixWrite](1 << 14), numbers: newCollector[effectsNumber](1 << 10), credentials: map[string]*atomic.Int64{}, lg: lg}
	for _, e := range s.recorded() {
		mr.counts[e.Name] = &mixEntryCounts{}
		for _, presented := range slices.Concat(e.kinds, e.credentials, []string{accesslog.KindSharedToken, mixUnnamedCredential}) {
			if mr.credentials[presented] == nil {
				mr.credentials[presented] = &atomic.Int64{}
			}
		}
	}
	return mr
}

// presented is the counter of what req presents: its caller kind for a person or an anonymous
// caller, else the kind of its credential. A request no draw made counts nowhere.
func (mr *mixRun) presented(req mixRequest) *atomic.Int64 {
	key := req.credential
	if key == "" {
		key = req.caller
	}
	if c := mr.credentials[key]; c != nil {
		return c
	}
	return &atomic.Int64{}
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
	planned.credentials = s.credentials
	st.mix = newMixRun(planned, st.lg)
	st.mix.deadline = st.cfg.receiptDeadline
	of, _, _ := planned.uploadWindow()
	handoffsOf := "the mix's"
	if planned.seeded() {
		handoffsOf = "the seed's"
	}
	var liveOpens float64
	if planned.liveOpens != nil {
		liveOpens = planned.liveOpens.total
	}
	st.lg.Printf("mix: %d entries at %.1f requests/s (r %g, hour %s), %d sessions polling %.1f/s (s %g), %d live sockets opened at %.2f/s and %d document sockets, %d left out; pools: %d words, sources of %d issues, %d uploads of %s (%d bytes), handoffs of %d of %s issues",
		len(planned.entries), planned.totalPerSecond()-planned.pollsPerSecond, s.opt.rate, s.opt.hour, planned.sessions, planned.pollsPerSecond, s.opt.sessions,
		planned.liveSockets, liveOpens, planned.docSockets, len(planned.leftOut), len(pools.words), len(pools.sources), len(pools.uploadSizes), mixUploadsWords[of], sumSizes(pools.uploadSizes),
		len(pools.handoffIssues), handoffsOf)
	return nil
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
	credentialKey := req.credential
	if req.daemonProject != "" {
		credentialKey = daemonCredentialKey(req.daemonProject)
	}
	opts := sendOptions{anonymous: req.anonymous, credential: mr.setup.credentials[credentialKey]}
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
		mr.writes.add(mixWrite{marker: req.marker, entry: req.entry.Name, status: res.status, inWindow: in, project: req.target, eventType: mixWriteEventType[req.entry.Method+" "+req.entry.Route], sent: res.start, acked: res.end})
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
	mr.presented(req).Add(1)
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
	// recordHandoff appends handoff.recorded, carrying only the id of the handoff whose body the
	// marker is in (internal/dispatch/api/handoffs.go:198); the commit trigger reads the marker from
	// the handoff that id names (commit-trigger.sql).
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
// out-of-order frames (frames), with the events missed. A write whose route appends no such event
// is left out, as its route's entry records. The replay creates no blocked_by link, so
// effectsInput.Links is empty. nonce names the run's markers.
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
		writes = append(writes, effectsWrite{Kind: w.entry, Ref: markerTag(nonce, w.marker), Project: w.project, AckedAt: time.Unix(0, w.acked).UTC(), DBCount: count[markerType{w.marker, w.eventType}]})
	}
	return effectsInput{Writes: writes, Numbers: mr.numbers.snapshot(), Subscribers: framesSubscribers(frames), MissedEvents: frames.MissedEvents,
		FramesReadAfterWindowS: frames.ReadAfterWindowS}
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
	s := effectsSubscriber{Name: "live", Owed: map[string][]int64{}, Got: map[string][]int64{}, LastFrameAt: f.LastAt}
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

// readMissedEventRows reads, after the window, the copy's events rows (pgURL) of in's first
// effectsFaultsListed missed events, the ones effects-faults.json lists, into each one's
// InEventsTable and EventsRow. A read that fails names why in MissedEventsReadError and leaves
// InEventsTable null.
func (in *effectsInput) readMissedEventRows(ctx context.Context, pgURL string) {
	listed := in.MissedEvents[:min(len(in.MissedEvents), effectsFaultsListed)]
	if len(listed) == 0 {
		return
	}
	ids := make([]int64, len(listed))
	for i, e := range listed {
		ids[i] = e.EventID
	}
	rows, err := readEventRows(ctx, pgURL, ids)
	if err != nil {
		in.MissedEventsReadError = err.Error()
		return
	}
	for i := range listed {
		row, ok := rows[listed[i].EventID]
		listed[i].InEventsTable = new(ok)
		if ok {
			listed[i].EventsRow = &row
		}
	}
}

// readEventRows reads the events rows whose ids are ids over a direct Postgres connection, by id.
func readEventRows(ctx context.Context, pgURL string, ids []int64) (map[int64]effectsEventRow, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, fmt.Errorf("read the missed events' rows of events: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, `
		select e.id, coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.published_at, e.published_destinations, coalesce(e.publish_error, '')
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		where e.id = any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the missed events' rows of events: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]effectsEventRow, len(ids))
	for rows.Next() {
		var id int64
		var publishedAt *time.Time
		var row effectsEventRow
		if err := rows.Scan(&id, &row.Project, &publishedAt, &row.OutboxDestinations, &row.OutboxPublishError); err != nil {
			return nil, fmt.Errorf("read the missed events' rows of events: %w", err)
		}
		if publishedAt != nil {
			row.OutboxPublishedAt = new(publishedAt.UTC().Format(effectsFaultsTimeLayout))
		}
		out[id] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the missed events' rows of events: %w", err)
	}
	return out, nil
}

// mixLiveOpenStream is the stream the live socket's opens are drawn on (startLiveOpens).
const mixLiveOpenStream = 0x6c6976

// startLiveOpens opens live sockets of the dashboard d at the rate of the live socket's entry
// (mixSetup.liveOpens), open loop on stream mixLiveOpenStream from the warm-up on. Each open is a
// viewer reopening the dashboard, whose new socket closes the viewer's older one once its
// subscription has started (liveSockets.replace), so the sockets open stay the standing count.
// An open in the window is the entry's offered request, its dial a request record of the entry
// in recs, and its socket and those it closed the window's opened and closed. done closes once
// the schedule has ended. An SSE dashboard has no socket to open.
func (st *step) startLiveOpens(ctx context.Context, d *dashboard, recs *collector[reqRec]) <-chan struct{} {
	mr := st.mix
	mr.live = d.sockets
	done := make(chan struct{})
	e := mr.setup.liveOpens
	if e == nil || st.cfg.dashboard == dashboardSSE {
		close(done)
		return done
	}
	c := mr.counts[e.Name]
	person := mr.presented(mixRequest{caller: mixPersonKind})
	go func() {
		defer close(done)
		st.openLoop(ctx, mixLiveOpenStream, e.total, nil, func(_ *rand.Rand, _ time.Time, in bool) {
			if in {
				c.offered.Add(1)
				person.Add(1)
			}
			d.sockets.replace(ctx, &d.done, func(start, end int64, status int, err error) {
				if !in {
					return
				}
				rec := reqRec{route: e.Name, status: status, at: start, latency: time.Duration(end - start),
					transport: status == 0, tolerated: status == http.StatusSwitchingProtocols}
				if rec.transport {
					rec.connFailure = connFailureOf(err, nil, false)
				}
				recs.add(rec)
			}, func(closed int) {
				if in {
					mr.liveOpened.Add(1)
					mr.liveClosed.Add(int64(closed))
				}
			})
		})
	}()
	return done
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
			mr.writes.add(mixWrite{marker: marker, entry: "message to a session", status: res.status, inWindow: true, sent: res.start, acked: res.end})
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
// end, and the reopenings after a socket ended. Of the live sockets, WindowOpened are those the
// window's GET /ws/live opens started (startLiveOpens) and WindowClosed the started sockets those
// opens closed; the document sockets have neither.
type mixSocketCounts struct {
	Registered   int   `json:"registered"`
	Open         int64 `json:"open"`
	Reconnected  int64 `json:"reconnected"`
	WindowOpened int64 `json:"window_opened,omitempty"`
	WindowClosed int64 `json:"window_closed,omitempty"`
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
// mix's. The judge marks the run unmeasured when an entry sent less than
// mixUnmeasuredBelow of what it was offered (Unmeasured). The planned entries, GET /ws/live's
// opens among them, and Sockets, the other socket routes the run held sockets of, are what
// judge-input judges the families and the routes over routeDailyJudged a day by.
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
	// Presented are the in-window requests by what each presented: user for a person's sign-in,
	// anonymous for none, else the kind of the agent credential (mix_credentials.go).
	Presented map[string]int64 `json:"presented"`
	// Uploads are the run's uploads beside the copy's uploads whose sizes they were drawn from.
	Uploads        mixUploadCounts `json:"uploads"`
	Sessions       int             `json:"sessions"`
	PollsPerSecond float64         `json:"polls_per_second"`
	// LiveSockets are the browser sockets the run held on /ws/live, the dashboard's own
	// (startDashboard): registered, open at the window's end, reopened after an earlier connection
	// ended, and those the window's opens started and closed; DocSockets the document sockets
	// counted the same way.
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
// should get each such event it was owed once (Expected, liveOwed), Got those that came by the end
// of the sockets' read, ReadAfterWindowS seconds after the window's end (step.framesUntil), Missed
// the difference, and OutOfOrder those whose id was not above the previous frame's of the same
// owner on the same connection. The run re-expresses Missed and OutOfOrder as effects.json's
// subscribers (framesSubscribers), from which effects.missed_frames and effects.out_of_order are
// judged.
type mixFrames struct {
	Events           int     `json:"events"`
	Expected         int     `json:"expected"`
	Got              int     `json:"got"`
	Missed           int     `json:"missed"`
	OutOfOrder       int     `json:"out_of_order"`
	ReadAfterWindowS float64 `json:"read_after_window_s"`
	// LastAt is when the last frame Got counts arrived, zero for none, and MissedEvents the events
	// fewer sockets got than were owed them, in id order: effects-faults.json's, not summary.json's.
	LastAt       time.Time            `json:"-"`
	MissedEvents []effectsMissedEvent `json:"-"`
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
	live.WindowOpened, live.WindowClosed = mr.liveOpened.Load(), mr.liveClosed.Load()
	out := &mixRecord{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.opt.hour, RateMultiple: s.opt.rate, Tenfold: s.tenfold,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, Only: s.opt.only,
		Sockets:  s.sockets,
		Remapped: mr.remapped.Load(), Sessions: s.sessions, PollsPerSecond: s.pollsPerSecond,
		Uploads:     s.uploadCounts(mr.uploads.Load(), mr.uploadBytes.Load()),
		LiveSockets: live,
		DocSockets:  mixSocketCounts{Registered: mr.docs.Registered, Open: mr.docs.Open, Reconnected: mr.docReconn.Load()},
		Messages:    mixMessageCounts{Sessions: mr.messages.Sessions, Sent: mr.msgSent.Load(), OK: mr.msgOK.Load()},
		LeftOut:     s.leftOut, Presented: map[string]int64{}, Frames: mr.framesOf(commits, frames, live.Registered)}
	for presented, n := range mr.credentials {
		if n.Load() > 0 {
			out.Presented[presented] = n.Load()
		}
	}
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
	for _, e := range s.recorded() {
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
	for _, c := range commits {
		committed[c.Marker] = true
		if c.CommitNs != 0 {
			out.CommitTimes++
		}
	}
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

// liveWrite is when the run sent a write and read its answer, Unix ns.
type liveWrite struct{ sent, acked int64 }

// framesOf tallies the live sockets' frames of the events of commits (mixFrames): standing is the
// sockets the dashboard held (-live), and the lives of mr.live say when each socket, those the
// window's opens started among them, subscribed and was closed. An event is missed where fewer of
// the sockets owed it got a frame of it than were owed it.
func (mr *mixRun) framesOf(commits []commitRow, frames []liveFrame, standing int) mixFrames {
	byMarker := map[int64]mixWrite{}
	for _, w := range mr.writes.snapshot() {
		byMarker[w.marker] = w
	}
	written := map[int64]commitRow{}
	for _, c := range commits {
		written[c.EventID] = c
	}
	// The events in the order their writes were sent, bySent their writes in that order, and index
	// each event's place in it.
	ordered := slices.SortedFunc(maps.Values(written), func(a, b commitRow) int {
		return cmp.Or(cmp.Compare(byMarker[a.Marker].sent, byMarker[b.Marker].sent), cmp.Compare(a.EventID, b.EventID))
	})
	bySent := make([]liveWrite, len(ordered))
	index := make(map[int64]int, len(ordered))
	for i, c := range ordered {
		w := byMarker[c.Marker]
		bySent[i], index[c.EventID] = liveWrite{w.sent, w.acked}, i
	}
	var lives []liveLife
	if mr.live != nil {
		lives = mr.live.lives()
	}
	owed := liveOwed{standing: standing, lives: lives, deadline: int64(mr.deadline), end: mr.winEnd}
	owedTo := make([]int, len(ordered))
	for socket := range max(standing, len(lives)) {
		owed.tally(socket, bySent, owedTo)
	}
	out := mixFrames{Events: len(ordered), ReadAfterWindowS: mr.deadline.Seconds()}
	var last int64
	// Each (event's place, socket) of a frame Got counts, so that a socket's second frame of one
	// event counts it as got once.
	var gotPairs []uint64
	for _, f := range frames {
		i, ok := index[f.id]
		if f.replay || !ok || !owed.owes(f.socket, bySent[i]) {
			continue
		}
		out.Got++
		gotPairs = append(gotPairs, uint64(i)<<32|uint64(f.socket))
		last = max(last, f.at)
		if f.ownerOutOfOrder {
			out.OutOfOrder++
		}
	}
	slices.Sort(gotPairs)
	gotBy := make([]int, len(ordered))
	for _, pair := range slices.Compact(gotPairs) {
		gotBy[pair>>32]++
	}
	for i, c := range ordered {
		out.Expected += owedTo[i]
		if gotBy[i] < owedTo[i] {
			out.MissedEvents = append(out.MissedEvents, effectsMissedEvent{EventID: c.EventID, Type: c.Type, Write: byMarker[c.Marker].entry,
				SocketsOwed: owedTo[i], SocketsGot: gotBy[i]})
		}
	}
	slices.SortFunc(out.MissedEvents, func(a, b effectsMissedEvent) int { return cmp.Compare(a.EventID, b.EventID) })
	out.Missed = max(0, out.Expected-out.Got)
	if last != 0 {
		out.LastAt = time.Unix(0, last).UTC()
	}
	return out
}

// liveOwed says which events each live socket was owed. A standing socket is owed every one, as
// one that never started is, and a socket an open started those whose write it had subscribed
// before the write was sent; neither is owed one a newer socket of its viewer closed it before,
// or within the receipt deadline after, the write was answered. An event written across either
// edge is owed to no socket of that edge, whose frame may come or not with nothing wrong, as
// sessionWindow.classify places a session's edges. A write answered at or after end, the window's
// end, is not the window's, and no socket is owed its event.
type liveOwed struct {
	standing int
	lives    []liveLife
	deadline int64
	end      int64
}

func (o liveOwed) life(socket int) liveLife {
	if socket < len(o.lives) {
		return o.lives[socket]
	}
	return liveLife{}
}

func (o liveOwed) owes(socket int, w liveWrite) bool {
	life := o.life(socket)
	if w.acked >= o.end || life.closed != 0 && w.acked+o.deadline >= life.closed {
		return false
	}
	return socket < o.standing || life.subscribed != 0 && w.sent >= life.subscribed
}

// tally adds one to owed[i] for each write bySent[i], the writes in the order they were sent, that
// socket was owed.
func (o liveOwed) tally(socket int, bySent []liveWrite, owed []int) {
	life := o.life(socket)
	from := 0
	if socket >= o.standing {
		if life.subscribed == 0 {
			return
		}
		from, _ = slices.BinarySearchFunc(bySent, life.subscribed, func(w liveWrite, at int64) int { return cmp.Compare(w.sent, at) })
	}
	for i := from; i < len(bySent); i++ {
		w := bySent[i]
		if life.closed != 0 && w.sent >= life.closed {
			break
		}
		if o.owes(socket, w) {
			owed[i]++
		}
	}
}

// mixUploadCounts are a run's uploads: the in-window uploads it sent and their files' bytes, and the
// copy's uploads whose sizes it drew from, made from DayFrom to DayTo, their count and bytes, which
// a reader holds beside production's file store's writes and bytes of the mix's day. Of says whose
// uploads those are: the mix's day's, or on a copy of the seed, which holds none of that day, the
// seed's own (mixSetup.uploadWindow).
type mixUploadCounts struct {
	Sent      int64     `json:"sent"`
	SentBytes int64     `json:"sent_bytes"`
	Of        string    `json:"of"`
	DayFrom   time.Time `json:"day_from"`
	DayTo     time.Time `json:"day_to"`
	DayFiles  int       `json:"day_files"`
	DayBytes  int64     `json:"day_bytes"`
}

// The uploads mixUploadCounts.Of names, and the words a refusal and the log name each by.
const (
	mixUploadsOfDay  = "mix_day"
	mixUploadsOfSeed = "seed"
)

var mixUploadsWords = map[string]string{mixUploadsOfDay: "the mix's day", mixUploadsOfSeed: "the seed"}

// uploadCounts are the run's uploads, sent of them and their files' bytes, beside the copy's
// uploads it drew their sizes from (uploadWindow).
func (s *mixSetup) uploadCounts(sent, sentBytes int64) mixUploadCounts {
	of, from, to := s.uploadWindow()
	return mixUploadCounts{Sent: sent, SentBytes: sentBytes, Of: of, DayFrom: from, DayTo: to,
		DayFiles: len(s.pools.uploadSizes), DayBytes: sumSizes(s.pools.uploadSizes)}
}

// sumSizes is the sum of sizes.
func sumSizes(sizes []int) int64 {
	var sum int64
	for _, n := range sizes {
		sum += int64(n)
	}
	return sum
}
