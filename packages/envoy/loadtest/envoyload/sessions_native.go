package envoyload

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/positions"
	"github.com/sjawhar/envoy/presence"
)

// DriverNative is the run file's driver of native sessions (NativeSessions): sessions that register
// contexts, read their mailboxes' live subjects and write receipts and presence on the native path.
const DriverNative = "native"

// nativeMailboxReaders is the most short-lived mailbox readers one driver replica runs at once, as a
// reconnect of every session at once reads each mailbox from its position.
const nativeMailboxReaders = 32

// nativeHeadPoll is how often a head write waits for its sourced head to land in
// ENVOY_NOTIFICATIONS.
const nativeHeadPoll = 20 * time.Millisecond

// nativeMailboxWait bounds one read of a mailbox reader's next copy below its captured tail.
const nativeMailboxWait = 5 * time.Second

// NativeRegistration is a context's registration in force: the sequence its sourced head landed at
// in ENVOY_NOTIFICATIONS, and native.RegistrationStream of that stream's identity.
type NativeRegistration struct {
	Seq    uint64
	Stream string
}

// NativeSessionOps is every operation a native session makes, behind one interface, so the join of
// the native path replaces this harness's direct codec and NATS calls with the client library and
// the session credentials in one place, and deletes its stand-in mailbox reader (ReadMailbox).
type NativeSessionOps interface {
	// Live opens session sid's context ctx's live subject and hands deliver each copy in the order
	// it arrives, until the returned close.
	Live(sid, ctx string, deliver func(*nats.Msg)) (closeLive func() error, err error)
	// Register commits a registration of the context accepting topics, its head key's write as
	// the catch-up service makes it, and answers the registration once its sourced head landed.
	Register(ctx context.Context, sid, ctxID string, topics []string) (NativeRegistration, error)
	// Retire commits the context's retirement.
	Retire(ctx context.Context, sid, ctxID string) error
	// WritePosition writes the context's position conditional on revision, and answers the
	// revision it stored.
	WritePosition(ctx context.Context, position native.NativePosition, revision uint64) (uint64, error)
	// WritePresence writes a client instance's presence.
	WritePresence(ctx context.Context, record native.Presence) error
	// Publish stores data on subject in ENVOY_NOTIFICATIONS and answers its sequence.
	Publish(ctx context.Context, subject string, data []byte) (uint64, error)
	// ReadMailbox reads the context's mailbox from the copy after after through the tail it
	// captured at its start, handing deliver each copy as a catch-up frame's header block.
	ReadMailbox(ctx context.Context, sid, ctxID string, after uint64, deliver func(map[string][]string)) error
	// Project is the project of each context's scope and of each direct message's subject.
	Project() string
}

// NATSNativeOpsConfig is what NATSNativeOps needs: how a session's live connection is opened, the
// store-account connection that stands in for the catch-up service's head writes and for the
// writes the session credentials will carry, and the project.
type NATSNativeOpsConfig struct {
	Live    func(sid, ctx string) (*nats.Conn, error)
	Store   *nats.Conn
	Project string
}

// NATSNativeOps is NativeSessionOps on raw NATS calls and the native codecs.
type NATSNativeOps struct {
	cfg    NATSNativeOpsConfig
	js     jetstream.JetStream
	leader *bus.Client
	heads  jetstream.KeyValue

	mu       sync.Mutex
	contexts map[string]*nativeHead
}

// nativeHead is one context's head key as this writer last wrote it.
type nativeHead struct {
	parts    uint64
	revision uint64
	head     *listenerwire.CatchupContextHead
}

var _ NativeSessionOps = (*NATSNativeOps)(nil)

