package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"maps"
	"math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

type replaySetup struct {
	opt           replayOptions
	plan          *replayPlan
	inputs        replayInputs
	bundle        *replayBundle
	roster        []string
	rosterSkipped int
	homes         map[string]string
}

var natsKeyAlphabet = regexp.MustCompile(`^[-/_=.a-zA-Z0-9]+$`)

func natsKey(id string) bool {
	return natsKeyAlphabet.MatchString(id) && !strings.HasPrefix(id, ".") && !strings.HasSuffix(id, ".")
}

func newReplaySetup(o replayOptions) (*replaySetup, error) {
	b, p, err := loadReplay(o)
	if err != nil {
		return nil, err
	}
	s := &replaySetup{opt: o, plan: p, inputs: o.inputsRecord(b), bundle: b, homes: map[string]string{}}
	for _, r := range b.Roster {
		if len(s.roster) == o.roster {
			break
		}
		if !natsKey(r.SessionID) {
			s.rosterSkipped++
			continue
		}
		s.roster = append(s.roster, r.SessionID)
	}
	for i := len(s.roster); i < o.roster; i++ {
		s.roster = append(s.roster, fmt.Sprintf("ses-replay-%04d", i))
	}
	keys := map[string]bool{}
	for _, k := range p.IssueKeys {
		keys[k] = true
	}
	for i := range b.State.Issues {
		is := &b.State.Issues[i]
		if is.Exists && is.Claim != nil && is.Claim.Actor.Kind == "session" && keys[is.Key] {
			if _, ok := s.homes[is.Claim.Actor.ID]; !ok {
				s.homes[is.Claim.Actor.ID] = is.Key
			}
		}
	}
	if len(p.IssueKeys) == 0 {
		for i := range b.State.Issues {
			if b.State.Issues[i].Exists {
				p.IssueKeys = append(p.IssueKeys, b.State.Issues[i].Key)
			}
		}
	}
	return s, nil
}

func newReplayStep(cfg runConfig, lg *log.Logger, nonce int64) *step {
	rs := cfg.replay
	sf := seedFile{Projects: []string{rs.plan.Project}}
	index := map[string]int{}
	for i, k := range rs.plan.IssueKeys {
		sf.Issues = append(sf.Issues, seedIssue{Key: k, Project: rs.plan.Project})
		index[k] = i
	}
	n := len(sf.Issues)
	p := &population{name: populationBaseline, sf: sf, mix: cfg.mix, routes: cfg.routes,
		events: cfg.events, requests: cfg.requests, eventStream: eventStream, requestStream: requestStream,
		active: n, sessions: make([]session, len(rs.roster)), watchers: make([][]int, n)}
	st := &step{cfg: cfg, lg: lg, nonce: nonce, pops: []*population{p}, ids: slices.Clone(rs.roster)}
	for i, id := range rs.roster {
		if n == 0 {
			continue
		}
		home := i % n
		if k, ok := rs.homes[id]; ok {
			home = index[k]
		}
		s := session{home: home, watched: []int{home}}
		size := len(registrationBody(id, p.topics(s), cfg.mentionFrac > 0))
		for k := 1; k < n && size < replayRosterEntryBytes; k++ {
			w := (home + k*37) % n
			if slices.Contains(s.watched, w) {
				continue
			}
			next := append(slices.Clone(s.watched), w)
			nb := len(registrationBody(id, p.topics(session{watched: next}), cfg.mentionFrac > 0))
			if nb > replayRosterEntryBytes+20 {
				break
			}
			s.watched, size = next, nb
		}
		for _, w := range s.watched {
			p.watchers[w] = append(p.watchers[w], i)
		}
		p.sessions[i] = s
	}
	return st
}

type replayFuture struct {
	done  chan struct{}
	local string
	ok    bool
}

type replayTurn struct {
	prev <-chan struct{}
	done chan struct{}
}

