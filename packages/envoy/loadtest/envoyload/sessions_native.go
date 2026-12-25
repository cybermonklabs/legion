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
	"github.com/sjawhar/envoy/internal/contextstate"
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
	// Register commits a registration of the context, of the person scope of projects, accepting
	// topics: its head key's write as the catch-up service makes it, and answers the registration
	// once its sourced head landed.
	Register(ctx context.Context, sid, ctxID string, projects, topics []string) (NativeRegistration, error)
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

// NATSNativeOpsConfig keeps store access on each stream's owning account.
type NATSNativeOpsConfig struct {
	Live    func(sid, ctx string) (*nats.Conn, error)
	Stores  NativeStoreConnections
	Project string
}

// NATSNativeOps is NativeSessionOps on raw NATS calls and the native codecs.
type NATSNativeOps struct {
	cfg         NATSNativeOpsConfig
	js          jetstream.JetStream
	mailboxes   jetstream.JetStream
	leader      *bus.Client
	mailboxRead *bus.Client
	records     *bus.Client
	heads       jetstream.KeyValue
	origin      string

	mu       sync.Mutex
	contexts map[string]*nativeHead
}

// nativeHead is one context's head key as this writer last wrote it. mu orders the writes of one
// context, so that contexts register at once and each head's writes stay in revision order.
type nativeHead struct {
	mu       sync.Mutex
	parts    uint64
	revision uint64
	head     *listenerwire.CatchupContextHead
}

var _ NativeSessionOps = (*NATSNativeOps)(nil)

// NewNATSNativeOps refuses a missing live connection, owning-account connection or project.
func NewNATSNativeOps(cfg NATSNativeOpsConfig) (*NATSNativeOps, error) {
	switch {
	case cfg.Live == nil:
		return nil, errors.New("native sessions: no way to open a live connection")
	case cfg.Stores == nil:
		return nil, errors.New("native sessions: no store-account connections")
	case cfg.Project == "":
		return nil, errors.New("native sessions: no project")
	}
	for _, stream := range []string{bus.Stream, native.MailboxStream, "KV_" + native.ContextRecordsBucket, "KV_" + native.PositionsBucket, "KV_" + native.PresenceBucket} {
		if cfg.Stores(stream) == nil {
			return nil, fmt.Errorf("native sessions: no connection for %s's owning account", stream)
		}
	}
	js, err := jetstream.New(cfg.Stores(bus.Stream))
	if err != nil {
		return nil, err
	}
	headJS, err := jetstream.New(cfg.Stores("KV_" + native.ContextRecordsBucket))
	if err != nil {
		return nil, err
	}
	heads, err := headJS.KeyValue(context.Background(), native.ContextRecordsBucket)
	if err != nil {
		return nil, fmt.Errorf("native sessions: open %s: %w", native.ContextRecordsBucket, err)
	}
	headStream, err := headJS.Stream(context.Background(), "KV_"+native.ContextRecordsBucket)
	if err != nil {
		return nil, err
	}
	origin := headStream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(origin) {
		return nil, errors.New("native sessions: the context records stream has no valid identity")
	}
	mailboxes, err := jetstream.New(cfg.Stores(native.MailboxStream))
	if err != nil {
		return nil, err
	}
	return &NATSNativeOps{cfg: cfg, js: js, mailboxes: mailboxes,
		leader: &bus.Client{Conn: cfg.Stores(bus.Stream)}, mailboxRead: &bus.Client{Conn: cfg.Stores(native.MailboxStream)},
		records: &bus.Client{Conn: cfg.Stores("KV_" + native.ContextRecordsBucket)},
		heads:   heads, origin: origin, contexts: map[string]*nativeHead{}}, nil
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

func (o *NATSNativeOps) Register(ctx context.Context, sid, ctxID string, projects, topics []string) (NativeRegistration, error) {
	c := o.head(sid, ctxID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := o.storeAuthority(ctx, sid, ctxID, projects, c); err != nil {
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
		touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d, Follows: true}, B: before[d]})
	}
	for _, d := range slices.Sorted(maps.Keys(before)) {
		if !accepted[d] {
			touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d}, B: true})
		}
	}
	id, err := nativeChangeID()
	if err != nil {
		return NativeRegistration{}, err
	}
	follows := slices.Sorted(maps.Keys(accepted))
	captured := time.Now().UTC()
	mailboxes, err := o.mailboxes.Stream(ctx, native.MailboxStream)
	if err != nil {
		return NativeRegistration{}, err
	}
	mailboxInfo := mailboxes.CachedInfo()
	identity := listenerwire.CatchupHeadIdentity{Origin: o.origin}
	head := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: statusBefore,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: id, Identity: identity, Accepted: follows,
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: mailboxInfo.Config.Metadata[bus.StreamIDMetadataKey], Seq: mailboxInfo.State.LastSeq, At: captured},
		},
		Follows: follows,
		Change:  listenerwire.CatchupHeadChange{ID: id, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touches},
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
	commit := c.revision
	confirmed := head
	confirmed.Registration.Identity.Revision, confirmed.Change.Identity.Revision = &commit, &commit
	confirmed.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: stream}
	key, err := native.ContextHeadKey(sid, ctxID)
	if err != nil {
		return NativeRegistration{}, err
	}
	value, err := listenerwire.EncodeCatchup(confirmed)
	if err != nil {
		return NativeRegistration{}, err
	}
	revision, err := o.heads.Update(ctx, key, value, c.revision)
	// nats.go answers a refused update as ErrKeyRevisionMismatch whether the server refused it with
	// 10071 or, while the other update of the key was still being applied, with 10164, which
	// ErrKeyExists does not match.
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		stored, readErr := o.headAfter(ctx, key, c.revision)
		if readErr != nil {
			return NativeRegistration{}, readErr
		}
		current, decodeErr := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](stored.Data)
		if decodeErr != nil {
			return NativeRegistration{}, decodeErr
		}
		position := current.Registration.ContextRetirementPair
		if current.Registration.ID != id || current.Change.ID != id || position == nil || *position != (native.ContextRetirementPair{Seq: cut, Stream: stream}) {
			found := "no cut"
			if position != nil {
				found = "cut " + strconv.FormatUint(position.Seq, 10) + " on stream " + strconv.Quote(position.Stream)
			}
			return NativeRegistration{}, fmt.Errorf("native sessions: the confirmation of %s's registration %s at cut %d was refused (%w), "+
				"and its head at revision %d holds registration %s, change %s, %s instead",
				key, id, cut, err, stored.Sequence, current.Registration.ID, current.Change.ID, found)
		}
		revision, confirmed, err = stored.Sequence, current, nil
	}
	if err != nil {
		return NativeRegistration{}, err
	}
	c.revision, c.head = revision, &confirmed
	if _, err := o.landed(ctx, sid, ctxID, revision); err != nil {
		return NativeRegistration{}, err
	}
	return NativeRegistration{Seq: cut, Stream: stream}, nil
}