// NewNATSNativeOps refuses a config with no live connection, no store connection or no project.
func NewNATSNativeOps(cfg NATSNativeOpsConfig) (*NATSNativeOps, error) {
	switch {
	case cfg.Live == nil:
		return nil, errors.New("native sessions: no way to open a live connection")
	case cfg.Store == nil:
		return nil, errors.New("native sessions: no store-account connection")
	case cfg.Project == "":
		return nil, errors.New("native sessions: no project")
	}
	js, err := jetstream.New(cfg.Store)
	if err != nil {
		return nil, err
	}
	heads, err := js.KeyValue(context.Background(), native.ContextRecordsBucket)
	if err != nil {
		return nil, fmt.Errorf("native sessions: open %s: %w", native.ContextRecordsBucket, err)
	}
	return &NATSNativeOps{cfg: cfg, js: js, leader: &bus.Client{Conn: cfg.Store}, heads: heads, contexts: map[string]*nativeHead{}}, nil
}

func (o *NATSNativeOps) Project() string { return o.cfg.Project }

func (o *NATSNativeOps) Live(sid, ctx string, deliver func(*nats.Msg)) (func() error, error) {
	subject, err := native.SessionLiveSubject(sid, ctx)
	if err != nil {
		return nil, err
	}
	conn, err := o.cfg.Live(sid, ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Subscribe(subject, deliver); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return func() error { conn.Close(); return nil }, nil
}

func (o *NATSNativeOps) Register(ctx context.Context, sid, ctxID string, topics []string) (NativeRegistration, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	c, err := o.contextLocked(ctx, sid, ctxID)
	if err != nil {
		return NativeRegistration{}, err
	}
	before := map[string]bool{}
	statusBefore := listenerwire.CatchupStatusUnknown
	if c.head != nil {
		for _, d := range c.head.Follows {
			before[d] = true
		}
		if c.head.Lost == "" {
			statusBefore = c.head.Status
		}
	}
	accepted := map[string]bool{}
	for _, topic := range topics {
		d, err := o.topicDigest(ctx, sid, ctxID, topic)
		if err != nil {
			return NativeRegistration{}, err
		}
		accepted[d] = true
	}
	touches := []listenerwire.CatchupHeadTouch{}
	for _, d := range slices.Sorted(maps.Keys(accepted)) {
		touches = append(touches, listenerwire.CatchupHeadTouch{T: d, F: true, B: before[d]})
	}
	for _, d := range slices.Sorted(maps.Keys(before)) {
		if !accepted[d] {
			touches = append(touches, listenerwire.CatchupHeadTouch{T: d, F: false, B: true})
		}
	}
	id, err := nativeChangeID()
	if err != nil {
		return NativeRegistration{}, err
	}
	follows := slices.Sorted(maps.Keys(accepted))
	head := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: statusBefore,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: id, Accepted: follows, Watermark: listenerwire.CatchupHeadWatermark{At: time.Now().UTC()},
		},
		Follows: follows,
		Change:  listenerwire.CatchupHeadChange{ID: id, Kind: listenerwire.CatchupChangeRegistration, Topics: touches},
		Parts:   c.parts,
	}
	if c.head == nil {
		if err := o.create(ctx, sid, ctxID, c); err != nil {
			return NativeRegistration{}, err
		}
	}
	cut, err := o.write(ctx, sid, ctxID, c, head)
	if err != nil {
		return NativeRegistration{}, err
	}
	stream, err := o.registrationStream(ctx)
	if err != nil {
		return NativeRegistration{}, err
	}
	confirmed := head
	confirmed.Registration.Seq, confirmed.Registration.Stream = &cut, stream
	if _, err := o.write(ctx, sid, ctxID, c, confirmed); err != nil {
		return NativeRegistration{}, err
	}
	return NativeRegistration{Seq: cut, Stream: stream}, nil
}