func replayTurns(actions []*replayAction) map[*replayAction]*replayTurn {
	turns := map[*replayAction]*replayTurn{}
	last := map[string]chan struct{}{}
	for _, a := range actions {
		if !a.Write || a.Doc == "" {
			continue
		}
		t := &replayTurn{done: make(chan struct{}), prev: last[a.Doc]}
		last[a.Doc] = t.done
		turns[a] = t
	}
	return turns
}

type replayRun struct {
	setup   *replaySetup
	ids     map[[2]string]string
	futures map[replayRef]*replayFuture
	pid     int
	pprof   string
	pg      string
	out     string
	lg      *log.Logger
	turns   map[*replayAction]*replayTurn

	mu       sync.Mutex
	writes   map[string]*replayWriteCount
	refused  []replayRefusedWrite
	skipped  map[string]int
	subs     replaySubstitutes
	edits    replayEdits
	docWaits []float64
	wrote    map[string]bool
	endState *replayEndState
	baseDocs *replayBaseDocs

	inflight      atomic.Int64
	timeouts      atomic.Int64
	inflightAtEnd int
	cpu           replayCPU
	meta          replayMetaRecord
	endRead       chan struct{}

	seedMaxEventID                       int64
	outboxPoll, outboxQuiet, outboxBound time.Duration
}

const (
	replayOutboxPollEvery = 2 * time.Second
	replayOutboxQuietFor  = 30 * time.Second
)

var replayOutboxTables = []string{"delivery_intents", "comment_deliveries", "message_deliveries"}

type replayOutboxPoll struct {
	Unpublished []int64
	Pending     map[string]int
}

func (p replayOutboxPoll) done() bool {
	if len(p.Unpublished) > 0 {
		return false
	}
	for _, n := range p.Pending {
		if n > 0 {
			return false
		}
	}
	return true
}

const (
	replayOutboxQuiet   = "quiet"
	replayOutboxBound   = "bound"
	replayOutboxStopped = "stopped"
	replayOutboxUnread  = "unread"
)

type replayOutboxWait struct {
	BoundS            float64        `json:"bound_s"`
	WaitS             float64        `json:"wait_s"`
	Ended             string         `json:"ended"`
	Polls             int            `json:"polls"`
	PollErrors        int            `json:"poll_errors"`
	UnpublishedEvents int            `json:"unpublished_events"`
	PendingRows       map[string]int `json:"pending_rows"`
}

func (rr *replayRun) waitOutbox(ctx context.Context, read func(context.Context) (replayOutboxPoll, error)) *replayOutboxWait {
	rec := &replayOutboxWait{BoundS: rr.outboxBound.Seconds(), PendingRows: map[string]int{}}
	end := time.Now().Add(rr.outboxBound)
	if d, ok := ctx.Deadline(); ok && d.Before(end) {
		end = d
	}
	start := end.Add(-rr.outboxBound)
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	var last replayOutboxPoll
	var quietSince time.Time
	for {
		poll, err := read(ctx)
		rec.Polls++
		now := time.Now()
		switch {
		case err != nil:
			rec.PollErrors++
			quietSince = time.Time{}
			rr.lg.Printf("replay: outbox wait: poll %d: %v", rec.Polls, err)
		case poll.done():
			last = poll
			if quietSince.IsZero() {
				quietSince = now
			}
		default:
			last = poll
			quietSince = time.Time{}
		}
		// A poll that returns after the bound says nothing of the outbox within it.
		if !now.Before(end) {
			rec.Ended = replayOutboxBound
			break
		}
		if !quietSince.IsZero() && now.Sub(quietSince) >= rr.outboxQuiet {
			rec.Ended = replayOutboxQuiet
			break
		}
		next := now.Add(rr.outboxPoll)
		if next.After(end) {
			next = end
		}
		if !sleepUntil(ctx, next) {
			rec.Ended = replayOutboxStopped
			if !time.Now().Before(end) {
				rec.Ended = replayOutboxBound
			}
			break
		}
	}
	rec.WaitS = time.Since(start).Seconds()
	rec.UnpublishedEvents = len(last.Unpublished)
	maps.Copy(rec.PendingRows, last.Pending)
	rr.meta.OutboxWait = rec
	rr.lg.Printf("replay: outbox wait ended %s after %.1f s and %d polls: %d replayed events unpublished, pending rows %v",
		rec.Ended, rec.WaitS, rec.Polls, rec.UnpublishedEvents, rec.PendingRows)
	if rec.Ended != replayOutboxQuiet && len(last.Unpublished) > 0 {
		ids := make([]string, len(last.Unpublished))
		for i, id := range last.Unpublished {
			ids[i] = strconv.FormatInt(id, 10)
		}
		rr.lg.Printf("replay: outbox wait: events still unpublished at its end: %s", strings.Join(ids, ", "))
	}
	return rec
}