func (o *NATSNativeOps) Retire(ctx context.Context, sid, ctxID string) error {
	c := o.head(sid, ctxID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.head == nil {
		return fmt.Errorf("native sessions: %s/%s holds no registration to retire", sid, ctxID)
	}
	id, err := nativeChangeID()
	if err != nil {
		return err
	}
	head := *c.head
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Change = listenerwire.CatchupHeadChange{ID: id, Identity: listenerwire.CatchupHeadIdentity{Origin: o.origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	_, err = o.write(ctx, sid, ctxID, c, head)
	return err
}

func (o *NATSNativeOps) WritePosition(ctx context.Context, position native.NativePosition, revision uint64) (uint64, error) {
	return positions.UpdateNative(ctx, o.cfg.Stores("KV_"+native.PositionsBucket), position, revision)
}

func (o *NATSNativeOps) WritePresence(ctx context.Context, record native.Presence) error {
	_, err := presence.Write(ctx, o.cfg.Stores("KV_"+native.PresenceBucket), record.SessionID, record)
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
	tail, err := o.mailboxRead.LastBySubject(ctx, native.MailboxStream, subject)
	if errors.Is(err, bus.ErrNoMessage) || (err == nil && tail.Sequence <= after) {
		return nil
	}
	if err != nil {
		return err
	}
	stream, err := o.mailboxes.Stream(ctx, native.MailboxStream)
	if err != nil {
		return err
	}
	identity := stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	request, err := nativeChangeID()
	if err != nil {
		return err
	}
	reader, err := o.mailboxes.OrderedConsumer(ctx, native.MailboxStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: after + 1,
	})
	if err != nil {
		return err
	}
	defer func() {
		if info := reader.CachedInfo(); info != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), nativeMailboxWait)
			defer cancel()
			_ = o.mailboxes.DeleteConsumer(cleanup, native.MailboxStream, info.Name)
		}
	}()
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

