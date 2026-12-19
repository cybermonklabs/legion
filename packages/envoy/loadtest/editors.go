package main

// The browser-editor workload (README "Editors"): N Yjs peers on the document websocket of the
// first D seeded specs, each typing into a paragraph at R updates a second, open-loop Poisson. It
// measures the relay latency (one editor's send to another editor's receipt on the same document)
// and the durable latency (send to the commit of the marker's row in doc_updates), and counts what
// the rooms acknowledged, refused and closed.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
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

// editorMarkerEvery is how often an editor's update carries a durable-latency marker: its 50th,
// 100th, ... update.
const editorMarkerEvery = 50

// editorMarker is the n-th marker: 16 bytes, "lge", n in 12 digits, "x". An update inserts it as
// one string, so it stands whole in the update's bytes, and in the doc_updates row that holds it.
func editorMarker(n int64) string { return fmt.Sprintf("lge%012dx", n) }

// proofFragment is the Yjs fragment a Dispatch document lives in (internal/dispatch/docs
// fragmentName).
const proofFragment = "prosemirror"

// The Hocuspocus frames an editor sends and reads (reearth/ygo provider/websocket server.go):
// each is VarString(document name), VarUint(tag), then the tag's payload.
const (
	hocuspocusSync       = 0
	hocuspocusAuth       = 2
	hocuspocusSyncStatus = 8

	hocuspocusAuthToken            = 0
	hocuspocusAuthPermissionDenied = 1
	hocuspocusAuthAuthenticated    = 2
)

// editorReconnectDelay is the wait before an editor reconnects after its connection ended or
// failed.
const editorReconnectDelay = time.Second

type editorConfig struct {
	editors int
	rate    float64 // updates per second per editor
	docs    int
}

// editorDoc is one document's editors, which relay one another's updates, and the rule they
// type by.
type editorDoc struct {
	key, artifactID string
	editors         int
	// anyParagraph is the rule its editors type by (editParagraph): the open-documents drive's,
	// whose documents are not seeded specs, when true, and the editors workload's when false.
	anyParagraph bool

	mu      sync.Mutex
	members []*editorConn
	// markers are the delivery records of the in-window marker updates its editors sent
	// (markerTrack), in send order.
	markers []*markerTrack
}

// editorStats are the workload's counts across every editor. Sent, acknowledged, refused, the
// relay latencies and the markers count only updates scheduled in the window; connects, connect
// failures and closes count the whole step.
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
	// markerRelayMs is each in-window marker edit's delivery delay to each other editor of its
	// document that received it, by the marker's number: the relay latency of that very edit,
	// which the summary pairs with the same marker's store wait (durableProbe.foundByMarker).
	markerRelayMs map[int64][]float64
}

func newEditorStats() *editorStats {
	return &editorStats{notSent: map[string]int{}, connectFailures: map[string]int{}, closes: map[string]int{}, markerRelayMs: map[int64][]float64{}}
}

func (s *editorStats) add(f func(*editorStats)) {
	s.mu.Lock()
	f(s)
	s.mu.Unlock()
}

// recordDialFailure counts a failed dial by its connectError reason, or "dial" for any other error.
func (s *editorStats) recordDialFailure(err error) {
	reason := "dial"
	var ce *connectError
	if errors.As(err, &ce) {
		reason = ce.reason
	}
	s.add(func(st *editorStats) { st.connectFailures[reason]++ })
}

// recordSend counts the outcome of an editorConn.send call: errNoParagraph and any other write
// error as notSent reasons, and a nil error as sent (plus a marker when marked is true).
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

