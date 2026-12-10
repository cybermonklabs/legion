package envoyload

// reply_tap.go is the reply view: P_k of the API cut relations (COUNTERS.md, "Outside samples").
// It subscribes to every measured generation's inbox prefix and keeps each message it takes, and
// it joins a reply only to a request the one jsapitap core already recorded (taps.go): it is no
// second request recorder, and a reply with no recorded request is an error, never a new request.
// A JSON reply's code is its error.err_code, none without one; a DIRECT.GET reply's code is its
// Status header alone, none without one, and its body, the stored message, is never parsed, even
// where it is JSON holding an error object (docs/architecture.md, "JetStream API families and
// callers"). Each code keeps where it was read. A stream publish's acknowledgement, a
// CONSUMER.MSG.NEXT delivery or status and the view's own markers are kept apart and never in P.
// Each message keeps the prefix whose subscription took it and when, which the delivery tap
// (delivery_tap.go) reads, and a live record that may lack messages is refused (ErrTapIncomplete).
//
// A reply joins the oldest recorded request still waiting on its reply subject. nats.go gives
// each request a reply subject of its own; a raw requester that reuses one inbox (the spike's
// spike/raw-request.py) sends each request after the last one's reply, so its replies come in its
// requests' order. A reply that cannot answer the request at the head of its subject's queue (a
// message with no header block for a direct get, one with a header block for a JSON request) is
// joined to none and is an error, so a doubled answer on a reused inbox fails at the doubled
// reply.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// ErrReplyWithoutRequest is wrapped by the error of a reply the view joins to no recorded
// request: none waits on its reply subject, or the one that waits is a request it cannot answer.
var ErrReplyWithoutRequest = errors.New("an API reply joins no recorded request")

// directGetPrefix opens a direct get's subject, $JS.API.DIRECT.GET.<stream>[.<subject>].
const directGetPrefix = apiSubjectPrefix + "DIRECT.GET."

// ackSubjectPrefix opens the reply subject of a message a consumer delivers, its acknowledgement
// subject.
const ackSubjectPrefix = "$JS.ACK."

// ReplyProvenance is where a joined reply's code was read.
type ReplyProvenance string

const (
	// ReplyJSONBody is a JSON reply's error.err_code.
	ReplyJSONBody ReplyProvenance = "json_body"
	// ReplyDirectGetHeader is a DIRECT.GET reply's Status header.
	ReplyDirectGetHeader ReplyProvenance = "direct_get_header"
)

// ReplyExclusion is why the view keeps a message out of P.
type ReplyExclusion string

const (
	// ExcludedObserverMarker is the view's own flush marker.
	ExcludedObserverMarker ReplyExclusion = "observer_marker"
	// ExcludedNextDelivery is a message a pull delivered (its reply an acknowledgement subject), or
	// a status message on a subject no recorded request waits on: a pull's status.
	ExcludedNextDelivery ReplyExclusion = "next_delivery"
	// ExcludedPublishAck is a stream publish's acknowledgement.
	ExcludedPublishAck ReplyExclusion = "publish_ack"
	// ExcludedNoResponders is the 503 status that answers a JSON API request with no responder,
	// which a program counts as no answer (docs/architecture.md, "JetStream API requests").
	ExcludedNoResponders ReplyExclusion = "no_responders"
)

// ReplyObservation is one message the view took on an inbox, with its provenance: Source is the
// capture file it was read from, or liveReplySource, and Offset its frame's byte offset there, or
// its place in the live tap's record from 0. Via is the generation prefix whose subscription took
// it: the live tap's subscription's, or the one a capture's caller names (the capture's observer
// subscribed under it). A pulled delivery comes on its stream subject, not on the inbox, so Via is
// all that names the inbox it came to. Taken is the host clock when the live tap took it, or the
// recorded time a capture's caller gives it, zero where none was recorded. Subject is the subject
// it came on, Reply its own reply subject, Header its header block (nil for a message with none)
// and Payload its body. Marker is set on the live tap's own flush markers.
type ReplyObservation struct {
	Source  string
	Offset  int64
	Via     string
	Taken   time.Time
	Subject string
	Reply   string
	Header  *WireHeader
	Payload []byte
	Marker  bool
}

// liveReplySource is the Source of a message the live reply tap took.
const liveReplySource = "reply tap"