func (o *NATSNativeOps) Retire(ctx context.Context, sid, ctxID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	c := o.contexts[sid+"/"+ctxID]
	if c == nil || c.head == nil {
		return fmt.Errorf("native sessions: %s/%s holds no registration to retire", sid, ctxID)
	}
	id, err := nativeChangeID()
	if err != nil {
		return err
	}
	head := *c.head
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Change = listenerwire.CatchupHeadChange{ID: id, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	_, err = o.write(ctx, sid, ctxID, c, head)
	return err
}

func (o *NATSNativeOps) WritePosition(ctx context.Context, position native.NativePosition, revision uint64) (uint64, error) {
	return positions.UpdateNative(ctx, o.cfg.Store, position, revision)
}

func (o *NATSNativeOps) WritePresence(ctx context.Context, record native.Presence) error {
	_, err := presence.Write(ctx, o.cfg.Store, record.SessionID, record)
	return err
}

func (o *NATSNativeOps) Publish(ctx context.Context, subject string, data []byte) (uint64, error) {
	ack, err := o.js.Publish(ctx, subject, data, jetstream.WithExpectStream(bus.Stream))
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

func (o *NATSNativeOps) ReadMailbox(ctx context.Context, sid, ctxID string, after uint64, deliver func(map[string][]string)) error {
	subject, err := native.SessionMailboxSubject(sid, ctxID)
	if err != nil {
		return err
	}
	tail, err := o.leader.LastBySubject(ctx, native.MailboxStream, subject)
	if errors.Is(err, bus.ErrNoMessage) || (err == nil && tail.Sequence <= after) {
		return nil
	}
	if err != nil {
		return err
	}
	stream, err := o.js.Stream(ctx, native.MailboxStream)
	if err != nil {
		return err
	}
	identity := stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	request, err := nativeChangeID()
	if err != nil {
		return err
	}
	reader, err := o.js.OrderedConsumer(ctx, native.MailboxStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: after + 1,
	})
	if err != nil {
		return err
	}
	previous := after
	for previous < tail.Sequence {
		msg, err := reader.Next(jetstream.FetchMaxWait(nativeMailboxWait))
		if err != nil {
			return fmt.Errorf("native sessions: read %s after %d to %d: %w", subject, previous, tail.Sequence, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		frame, err := native.BuildServiceFrame(native.ServiceFrame{
			Kind:         native.FrameKindCatchup,
			Stored:       native.StoredCopy{Subject: msg.Subject(), Sequence: meta.Sequence.Stream, StoredAt: meta.Timestamp, Headers: msg.Headers()},
			ReadStreamID: identity, RequestID: request, LastSequence: previous,
		})
		if err != nil {
			return err
		}
		deliver(frame.Map())
		previous = meta.Sequence.Stream
	}
	return nil
}

// contextLocked is the writer's record of sid's context ctxID, storing its authority parts on its
// first use.
func (o *NATSNativeOps) contextLocked(ctx context.Context, sid, ctxID string) (*nativeHead, error) {
	if c := o.contexts[sid+"/"+ctxID]; c != nil {
		return c, nil
	}
	projects := []string{o.cfg.Project}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, native.ProjectScopePerson, false, projects)
	if err != nil {
		return nil, err
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, ctxID, uint64(n))
		if err != nil {
			return nil, err
		}
		if _, err := o.heads.Put(ctx, key, part); err != nil {
			return nil, err
		}
	}
	c := &nativeHead{parts: uint64(len(parts))}
	o.contexts[sid+"/"+ctxID] = c
	return c, nil
}

// topicDigest stores topic's text under its digest's key of the context and answers the digest.
func (o *NATSNativeOps) topicDigest(ctx context.Context, sid, ctxID, topic string) (string, error) {
	d, err := native.TopicDigest(topic)
	if err != nil {
		return "", err
	}
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		return "", err
	}
	key, err := native.ContextTopicKey(sid, ctxID, d)
	if err != nil {
		return "", err
	}
	_, err = o.heads.Put(ctx, key, text)
	return d, err
}

// create stores the creation record in the context's empty head key.
func (o *NATSNativeOps) create(ctx context.Context, sid, ctxID string, c *nativeHead) error {
	key, err := native.ContextHeadKey(sid, ctxID)
	if err != nil {
		return err
	}
	value, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		return err
	}
	revision, err := o.heads.Create(ctx, key, value)
	if err != nil {
		return err
	}
	c.revision = revision
	_, err = o.landed(ctx, sid, ctxID, revision)
	return err
}