// head is the writer's record of sid's context ctxID, made empty on its first use.
func (o *NATSNativeOps) head(sid, ctxID string) *nativeHead {
	o.mu.Lock()
	defer o.mu.Unlock()
	c := o.contexts[sid+"/"+ctxID]
	if c == nil {
		c = &nativeHead{}
		o.contexts[sid+"/"+ctxID] = c
	}
	return c
}

// storeAuthority stores the authority parts of sid's context ctxID, of the person scope of
// projects, before its first head. The caller holds c.mu.
func (o *NATSNativeOps) storeAuthority(ctx context.Context, sid, ctxID string, projects []string, c *nativeHead) error {
	if c.parts > 0 {
		return nil
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, native.ProjectScopePerson, false, projects)
	if err != nil {
		return err
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, ctxID, uint64(n))
		if err != nil {
			return err
		}
		if _, err := o.heads.Put(ctx, key, part); err != nil {
			return err
		}
	}
	c.parts = uint64(len(parts))
	return nil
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

// headAfter reads the newest head of key at the bucket's leader once its revision is above
// revision: a refusal with 10164 can reach the writer before the update that caused it is stored.
func (o *NATSNativeOps) headAfter(ctx context.Context, key string, revision uint64) (bus.SubjectMessage, error) {
	subject := "$KV." + native.ContextRecordsBucket + "." + key
	ticker := time.NewTicker(nativeHeadPoll)
	defer ticker.Stop()
	for {
		stored, err := o.records.LastBySubject(ctx, "KV_"+native.ContextRecordsBucket, subject)
		if err != nil || stored.Sequence > revision {
			return stored, err
		}
		select {
		case <-ctx.Done():
			return bus.SubjectMessage{}, fmt.Errorf("native sessions: the head of %s above revision %d: %w", key, revision, context.Cause(ctx))
		case <-ticker.C:
		}
	}
}

// landed waits until ENVOY_NOTIFICATIONS holds the sourced head of the context at revision, read at
// the stream's leader, and answers its sequence.
func (o *NATSNativeOps) landed(ctx context.Context, sid, ctxID string, revision uint64) (uint64, error) {
	subject, err := native.ContextSubject(sid, ctxID)
	if err != nil {
		return 0, err
	}
	ticker := time.NewTicker(nativeHeadPoll)
	defer ticker.Stop()
	next := uint64(0)
	for {
		msg, err := o.leader.NextBySubject(ctx, bus.Stream, subject, next)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
		case err != nil:
			return 0, err
		default:
			origin, ok := contextstate.ReadSourceOrigin(nats.Header(msg.Header).Get("Nats-Stream-Source"), "KV_"+native.ContextRecordsBucket, "")
			if ok && origin.Revision == revision {
				return msg.Sequence, nil
			}
			next = msg.Sequence + 1
			continue
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("native sessions: the sourced head of %s at revision %d: %w", subject, revision, context.Cause(ctx))
		case <-ticker.C:
		}
	}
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
// nil for time.Now. Registered and Retired, where set, take each context's committed registration,
// with what it follows, and each retirement's start: the harness's own record of who may receive
// a message (nativeLedger).
type NativeSessionsConfig struct {
	Ops        NativeSessionOps
	Seed       int64
	Now        func() time.Time
	Registered func(sid, ctx string, projects, follows []string, reg NativeRegistration)
	Retired    func(sid, ctx string, at time.Time)
}

// NativeSessions is the session driver on the native path (README.md, "The native driver"): each
// simulated session holds the contexts its spec names (one of the person scope of the project
// where it names none), which it registers through their head keys, reads the copies of through
// their live subjects in stored order, and receipts through their positions, and it sends by a
// stored publish. A copy whose subject predecessor is past the last copy the context handled is
// read from the mailbox first, from the context's position through a short-lived reader closed at
// its captured tail.
type NativeSessions struct {
	cfg     NativeSessionsConfig
	now     func() time.Time
	readers chan struct{}

	mu            sync.Mutex
	closed        bool
	sessions      map[string]*nativeSession
	frames        []FrameTranscript
	registrations []RegistrationTranscript
	stops         []StopTranscript
	resume        map[string]nativeResume
}

var (
	_ Sessions           = (*NativeSessions)(nil)
	_ SessionConnections = (*NativeSessions)(nil)
	_ workloadDriver     = (*NativeSessions)(nil)
)