func (rr *replayRun) waitStackOutbox(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, rr.outboxBound)
	defer cancel()
	conn, err := connectWithoutStatementTimeout(ctx, rr.pg)
	if err != nil {
		rr.meta.OutboxWait = &replayOutboxWait{BoundS: rr.outboxBound.Seconds(), Ended: replayOutboxUnread, PendingRows: map[string]int{}}
		rr.lg.Printf("replay: outbox wait: postgres: %v; nothing was waited for", err)
		return
	}
	defer conn.Close(context.Background())
	var tables []string
	for _, table := range replayOutboxTables {
		var exists bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&exists); err != nil {
			rr.meta.OutboxWait = &replayOutboxWait{BoundS: rr.outboxBound.Seconds(), Ended: replayOutboxUnread, PendingRows: map[string]int{}}
			rr.lg.Printf("replay: outbox wait: look up %s: %v; nothing was waited for", table, err)
			return
		}
		if exists {
			tables = append(tables, table)
		}
	}
	rr.waitOutbox(ctx, func(ctx context.Context) (replayOutboxPoll, error) {
		p := replayOutboxPoll{Pending: map[string]int{}}
		rows, err := conn.Query(ctx, `select id from public.events where id > $1 and published_at is null order by id`, rr.seedMaxEventID)
		if err != nil {
			return p, fmt.Errorf("unpublished events: %w", err)
		}
		if p.Unpublished, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return p, fmt.Errorf("unpublished events: %w", err)
		}
		for _, table := range tables {
			var n int
			if err := conn.QueryRow(ctx, `select count(*) from public.`+table+` where state = 'pending'`).Scan(&n); err != nil {
				return p, fmt.Errorf("pending %s: %w", table, err)
			}
			p.Pending[table] = n
		}
		return p, nil
	})
}