// write writes head conditional on the revision written last, and answers the sequence at which the
// bucket's source stored it in ENVOY_NOTIFICATIONS.
func (o *NATSNativeOps) write(ctx context.Context, sid, ctxID string, c *nativeHead, head listenerwire.CatchupContextHead) (uint64, error) {
	key, err := native.ContextHeadKey(sid, ctxID)
	if err != nil {
		return 0, err
	}
	value, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		return 0, err
	}
	revision, err := o.heads.Update(ctx, key, value, c.revision)
	if err != nil {
		return 0, err
	}
	c.revision, c.head = revision, &head
	return o.landed(ctx, sid, ctxID, revision)
}

// landed waits until ENVOY_NOTIFICATIONS holds the sourced head of the context at revision, read at
// the stream's leader, and answers its sequence.
func (o *NATSNativeOps) landed(ctx context.Context, sid, ctxID string, revision uint64) (uint64, error) {
	subject, err := native.ContextSubject(sid, ctxID)
	if err != nil {
		return 0, err
	}
	want := strconv.FormatUint(revision, 10)
	ticker := time.NewTicker(nativeHeadPoll)
	defer ticker.Stop()
	for {
		msg, err := o.leader.LastBySubject(ctx, bus.Stream, subject)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
		case err != nil:
			return 0, err
		default:
			if source := nats.Header(msg.Header).Get("Nats-Stream-Source"); nativeSourceRevision(source) == want {
				return msg.Sequence, nil
			}
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("native sessions: the sourced head of %s at revision %d: %w", subject, revision, context.Cause(ctx))
		case <-ticker.C:
		}
	}
}