// nativeSession is one running simulated session.
type nativeSession struct {
	id       string
	instance string

	mu           sync.Mutex
	draw         func() string
	policy       AnswerPolicy
	topics       []string
	contexts     []*nativeContext
	lastAnswer   time.Time
	gaps         GapTracker
	disconnected bool
}

// nativeContext is one context of a session: its id, its scope's projects, the subjects it follows
// beside its session's topics, its live subject's close, its registration in force and the last
// copy it handled.
type nativeContext struct {
	ctx          string
	projects     []string
	follows      []string
	closer       func() error
	registration NativeRegistration
	lastSeq      uint64
	revision     uint64
	repeats      uint64
}

// nativeResume is where a stopped session's context stopped reading: the last copy it handled,
// its position's revision and its repeats. The session's next run resumes the context there, as a
// client resumes, so that it reads no copy its previous run read and writes its position at the
// revision that run left.
type nativeResume struct {
	lastSeq, revision, repeats uint64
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
	return &NativeSessions{cfg: cfg, now: now, readers: make(chan struct{}, nativeMailboxReaders), sessions: map[string]*nativeSession{},
		resume: map[string]nativeResume{}}, nil
}

// contextsOf are the contexts spec names, or one of the person scope of the driver's project.
func (s *NativeSessions) contextsOf(spec SessionSpec) ([]*nativeContext, error) {
	wanted := spec.Contexts
	if len(wanted) == 0 {
		wanted = []SessionContext{{Projects: []string{s.cfg.Ops.Project()}}}
	}
	contexts := make([]*nativeContext, 0, len(wanted))
	for _, c := range wanted {
		projects := slices.Compact(slices.Sorted(slices.Values(c.Projects)))
		id, err := native.ContextID(spec.ID, native.ProjectScopePerson, false, projects)
		if err != nil {
			return nil, fmt.Errorf("native sessions: %s: %w", spec.ID, err)
		}
		if slices.ContainsFunc(contexts, func(o *nativeContext) bool { return o.ctx == id }) {
			return nil, fmt.Errorf("native sessions: %s names one context twice", spec.ID)
		}
		contexts = append(contexts, &nativeContext{ctx: id, projects: projects, follows: slices.Clone(c.Follows)})
	}
	return contexts, nil
}

func (s *NativeSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	if err := spec.Policy.Validate(); err != nil {
		return fmt.Errorf("native sessions: %s: %w", spec.ID, err)
	}
	contexts, err := s.contextsOf(spec)
	if err != nil {
		return err
	}
	rng := profileRNG(s.cfg.Seed, "answers/"+spec.ID)
	sess := &nativeSession{id: spec.ID, instance: spec.ID + "-" + strconv.FormatInt(s.now().UnixNano(), 36),
		policy: spec.Policy, topics: slices.Clone(spec.Topics), contexts: contexts}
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
	for _, c := range contexts {
		if r, ok := s.resume[spec.ID+"/"+c.ctx]; ok {
			c.lastSeq, c.revision, c.repeats = r.lastSeq, r.revision, r.repeats
		}
	}
	s.sessions[spec.ID] = sess
	s.mu.Unlock()
	fail := func(err error) error {
		s.closeLive(sess)
		s.forget(spec.ID)
		return err
	}
	for _, c := range contexts {
		if err := s.open(sess, c); err != nil {
			return fail(err)
		}
	}
	if err := s.register(ctx, sess, spec.Topics, contexts); err != nil {
		return fail(err)
	}
	if err := s.cfg.Ops.WritePresence(ctx, native.Presence{SessionID: spec.ID, ClientInstanceID: sess.instance, Plugin: "envoy-load-native", PluginVersion: "1"}); err != nil {
		return fail(fmt.Errorf("native sessions: the presence of %s: %w", spec.ID, err))
	}
	return nil
}

