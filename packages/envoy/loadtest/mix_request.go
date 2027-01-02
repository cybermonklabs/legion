package main

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

type mixRequest struct {
	entry              *mixEntry
	method, path       string
	who                who
	anonymous          bool
	caller, credential string
	daemonProject      string
	author             mixAuthor
	reader             string
	conditional        bool
	browser            bool
	trees              bool
	plain              bool
	asks               bool
	body               any
	marker             int64
	target             string
	remapped           int
	sources            []string
	scheduleMinute     *mixMinuteCounts
	landed             func(context.Context) error
	sender             string
	topUp              bool
	search             *searchDraw
	issueWrite         mixIssueWrite
	closing            *mixCloseIssue
	drawn, label       string
	find               *mixRequest
	pages              bool
	eventPoll          mixEventPoll
}

// mixAuthor is the session that a broker's token speaks for where its item has an author, and the person that the
// session is tied to; the person is empty where none is, and the token's own person then stands.
type mixAuthor struct{ session, person string }

type mixDrawer struct {
	s          *mixSetup
	entries    []*mixEntry
	cum        []float64
	total      float64
	ids        []string
	pollNext   int
	nonce      int64
	marker     func() int64
	pinPool    *mixTargetPool
	pinFamily  mixTargetIdentity
	pinReady   bool
	pinArrival bool
	plannedIDs []string
	search     *searchDraw
	editUse    *mixEditUse
	pollGroups *mixPollGroups
	issueUses  map[*mixItemsRoute]*mixIssueUse
	issueWrite mixIssueWrite
	item       *mixItem
}

func newMixDrawer(s *mixSetup, ids []string, nonce int64, marker func() int64) *mixDrawer {
	return newEntryDrawer(s, false, ids, nonce, marker)
}

func newEntryDrawer(s *mixSetup, oneProject bool, ids []string, nonce int64, marker func() int64) *mixDrawer {
	d := &mixDrawer{s: s, entries: s.drawnEntries(oneProject), ids: ids, plannedIDs: s.opt.rosterIDs, nonce: nonce, marker: marker}
	for _, e := range d.entries {
		d.total += e.total
		d.cum = append(d.cum, d.total)
	}
	return d
}

// senders is the sessions that send e. Those of a write are registered: Dispatch's answer to one names
// the session to the listener, which refuses one that it does not know.
func (d *mixDrawer) senders(e *mixEntry) []string {
	if e.Kind == kindWrite {
		return d.s.registeredIDs(d.ids)
	}
	return d.ids
}

func (s *mixSetup) drawn(e *mixEntry) bool {
	return s.opt.phaseCopies == 0 || e.Kind == kindWrite
}

func (s *mixSetup) drawnEntries(oneProject bool) []*mixEntry {
	var out []*mixEntry
	for _, e := range s.entries {
		if s.drawn(e) && e.oneProject == oneProject {
			out = append(out, e)
		}
	}
	return out
}

func (s *mixSetup) drawnPerSecond() float64 {
	var t float64
	for _, e := range s.drawnEntries(false) {
		t += e.total
	}
	return t
}

func (d *mixDrawer) drawCopies(seed uint64) (copies []mixRequest, held []bool) {
	copies, held = make([]mixRequest, d.s.opt.phaseCopies), make([]bool, d.s.opt.phaseCopies)
	d.pinPool, d.pinReady = nil, false
	d.pinArrival = true
	for k := range copies {
		d.s.pin = k + 1
		copies[k], held[k] = d.draw(rand.New(rand.NewPCG(seed, seed^mixCopySalt)))
	}
	d.s.pin = 0
	d.pinPool, d.pinReady = nil, false
	d.pinArrival = false
	return copies, held
}

const mixCopySalt = 0x6a09e667f3bcc909

func (d *mixDrawer) pick(u float64) *mixEntry {
	x := u * d.total
	for i, c := range d.cum {
		if x < c {
			return d.entries[i]
		}
	}
	return d.entries[len(d.entries)-1]
}