// nativeSourceRevision is the source sequence a Nats-Stream-Source header names: its second field,
// the sequence of the key's write in the bucket's stream, which is the key's revision.
func nativeSourceRevision(header string) string {
	var fields [3]string
	n := 0
	start := -1
	for i := 0; i <= len(header) && n < len(fields); i++ {
		if i == len(header) || header[i] == ' ' {
			if start >= 0 {
				fields[n], n, start = header[start:i], n+1, -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	return fields[1]
}

// registrationStream is native.RegistrationStream of ENVOY_NOTIFICATIONS' identity now.
func (o *NATSNativeOps) registrationStream(ctx context.Context) (string, error) {
	stream, err := o.js.Stream(ctx, bus.Stream)
	if err != nil {
		return "", err
	}
	return native.RegistrationStream(stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey])
}

// nativeChangeID is 128 random bits as 32 lowercase hexadecimal characters.
func nativeChangeID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// NativeSessionsConfig is what NativeSessions needs: the session operations, the run's seed, from
// which each session draws its answers on a stream of its own, and the clock its transcripts read,
// nil for time.Now.
type NativeSessionsConfig struct {
	Ops  NativeSessionOps
	Seed int64
	Now  func() time.Time
}

// NativeSessions is the session driver on the native path (README.md, "The session driver"): each
// simulated session holds one context of the person scope of the project, which it registers
// through its head key, reads the copies of through its live subject in stored order, and receipts
// through its position, and it sends by a stored publish. A copy whose subject predecessor is past
// the last copy the context handled is read from the mailbox first, from the context's position
// through a short-lived reader closed at its captured tail.
type NativeSessions struct {
	cfg     NativeSessionsConfig
	now     func() time.Time
	readers chan struct{}

	mu            sync.Mutex
	closed        bool
	sessions      map[string]*nativeSession
	frames        []FrameTranscript
	registrations []RegistrationTranscript
}

var (
	_ Sessions           = (*NativeSessions)(nil)
	_ SessionConnections = (*NativeSessions)(nil)
)

// nativeSession is one running simulated session.
type nativeSession struct {
	id       string
	ctx      string
	instance string
	closer   func() error

	mu           sync.Mutex
	rng          interface{ Float64() float64 }
	draw         func() string
	policy       AnswerPolicy
	topics       []string
	registration NativeRegistration
	lastSeq      uint64
	revision     uint64
	repeats      uint64
	lastAnswer   time.Time
	gaps         GapTracker
}

// NewNativeSessions refuses a config with no operations or a zero seed.
func NewNativeSessions(cfg NativeSessionsConfig) (*NativeSessions, error) {
	switch {
	case cfg.Ops == nil:
		return nil, errors.New("native sessions: no session operations")
	case cfg.Seed == 0:
		return nil, errors.New("native sessions: the seed must not be zero")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &NativeSessions{cfg: cfg, now: now, readers: make(chan struct{}, nativeMailboxReaders), sessions: map[string]*nativeSession{}}, nil
}

func (s *NativeSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	if err := spec.Policy.Validate(); err != nil {
		return fmt.Errorf("native sessions: %s: %w", spec.ID, err)
	}
	ctxID, err := native.ContextID(spec.ID, native.ProjectScopePerson, false, []string{s.cfg.Ops.Project()})
	if err != nil {
		return fmt.Errorf("native sessions: %s: %w", spec.ID, err)
	}
	rng := profileRNG(s.cfg.Seed, "answers/"+spec.ID)
	sess := &nativeSession{id: spec.ID, ctx: ctxID, instance: spec.ID + "-" + strconv.FormatInt(s.now().UnixNano(), 36),
		policy: spec.Policy, topics: slices.Clone(spec.Topics)}
	sess.draw = func() string { return sess.policy.draw(rng) }
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return errors.New("native sessions: the driver is closed")
	case s.sessions[spec.ID] != nil:
		s.mu.Unlock()
		return fmt.Errorf("native sessions: %s is already running", spec.ID)
	}
	s.sessions[spec.ID] = sess
	s.mu.Unlock()
	if err := s.open(sess); err != nil {
		s.forget(spec.ID)
		return err
	}
	if err := s.register(ctx, sess, spec.Topics); err != nil {
		_ = sess.closer()
		s.forget(spec.ID)
		return err
	}
	if err := s.cfg.Ops.WritePresence(ctx, native.Presence{SessionID: spec.ID, ClientInstanceID: sess.instance, Plugin: "envoy-load-native", PluginVersion: "1"}); err != nil {
		_ = sess.closer()
		s.forget(spec.ID)
		return fmt.Errorf("native sessions: the presence of %s: %w", spec.ID, err)
	}
	return nil
}

func (s *NativeSessions) forget(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

// open opens sess's live subject; an absent session opens none, so it reads nothing.
func (s *NativeSessions) open(sess *nativeSession) error {
	sess.mu.Lock()
	absent := sess.policy.Absent
	sess.mu.Unlock()
	if absent {
		sess.closer = func() error { return nil }
		return nil
	}
	closer, err := s.cfg.Ops.Live(sess.id, sess.ctx, func(msg *nats.Msg) { s.deliver(sess, msg.Header) })
	if err != nil {
		return fmt.Errorf("native sessions: the live subject of %s: %w", sess.id, err)
	}
	sess.closer = closer
	return nil
}

// register commits sess's registration of topics and records its answer.
func (s *NativeSessions) register(ctx context.Context, sess *nativeSession, topics []string) error {
	reg, err := s.cfg.Ops.Register(ctx, sess.id, sess.ctx, topics)
	transcript := RegistrationTranscript{SessionID: sess.id, At: s.now().UTC(), Topics: slices.Clone(topics), Status: 200}
	if err != nil {
		transcript.Status, transcript.Err = 0, err.Error()
	}
	s.mu.Lock()
	s.registrations = append(s.registrations, transcript)
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("native sessions: register %s: %w", sess.id, err)
	}
	sess.mu.Lock()
	sess.registration, sess.topics = reg, slices.Clone(topics)
	sess.mu.Unlock()
	return nil
}

// deliver handles one frame of sess's context in stored order: a repeat it has handled is passed
// over, and a frame whose predecessor is past the last it handled waits until the mailbox's copies
// between them are read and handled.
func (s *NativeSessions) deliver(sess *nativeSession, headers map[string][]string) {
	frame, err := native.DecodeFrame(headers)
	if err != nil {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if frame.Sequence <= sess.lastSeq {
		sess.repeats++
		return
	}
	if frame.Kind == native.FrameKindRepublished && frame.LastSequence > sess.lastSeq {
		after := sess.lastSeq
		sess.mu.Unlock()
		err := s.readMailbox(context.Background(), sess, after)
		sess.mu.Lock()
		if err != nil || frame.Sequence <= sess.lastSeq {
			return
		}
	}
	s.handleLocked(sess, frame)
}

// readMailbox reads sess's mailbox after after, holding one of the driver's readers.
func (s *NativeSessions) readMailbox(ctx context.Context, sess *nativeSession, after uint64) error {
	s.readers <- struct{}{}
	defer func() { <-s.readers }()
	return s.cfg.Ops.ReadMailbox(ctx, sess.id, sess.ctx, after, func(headers map[string][]string) {
		frame, err := native.DecodeFrame(headers)
		if err != nil {
			return
		}
		sess.mu.Lock()
		defer sess.mu.Unlock()
		if frame.Sequence > sess.lastSeq {
			s.handleLocked(sess, frame)
		}
	})
}

// handleLocked handles frame, the next of sess's context: a copy is answered by the word the
// session's policy draws, and every answer but nak and silence writes the context's position; a
// registration marker writes a registered position. The caller holds sess.mu.
func (s *NativeSessions) handleLocked(sess *nativeSession, frame native.Frame) {
	position := native.NativePosition{
		MailboxStreamID: frame.MailboxStreamID, MailboxSubject: frame.Subject, MailboxSeq: frame.Sequence,
		RegistrationSeq: sess.registration.Seq, RegistrationStream: sess.registration.Stream, ReadSeq: frame.Sequence,
		Repeats: sess.repeats,
	}
	sess.lastSeq = frame.Sequence
	switch frame.Item.Type {
	case native.ItemTypeMarker:
		position.Outcome = native.OutcomeRegistered
		s.writePositionLocked(sess, position)
		return
	case native.ItemTypeGap:
		sess.gaps.RecordFrameGap(true)
		s.record(FrameTranscript{SessionID: sess.id, Subject: frame.Subject, StoredAt: frame.StoredAt(), ReceivedAt: s.now().UTC(), GapHeader: true})
		return
	case native.ItemTypeCopy:
	default:
		return
	}
	copied := frame.Item.Copy
	transcript := FrameTranscript{SessionID: sess.id, ReplySubject: frame.Subject, Subject: copied.OriginSubject, StreamID: copied.SourceStreamID,
		Delivered: 1, StoredAt: frame.StoredAt(), ReceivedAt: s.now().UTC(), GapHeader: frame.GapBefore != nil}
	if copied.SourceSeq != nil {
		transcript.StreamSeq = *copied.SourceSeq
	}
	sess.gaps.RecordFrameGap(frame.GapBefore != nil)
	if sess.policy.Silent {
		s.record(transcript)
		return
	}
	if wait := sess.policy.SlowInterval - s.now().Sub(sess.lastAnswer); sess.policy.SlowInterval > 0 && wait > 0 {
		time.Sleep(wait)
	}
	word := sess.draw()
	transcript.AnswerWord, transcript.AnsweredAt = word, s.now().UTC()
	sess.lastAnswer = transcript.AnsweredAt
	if word != bus.RelayReplyNak {
		position.SourceStreamID, position.SourceSeq, position.Outcome = copied.SourceStreamID, transcript.StreamSeq, native.OutcomeHandled
		if err := s.writePositionLocked(sess, position); err != nil {
			transcript.AnswerErr = err.Error()
		}
	}
	s.record(transcript)
}

// writePositionLocked writes position conditional on the revision sess wrote last. The caller holds
// sess.mu.
func (s *NativeSessions) writePositionLocked(sess *nativeSession, position native.NativePosition) error {
	revision, err := s.cfg.Ops.WritePosition(context.Background(), position, sess.revision)
	if err != nil {
		return err
	}
	sess.revision = revision
	return nil
}

func (s *NativeSessions) record(frame FrameTranscript) {
	s.mu.Lock()
	s.frames = append(s.frames, frame)
	s.mu.Unlock()
}

func (s *NativeSessions) session(id string) (*nativeSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil {
		return nil, fmt.Errorf("native sessions: %s is not running", id)
	}
	return sess, nil
}

// StopSession retires the session's context, as a native client's stop does, and closes its live
// connection.
func (s *NativeSessions) StopSession(ctx context.Context, sessionID string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	s.forget(sessionID)
	return errors.Join(s.cfg.Ops.Retire(ctx, sess.id, sess.ctx), sess.closer())
}

// FollowTopics registers the session's context again with topics, in place of its earlier ones.
func (s *NativeSessions) FollowTopics(ctx context.Context, sessionID string, topics []string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	return s.register(ctx, sess, topics)
}

func (s *NativeSessions) SendDirect(ctx context.Context, from, to, text string) error {
	return s.send(ctx, from, contracts.AgentSubject(s.cfg.Ops.Project(), to), text)
}

func (s *NativeSessions) SendRole(ctx context.Context, from, role, text string) error {
	return s.send(ctx, from, contracts.RoleTopicPrefix+role, text)
}

func (s *NativeSessions) PublishTopic(ctx context.Context, from, topic, text string) error {
	return s.send(ctx, from, topic, text)
}

// send stores text from session from on subject, an envelope naming its sender.
func (s *NativeSessions) send(ctx context.Context, from, subject, text string) error {
	if _, err := s.session(from); err != nil {
		return err
	}
	id, err := nativeChangeID()
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{
		"event_id": id, "source": "agent", "topic": subject, "source_session": from, "message": text,
		"sender": map[string]string{"session_id": from},
	})
	if err != nil {
		return err
	}
	_, err = s.cfg.Ops.Publish(ctx, subject, data)
	return err
}

func (s *NativeSessions) SetAnswerPolicy(sessionID string, policy AnswerPolicy) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	sess.policy = policy
	sess.mu.Unlock()
	return nil
}

func (s *NativeSessions) Transcripts() []FrameTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames)
}