// editorConn is one editor's connection to its document's room: a browser's provider as the
// dashboard runs it (packages/proof-editor/src/transport.ts, createDocumentConnection), on
// Hocuspocus framing.
type editorConn struct {
	doc    *editorDoc
	stats  *editorStats
	ws     *gws.Conn
	ydoc   *crdt.Doc
	client crdt.ClientID
	// process is the 101 answer's X-Dispatch-Process header (internal/dispatch/docs
	// ProcessHeader): the Dispatch process that holds the connection; "" when it names none.
	process string
	// ended is closed once the reader has stopped and the connection left its document.
	ended chan struct{}

	// writes holds one write at a time: gorilla/websocket allows one writer, and the reader
	// answers the room's sync step 1 while the editor sends.
	writes sync.Mutex
	// acks is what each SyncStatus the room owes answers, in send order: the room answers every
	// sync step 2 and update with exactly one, in order.
	ackMu sync.Mutex
	acks  []ackWait

	synced   atomic.Bool
	closing  atomic.Bool
	readOnly atomic.Bool

	// sent are the editor's updates, in send order, and cursors, per other editor of the
	// document, how many of that editor's sent updates this one has received; both under doc.mu.
	sent    []sentUpdate
	cursors map[*editorConn]int
	// uncleanEnd is set by the reader before the connection leaves its document when it ended
	// without the room's close frame (a read error, no close frame, an unreadable frame): a frame
	// the room sent it may not have been read, so a receipt it lacks cannot be told.
	uncleanEnd bool
}

type ackWait struct {
	update   bool
	inWindow bool
}

// sentUpdate is one update an editor sent: its client clock after the update (an editor holding
// that clock of the sender's client holds the update), when it was sent, whether its schedule was
// in the window, and the number of the marker it carries, 0 for none.
type sentUpdate struct {
	clock    uint64
	at       time.Time
	inWindow bool
	marker   int64
	track    *markerTrack
}

// connectError is a failed connection, by a reason that groups it: "http <status>" for a refused
// upgrade, "dial" for any other.
type connectError struct {
	reason string
	err    error
}

func (e *connectError) Error() string { return e.reason + ": " + e.err.Error() }

// dialEditor connects an editor to d's room at url, the document websocket's full address with
// its schema_version, as login, and starts its reader. As @hocuspocus/provider does, it sends
// the token (the dashboard's is its schema version) and then sync step 1; the room's sync step 2
// makes it synced. The connection keeps the process its upgrade answer names.
func dialEditor(ctx context.Context, url, login, token string, d *editorDoc, st *editorStats) (*editorConn, error) {
	dialer := gws.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, resp, err := dialer.DialContext(ctx, url, http.Header{"X-Dispatch-User": []string{login}})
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

// write sends one frame; ack, when not nil, is what the room's SyncStatus for it will answer.
func (c *editorConn) write(tag uint64, payload []byte, ack *ackWait) error {
	frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(c.doc.artifactID)
		e.WriteVarUint(tag)
		e.WriteRaw(payload)
	})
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

// close ends the connection from the editor's side; its close is not counted.
func (c *editorConn) close() {
	c.closing.Store(true)
	_ = c.ws.Close()
	<-c.ended
}

// read handles every frame the room sends until the connection ends, then records how it ended
// and leaves the document. An end on the room's close frame (any code but 1006, which gorilla
// gives for no close frame) or on the editor's own close is clean; any other end, or a frame it
// could not read, is not (uncleanEnd).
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

// handle applies one frame the room sent, which arrived at at.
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
				// A failed write ends the connection, which the next read reports.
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

// join makes the editor one of its document's relaying editors: from now on it receives every
// update the others send, and they receive its.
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

// leave takes the editor out of its document's relaying editors. The others keep their cursors on
// its updates, so one of them that receives such an update after it left still counts the receipt.
// When the connection ended without the room's close frame (uncleanEnd), each marker update it had
// not received is left with a receiver whose receipt cannot be told (markerTrack.missing).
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

// received records, at at, the receipt of every update another editor sent that the editor's
// copy now holds and had not, and, for one that carries a marker, that marker's delivery delay.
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

// errNoParagraph is an edit the editor could not make: its copy holds no paragraph the editors
// workload's rule may type into (editParagraph). The open-documents drive's rule always makes one.
var errNoParagraph = errors.New("no paragraph to edit")