func (st *step) prepareReplay(ctx context.Context, a *api) error {
	rs := st.cfg.replay
	rr := &replayRun{setup: rs, futures: map[replayRef]*replayFuture{}, pid: st.cfg.ep.pids["dispatch"], pprof: st.cfg.ep.pprof, pg: st.cfg.ep.pg,
		out: st.cfg.out, lg: st.lg, writes: map[string]*replayWriteCount{}, skipped: map[string]int{}, endRead: make(chan struct{}),
		wrote: map[string]bool{}, outboxPoll: replayOutboxPollEvery, outboxQuiet: replayOutboxQuietFor, outboxBound: rs.opt.outboxWait}
	conn, err := connectWithoutStatementTimeout(ctx, st.cfg.ep.pg)
	if err != nil {
		return fmt.Errorf("replay: postgres: %w", err)
	}
	if err := conn.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&rr.seedMaxEventID); err != nil {
		conn.Close(context.Background())
		return fmt.Errorf("replay: read the seed's highest event id: %w", err)
	}
	rr.ids, err = readReplayIDs(ctx, conn)
	conn.Close(context.Background())
	if err != nil {
		return fmt.Errorf("replay: read public.loadtest_replay_ids (is the replay seed restored?): %w", err)
	}
	if err := rr.readBaseTexts(ctx, a); err != nil {
		return err
	}
	rr.turns = replayTurns(rs.plan.Actions)
	for _, act := range rs.plan.Actions {
		if act.Write {
			wc := rr.writes[act.Kind]
			if wc == nil {
				wc = &replayWriteCount{}
				rr.writes[act.Kind] = wc
			}
			wc.Planned++
		}
		for _, stg := range act.Stages {
			for _, r := range stg {
				for _, p := range r.Produces {
					rr.futures[p.Ref] = &replayFuture{done: make(chan struct{})}
				}
			}
		}
	}
	rr.meta = collectReplayMeta(rs.inputs, rr.pid, loadtestRoot(), os.Getenv("LOADTEST_GOMAXPROCS"), rr.seedMaxEventID)
	st.lg.Printf("replay: %d actions (%d writes, %d reads), %d requests, %d issues kept; %d logged ids mapped; seed's highest event id %d; GOMAXPROCS %d",
		rs.plan.Counts.Actions, rs.plan.Counts.WriteActions, rs.plan.Counts.ReadActions, rs.plan.Counts.Requests, rs.plan.Counts.IssuesKept,
		len(rr.ids), rr.seedMaxEventID, rr.meta.Inputs.GOMAXPROCS)
	st.replay = rr
	return nil
}

func (rr *replayRun) readBaseTexts(ctx context.Context, a *api) error {
	rs := rr.setup
	if len(rs.plan.BaseDocs) == 0 {
		return nil
	}
	rec := &replayBaseDocs{Documents: []string{}}
	texts := map[string]string{}
	for _, logged := range slices.Sorted(maps.Keys(rs.plan.BaseDocs)) {
		local, ok := rr.ids[[2]string{idArtifact, logged}]
		if !ok {
			rec.Unread++
			continue
		}
		res := a.callRetry(ctx, "GET", "/api/v1/artifacts/"+url.PathEscape(local)+"/text", who{}, nil)
		var got struct {
			Markdown string `json:"markdown"`
		}
		if !res.ok() || json.Unmarshal(res.body, &got) != nil {
			rec.Unread++
			rr.lg.Printf("replay: base text of document %s not read: status %d %s %v", logged, res.status, res.errorCode(), res.err)
			continue
		}
		rec.Read++
		if got.Markdown != rs.plan.BaseDocs[logged] {
			rec.Differed++
			rec.Documents = append(rec.Documents, logged)
			texts[logged] = got.Markdown
		}
	}
	if rec.Read == 0 {
		return fmt.Errorf("replay: no document of the plan's %d could be read from Dispatch (base texts)", len(rs.plan.BaseDocs))
	}
	if len(texts) > 0 {
		rs.opt.docTexts = texts
		p, err := planReplay(rs.bundle, rs.opt)
		if err != nil {
			return fmt.Errorf("replay: replan against the build's document texts: %w", err)
		}
		p.IssueKeys = rs.plan.IssueKeys
		rs.plan, rec.Replanned = p, true
	}
	rr.baseDocs = rec
	rr.lg.Printf("replay: base texts of %d documents read (%d unread), %d differ from the bundle, replanned %v",
		rec.Read, rec.Unread, rec.Differed, rec.Replanned)
	return nil
}

