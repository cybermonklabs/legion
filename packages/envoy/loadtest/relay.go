package main

import (
	"cmp"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsconn"
)

// Consumer delivery of the simulated sessions: each session registers with `delivery: {consumer:
// true, epoch}`, gets each stored message of its subjects as a relay frame on its relay subject
// (bus.DeliverSubject), and answers each frame `received`, then `done`, on the frame's reply
// subject, as the pi plugin does (packages/envoy-client/src/consumer-delivery.ts). The frame is the
// session's receipt; its Envoy-Stored-At header, the stream's store time of the message, gives the
// delivery latency from publish. The session subscribes nothing else, as the plugin does not: a
// relay frame is the only copy of a message it ever sees, so every receipt the run counts is one.

// sessionDeliveryConsumer is the mode the listener answers a registration it gave a consumer
// (cmd/listener/session_delivery.go deliveryModeConsumer), the only mode it answers at all: a
// registration it can give no consumer is refused, since nothing else delivers to a session.
const sessionDeliveryConsumer = "consumer"

// The headers of a relay frame (listenerclient.Header*), by the names the loop sessions and the
// tests read and write them under; listenerclient.ReadRelayFrame reads a frame, and
// listenerclient.Reply sends its replies, bus.RelayReplyReceived and bus.RelayReplyDone.
const (
	relayHeaderSubject   = listenerclient.HeaderSubject
	relayHeaderStreamSeq = listenerclient.HeaderStreamSeq
	relayHeaderDelivered = listenerclient.HeaderDelivered
	relayHeaderStoredAt  = listenerclient.HeaderStoredAt
	relayHeaderStreamID  = listenerclient.HeaderStreamID
)

// relayReplyReceived and relayReplyDone are the reply bodies the loop sessions' frame handler
// sends through busMsg.respond (loopSessions.frames), built once rather than for each reply.
var (
	relayReplyReceived = []byte(bus.RelayReplyReceived)
	relayReplyDone     = []byte(bus.RelayReplyDone)
)

// relayFrameRec is one relay frame a session got, as relay-frames.csv lists it.
type relayFrameRec struct {
	Session   int
	Subject   string
	Seq       uint64
	Delivered int
	StoredAt  int64 // Unix ns; 0 when the header was missing or unreadable
	Recv      int64 // Unix ns
	EventID   int64 // 0 when the payload held none
	Duplicate bool  // a stream sequence the session had already received
	// Identity is the frame's dedupe identity as the plugin reads it
	// (packages/envoy-client/src/consumer-delivery.ts parseIdentity): the envelope's event_id,
	// else its dedupe_key, else "" for a frame the plugin's ledger could never recognise again.
	Identity string
	// Done is set when the session answered this frame `done`. The plugin answers done once the
	// frame is in its transcript and its ledger, so a later copy of a done-answered frame is one
	// the ledger hides (restart-report).
	Done bool
}

// relaySessions is the consumer-delivery side of the sessions: each NATS connection's epoch, each
// session's last registration answer and resume point, the stream sequences each session has
// received, and the counts of the frames and replies.
type relaySessions struct {
	epochs []string // by NATS connection
	// consumer is set for each session whose last registration answered consumer.
	consumer []atomic.Bool
	mu       sync.Mutex
	// answers holds each session's last answer: the delivery mode it named, "" before one and
	// for an answer that named no consumer delivery.
	answers []string
	// streams and written are each session's resume point, as the plugin keeps it
	// (packages/envoy-client/src/consumer-delivery.ts resumePoint): the stream the last answer or
	// frame named, and the highest sequence of it the session answered done; 0 before one.
	streams []string
	written []uint64
	// seen holds, per session, the stream sequences of the frames it received; each session's
	// relay subscription runs on one goroutine, so each map has one writer.
	seen   []map[uint64]struct{}
	frames *collector[relayFrameRec]

	modeChanges, frameCount, duplicates, redelivered, gaps, undecodable atomic.Int64
	replyErrors                                                         atomic.Int64
}

