package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const editorMarkerEvery = 50

func editorMarker(n int64) string { return fmt.Sprintf("lge%012dx", n) }

const proofFragment = "prosemirror"

const (
	hocuspocusSync       = 0
	hocuspocusAuth       = 2
	hocuspocusSyncStatus = 8

	hocuspocusAuthToken            = 0
	hocuspocusAuthPermissionDenied = 1
	hocuspocusAuthAuthenticated    = 2
)

const editorReconnectDelay = time.Second

func hocuspocusFrame(document string, tag uint64, payload []byte) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(document)
		e.WriteVarUint(tag)
		e.WriteRaw(payload)
	})
}

type editorConfig struct {
	editors int
	rate    float64
	docs    int
}

type editorDoc struct {
	key, artifactID string
	editors         int
	anyParagraph    bool

	mu      sync.Mutex
	members []*editorConn
}

type editorStats struct {
	mu              sync.Mutex
	sent            int
	acked           int
	refused         int
	notSent         map[string]int
	connects        int
	readOnly        int
	denied          int
	connectFailures map[string]int
	closes          map[string]int
	relayMs         []float64
	markers         int
}

func newEditorStats() *editorStats {
	return &editorStats{notSent: map[string]int{}, connectFailures: map[string]int{}, closes: map[string]int{}}
}

func (s *editorStats) add(f func(*editorStats)) {
	s.mu.Lock()
	f(s)
	s.mu.Unlock()
}

func (s *editorStats) recordDialFailure(err error) {
	reason := "dial"
	var ce *connectError
	if errors.As(err, &ce) {
		reason = ce.reason
	}
	s.add(func(st *editorStats) { st.connectFailures[reason]++ })
}

func (s *editorStats) recordSend(err error, marked bool) {
	s.add(func(st *editorStats) {
		switch {
		case errors.Is(err, errNoParagraph):
			st.notSent["no paragraph"]++
		case err != nil:
			st.notSent["write failed"]++
		default:
			st.sent++
			if marked {
				st.markers++
			}
		}
	})
}

type editorConn struct {
	doc     *editorDoc
	stats   *editorStats
	ws      *gws.Conn
	ydoc    *crdt.Doc
	client  crdt.ClientID
	process string
	ended   chan struct{}

	writes sync.Mutex
	ackMu  sync.Mutex
	acks   []ackWait

	synced   atomic.Bool
	closing  atomic.Bool
	readOnly atomic.Bool

	sent    []sentUpdate
	cursors map[*editorConn]int
}

type ackWait struct {
	update   bool
	inWindow bool
}

type sentUpdate struct {
	clock    uint64
	at       time.Time
	inWindow bool
}

type connectError struct {
	reason string
	err    error
}

func (e *connectError) Error() string { return e.reason + ": " + e.err.Error() }

func dialEditor(ctx context.Context, url, login, token string, d *editorDoc, st *editorStats) (*editorConn, error) {
	header, err := personHeader(ctx, url, login)
	if err != nil {
		return nil, &connectError{reason: "sign-in", err: err}
	}
	dialer := gws.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, resp, err := dialer.DialContext(ctx, url, header)
	if err != nil {
		reason := "dial"
		if resp != nil {
			reason = "http " + strconv.Itoa(resp.StatusCode)
		}
		return nil, &connectError{reason: reason, err: err}
	}
	ydoc := crdt.New()
	c := &editorConn{doc: d, stats: st, ws: ws, ydoc: ydoc, client: ydoc.ClientID(), process: resp.Header.Get("X-Dispatch-Process"), ended: make(chan struct{}), cursors: map[*editorConn]int{}}
	go c.read()
	auth := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(hocuspocusAuthToken)
		e.WriteVarString(token)
	})
	if err := c.write(hocuspocusAuth, auth, nil); err != nil {
		c.close()
		return nil, &connectError{reason: "dial", err: err}
	}
	if err := c.write(hocuspocusSync, ygsync.EncodeSyncStep1(ydoc), nil); err != nil {
		c.close()
		return nil, &connectError{reason: "dial", err: err}
	}
	return c, nil
}