func (st *step) runReplay(ctx context.Context, a *api) (load *requestLoad, done <-chan struct{}) {
	rr := st.replay
	load = &requestLoad{recs: newCollector[reqRec](1 << 16), pace: newPacer(st.start, st.winStart, st.winEnd)}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		defer func() {
			select {
			case <-rr.endRead:
			default:
				close(rr.endRead)
			}
		}()
		idleFrom := st.winStart.Add(-replayIdleBefore)
		if idleFrom.Before(st.start) {
			idleFrom = st.start
		}
		if !sleepUntil(ctx, idleFrom) {
			return
		}
		rr.cpu.idle = rr.readCPU()
		if !sleepUntil(ctx, st.winStart) {
			return
		}
		rr.cpu.start = rr.readCPU()
		rr.meta.HeapStartAt = time.Now()
		fetchTo(rr.pprof+"/debug/pprof/heap", rr.out+"/heap-start.pprof", 60*time.Second, rr.lg)

		actionsDone := make(chan struct{})
		endDone := make(chan struct{})
		go func() {
			defer close(endDone)
			if !sleepUntil(ctx, st.winEnd) {
				close(rr.endRead)
				return
			}
			rr.meta.HeapEndAt = time.Now()
			fetchTo(rr.pprof+"/debug/pprof/heap", rr.out+"/heap-end.pprof", 60*time.Second, rr.lg)
			rr.cpu.end = rr.readCPU()
			rr.inflightAtEnd = int(rr.inflight.Load())
			close(rr.endRead)
			select {
			case <-actionsDone:
			case <-time.After(replayDrainCap):
			case <-ctx.Done():
			}
			rr.cpu.drain = rr.readCPU()
		}()
		var wg sync.WaitGroup
		from := rr.setup.opt.from
		for _, act := range rr.setup.plan.Actions {
			at := st.winStart.Add(act.Offset - from)
			if !sleepUntil(ctx, at) {
				break
			}
			load.pace.record(at, time.Now())
			wg.Go(func() { rr.do(ctx, a.base, a.token, act, at, load.recs) })
		}
		wg.Wait()
		close(actionsDone)
		<-endDone
		// The roster's sessions still run during the wait: a role's copy waits for its holder to
		// answer.
		if rr.outboxBound > 0 {
			rr.waitStackOutbox(ctx)
		}
		rr.readEndState(a)
		rr.writeIDRecord()
	}()
	return load, closed
}

func (rr *replayRun) readCPU() cpuReading {
	r := cpuReading{at: time.Now()}
	if rr.pid > 0 {
		if p, ok := readProcStat(rr.pid); ok {
			r.ticks, r.ok = p.utime+p.stime, true
		}
	}
	return r
}

func (rr *replayRun) resolve(ctx context.Context, ref replayRef) (string, bool) {
	if f, ok := rr.futures[ref]; ok {
		select {
		case <-f.done:
			return f.local, f.ok
		case <-ctx.Done():
			return "", false
		}
	}
	v, ok := rr.ids[[2]string{ref.Kind, ref.Logged}]
	return v, ok
}

func (rr *replayRun) settle(act *replayAction, produced map[replayRef]string) {
	for _, stg := range act.Stages {
		for _, r := range stg {
			for _, p := range r.Produces {
				f := rr.futures[p.Ref]
				if f == nil {
					continue
				}
				select {
				case <-f.done:
					continue
				default:
				}
				f.local, f.ok = produced[p.Ref], produced[p.Ref] != ""
				close(f.done)
			}
		}
	}
}