func newRelaySessions(sessions, conns int) *relaySessions {
	r := &relaySessions{epochs: make([]string, conns), consumer: make([]atomic.Bool, sessions), answers: make([]string, sessions),
		streams: make([]string, sessions), written: make([]uint64, sessions),
		seen: make([]map[uint64]struct{}, sessions), frames: newCollector[relayFrameRec](1 << 16)}
	for i := range r.epochs {
		var b [12]byte
		_, _ = rand.Read(b[:])
		r.epochs[i] = hex.EncodeToString(b[:])
	}
	for i := range r.seen {
		r.seen[i] = map[uint64]struct{}{}
	}
	return r
}

// relayed reports whether session's last registration answered consumer.
func (r *relaySessions) relayed(session int) bool { return r.consumer[session].Load() }

// answered records session's registration answer; a consumer answer naming another stream than
// the session's resume point starts the resume point again on that stream.
func (r *relaySessions) answered(session int, mode, streamID string) {
	r.mu.Lock()
	prev := r.answers[session]
	r.answers[session] = mode
	if mode == sessionDeliveryConsumer {
		r.switchStream(session, streamID)
	}
	r.mu.Unlock()
	if prev != "" && prev != mode {
		r.modeChanges.Add(1)
	}
	r.consumer[session].Store(mode == sessionDeliveryConsumer)
}

// switchStream starts session's resume point on streamID when it names another stream. Under mu.
func (r *relaySessions) switchStream(session int, streamID string) {
	if streamID != "" && streamID != r.streams[session] {
		r.streams[session], r.written[session] = streamID, 0
	}
}

// wrote moves session's resume point past seq of streamID, once the session answered it done.
func (r *relaySessions) wrote(session int, streamID string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.switchStream(session, streamID)
	r.written[session] = max(r.written[session], seq)
}

// delivery is session's registration delivery field: consumer, the epoch of its NATS connection,
// and its resume point once it has one, as the plugin sends at every registration, unless
// LOADTEST_NO_RESUME=1 asks for registrations without one, as a plugin that never wrote a frame
// sends.
func (r *relaySessions) delivery(session int) *listenerwire.SubscribeDelivery {
	d := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: r.epochs[session%len(r.epochs)]}
	if os.Getenv("LOADTEST_NO_RESUME") == "1" {
		return d
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.streams[session] != "" && r.written[session] > 0 {
		d.Resume = &listenerwire.SubscribeResume{StreamID: r.streams[session], Seq: new(r.written[session])}
	}
	return d
}

// handler takes session's relay frames: it answers `received` at once, counts a first frame of
// each stream sequence as a receipt (an agent-topic one when the frame's subject is the session's
// agent subject), then answers `done`, which moves the session's resume point, and records the
// frame with that answer, as the plugin answers done once the frame is written. The send route's
// connection probe (bus.ConnectionProbeHeader) is answered done, as the plugin answers it before
// it decodes anything, and counted as nothing: not a frame, a receipt, a duplicate, an
// undecodable frame or a reply error.
func (r *relaySessions) handler(ns *natsSessions, session int, agentSubject string, nonce int64) nats.MsgHandler {
	return func(m *nats.Msg) {
		if listenerclient.IsConnectionProbe(m) {
			_ = listenerclient.Reply(m, bus.RelayReplyDone)
			return
		}
		now := time.Now().UnixNano()
		r.reply(m, bus.RelayReplyReceived)
		r.frameCount.Add(1)
		frame := listenerclient.ReadRelayFrame(m)
		rec := relayFrameRec{Session: session, Subject: frame.Subject, Seq: frame.StreamSeq, Delivered: frame.Delivered, Recv: now}
		if !frame.StoredAt.IsZero() {
			rec.StoredAt = frame.StoredAt.UnixNano()
		}
		if rec.Delivered > 1 {
			r.redelivered.Add(1)
		}
		if frame.Gap {
			r.gaps.Add(1)
		}
		_, rec.Duplicate = r.seen[session][rec.Seq]
		r.seen[session][rec.Seq] = struct{}{}
		var env contracts.Envelope
		var ev struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if json.Unmarshal(frame.Data, &env) != nil || json.Unmarshal([]byte(env.Payload), &ev) != nil {
			r.undecodable.Add(1)
		} else {
			rec.EventID = ev.ID
		}
		if rec.Identity = env.EventID; rec.Identity == "" {
			rec.Identity = env.DedupeKey
		}
		switch {
		case rec.Duplicate:
			r.duplicates.Add(1)
		case rec.EventID != 0:
			agent := rec.Subject == agentSubject
			// A payload with no event type is a listener send (a mention), not a Dispatch event.
			key := cmp.Or(ev.Type, "send")
			if agent {
				key = "agent." + key
			}
			ns.envelopes.offer(key, frame.Data, nonce)
			ns.receipts.add(receipt{EventID: ev.ID, Recv: now, Agent: agent, Published: rec.StoredAt})
		}
		rec.Done = r.reply(m, bus.RelayReplyDone)
		r.frames.add(rec)
		r.wrote(session, frame.StreamID, rec.Seq)
	}
}