// label names the message by its subject and provenance.
func (r ReplyObservation) label() string {
	return fmt.Sprintf("the message on %s at %s offset %d", r.Subject, r.Source, r.Offset)
}

// ReplyFromFrame is the observation of a captured MSG or HMSG frame read from source, taken by a
// subscription under the generation prefix via. Taken is left for the caller to give.
func ReplyFromFrame(source, via string, f WireFrame) (ReplyObservation, error) {
	if f.Op != WireMsg && f.Op != WireHMsg {
		return ReplyObservation{}, fmt.Errorf("envoyload: %s: the %s at wire offset %d is no message", source, f.Op, f.Offset)
	}
	return ReplyObservation{Source: source, Offset: f.Offset, Via: via, Subject: f.Subject, Reply: f.Reply, Header: f.Header, Payload: f.Payload}, nil
}

// PublishAck is a stream publish's acknowledgement (nats-server's PubAck): the stream and the
// sequence it stored the message at, whether the message id named a message it already stored
// (Duplicate, and Sequence that message's), and the JSON error of a publish it refused.
type PublishAck struct {
	Stream    string          `json:"stream"`
	Sequence  uint64          `json:"seq"`
	Duplicate bool            `json:"duplicate"`
	Error     *JSONErrorReply `json:"error"`
}