func (rr *replayRun) do(ctx context.Context, base, token string, act *replayAction, at time.Time, recs *collector[reqRec]) {
	rr.inflight.Add(1)
	defer rr.inflight.Add(-1)
	turn := rr.turns[act]
	if turn != nil {
		defer close(turn.done)
	}
	ctx, cancel := context.WithDeadline(ctx, at.Add(replayActionDeadline))
	defer cancel()
	produced := map[replayRef]string{}
	defer func() { rr.settle(act, produced) }()
	local := map[replayRef]string{}
	for _, ref := range act.refs() {
		v, ok := rr.resolve(ctx, ref)
		if !ok {
			rr.mu.Lock()
			rr.skipped[act.Kind]++
			rr.mu.Unlock()
			return
		}
		local[ref] = v
	}
	if act.Write {
		rr.mu.Lock()
		rr.writes[act.Kind].Sent++
		act.tally(&rr.subs, &rr.edits)
		rr.mu.Unlock()
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, MaxIdleConnsPerHost: 4, IdleConnTimeout: replayActionDeadline}
	defer tr.CloseIdleConnections()
	ac := &api{base: base, token: token, client: &http.Client{Transport: tr}}
	var state replayActionState
	ok, refused, timedOut := true, false, false
	hasTurn := turn != nil
	for _, stg := range act.Stages {
		from := int64(0)
		if turn != nil && takesTurn(stg) {
			waited, alive := rr.awaitTurn(ctx, turn)
			turn = nil
			if !alive {
				ok = false
				break
			}
			if waited {
				from = at.UnixNano()
			}
		}
		if hasTurn && sendsWrite(stg) {
			rr.mu.Lock()
			rr.wrote[act.Doc] = true
			rr.mu.Unlock()
		}
		results := make([]callResult, len(stg))
		if len(stg) == 1 {
			results[0] = rr.send(ctx, ac, stg[0], local, &state)
		} else {
			var wg sync.WaitGroup
			for i, r := range stg {
				wg.Go(func() { results[i] = rr.send(ctx, ac, r, local, &state) })
			}
			wg.Wait()
		}
		for i, res := range results {
			r := stg[i]
			start := res.arrival()
			if from != 0 {
				start = from
			}
			tolerated := !res.ok() && r.Tolerate != 0 && res.status == r.Tolerate && res.err == nil
			refusedNow := refusedToday(act, r, res)
			refused = refused || refusedNow
			recs.add(reqRec{route: r.route(act.Kind), status: res.status, code: res.errorCode(), tolerated: tolerated, refused: refusedNow, transport: res.err != nil,
				connFailure: res.connFailure, at: res.start, latency: time.Duration(res.end - start), connWait: res.connWait})
			if !res.ok() && !tolerated {
				ok = false
				continue
			}
			state.observe(res.body)
			for _, p := range r.Produces {
				if v := responseField(res.body, p.Field); v != "" {
					produced[p.Ref] = v
				}
			}
		}
		if !ok {
			break
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		rr.timeouts.Add(1)
		ok, timedOut = false, true
	}
	if act.Write && !ok {
		rr.mu.Lock()
		if refused && !timedOut {
			rr.writes[act.Kind].Refused++
			rr.refused = append(rr.refused, replayRefusedWrite{EventID: act.EventID, OffsetS: act.Offset.Seconds()})
		} else {
			rr.writes[act.Kind].Failed++
		}
		rr.mu.Unlock()
	}
	if !ok {
		clear(produced)
	}
}

func sendsWrite(stg []*replayReq) bool {
	return slices.ContainsFunc(stg, func(r *replayReq) bool { return r.Method != "GET" })
}

func takesTurn(stg []*replayReq) bool {
	return sendsWrite(stg) || slices.ContainsFunc(stg, func(r *replayReq) bool { return r.ReadsBase })
}

func (rr *replayRun) awaitTurn(ctx context.Context, t *replayTurn) (waited, alive bool) {
	if t.prev == nil {
		return false, true
	}
	select {
	case <-t.prev:
		return false, true
	default:
	}
	t0 := time.Now()
	select {
	case <-t.prev:
		alive = true
	case <-ctx.Done():
	}
	rr.mu.Lock()
	rr.docWaits = append(rr.docWaits, time.Since(t0).Seconds())
	rr.mu.Unlock()
	return true, alive
}

type replayActionState struct {
	mu       sync.Mutex
	lastSeq  *int64
	editedAt json.RawMessage
	token    string
}

func (s *replayActionState) observe(body []byte) {
	var r struct {
		LastSeq  *int64          `json:"last_seq"`
		EditedAt json.RawMessage `json:"edited_at"`
		Token    string          `json:"token"`
		Ask      *struct {
			EditedAt json.RawMessage `json:"edited_at"`
		} `json:"ask"`
	}
	if json.Unmarshal(body, &r) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.LastSeq != nil {
		s.lastSeq = r.LastSeq
	}
	if r.Token != "" {
		s.token = r.Token
	}
	if r.Ask != nil && len(r.Ask.EditedAt) > 0 {
		s.editedAt = r.Ask.EditedAt
	} else if len(r.EditedAt) > 0 && s.editedAt == nil {
		s.editedAt = r.EditedAt
	}
}

func responseField(body []byte, field string) string {
	if field == "id" {
		return idOf(body)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(m[field], &s)
	return s
}

func (rr *replayRun) send(ctx context.Context, ac *api, r *replayReq, local map[replayRef]string, state *replayActionState) callResult {
	path := r.Path
	for _, name := range slices.Sorted(maps.Keys(r.Params)) {
		path = strings.ReplaceAll(path, "{"+name+"}", renderArg(r.Params[name], local, state))
	}
	w := who{person: r.Person}
	switch {
	case r.File != nil:
		ct, payload, err := multipartFile(rr.setup.opt.rngSeed, r.File)
		if err != nil {
			return callResult{err: err}
		}
		return ac.callRaw(ctx, r.Method, path, w, ct, payload)
	case r.Body != nil:
		return ac.call(ctx, r.Method, path, w, renderBody(r.Body, local, state))
	}
	return ac.call(ctx, r.Method, path, w, nil)
}

func renderArg(a replayArg, local map[replayRef]string, state *replayActionState) string {
	switch {
	case a.After:
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.lastSeq == nil {
			return "0"
		}
		return strconv.FormatInt(max(0, *state.lastSeq-10), 10)
	case a.URI && a.Sub != nil:
		return url.QueryEscape("dispatch://" + local[*a.Ref] + "/comment/" + local[*a.Sub])
	case a.URI:
		return url.QueryEscape("dispatch://" + local[*a.Ref])
	case a.Ref != nil:
		return url.PathEscape(local[*a.Ref])
	}
	return a.Lit
}

func renderBody(v any, local map[replayRef]string, state *replayActionState) any {
	switch x := v.(type) {
	case replayRef:
		return local[x]
	case replayPrevEditedAt:
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.editedAt == nil {
			return json.RawMessage("null")
		}
		return state.editedAt
	case replayDocToken:
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.token
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = renderBody(e, local, state)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = renderBody(e, local, state)
		}
		return out
	}
	return v
}

func fileBytes(rngSeed uint64, id string, size int) []byte {
	h := fnv.New64a()
	h.Write([]byte(id))
	r := rand.New(rand.NewPCG(rngSeed, h.Sum64()))
	out := make([]byte, size)
	for i := 0; i < size; i += 8 {
		v := r.Uint64()
		for j := 0; j < 8 && i+j < size; j++ {
			out[i+j] = byte(v >> (8 * j))
		}
	}
	return out
}

func multipartFile(rngSeed uint64, f *replayFile) (string, []byte, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	boundary := fmt.Sprintf("replay%016x%016x", replayHash(rngSeed, "boundary", f.Seed), replayHash(rngSeed, "boundary2", f.Seed))
	if err := mw.SetBoundary(boundary); err != nil {
		return "", nil, err
	}
	_ = mw.WriteField("name", f.Name)
	if f.Actor != nil {
		actor, _ := json.Marshal(f.Actor)
		_ = mw.WriteField("actor", string(actor))
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", multipart.FileContentDisposition("file", f.Name))
	h.Set("Content-Type", f.MIME)
	part, err := mw.CreatePart(h)
	if err != nil {
		return "", nil, err
	}
	if _, err := part.Write(fileBytes(rngSeed, f.Seed, f.Size)); err != nil {
		return "", nil, err
	}
	if err := mw.Close(); err != nil {
		return "", nil, err
	}
	return mw.FormDataContentType(), buf.Bytes(), nil
}