func (c *editorConn) write(tag uint64, payload []byte, ack *ackWait) error {
	frame := hocuspocusFrame(c.doc.artifactID, tag, payload)
	c.writes.Lock()
	defer c.writes.Unlock()
	if ack != nil {
		c.ackMu.Lock()
		c.acks = append(c.acks, *ack)
		c.ackMu.Unlock()
	}
	_ = c.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.ws.WriteMessage(gws.BinaryMessage, frame)
}

func (c *editorConn) close() {
	c.closing.Store(true)
	_ = c.ws.Close()
	<-c.ended
}

func (c *editorConn) read() {
	defer close(c.ended)
	defer c.leave()
	for {
		_, message, err := c.ws.ReadMessage()
		if err != nil {
			if !c.closing.Load() {
				reason := "read error"
				var ce *gws.CloseError
				if errors.As(err, &ce) {
					reason = strconv.Itoa(ce.Code)
				}
				c.stats.add(func(s *editorStats) { s.closes[reason]++ })
			}
			return
		}
		if err := c.handle(message, time.Now()); err != nil {
			if !c.closing.Load() {
				c.stats.add(func(s *editorStats) { s.closes["unreadable frame"]++ })
			}
			c.closing.Store(true)
			_ = c.ws.Close()
			return
		}
	}
}

func (c *editorConn) handle(message []byte, at time.Time) error {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return err
	}
	tag, err := decoder.ReadVarUint()
	if err != nil {
		return err
	}
	switch tag {
	case hocuspocusSync:
		payload := decoder.RemainingBytes()
		kind, _, err := ygsync.ReadSyncMessage(payload)
		if err != nil {
			return err
		}
		reply, err := ygsync.ApplySyncMessage(c.ydoc, payload, c)
		if err != nil {
			return err
		}
		switch kind {
		case ygsync.MsgSyncStep1:
			if reply != nil {
				_ = c.write(hocuspocusSync, reply, &ackWait{})
			}
		case ygsync.MsgSyncStep2:
			if !c.synced.Load() {
				c.join()
				c.synced.Store(true)
			}
			c.received(at)
		case ygsync.MsgUpdate:
			c.received(at)
		}
	case hocuspocusAuth:
		sub, err := decoder.ReadVarUint()
		if err != nil {
			return err
		}
		switch sub {
		case hocuspocusAuthPermissionDenied:
			c.stats.add(func(s *editorStats) { s.denied++ })
		case hocuspocusAuthAuthenticated:
			if scope, _ := decoder.ReadVarString(); scope == "readonly" && !c.readOnly.Swap(true) {
				c.stats.add(func(s *editorStats) { s.readOnly++ })
			}
		}
	case hocuspocusSyncStatus:
		applied, err := decoder.ReadVarUint()
		if err != nil {
			return err
		}
		c.ackMu.Lock()
		var w ackWait
		if len(c.acks) > 0 {
			w, c.acks = c.acks[0], c.acks[1:]
		}
		c.ackMu.Unlock()
		if w.update && w.inWindow {
			c.stats.add(func(s *editorStats) {
				if applied == 1 {
					s.acked++
				} else {
					s.refused++
				}
			})
		}
	}
	return nil
}

func (c *editorConn) join() {
	d := c.doc
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.members {
		m.cursors[c] = 0
		c.cursors[m] = len(m.sent)
	}
	d.members = append(d.members, c)
}

func (c *editorConn) leave() {
	d := c.doc
	d.mu.Lock()
	defer d.mu.Unlock()
	d.members = slices.DeleteFunc(d.members, func(m *editorConn) bool { return m == c })
	for _, m := range d.members {
		delete(m.cursors, c)
	}
}

