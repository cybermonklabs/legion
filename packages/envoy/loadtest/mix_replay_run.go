package main

import (
	"bytes"
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type mixTagKey struct {
	reader, path string
	browser      bool
}

type mixTags struct {
	mu   sync.Mutex
	tags map[mixTagKey]string
}

func newMixTags() *mixTags { return &mixTags{tags: map[mixTagKey]string{}} }

func (t *mixTags) ifNoneMatch(reader, path string, browser bool) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tags[mixTagKey{reader, path, browser}]
}

func (t *mixTags) observe(reader, path string, browser bool, status int, etag string) {
	if status/100 != 2 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := mixTagKey{reader, path, browser}
	if etag == "" {
		delete(t.tags, key)
		return
	}
	t.tags[key] = etag
}

func mixSuccess(status int) bool {
	return status/100 == 2 || status == http.StatusNotModified || status == http.StatusSwitchingProtocols
}

type mixEntryCounts struct {
	topUpOffered, topUpSent                  atomic.Int64
	offered, dropped, sent, trees            atomic.Int64
	searchAnswers, searchFound, searchNoList atomic.Int64
	moved                                    mixMovedCounts
}

type mixWrite struct {
	marker          int64
	entry           string
	status          int
	inWindow, wrote bool
	project         string
	eventType       string
	sent, acked     int64
}

type mixRun struct {
	setup                  *mixSetup
	ids                    []string
	tags                   *mixTags
	sessions               *agentSessions
	inflightCap            int64
	counts                 map[string]*mixEntryCounts
	numbers                *collector[effectsNumber]
	writes                 *collector[mixWrite]
	closes                 *collector[mixCloseSent]
	phaseReceipts          *phaseReceiptCollector
	remapped               atomic.Int64
	issueWrites            mixIssueWriteCounts
	uploads                atomic.Int64
	uploadBytes            atomic.Int64
	uploadsRepeated        atomic.Int64
	docs                   mixSocketCounts
	docOpen                atomic.Int64
	docReconn              atomic.Int64
	messages               mixMessageCounts
	msgSent                atomic.Int64
	msgOK                  atomic.Int64
	credentials            map[string]*atomic.Int64
	live                   *liveSockets
	liveOpened, liveClosed atomic.Int64
	windowAgent            string
	liveHeld, docHeld      atomic.Int64
	heldReads              atomic.Int64
	deadline               time.Duration
	winEnd                 int64
	pgClock                pgClockOffset
	scheduleOnce           sync.Once
	scheduleLedger         *mixScheduleLedger
	targetRecordMu         sync.Mutex
	targetRecordFailures   int64
	targetRecordError      string
	docCouplings           map[string]*mixDocTally
	lg                     *log.Logger
	sessionTraffic         *sessionTraffic
	search                 *searchLedger
	failed                 failedRequests
	addresses              addressLedger
	events                 *mixEventCursors
}

