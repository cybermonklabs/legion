package explore

import (
	"encoding/binary"
	"maps"
	"math/bits"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The model of main's conditional-read cache, written from main's source lines at 4c5c8219 and
// sharing no code with githubapp. Paths are relative to packages/envoy/internal/dispatch/.
//
// RunModel(s, false) is main: one least-recently-used cache under the bound. RunModel(s, true) is the
// design under review: the same cache, taking every answer and every operation as main's does, and
// beside it a map that also keeps each installation-scoped repository read's answer
// (designKeepsApart) under the same replace and drop rules and never evicts it. For such a key the
// map's entry is the held one, also after the cache evicted the key. The design is the "shadow map"
// the checks hold the code's validators to; it is computed from the schedule's events alone, never
// from the code under test.

// modelEntry is one kept answer: keptAnswer (githubapp/conditional.go:240-246) and its size. id
// stands for the identity of the entry's encoded bytes, which replay compares
// (githubapp/conditional.go:140): each Replace stores new bytes, so it takes a new id.
type modelEntry struct {
	id     int
	etag   string
	header http.Header
	body   []byte
	size   int64
}

func (e *modelEntry) clone() *modelEntry {
	c := *e
	c.header = http.Header{}
	for name, values := range e.header {
		c.header[name] = slices.Clone(values)
	}
	return &c
}

// modelLRU is bytelru.Cache (bytelru/bytelru.go:16-137): Get moves a held key to the front
// (30-39); Replace drops a held key whose size passes the limit and stores nothing (62-73),
// updates a held key and moves it to the front (74-78), or pushes a new key to the front (79-81),
// then evicts from the back past the limit (83, 111-116); Delete drops one key (86-93).
type modelLRU struct {
	limit, held int64
	order       []string // front first
	entries     map[string]*modelEntry
	evicted     bool
}

func (c *modelLRU) get(key string) *modelEntry {
	e, found := c.entries[key]
	if !found {
		return nil
	}
	c.toFront(key)
	return e
}

func (c *modelLRU) toFront(key string) {
	i := slices.Index(c.order, key)
	c.order = slices.Insert(slices.Delete(c.order, i, i+1), 0, key)
}

func (c *modelLRU) replace(key string, e *modelEntry) {
	held, found := c.entries[key]
	switch {
	case e.size > c.limit:
		if found {
			c.remove(key)
			c.evicted = true
		}
		return
	case found:
		c.held += e.size - held.size
		c.entries[key] = e
		c.toFront(key)
	default:
		c.entries[key] = e
		c.order = slices.Insert(c.order, 0, key)
		c.held += e.size
	}
	for c.held > c.limit {
		c.remove(c.order[len(c.order)-1])
		c.evicted = true
	}
}

func (c *modelLRU) remove(key string) {
	c.held -= c.entries[key].size
	delete(c.entries, key)
	i := slices.Index(c.order, key)
	c.order = slices.Delete(c.order, i, i+1)
}

// stores is where a key's answer is kept: the least-recently-used cache, and, in the design, also
// the repository map for the keys it keeps apart.
type stores struct {
	lru          *modelLRU
	repositories map[string]*modelEntry // nil: main, every key in lru
	ids          int
}

func (s *stores) apart(key string) bool {
	return s.repositories != nil && designKeepsApart(key)
}

// get is the cache's Get, which moves a held key to the front and answers while the cache holds
// the key; for a key the map keeps, the map answers once the cache evicted it (mapped).
func (s *stores) get(key string) (e *modelEntry, mapped bool) {
	e = s.lru.get(key)
	if e == nil && s.apart(key) {
		e = s.repositories[key]
		mapped = e != nil
	}
	return e, mapped
}

// putLRU stores e in the cache alone, as a new entry; putMap stores e in the map alone.
func (s *stores) putLRU(key string, e *modelEntry) {
	s.ids++
	e.id = s.ids
	s.lru.replace(key, e)
}

func (s *stores) putMap(key string, e *modelEntry) {
	s.ids++
	e.id = s.ids
	s.repositories[key] = e
}

func (s *stores) replace(key string, e *modelEntry) {
	s.ids++
	e.id = s.ids
	s.lru.replace(key, e)
	if s.apart(key) {
		s.repositories[key] = e
	}
}

func (s *stores) remove(key string) {
	if _, found := s.lru.entries[key]; found {
		s.lru.remove(key)
	}
	if s.apart(key) {
		delete(s.repositories, key)
	}
}

// designKeepsApart is the design's key set (the plan's section 3.2), stated from the plan and not
// from the code: an installation's scope, no query, and a path that is `/repos/{owner}/{repo}` or
// `/repositories/{digits}` (the fake's origin has no path prefix).
func designKeepsApart(key string) bool {
	scope, rest, _ := strings.Cut(key, "\x00")
	_, target, _ := strings.Cut(rest, "\x00")
	if !strings.HasPrefix(scope, "installation:") {
		return false
	}
	u, err := url.Parse(target)
	if err != nil || u.RawQuery != "" {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "repos":
		return parts[1] != "" && parts[2] != ""
	case len(parts) == 2 && parts[0] == "repositories":
		return parts[1] != "" && strings.Trim(parts[1], "0123456789") == ""
	}
	return false
}

// EntrySize is conditionalEntrySize (githubapp/conditional.go:95-97) of the answer
// encodeAnswer encodes (248-271): the capacity slices.Grow gives the encoded length, the key's
// length and 256 bytes.
func EntrySize(key, etag string, header http.Header, body []byte) int64 {
	n := 1 + stringSize(etag) + uvarintSize(len(header)) + len(body)
	for name, values := range header {
		n += stringSize(name) + uvarintSize(len(values))
		for _, value := range values {
			n += stringSize(value)
		}
	}
	return int64(cap(slices.Grow([]byte(nil), n))) + int64(len(key)) + 256
}

func stringSize(s string) int { return uvarintSize(len(s)) + len(s) }

// uvarintSize is githubapp/conditional.go:331-333; it equals len(binary.AppendUvarint(nil, n)).
func uvarintSize(n int) int {
	if n < 0 {
		return len(binary.AppendUvarint(nil, uint64(n)))
	}
	return (bits.Len64(uint64(n)|1) + 6) / 7
}

// etagMatchesHeld is githubapp/conditional.go:162-171.
func etagMatchesHeld(held, incoming string) bool {
	if held == "" || incoming == "" {
		return false
	}
	if opaque, weak := strings.CutPrefix(incoming, "W/"); weak {
		heldOpaque, _ := strings.CutPrefix(held, "W/")
		return opaque != "" && opaque == heldOpaque
	}
	return incoming == held
}

type modelActor struct {
	op          Op
	hop         int
	target      string
	accept      string
	scope       string
	key         string
	validator   string
	bypass      bool
	conditional bool
	held        *modelEntry
	mapped      bool // the map answered after the cache evicted the key (stores.get)
	mapHeldID   int  // the map's entry at the send, for the map's own identity check
	request     int
	pending     bool
}

type model struct {
	s       Schedule
	gh      *GitHub
	stores  *stores
	step    int
	vt      time.Duration
	actors  map[int]*modelActor
	run     Run
	evicted bool
}

// RunModel runs s on the model: main's cache, or with keepApart the design's.
func RunModel(s Schedule, keepApart bool) Run {
	m := &model{
		s: s, gh: NewGitHub(s.Config),
		stores: &stores{lru: &modelLRU{limit: s.Config.Limit, entries: map[string]*modelEntry{}}},
		actors: map[int]*modelActor{},
		run:    Run{Views: map[int]View{}, Returned: map[int]int{}, Evicted: -1},
	}
	if keepApart {
		m.stores.repositories = map[string]*modelEntry{}
	}
	for i, e := range s.Events {
		m.step = i
		switch e.Kind {
		case Start:
			if _, started := m.actors[e.Actor]; started {
				continue
			}
			a := &modelActor{op: e.Op, target: Base + e.Op.APIPath(), accept: e.Op.Accept(), scope: s.Config.ScopeOf(e.Op.Client, e.Op.Token)}
			// githubapp/conditional.go:62-64: a request that carries its own validator, is
			// Unconditional or has no scope bypasses the cache, on every hop.
			a.bypass = e.Op.Kind == OpOwnValidator || e.Op.Kind == OpUnconditional || a.scope == ""
			m.actors[e.Actor] = a
			m.send(e.Actor, a)
		case Release:
			m.release(e.Actor)
		case Advance:
			m.vt += e.D
		default:
			m.gh.Apply(e)
		}
		m.noteEviction()
	}
	// Harness.Finish: release the lowest held actor at a step of its own until none is held.
	for step := len(s.Events); ; step++ {
		m.step = step
		lowest := -1
		for actor, a := range m.actors {
			if a.pending && (lowest < 0 || actor < lowest) {
				lowest = actor
			}
		}
		if lowest < 0 {
			break
		}
		m.release(lowest)
		m.noteEviction()
	}
	m.run.Held = m.stores.lru.held
	m.run.RepositoryEntries = len(m.stores.repositories)
	return m.run
}

func (m *model) noteEviction() {
	if m.stores.lru.evicted && m.run.Evicted < 0 {
		m.run.Evicted = m.step
	}
}

// send is conditionalRoundTrip's send (githubapp/conditional.go:61-75): the key, and the held
// entry's ETag as the validator, where the cache is not bypassed. held (99-115) is a Get, which
// moves a held key to the front and touches no absent one.
func (m *model) send(actor int, a *modelActor) {
	a.key = a.scope + "\x00" + a.accept + "\x00" + a.target
	a.validator, a.conditional, a.held, a.mapped, a.mapHeldID = "", false, nil, false, 0
	if a.bypass {
		if a.op.Kind == OpOwnValidator {
			a.validator = a.op.ETag
		}
	} else if e, mapped := m.stores.get(a.key); e != nil {
		a.validator, a.conditional, a.held, a.mapped = e.etag, true, e.clone(), mapped
		if held := m.stores.repositories[a.key]; m.stores.apart(a.key) && held != nil {
			a.mapHeldID = held.id
		}
	}
	a.request = len(m.run.Requests)
	a.pending = true
	m.run.Requests = append(m.run.Requests, Request{
		Step: m.step, Released: -1, VT: m.vt, Actor: actor, Hop: a.hop, Credential: CredentialOf(a.op.Token),
		Method: http.MethodGet, URL: a.target, Accept: a.accept, Validator: a.validator,
		Key: a.key, Repository: designKeepsApart(a.key), Bypass: a.bypass,
	})
}

// release lands GitHub's answer to actor's held request (githubapp/conditional.go:75-89).
func (m *model) release(actor int) {
	a, found := m.actors[actor]
	if !found || !a.pending {
		return
	}
	a.pending = false
	answer := m.gh.Answer(a.target, a.accept, a.validator)
	request := &m.run.Requests[a.request]
	request.Status, request.ETag, request.Location, request.Released = answer.Status, answer.Header.Get("ETag"), answer.Header.Get("Location"), m.step
	switch location := answer.Header.Get("Location"); {
	case redirects(answer.Status) && location != "":
		// rest.go:623-630, 647-649: the REST client follows the redirect as a new request of the
		// same call, under its own key; the cache keeps nothing of the 301 (conditional.go:85-86).
		a.hop++
		a.target = location
		m.send(actor, a)
		return
	case a.bypass:
		m.finish(actor, m.direct(answer))
	case answer.Status == http.StatusNotModified && a.conditional:
		m.finish(actor, m.replay(a, answer))
	case answer.Status == http.StatusOK:
		m.finish(actor, m.keep(a, answer))
	default:
		m.finish(actor, m.direct(answer))
	}
}

func (m *model) finish(actor int, view View) {
	m.run.Views[actor] = view
	m.run.Returned[actor] = m.step
}

// direct is an answer the cache passes on as it came; a body past the read's limit fails the read
// (rest.go:688-706).
func (m *model) direct(answer Answer) View {
	if len(answer.Body) > ResponseLimit {
		return View{Err: "too-large"}
	}
	return View{Status: answer.Status, Header: answer.Header, Body: answer.Body}
}

// replay is githubapp/conditional.go:117-160: the held body with the 304's headers merged in; the
// 304's ETag persists where it matches the held one weakly; where the merge changed the headers or
// the ETag, the entry is replaced, but only while it is still the one the request was sent against
// (140: a Get, which moves the key to the front). A 304 never restores an entry that is gone.
func (m *model) replay(a *modelActor, answer Answer) View {
	held := a.held
	etag := answer.Header.Get("ETag")
	persist := etagMatchesHeld(held.etag, etag)
	changed := false
	for name, values := range answer.Header {
		if name == "Content-Length" {
			continue
		}
		if previous, exists := held.header[name]; !exists || !slices.Equal(previous, values) {
			held.header[name] = slices.Clone(values)
			changed = true
		}
	}
	if persist {
		changed = changed || held.etag != etag
		held.etag = etag
	}
	if persist && changed || a.mapped {
		entry := &modelEntry{etag: held.etag, header: maps.Clone(held.header), body: held.body}
		entry.size = EntrySize(a.key, entry.etag, entry.header, entry.body)
		switch {
		case a.mapped:
			// The design: the map answered after the cache evicted the key, so main sent no
			// validator and stored GitHub's 200 as a new entry; the cache stores this answer as a
			// new entry too, whatever the map holds now (githubapp/conditional.go, replay).
			m.stores.putLRU(a.key, entry)
		default:
			// Main's identity check, against the cache's own entry (a Get).
			if current := m.stores.lru.get(a.key); current != nil && current.id == held.id {
				m.stores.putLRU(a.key, entry)
			}
		}
		// The map's own identity check: it replaces only the entry the request was sent against
		// and never restores one a drop removed.
		if persist && changed && m.stores.apart(a.key) && a.mapHeldID != 0 {
			if current := m.stores.repositories[a.key]; current != nil && current.id == a.mapHeldID {
				m.stores.putMap(a.key, entry.clone())
			}
		}
	}
	return View{Status: http.StatusOK, Header: held.header, Body: held.body}
}

// keep is githubapp/conditional.go:173-213: a 200 with an ETag within the response limit replaces
// the entry; one with no ETag or past the limit drops it.
func (m *model) keep(a *modelActor, answer Answer) View {
	etag := answer.Header.Get("ETag")
	if etag == "" || len(answer.Body) > ResponseLimit {
		m.stores.remove(a.key)
		return m.direct(answer)
	}
	e := &modelEntry{etag: etag, header: answer.Header, body: answer.Body}
	e.size = EntrySize(a.key, etag, answer.Header, answer.Body)
	m.stores.replace(a.key, e)
	return View{Status: http.StatusOK, Header: answer.Header, Body: answer.Body}
}