func (c *editorConn) received(at time.Time) {
	sv := c.ydoc.StateVector()
	var latencies []float64
	c.doc.mu.Lock()
	for sender, next := range c.cursors {
		clock := sv.Clock(sender.client)
		for next < len(sender.sent) && sender.sent[next].clock <= clock {
			if u := sender.sent[next]; u.inWindow {
				latencies = append(latencies, float64(at.Sub(u.at))/1e6)
			}
			next++
		}
		c.cursors[sender] = next
	}
	c.doc.mu.Unlock()
	if len(latencies) > 0 {
		c.stats.add(func(s *editorStats) { s.relayMs = append(s.relayMs, latencies...) })
	}
}

var errNoParagraph = errors.New("no paragraph to edit")

func (c *editorConn) send(r *rand.Rand, text string, inWindow bool, beforeSend func(at time.Time)) error {
	update := editParagraph(c.ydoc, r, text, c.doc.anyParagraph)
	if update == nil {
		return errNoParagraph
	}
	clock := c.ydoc.StateVector().Clock(c.client)
	at := time.Now()
	c.doc.mu.Lock()
	c.sent = append(c.sent, sentUpdate{clock: clock, at: at, inWindow: inWindow})
	c.doc.mu.Unlock()
	if beforeSend != nil {
		beforeSend(at)
	}
	return c.write(hocuspocusSync, ygsync.EncodeUpdate(update), &ackWait{update: true, inWindow: inWindow})
}

type editOrigin struct{ _ byte }

func editParagraph(doc *crdt.Doc, r *rand.Rand, text string, anyParagraph bool) []byte {
	fragment := doc.GetXmlFragment(proofFragment)
	origin := &editOrigin{}
	var update []byte
	unsubscribe := doc.OnUpdate(func(encoded []byte, updateOrigin any) {
		if updateOrigin == origin {
			update = append([]byte(nil), encoded...)
		}
	})
	defer unsubscribe()
	doc.Transact(func(txn *crdt.Transaction) {
		blocks := fragment.Children()
		var runs []*crdt.YXmlText
		skipFirst, minRun := !anyParagraph, 2
		if anyParagraph {
			minRun = 1
		}
		for _, child := range blocks {
			paragraph, ok := child.(*crdt.YXmlElement)
			if !ok || paragraph.NodeName != "paragraph" {
				continue
			}
			if skipFirst {
				skipFirst = false
				continue
			}
			children := paragraph.Children()
			if len(children) != 1 {
				continue
			}
			if run, ok := children[0].(*crdt.YXmlText); ok && run.Len() >= minRun {
				runs = append(runs, run)
			}
		}
		if len(runs) > 0 {
			run := runs[r.IntN(len(runs))]
			at := 0
			if anyParagraph {
				at = 1 + r.IntN(run.Len())
			} else {
				at = 1 + r.IntN(run.Len()-1)
			}
			run.Insert(txn, at, text, nil)
			return
		}
		if anyParagraph {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, len(blocks), paragraph)
			run := crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, strings.TrimSpace(text), nil)
		}
	}, origin)
	return update
}

type editorWorkload struct {
	cfg       editorConfig
	docs      []*editorDoc
	stats     *editorStats
	probe     *durableProbe
	probeErr  error
	markers   atomic.Int64
	schedules sync.WaitGroup
	all       sync.WaitGroup
}

