package main

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const editorMarkerEvery = 50

func editorMarker(n int64) string { return fmt.Sprintf("lge%012dx", n) }

const proofFragment = "prosemirror"

const (
	hocuspocusSync       = 0
	hocuspocusAwareness  = 1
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
	atEnd           bool
	answered        func(marker int64, applied bool)
	awarenessEvery  time.Duration

	mu      sync.Mutex
	members []*editorConn
	markers []*markerTrack
}

type editorStats struct {
	mu                sync.Mutex
	sent              int
	acked             int
	refused           int
	awarenessSent     int
	awarenessReceived int
	notSent           map[string]int
	connects          int
	readOnly          int
	denied            int
	connectFailures   map[string]int
	closes            map[string]int
	relayMs           []float64
	markers           int
	markerRelayMs     map[int64][]float64
	receipts          *phaseReceiptCollector
}

func newEditorStats() *editorStats {
	return &editorStats{notSent: map[string]int{}, connectFailures: map[string]int{}, closes: map[string]int{}, markerRelayMs: map[int64][]float64{}}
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
	writer  string
	ended   chan struct{}

	writes sync.Mutex
	ackMu  sync.Mutex
	acks   []ackWait

	awarenessMu    sync.Mutex
	awarenessClock uint64
	awarenessEdit  uint64

	synced   atomic.Bool
	closing  atomic.Bool
	readOnly atomic.Bool
	refused  atomic.Bool

	sent       []sentUpdate
	cursors    map[*editorConn]int
	uncleanEnd bool
	closeCode  int
}

type ackWait struct {
	update   bool
	inWindow bool
	marker   int64
	receipt  uint64
}

type sentUpdate struct {
	clock    uint64
	at       time.Time
	inWindow bool
	marker   int64
	track    *markerTrack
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
	c := &editorConn{doc: d, stats: st, ws: ws, ydoc: ydoc, client: ydoc.ClientID(), process: resp.Header.Get("X-Dispatch-Process"),
		ended: make(chan struct{}), cursors: map[*editorConn]int{}}
	if st.receipts != nil {
		c.writer = "editor:" + login + ":" + d.artifactID
	}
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
	_ = c.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if ack != nil {
		if c.stats.receipts != nil {
			ack.receipt = c.stats.receipts.begin(c.writer, "websocket", c.process, c.doc.artifactID, time.Now())
		}
		c.ackMu.Lock()
		c.acks = append(c.acks, *ack)
		c.ackMu.Unlock()
	}
	err := c.ws.WriteMessage(gws.BinaryMessage, frame)
	if ack != nil && ack.receipt != 0 {
		c.stats.receipts.finish(ack.receipt, time.Now(), err)
	}
	return err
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
					c.closeCode = ce.Code
				}
				c.uncleanEnd = ce == nil || ce.Code == gws.CloseAbnormalClosure
				c.stats.add(func(s *editorStats) { s.closes[reason]++ })
			}
			return
		}
		if err := c.handle(message, time.Now()); err != nil {
			if !c.closing.Load() {
				c.stats.add(func(s *editorStats) { s.closes["unreadable frame"]++ })
			}
			c.uncleanEnd = true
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
				if c.doc.awarenessEvery > 0 {
					_ = c.sendAwareness(false)
					go c.renewAwareness()
				}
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
	case hocuspocusAwareness:
		if _, err := decoder.ReadVarBytes(); err != nil {
			return err
		}
		c.stats.add(func(s *editorStats) { s.awarenessReceived++ })
	case hocuspocusSyncStatus:
		applied, err := decoder.ReadVarUint()
		if err != nil {
			return err
		}
		if applied > 1 {
			return fmt.Errorf("invalid sync status %d", applied)
		}
		c.ackMu.Lock()
		var w ackWait
		if len(c.acks) > 0 {
			w = c.acks[0]
		}
		if w.receipt != 0 {
			c.stats.receipts.received(w.receipt, at)
		}
		if w.update && w.inWindow {
			c.stats.add(func(s *editorStats) {
				if applied == 1 {
					s.acked++
				} else {
					s.refused++
				}
			})
		}
		if w.update && applied != 1 {
			c.refused.Store(true)
		}
		if w.marker != 0 && c.doc.answered != nil {
			c.doc.answered(w.marker, applied == 1)
		}
		if len(c.acks) > 0 {
			c.acks = c.acks[1:]
		}
		c.ackMu.Unlock()
	}
	return nil
}

