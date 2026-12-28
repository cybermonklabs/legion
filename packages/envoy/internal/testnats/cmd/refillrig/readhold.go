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

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	holdArmed   = "armed"
	holdCreate  = "create"
	holdHold    = "hold"
	holdRelease = "release"
)

const (
	createHeadersOnly     = "headers_only"
	createWatch           = "watch"
	createByStartSequence = "by_start_sequence"
	createOther           = "other"
)

const (
	releaseObserved = "observed"
	releaseLimit    = "limit"
	releaseArmed    = "armed"
)

type holdEntry struct {
	Time           int64  `json:"time"`
	Event          string `json:"event"`
	Phase          string `json:"phase"`
	Stream         string `json:"stream"`
	Kind           string `json:"kind,omitempty"`
	Again          bool   `json:"again,omitempty"`
	Conn           int64  `json:"conn,omitempty"`
	Sid            string `json:"sid,omitempty"`
	Consumer       string `json:"consumer,omitempty"`
	DeliverSubject string `json:"deliver_subject,omitempty"`
	OptStartSeq    uint64 `json:"opt_start_seq,omitempty"`
	LastPassed     uint64 `json:"last_passed,omitempty"`
	Seq            uint64 `json:"seq,omitempty"`
	Pending        uint64 `json:"pending,omitempty"`
	FirstPending   uint64 `json:"first_pending,omitempty"`
	Cause          string `json:"cause,omitempty"`
	Frames         int    `json:"frames,omitempty"`
	Held           int64  `json:"held,omitempty"`
}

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

const consumerCreatePrefix = "$JS.API.CONSUMER.CREATE."

type readholdConfig struct {
	target  string
	control string
	log     io.Writer
	limit   time.Duration
	streams map[string]string
}

type readholdRelay struct {
	cfg   readholdConfig
	conns atomic.Int64
	logMu sync.Mutex
	mu    sync.Mutex
	phase *holdPhase
	hold  *heldRead
}

type holdPhase struct {
	name, stream           string
	conn                   int64
	deliver, consumer, sid string
	remade                 map[string]bool
	lastPassed             uint64
	firstPending           uint64
	counted                bool
	held                   bool
}

type heldRead struct {
	phase   *holdPhase
	link    *holdLink
	sid     string
	began   time.Time
	frames  [][]byte
	lastSeq uint64
}

type holdLink struct {
	number         int64
	client, server net.Conn
	toClient       *bufio.Writer
	mu             sync.Mutex
	subs           map[string]string
	unsubscribed   bool
}

func (l *holdLink) close() {
	_ = l.client.Close()
	_ = l.server.Close()
}

type consumerCreate struct {
	Config struct {
		Name           string `json:"name"`
		DeliverPolicy  string `json:"deliver_policy"`
		OptStartSeq    uint64 `json:"opt_start_seq"`
		HeadersOnly    bool   `json:"headers_only"`
		DeliverSubject string `json:"deliver_subject"`
	} `json:"config"`
}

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

func (r *readholdRelay) sent(link *holdLink, fields []string, payload []byte) {
	unsubscribed := link.unsubscribed
	link.unsubscribed = false
	switch verb := strings.ToUpper(fields[0]); {
	case verb == "SUB" && len(fields) >= 3:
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

func (r *readholdRelay) bound(link *holdLink, sid string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phase != nil && r.phase.conn == link.number && r.phase.sid == sid
}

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

func (r *readholdRelay) holds(link *holdLink, fields []string, frame []byte) (held bool, began *heldRead) {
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
