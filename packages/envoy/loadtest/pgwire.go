package main

import (
	"bytes"
	"encoding/binary"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sslRequestCode    = 80877103
	gssEncRequestCode = 80877104
	cancelRequestCode = 80877102
)

var roomWorkPattern = regexp.MustCompile(`(?i)\b(doc_updates|doc_checkpoints|doc_pending_authors|doc_settlements_pending)\b` +
	`|^\s*select\s+(pg_catalog\.)?pg_(advisory_lock|advisory_xact_lock|try_advisory_lock|try_advisory_xact_lock|advisory_unlock)\s*` +
	`\(\s*(pg_catalog\.)?hashtext\s*\(\s*\$[1-9][0-9]*(\s*::\s*pg_catalog\.text)?\s*\)\s*\)\s*;?\s*$`)

var versionInsertPattern = regexp.MustCompile(`(?i)\binsert\s+into\s+(public\.)?artifact_versions\b`)

type stmtClass uint8

const (
	classRoom stmtClass = 1 << iota
	classVersionInsert
)

func classifySQL(sql []byte) stmtClass {
	var c stmtClass
	if roomWorkPattern.Match(sql) {
		c |= classRoom
	}
	if versionInsertPattern.Match(sql) {
		c |= classVersionInsert
	}
	return c
}

const maxVersionInsertSamples = 1 << 14

type wireCounters struct {
	connections     atomic.Int64
	unparsed        atomic.Int64
	roundTrips      atomic.Int64
	roomRoundTrips  atomic.Int64
	flushRoundTrips atomic.Int64
	versionInserts  atomic.Int64
	versionInsertNs atomic.Int64

	mu     sync.Mutex
	recent []versionInsert
	next   int
}

type proxyStats struct {
	At                   time.Time       `json:"at"`
	Connections          int64           `json:"connections"`
	UnparsedConnections  int64           `json:"unparsed_connections"`
	RoundTrips           int64           `json:"round_trips"`
	RoomRoundTrips       int64           `json:"room_round_trips"`
	FlushRoundTrips      int64           `json:"flush_round_trips"`
	VersionInserts       int64           `json:"version_inserts"`
	VersionInsertNs      int64           `json:"version_insert_ns"`
	RecentVersionInserts []versionInsert `json:"recent_version_inserts"`
}

type versionInsert struct {
	At time.Time `json:"at"`
	Ns int64     `json:"ns"`
}