func (c *editorConn) awaitsAnswer() bool {
	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	return slices.ContainsFunc(c.acks, func(w ackWait) bool { return w.update })
}

func (c *editorConn) over() bool {
	select {
	case <-c.ended:
		return true
	default:
		return false
	}
}

func (c *editorConn) sendAwareness(edited bool) error {
	c.awarenessMu.Lock()
	defer c.awarenessMu.Unlock()
	if edited {
		c.awarenessEdit++
	}
	c.awarenessClock++
	state, err := json.Marshal(map[string]any{
		"user":   map[string]any{"name": strconv.FormatUint(uint64(c.client), 10)},
		"cursor": map[string]any{"edit": c.awarenessEdit},
	})
	if err != nil {
		return err
	}
	update := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarUint(uint64(c.client))
		e.WriteVarUint(c.awarenessClock)
		e.WriteVarString(string(state))
	})
	payload := encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarBytes(update) })
	if err := c.write(hocuspocusAwareness, payload, nil); err != nil {
		return err
	}
	c.stats.add(func(s *editorStats) { s.awarenessSent++ })
	return nil
}

func (c *editorConn) renewAwareness() {
	tick := time.NewTicker(c.doc.awarenessEvery)
	defer tick.Stop()
	for {
		select {
		case <-c.ended:
			return
		case <-tick.C:
			if err := c.sendAwareness(false); err != nil {
				_ = c.ws.Close()
				return
			}
		}
	}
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
	if !c.uncleanEnd {
		return
	}
	for sender, next := range c.cursors {
		for _, u := range sender.sent[next:] {
			if u.track != nil {
				u.track.missing++
			}
		}
	}
}

func (c *editorConn) received(at time.Time) {
	sv := c.ydoc.StateVector()
	var latencies []float64
	type markerReceipt struct {
		marker int64
		ms     float64
	}
	var markers []markerReceipt
	c.doc.mu.Lock()
	for sender, next := range c.cursors {
		clock := sv.Clock(sender.client)
		for next < len(sender.sent) && sender.sent[next].clock <= clock {
			if u := sender.sent[next]; u.inWindow {
				ms := float64(at.Sub(u.at)) / 1e6
				latencies = append(latencies, ms)
				if u.marker != 0 {
					markers = append(markers, markerReceipt{u.marker, ms})
				}
				if t := u.track; t != nil {
					if t.got == 0 || ms < t.firstMs {
						t.firstMs = ms
					}
					t.got++
				}
			}
			next++
		}
		c.cursors[sender] = next
	}
	c.doc.mu.Unlock()
	if len(latencies) > 0 {
		c.stats.add(func(s *editorStats) {
			s.relayMs = append(s.relayMs, latencies...)
			for _, m := range markers {
				s.markerRelayMs[m.marker] = append(s.markerRelayMs[m.marker], m.ms)
			}
		})
	}
}

var errNoParagraph = errors.New("no paragraph to edit")

func (c *editorConn) send(r *rand.Rand, text string, marker int64, inWindow bool, beforeSend func(at time.Time)) error {
	update := editParagraph(c.ydoc, r, text, c.doc.anyParagraph, c.doc.atEnd)
	if update == nil {
		return errNoParagraph
	}
	clock := c.ydoc.StateVector().Clock(c.client)
	at := time.Now()
	track := c.recordSent(clock, at, inWindow, marker)
	if beforeSend != nil {
		beforeSend(at)
	}
	err := c.write(hocuspocusSync, ygsync.EncodeUpdate(update), &ackWait{update: true, inWindow: inWindow, marker: marker})
	if err != nil && track != nil {
		c.doc.mu.Lock()
		track.unsent = true
		c.doc.mu.Unlock()
	}
	if err == nil && c.doc.awarenessEvery > 0 {
		_ = c.sendAwareness(true)
	}
	return err
}

type editOrigin struct{ _ byte }