func (st *step) startEditors(ctx context.Context) *editorWorkload {
	cfg := st.cfg.editors
	if cfg.editors == 0 {
		return nil
	}
	lg := st.lg
	w := &editorWorkload{cfg: cfg, stats: newEditorStats()}
	ids := make([]string, cfg.docs)
	for i := range cfg.docs {
		is := st.sf.Issues[i]
		w.docs = append(w.docs, &editorDoc{key: is.Key, artifactID: is.ArtifactID})
		ids[i] = is.ArtifactID
	}
	for i := range cfg.editors {
		w.docs[i%cfg.docs].editors++
	}
	w.probe, w.probeErr = newDurableProbe(ctx, st.cfg.ep.pg, ids)
	if w.probeErr != nil {
		lg.Printf("editors: durable probe: %v; durable latency is not measured", w.probeErr)
	} else {
		w.all.Go(func() { w.probe.loop(ctx) })
	}
	base := "ws" + strings.TrimPrefix(st.cfg.ep.dispatch, "http")
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	lg.Printf("editors: %d on %d documents at %g updates/s each, schema_version %s", cfg.editors, cfg.docs, cfg.rate, schema)
	for i := range cfg.editors {
		d := w.docs[i%cfg.docs]
		url := base + "/ws/doc/" + d.artifactID + "?schema_version=" + schema
		login := fmt.Sprintf("person-%d", i)
		var current atomic.Pointer[editorConn]
		w.all.Go(func() {
			for ctx.Err() == nil {
				c, err := dialEditor(ctx, url, login, schema, d, w.stats)
				if err != nil {
					if ctx.Err() == nil {
						w.stats.recordDialFailure(err)
					}
					sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
					continue
				}
				w.stats.add(func(s *editorStats) { s.connects++ })
				current.Store(c)
				select {
				case <-c.ended:
				case <-ctx.Done():
					c.close()
				}
				current.Store(nil)
				sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
			}
		})
		w.schedules.Add(1)
		w.all.Go(func() {
			defer w.schedules.Done()
			positions := rand.New(rand.NewPCG(st.cfg.rngSeed, instanceStream(editorPositionStreams, i)))
			updates := 0
			st.planEditor(i, func(next time.Time, in bool, word string) bool {
				if !sleepUntil(ctx, next) {
					return false
				}
				c := current.Load()
				if c == nil || !c.synced.Load() {
					if in {
						w.stats.add(func(s *editorStats) { s.notSent["disconnected"]++ })
					}
					return true
				}
				updates++
				text, marker := " "+word, ""
				if updates%editorMarkerEvery == 0 {
					marker = editorMarker(w.markers.Add(1))
					text = " " + marker
				}
				err := c.send(positions, text, in, func(at time.Time) {
					if marker != "" && w.probe != nil {
						w.probe.add(d.artifactID, marker, at, in)
					}
				})
				if in {
					w.stats.recordSend(err, marker != "")
				}
				return true
			})
		})
	}
	return w
}

func (st *step) planEditor(i int, fn func(at time.Time, in bool, word string) bool) {
	typing := []rateSegment{{from: st.start, rate: st.cfg.editors.rate}}
	openLoopPlan(st.cfg.rngSeed, instanceStream(editorUpdateStreams, i), typing, st.winStart, st.winEnd, func(r *rand.Rand, at time.Time, in bool) bool {
		return fn(at, in, words[r.IntN(len(words))])
	})
}

type editorsSummary struct {
	Editors             int            `json:"editors"`
	RatePerEditor       float64        `json:"rate_per_editor"`
	Docs                int            `json:"docs"`
	SingleEditorDocs    []string       `json:"single_editor_docs"`
	TargetPerS          float64        `json:"target_per_s"`
	Sent                int            `json:"sent"`
	SentPerS            float64        `json:"sent_per_s"`
	Acknowledged        int            `json:"acknowledged"`
	Refused             int            `json:"refused"`
	NotSent             map[string]int `json:"not_sent"`
	Connects            int            `json:"connects"`
	ConnectFailures     map[string]int `json:"connect_failures"`
	ReadOnlyConnections int            `json:"readonly_connections"`
	AuthDenied          int            `json:"auth_denied"`
	Closes              map[string]int `json:"closes"`
	RelayMs             stat           `json:"relay_ms"`
	Markers             int            `json:"markers"`
	MarkersFound        int            `json:"markers_found"`
	DurableMs           stat           `json:"durable_ms"`
	DurableNote         string         `json:"durable_note,omitempty"`
}

