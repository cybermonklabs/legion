package main

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The requests of a saved mix's replay: one stream draws each request's entry, its caller and the
// credential it presents, its path, its query and its body.

// mixRequest is one request the replay sends.
type mixRequest struct {
	entry *mixEntry
	// method and path are what is sent, the path with its query.
	method, path string
	who          who
	anonymous    bool
	// caller is the caller kind drawn by the entry's rates (mixEntry.callerKind); credential the
	// kind of the credential an agent's request presents (mixCredentials): its caller kind, or a
	// session's drawn by its route's session credentials, "" for a person's or an anonymous one.
	caller, credential string
	daemonProject      string
	// reader is the simulated reader whose validators the request keeps.
	reader string
	// conditional is whether the request sends and keeps validators: a person's GET other than
	// the answers poll, whose browser revalidates through its HTTP cache (mixTags).
	conditional bool
	body        any
	// marker is the write's counter (markerTag), 0 for a read; target the project its body names.
	marker int64
	target string
	// remapped counts the keys of the request the copy does not hold; sources are each hole's
	// source values in order, which the plan counts the spreads by.
	remapped int
	sources  []string
}

// mixDrawer draws requests of the setup: one stream, an entry by its rate and then what the
// request names, so one -rng-seed gives one schedule.
type mixDrawer struct {
	s     *mixSetup
	cum   []float64
	total float64
	ids   []string
	// pollNext is the next session the answers poll takes, in turn.
	pollNext int
	nonce    int64
	marker   func() int64
}

// newMixDrawer draws over the setup's entries for the registered sessions ids; marker gives each
// write its counter. The pre-window phase's drawer (-phase-copies) draws the writes alone.
func newMixDrawer(s *mixSetup, ids []string, nonce int64, marker func() int64) *mixDrawer {
	d := &mixDrawer{s: s, ids: ids, nonce: nonce, marker: marker}
	for _, e := range s.entries {
		if s.drawn(e) {
			d.total += e.total
		}
		d.cum = append(d.cum, d.total)
	}
	return d
}

// drawn is whether the replay draws e: every entry in a window, a write alone in the phase.
func (s *mixSetup) drawn(e *mixEntry) bool {
	return s.opt.phaseCopies == 0 || e.Kind == kindWrite
}

// drawnPerSecond is the rate of the entries the replay draws (drawn).
func (s *mixSetup) drawnPerSecond() float64 {
	var t float64
	for _, e := range s.entries {
		if s.drawn(e) {
			t += e.total
		}
	}
	return t
}

// The shared stream keeps each arrival's source row and body consistent across replicas.
func (d *mixDrawer) drawCopies(seed uint64) []mixRequest {
	out := make([]mixRequest, d.s.opt.phaseCopies)
	for k := range out {
		d.s.pin = k + 1
		out[k] = d.draw(rand.New(rand.NewPCG(seed, seed^mixCopySalt)))
	}
	d.s.pin = 0
	return out
}

// mixCopySalt is the second word of each arrival's stream.
const mixCopySalt = 0x6a09e667f3bcc909

// pick is the entry at u in [0, 1), by rate.
func (d *mixDrawer) pick(u float64) *mixEntry {
	x := u * d.total
	for i, c := range d.cum {
		if x < c {
			return d.s.entries[i]
		}
	}
	return d.s.entries[len(d.s.entries)-1]
}