func editParagraph(doc *crdt.Doc, r *rand.Rand, text string, anyParagraph, atEnd bool) []byte {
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
			switch {
			case atEnd:
				at = run.Len()
			case anyParagraph:
				at = 1 + r.IntN(run.Len())
			default:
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
	current   []*atomic.Pointer[editorConn]
	schedules sync.WaitGroup
	all       sync.WaitGroup
}

const editorConnectWait = 2 * time.Minute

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
		url := base + "/ws/doc/" + d.artifactID + "?" + schemapage.QueryTyping()
		login := fmt.Sprintf("person-%d", i)
		current := new(atomic.Pointer[editorConn])
		w.current = append(w.current, current)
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
	}
	began := time.Now()
	synced := 0
	for deadline := began.Add(editorConnectWait); ctx.Err() == nil; {
		synced = 0
		for _, current := range w.current {
			if c := current.Load(); c != nil && c.synced.Load() {
				synced++
			}
		}
		if synced == cfg.editors || !time.Now().Before(deadline) {
			break
		}
		sleepUntil(ctx, time.Now().Add(100*time.Millisecond))
	}
	lg.Printf("editors: %d of %d synced %s after the first dial, before the load starts", synced, cfg.editors, time.Since(began).Round(time.Millisecond))
	return w
}

func (w *editorWorkload) startTyping(ctx context.Context, st *step) {
	for i, current := range w.current {
		d := w.docs[i%w.cfg.docs]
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
				text, marker, number := " "+word, "", int64(0)
				if updates%editorMarkerEvery == 0 {
					number = w.markers.Add(1)
					marker = editorMarker(number)
					text = " " + marker
				}
				err := c.send(positions, text, number, in, func(at time.Time) {
					if marker != "" && w.probe != nil {
						w.probe.add(d.artifactID, marker, number, at, in)
					}
				})
				if in {
					w.stats.recordSend(err, marker != "")
				}
				return true
			})
		})
	}
}

func (st *step) planEditor(i int, fn func(at time.Time, in bool, word string) bool) {
	typing := []rateSegment{{from: st.start, rate: st.cfg.editors.rate}}
	openLoopPlan(st.cfg.rngSeed, instanceStream(editorUpdateStreams, i), typing, st.winStart, st.winEnd, func(r *rand.Rand, at time.Time, in bool) bool {
		return fn(at, in, words[r.IntN(len(words))])
	})
}

type editorsSummary struct {
	Editors                          int                 `json:"editors"`
	RatePerEditor                    float64             `json:"rate_per_editor"`
	Docs                             int                 `json:"docs"`
	SingleEditorDocs                 []string            `json:"single_editor_docs"`
	TargetPerS                       float64             `json:"target_per_s"`
	Sent                             int                 `json:"sent"`
	SentPerS                         float64             `json:"sent_per_s"`
	Acknowledged                     int                 `json:"acknowledged"`
	Refused                          int                 `json:"refused"`
	AwarenessSent                    int                 `json:"awareness_sent"`
	AwarenessReceived                int                 `json:"awareness_received"`
	NotSent                          map[string]int      `json:"not_sent"`
	Connects                         int                 `json:"connects"`
	ConnectFailures                  map[string]int      `json:"connect_failures"`
	ReadOnlyConnections              int                 `json:"readonly_connections"`
	AuthDenied                       int                 `json:"auth_denied"`
	Closes                           map[string]int      `json:"closes"`
	RelayMs                          stat                `json:"relay_ms"`
	Markers                          int                 `json:"markers"`
	MarkersFound                     int                 `json:"markers_found"`
	DurableMs                        stat                `json:"durable_ms"`
	DurableNote                      string              `json:"durable_note,omitempty"`
	PairedMarkers                    int                 `json:"paired_markers"`
	DeliveryOverStoreMs              stat                `json:"delivery_over_store_ms"`
	MarkerPairs                      []markerPair        `json:"marker_pairs,omitempty"`
	MarkerDeliveries                 []markerDelivery    `json:"marker_deliveries,omitempty"`
	MarkersDeliveredNotFound         int                 `json:"markers_delivered_not_found"`
	MarkersDeliveryUnknownNotFound   int                 `json:"markers_delivery_unknown_not_found"`
	MarkersNeitherStoredNorDelivered int                 `json:"markers_neither_stored_nor_delivered"`
	PhaseReceipts                    *phaseReceiptLedger `json:"phase_receipts,omitempty"`
}