// reply answers m with word (listenerclient.Reply) and reports whether the answer went out; one
// that did not, for want of a reply subject or for a failed publish, is a reply error.
func (r *relaySessions) reply(m *nats.Msg, word string) bool {
	if err := listenerclient.Reply(m, word); err != nil {
		r.replyErrors.Add(1)
		return false
	}
	return true
}

// sessionDeliverySummary is how the sessions' delivery went.
type sessionDeliverySummary struct {
	// ConsumerSessions counts the sessions whose last registration answered consumer delivery;
	// NoConsumerSessions those whose last answer named another mode or none, which this listener
	// never answers 2xx (a registration it can give no consumer is refused, and the registrar
	// counts that refusal among its errors); and Unanswered those that never got an answer. A
	// step with any session not on consumer delivery measured a path that delivers nothing.
	ConsumerSessions   int `json:"consumer_sessions"`
	NoConsumerSessions int `json:"no_consumer_sessions"`
	Unanswered         int `json:"unanswered"`
	// ModeChanges counts the answers that differed from the session's answer before.
	ModeChanges int64 `json:"mode_changes"`
	// Frames counts the relay frames; Duplicates the frames of a stream sequence the session had
	// received already (not counted as receipts); Redelivered the frames whose Envoy-Delivered was
	// above 1; Gaps the frames marked Envoy-Gap; Undecodable those with no event id.
	Frames      int64 `json:"frames"`
	Duplicates  int64 `json:"duplicates"`
	Redelivered int64 `json:"redelivered"`
	Gaps        int64 `json:"gaps"`
	Undecodable int64 `json:"undecodable"`
	// ReplyErrors counts the replies that could not be sent (no reply subject, or a publish
	// error).
	ReplyErrors int64 `json:"reply_errors"`
}

func (r *relaySessions) summary() sessionDeliverySummary {
	out := sessionDeliverySummary{
		ModeChanges: r.modeChanges.Load(), Frames: r.frameCount.Load(), Duplicates: r.duplicates.Load(),
		Redelivered: r.redelivered.Load(), Gaps: r.gaps.Load(), Undecodable: r.undecodable.Load(),
		ReplyErrors: r.replyErrors.Load()}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.answers {
		switch a {
		case "":
			out.Unanswered++
		case sessionDeliveryConsumer:
			out.ConsumerSessions++
		default:
			out.NoConsumerSessions++
		}
	}
	return out
}