// draw is the next request: its entry, then its caller, credential, reader, holes, query and body.
func (d *mixDrawer) draw(r *rand.Rand) mixRequest {
	s := d.s
	e := d.pick(r.Float64())
	req := mixRequest{entry: e, method: e.Method, caller: e.callerKind(r.Float64())}
	switch req.caller {
	case mixPersonKind:
		callers := 1
		if c, ok := e.source.Peers.CallerKinds[mixPersonKind]; ok && c.Callers > 0 {
			callers = c.Callers
		}
		req.who = who{person: "person-" + strconv.Itoa(r.IntN(callers))}
		req.reader = req.who.person
		req.conditional = e.Method == "GET" && !e.poll
	case mixAnonymousKind:
		req.anonymous = true
		req.reader = mixAnonymousKind
	default:
		req.credential = req.caller
		if req.caller == accesslog.KindSession {
			req.credential = e.sessionCredential(r.Float64())
		}
		req.reader = "agent"
		if len(d.ids) > 0 {
			req.reader = d.ids[r.IntN(len(d.ids))]
		}
	}
	var b strings.Builder
	holes := s.holes[e.Name]
	hi := 0
	cvals, csrcs, crem, issueKey := d.correlate(r, e)
	req.remapped += crem
	for _, seg := range e.segments {
		b.WriteByte('/')
		if !strings.HasPrefix(seg, "{") {
			b.WriteString(seg)
			continue
		}
		h := holes[hi]
		hi++
		if e.poll && h.hole == "session_id" {
			id := ""
			if len(d.ids) > 0 {
				id = d.ids[d.pollNext%len(d.ids)]
				d.pollNext++
			}
			req.reader = id
			req.sources = append(req.sources, id)
			b.WriteString(id)
			continue
		}
		if v, ok := cvals[h.hole]; ok {
			req.sources = append(req.sources, csrcs[h.hole])
			b.WriteString(url.PathEscape(v))
			continue
		}
		src, pooled := h.draw(r)
		req.sources = append(req.sources, src)
		var value string
		switch h.resolver {
		case resolveIssue:
			var remapped bool
			value, remapped = s.replicaKey(src, r)
			if remapped {
				req.remapped++
			}
			issueKey = value
		case resolveProject:
			value = src
			if s.spans[value] == 0 {
				value = s.project(r)
				req.remapped++
			}
		case resolveUUID:
			value = src
			if !pooled && h.held == mixIDReplicated {
				value = copyReplicaID(src, s.drawReplica(r))
			}
		case resolveText:
			value = src
		case resolveNumber:
			value = cmp.Or(src, "1")
		case resolveSession:
			if len(d.ids) > 0 {
				value = d.ids[r.IntN(len(d.ids))]
			}
		}
		b.WriteString(url.PathEscape(value))
	}
	query := e.Query
	if modeled := d.modeledQuery(r, e, issueKey, cvals); modeled != "" {
		if query != "" {
			query += "&"
		}
		query += modeled
	}
	req.path = b.String()
	if query != "" {
		req.path += "?" + query
	}
	if req.caller == accesslog.KindSession && req.credential == accesslog.KindBrokerToken && mixDaemonWrites[e.Method+" "+e.Route] {
		req.daemonProject, _, _ = strings.Cut(issueKey, "-")
	}
	if e.Kind == kindWrite {
		if gen := mixBodyGens[e.Method+" "+e.Route]; gen != nil {
			if d.marker != nil {
				req.marker = d.marker()
			}
			session := ""
			if req.caller == accesslog.KindSession {
				session = writeSession(e.Method+" "+e.Route, req.reader, issueKey, req.credential)
			}
			req.body, req.target = gen(s, e, r, markerTag(d.nonce, req.marker), session)
		}
	}
	return req
}

// Broker tokens prove their own session and cannot name another in the body.
func writeSession(mount, reader, issueKey, credential string) string {
	switch {
	case credential == accesslog.KindBrokerToken:
		return ""
	case mixDaemonWrites[mount]:
		return legionDaemonSessionOf(issueKey)
	}
	return reader
}