func (w *wireCounters) snapshot() proxyStats {
	s := proxyStats{
		At:                  time.Now(),
		Connections:         w.connections.Load(),
		UnparsedConnections: w.unparsed.Load(),
		RoundTrips:          w.roundTrips.Load(),
		RoomRoundTrips:      w.roomRoundTrips.Load(),
		FlushRoundTrips:     w.flushRoundTrips.Load(),
		VersionInserts:      w.versionInserts.Load(),
		VersionInsertNs:     w.versionInsertNs.Load(),
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s.RecentVersionInserts = make([]versionInsert, 0, len(w.recent))
	if len(w.recent) == maxVersionInsertSamples {
		s.RecentVersionInserts = append(s.RecentVersionInserts, w.recent[w.next:]...)
		s.RecentVersionInserts = append(s.RecentVersionInserts, w.recent[:w.next]...)
	} else {
		s.RecentVersionInserts = append(s.RecentVersionInserts, w.recent...)
	}
	return s
}

func (w *wireCounters) recordVersionInsert(at time.Time, d time.Duration) {
	w.versionInserts.Add(1)
	w.versionInsertNs.Add(int64(d))
	w.mu.Lock()
	defer w.mu.Unlock()
	v := versionInsert{At: at, Ns: int64(d)}
	if len(w.recent) < maxVersionInsertSamples {
		w.recent = append(w.recent, v)
		return
	}
	w.recent[w.next] = v
	w.next = (w.next + 1) % maxVersionInsertSamples
}

type wireConn struct {
	counters *wireCounters
	lost     atomic.Bool

	mu       sync.Mutex
	awaiting []awaitingReady
	ready    []time.Time

	front frontendParser
	back  backendParser
}

type awaitingReady struct {
	at     time.Time
	insert bool
}

func newWireConn(counters *wireCounters) *wireConn {
	counters.connections.Add(1)
	return &wireConn{counters: counters, front: frontendParser{stmts: map[string]stmtClass{}}}
}

func (c *wireConn) lose() {
	if c.lost.CompareAndSwap(false, true) {
		c.counters.unparsed.Add(1)
	}
}

func (c *wireConn) frontend(data []byte, at time.Time) {
	if c.lost.Load() {
		return
	}
	if !c.front.feed(c, data, at) {
		c.lose()
	}
}

func (c *wireConn) backend(data []byte, at time.Time) {
	if c.lost.Load() {
		return
	}
	if !c.back.feed(c, data, at) {
		c.lose()
	}
}

func (c *wireConn) roundTrip(cls stmtClass, flush bool) {
	if c.lost.Load() {
		return
	}
	c.counters.roundTrips.Add(1)
	if cls&classRoom != 0 {
		c.counters.roomRoundTrips.Add(1)
	}
	if flush {
		c.counters.flushRoundTrips.Add(1)
	}
}

func (c *wireConn) awaitReady(a awaitingReady) {
	c.mu.Lock()
	c.awaiting = append(c.awaiting, a)
	c.pairLocked()
	c.mu.Unlock()
}

func (c *wireConn) readyForQuery(at time.Time) {
	c.mu.Lock()
	c.ready = append(c.ready, at)
	c.pairLocked()
	c.mu.Unlock()
}

func (c *wireConn) pairLocked() {
	for len(c.awaiting) > 0 && len(c.ready) > 0 {
		a, at := c.awaiting[0], c.ready[0]
		c.awaiting, c.ready = c.awaiting[1:], c.ready[1:]
		if a.insert && !c.lost.Load() {
			c.counters.recordVersionInsert(at, max(at.Sub(a.at), 0))
		}
	}
}

type frameReader struct {
	buf  []byte
	skip int
}

func (f *frameReader) frames(data []byte, want func(byte) bool, enough func(typ byte, partial []byte) bool, each func(typ byte, body []byte) bool) bool {
	if f.skip > 0 {
		n := min(f.skip, len(data))
		f.skip -= n
		data = data[n:]
	}
	owned := false
	if len(f.buf) > 0 && len(data) > 0 {
		data, owned = append(f.buf, data...), true
	} else if len(f.buf) > 0 {
		data, owned = f.buf, true
	}
	f.buf = nil
	for len(data) >= 5 {
		typ := data[0]
		n := int(binary.BigEndian.Uint32(data[1:5]))
		if n < 4 {
			return false
		}
		if !want(typ) {
			if !each(typ, nil) {
				return false
			}
			if 1+n > len(data) {
				f.skip = 1 + n - len(data)
				return true
			}
			data = data[1+n:]
			continue
		}
		if 1+n > len(data) {
			if !enough(typ, data[5:]) {
				break
			}
			if !each(typ, data[5:]) {
				return false
			}
			f.skip = 1 + n - len(data)
			return true
		}
		if !each(typ, data[5:1+n]) {
			return false
		}
		data = data[1+n:]
	}
	switch {
	case len(data) == 0:
	case owned:
		f.buf = data
	default:
		f.buf = data[:len(data):len(data)]
	}
	return true
}

type frontendParser struct {
	frames    frameReader
	started   bool
	cancel    bool
	stmts     map[string]stmtClass
	seg       stmtClass
	pending   bool
	sinceSync stmtClass
}

func (p *frontendParser) feed(c *wireConn, data []byte, at time.Time) bool {
	if p.cancel {
		return true
	}
	if !p.started {
		data = append(p.frames.buf, data...)
		p.frames.buf = nil
		for !p.started {
			if len(data) < 8 {
				p.frames.buf = append([]byte(nil), data...)
				return true
			}
			n := int(binary.BigEndian.Uint32(data[0:4]))
			if n < 8 || n > 1<<16 {
				return false
			}
			if len(data) < n {
				p.frames.buf = append([]byte(nil), data...)
				return true
			}
			switch code := binary.BigEndian.Uint32(data[4:8]); {
			case code == sslRequestCode || code == gssEncRequestCode:
			case code == cancelRequestCode:
				p.cancel = true
				return true
			case code>>16 == 3:
				p.started = true
				c.awaitReady(awaitingReady{at: at})
			default:
				return false
			}
			data = data[n:]
		}
	}
	return p.frames.frames(data, frontendWants, frontendEnough, func(typ byte, body []byte) bool {
		return p.message(c, typ, body, at)
	})
}

func frontendWants(typ byte) bool { return typ == 'P' || typ == 'B' || typ == 'Q' }

func frontendEnough(typ byte, partial []byte) bool {
	return typ == 'B' && bytes.Count(partial, []byte{0}) >= 2
}

func (p *frontendParser) message(c *wireConn, typ byte, body []byte, at time.Time) bool {
	switch typ {
	case 'P':
		name, rest, ok := cstring(body)
		if !ok {
			return false
		}
		sql, _, ok := cstring(rest)
		if !ok {
			return false
		}
		cls := classifySQL(sql)
		p.stmts[string(name)] = cls
		p.add(cls &^ classVersionInsert)
	case 'B':
		_, rest, ok := cstring(body)
		if !ok {
			return false
		}
		name, _, ok := cstring(rest)
		if !ok {
			return false
		}
		p.add(p.stmts[string(name)])
	case 'D', 'E', 'C':
		p.pending = true
	case 'H':
		if p.pending {
			c.roundTrip(p.seg, true)
			p.seg, p.pending = 0, false
		}
	case 'S':
		c.roundTrip(p.seg, false)
		c.awaitReady(awaitingReady{at: at, insert: p.sinceSync&classVersionInsert != 0})
		p.seg, p.pending, p.sinceSync = 0, false, 0
	case 'Q':
		sql, _, ok := cstring(body)
		if !ok {
			return false
		}
		cls := classifySQL(sql)
		c.roundTrip(cls|p.seg, false)
		c.awaitReady(awaitingReady{at: at, insert: cls&classVersionInsert != 0})
		p.seg, p.pending, p.sinceSync = 0, false, 0
	case 'F':
		c.roundTrip(0, false)
		c.awaitReady(awaitingReady{at: at})
	}
	return true
}

func (p *frontendParser) add(cls stmtClass) {
	p.seg |= cls
	p.sinceSync |= cls
	p.pending = true
}

func cstring(b []byte) ([]byte, []byte, bool) {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return b[:i], b[i+1:], true
	}
	return nil, nil, false
}