// writeFrames writes relay-frames.csv in dir: one row per relay frame, in arrival order per
// session, with the session id, the frame's dedupe identity and whether the session answered it
// done (restart-report reads them). ids are the step's sessions, by index.
func (r *relaySessions) writeFrames(dir string, ids []string, lg *log.Logger) {
	f, err := os.Create(filepath.Join(dir, "relay-frames.csv"))
	if err != nil {
		lg.Printf("write relay-frames.csv: %v", err)
		return
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"session", "subject", "stream_seq", "delivered", "stored_at_ns", "recv_ns", "event_id", "duplicate", "identity", "done"})
	for _, rec := range r.frames.snapshot() {
		_ = w.Write([]string{ids[rec.Session], rec.Subject, strconv.FormatUint(rec.Seq, 10), strconv.Itoa(rec.Delivered),
			strconv.FormatInt(rec.StoredAt, 10), strconv.FormatInt(rec.Recv, 10), strconv.FormatInt(rec.EventID, 10),
			strconv.FormatBool(rec.Duplicate), rec.Identity, strconv.FormatBool(rec.Done)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		lg.Printf("write relay-frames.csv: %v", err)
	}
}

// pullSpy counts the pull requests on the stream's consumers: on a connection of its own it
// subscribes the subject a pull request is published on, $JS.API.CONSUMER.MSG.NEXT.<stream>.<consumer>,
// and gets a copy of each. Session consumers are those named s-<session id> in the fixed naming
// mode (bus.SessionConsumerName) and session~<random> in the fresh one (bus.SessionConsumerNamePrefix).
type pullSpy struct {
	nc              *nats.Conn
	total, sessions atomic.Int64
}

// pullRequestPrefix begins the subject of every pull request on the stream's consumers; the
// consumer's name follows it.
const pullRequestPrefix = "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "."

func startPullSpy(url string) (*pullSpy, error) {
	nc, err := nats.Connect(url, nats.Name("loadgen-pull-spy"), nats.MaxReconnects(-1))
	if err != nil {
		return nil, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	p := &pullSpy{nc: nc}
	if _, err := nc.Subscribe(pullRequestPrefix+">", func(m *nats.Msg) { p.count(m.Subject) }); err != nil {
		nc.Close()
		return nil, err
	}
	if err := nc.Flush(); err != nil {
		nc.Close()
		return nil, err
	}
	return p, nil
}

// count counts the pull request published on subject, and as a session's when its consumer is one.
func (p *pullSpy) count(subject string) {
	p.total.Add(1)
	consumer := strings.TrimPrefix(subject, pullRequestPrefix)
	if strings.HasPrefix(consumer, "s-") || strings.HasPrefix(consumer, bus.SessionConsumerNamePrefix+"~") {
		p.sessions.Add(1)
	}
}

func (p *pullSpy) close() { p.nc.Close() }

// streamConsumers is ENVOY_NOTIFICATIONS's own consumer_count, read from the stream's info at the
// step's start and at its end. It counts the consumers of that stream alone: the sessions'
// consumers (s-<session id>, or session~<random> in the fresh naming mode), the listener's durable
// and Dispatch's. The sampler's server-wide /jsz count (resources.js_consumers_max,
// js_consumers_last) counts every consumer the server holds, the KV buckets' watchers among them,
// so the two numbers answer different questions and the run's report keeps them apart.
type streamConsumers struct {
	// Start is the count before the sessions register, End the count after the load and the
	// grace. A read that failed leaves its count null, and StartError or EndError says why: the
	// count is unknown, never 0, and the step's health rule refuses nothing on a count it does
	// not have (errStreamConsumers).
	Start      *int   `json:"start"`
	End        *int   `json:"end"`
	StartError string `json:"start_error,omitempty"`
	EndError   string `json:"end_error,omitempty"`
}

// readStreamConsumers reads ENVOY_NOTIFICATIONS's consumer_count for the report and logs it under
// when ("start" or "end"). A failed read is the error alone, with no count: the step runs on.
func (st *step) readStreamConsumers(when string) (*int, string) {
	n, err := streamConsumerCount(st.cfg.ep.nats)
	if err != nil {
		st.lg.Printf("%s consumers at the step's %s: %v", bus.Stream, when, err)
		return nil, err.Error()
	}
	st.lg.Printf("%s consumers at the step's %s: %d", bus.Stream, when, n)
	return &n, ""
}

// streamConsumerCount is the consumer_count ENVOY_NOTIFICATIONS's own info reports
// ($JS.API.STREAM.INFO), read on a connection of its own.
func streamConsumerCount(url string) (int, error) {
	nc, err := nats.Connect(url, nats.Name("loadgen-stream-info"), nats.Timeout(5*time.Second))
	if err != nil {
		return 0, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return 0, fmt.Errorf("jetstream: %w", err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		return 0, fmt.Errorf("stream info %s: %w", bus.Stream, err)
	}
	return info.State.Consumers, nil
}
