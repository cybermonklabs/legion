package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The events of the relay's log (holdEntry.Event).
const (
	holdArmed   = "armed"
	holdCreate  = "create"
	holdHold    = "hold"
	holdRelease = "release"
)

// The kinds of a consumer create on the armed stream (holdEntry.Kind), the first that fits in this
// order: a create whose config sets headers_only; one that delivers the last value of each subject,
// the read's own watch; one that starts at a stream sequence; and any other.
const (
	createHeadersOnly     = "headers_only"
	createWatch           = "watch"
	createByStartSequence = "by_start_sequence"
	createOther           = "other"
)

// Why a hold ended (holdEntry.Cause): the script's release file, the hold's limit, or the next
// phase's arming, which ends a hold still under way from an earlier phase.
const (
	releaseObserved = "observed"
	releaseLimit    = "limit"
	releaseArmed    = "armed"
)

// holdEntry is one line of the relay's log. Time is wall-clock Unix nanoseconds, comparable with
// the listener's log times and a poll's. Every line names the phase the relay was armed for and the
// armed stream; the other fields are the event's own (fit).
type holdEntry struct {
	Time   int64  `json:"time"`
	Event  string `json:"event"`
	Phase  string `json:"phase"`
	Stream string `json:"stream"`
	// A create's kind, and whether it makes a consumer of the bound watch again.
	Kind  string `json:"kind,omitempty"`
	Again bool   `json:"again,omitempty"`
	// The client connection, numbered from 1 in the order the relay took them, and the subscription
	// id on it: of a create's deliver subject, and of the held watch.
	Conn           int64  `json:"conn,omitempty"`
	Sid            string `json:"sid,omitempty"`
	Consumer       string `json:"consumer,omitempty"`
	DeliverSubject string `json:"deliver_subject,omitempty"`
	// A create's start sequence, beside the stream sequence of the last message of the bound watch
	// the relay passed to its client.
	OptStartSeq uint64 `json:"opt_start_seq,omitempty"`
	LastPassed  uint64 `json:"last_passed,omitempty"`
	// The held record's stream sequence and pending count, and the first record's pending count.
	Seq          uint64 `json:"seq,omitempty"`
	Pending      uint64 `json:"pending,omitempty"`
	FirstPending uint64 `json:"first_pending,omitempty"`
	// A release's cause, how many frames it held and for how long, in nanoseconds.
	Cause  string `json:"cause,omitempty"`
	Frames int    `json:"frames,omitempty"`
	Held   int64  `json:"held,omitempty"`
}

// fit names what in e does not fit its event, or "" when nothing does.
func (e holdEntry) fit() string {
	if e.Time <= 0 || e.Phase == "" || e.Stream == "" {
		return "a line with no time, phase or stream"
	}
	create := e.Kind != "" || e.Again || e.DeliverSubject != "" || e.OptStartSeq != 0 || e.LastPassed != 0
	watch := e.Conn != 0 || e.Sid != "" || e.Consumer != ""
	hold := e.Seq != 0 || e.Pending != 0 || e.FirstPending != 0
	release := e.Cause != "" || e.Frames != 0 || e.Held != 0
	switch e.Event {
	case holdArmed:
		if create || watch || hold || release {
			return "an armed line with fields of another event"
		}
	case holdCreate:
		switch {
		case e.Kind != createHeadersOnly && e.Kind != createWatch && e.Kind != createByStartSequence && e.Kind != createOther:
			return fmt.Sprintf("a create of kind %q", e.Kind)
		case e.Conn <= 0:
			return "a create on no connection"
		case hold || release:
			return "a create line with fields of another event"
		}
	case holdHold:
		switch {
		case e.Conn <= 0 || e.Sid == "" || e.Seq == 0:
			return "a hold with no connection, subscription or sequence"
		case create || release:
			return "a hold line with fields of another event"
		}
	case holdRelease:
		switch {
		case e.Cause != releaseObserved && e.Cause != releaseLimit && e.Cause != releaseArmed:
			return fmt.Sprintf("a release with cause %q", e.Cause)
		case e.Frames < 0 || e.Held < 0:
			return "a release with a negative count"
		case create || watch || hold:
			return "a release line with fields of another event"
		}
	default:
		return fmt.Sprintf("an event %q", e.Event)
	}
	return ""
}