func (s *NativeSessions) forget(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

// open opens c's live subject; an absent session opens none, so it reads nothing.
func (s *NativeSessions) open(sess *nativeSession, c *nativeContext) error {
	sess.mu.Lock()
	absent := sess.policy.Absent
	sess.mu.Unlock()
	if absent {
		c.closer = func() error { return nil }
		return nil
	}
	closer, err := s.cfg.Ops.Live(sess.id, c.ctx, func(msg *nats.Msg) { s.deliver(sess, c, msg.Header) })
	if err != nil {
		return fmt.Errorf("native sessions: the live subject of %s/%s: %w", sess.id, c.ctx, err)
	}
	c.closer = closer
	return nil
}

// closeLive closes the live subject of each of sess's contexts that one opened.
func (s *NativeSessions) closeLive(sess *nativeSession) error {
	var errs []error
	for _, c := range sess.contexts {
		if c.closer != nil {
			errs = append(errs, c.closer())
		}
	}
	return errors.Join(errs...)
}

// register commits the registration of each of contexts, its follows beside topics, as one
// registration of the session, which the session's transcript records once.
func (s *NativeSessions) register(ctx context.Context, sess *nativeSession, topics []string, contexts []*nativeContext) error {
	var errs []error
	for _, c := range contexts {
		follows := append(slices.Clone(c.follows), topics...)
		reg, err := s.cfg.Ops.Register(ctx, sess.id, c.ctx, c.projects, follows)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.ctx, err))
			continue
		}
		sess.mu.Lock()
		c.registration = reg
		sess.mu.Unlock()
		if s.cfg.Registered != nil {
			s.cfg.Registered(sess.id, c.ctx, c.projects, follows, reg)
		}
	}
	err := errors.Join(errs...)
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
	sess.topics = slices.Clone(topics)
	sess.mu.Unlock()
	return nil
}

// deliver handles one frame of c in stored order: a repeat it has handled is passed over, and a
// frame whose predecessor is past the last it handled waits until the mailbox's copies between
// them are read and handled.
func (s *NativeSessions) deliver(sess *nativeSession, c *nativeContext, headers map[string][]string) {
	frame, err := native.DecodeFrame(headers)
	if err != nil {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if frame.Sequence <= c.lastSeq {
		c.repeats++
		return
	}
	if frame.Kind == native.FrameKindRepublished && frame.LastSequence > c.lastSeq {
		after := c.lastSeq
		sess.mu.Unlock()
		err := s.readMailbox(context.Background(), sess, c, after)
		sess.mu.Lock()
		if err != nil || frame.Sequence <= c.lastSeq {
			return
		}
	}
	s.handleLocked(sess, c, frame)
}

// readMailbox reads c's mailbox after after, holding one of the driver's readers.
func (s *NativeSessions) readMailbox(ctx context.Context, sess *nativeSession, c *nativeContext, after uint64) error {
	s.readers <- struct{}{}
	defer func() { <-s.readers }()
	return s.cfg.Ops.ReadMailbox(ctx, sess.id, c.ctx, after, func(headers map[string][]string) {
		frame, err := native.DecodeFrame(headers)
		if err != nil {
			return
		}
		sess.mu.Lock()
		defer sess.mu.Unlock()
		if frame.Sequence > c.lastSeq {
			s.handleLocked(sess, c, frame)
		}
	})
}

// handleLocked handles frame, the next of c: a copy is answered by the word the session's policy
// draws, and every answer but nak and silence writes the context's position; a registration
// marker writes a registered position. The caller holds sess.mu.
func (s *NativeSessions) handleLocked(sess *nativeSession, c *nativeContext, frame native.Frame) {
	position := native.NativePosition{
		MailboxStreamID: frame.MailboxStreamID, MailboxSubject: frame.Subject, MailboxSeq: frame.Sequence,
		RegistrationSeq: c.registration.Seq, RegistrationStream: c.registration.Stream, ReadSeq: frame.Sequence,
		Repeats: c.repeats,
	}
	c.lastSeq = frame.Sequence
	switch frame.Item.Type {
	case native.ItemTypeMarker:
		position.Outcome = native.OutcomeRegistered
		_ = s.writePositionLocked(c, position)
		return
	case native.ItemTypeGap:
		sess.gaps.RecordFrameGap(true)
		s.record(FrameTranscript{SessionID: sess.id, Context: c.ctx, Subject: frame.Subject, StoredAt: frame.StoredAt(), ReceivedAt: s.now().UTC(), GapHeader: true})
		return
	case native.ItemTypeCopy:
	default:
		return
	}
	copied := frame.Item.Copy
	transcript := FrameTranscript{SessionID: sess.id, Context: c.ctx, MailboxSeq: frame.Sequence, ReplySubject: frame.Subject, Subject: copied.OriginSubject,
		StreamID: copied.SourceStreamID, Delivered: 1, StoredAt: frame.StoredAt(), ReceivedAt: s.now().UTC(), GapHeader: frame.GapBefore != nil}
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
		if err := s.writePositionLocked(c, position); err != nil {
			transcript.AnswerErr = err.Error()
		}
	}
	s.record(transcript)
}