func (d *mixDrawer) draw(r *rand.Rand) (mixRequest, bool) {
	s := d.s
	d.search, d.issueWrite, d.item = nil, mixIssueWrite{}, nil
	e := d.pick(r.Float64())
	req := e.drawCaller(r, d.senders(e), s.pools.people)
	req.topUp = e.toppedUp
	var b strings.Builder
	holes := s.holes[e.Name]
	hi := 0
	var target *mixTarget
	var cvals, csrcs map[string]string
	var crem int
	var issueKey string
	switch e.correlation {
	case correlateTarget:
		target, cvals, csrcs, crem, issueKey = d.correlateTarget(r, e, &req)
		if target == nil {
			return req, false
		}
		req.landed = target.landed
	case correlateWeighed:
		if target, cvals, csrcs, crem, issueKey = d.correlateWeighed(r, e, &req); target == nil {
			return req, false
		}
	case correlateVersion:
		var held bool
		if cvals, csrcs, crem, held = d.correlateVersion(r, e); !held {
			return req, false
		}
	case correlateBoardMove:
		moved, neighbour := s.drawBoardMove(r)
		target, issueKey = boardMoveTarget(moved, neighbour), moved
		cvals, csrcs = map[string]string{"key": moved}, map[string]string{"key": moved}
	case correlateClose:
		var held bool
		if issueKey, held = d.drawClose(r, e, &req); !held {
			return req, false
		}
		cvals, csrcs = map[string]string{"key": issueKey}, map[string]string{"key": issueKey}
	default:
		cvals, csrcs, crem, issueKey = d.correlate(r, e)
		if e.correlation == correlateDoc && cvals == nil {
			for _, h := range holes {
				if src, ok := csrcs[h.hole]; ok {
					req.sources = append(req.sources, src)
				}
			}
			return req, false
		}
	}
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
				turn := d.pollTurn(r)
				id = d.ids[turn%len(d.ids)]
				if len(d.plannedIDs) > 0 {
					req.sender = d.plannedIDs[turn%len(d.plannedIDs)]
				}
			}
			req.reader = id
			req.sources = append(req.sources, id)
			b.WriteString(url.PathEscape(id))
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
			var remapped, moved bool
			value, remapped = s.replicaKey(src, r)
			if value, moved = s.writeKey(e, h, value, r); remapped || moved {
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
		case resolveText, resolveLogin:
			value = src
		case resolveNumber:
			value = cmp.Or(src, "1")
		case resolveSession:
			if req.credential == accesslog.KindBrokerToken && mixOwnSessionReads[e.Method+" "+e.Route] {
				value = mixBrokerSession
			} else if ids := d.s.registeredIDs(d.ids); len(ids) > 0 {
				value = ids[r.IntN(len(ids))]
			}
		}
		if value == "" && e.Kind == kindWrite {
			return req, false
		}
		b.WriteString(url.PathEscape(value))
	}
	if e.Kind == kindWrite && !e.closes && issueKey != "" && s.pools.visibleIssues != nil && !s.pools.visibleIssues[issueKey] {
		return req, false
	}
	if mixOpenIssueWrites[e.Method+" "+e.Route] && !e.closes && s.pools.openIssues != nil && !s.pools.openIssues[issueKey] {
		return req, false
	}
	query := e.Query
	if share := s.plainShare(e, d.item); share > 0 && !req.browser {
		req.plain = r.Float64()*(1-e.browserShare()) < share
	}
	modeled, person := s.sizedQuery(r, e, req, b.String())
	if person != "" {
		req.author = s.sizedReader(r, e, person)
	}
	if modeled == "" {
		modeled = d.modeledQuery(r, e, issueKey, cvals, req.reader, req.browser)
	}
	if modeled != "" {
		if query != "" {
			query += "&"
		}
		query += modeled
	}
	if polls, ok := s.pools.eventPolls[e.Method+" "+e.Route]; ok {
		req.eventPoll, query = polls.draw(r)
	}
	if form := e.drawForm(r, req.browser); form != "" {
		query = referencesInForm(query, form)
		if query != "" {
			query += "&"
		}
		query += form
	}
	req.search, req.issueWrite = d.search, d.issueWrite
	if req.search != nil && req.search.Missing != "" {
		return req, false
	}
	if build := mixWriteQueries[e.Method+" "+e.Route]; build != nil {
		query = build(r)
	}
	req.path = b.String()
	if query != "" {
		req.path += "?" + query
	}
	mount := e.Method + " " + e.Route
	req.trees = req.browser && mixBrowserTrees[mount] != ""
	req.asks = req.browser && mixAsksReads[mount] && !queryNames(query, "blocks")
	session := req.writeAs(target, mount, writtenKey(target, issueKey))
	if e.Kind == kindWrite {
		if gen := e.bodyGen(); gen != nil {
			if d.marker != nil {
				req.marker = d.marker()
			}
			req.body, req.target = gen(s, e, r, mixBodyIn{marker: markerTag(d.nonce, req.marker), session: session, issue: issueKey,
				sessions: s.registeredIDs(d.ids), target: target})
		}
	}
	switch {
	case e.poll:
	case bodySession(req.body) != "":
		req.sender = session
	default:
		req.sender = req.namedSender(nil)
	}
	req.move()
	return req, true
}

