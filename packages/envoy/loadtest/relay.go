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

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/relaywire"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const sessionDeliveryConsumer = "consumer"

var (
	relayReplyReceived = []byte(relaywire.ReplyReceived)
	relayReplyDone     = []byte(relaywire.ReplyDone)
)

type relayFrameRec struct {
	Session   int
	Subject   string
	Seq       uint64
	Delivered int
	StoredAt  int64
	Recv      int64
	EventID   int64
	Duplicate bool
	Identity  string
	Done      bool
}

type relaySessions struct {
	noResume bool
	epochs   []string
	mu       sync.Mutex
	answers  []string
	streams  []string
	written  []uint64
	seen     []map[uint64]struct{}
	frames   *collector[relayFrameRec]

	modeChanges, frameCount, duplicates, redelivered, gaps, undecodable atomic.Int64
	replyErrors                                                         atomic.Int64
}

func newRelaySessions(sessions, conns int, noResume bool) *relaySessions {
	r := &relaySessions{noResume: noResume, epochs: make([]string, conns), answers: make([]string, sessions),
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
}

func (r *relaySessions) switchStream(session int, streamID string) {
	if streamID != "" && streamID != r.streams[session] {
		r.streams[session], r.written[session] = streamID, 0
	}
}

func (r *relaySessions) wrote(session int, streamID string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.switchStream(session, streamID)
	r.written[session] = max(r.written[session], seq)
}

func (r *relaySessions) delivery(session int) *listenerwire.SubscribeDelivery {
	d := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: r.epochs[session%len(r.epochs)]}
	if r.noResume {
		return d
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.streams[session] != "" && r.written[session] > 0 {
		d.Resume = &listenerwire.SubscribeResume{StreamID: r.streams[session], Seq: new(r.written[session])}
	}
	return d
}

func (r *relaySessions) handler(ns *natsSessions, session int, agentSubject string, nonce int64) nats.MsgHandler {
	return func(m *nats.Msg) {
		if m.Header.Get(relaywire.ConnectionProbeHeader) == "1" {
			if m.Reply != "" {
				_ = m.Respond(relayReplyDone)
			}
			return
		}
		now := time.Now().UnixNano()
		r.reply(m, relayReplyReceived)
		r.frameCount.Add(1)
		rec := relayFrameRec{Session: session, Subject: m.Header.Get(relaywire.HeaderSubject), Recv: now}
		rec.Seq, _ = strconv.ParseUint(m.Header.Get(relaywire.HeaderStreamSeq), 10, 64)
		rec.Delivered, _ = strconv.Atoi(m.Header.Get(relaywire.HeaderDelivered))
		if t, err := time.Parse(time.RFC3339Nano, m.Header.Get(relaywire.HeaderStoredAt)); err == nil {
			rec.StoredAt = t.UnixNano()
		}
		if rec.Delivered > 1 {
			r.redelivered.Add(1)
		}
		if m.Header.Get(relaywire.HeaderGap) == "true" {
			r.gaps.Add(1)
		}
		_, rec.Duplicate = r.seen[session][rec.Seq]
		r.seen[session][rec.Seq] = struct{}{}
		var env contracts.Envelope
		var ev struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Data, &env) != nil || json.Unmarshal([]byte(env.Payload), &ev) != nil {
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
			key := cmp.Or(ev.Type, "send")
			if agent {
				key = "agent." + key
			}
			ns.envelopes.offer(key, m.Data, nonce)
			ns.receipts.add(receipt{EventID: ev.ID, Recv: now, Agent: agent, Published: rec.StoredAt})
		}
		rec.Done = r.reply(m, relayReplyDone)
		r.frames.add(rec)
		r.wrote(session, m.Header.Get(relaywire.HeaderStreamID), rec.Seq)
	}
}

func (r *relaySessions) reply(m *nats.Msg, word []byte) bool {
	if m.Reply == "" {
		r.replyErrors.Add(1)
		return false
	}
	if err := m.Respond(word); err != nil {
		r.replyErrors.Add(1)
		return false
	}
	return true
}

type sessionDeliverySummary struct {
	ConsumerSessions   int   `json:"consumer_sessions"`
	NoConsumerSessions int   `json:"no_consumer_sessions"`
	Unanswered         int   `json:"unanswered"`
	ModeChanges        int64 `json:"mode_changes"`
	Frames             int64 `json:"frames"`
	Duplicates         int64 `json:"duplicates"`
	Redelivered        int64 `json:"redelivered"`
	Gaps               int64 `json:"gaps"`
	Undecodable        int64 `json:"undecodable"`
	ReplyErrors        int64 `json:"reply_errors"`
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

type pullSpy struct {
	nc              *nats.Conn
	total, sessions atomic.Int64
}

const pullRequestPrefix = "$JS.API.CONSUMER.MSG.NEXT." + testnatsstream.NotificationsStream + "."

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

func (p *pullSpy) count(subject string) {
	p.total.Add(1)
	consumer := strings.TrimPrefix(subject, pullRequestPrefix)
	if strings.HasPrefix(consumer, "s-") || strings.HasPrefix(consumer, consumernames.SessionPrefix+"~") {
		p.sessions.Add(1)
	}
}

func (p *pullSpy) close() { p.nc.Close() }

type streamConsumers struct {
	Start      *int   `json:"start"`
	End        *int   `json:"end"`
	StartError string `json:"start_error,omitempty"`
	EndError   string `json:"end_error,omitempty"`
}

func (st *step) readStreamConsumers(when string) (*int, string) {
	n, err := streamConsumerCount(st.cfg.ep.nats)
	if err != nil {
		st.lg.Printf("%s consumers at the step's %s: %v", testnatsstream.NotificationsStream, when, err)
		return nil, err.Error()
	}
	st.lg.Printf("%s consumers at the step's %s: %d", testnatsstream.NotificationsStream, when, n)
	return &n, ""
}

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
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		return 0, fmt.Errorf("stream info %s: %w", testnatsstream.NotificationsStream, err)
	}
	return info.State.Consumers, nil
}