// send types text into the editor's copy by its document's rule (editParagraph) and sends the room
// the update; marker is the number of the marker text carries, 0 for none. beforeSend, when not
// nil, runs once the update is made and before it is sent, with the send time.
func (c *editorConn) send(r *rand.Rand, text string, marker int64, inWindow bool, beforeSend func(at time.Time)) error {
	update := editParagraph(c.ydoc, r, text, c.doc.anyParagraph)
	if update == nil {
		return errNoParagraph
	}
	clock := c.ydoc.StateVector().Clock(c.client)
	at := time.Now()
	track := c.recordSent(clock, at, inWindow, marker)
	if beforeSend != nil {
		beforeSend(at)
	}
	err := c.write(hocuspocusSync, ygsync.EncodeUpdate(update), &ackWait{update: true, inWindow: inWindow})
	if err != nil && track != nil {
		c.doc.mu.Lock()
		track.unsent = true
		c.doc.mu.Unlock()
	}
	return err
}

// editOrigin tags an editor's own transaction. It is not zero sized: two pointers to zero-sized
// values may be equal.
type editOrigin struct{ _ byte }

// editParagraph types text into doc as a browser's keystroke does: one transaction that inserts
// text, without marks, into the text of a top-level paragraph that holds one text run, never at
// the run's start, so the paragraph does not start with what was typed. anyParagraph picks the
// rule of the caller's documents. The editors workload's (false) takes a run of two characters or
// more and types inside it, never at its end; it skips the document's first paragraph, which in a
// seeded spec is the "Revision token rN" line the event generator's edits replace, and makes no
// edit when no paragraph is eligible. The open-documents drive's (true), whose documents are not
// seeded specs and may hold no paragraph at all, takes a run of one character or more in any
// paragraph, the first included, and types at any position after the run's first character, its
// end included, since its text is a space and a word; when none is eligible, it appends a
// top-level paragraph that holds text without its leading and trailing spaces, as a keystroke on
// an empty line of an empty or heading-only document makes one. It reads the tree with the
// transaction's lock-free accessors only. It returns the update the transaction made, or nil when
// it made none.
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

// editorWorkload runs the editors of one step.
type editorWorkload struct {
	cfg      editorConfig
	docs     []*editorDoc
	stats    *editorStats
	probe    *durableProbe
	probeErr error
	markers  atomic.Int64
	// current is each editor's open connection, nil while it has none.
	current []*atomic.Pointer[editorConn]
	// schedules is done once every editor's schedule has ended (the window's end); all once every
	// goroutine has stopped, after the step's context ended.
	schedules sync.WaitGroup
	all       sync.WaitGroup
}

// editorConnectWait bounds how long startEditors waits for every editor to be synced before the
// step's load starts.
const editorConnectWait = 2 * time.Minute

// startEditors connects the browser editors (nil in a step without editors) and returns once each
// has synced, or editorConnectWait has passed: it connects cfg.editors editors, editor i to the
// (i mod D)-th of the first D seeded specs in key order, as person-<i>, and keeps each connected
// (a dial editorReconnectDelay after a failed one or a close). The editors connect before the
// step's events and requests start: dialled under a load that saturates the server, an editor's
// upgrade can wait past its handshake timeout again and again, and an editor that is not synced
// sends nothing, so the step would measure a fraction of the editors' rate. The durable probe reads
// its floors before the first editor connects. startTyping runs their schedules.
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

// startTyping runs each editor's schedule from the step's start to the window's end: updates at
// cfg.rate a second, open-loop on stream 3+i of the step's RNG seed (openLoop). An update is
// scheduled whether or not its editor is connected; one whose editor is not connected and synced
// is counted as not sent. The step's window is open (openWindow).
func (w *editorWorkload) startTyping(ctx context.Context, st *step) {
	for i, current := range w.current {
		d := w.docs[i%w.cfg.docs]
		w.schedules.Add(1)
		w.all.Go(func() {
			defer w.schedules.Done()
			// The schedule and the words come from one stream, which every scheduled update
			// draws from whether or not it is sent, so two runs offer the same arrivals; where an
			// update lands in the document comes from another. An editor types at its own rate
			// from the step's start to the window's end: a -schedule's factors multiply the
			// events and the requests, not the editors (README.md, "Load schedule and recovery").
			positions := rand.New(rand.NewPCG(st.cfg.rngSeed, 1<<32+uint64(i)))
			updates := 0
			typing := []rateSegment{{from: st.start, rate: w.cfg.rate}}
			openLoop(ctx, st.cfg.rngSeed, 3+uint64(i), typing, st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, in bool) {
				word := words[r.IntN(len(words))]
				c := current.Load()
				if c == nil || !c.synced.Load() {
					if in {
						w.stats.add(func(s *editorStats) { s.notSent["disconnected"]++ })
					}
					return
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
			})
		})
	}
}