func (s *NativeSessions) Registrations() []RegistrationTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.registrations)
}

// Close closes every session's live connection and retires none, as the run's end does.
func (s *NativeSessions) Close() error {
	s.mu.Lock()
	s.closed = true
	sessions := slices.Collect(maps.Values(s.sessions))
	s.sessions = map[string]*nativeSession{}
	s.mu.Unlock()
	var errs []error
	for _, sess := range sessions {
		errs = append(errs, sess.closer())
	}
	return errors.Join(errs...)
}

// DisconnectSession closes the session's live connection and keeps its context and position.
func (s *NativeSessions) DisconnectSession(_ context.Context, sessionID string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	return sess.closer()
}

// ReconnectSession opens the session's live subject again and reads its mailbox from its position
// through a short-lived reader closed at its captured tail.
func (s *NativeSessions) ReconnectSession(ctx context.Context, sessionID string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	if err := s.open(sess); err != nil {
		return err
	}
	sess.mu.Lock()
	after := sess.lastSeq
	sess.mu.Unlock()
	return s.readMailbox(ctx, sess, after)
}

// MoveSession is a reconnect: a native session holds no listener, so a move changes only its
// connection.
func (s *NativeSessions) MoveSession(ctx context.Context, sessionID, _ string) error {
	if err := s.DisconnectSession(ctx, sessionID); err != nil {
		return err
	}
	return s.ReconnectSession(ctx, sessionID)
}

// RegisterListener has nothing to record: a native session registers with no listener.
func (s *NativeSessions) RegisterListener(string, string, string) error { return nil }
