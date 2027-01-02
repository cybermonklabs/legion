package main

import (
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const sessionPlannedSilentLimit = 0

const (
	measureSessionSilent       = "load.session_senders_planned_but_silent"
	measureSessionDifferent    = "load.session_requests_under_another_id"
	measureSessionWrites       = "load.unregistered_session_writes"
	measureSessionAddedShare   = "load.added_session_read_plan_share"
	measureSessionDaemonWrites = "load.daemon_writes"
)

const (
	sideRegistered = iota
	sideAdded
)

type sessionTrafficSide struct {
	Listed            int     `json:"listed"`
	Planned           int     `json:"planned_senders"`
	PlannedReaders    int     `json:"planned_readers"`
	Sent              int     `json:"sent_senders"`
	Silent            int     `json:"planned_but_silent"`
	Different         int64   `json:"requests_under_another_id"`
	ReadClients       int     `json:"read_clients"`
	PlannedOverListed float64 `json:"planned_over_listed"`
}

func (s sessionTrafficSide) says() string {
	return fmt.Sprintf("%d listed, %d planned as senders, %d that sent, %d planned that sent nothing, %d requests under another id than planned, planned/listed %g",
		s.Listed, s.Planned, s.Sent, s.Silent, s.Different, s.PlannedOverListed)
}

type sessionWriteCounts struct {
	Registered            int64 `json:"registered_sender"`
	Added                 int64 `json:"added_sender"`
	Unknown               int64 `json:"unknown_sender"`
	Daemon                int64 `json:"daemon_writes"`
	UnregisteredAddressee int64 `json:"unregistered_addressee"`
}

type sessionTrafficRecord struct {
	Registered sessionTrafficSide `json:"registered"`
	Added      sessionTrafficSide `json:"added"`
	Writes     sessionWriteCounts `json:"writes"`
}

type sessionTraffic struct {
	side map[string]int

	mu                                    sync.Mutex
	planned, plannedReaders, sent, client map[string]bool
	different                             [2]int64
	writes                                sessionWriteCounts
}

func newSessionTraffic(s *mixSetup) *sessionTraffic {
	if len(s.opt.rosterIDs) == 0 || s.opt.phaseCopies > 0 {
		return nil
	}
	t := &sessionTraffic{side: make(map[string]int, s.sessions), planned: map[string]bool{}, plannedReaders: map[string]bool{}, sent: map[string]bool{}, client: map[string]bool{}}
	for i, id := range s.sessionIDs() {
		t.side[id] = sideRegistered
		if i >= s.registered {
			t.side[id] = sideAdded
		}
	}
	return t
}

func isDaemonSession(id string) bool { return strings.HasPrefix(id, replayDaemonPrefix) }

func (t *sessionTraffic) plan(req mixRequest) {
	if t == nil || req.sender == "" || isDaemonSession(req.sender) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.planned[req.sender] = true
	if req.entry.Kind != kindWrite {
		t.plannedReaders[req.sender] = true
	}
}

func pathSession(route, path string) string {
	path, _, _ = strings.Cut(path, "?")
	segments := strings.Split(path, "/")
	for i, hole := range strings.Split(route, "/") {
		if hole == "{session_id}" && i < len(segments) {
			id, _ := url.PathUnescape(segments[i])
			return id
		}
	}
	return ""
}

func bodySession(body any) string {
	var actor map[string]any
	switch b := body.(type) {
	case map[string]any:
		actor, _ = b["actor"].(map[string]any)
	case mixUntitledChange:
		actor, _ = b["actor"].(map[string]any)
	case mixUpload:
		actor = b.Actor
	case *mixNewVersion:
		actor = b.upload.Actor
	case *mixAnchoredComment:
		actor, _ = b.body["actor"].(map[string]any)
	case mixEditRequest:
		actor = b.Actor
	case *mixEdit:
		actor = b.actor
	case mixMovedBody:
		return bodySession(b.drawn)
	}
	if actor["kind"] != "session" {
		return ""
	}
	id, _ := actor["id"].(string)
	return id
}

func (req mixRequest) namedSender(body any) string {
	if req.entry.poll {
		return pathSession(req.entry.Route, req.drawnPath())
	}
	if id := bodySession(body); id != "" {
		return id
	}
	switch {
	case req.daemonProject != "":
		return replayDaemonPrefix + req.daemonProject
	case req.author.session != "":
		return req.author.session
	case req.credential == accesslog.KindBrokerToken:
		return mixBrokerSession
	}
	return ""
}

func (t *sessionTraffic) wrote(req mixRequest, body any) {
	if t == nil {
		return
	}
	sender := req.namedSender(body)
	t.mu.Lock()
	defer t.mu.Unlock()
	if sender != req.sender {
		planned := req.sender
		if planned == "" {
			planned = sender
		}
		t.different[t.side[planned]]++
	}
	if sender != "" && !isDaemonSession(sender) {
		t.sent[sender] = true
	}
	if req.entry.Kind == kindWrite {
		t.countWrite(sender, pathSession(req.entry.Route, req.drawnPath()))
	} else if req.caller == accesslog.KindSession && sender == "" {
		t.client[req.reader] = true
	}
}

func (t *sessionTraffic) countWrite(sender, addressee string) {
	side, listed := t.side[sender]
	switch {
	case sender == "":
	case isDaemonSession(sender):
		t.writes.Daemon++
	case !listed:
		t.writes.Unknown++
	case side == sideAdded:
		t.writes.Added++
	default:
		t.writes.Registered++
	}
	if side, listed := t.side[addressee]; addressee != "" && (!listed || side == sideAdded) {
		t.writes.UnregisteredAddressee++
	}
}

func (t *sessionTraffic) record() *sessionTrafficRecord {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var sides [2]sessionTrafficSide
	for id, side := range t.side {
		s := &sides[side]
		s.Listed++
		for _, c := range []struct {
			n  *int
			is bool
		}{{&s.Planned, t.planned[id]}, {&s.PlannedReaders, t.plannedReaders[id]}, {&s.Sent, t.sent[id]}, {&s.Silent, t.planned[id] && !t.sent[id]}, {&s.ReadClients, t.client[id]}} {
			if c.is {
				*c.n++
			}
		}
	}
	for side := range sides {
		sides[side].Different = t.different[side]
		if sides[side].Listed > 0 {
			sides[side].PlannedOverListed = float64(sides[side].Planned) / float64(sides[side].Listed)
		}
	}
	return &sessionTrafficRecord{Registered: sides[sideRegistered], Added: sides[sideAdded], Writes: t.writes}
}

func sessionTrafficMeasures(in judgeInput) []measure {
	r, unmeasured := in.SessionTraffic, ""
	if r == nil {
		if in.Load == nil || in.Load.RegisteredScheduled == 0 {
			return nil
		}
		r, unmeasured = &sessionTrafficRecord{}, "summary.json's mix holds no session_traffic, the ids that the driver sent its sessions' requests under"
	}
	senders := fmt.Sprintf("registered sessions: %s; added ones: %s", r.Registered.says(), r.Added.says())
	w := r.Writes
	writes := fmt.Sprintf("writes by a registered session %d, by an added one %d, by one that is neither %d; writes addressed to a session that is not registered %d",
		w.Registered, w.Added, w.Unknown, w.UnregisteredAddressee)
	out := []measure{
		prewindowMeasure(measureSessionSilent, float64(r.Registered.Silent+r.Added.Silent), sessionPlannedSilentLimit, compareAtMost, unitSessions, unmeasured, senders),
		prewindowMeasure(measureSessionDifferent, float64(r.Registered.Different+r.Added.Different), 0, compareAtMost, unitCount, unmeasured, senders),
		prewindowMeasure(measureSessionWrites, float64(w.Added+w.Unknown+w.UnregisteredAddressee), 0, compareAtMost, unitCount, unmeasured, writes),
	}
	if unmeasured != "" {
		return out
	}
	if readers := r.Registered.PlannedReaders + r.Added.PlannedReaders; readers > 0 {
		share := diagnostic(measureSessionAddedShare, float64(r.Added.PlannedReaders)/float64(readers), unitRatio)
		share.Reason = fmt.Sprintf("the plan named %d added and %d registered sessions in requests other than writes, of %d and %d listed; the driver modelled %d added and %d registered read clients, whose requests name no session",
			r.Added.PlannedReaders, r.Registered.PlannedReaders, r.Added.Listed, r.Registered.Listed, r.Added.ReadClients, r.Registered.ReadClients)
		out = append(out, share)
	}
	daemons := diagnostic(measureSessionDaemonWrites, float64(w.Daemon), unitCount)
	daemons.Reason = "writes under a daemon's own credential, which is no session of the listener"
	return append(out, daemons)
}