type editorsSummary struct {
	Editors       int     `json:"editors"`
	RatePerEditor float64 `json:"rate_per_editor"`
	Docs          int     `json:"docs"`
	// SingleEditorDocs are the issue keys of the documents with one editor, which have no relay
	// latency.
	SingleEditorDocs []string `json:"single_editor_docs"`
	TargetPerS       float64  `json:"target_per_s"`
	Sent             int      `json:"sent"`
	SentPerS         float64  `json:"sent_per_s"`
	// Acknowledged and Refused are the sent updates the room answered with SyncStatus 1 and 0.
	Acknowledged int `json:"acknowledged"`
	Refused      int `json:"refused"`
	// NotSent are the updates scheduled in the window that were not sent, by reason.
	NotSent             map[string]int `json:"not_sent"`
	Connects            int            `json:"connects"`
	ConnectFailures     map[string]int `json:"connect_failures"`
	ReadOnlyConnections int            `json:"readonly_connections"`
	AuthDenied          int            `json:"auth_denied"`
	// Closes are the connections the room ended, by close code ("1006" for no close frame).
	Closes  map[string]int `json:"closes"`
	RelayMs stat           `json:"relay_ms"`
	// Markers are the in-window updates that carried a marker; MarkersFound those the durable
	// probe found in doc_updates; DurableMs the times from each found marker's send to its row's
	// commit.
	Markers      int    `json:"markers"`
	MarkersFound int    `json:"markers_found"`
	DurableMs    stat   `json:"durable_ms"`
	DurableNote  string `json:"durable_note,omitempty"`
	// PairedMarkers are the in-window marker edits with both a store wait (found by the durable
	// probe) and a delivery to another editor; DeliveryOverStoreMs each such delivery's delay minus
	// the same marker's store wait: the delivery delay one edit sees beyond its own store.
	// MarkerPairs keeps both values for each paired marker, by marker number.
	PairedMarkers       int          `json:"paired_markers"`
	DeliveryOverStoreMs stat         `json:"delivery_over_store_ms"`
	MarkerPairs         []markerPair `json:"marker_pairs,omitempty"`
	// MarkerDeliveries is every in-window marker update's delivery record, by marker number (see
	// markerDelivery). Of the markers the probe never found, MarkersDeliveredNotFound were
	// delivered to another editor, MarkersDeliveryUnknownNotFound have a delivery that cannot be
	// told, and MarkersNeitherStoredNorDelivered were neither stored nor delivered.
	MarkerDeliveries                 []markerDelivery `json:"marker_deliveries,omitempty"`
	MarkersDeliveredNotFound         int              `json:"markers_delivered_not_found"`
	MarkersDeliveryUnknownNotFound   int              `json:"markers_delivery_unknown_not_found"`
	MarkersNeitherStoredNorDelivered int              `json:"markers_neither_stored_nor_delivered"`
}

// markerPair is one marker edit's store wait and its delivery delay to each editor that received
// it, in ms.
type markerPair struct {
	Marker     int64     `json:"marker"`
	StoreMs    float64   `json:"store_ms"`
	DeliveryMs []float64 `json:"delivery_ms"`
}

// markerDelivery is one in-window marker update's delivery record: whether the durable probe found
// its row; how many other editors of its document were relaying when it was sent (receivers) and
// how many of them received it by the step's end; the first receipt's delay from the send, in ms;
// and its delivery (markerDeliveryOutcome).
type markerDelivery struct {
	Marker          int64                 `json:"marker"`
	Found           bool                  `json:"found"`
	Receivers       int                   `json:"receivers"`
	Received        int                   `json:"received"`
	FirstDeliveryMs *float64              `json:"first_delivery_ms,omitempty"`
	Delivery        markerDeliveryOutcome `json:"delivery"`
}

// markerDeliveryOutcome is a marker update's delivery by the step's end (markerTrack.delivery),
// which the summary counts each marker the probe never found by.
type markerDeliveryOutcome string