// ReadPublishAck reads payload as a publish acknowledgement: a JSON object that names a stream
// and has no type, which every API response has.
func ReadPublishAck(payload []byte) (PublishAck, bool) {
	var body struct {
		PublishAck
		Type *string `json:"type"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.Type != nil || body.Stream == "" {
		return PublishAck{}, false
	}
	return body.PublishAck, true
}

// JoinedReply is a reply joined to its recorded request, with its code and where it was read.
type JoinedReply struct {
	Request    RequestObservation
	Reply      ReplyObservation
	Code       string
	Provenance ReplyProvenance
}

// ExcludedReply is a message kept out of P and why. Request is the recorded request a
// no-responders status answered; Ack the acknowledgement a publish acknowledgement holds.
type ExcludedReply struct {
	Reply   ReplyObservation
	Why     ReplyExclusion
	Request *RequestObservation
	Ack     *PublishAck
}

// ReplyCodeKey is one count of P: a generation's replies of one family and code, read from one
// provenance.
type ReplyCodeKey struct {
	InstanceID string
	Family     string
	Code       string
	Provenance ReplyProvenance
}

// ReplyView is the join of the view's messages to the core's requests: each joined reply and
// each message kept apart, in the order taken, and P, the joined replies counted by generation,
// family, code and provenance.
type ReplyView struct {
	Joined   []JoinedReply
	Excluded []ExcludedReply
	P        map[ReplyCodeKey]int
}

// JoinReplies joins replies, in the order the view took them, to the generations' requests of
// requests, read from the core after the view's messages were taken. Each message is, in turn:
// the view's marker; a pull's delivery, its reply an acknowledgement subject; a publish
// acknowledgement, a message with no header block that ReadPublishAck reads; a status message
// with no body that does not answer a direct get waiting on its subject, a no-responders 503
// answering the JSON request waiting there and any other a pull's status; or a reply to the
// request waiting longest on its subject. A reply to a direct get takes its code from its Status
// header; a reply to any other request is JSON and takes its error.err_code. A reply with no
// request waiting, or that cannot answer the request waiting, is an error wrapping
// ErrReplyWithoutRequest, and so is a JSON reply that does not read; any failure returns no view.
func JoinReplies(requests RequestTapObservation, replies []ReplyObservation) (ReplyView, error) {
	waiting := map[string][]int{}
	for i, r := range requests.Requests {
		if r.Reply != "" {
			waiting[r.Reply] = append(waiting[r.Reply], i)
		}
	}
	view := ReplyView{P: map[ReplyCodeKey]int{}}
	var problems []error
	for _, reply := range replies {
		head := -1
		if queue := waiting[reply.Subject]; len(queue) > 0 {
			head = queue[0]
		}
		take := func() *RequestObservation {
			waiting[reply.Subject] = waiting[reply.Subject][1:]
			r := requests.Requests[head]
			return &r
		}
		direct := head >= 0 && strings.HasPrefix(requests.Requests[head].Subject, directGetPrefix)
		status := 0
		if reply.Header != nil {
			status = reply.Header.Status
		}
		if reply.Marker {
			view.Excluded = append(view.Excluded, ExcludedReply{Reply: reply, Why: ExcludedObserverMarker})
			continue
		}
		if strings.HasPrefix(reply.Reply, ackSubjectPrefix) {
			view.Excluded = append(view.Excluded, ExcludedReply{Reply: reply, Why: ExcludedNextDelivery})
			continue
		}
		if reply.Header == nil {
			if ack, ok := ReadPublishAck(reply.Payload); ok {
				view.Excluded = append(view.Excluded, ExcludedReply{Reply: reply, Why: ExcludedPublishAck, Ack: &ack})
				continue
			}
		}
		if status != 0 && len(reply.Payload) == 0 && !direct {
			if head >= 0 && status == 503 {
				view.Excluded = append(view.Excluded, ExcludedReply{Reply: reply, Why: ExcludedNoResponders, Request: take()})
			} else {
				view.Excluded = append(view.Excluded, ExcludedReply{Reply: reply, Why: ExcludedNextDelivery})
			}
			continue
		}
		if head < 0 {
			problems = append(problems, fmt.Errorf("%s: no recorded request waits on its subject: %w", reply.label(), ErrReplyWithoutRequest))
			continue
		}
		joined := JoinedReply{Reply: reply}
		if direct {
			if reply.Header == nil {
				problems = append(problems, fmt.Errorf("%s: it has no header block, so it cannot answer the direct get %s waiting on its subject: %w", reply.label(), requests.Requests[head].Subject, ErrReplyWithoutRequest))
				continue
			}
			joined.Code, joined.Provenance = "none", ReplyDirectGetHeader
			if status != 0 {
				joined.Code = strconv.Itoa(status)
			}
		} else {
			if reply.Header != nil {
				problems = append(problems, fmt.Errorf("%s: it has a header block, so it cannot answer the JSON request %s waiting on its subject: %w", reply.label(), requests.Requests[head].Subject, ErrReplyWithoutRequest))
				continue
			}
			var body struct {
				Error *JSONErrorReply `json:"error"`
			}
			if err := json.Unmarshal(reply.Payload, &body); err != nil {
				problems = append(problems, fmt.Errorf("%s: the reply to %s does not read as JSON: %v", reply.label(), requests.Requests[head].Subject, err))
				continue
			}
			joined.Code, joined.Provenance = "none", ReplyJSONBody
			if body.Error != nil && body.Error.ErrCode != 0 {
				joined.Code = strconv.Itoa(body.Error.ErrCode)
			}
		}
		joined.Request = *take()
		view.Joined = append(view.Joined, joined)
		view.P[ReplyCodeKey{InstanceID: joined.Request.InstanceID, Family: joined.Request.Family, Code: joined.Code, Provenance: joined.Provenance}]++
	}
	if len(problems) > 0 {
		return ReplyView{}, fmt.Errorf("envoyload: the reply view: %w", errors.Join(problems...))
	}
	return view, nil
}

// ErrTapIncomplete is wrapped by the error of a live tap's record that may lack messages its
// server sent it: a subscription dropped messages past its pending limit (nats.go's Dropped), or
// the tap's connection reconnected or closed during the tap's life, and a server delivers nothing
// to a connection that is away. Such a record is never read as a short count.
var ErrTapIncomplete = errors.New("an outside tap's record may lack messages")

// TapHealth is what a live tap reads of its connection and subscriptions: the messages each
// subscription dropped, by its subject (-1 where the count does not read), the connection's
// reconnects when the tap started and when it was read, and whether the connection was closed
// then. A tap reads it after its record, and freezes it when it closes.
type TapHealth struct {
	Dropped         map[string]int
	StartReconnects uint64
	Reconnects      uint64
	Closed          bool
}

// Check is nil for a tap that lost nothing, and otherwise an error naming tap and each loss and
// wrapping ErrTapIncomplete.
func (h TapHealth) Check(tap string) error {
	var problems []string
	for _, subject := range slices.Sorted(maps.Keys(h.Dropped)) {
		switch n := h.Dropped[subject]; {
		case n < 0:
			problems = append(problems, fmt.Sprintf("the dropped count of its subscription to %s does not read", subject))
		case n > 0:
			problems = append(problems, fmt.Sprintf("its subscription to %s dropped %d messages", subject, n))
		}
	}
	if h.Reconnects != h.StartReconnects {
		problems = append(problems, fmt.Sprintf("its connection's reconnect count went from %d to %d during its life", h.StartReconnects, h.Reconnects))
	}
	if h.Closed {
		problems = append(problems, "its connection closed during its life")
	}
	if len(problems) > 0 {
		return fmt.Errorf("envoyload: the %s: %s: %w", tap, strings.Join(problems, "; "), ErrTapIncomplete)
	}
	return nil
}

// liveTap is what the live taps share: one subscription on a harness connection under each of
// its roots (root.>), with no pending limit, each message taken in turn under the tap's lock; a
// Flush that publishes a marker under each root and waits until the tap takes each; and the
// completeness of what it took (TapHealth). Its methods can run concurrently.
type liveTap struct {
	name       string
	conn       *nats.Conn
	reconnects uint64
	marker     string
	roots      []string
	subs       []*nats.Subscription
	flushing   chan struct{}
	closed     chan struct{}
	mu         sync.Mutex
	waiting    map[string]chan struct{}
	markers    int
	isClosed   bool
	frozen     *TapHealth
}

// startLiveTap subscribes conn to root.> for each root, and flushes, before it returns, so each
// subscription is in place at the server; take is given each message, under the tap's lock, with
// the root of the subscription that took it and whether it is one of the tap's own markers,
// root.<markerPrefix><unique token>.<n>. Any failure unsubscribes what it subscribed.
func startLiveTap(name string, conn *nats.Conn, markerPrefix string, roots []string, take func(root string, msg *nats.Msg, marker bool)) (*liveTap, error) {
	t := &liveTap{
		name:       name,
		conn:       conn,
		reconnects: conn.Stats().Reconnects,
		marker:     markerPrefix + strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix),
		roots:      roots,
		flushing:   make(chan struct{}, 1),
		closed:     make(chan struct{}),
		waiting:    map[string]chan struct{}{},
	}
	unsubscribe := func() {
		for _, sub := range t.subs {
			_ = sub.Unsubscribe()
		}
	}
	for _, root := range roots {
		sub, err := conn.Subscribe(root+".>", func(msg *nats.Msg) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.isClosed {
				return
			}
			if done, ok := t.waiting[msg.Subject]; ok {
				close(done)
				delete(t.waiting, msg.Subject)
			}
			take(root, msg, strings.Contains(msg.Subject, "."+t.marker+"."))
		})
		if err == nil {
			t.subs = append(t.subs, sub)
			err = sub.SetPendingLimits(-1, -1)
		}
		if err != nil {
			unsubscribe()
			return nil, fmt.Errorf("envoyload: start the %s on %s: %w", name, root, err)
		}
	}
	if err := conn.Flush(); err != nil {
		unsubscribe()
		return nil, fmt.Errorf("envoyload: start the %s: %w", name, err)
	}
	return t, nil
}

// taken runs read under the tap's lock, then checks that the tap had lost nothing by then: the
// health is read after the record, so a loss among the messages read is in it.
func (t *liveTap) taken(read func()) error {
	t.mu.Lock()
	read()
	frozen := t.frozen
	t.mu.Unlock()
	if frozen != nil {
		return frozen.Check(t.name)
	}
	return t.health().Check(t.name)
}

// health reads the tap's connection and subscriptions now.
func (t *liveTap) health() TapHealth {
	h := TapHealth{Dropped: make(map[string]int, len(t.subs)), StartReconnects: t.reconnects, Reconnects: t.conn.Stats().Reconnects, Closed: t.conn.IsClosed()}
	for _, sub := range t.subs {
		n, err := sub.Dropped()
		if err != nil {
			n = -1
		}
		h.Dropped[sub.Subject] = n
	}
	return h
}

// ReplyTap is the live reply view: one subscription on a harness connection to each measured
// generation's inbox prefix that no shorter registered prefix covers, so each message is taken
// once, keeping each message in the order taken with the prefix whose subscription took it (Via)
// and the host clock when the tap took it (Taken). Flush and Close are its liveTap's; its methods
// can run concurrently.
type ReplyTap struct {
	*liveTap
	replies []ReplyObservation
}

// StartReplyTap subscribes conn, a harness connection allowed to subscribe to every
// generation's inbox prefix and to publish its markers there, before it returns; start it with
// the request tap, before any measured process starts. Its subscriptions have no pending limit,
// and a record that may still lack messages (a drop, or a reconnect or close of conn during the
// tap's life) fails Replies. The caller owns conn and closes it after Close.
func StartReplyTap(conn *nats.Conn, lifetimes *ProgramLifetimes) (*ReplyTap, error) {
	var roots []string
	prefixes := lifetimes.GenerationPrefixes()
	for _, prefix := range prefixes {
		covered := slices.ContainsFunc(prefixes, func(other string) bool { return strings.HasPrefix(prefix, other+".") })
		if !covered {
			roots = append(roots, prefix)
		}
	}
	t := &ReplyTap{}
	core, err := startLiveTap(liveReplySource, conn, "_RTAP", roots, func(root string, msg *nats.Msg, marker bool) {
		t.replies = append(t.replies, ReplyObservation{
			Source: liveReplySource, Offset: int64(len(t.replies)), Via: root, Taken: time.Now(),
			Subject: msg.Subject, Reply: msg.Reply, Header: wireHeaderOf(msg.Header), Payload: msg.Data, Marker: marker,
		})
	})
	if err != nil {
		return nil, err
	}
	t.liveTap = core
	return t, nil
}

// wireHeaderOf is the header block nats.go read into h: its Status and Description (nats.go's
// statusHdr and descrHdr, which it fills from the status line) and the other fields by name. A
// message with no header block has none.
func wireHeaderOf(h nats.Header) *WireHeader {
	if h == nil {
		return nil
	}
	w := &WireHeader{Version: "NATS/1.0", Description: h.Get("Description")}
	if status, err := strconv.Atoi(h.Get("Status")); err == nil {
		w.Status = status
	}
	names := make([]string, 0, len(h))
	for name := range h {
		if name != "Description" && (name != "Status" || w.Status == 0) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		for _, value := range h[name] {
			w.Fields = append(w.Fields, WireHeaderField{Name: name, Value: value})
		}
	}
	return w
}

// Flush publishes a marker under each root and waits until the tap takes each: every message its
// server delivered to the tap before that is then in the record. It orders only this connection's
// server, as jsapitap's Flush does. Flushes run one at a time.
func (t *liveTap) Flush(ctx context.Context) error {
	select {
	case t.flushing <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-t.closed:
		return nats.ErrBadSubscription
	}
	defer func() { <-t.flushing }()
	t.mu.Lock()
	if t.isClosed {
		t.mu.Unlock()
		return nats.ErrBadSubscription
	}
	t.markers++
	subjects := make([]string, len(t.roots))
	done := make([]chan struct{}, len(t.roots))
	for i, root := range t.roots {
		subjects[i] = root + "." + t.marker + "." + strconv.Itoa(t.markers)
		done[i] = make(chan struct{})
		t.waiting[subjects[i]] = done[i]
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		for _, subject := range subjects {
			delete(t.waiting, subject)
		}
		t.mu.Unlock()
	}()
	for _, subject := range subjects {
		if err := t.conn.Publish(subject, nil); err != nil {
			return err
		}
	}
	for _, d := range done {
		select {
		case <-d:
		case <-ctx.Done():
			return ctx.Err()
		case <-t.closed:
			return nats.ErrBadSubscription
		}
	}
	return nil
}

// Replies is a copy of the record, in the order taken; the payloads are the messages' own and
// are only read. A record that may lack messages is refused, with an error wrapping
// ErrTapIncomplete.
func (t *ReplyTap) Replies() ([]ReplyObservation, error) {
	var replies []ReplyObservation
	if err := t.taken(func() { replies = slices.Clone(t.replies) }); err != nil {
		return nil, err
	}
	return replies, nil
}

// Close stops the tap without closing the caller's connection, and freezes its health: a record
// read after Close is judged by what the tap had lost by then. A closed connection holds no
// subscription left to stop. Repeated calls do nothing.
func (t *liveTap) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isClosed {
		return nil
	}
	health := t.health()
	t.frozen = &health
	t.isClosed = true
	close(t.closed)
	if health.Closed {
		return nil
	}
	var errs []error
	for _, sub := range t.subs {
		errs = append(errs, sub.Unsubscribe())
	}
	return errors.Join(errs...)
}