// writePositionLocked writes position conditional on the revision c wrote last. The caller holds
// its session's mu.
func (s *NativeSessions) writePositionLocked(c *nativeContext, position native.NativePosition) error {
	revision, err := s.cfg.Ops.WritePosition(context.Background(), position, c.revision)
	if err != nil {
		return err
	}
	c.revision = revision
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

// retire commits the retirement of sess's context c, first handing its start to Retired.
func (s *NativeSessions) retire(ctx context.Context, sess *nativeSession, c *nativeContext) error {
	if s.cfg.Retired != nil {
		s.cfg.Retired(sess.id, c.ctx, s.now().UTC())
	}
	return s.cfg.Ops.Retire(ctx, sess.id, c.ctx)
}

// StopSession retires each of the session's contexts, as a native client's stop does, and closes
// their live subjects. The stop's delete is its retirements' answer.
func (s *NativeSessions) StopSession(ctx context.Context, sessionID string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	s.forget(sessionID)
	began := s.now().UTC()
	var errs []error
	for _, c := range sess.contexts {
		errs = append(errs, s.retire(ctx, sess, c))
	}
	err = errors.Join(errs...)
	answer := StopAnswer{Status: 200, AnsweredAt: s.now().UTC(), TookMS: float64(s.now().Sub(began)) / float64(time.Millisecond)}
	if err != nil {
		answer.Status, answer.Err = 0, err.Error()
	}
	closed := s.closeLive(sess)
	sess.mu.Lock()
	s.mu.Lock()
	s.stops = append(s.stops, StopTranscript{SessionID: sess.id, ClientInstanceID: sess.instance, StartedAt: began, RoleHandBacks: []RoleHandBack{}, Delete: answer})
	for _, c := range sess.contexts {
		s.resume[sess.id+"/"+c.ctx] = nativeResume{lastSeq: c.lastSeq, revision: c.revision, repeats: c.repeats}
	}
	s.mu.Unlock()
	sess.mu.Unlock()
	return errors.Join(err, closed)
}

// FollowTopics registers each of the session's contexts again with topics beside its follows, in
// place of its earlier topics.
func (s *NativeSessions) FollowTopics(ctx context.Context, sessionID string, topics []string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	return s.register(ctx, sess, topics, sess.contexts)
}

// ReshapeContexts makes the running session's contexts those of spec: it retires each context
// spec no longer names, opens and registers each new one, and registers again each whose follows
// changed, keeping its topics.
func (s *NativeSessions) ReshapeContexts(ctx context.Context, spec SessionSpec) error {
	sess, err := s.session(spec.ID)
	if err != nil {
		return err
	}
	wanted, err := s.contextsOf(spec)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	topics, current := slices.Clone(sess.topics), sess.contexts
	sess.mu.Unlock()
	var kept, changed, added []*nativeContext
	for _, w := range wanted {
		i := slices.IndexFunc(current, func(c *nativeContext) bool { return c.ctx == w.ctx })
		switch {
		case i < 0:
			added = append(added, w)
		case slices.Equal(current[i].follows, w.follows):
			kept = append(kept, current[i])
		default:
			current[i].follows = w.follows
			kept, changed = append(kept, current[i]), append(changed, current[i])
		}
	}
	var errs []error
	for _, c := range current {
		if !slices.Contains(kept, c) {
			errs = append(errs, s.retire(ctx, sess, c))
			if c.closer != nil {
				errs = append(errs, c.closer())
			}
		}
	}
	for _, c := range added {
		errs = append(errs, s.open(sess, c))
	}
	sess.mu.Lock()
	sess.contexts = append(kept, added...)
	sess.mu.Unlock()
	if len(changed)+len(added) > 0 {
		errs = append(errs, s.register(ctx, sess, topics, append(changed, added...)))
	}
	return errors.Join(errs...)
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

// SetRegistrationInterval refuses an interval of 0 or less and otherwise keeps nothing: a native
// session registers only when the schedule registers it, and its presence is its liveness.
func (s *NativeSessions) SetRegistrationInterval(sessionID string, d time.Duration) error {
	if d <= 0 {
		return fmt.Errorf("native sessions: %s: the registration interval must be above 0", sessionID)
	}
	_, err := s.session(sessionID)
	return err
}

// BindRole is refused: a native run starts no role service, so its sessions hold no role.
func (s *NativeSessions) BindRole(_ context.Context, sessionID, role string) error {
	return fmt.Errorf("native sessions: %s cannot hold role %s: a native run starts no role service", sessionID, role)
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

// Stops are the stops of the record period, each with its retirements' answer as its delete.
func (s *NativeSessions) Stops() []StopTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stops)
}

// ResetRecords begins a new record period: the frames, registrations and stops so far are no
// longer the period's.
func (s *NativeSessions) ResetRecords() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames, s.registrations, s.stops = nil, nil, nil
}