type markerPair struct {
	Marker     int64     `json:"marker"`
	StoreMs    float64   `json:"store_ms"`
	DeliveryMs []float64 `json:"delivery_ms"`
}

type markerDelivery struct {
	Marker          int64                 `json:"marker"`
	Found           bool                  `json:"found"`
	Receivers       int                   `json:"receivers"`
	Received        int                   `json:"received"`
	FirstDeliveryMs *float64              `json:"first_delivery_ms,omitempty"`
	Delivery        markerDeliveryOutcome `json:"delivery"`
}

type markerDeliveryOutcome string

const (
	markerDelivered       markerDeliveryOutcome = "delivered"
	markerNotDelivered    markerDeliveryOutcome = "not delivered"
	markerDeliveryUnknown markerDeliveryOutcome = "unknown"
)

type markerTrack struct {
	number    int64
	receivers int
	got       int
	firstMs   float64
	missing   int
	unsent    bool
}

func (c *editorConn) recordSent(clock uint64, at time.Time, inWindow bool, marker int64) *markerTrack {
	d := c.doc
	d.mu.Lock()
	defer d.mu.Unlock()
	u := sentUpdate{clock: clock, at: at, inWindow: inWindow, marker: marker}
	if marker != 0 && inWindow {
		u.track = &markerTrack{number: marker}
		for _, m := range d.members {
			if _, ok := m.cursors[c]; ok && m != c {
				u.track.receivers++
			}
		}
		d.markers = append(d.markers, u.track)
	}
	c.sent = append(c.sent, u)
	return u.track
}

func (t *markerTrack) delivery() markerDeliveryOutcome {
	switch {
	case t.got > 0:
		return markerDelivered
	case t.receivers == 0 || t.missing > 0:
		return markerDeliveryUnknown
	}
	return markerNotDelivered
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
		AwarenessSent:     s.awarenessSent,
		AwarenessReceived: s.awarenessReceived,
	}
	if s.receipts != nil {
		receipts := s.receipts.snapshot()
		out.PhaseReceipts = &receipts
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
	stored := w.probe.foundByMarkerMs()
	var over []float64
	for marker, deliveries := range s.markerRelayMs {
		wait, ok := stored[marker]
		if !ok {
			continue
		}
		out.PairedMarkers++
		out.MarkerPairs = append(out.MarkerPairs, markerPair{Marker: marker, StoreMs: wait, DeliveryMs: slices.Clone(deliveries)})
		for _, delivery := range deliveries {
			over = append(over, delivery-wait)
		}
	}
	slices.SortFunc(out.MarkerPairs, func(a, b markerPair) int { return cmp.Compare(a.Marker, b.Marker) })
	out.DeliveryOverStoreMs = mkStat(over)
	for _, d := range w.docs {
		d.mu.Lock()
		for _, t := range d.markers {
			if t.unsent {
				continue
			}
			_, found := stored[t.number]
			md := markerDelivery{Marker: t.number, Found: found, Receivers: t.receivers, Received: t.got, Delivery: t.delivery()}
			if t.got > 0 {
				first := t.firstMs
				md.FirstDeliveryMs = &first
			}
			out.MarkerDeliveries = append(out.MarkerDeliveries, md)
			if found {
				continue
			}
			switch md.Delivery {
			case markerDelivered:
				out.MarkersDeliveredNotFound++
			case markerDeliveryUnknown:
				out.MarkersDeliveryUnknownNotFound++
			case markerNotDelivered:
				out.MarkersNeitherStoredNorDelivered++
			}
		}
		d.mu.Unlock()
	}
	slices.SortFunc(out.MarkerDeliveries, func(a, b markerDelivery) int { return cmp.Compare(a.Marker, b.Marker) })
	return out
}

func (w *editorWorkload) waitSchedules() { w.schedules.Wait() }

func (w *editorWorkload) wait() { w.all.Wait() }