// modeledQuery is the query the request line does not hold and the replay models: the template of
// e's read (mixReadQueries) with each draw filled, those correlate drew beside the item the path
// names by their values in correlated.
func (d *mixDrawer) modeledQuery(r *rand.Rand, e *mixEntry, issueKey string, correlated map[string]string) string {
	s := d.s
	q := mixReadQueries[e.Method+" "+e.Route]
	query := q.Query
	key := func() string {
		if issueKey == "" {
			issueKey = s.issueKey(r)
		}
		return issueKey
	}
	for _, draw := range mixQueryDraws {
		if !q.uses(draw) {
			continue
		}
		var value string
		switch draw {
		case drawQuestion:
			kind, id := s.questionSource(r)
			value = "kind=" + url.QueryEscape(kind) + "&id=" + url.QueryEscape(id)
		case drawSearch:
			value = s.searchQuery(r, e)
		case drawProject:
			value = url.QueryEscape(s.project(r))
		case drawKeyRef:
			value = url.QueryEscape("dispatch://" + key())
		case drawKey:
			value = url.QueryEscape(key())
		case drawRepo:
			value = url.QueryEscape(s.deployRepo(r))
		case drawWords:
			value = url.QueryEscape(s.twoWords(r))
		default:
			drawn, ok := correlated[string(draw)]
			if !ok {
				continue
			}
			value = url.QueryEscape(drawn)
		}
		query = strings.ReplaceAll(query, string(draw), value)
	}
	return query
}

// issueKey is an issue of the copy drawn by the issue read's key spread.
func (s *mixSetup) issueKey(r *rand.Rand) string {
	if s.issueRead == nil {
		key, _ := s.replicaKey(s.sourceKey(r), r)
		return key
	}
	src, _ := s.issueRead.draw(r)
	key, _ := s.replicaKey(src, r)
	return key
}

// questionSource is the question-map poll's kind and id: a source of one of questionSourceKinds on
// an issue drawn by the issue read's key spread, each of that issue's sources evenly, so each kind
// in proportion to its sources; the id is the replica's.
func (s *mixSetup) questionSource(r *rand.Rand) (kind, id string) {
	source := ""
	if s.issueRead != nil {
		source, _ = s.issueRead.draw(r)
	} else {
		source = s.sourceKey(r)
	}
	replica := s.drawReplica(r)
	refs := s.pools.sources[source]
	if len(refs) == 0 && s.pools.dry {
		kind := mixSourceTables[r.IntN(len(mixSourceTables))].Kind
		return kind, copyReplicaID(fmt.Sprintf("00000000-0000-4000-b000-%012d", 1+r.IntN(1000)), replica)
	}
	if len(refs) == 0 {
		// The issue holds no source: the first the pool holds (questionFallback).
		refs = s.questionFallback
	}
	if len(refs) == 0 {
		return "artifact", ""
	}
	ref := refs[r.IntN(len(refs))]
	return ref.Kind, copyReplicaID(ref.ID, replica)
}

// twoWords are two words of the copy's own text.
func (s *mixSetup) twoWords(r *rand.Rand) string {
	words := s.pools.words
	if len(words) == 0 {
		return "load test"
	}
	return words[r.IntN(len(words))] + " " + words[r.IntN(len(words))]
}

// searchQuery is a search's query: two words of the copy's own text, and the parameters that give
// the day's search_shape in its share.
func (s *mixSetup) searchQuery(r *rand.Rand, e *mixEntry) string {
	route := e.source
	q := s.twoWords(r)
	shape := ""
	if len(route.SearchShapes) > 0 {
		var sum float64
		names := e.searchKeys
		for _, n := range names {
			sum += route.SearchShapes[n]
		}
		x := r.Float64() * sum
		for _, n := range names {
			if x < route.SearchShapes[n] {
				shape = n
				break
			}
			x -= route.SearchShapes[n]
		}
	}
	shape = strings.TrimSuffix(shape, "+broadened")
	out := "q=" + url.QueryEscape(q)
	switch shape {
	case "keyword":
		out += "&keywords_only=true"
	case "meaning-scoped", "meaning-joined":
		out += "&project=" + url.QueryEscape(s.project(r))
	case "none":
		out = "q=" + url.QueryEscape("the of and")
	}
	return out
}