const (
	// markerDelivered: an editor received it.
	markerDelivered markerDeliveryOutcome = "delivered"
	// markerNotDelivered: it had a receiver, and every receiver's connection lasted to the step's
	// end or ended on the room's close frame without receiving it.
	markerNotDelivered markerDeliveryOutcome = "not delivered"
	// markerDeliveryUnknown: it had no receiver, or a receiver's connection ended without the
	// room's close frame before receiving it.
	markerDeliveryUnknown markerDeliveryOutcome = "unknown"
)

// markerTrack is one in-window marker update's delivery record while the step runs, under its
// document's mu: its number, the other editors relaying when it was sent (receivers), how many of
// them received it (got) and the first receipt's delay (firstMs), how many ended without the
// room's close frame before receiving it (missing), and unsent when its frame could not be written.
type markerTrack struct {
	number    int64
	receivers int
	got       int
	firstMs   float64
	missing   int
	unsent    bool
}

// recordSent records, under the document's lock, an update the editor is about to send, and for
// an in-window marker update its delivery record, whose receivers are the document's other
// relaying editors now: each holds a cursor on this editor's updates. It returns that record, nil
// for any other update.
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

// delivery is the record's delivery (markerDelivery.Delivery).
func (t *markerTrack) delivery() markerDeliveryOutcome {
	switch {
	case t.got > 0:
		return markerDelivered
	case t.receivers == 0 || t.missing > 0:
		return markerDeliveryUnknown
	}
	return markerNotDelivered
}

// summary reduces the workload once every goroutine has stopped.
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

// waitSchedules returns once every editor's schedule has ended, at the window's end.
func (w *editorWorkload) waitSchedules() { w.schedules.Wait() }

// wait returns once every goroutine of the workload has stopped; the step's context must have
// ended.
func (w *editorWorkload) wait() { w.all.Wait() }

// durableProbeQuery finds a marker's row and the commit time of the transaction that stored it:
// $1 the document, $2 the version floor, $3 the marker. The time is pg_xact_commit_timestamp
// (track_commit_timestamp on) of the row's copy in public.loadtest_doc_update_commits, which
// commit-trigger.sql's trigger inserts in the storing transaction and nothing rewrites. The
// doc_updates row's own xmin is no store time: Dispatch rewrites the row in place when a guarded
// landing moves parked bytes out of it (landedGuardRewrites) or a refusal cuts bytes out of it
// (RefuseGuarded), which gives it the rewrite's xmin, and compaction folds it after compactTail.
// A marker row with no copy matches nothing, so its marker stays pending and is counted not found.
const durableProbeQuery = `select d.version, pg_xact_commit_timestamp(c.xmin) from doc_updates d join public.loadtest_doc_update_commits c on c.artifact_id = d.artifact_id and c.version = d.version where d.artifact_id = $1::text::uuid and d.version > $2 and position($3 in d.update) > 0`

// durableGiveUp is how long the probe looks for a marker before it counts it not found.
const durableGiveUp = 60 * time.Second

// durableProbe finds each marker's row in doc_updates, every 10 ms, over its own direct
// connection, on the documents that have a marker pending only. A marker's store time is its row's
// commit time, not the time the look that found it answers, which can come long after the commit.
// A marker's floor is the highest version the probe has seen on its document before the marker
// was sent: a row that committed before the send cannot hold it.
type durableProbe struct {
	conn *pgx.Conn

	mu      sync.Mutex
	floors  map[string]int64
	pending []pendingMarker
	found   []float64
	// foundByMarker is each in-window marker's send-to-commit time, by the marker's number.
	foundByMarker map[int64]float64
}

type pendingMarker struct {
	doc      string
	marker   []byte
	number   int64
	sent     time.Time
	inWindow bool
	floor    int64
}