type backendParser struct {
	frames frameReader
	typed  bool
}

func (p *backendParser) feed(c *wireConn, data []byte, at time.Time) bool {
	for !p.typed && len(data) > 0 {
		switch data[0] {
		case 'N':
			data = data[1:]
		case 'S', 'G':
			return false
		default:
			p.typed = true
		}
	}
	return p.frames.frames(data, func(byte) bool { return false }, nil, func(typ byte, _ []byte) bool {
		if typ == 'Z' {
			c.readyForQuery(at)
		}
		return true
	})
}

type wireTap struct {
	ch   chan wireChunk
	conn *wireConn
}

type wireChunk struct {
	data []byte
	at   time.Time
}

func newWireTap(conn *wireConn, parse func([]byte, time.Time)) *wireTap {
	t := &wireTap{ch: make(chan wireChunk, 4096), conn: conn}
	go func() {
		for c := range t.ch {
			parse(c.data, c.at)
		}
	}()
	return t
}

func (t *wireTap) send(data []byte, at time.Time) {
	if t == nil || t.conn.lost.Load() {
		return
	}
	select {
	case t.ch <- wireChunk{data: data, at: at}:
	default:
		t.conn.lose()
	}
}

func (t *wireTap) close() {
	if t != nil {
		close(t.ch)
	}
}