// Close closes every session's live subjects and retires none, as the run's end does.
func (s *NativeSessions) Close() error {
	s.mu.Lock()
	s.closed = true
	sessions := slices.Collect(maps.Values(s.sessions))
	s.sessions = map[string]*nativeSession{}
	s.mu.Unlock()
	var errs []error
	for _, sess := range sessions {
		errs = append(errs, s.closeLive(sess))
	}
	return errors.Join(errs...)
}

// Abandon is Close, which retires nothing: the cluster ends with the Job.
func (s *NativeSessions) Abandon() { _ = s.Close() }

// Arrivals, driverLedger and connectionGapRecords are the records only an observer other than
// core reads, which a native run refuses (nativeRun): each is empty.
func (s *NativeSessions) Arrivals() []RelayFrameArrival { return []RelayFrameArrival{} }

func (s *NativeSessions) driverLedger() DriverLedger {
	return DriverLedger{Sessions: []LedgerSession{}, Roles: []LedgerRole{}}
}

func (s *NativeSessions) connectionGapRecords() ([]ConnectionGap, []SubscriptionDrop) {
	return []ConnectionGap{}, []SubscriptionDrop{}
}

// DisconnectSession closes the session's live subjects and keeps its contexts and positions.
func (s *NativeSessions) DisconnectSession(_ context.Context, sessionID string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	sess.disconnected = true
	sess.mu.Unlock()
	return s.closeLive(sess)
}