// newDurableProbe connects over url, the direct Postgres URL, checks that the server keeps commit
// times (track_commit_timestamp on) and that commit-trigger.sql's doc_updates trigger is installed,
// and reads each document's highest version, before any editor sends.
func newDurableProbe(ctx context.Context, url string, docs []string) (*durableProbe, error) {
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := connectAs(connectCtx, url, "loadgen-durable-probe")
	if err != nil {
		return nil, err
	}
	// fail closes the connection and answers err: the probe keeps it only once every check passes.
	fail := func(err error) (*durableProbe, error) {
		conn.Close(context.Background())
		return nil, err
	}
	var commitTimes string
	if err := conn.QueryRow(connectCtx, `select current_setting('track_commit_timestamp')`).Scan(&commitTimes); err != nil {
		return fail(fmt.Errorf("read track_commit_timestamp: %w", err))
	}
	if commitTimes != "on" {
		return fail(fmt.Errorf("track_commit_timestamp is %s on this Postgres: the probe times each marker to its row's commit (pg_xact_commit_timestamp)", commitTimes))
	}
	var copies bool
	if err := conn.QueryRow(connectCtx, `select exists (select 1 from pg_trigger where tgname = 'loadtest_doc_update_commits' and tgrelid = 'public.doc_updates'::regclass and tgenabled <> 'D') and to_regclass('public.loadtest_doc_update_commits') is not null`).Scan(&copies); err != nil {
		return fail(fmt.Errorf("read whether commit-trigger.sql's doc_updates trigger is installed: %w", err))
	}
	if !copies {
		return fail(fmt.Errorf("this Postgres has no public.loadtest_doc_update_commits trigger on doc_updates (commit-trigger.sql, which loadgen seed-finish installs and loadgen trigger-sql prints): the probe reads each marker's store commit from it, since a rewrite of a doc_updates row moves the row's own xmin"))
	}
	p := &durableProbe{conn: conn, floors: map[string]int64{}, foundByMarker: map[int64]float64{}}
	rows, err := conn.Query(connectCtx, `select artifact_id::text, max(version) from doc_updates where artifact_id = any($1::text[]::uuid[]) group by artifact_id`, docs)
	if err != nil {
		return fail(err)
	}
	for rows.Next() {
		var doc string
		var version int64
		if err := rows.Scan(&doc, &version); err != nil {
			rows.Close()
			return fail(err)
		}
		p.floors[doc] = version
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return p, nil
}

// add registers marker, the marker number, sent at sent on doc.
func (p *durableProbe) add(doc, marker string, number int64, sent time.Time, inWindow bool) {
	p.mu.Lock()
	p.pending = append(p.pending, pendingMarker{doc: doc, marker: []byte(marker), number: number, sent: sent, inWindow: inWindow, floor: p.floors[doc]})
	p.mu.Unlock()
}

// loop looks for the pending markers every 10 ms, one pipelined batch of durableProbeQuery per
// look, until ctx ends.
func (p *durableProbe) loop(ctx context.Context) {
	defer p.conn.Close(context.Background())
	t := time.NewTicker(10 * time.Millisecond)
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
		answers := make([]probeAnswer, len(look))
		for i := range look {
			if err := results.QueryRow().Scan(&answers[i].version, &answers[i].committed); err != nil {
				answers[i].version = -1
			}
		}
		_ = results.Close()
		if ctx.Err() != nil {
			return
		}
		p.settle(answers, time.Now())
	}
}

// probeAnswer is one look's answer for one pending marker: the version of the row that holds it,
// -1 when no row does yet, and that row's commit time.
type probeAnswer struct {
	version   int64
	committed time.Time
}

// settle takes one look's answers, which answer p.pending's first len(answers) markers in order,
// at now: a marker found records its store wait, from its send to its row's commit, and leaves
// pending, as does a marker sent more than durableGiveUp before now.
func (p *durableProbe) settle(answers []probeAnswer, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// p.pending may have grown since the look was taken; its first len(answers) entries are the look.
	kept := p.pending[:0]
	for i, m := range p.pending {
		if i < len(answers) && answers[i].version >= 0 {
			if m.inWindow {
				ms := float64(answers[i].committed.Sub(m.sent)) / 1e6
				p.found = append(p.found, ms)
				p.foundByMarker[m.number] = ms
			}
			p.floors[m.doc] = max(p.floors[m.doc], answers[i].version)
			continue
		}
		if now.Sub(m.sent) > durableGiveUp {
			continue
		}
		kept = append(kept, m)
	}
	p.pending = kept
}

func (p *durableProbe) foundMs() []float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.found)
}

func (p *durableProbe) foundByMarkerMs() map[int64]float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.foundByMarker)
}