// readHolds reads the relay's log from offset on. A last line not yet ended by a newline is not
// read, as eachLogLine leaves one, and a line that is not a holdEntry, or whose fields do not fit
// its event, is refused.
func readHolds(path string, offset int64) ([]holdEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(file)
	position := offset
	var entries []holdEntry
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 && raw[len(raw)-1] == '\n' {
			if line := bytes.TrimSpace(raw); len(line) > 0 {
				decoder := json.NewDecoder(bytes.NewReader(line))
				decoder.DisallowUnknownFields()
				var entry holdEntry
				if err := decoder.Decode(&entry); err != nil {
					return nil, fmt.Errorf("%s at offset %d: %w", path, position, err)
				}
				if problem := entry.fit(); problem != "" {
					return nil, fmt.Errorf("%s at offset %d: %s", path, position, problem)
				}
				entries = append(entries, entry)
			}
			position += int64(len(raw))
		}
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// consumerCreatePrefix starts the subject of every consumer create request:
// `$JS.API.CONSUMER.CREATE.<stream>`, or with `.<consumer>` and a filter after it (nats.go js.go,
// apiConsumerCreateT and its neighbours).
const consumerCreatePrefix = "$JS.API.CONSUMER.CREATE."

// readholdConfig is what serveReadhold relays to and holds by.
type readholdConfig struct {
	// target is the NATS server's host:port.
	target string
	// control is the directory the script moves the arm file into and creates the release file in.
	control string
	// log takes one JSON line per event (holdEntry).
	log io.Writer
	// limit is how long a hold lasts before the relay releases it by itself.
	limit time.Duration
	// streams maps each bucket name an arm file may give to the bucket's stream.
	streams map[string]string
}

// readholdRelay is the relay serveReadhold runs: its client connections, numbered from 1 in the
// order it accepted them, the phase the last arm file named, and the hold under way.
type readholdRelay struct {
	cfg   readholdConfig
	conns atomic.Int64
	logMu sync.Mutex
	// mu guards phase and hold. Where a client connection's mutex is taken too, it is taken first.
	mu    sync.Mutex
	phase *holdPhase
	hold  *heldRead
}

// holdPhase is the phase the last arm file named and the watch it bound: the phase's first create
// of kind watch with a deliver subject, on its connection, by the sid of that subject's SUB.
type holdPhase struct {
	name, stream string
	// conn is the bound watch's connection, 0 until a create binds one, and deliver and consumer are
	// its create's. sid is the watch's subscription, "" until the SUB of deliver is known, and then
	// each new one nats.go moves the watch to.
	conn                   int64
	deliver, consumer, sid string
	// remade holds each inbox nats.go moved the bound watch to as it made the watch's consumer
	// again; a create there is marked again, and once one has come no hold of the phase begins.
	remade map[string]bool
	// lastPassed is the stream sequence of the last record of the bound watch the relay passed to
	// its client.
	lastPassed uint64
	// firstPending is the pending count of the bound watch's first record, once counted is set.
	firstPending uint64
	counted      bool
	// held is set once a hold of the phase began: a phase holds once.
	held bool
}

// heldRead is a hold under way: the frames of one subscription on one connection, from the record
// that began the hold on.
type heldRead struct {
	phase  *holdPhase
	link   *holdLink
	sid    string
	began  time.Time
	frames [][]byte
	// lastSeq is the stream sequence of the last record held.
	lastSeq uint64
}

// holdLink is one client connection and the relay's connection to the server for it.
type holdLink struct {
	number         int64
	client, server net.Conn
	// toClient buffers what is written to the client, under mu, which orders it. A relay that
	// wrote each frame on its own would make a read of a large bucket take several times as long
	// as it does straight from the server, so a burst goes out in one write once the server's side
	// has nothing more buffered.
	toClient *bufio.Writer
	mu       sync.Mutex
	// subs maps each sid the client subscribed with to its subject, and unsubscribed says the last
	// message the client sent was an UNSUB of the bound watch's sid. Only toServer reads or writes
	// them.
	subs         map[string]string
	unsubscribed bool
}

func (l *holdLink) close() {
	_ = l.client.Close()
	_ = l.server.Close()
}

// consumerCreate is what the relay reads of a consumer create request, nats-server's
// CreateConsumerRequest (server/jetstream_api.go).
type consumerCreate struct {
	Config struct {
		Name           string `json:"name"`
		DeliverPolicy  string `json:"deliver_policy"`
		OptStartSeq    uint64 `json:"opt_start_seq"`
		HeadersOnly    bool   `json:"headers_only"`
		DeliverSubject string `json:"deliver_subject"`
	} `json:"config"`
}

// kind is the create's kind (holdEntry.Kind), the first that fits.
func (c consumerCreate) kind() string {
	switch {
	case c.Config.HeadersOnly:
		return createHeadersOnly
	case c.Config.DeliverPolicy == "last_per_subject":
		return createWatch
	case c.Config.DeliverPolicy == "by_start_sequence":
		return createByStartSequence
	}
	return createOther
}

// runReadhold relays NATS connections from -listen to the server at -target until it is signalled,
// and holds the read of the phase each arm file in -control names until that directory's release
// file comes or -limit has passed (serveReadhold), logging what it did to -log. It prints
// `readhold listening on <host:port>` once it listens. The limit defaults to half the listener's
// scan idle bound: a hold past that bound would end the listener's read as timed out, and the read
// is what the phase observes.
func runReadhold(args []string) error {
	flags := flag.NewFlagSet("readhold", flag.ContinueOnError)
	listen := flags.String("listen", "", "address to listen on, host:port (port 0 for a free one)")
	target := flags.String("target", "", "the NATS server's URL, nats://host:port")
	control := flags.String("control", "", "directory the arm file is moved into and the release file created in")
	logPath := flags.String("log", "", "file to append one JSON line per event to")
	limit := flags.Duration("limit", kvwatch.ScanIdleTimeout/2, "how long a hold lasts before the relay releases it by itself")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *listen == "" || *target == "" || *control == "" || *logPath == "" {
		return errors.New("-listen, -target, -control and -log are all required")
	}
	if *limit <= 0 {
		return fmt.Errorf("-limit %s: want a positive duration", *limit)
	}
	server, err := url.Parse(*target)
	if err != nil || server.Host == "" {
		return fmt.Errorf("-target %q: want nats://host:port", *target)
	}
	if info, err := os.Stat(*control); err != nil || !info.IsDir() {
		return fmt.Errorf("-control %q: want a directory", *control)
	}
	streams := map[string]string{}
	for _, name := range []string{"sessions", "interests"} {
		config, err := bucketConfig(name)
		if err != nil {
			return err
		}
		streams[name] = "KV_" + config.Bucket
	}
	logFile, err := os.OpenFile(*logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Printf("readhold listening on %s\n", listener.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serveReadhold(ctx, listener, readholdConfig{target: server.Host, control: *control, log: logFile, limit: *limit, streams: streams})
}

// serveReadhold relays each connection ln accepts to a connection of its own to the server, a
// protocol message at a time each way, until ctx ends. It arms itself for each arm file in the
// control directory, `{"phase":<name>,"bucket":<name>}` with the bucket one of cfg.streams (arm),
// and holds the armed phase's read until the release file comes or the limit has passed (holds,
// awaitRelease).
func serveReadhold(ctx context.Context, ln net.Listener, cfg readholdConfig) error {
	relay := &readholdRelay{cfg: cfg}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go relay.awaitArm(ctx)
	for {
		client, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go relay.join(ctx, client, relay.conns.Add(1))
	}
}

// awaitArm looks for the arm file every 5 ms until ctx ends (arm).
func (r *readholdRelay) awaitArm(ctx context.Context) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.arm()
		}
	}
}