// Disconnected is whether the session's live subjects are closed by DisconnectSession.
func (s *NativeSessions) Disconnected(sessionID string) (bool, error) {
	sess, err := s.session(sessionID)
	if err != nil {
		return false, err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.disconnected, nil
}

// ReconnectSession opens each of the session's live subjects again and reads each context's
// mailbox from its position through a short-lived reader closed at its captured tail.
func (s *NativeSessions) ReconnectSession(ctx context.Context, sessionID string) error {
	sess, err := s.session(sessionID)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range sess.contexts {
		if err := s.open(sess, c); err != nil {
			errs = append(errs, err)
			continue
		}
		sess.mu.Lock()
		after := c.lastSeq
		sess.mu.Unlock()
		errs = append(errs, s.readMailbox(ctx, sess, c, after))
	}
	sess.mu.Lock()
	sess.disconnected = false
	sess.mu.Unlock()
	return errors.Join(errs...)
}

// MoveSession is a reconnect: a native session holds no listener, so a move changes only its
// connections.
func (s *NativeSessions) MoveSession(ctx context.Context, sessionID, _ string) error {
	if err := s.DisconnectSession(ctx, sessionID); err != nil {
		return err
	}
	return s.ReconnectSession(ctx, sessionID)
}

// RegisterListener has nothing to record: a native session registers with no listener.
func (s *NativeSessions) RegisterListener(string, string, string) error { return nil }

// contextsOfSession are the context ids of the running session id, nil where none runs.
func (s *NativeSessions) contextsOfSession(id string) []string {
	sess, err := s.session(id)
	if err != nil {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	ids := make([]string, len(sess.contexts))
	for i, c := range sess.contexts {
		ids[i] = c.ctx
	}
	return ids
}

// nativeHeadKeeper is session operations that keep each context's head key as their writer last
// wrote it (NATSNativeOps), which a snapshot holds and a warm start gives back, so a later write of
// the head stays conditional on the revision the restored bucket holds.
type nativeHeadKeeper interface {
	headState(sid, ctxID string) (revision, parts uint64, head []byte, err error)
	adoptHead(sid, ctxID string, revision, parts uint64, head []byte) error
}

func (o *NATSNativeOps) headState(sid, ctxID string) (uint64, uint64, []byte, error) {
	c := o.head(sid, ctxID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.head == nil {
		return 0, 0, nil, fmt.Errorf("native sessions: %s/%s holds no registration to keep", sid, ctxID)
	}
	head, err := listenerwire.EncodeCatchup(*c.head)
	return c.revision, c.parts, head, err
}

func (o *NATSNativeOps) adoptHead(sid, ctxID string, revision, parts uint64, head []byte) error {
	decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](head)
	if err != nil {
		return fmt.Errorf("native sessions: %s/%s's kept head: %w", sid, ctxID, err)
	}
	c := o.head(sid, ctxID)
	c.mu.Lock()
	c.revision, c.parts, c.head = revision, parts, &decoded
	c.mu.Unlock()
	return nil
}

// snapshotState is spec's running session as a snapshot keeps it (snapshotSession): its topics,
// and each context of spec with its registration in force, its head key and its reading.
func (s *NativeSessions) snapshotState(spec SessionSpec) (snapshotSession, error) {
	keeper, ok := s.cfg.Ops.(nativeHeadKeeper)
	if !ok {
		return snapshotSession{}, errors.New("native sessions: the session operations keep no head a snapshot can hold")
	}
	sess, err := s.session(spec.ID)
	if err != nil {
		return snapshotSession{}, err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if len(sess.contexts) != len(spec.Contexts) {
		return snapshotSession{}, fmt.Errorf("native sessions: %s runs %d contexts, and its spec names %d", spec.ID, len(sess.contexts), len(spec.Contexts))
	}
	state := snapshotSession{ID: spec.ID, Absent: sess.policy.Absent, Topics: slices.Clone(sess.topics)}
	for i, c := range sess.contexts {
		revision, parts, head, err := keeper.headState(spec.ID, c.ctx)
		if err != nil {
			return snapshotSession{}, err
		}
		state.Contexts = append(state.Contexts, snapshotContext{SessionContext: spec.Contexts[i], Ctx: c.ctx,
			RegistrationSeq: c.registration.Seq, RegistrationStream: c.registration.Stream,
			HeadRevision: revision, HeadParts: parts, Head: head, LastSeq: c.lastSeq, PositionRevision: c.revision, Repeats: c.repeats})
	}
	return state, nil
}

// adoptSession runs spec's session as state, a restored snapshot's, holds it, as a client that
// outlived fan-out's restart: each context with its registration in force, its head key and its
// reading, its live subject open unless it is absent, and each registration handed to Registered,
// with no registration, retirement or presence written, since the restored stores hold them.
func (s *NativeSessions) adoptSession(spec SessionSpec, state snapshotSession) error {
	keeper, ok := s.cfg.Ops.(nativeHeadKeeper)
	if !ok {
		return errors.New("native sessions: the session operations keep no head a warm start can give back")
	}
	if err := spec.Policy.Validate(); err != nil {
		return fmt.Errorf("native sessions: %s: %w", spec.ID, err)
	}
	contexts, err := s.contextsOf(spec)
	if err != nil {
		return err
	}
	if len(contexts) != len(state.Contexts) {
		return fmt.Errorf("native sessions: %s's spec names %d contexts, and its snapshot holds %d", spec.ID, len(contexts), len(state.Contexts))
	}
	for i, c := range contexts {
		kept := state.Contexts[i]
		if kept.Ctx != c.ctx {
			return fmt.Errorf("native sessions: %s's context %d is %s, and its snapshot holds %s", spec.ID, i, c.ctx, kept.Ctx)
		}
		if err := keeper.adoptHead(spec.ID, c.ctx, kept.HeadRevision, kept.HeadParts, kept.Head); err != nil {
			return err
		}
		c.registration = NativeRegistration{Seq: kept.RegistrationSeq, Stream: kept.RegistrationStream}
		c.lastSeq, c.revision, c.repeats = kept.LastSeq, kept.PositionRevision, kept.Repeats
	}
	rng := profileRNG(s.cfg.Seed, "answers/"+spec.ID)
	sess := &nativeSession{id: spec.ID, instance: spec.ID + "-" + strconv.FormatInt(s.now().UnixNano(), 36),
		policy: spec.Policy, topics: slices.Clone(state.Topics), contexts: contexts}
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
	for _, c := range contexts {
		if err := s.open(sess, c); err != nil {
			s.closeLive(sess)
			s.forget(spec.ID)
			return err
		}
	}
	if s.cfg.Registered != nil {
		for _, c := range contexts {
			s.cfg.Registered(spec.ID, c.ctx, c.projects, append(slices.Clone(c.follows), state.Topics...), c.registration)
		}
	}
	return nil
}