func (e *mixEntry) drawCaller(r *rand.Rand, ids, people []string) mixRequest {
	req := mixRequest{entry: e, method: e.Method, caller: e.callerKind(r.Float64())}
	switch req.caller {
	case mixPersonKind:
		callers := 1
		if c, ok := e.source.Peers.CallerKinds[mixPersonKind]; ok && c.Callers > 0 {
			callers = c.Callers
		}
		if n := min(callers, len(people)); n > 0 {
			req.who = who{person: people[r.IntN(n)]}
		}
		req.reader = req.who.person
		req.conditional = e.Method == "GET" && !e.poll
		req.browser = e.drawBrowser(r)
	case mixAnonymousKind:
		req.anonymous = true
		req.reader = mixAnonymousKind
		req.browser = e.drawBrowser(r)
	default:
		req.credential = req.caller
		if req.caller == accesslog.KindSession {
			req.credential = e.sessionCredential(r.Float64())
		}
		req.reader = "agent"
		if len(ids) > 0 {
			req.reader = ids[r.IntN(len(ids))]
		}
	}
	return req
}

func (e *mixEntry) drawBrowser(r *rand.Rand) bool {
	return e.browserDraw > 0 && r.Float64() < e.browserDraw
}

func (e *mixEntry) browserShare() float64 {
	if e.total == 0 {
		return 0
	}
	return e.browserDraw * (e.rates[mixPersonKind] + e.rates[mixAnonymousKind]) / e.total
}

var mixAsksReads = map[string]bool{
	"GET /api/v1/artifacts/{id}/text":                  true,
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":   true,
	"GET /api/v1/projects/{key}/artifacts/{slug}/text": true,
}

func queryNames(query, name string) bool {
	for pair := range strings.SplitSeq(query, "&") {
		if key, _, _ := strings.Cut(pair, "="); key == name {
			return true
		}
	}
	return false
}

func (req *mixRequest) writeAs(t *mixTarget, mount, issueKey string) (session string) {
	switch {
	case t == nil || t.refused:
	case t.person != "" && req.caller == mixPersonKind:
		req.who, req.reader = who{person: t.person}, t.person
		req.conditional = false
	}
	if req.caller == accesslog.KindSession && req.credential == accesslog.KindBrokerToken && sentByDaemon(mount) {
		req.daemonProject, _, _ = strings.Cut(issueKey, "-")
	}
	if t != nil && t.session != "" && !t.refused && req.caller == accesslog.KindSession && req.credential == accesslog.KindBrokerToken && writtenByItsAuthor(mount) {
		req.author = mixAuthor{session: t.session}
		if len(t.owners) > 0 {
			req.author.person = t.owners[0]
		}
	}
	switch {
	case t != nil && t.session != "" && !t.refused && req.caller == accesslog.KindSession && req.credential != accesslog.KindBrokerToken:
		return t.session
	case req.caller == accesslog.KindSession || req.caller == accesslog.KindSharedToken:
		return writeSession(mount, req.reader, issueKey, req.credential)
	}
	return ""
}

func (req mixRequest) credentialKey() string {
	if req.daemonProject != "" {
		return daemonCredentialKey(req.daemonProject)
	}
	return req.credential
}

func writeSession(mount, reader, issueKey, credential string) string {
	switch {
	case credential == accesslog.KindBrokerToken:
		return ""
	case sentByDaemon(mount):
		return legionDaemonSessionOf(issueKey)
	}
	return reader
}