func newMixRun(s *mixSetup, lg *log.Logger) *mixRun {
	mr := &mixRun{setup: s, tags: newMixTags(), inflightCap: maxRequestsInFlight, counts: map[string]*mixEntryCounts{},
		writes: newCollector[mixWrite](1 << 14), closes: newCollector[mixCloseSent](1 << 10), numbers: newCollector[effectsNumber](1 << 10), credentials: map[string]*atomic.Int64{},
		docCouplings: s.docTallies(), events: newMixEventCursors(s.pools.newestEvent), lg: lg}
	mr.sessionTraffic = newSessionTraffic(s)
	mr.search = newSearchLedger(s.opt.searchProfile)
	s.searches = &searchMemory{now: time.Now}
	if s.opt.phaseCopies > 0 {
		mr.phaseReceipts = newPhaseReceiptCollector("run")
	}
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

func newMixStep(cfg runConfig, lg *log.Logger, nonce int64) *step {
	s := cfg.mixReplay
	p := &population{name: populationBaseline, mix: cfg.mix, routes: cfg.routes, requests: s.totalPerSecond(),
		eventStream: eventStream, requestStream: requestStream, sessions: make([]session, s.registered)}
	return &step{cfg: cfg, lg: lg, nonce: nonce, pops: []*population{p}}
}

func (st *step) prepareMix(ctx context.Context) error {
	s := st.cfg.mixReplay
	if !s.seeded() {
		if err := warmForLists(ctx, st.cfg.ep.pg, func(done warmed) {
			st.lg.Printf("read %s into memory before the lists: %d rows, each %d times, in %.1f s", done.Read, done.Rows, warmListPasses, done.Took.Seconds())
		}); err != nil {
			return fmt.Errorf("mix pools: %w", err)
		}
	}
	s.listed = func(name string, rows int, took time.Duration) {
		st.lg.Printf("mix: read the list of %s: %d rows in %.1f s", name, rows, took.Seconds())
	}
	pools, err := loadMixPools(ctx, st.cfg.ep.pg, s)
	if err != nil {
		return err
	}
	planned, err := planMixSetup(s.opt, s.doc, s.mixSHA, s.copy, s.copySHA, pools)
	if err != nil {
		return err
	}
	if planned.opt.searchProfile != nil {
		sampler := &searchSampler{input: planned.opt.searchProfile, pools: planned.pools.search, replaceMissing: planned.opt.searchReplaceMissing}
		prepared, err := sampler.writePreparedPlan(st.cfg.out)
		if err != nil {
			return err
		}
		st.lg.Print(searchAvailabilityLine(prepared.Availability))
	}
	planned.credentials = s.credentials
	if err := planned.validateCredentials(); err != nil {
		return err
	}
	planned.edits = planned.newEditWalks(st.cfg.ep.pg)
	var ids []string
	if pool := planned.pools.targets[mixDocumentEditRoute]; pool != nil {
		var editable []string
		pool.mu.Lock()
		for _, target := range pool.held {
			editable = append(editable, target.id)
		}
		pool.mu.Unlock()
		if planned.opt.phaseCopies == 0 {
			planned.edits.movesAmong(editable)
		}
		ids = append(ids, editable...)
	}
	if err := planned.edits.prepare(ctx, ids); err != nil {
		planned.edits.close()
		return err
	}
	st.mix = newMixRun(planned, st.lg)
	st.mix.windowAgent = mixWindowAgent(formatNonce(st.nonce))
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
	st.lg.Printf("mix: %d entries at %.1f requests/s (r %g, share %g, hour %s), %d sessions polling %.1f/s (s %g), %d live sockets opened at %.2f/s and %d document sockets, %d left out; pools: %d words, sources of %d issues, %d uploads of %s (%d bytes; %s), handoffs of %d of %s issues",
		len(planned.entries), planned.totalPerSecond()-planned.pollsPerSecond, s.opt.rate, cmp.Or(s.opt.share, 1), s.opt.hour, planned.sessions, planned.pollsPerSecond, s.opt.sessions,
		planned.liveSockets, liveOpens, planned.docSockets, len(planned.leftOut), len(pools.words), len(pools.sources), len(pools.uploadSizes), mixUploadsWords[of], sumSizes(pools.uploadSizes), planned.uploadsWhy(of),
		len(pools.handoffIssues), handoffsOf)
	if planned.opt.items != nil {
		st.lg.Print(planned.itemsLine())
	}
	for _, read := range planned.eventReads(st.mix.events) {
		st.lg.Print(read.line())
	}
	planned.topUp = planned.topUpRecord(s.opt.loadSeconds)
	if planned.topUp != nil {
		for _, r := range planned.topUp.Routes {
			st.lg.Printf("mix top-up: %s %s: mix %g/s, given %g/s, offered %g/s, left out %s", r.Method, r.Route, r.MixPerSecond, r.GivenPerSecond, r.PerSecond, r.LeftOut)
			if r.TargetShortfall != nil && *r.TargetShortfall > 0 {
				st.lg.Printf("mix top-up: %s %s: target pool holds %d, short by %g requests before load", r.Method, r.Route, *r.TargetCapacity, *r.TargetShortfall)
			}
		}
	}
	if one := planned.oneProject; one != nil {
		st.lg.Printf("mix: the one-project lines send to %s", one.text())
	}
	return nil
}

const (
	mixSessionsStream = 0x73657373696f6e
	mixPeopleStream   = 0x70656f706c65
)

func (st *step) prepareMixCallers(ctx context.Context) error {
	s := st.mix.setup
	var asPerson []string
	for _, e := range s.entries {
		if s.drawn(e) && slices.Contains(e.kinds, mixPersonKind) {
			asPerson = append(asPerson, e.Name)
		}
	}
	if len(asPerson) > 0 && len(s.pools.people) == 0 {
		return fmt.Errorf("mix: the run sends %s as a person, and the copy holds no login with an inbox (public.user_threads)", strings.Join(asPerson, ", "))
	}
	people := mixPeopleDrawn{Logins: len(s.pools.people)}
	if len(s.opt.rosterIDs) > 0 {
		st.mix.ids = s.sessionIDs()
		st.ids = s.registeredIDs(st.mix.ids)
		s.callers = &mixCallers{Sessions: mixSessionsDrawn{Roster: true, RunSessions: s.sessions}, People: people}
		st.lg.Printf("mix: the run's %d sessions are those of -roster-sessions, the first %d registered; its people are %d logins with an inbox", s.sessions, len(st.ids), people.Logins)
		return nil
	}
	live := s.copy.Census.LiveSessions
	if live == nil || live.Copy.To.IsZero() {
		return errors.New("mix: copy.json's census.live_sessions.copy names no window, so the run has no copy's sessions to act as")
	}
	from, to := live.Copy.From, live.Copy.To
	originals, err := readMixSessions(ctx, st.cfg.ep.pg, from, to, s.copy.Multiple)
	if err != nil {
		return err
	}
	if len(originals) == 0 {
		return fmt.Errorf("mix: the copy holds no session that wrote an event from %s to %s (copy.json census.live_sessions.copy)",
			from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	replicated := make([]string, 0, len(originals)*s.copy.Multiple)
	for _, id := range originals {
		replicated = append(replicated, id)
		for k := 1; k < s.copy.Multiple; k++ {
			replicated = append(replicated, id+"-r"+strconv.Itoa(k))
		}
	}
	rand.New(rand.NewPCG(s.opt.rngSeed, mixSessionsStream)).Shuffle(len(replicated), func(i, j int) {
		replicated[i], replicated[j] = replicated[j], replicated[i]
	})
	st.mix.ids = make([]string, s.sessions)
	for i := range st.mix.ids {
		st.mix.ids[i] = replicated[i%len(replicated)]
	}
	st.ids = s.registeredIDs(st.mix.ids)
	s.callers = &mixCallers{Sessions: mixSessionsDrawn{From: from, To: to, PerReplica: len(originals), Replicas: s.copy.Multiple, RunSessions: s.sessions},
		People: people}
	st.lg.Printf("mix: the run's %d sessions cycle the copy's %d sessions that wrote an event from %s to %s at each of %d replicas; its people are %d logins with an inbox",
		s.sessions, len(originals), from.Format(time.RFC3339), to.Format(time.RFC3339), s.copy.Multiple, people.Logins)
	return nil
}

func readMixSessions(ctx context.Context, pgURL string, from, to time.Time, multiple int) ([]string, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, fmt.Errorf("mix sessions: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, `select distinct actor->>'id' from public.events
		where actor->>'kind' = 'session' and actor->>'id' is not null and not starts_with(actor->>'id', $3)
			and created_at >= $1 and created_at < $2 order by 1`, from, to, brokerLegionDaemonSessionPrefix)
	if err != nil {
		return nil, fmt.Errorf("mix sessions: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("mix sessions: %w", err)
	}
	held := make(map[string]bool, len(ids))
	for _, id := range ids {
		held[id] = true
	}
	return slices.DeleteFunc(ids, func(id string) bool {
		i := strings.LastIndex(id, "-r")
		if i < 0 {
			return false
		}
		k, err := strconv.Atoi(id[i+2:])
		return err == nil && strconv.Itoa(k) == id[i+2:] && k >= 1 && k < multiple && held[id[:i]]
	}), nil
}

func (st *step) mixDrawer() *mixDrawer {
	return newMixDrawer(st.mix.setup, st.mix.ids, st.nonce, func() int64 { return st.marker.Add(1) })
}

func (st *step) mixPlan(base float64, start, winStart, winEnd time.Time) []rateSegment {
	st.mix.scheduleWindow(winStart, winEnd)
	return st.mix.setup.mixRatePlan(base, start, winStart)
}

func (st *step) runMix(ctx context.Context, a *api, p *population) (load *requestLoad, done <-chan struct{}) {
	mr := st.mix
	load = &requestLoad{recs: newCollector[reqRec](1 << 16), pace: st.newPacer()}
	d, one := st.mixDrawer(), newOneProjectDrawer(mr.setup, mr.ids, st.nonce)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		defer mr.setup.edits.close()
		var wg sync.WaitGroup
		defer wg.Wait()
		refills := make(chan struct{})
		defer close(refills)
		wg.Go(func() { mr.refillEvery(ctx, st.cfg.ep.pg, refills) })
		fire := func(d *mixDrawer, r *rand.Rand, at time.Time, in bool) {
			var reqs []mixRequest
			var held []bool
			if mr.setup.opt.phaseCopies > 0 {
				reqs, held = d.drawCopies(r.Uint64())
			} else {
				req, ok := d.draw(r)
				reqs, held = []mixRequest{req}, []bool{ok}
			}
			entry, offered := reqs[0].entry, len(reqs)
			topUp := reqs[0].topUp
			if t := mr.docCouplings[entry.Name]; t != nil && in {
				for _, req := range reqs {
					t.offer(req)
				}
			}
			sent := reqs[:0]
			for k, req := range reqs {
				if in {
					mr.search.observe(req.search, false)
				}
				if held[k] {
					sent = append(sent, req)
				}
			}
			reqs = sent
			c := mr.counts[entry.Name]
			var minute *mixMinuteCounts
			if in {
				if topUp {
					c.topUpOffered.Add(int64(offered))
				}
				minute = mr.scheduleLedger.minute(at)
				c.offered.Add(int64(offered))
				if minute != nil {
					minute.offered.Add(int64(offered))
					if topUp {
						minute.topUpOffered.Add(int64(offered))
					}
				}
			}
			if len(reqs) == 0 {
				return
			}
			if in {
				for _, req := range reqs {
					mr.sessionTraffic.plan(req)
				}
			}
			if st.inflight.Load()+int64(len(reqs)) > mr.inflightCap {
				if in {
					c.dropped.Add(int64(len(reqs)))
					load.dropped.Add(int64(len(reqs)))
					if minute != nil {
						minute.dropped.Add(int64(len(reqs)))
					}
				}
				return
			}
			for _, req := range reqs {
				req.scheduleMinute = minute
				st.inflight.Add(1)
				wg.Go(func() {
					defer st.inflight.Add(-1)
					mr.send(ctx, a, req, in, load)
				})
			}
		}
		wg.Go(func() {
			st.openLoop(ctx, mixOneProjectStream, one.total, st.mixPlan, nil, func(r *rand.Rand, at time.Time, in bool) { fire(one, r, at, in) })
		})
		st.openLoop(ctx, p.requestStream, mr.setup.drawnPerSecond(), st.mixPlan, load.pace, func(r *rand.Rand, at time.Time, in bool) {
			load.pace.record(at, time.Now())
			fire(d, r, at, in)
		})
		mr.pgClock = readPGClockOffset(ctx, st.cfg.ep.pg)
	}()
	return load, closed
}

func mixWindowAgent(markerNonce string) string {
	return mixReplayAgent + "/" + markerNonce
}

func (mr *mixRun) send(ctx context.Context, a *api, req mixRequest, in bool, load *requestLoad) {
	if !mr.findItem(ctx, a, &req, in) {
		return
	}
	opts := sendOptions{anonymous: req.anonymous, trees: req.trees, plain: req.plain, asks: req.asks, search: mr.setup.searchHeader(req.entry),
		credential: mr.setup.credentials.of(req), userAgent: mixReplayAgent}
	opts.credential = mr.sessions.credential(req, opts.credential)
	opts.unread = req.entry.Method == http.MethodGet && req.entry.Family != familySearch && !req.pages
	var poller string
	if req.eventPoll != eventPollNone {
		poller = req.entry.Route + " " + eventPoller(mr.sessions, req, opts.credential)
		mr.events.ask(&req, poller)
		opts.unread = req.eventPoll == eventPollBack
	}
	if req.conditional {
		opts.ifNoneMatch = mr.tags.ifNoneMatch(req.reader, req.path, req.browser)
	}
	if in && req.entry.Family == familySearch {
		// The judge knows a search of the window by this agent on its request line (requestLines.counts).
		opts.userAgent = mr.windowAgent
	}
	var begin uint64
	address := req.path
	call := func(body any) callResult {
		contentType, payload, err := requestPayload(body)
		if err != nil {
			return callResult{err: err}
		}
		if mr.phaseReceipts != nil {
			begin = phaseEvent()
		}
		path := req.path
		if edit, ok := req.body.(*mixEdit); ok {
			path = strings.Replace(path, edit.drawn, edit.id, 1)
			address = path
		}
		key := ""
		switch req.entry.Method + " " + req.entry.Route {
		case mixIssueUploadRoute, mixDocumentEditRoute, mixCommentRoute:
			key = cryptorand.Text()
		}
		opts.drawn = req.asDrawn(body)
		res := a.send(ctx, req.method, path, req.who, contentType, payload, key, opts)
		if in && res.wrote != 0 {
			mr.sessionTraffic.wrote(req, body)
		}
		return res
	}
	var res callResult
	defer func() { mr.readPages(ctx, a, req, res, in) }()
	if held, ok := req.body.(mixHeldWrite); ok {
		var sent bool
		if res, sent = held.write(ctx, call); !sent {
			return
		}
	} else {
		res = call(req.body)
	}
	if req.eventPoll != eventPollNone {
		mr.events.answered(req, poller, res, in)
	}
	mr.countAddress(req.sentRoute(), address, in, res)
	if mr.recordSend(req.entry, req.scheduleMinute, in, req.trees, res.wrote, load) {
		mr.search.observe(req.search, true)
		if t := mr.docCouplings[req.entry.Name]; t != nil {
			t.send(req)
		}
		if req.topUp {
			mr.recordTopUpSend(req.entry, req.scheduleMinute)
		}
		mr.countMoved(req, 1, 0, 0)
	}
	if mr.phaseReceipts != nil && begin != 0 {
		end := res.wrote
		if end == 0 {
			end = res.end
		}
		attempt := phaseReceipt{
			Writer: "replay", Transport: "http", Process: res.process,
			SendStart: time.Unix(0, res.start).UTC(), SendEnd: time.Unix(0, end).UTC(),
			Outcome: phaseReceiptUnknown, Correlation: req.entry.Name + " " + markerTag(0, req.marker),
		}
		switch {
		case res.received != 0 && res.process != "":
			at := time.Unix(0, res.received).UTC()
			attempt.ReceiptAt, attempt.Outcome = &at, phaseReceiptReceived
		case !res.conn.got && res.wrote == 0:
			attempt.Outcome = phaseReceiptFailed
		}
		if res.err != nil {
			attempt.Error = res.err.Error()
		}
		mr.phaseReceipts.record(begin, attempt)
		if res.transportAttempts > 1 {
			prior := attempt
			prior.Process, prior.ReceiptAt, prior.Outcome = "", nil, phaseReceiptUnknown
			prior.Correlation += " prior transport attempts"
			mr.phaseReceipts.record(begin, prior)
		}
	}
	if req.landed != nil && res.err == nil && res.status/100 == 2 {
		if err := req.landed(ctx); err != nil {
			mr.targetRecordMu.Lock()
			mr.targetRecordFailures++
			if mr.targetRecordError == "" {
				mr.targetRecordError = req.entry.Name + ": " + recordedError(err)
			}
			mr.targetRecordMu.Unlock()
		}
	}
	if size, ok := uploadedSize(req.body); ok && in {
		mr.uploads.Add(1)
		mr.uploadBytes.Add(int64(size))
		if version, ok := req.body.(*mixNewVersion); ok && version.repeated {
			mr.uploadsRepeated.Add(1)
		}
	}
	if req.conditional && res.err == nil {
		mr.tags.observe(req.reader, req.path, req.browser, res.status, res.etag)
	}
	if req.marker > 0 {
		mr.writes.add(mixWrite{marker: req.marker, entry: req.entry.Name, status: res.status, inWindow: in, wrote: res.wrote != 0,
			project: req.target, eventType: owedEvent(req.eventType(), res), sent: res.start, acked: res.end})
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
	mr.issueWrites.add(req.issueWrite)
	mr.presented(req).Add(1)
	if req.closing != nil {
		mr.closes.add(req.closing.sent(res))
	}
	rec := reqRec{
		route: req.entry.Name, status: res.status, code: res.code, connFailure: res.connFailure,
		transport:    res.err != nil,
		tolerated:    res.err == nil && res.status == http.StatusNotModified,
		at:           res.start,
		latency:      time.Duration(res.end - res.arrival()),
		connWait:     res.connWait,
		answerBytes:  res.bytes,
		decodedBytes: res.decoded,
	}
	load.recs.add(rec)
	if res.err == nil && res.status/100 == 2 {
		mr.search.answered(req.search, rec.latency)
	}
	mr.failed.add(req.entry, req.sentRoute(), address, res.process, res.arrival(), rec)
}

const (
	failedRequestsFile      = "failed-requests.tsv"
	failedRequestsMost      = 100_000
	failedRequestsMostBytes = 32 << 20
)

var idQueryFields = []string{"after", "approver", "artifacts", "base", "before", "comparisons", "counts", "exclude", "from", "id", "ids", "include", "issue", "keywords_only",
	"kind", "limit", "node_kind", "offset", "order", "phase", "project", "read", "ref", "relation", "repo", "results", "slug", "sort", "source", "state", "surface", "to", "version_from", "version_to", "versions"}

func addressWithoutText(mount, address string) string {
	path, query, asked := strings.Cut(address, "?")
	if !asked {
		return path
	}
	pairs := strings.Split(query, "&")
	for i, pair := range pairs {
		if name, _, _ := strings.Cut(pair, "="); !slices.Contains(idQueryFields, name) && !slices.Contains(mixFormFields[mount], name) {
			pairs[i] = name + "="
		}
	}
	return path + "?" + strings.Join(pairs, "&")
}

func requestFailed(e *mixEntry, rec reqRec) bool {
	if (mountedRoute{Method: e.Method, Pattern: e.Route}) == rumForward && strconv.Itoa(rec.status)+" "+rec.code == rumDisabled {
		return false
	}
	return rec.status == 0 || rec.status/100 == 5
}

type failedRequests struct {
	mu          sync.Mutex
	rows        bytes.Buffer
	kept, count int
}

func (f *failedRequests) add(e *mixEntry, to mountedRoute, address, pod string, sent int64, rec reqRec) {
	if !requestFailed(e, rec) {
		return
	}
	failure := cmp.Or(rec.code, rec.connFailure)
	if failure == "" && rec.status == 0 {
		failure = "not_sent"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	if f.kept == failedRequestsMost || f.rows.Len() >= failedRequestsMostBytes {
		return
	}
	f.kept++
	w := csv.NewWriter(&f.rows)
	w.Comma = '\t'
	_ = w.Write([]string{time.Unix(0, sent).UTC().Format(time.RFC3339Nano), to.Method, to.Pattern, addressWithoutText(mountPattern(to), address),
		strconv.Itoa(rec.status), failure, strconv.FormatFloat(float64(rec.latency)/1e6, 'f', 3, 64), pod})
	w.Flush()
}

func (f *failedRequests) write(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	head := fmt.Sprintf("# requests of the window that failed: %d, lines kept: %d, dropped: %d; the file keeps the first %d that ended, and no more past %d bytes\n"+
		"sent_at\tmethod\troute\taddress\tstatus\terror\ttook_ms\tpod\n", f.count, f.kept, f.count-f.kept, failedRequestsMost, failedRequestsMostBytes)
	file, err := os.Create(filepath.Join(dir, failedRequestsFile))
	if err != nil {
		return err
	}
	_, headErr := file.WriteString(head)
	_, rowsErr := file.Write(f.rows.Bytes())
	return errors.Join(headErr, rowsErr, file.Close())
}

func (mr *mixRun) recordSend(entry *mixEntry, minute *mixMinuteCounts, in, trees bool, wrote int64, load *requestLoad) bool {
	if !in || !load.sends.record(wrote) {
		return false
	}
	if c := mr.counts[entry.Name]; c != nil {
		c.sent.Add(1)
		if trees {
			c.trees.Add(1)
		}
	}
	if minute != nil {
		minute.sent.Add(1)
	}
	return true
}

func (mr *mixRun) recordTopUpSend(entry *mixEntry, minute *mixMinuteCounts) {
	if c := mr.counts[entry.Name]; c != nil {
		c.topUpSent.Add(1)
	}
	if minute != nil {
		minute.topUpSent.Add(1)
	}
}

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

const mixRefillEvery = 10 * time.Second

func (mr *mixRun) refillEvery(ctx context.Context, pgURL string, stop <-chan struct{}) {
	tick := time.NewTicker(mixRefillEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-tick.C:
			mr.refillTargets(ctx, pgURL)
		}
	}
}

func (mr *mixRun) refillTargets(ctx context.Context, pgURL string) {
	var wanted []string
	for _, mount := range sortedKeys(mr.setup.pools.targets) {
		if mr.setup.pools.targets[mount].wanted() {
			wanted = append(wanted, mount)
		}
	}
	if len(wanted) == 0 {
		return
	}
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		mr.lg.Printf("mix: refill the writes' targets: %v", err)
		return
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, mount := range wanted {
		pool := mr.setup.pools.targets[mount]
		rows, err := pool.read(ctx, conn)
		if err != nil {
			mr.lg.Printf("mix: refill the targets of %s: %v", mount, err)
			continue
		}
		mr.lg.Printf("mix: refilled the targets of %s: %d new of %d read", mount, pool.refill(rows), len(rows))
	}
}

func (mr *mixRun) markers() []int64 {
	var out []int64
	for _, w := range mr.writes.snapshot() {
		if w.inWindow {
			out = append(out, w.marker)
		}
	}
	return out
}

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

var mixWriteEventType = map[string]string{
	"POST /api/v1/issues":                        evIssueCreated,
	"POST /api/v1/issues/{key}/comments":         evCommentCreated,
	"POST /api/v1/issues/{key}/asks":             evAskOpened,
	"POST /api/v1/agents/{session_id}/messages":  evMessageCreated,
	"POST /api/v1/issues/{key}/messages":         evMessageCreated,
	"PATCH /api/v1/issues/{key}":                 evIssueUpdated,
	"POST /api/v1/issues/{key}/artifacts":        evArtifactCreated,
	"POST /api/v1/projects/{key}/artifacts":      evArtifactCreated,
	"POST /api/v1/issues/{key}/handoffs/{phase}": "handoff.recorded",
	"POST /api/v1/issues/{key}/results":          "result.recorded",
	"POST /api/v1/results/{id}/retract":          "result.retracted",
	"PATCH /api/v1/comments/{id}":                evCommentEdited,
	"POST /api/v1/asks/{id}/answer":              evAskAnswered,
	"PATCH /api/v1/asks/{id}":                    "ask.edited",
	"POST /api/v1/asks/{id}/resolve":             evAskResolved,

	"POST /api/v1/issues/{key}/claim":               "",
	"PUT /api/v1/issues/{key}/design-gates":         "",
	"PUT /api/v1/issues/{key}/role-holders":         "",
	"PUT /api/v1/issues/{key}/plans/{id}":           "",
	"POST /api/v1/artifacts/{id}/plan-reviews":      "",
	"PUT /api/v1/issues/{key}/steps/{id}":           "",
	"PUT /api/v1/issues/{key}/steps/{id}/rating":    "",
	"POST /api/v1/issues/{key}/results/dry-run":     "",
	"POST /api/v1/artifacts/{id}/approval-requests": "",
	"POST /api/v1/artifacts/{id}/edits":             evArtifactVersion,
	"POST /api/v1/deploys":                          "",
	"POST /api/v1/markdown/round-trip":              "",
	"POST /api/v1/markdown/file-round-trip":         "",
	"PUT /api/v1/me/documents/{id}/read":            "",
	"PUT /api/v1/me/issues/{key}/state":             "",
	"PUT /api/v1/me/threads/{id}/read":              "",
	"POST /api/v1/me/inbox/dismiss":                 "",

	"PUT /api/v2/issues/{key}/role-holder-session-set":                             "",
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": "",
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                               "",
	"DELETE /api/v1/issues/{key}/claim":                                            "",
	"POST /api/v1/projects/{key}/delivery-rank":                                    "",
	"POST /api/v2/rum/forward":                                                     "",
}

func owedEvent(eventType string, res callResult) string {
	if eventType == evArtifactVersion && editChangedNothing(res) {
		return ""
	}
	return eventType
}

func (mr *mixRun) effects(nonce int64, commits []commitRow, frames mixFrames) effectsInput {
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
		in.MissedEventsReadError = recordedError(err)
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

func readEventRows(ctx context.Context, pgURL string, ids []int64) (map[int64]effectsEventRow, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, fmt.Errorf("read the missed events' rows of events: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	relation, err := byEventDelivery(ctx, conn, eventsRelation, deliveryRelation)
	if err != nil {
		return nil, fmt.Errorf("read the missed events' rows of events: %w", err)
	}
	rows, err := conn.Query(ctx, `
		select e.id, coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.published_at, e.published_destinations, coalesce(e.publish_error, '')
		from `+relation+` e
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

const mixLiveOpenStream = 0x6c6976

func (st *step) startLiveOpens(ctx context.Context, d *dashboard, load *requestLoad) <-chan struct{} {
	mr := st.mix
	mr.live = d.sockets
	go mr.readHeldSockets(ctx, st)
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
		st.openLoop(ctx, mixLiveOpenStream, e.total, st.mixPlan, nil, func(_ *rand.Rand, at time.Time, in bool) {
			var minute *mixMinuteCounts
			if in {
				minute = mr.scheduleLedger.minute(at)
				c.offered.Add(1)
				person.Add(1)
				if minute != nil {
					minute.offered.Add(1)
				}
			}
			d.sockets.replace(ctx, &d.done, func(wrote int64) {
				mr.recordSend(e, minute, in, false, wrote, load)
			}, func(start, end int64, status int, err error) {
				if !in {
					return
				}
				rec := reqRec{route: e.Name, status: status, at: start, latency: time.Duration(end - start),
					transport: status == 0, tolerated: status == http.StatusSwitchingProtocols}
				if rec.transport {
					rec.connFailure = connFailureOf(err, nil, false)
				}
				load.recs.add(rec)
				mr.failed.add(e, e.address(), e.Route, "", start, rec)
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

const mixHeldEvery = 100 * time.Millisecond

func (mr *mixRun) readHeldSockets(ctx context.Context, st *step) {
	at, before := st.winStart, func(at time.Time) bool { return at.Before(st.winEnd) && sleepUntil(ctx, at) }
	if st.warm != nil {
		var ok bool
		if at, ok = st.warm.wait(ctx); !ok {
			return
		}
		before = func(at time.Time) bool { return st.windowEnd.waitBefore(ctx, at) }
	}
	for ; before(at); at = at.Add(mixHeldEvery) {
		mr.liveHeld.Add(mr.live.open.Load())
		mr.docHeld.Add(mr.docOpen.Load())
		mr.heldReads.Add(1)
	}
}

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
		url := base + "/ws/doc/" + room + "?schema_creatable=" + creatable + "&schema_version=" + schema +
			"&delete_count=" + strconv.FormatInt(mr.setup.pools.deletes[room], 10) + "&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete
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

func (s *mixSetup) docRooms(n int) []string {
	r := rand.New(rand.NewPCG(s.opt.rngSeed, 0x646f63))
	room := mixPlainIDTable(mixDocSocketRoute, "room")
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

func (st *step) startMessages(ctx context.Context, a *api) *sync.WaitGroup {
	mr := st.mix
	var wg sync.WaitGroup
	if mr.setup.opt.phaseCopies > 0 || mr.setup.opt.only != "" {
		return &wg
	}
	targets := mixMessageSessions(st.ids)
	mr.messages.Sessions = len(targets)
	r := rand.New(rand.NewPCG(st.cfg.rngSeed, 0x6d7367))
	window := st.winEnd.Sub(st.winStart)
	wait := sleepUntil
	if st.windowEnd != nil {
		wait = st.windowEnd.waitBefore
	}
	for _, id := range targets {
		at := st.winStart.Add(time.Duration(r.Float64() * float64(window)))
		marker := st.marker.Add(1)
		body := map[string]any{"body": markerTag(st.nonce, marker) + " a message to the session from the load test", "delivery": messageDelivery}
		wg.Go(func() {
			if !wait(ctx, at) {
				return
			}
			mr.msgSent.Add(1)
			res := mr.setup.opt.served.call(ctx, a, "POST /api/v1/agents/{session_id}/messages", "/api/v1/agents/"+url.PathEscape(id)+"/messages", who{person: "person-0"}, body, sendOptions{})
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

type mixSocketCounts struct {
	Registered   int     `json:"registered"`
	Open         int64   `json:"open"`
	MeanOpen     float64 `json:"mean_open,omitempty"`
	Reconnected  int64   `json:"reconnected"`
	WindowOpened int64   `json:"window_opened,omitempty"`
	WindowClosed int64   `json:"window_closed,omitempty"`
}

type mixMessageCounts struct {
	Sessions int   `json:"sessions"`
	Sent     int64 `json:"sent"`
	OK       int64 `json:"ok"`
}

type mixRecord struct {
	MixMode           string                `json:"mix_mode"`
	CreateProject     string                `json:"create_project"`
	CreatesByProject  map[string]int64      `json:"creates_by_project"`
	MixSHA256         string                `json:"mix_sha256"`
	CopySHA256        string                `json:"copy_sha256"`
	PlanSHA256        string                `json:"plan_sha256"`
	MixHour           string                `json:"mix_hour"`
	RateMultiple      float64               `json:"rate_multiple"`
	Share             float64               `json:"share,omitempty"`
	Tenfold           mixTenfold            `json:"tenfold"`
	SessionMultiple   float64               `json:"session_multiple"`
	CorpusMultiple    int                   `json:"corpus_multiple"`
	Changes           []mixChange           `json:"changes,omitempty"`
	OneProject        *mixOneProject        `json:"one_project,omitempty"`
	Only              string                `json:"only,omitempty"`
	SearchHeader      mixSearchHeader       `json:"search_header,omitzero"`
	Entries           []mixEntryRecord      `json:"entries"`
	AnswerSizes       []routeAnswerSize     `json:"answer_sizes"`
	NotServed         []addressNotServed    `json:"not_served"`
	Sockets           []mixSocketPlan       `json:"sockets,omitempty"`
	Unmeasured        bool                  `json:"unmeasured"`
	UnmeasuredEntries []string              `json:"unmeasured_entries,omitempty"`
	Remapped          int64                 `json:"remapped"`
	Presented         map[string]int64      `json:"presented"`
	Uploads           mixUploadCounts       `json:"uploads"`
	Edits             mixEditCounts         `json:"edits"`
	Sessions          int                   `json:"sessions"`
	Registered        int                   `json:"registered_sessions"`
	PollsPerSecond    float64               `json:"polls_per_second"`
	LiveSockets       mixSocketCounts       `json:"live_sockets"`
	DocSockets        mixSocketCounts       `json:"doc_sockets"`
	Messages          mixMessageCounts      `json:"messages"`
	Writes            int                   `json:"writes"`
	Committed         int                   `json:"committed"`
	CommitTimes       int                   `json:"commit_times"`
	LeftOut           []mixLeftOut          `json:"left_out,omitempty"`
	Frames            mixFrames             `json:"frames"`
	Schedule          *mixScheduleRecord    `json:"schedule,omitempty"`
	Documents         []mixDocReport        `json:"documents,omitempty"`
	Callers           *mixCallers           `json:"callers,omitempty"`
	SessionTraffic    *sessionTrafficRecord `json:"session_traffic,omitempty"`
	TopUp             *mixTopUpRecord       `json:"top_up,omitempty"`
	Search            *searchRecord         `json:"search_text"`
	Closes            *mixCloseRecord       `json:"closes,omitempty"`
	PersonClaims      *mixPersonClaims      `json:"person_claims,omitempty"`
	ItemsFile         *mixItemsSource       `json:"items_file,omitempty"`
	ItemDraws         []routeItemDraw       `json:"item_draws,omitempty"`
	SizedReads        []sizedReadDraw       `json:"sized_reads,omitempty"`
	ItemPolls         *mixItemPolls         `json:"item_polls,omitempty"`
	EventReads        []mixEventReads       `json:"event_reads,omitempty"`
	IssueWrites       *mixIssueWrites       `json:"issue_writes,omitempty"`

	WriteKinds  map[string][]mixWriteKind `json:"write_kinds,omitempty"`
	Differences *mixDifferences           `json:"differences,omitempty"`

	TargetRecordFailures int64  `json:"target_record_failures,omitempty"`
	TargetRecordError    string `json:"target_record_error,omitempty"`
}

type mixCallers struct {
	Sessions mixSessionsDrawn `json:"sessions"`
	People   mixPeopleDrawn   `json:"people"`
}

type mixSessionsDrawn struct {
	Roster      bool      `json:"roster,omitempty"`
	From        time.Time `json:"from,omitzero"`
	To          time.Time `json:"to,omitzero"`
	PerReplica  int       `json:"per_replica"`
	Replicas    int       `json:"replicas"`
	RunSessions int       `json:"run_sessions"`
}

type mixPeopleDrawn struct {
	Logins int `json:"logins"`
}

type mixFrames struct {
	Events           int                  `json:"events"`
	Expected         int                  `json:"expected"`
	Got              int                  `json:"got"`
	Missed           int                  `json:"missed"`
	OutOfOrder       int                  `json:"out_of_order"`
	ReadAfterWindowS float64              `json:"read_after_window_s"`
	Client           liveClientFrames     `json:"client"`
	LastAt           time.Time            `json:"-"`
	MissedEvents     []effectsMissedEvent `json:"-"`
}

type liveClientFrames struct {
	MsFromCreatedAt stat          `json:"ms_from_created_at"`
	PGClock         pgClockOffset `json:"pg_clock"`
}

type pgClockOffset struct {
	AheadS *float64 `json:"ahead_s,omitempty"`
	BoundS *float64 `json:"bound_s,omitempty"`
	Error  string   `json:"error,omitempty"`
}

func readPGClockOffset(ctx context.Context, pgURL string) pgClockOffset {
	r := readPGClock(ctx, pgURL)
	if r.Error != "" {
		return pgClockOffset{Error: r.Error}
	}
	ahead, bound := *r.OffsetMs/1000, *r.RTTMsMin/2000
	return pgClockOffset{AheadS: &ahead, BoundS: &bound}
}

type mixEntryRecord struct {
	Name                string      `json:"name"`
	Project             string      `json:"project,omitempty"`
	Method              string      `json:"method"`
	Route               string      `json:"route"`
	MovedFrom           string      `json:"moved_from,omitempty"`
	Family              routeFamily `json:"family"`
	Kind                routeKind   `json:"kind"`
	PerSecond           float64     `json:"per_second"`
	RequestsPerDay      float64     `json:"requests_per_day"`
	Offered             int64       `json:"offered"`
	Sent                int64       `json:"sent"`
	Answered            int64       `json:"answered"`
	FiveXX              int64       `json:"5xx"`
	Dropped             int64       `json:"dropped"`
	Unsent              int64       `json:"unsent"`
	OK                  int64       `json:"ok"`
	NotModifiedShare    float64     `json:"not_modified_share"`
	MixNotModifiedShare float64     `json:"mix_not_modified_share"`
	MixBrowserShare     float64     `json:"mix_browser_share"`
	TreesShare          float64     `json:"trees_share"`
	Unmeasured          bool        `json:"unmeasured"`
	LatencyMs           stat        `json:"latency_ms"`
	SearchAnswers       int64       `json:"search_answers,omitempty"`
	SearchFound         int64       `json:"search_found,omitempty"`
	SearchUnlisted      int64       `json:"search_unlisted,omitempty"`
	TopUpOffered        int64       `json:"top_up_offered,omitempty"`
	TopUpSent           int64       `json:"top_up_sent,omitempty"`
}

func (mr *mixRun) record(recs []reqRec, commits []commitRow, frames []liveFrame, live mixSocketCounts) *mixRecord {
	s := mr.setup
	live.WindowOpened, live.WindowClosed = mr.liveOpened.Load(), mr.liveClosed.Load()
	docs := mixSocketCounts{Registered: mr.docs.Registered, Open: mr.docs.Open, Reconnected: mr.docReconn.Load()}
	if reads := float64(mr.heldReads.Load()); reads > 0 {
		live.MeanOpen, docs.MeanOpen = float64(mr.liveHeld.Load())/reads, float64(mr.docHeld.Load())/reads
	}
	out := &mixRecord{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, PlanSHA256: s.opt.planSHA256, MixHour: s.opt.hour, RateMultiple: s.opt.rate, Share: s.doc.recordedShare(s.opt.share), Tenfold: s.tenfold,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, OneProject: s.oneProject, Only: s.opt.only, SearchHeader: s.opt.searchHeader,
		Sockets:  s.sockets,
		Remapped: mr.remapped.Load(), Sessions: s.sessions, Registered: s.registered, PollsPerSecond: s.pollsPerSecond,
		Uploads:     s.uploadCounts(mr.uploads.Load(), mr.uploadBytes.Load(), mr.uploadsRepeated.Load()),
		Edits:       s.edits.counts(),
		WriteKinds:  s.pools.weights.record(),
		Differences: s.differences().withAddresses(mr.movedAddresses()),
		LiveSockets: live,
		DocSockets:  docs,
		Messages:    mixMessageCounts{Sessions: mr.messages.Sessions, Sent: mr.msgSent.Load(), OK: mr.msgOK.Load()},
		LeftOut:     s.leftOut, Presented: map[string]int64{}, Frames: mr.framesOf(commits, frames, live.Registered)}
	out.MixMode, out.CreateProject, out.CreatesByProject = s.mode(), s.opt.createProject, map[string]int64{}
	out.Schedule = mr.recordedSchedule()
	out.EventReads = s.eventReads(mr.events)
	out.ItemPolls, out.IssueWrites = s.itemPolls(mr.ids), mr.issueWrites.record()
	out.Documents, out.Callers = s.docReports(mr.docCouplings), s.callers
	out.PersonClaims = s.pools.personClaims
	out.ItemsFile, out.ItemDraws, out.SizedReads = s.itemsSource(), s.itemDraws, s.sizedDraws
	out.AnswerSizes = s.answerSizes(recs)
	out.NotServed = mr.addresses.notServed()
	mr.targetRecordMu.Lock()
	out.TargetRecordFailures, out.TargetRecordError = mr.targetRecordFailures, mr.targetRecordError
	mr.targetRecordMu.Unlock()
	out.SessionTraffic = mr.sessionTraffic.record()
	out.TopUp = s.topUpRecord(0)
	out.Search = mr.search.record(s.pools.search)
	for presented, n := range mr.credentials {
		if n.Load() > 0 {
			out.Presented[presented] = n.Load()
		}
	}
	type tally struct {
		answered, fives, ok, notModified int64
		ms                               []float64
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
		if r.status/100 == 5 {
			t.fives++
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
		to := e.address()
		rec := mixEntryRecord{Name: e.Name, Project: s.entryProject(e), Method: to.Method, Route: to.Pattern, Family: e.Family, Kind: e.Kind, PerSecond: e.total,
			RequestsPerDay: e.perDay, Offered: c.offered.Load(), Dropped: c.dropped.Load(), Sent: c.sent.Load(), MixNotModifiedShare: e.source.NotModifiedShare,
			MixBrowserShare: e.source.browserShare(),
			SearchAnswers:   c.searchAnswers.Load(), SearchFound: c.searchFound.Load(), SearchUnlisted: c.searchNoList.Load()}
		rec.TopUpOffered, rec.TopUpSent = c.topUpOffered.Load(), c.topUpSent.Load()
		rec.Unsent = max(0, rec.Offered-rec.Dropped-rec.Sent)
		if e.served != nil {
			rec.MovedFrom = e.Method + " " + e.Route
		}
		if rec.Sent > 0 {
			rec.TreesShare = float64(c.trees.Load()) / float64(rec.Sent)
		}
		if t := by[e.Name]; t != nil {
			rec.Answered, rec.FiveXX, rec.OK = t.answered, t.fives, t.ok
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
	if out.TopUp != nil {
		for i := range out.TopUp.Routes {
			row := &out.TopUp.Routes[i]
			for _, e := range out.Entries {
				if e.inMix() == (mountedRoute{Method: row.Method, Pattern: row.Route}) {
					row.Offered += e.Offered
					row.Sent += e.Sent
				}
			}
		}
	}
	committed := map[int64]bool{}
	for _, c := range commits {
		committed[c.Marker] = true
		if c.CommitNs != 0 {
			out.CommitTimes++
		}
	}
	out.Changes = movedCounts(s.changes, func(name string) (offered, sent int64) {
		if c := mr.counts[name]; c != nil {
			return c.offered.Load(), c.sent.Load()
		}
		return 0, 0
	})
	for _, w := range mr.writes.snapshot() {
		if !w.inWindow {
			continue
		}
		out.Writes++
		if w.wrote && w.eventType == evIssueCreated {
			out.CreatesByProject[w.project]++
		}
		if committed[w.marker] {
			out.Committed++
		}
	}
	return out
}

type liveWrite struct{ sent, acked int64 }

func liveWriteOf(c commitRow, w mixWrite, deadline int64) liveWrite {
	if c.CreatedNs > w.acked+deadline {
		return liveWrite{sent: c.CreatedNs - deadline, acked: c.CreatedNs + deadline}
	}
	return liveWrite{w.sent, w.acked}
}

func (mr *mixRun) framesOf(commits []commitRow, frames []liveFrame, standing int) mixFrames {
	byMarker := map[int64]mixWrite{}
	for _, w := range mr.writes.snapshot() {
		byMarker[w.marker] = w
	}
	written := map[int64]commitRow{}
	for _, c := range commits {
		written[c.EventID] = c
	}
	writeOf := func(c commitRow) liveWrite { return liveWriteOf(c, byMarker[c.Marker], int64(mr.deadline)) }
	ordered := slices.SortedFunc(maps.Values(written), func(a, b commitRow) int {
		return cmp.Or(cmp.Compare(writeOf(a).sent, writeOf(b).sent), cmp.Compare(a.EventID, b.EventID))
	})
	bySent := make([]liveWrite, len(ordered))
	index := make(map[int64]int, len(ordered))
	for i, c := range ordered {
		bySent[i], index[c.EventID] = writeOf(c), i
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
	var gotPairs []uint64
	for _, f := range frames {
		i, ok := index[f.id]
		if !ok || !owed.owes(f.socket, bySent[i]) {
			continue
		}
		gotPairs = append(gotPairs, uint64(i)<<32|uint64(f.socket))
		last = max(last, f.at)
		if f.ownerOutOfOrder {
			out.OutOfOrder++
		}
	}
	slices.Sort(gotPairs)
	gotPairs = slices.Compact(gotPairs)
	out.Got = len(gotPairs)
	gotBy := make([]int, len(ordered))
	for _, pair := range gotPairs {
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
	out.Client = liveClientFrames{MsFromCreatedAt: owed.msFromCreatedAt(frames), PGClock: mr.pgClock}
	return out
}

func (o liveOwed) msFromCreatedAt(frames []liveFrame) stat {
	type arrival struct {
		id     int64
		socket int
		ms     float64
	}
	var arrivals []arrival
	for _, f := range frames {
		if f.created != 0 && f.at < o.end && f.created >= o.life(f.socket).subscribed {
			arrivals = append(arrivals, arrival{f.id, f.socket, float64(f.at-f.created) / 1e6})
		}
	}
	slices.SortFunc(arrivals, func(a, b arrival) int {
		return cmp.Or(cmp.Compare(a.id, b.id), cmp.Compare(a.socket, b.socket), cmp.Compare(a.ms, b.ms))
	})
	arrivals = slices.CompactFunc(arrivals, func(a, b arrival) bool { return a.id == b.id && a.socket == b.socket })
	ms := make([]float64, len(arrivals))
	for i, a := range arrivals {
		ms[i] = a.ms
	}
	return mkStat(ms)
}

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

type mixUploadCounts struct {
	Sent      int64     `json:"sent"`
	SentBytes int64     `json:"sent_bytes"`
	Repeated  int64     `json:"repeated"`
	Of        string    `json:"of"`
	Why       string    `json:"why,omitempty"`
	DayFrom   time.Time `json:"day_from"`
	DayTo     time.Time `json:"day_to"`
	DayFiles  int       `json:"day_files"`
	DayBytes  int64     `json:"day_bytes"`
}

const (
	mixUploadsOfDay         = "mix_day"
	mixUploadsOfLastFullDay = "copy_last_full_day"
	mixUploadsOfSeed        = "seed"
)

var mixUploadsWords = map[string]string{mixUploadsOfDay: "the mix's day", mixUploadsOfLastFullDay: "the copy's last full day", mixUploadsOfSeed: "the seed"}

func (s *mixSetup) uploadCounts(sent, sentBytes, repeated int64) mixUploadCounts {
	of, from, to := s.uploadWindow()
	return mixUploadCounts{Sent: sent, SentBytes: sentBytes, Repeated: repeated, Of: of, Why: s.uploadsWhy(of), DayFrom: from, DayTo: to,
		DayFiles: len(s.pools.uploadSizes), DayBytes: sumSizes(s.pools.uploadSizes)}
}

func sumSizes(sizes []int) int64 {
	var sum int64
	for _, n := range sizes {
		sum += int64(n)
	}
	return sum
}