// arm arms the relay for the phase the arm file names, in place of any armed before, once it has
// removed the arm file and any release file left from before, so neither acts twice. It disarms the
// phase armed before, so no hold of it can begin while it arms, and ends a hold still under way, as
// one of a watch that nats.go moved off the held subscription can be, with cause armed: left under
// way it would keep the new phase from holding, and its waiting release would take the new phase's
// release file as its own. An arm file that names no phase, or a bucket the relay does not know,
// arms nothing: it is removed and refused on stderr.
func (r *readholdRelay) arm() {
	path := filepath.Join(r.cfg.control, "arm")
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var arm struct {
		Phase  string `json:"phase"`
		Bucket string `json:"bucket"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&arm)
	stream, known := r.cfg.streams[arm.Bucket]
	if removed := os.Remove(path); removed != nil {
		fmt.Fprintf(os.Stderr, "readhold: arm nothing: remove the arm file: %v\n", removed)
		return
	}
	if err != nil || arm.Phase == "" || !known {
		fmt.Fprintf(os.Stderr, "readhold: refused the arm file %s: want {\"phase\":<name>,\"bucket\":<%s>}\n",
			bytes.TrimSpace(data), strings.Join(slices.Sorted(maps.Keys(r.cfg.streams)), " or "))
		return
	}
	r.mu.Lock()
	r.phase = nil
	leftover := r.hold
	r.mu.Unlock()
	if leftover != nil {
		r.release(leftover, releaseArmed)
	}
	if err := os.Remove(filepath.Join(r.cfg.control, "release")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "readhold: arm nothing: remove the release file left from before: %v\n", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.phase = &holdPhase{name: arm.Phase, stream: stream, remade: map[string]bool{}}
	r.write(holdEntry{Time: time.Now().UnixNano(), Event: holdArmed, Phase: arm.Phase, Stream: stream})
}

// join relays one client connection to a connection of its own to the server.
func (r *readholdRelay) join(ctx context.Context, client net.Conn, number int64) {
	server, err := net.Dial("tcp", r.cfg.target)
	if err != nil {
		_ = client.Close()
		return
	}
	link := &holdLink{number: number, client: client, server: server, toClient: bufio.NewWriterSize(client, 1<<16), subs: map[string]string{}}
	go r.toServer(link)
	r.toClient(ctx, link)
}

// toServer relays what the client sends to the server, a protocol message at a time, every byte as
// it came, noting each SUB and UNSUB and logging each consumer create on the armed stream before it
// is passed on (sent).
func (r *readholdRelay) toServer(link *holdLink) {
	defer link.close()
	reader := bufio.NewReaderSize(link.client, 1<<16)
	writer := bufio.NewWriterSize(link.server, 1<<16)
	for {
		line, payload, fields, err := testnats.ReadMessage(reader, "PUB", "HPUB")
		if err != nil {
			return
		}
		r.sent(link, fields, payload)
		if _, err := writer.Write(append(line, payload...)); err != nil {
			return
		}
		if reader.Buffered() == 0 {
			if err := writer.Flush(); err != nil {
				return
			}
		}
	}
}

// sent notes one message the client sent on link: a SUB or UNSUB by its sid, and a publish on the
// consumer create subject (created). nats.go writes `SUB <subject>  <sid>`, two spaces where it
// names no queue, and `UNSUB <sid> ` (nats.go, subProto and unsubProto), so a line is split on runs
// of whitespace.
//
// nats.go makes the consumer of an ordered watch again by moving the watch's subscription to a new
// inbox and sid: it writes `UNSUB <old sid>` and `SUB <new inbox>  <new sid>` under one lock, so
// nothing comes between them, and then creates the consumer on the new inbox (js.go,
// resetOrderedConsumer and rewireOrderedSub). So the message right after an UNSUB of the bound
// watch's sid, when it is a SUB, is that watch's new subscription; anything else means the watch
// stopped, whose UNSUB is followed by its consumer delete (nats.go, unsubscribe; js.go,
// deleteConsumer).
func (r *readholdRelay) sent(link *holdLink, fields []string, payload []byte) {
	unsubscribed := link.unsubscribed
	link.unsubscribed = false
	switch verb := strings.ToUpper(fields[0]); {
	case verb == "SUB" && len(fields) >= 3:
		// `SUB <subject> [queue] <sid>`.
		subject, sid := fields[1], fields[len(fields)-1]
		link.subs[sid] = subject
		r.subscribed(link, subject, sid, unsubscribed)
	case verb == "UNSUB" && len(fields) >= 2:
		delete(link.subs, fields[1])
		link.unsubscribed = r.bound(link, fields[1])
	case (verb == "PUB" && len(fields) >= 3) || (verb == "HPUB" && len(fields) >= 4):
		if strings.HasPrefix(fields[1], consumerCreatePrefix) {
			r.created(link, fields, payload)
		}
	}
}

// bound reports whether sid on link is the bound watch's subscription.
func (r *readholdRelay) bound(link *holdLink, sid string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phase != nil && r.phase.conn == link.number && r.phase.sid == sid
}

// subscribed notes a SUB the client sent on link: the bound watch's subscription, where the
// watch's create came before it, or the watch's new one, where it came right after an UNSUB of the
// bound sid (unsubscribed), which the relay takes as the bound sid from then on.
func (r *readholdRelay) subscribed(link *holdLink, subject, sid string, unsubscribed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.phase
	if p == nil || p.conn != link.number {
		return
	}
	switch {
	case unsubscribed && p.sid != "":
		p.sid = sid
		p.remade[subject] = true
	case p.sid == "" && subject == p.deliver:
		p.sid = sid
	}
}

// created logs a consumer create the client sent on the armed stream, `PUB <subject> [reply]
// <bytes>` or `HPUB <subject> [reply] <header bytes> <bytes>` with its payload, and binds it as the
// phase's watch when it is the phase's first of kind watch with a deliver subject. It runs before
// the create is passed on, so no record of the watch reaches the relay before the watch is bound.
func (r *readholdRelay) created(link *holdLink, fields []string, payload []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.phase
	if p == nil {
		return
	}
	prefix, subject := consumerCreatePrefix+p.stream, fields[1]
	if subject != prefix && !strings.HasPrefix(subject, prefix+".") {
		return
	}
	body := payload[:len(payload)-len("\r\n")]
	if strings.EqualFold(fields[0], "HPUB") {
		header, err := strconv.Atoi(fields[len(fields)-2])
		if err != nil || header < 0 || header > len(body) {
			header = len(body)
		}
		body = body[header:]
	}
	var request consumerCreate
	_ = json.Unmarshal(body, &request)
	config := request.Config
	consumer := config.Name
	if rest, named := strings.CutPrefix(subject, prefix+"."); named {
		consumer, _, _ = strings.Cut(rest, ".")
	}
	entry := holdEntry{
		Time:           time.Now().UnixNano(),
		Event:          holdCreate,
		Phase:          p.name,
		Stream:         p.stream,
		Kind:           request.kind(),
		Conn:           link.number,
		Consumer:       consumer,
		DeliverSubject: config.DeliverSubject,
		OptStartSeq:    config.OptStartSeq,
		LastPassed:     p.lastPassed,
	}
	if config.DeliverSubject != "" {
		for sid, subscribed := range link.subs {
			if subscribed == config.DeliverSubject {
				entry.Sid = sid
			}
		}
		entry.Again = link.number == p.conn && p.remade[config.DeliverSubject]
		if entry.Kind == createWatch && p.conn == 0 {
			p.conn, p.deliver, p.consumer, p.sid = link.number, config.DeliverSubject, consumer, entry.Sid
		}
	}
	r.write(entry)
}

// toClient relays what the server sends to the client, a protocol message at a time, every byte as
// it came, but for the frames a hold keeps (holds), which its release writes later, in their order.
// A frame is held or written under the client connection's mutex, under which the release writes
// the held frames and ends the hold, so a frame read meanwhile is neither written ahead of them nor
// held after them.
func (r *readholdRelay) toClient(ctx context.Context, link *holdLink) {
	defer link.close()
	reader := bufio.NewReaderSize(link.server, 1<<16)
	for {
		line, payload, fields, err := testnats.ReadMessage(reader, "MSG", "HMSG")
		if err != nil {
			return
		}
		frame := append(line, payload...)
		link.mu.Lock()
		held, began := r.holds(link, fields, frame)
		if !held {
			_, err = link.toClient.Write(frame)
		}
		if err == nil && reader.Buffered() == 0 {
			err = link.toClient.Flush()
		}
		link.mu.Unlock()
		if began != nil {
			go r.awaitRelease(ctx, began)
		}
		if err != nil {
			return
		}
	}
}

// holds reports whether the hold keeps frame, a message the server sent on link with its fields:
// every MSG and HMSG of the held subscription is kept, the watch's records, flow-control requests
// and idle heartbeats alike, which the server all sends to the watch's sid
// (internal/cistore/verify_watch_stall_test.go, droppingDeliveries). A record of the bound watch
// begins the hold (began) when its pending count is at most half the watch's first record's, unless
// the phase has held already or nats.go has made the watch's consumer again; any other record of
// the watch it passes, as the last passed.
func (r *readholdRelay) holds(link *holdLink, fields []string, frame []byte) (held bool, began *heldRead) {
	// `MSG <subject> <sid> [reply] <bytes>` and `HMSG <subject> <sid> [reply] <header bytes> <bytes>`.
	msg := len(fields) >= 4 && strings.EqualFold(fields[0], "MSG")
	hmsg := len(fields) >= 5 && strings.EqualFold(fields[0], "HMSG")
	if !msg && !hmsg {
		return false, nil
	}
	sid, reply := fields[2], ""
	if (msg && len(fields) == 5) || (hmsg && len(fields) == 6) {
		reply = fields[3]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.hold; h != nil && h.link == link && h.sid == sid {
		h.frames = append(h.frames, frame)
		if seq, _, record := ackRecord(reply, h.phase.stream); record {
			h.lastSeq = seq
		}
		return true, nil
	}
	p := r.phase
	if p == nil || p.sid == "" || p.conn != link.number || p.sid != sid {
		return false, nil
	}
	seq, pending, record := ackRecord(reply, p.stream)
	if !record {
		return false, nil
	}
	if !p.counted {
		p.firstPending, p.counted = pending, true
	}
	if r.hold == nil && !p.held && len(p.remade) == 0 && pending <= p.firstPending/2 {
		now := time.Now()
		r.hold = &heldRead{phase: p, link: link, sid: sid, began: now, frames: [][]byte{frame}, lastSeq: seq}
		p.held = true
		r.write(holdEntry{Time: now.UnixNano(), Event: holdHold, Phase: p.name, Stream: p.stream, Conn: p.conn,
			Sid: sid, Consumer: p.consumer, Seq: seq, Pending: pending, FirstPending: p.firstPending})
		return true, r.hold
	}
	p.lastPassed = seq
	return false, nil
}

// ackRecord reads the stream sequence and the pending count from reply when it is the
// acknowledgement reply of a record of stream: `$JS.ACK.<stream>.<consumer>.<delivered>.<stream
// seq>.<consumer seq>.<time>.<pending>`, nine tokens, or the same with a domain and an account hash
// before the stream and any tokens after the pending count, eleven or more (nats-server v2.15.4
// server/consumer.go, ackReply; nats.go internal/parser, GetMetadataFields).
func ackRecord(reply, stream string) (seq, pending uint64, record bool) {
	tokens := strings.Split(reply, ".")
	at := 0
	switch {
	case len(tokens) == 9:
		at = 2
	case len(tokens) >= 11:
		at = 4
	default:
		return 0, 0, false
	}
	if tokens[0] != "$JS" || tokens[1] != "ACK" || tokens[at] != stream {
		return 0, 0, false
	}
	seq, seqErr := strconv.ParseUint(tokens[at+3], 10, 64)
	pending, pendingErr := strconv.ParseUint(tokens[at+6], 10, 64)
	return seq, pending, seqErr == nil && pendingErr == nil
}

// awaitRelease releases h once h has held for the limit, or once the release file exists, which it
// looks for every millisecond, whichever comes first, unless ctx ends first.
func (r *readholdRelay) awaitRelease(ctx context.Context, h *heldRead) {
	path := filepath.Join(r.cfg.control, "release")
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(path); err == nil || time.Since(h.began) >= r.cfg.limit {
			r.release(h, releaseObserved)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// release ends h, as the release file or the next arming (ended) ends it, unless h is no longer the
// hold under way, in one step under the client connection's mutex, in this order: it takes the
// release's time; decides the cause, limit when the hold has run for the limit by that time and
// ended otherwise; logs the release; removes the release file; and only then writes the held frames
// to the client in their order. The judge passes an observed release, so a time taken before the
// mutex, or a cause decided by which look found what, would let a stall carry a hold past its limit
// as observed. And the first held frame can let the listener's read go on to complete, after which
// the script judges the relay's log and arms the next phase without waiting for this goroutine, so
// a line or a removal after the frames could be missing from the judged log, or remove the next
// phase's release file. A hold that an arming ended is no longer under way, so its waiting release
// logs, removes and writes nothing. The held records count as passed to the bound watch while it
// still has the subscription h held.
func (r *readholdRelay) release(h *heldRead, ended string) {
	h.link.mu.Lock()
	defer h.link.mu.Unlock()
	r.mu.Lock()
	if r.hold != h {
		r.mu.Unlock()
		return
	}
	r.hold = nil
	if h.phase.sid == h.sid {
		h.phase.lastPassed = h.lastSeq
	}
	r.mu.Unlock()
	at := time.Now()
	cause := ended
	if at.Sub(h.began) >= r.cfg.limit {
		cause = releaseLimit
	}
	r.write(holdEntry{Time: at.UnixNano(), Event: holdRelease, Phase: h.phase.name, Stream: h.phase.stream,
		Cause: cause, Frames: len(h.frames), Held: at.Sub(h.began).Nanoseconds()})
	if err := os.Remove(filepath.Join(r.cfg.control, "release")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "readhold: remove the release file: %v\n", err)
	}
	for _, frame := range h.frames {
		if _, err := h.link.toClient.Write(frame); err != nil {
			return
		}
	}
	_ = h.link.toClient.Flush()
}

// write appends entry to the log as one line, and writes the same line to stderr after
// "readhold: ", so the console output of a script that runs the relay holds it. A line that cannot
// be written is reported on stderr: the relay goes on, and the judge reads the log as it is.
func (r *readholdRelay) write(entry holdEntry) {
	line, err := json.Marshal(entry)
	if err == nil {
		r.logMu.Lock()
		_, err = r.cfg.log.Write(append(line, '\n'))
		fmt.Fprintf(os.Stderr, "readhold: %s\n", line)
		r.logMu.Unlock()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "readhold: log the %s line: %v\n", entry.Event, err)
	}
}