func (d *mixDrawer) modeledQuery(r *rand.Rand, e *mixEntry, issueKey string, correlated map[string]string, reader string, browser bool) string {
	s := d.s
	q := mixReadQueries[e.Method+" "+e.Route]
	query := q.Query
	if browser && q.Browser != "" {
		query = q.Browser
	}
	key := func() string {
		if issueKey == "" {
			issueKey = s.issueKey(r)
		}
		return issueKey
	}
	for _, draw := range mixQueryDraws {
		if !strings.Contains(query, string(draw)) {
			continue
		}
		var value string
		switch draw {
		case drawQuestion:
			kind, id := s.questionSource(r)
			value = "kind=" + url.QueryEscape(kind) + "&id=" + url.QueryEscape(id)
		case drawSearch:
			value = d.searchQuery(r, e)
		case drawProject:
			value = url.QueryEscape(s.listProject(r, e.Method+" "+e.Route))
		case drawKeyRef:
			value = url.QueryEscape("dispatch://" + key())
		case drawKey:
			value = url.QueryEscape(key())
		case drawRepo:
			value = url.QueryEscape(s.deployRepo(r))
		case drawWords:
			value = url.QueryEscape(s.twoWords(r))
		case drawListedSessions:
			value = d.listedSessions(e, reader)
		case drawSessionChunk:
			value = d.sessionChunk(r)
		case drawItems:
			value = s.itemQuery(r, e)
		case drawReference:
			value = s.referenceQuery(r)
		case drawEventAfter:
			value = cmp.Or(correlated[string(draw)], "0")
		case drawEventLimit:
			value = cmp.Or(correlated[string(draw)], strconv.Itoa(mixEventPageLimit))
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

func (s *mixSetup) issueKey(r *rand.Rand) string {
	key, _ := s.replicaKey(s.readIssue(r), r)
	return key
}

func (s *mixSetup) readIssue(r *rand.Rand) (source string) {
	switch {
	case s.issueItems != nil:
		source, _ = s.issueItems.drawKey(r)
	case s.issueRead != nil:
		source, _ = s.issueRead.draw(r)
	default:
		source = s.sourceKey(r)
	}
	return source
}

func (s *mixSetup) questionSource(r *rand.Rand) (kind, id string) {
	source := s.readIssue(r)
	replica := s.drawReplica(r)
	refs := s.pools.sources[source]
	if len(refs) == 0 && s.pools.dry {
		kind := mixSourceTables[r.IntN(len(mixSourceTables))].Kind
		return kind, copyReplicaID(fmt.Sprintf("00000000-0000-4000-b000-%012d", 1+r.IntN(1000)), replica)
	}
	if len(refs) == 0 {
		refs = s.questionFallback
	}
	if len(refs) == 0 {
		return "artifact", ""
	}
	ref := refs[r.IntN(len(refs))]
	return ref.Kind, copyReplicaID(ref.ID, replica)
}

func (s *mixSetup) twoWords(r *rand.Rand) string {
	words := s.pools.words
	if len(words) == 0 {
		return "load test"
	}
	return words[r.IntN(len(words))] + " " + words[r.IntN(len(words))]
}

func (d *mixDrawer) searchQuery(r *rand.Rand, e *mixEntry) string {
	s := d.s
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
	shape = strings.TrimSuffix(strings.TrimSuffix(shape, "+broadened"), searchVectorsMark)
	if s.opt.searchProfile != nil {
		scope := "every"
		if shape == "meaning-scoped" || shape == "meaning-joined" {
			scope = "one"
		}
		if shape != "none" {
			repeats, arm := s.opt.searchProfile.Profile.Repeats, shape
			drawn := s.searches.repeat(r, repeats, scope, arm)
			if drawn == nil {
				fresh := (&searchSampler{input: s.opt.searchProfile, pools: s.pools.search, replaceMissing: s.opt.searchReplaceMissing}).draw(r, scope)
				fresh.KeywordsOnly = shape == "keyword"
				s.searches.keep(repeats, fresh, arm)
				drawn = &fresh
			}
			d.search = drawn
			return drawn.query(drawn.KeywordsOnly)
		}
	}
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