func (w *editorWorkload) summary(durationS float64) *editorsSummary {
	s := w.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &editorsSummary{
		Editors: w.cfg.editors, RatePerEditor: w.cfg.rate, Docs: w.cfg.docs, SingleEditorDocs: []string{},
		TargetPerS: float64(w.cfg.editors) * w.cfg.rate, Sent: s.sent, Acknowledged: s.acked, Refused: s.refused,
		NotSent: s.notSent, Connects: s.connects, ConnectFailures: s.connectFailures, ReadOnlyConnections: s.readOnly,
		AuthDenied: s.denied, Closes: s.closes, RelayMs: mkStat(s.relayMs), Markers: s.markers,
	}
	if durationS > 0 {
		out.SentPerS = float64(s.sent) / durationS
	}
	for _, d := range w.docs {
		if d.editors == 1 {
			out.SingleEditorDocs = append(out.SingleEditorDocs, d.key)
		}
	}
	if w.probe == nil {
		out.DurableNote = fmt.Sprintf("not measured: %v", w.probeErr)
		return out
	}
	found := w.probe.foundMs()
	out.MarkersFound = len(found)
	out.DurableMs = mkStat(found)
	return out
}

func (w *editorWorkload) waitSchedules() { w.schedules.Wait() }

func (w *editorWorkload) wait() { w.all.Wait() }

const durableProbeQuery = `select version from doc_updates where artifact_id = $1::text::uuid and version > $2 and position($3 in update) > 0`

const (
	durableProbeInterval = 10 * time.Millisecond
	durableGiveUp        = 60 * time.Second
)

type durableProbe struct {
	conn *pgx.Conn

	mu      sync.Mutex
	floors  map[string]int64
	pending []pendingMarker
	found   []float64
}

type pendingMarker struct {
	doc      string
	marker   []byte
	sent     time.Time
	inWindow bool
	floor    int64
}

func newDurableProbe(ctx context.Context, url string, docs []string) (*durableProbe, error) {
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := connectAs(connectCtx, url, "loadgen-durable-probe")
	if err != nil {
		return nil, err
	}
	p := &durableProbe{conn: conn, floors: map[string]int64{}}
	rows, err := conn.Query(connectCtx, `select artifact_id::text, max(version) from doc_updates where artifact_id = any($1::text[]::uuid[]) group by artifact_id`, docs)
	if err != nil {
		conn.Close(context.Background())
		return nil, err
	}
	for rows.Next() {
		var doc string
		var version int64
		if err := rows.Scan(&doc, &version); err != nil {
			rows.Close()
			conn.Close(context.Background())
			return nil, err
		}
		p.floors[doc] = version
	}
	if err := rows.Err(); err != nil {
		conn.Close(context.Background())
		return nil, err
	}
	return p, nil
}

func (p *durableProbe) add(doc, marker string, sent time.Time, inWindow bool) {
	p.mu.Lock()
	p.pending = append(p.pending, pendingMarker{doc: doc, marker: []byte(marker), sent: sent, inWindow: inWindow, floor: p.floors[doc]})
	p.mu.Unlock()
}

func (p *durableProbe) loop(ctx context.Context) {
	defer p.conn.Close(context.Background())
	t := time.NewTicker(durableProbeInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		p.mu.Lock()
		look := slices.Clone(p.pending)
		p.mu.Unlock()
		if len(look) == 0 {
			continue
		}
		batch := &pgx.Batch{}
		for _, m := range look {
			batch.Queue(durableProbeQuery, m.doc, m.floor, m.marker)
		}
		results := p.conn.SendBatch(ctx, batch)
		versions := make([]int64, len(look))
		for i := range look {
			if err := results.QueryRow().Scan(&versions[i]); err != nil {
				versions[i] = -1
			}
		}
		_ = results.Close()
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		p.mu.Lock()
		kept := p.pending[:0]
		for i, m := range p.pending {
			if i < len(look) && versions[i] >= 0 {
				if m.inWindow {
					p.found = append(p.found, float64(now.Sub(m.sent))/1e6)
				}
				p.floors[m.doc] = max(p.floors[m.doc], versions[i])
				continue
			}
			if now.Sub(m.sent) > durableGiveUp {
				continue
			}
			kept = append(kept, m)
		}
		p.pending = kept
		p.mu.Unlock()
	}
}

func (p *durableProbe) foundMs() []float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.found)
}
