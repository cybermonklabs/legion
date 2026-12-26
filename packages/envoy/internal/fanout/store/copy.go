package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// CopyTTL is the age of every session copy and marker fan-out stores, its Nats-TTL
// (native.FanoutCopyTTL), and WriterConfig.TTL's default: ENVOY_MAILBOXES has no age limit, so a
// message stored with no TTL stays for ever.
const CopyTTL = 72 * time.Hour

// ErrNoMailboxIdentity is wrapped by the error of a copy writer that could not read
// ENVOY_MAILBOXES' identity, which every copy and marker names in Envoy-Mailbox-Stream-Id: an
// owner that cannot read it writes nothing.
var ErrNoMailboxIdentity = errors.New("store: ENVOY_MAILBOXES' identity cannot be read")

// WriterConfig is what an owner's copy writer stores with.
type WriterConfig struct {
	// ContextCap is the deployment's context cap, which each copy's Envoy-Session-Contexts keeps
	// (native.FanoutCopyHeaderMaxBytes); required, from 1 to native.SessionContextsMaxIDs.
	ContextCap int
	// TTL is each session copy's and marker's Nats-TTL: 0 for CopyTTL, or a duration of at least a
	// second, the shortest a stream takes, which an adapter test sets short.
	TTL time.Duration
	// Records reads the chains of recovery records of fan-out's streams, which the writer reads at
	// its owner's activation and after each writer hold, beside ENVOY_MAILBOXES' identity; nil
	// reads them from each stream's status through the owner's storage connection
	// (StreamRecords).
	Records RecoveryRecords
}

// CopyWriter is an owner's writer of the copies and markers the protocol core owes into session
// mailboxes in ENVOY_MAILBOXES. Each write's header is built from bounded fields alone, by
// native.BuildFanoutCopyHeader for a copy and native.BuildFanoutMarkerHeader for a marker: its
// Nats-TTL, its Nats-Msg-Id envoy-fanout: and its copy or marker id, the owner's mailbox fence as
// its condition, and ENVOY_MAILBOXES' identity, with a copy's digest, origin and session contexts.
// Nothing of a source's header reaches a copy, and a copy's body is its source's body unchanged.
//
// The identity is read from ENVOY_MAILBOXES' metadata when the writer is made, at its owner's
// activation, and again before the next write after each possible writer hold: every reconnection
// of the storage connection, and every permissions violation the server reports on it
// (readAfterHold). The chains of recovery records of ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and
// envoy_fanout are read beside it, each time, and the identity is taken only where ENVOY_MAILBOXES'
// chain names it too, so the writer holds the record of the restore that gave it. A writer that
// cannot read them stores nothing. A record read after a writer
// hold that the writer did not read when it was made, a restore since its owner's activation, stops
// the owner (ErrRestored) before any later copy: the replica that acquires the partition next
// recovers from the restore at its activation (Recover, Rebuild). A copy's position publication id
// names the identity of the stream that first stored its source, through ENVOY_NOTIFICATIONS'
// chain (listenerwire.RecoveryChain.FirstStored), so a copy rebuilt after a restore has the copy
// id it had before.
//
// A duplicate answer names a stream-wide message id, not its subject or content. Only an exact
// sequence read that finds this mailbox and its expected identity confirms the copy. Any other
// read outcome leaves the source unsettled and the predecessor unchanged; the writer records a
// nonce before its first republish and keeps that nonce across retries and takeover. An
// unconfirmed nonced duplicate is reported and retried on a later turn under the same nonce.
// Only a read that finds another message counts as ForeignDuplicates.
// A source's Nats-Msg-Id that native.SourcePublicationID refuses counts as no id; its copy instead
// uses the source's stream position and increments MsgIDRefused once by that position.
//
// A copy or marker the stream refuses, ENVOY_MAILBOXES full among the causes, is Store's error:
// its caller keeps the source unsettled and stores the same write again, under the same id.
//
// Each write names, in Envoy-Mailbox-Predecessor, the message before it on its mailbox subject
// and that message's write time, and a write on a subject that holds no message names none; the
// header carries no condition, since a publish carries one subject condition and the mailbox fence
// keeps it. The writer alone writes a session mailbox, one write at a time. Since its most recent
// term marker there, the newest sequence it stored or confirmed as its own is the predecessor.
// A restore can replace that marker in the same owner's term and reuse lower sequences.
// An acknowledgement within contracts.PublishAckWindow gives its arrival time; a later one and
// every confirmed duplicate instead use the message's stored time read by sequence. A missed
// read stays undecided unless the stream's first sequence or deleted list proves the message
// expired, in which case its time is zero. Its first write to a mailbox in the term, and its first
// after a restore that gave ENVOY_MAILBOXES another identity, comes after a content-free term marker
// (native.MarkerTerm): the writer reads the subject's last message at the leader, at Q, and stores
// the marker expecting Q on the subject itself, under a nonce of its own, naming Q and Q's stored
// time, and takes only an acknowledgement that is not a duplicate. A deposed leader's older answer,
// a "no message" answer while the subject holds one among them, fails the marker's expectation, and
// the writer reads and stores again, so the term's first write names a predecessor the leader
// checked. A marker whose publish got no answer (a timeout, a reconnect, no responders) may still
// reach the stream later, so the writer keeps its Nats-Msg-Id until the mailbox has a tip, and its
// next read takes the subject's last message at the leader as the tip, storing no other marker,
// where that message is such a marker under the writer's identity. Every marker expects the last
// message its read found, never a marker the writer sent unanswered, so once one of those markers
// is stored the stream refuses the others: a lost answer adds no term marker to the mailbox. The
// marker holds no data and decides nothing, so it gives up the fence's condition.
type CopyWriter struct {
	owner  *Owner
	js     jetstream.JetStream
	client *bus.Client
	conn   *nats.Conn
	cfg    WriterConfig
	// records reads the chains of recovery records (WriterConfig.Records).
	records RecoveryRecords
	// ttl is the Nats-TTL each write carries in place of the builders' native.FanoutCopyTTL; "" for
	// that one.
	ttl string

	mu sync.Mutex
	// identity is ENVOY_MAILBOXES' identity as last read, "" where the last read failed; streams
	// are the chains of recovery records read with it, and reconnects and violation the storage
	// connection's marks of a writer hold at that read. tail is ENVOY_NOTIFICATIONS' information
	// read with them, which the recovery after that read takes (Recover, RecoverInPlace), nil once
	// taken.
	identity   string
	streams    recoveryStreams
	tail       *bus.StreamStatus
	reconnects uint64
	violation  error
	// restored is whether the last read after a writer hold found a restore the writer has not
	// recovered from in place (Restored, RecoverInPlace).
	restored bool
	// refusedThrough is the newest source position the writer counted in MsgIDRefused.
	refusedThrough protocol.Position
	// held are the copies the rebuild under way takes as stored, each sequence by copy id
	// (Recovery.held); nil outside a rebuild.
	held map[string]uint64
	// rebuildOwning is the source that owns the rebuild under way's writes as far as the rebuild
	// knows its end (Recovery.owning); 0 outside a rebuild.
	rebuildOwning uint64
	// replaced are, by mailbox, the stream_replaced marker the rebuild under way owes a context its
	// core did not hold as registered at the rebuild's start (StartRebuild); nil outside a rebuild.
	replaced map[string]Marker
	rebuilt  []string
	// tips are the newest messages stored or confirmed on each mailbox subject since its latest
	// term marker, including a marker after an in-place restore (tipOf).
	tips        map[string]mailboxTip
	unanswered  map[string][]string
	contextHeld map[string]map[string]uint64

	newestIdentity string
	newest         uint64

	foreignDuplicates     atomic.Uint64
	unconfirmedDuplicates atomic.Uint64
	msgIDRefused          atomic.Uint64
}

// CopyWriter is the owner's copy writer, which reads the chains of recovery records and then
// ENVOY_MAILBOXES' identity first: a configuration it cannot store with, chains it cannot read and
// an identity it cannot read (ErrNoMailboxIdentity) refuse it, so an owner with no identity writes
// nothing. The chains it reads are those its owner's activation recovers from (Recover).
func (o *Owner) CopyWriter(ctx context.Context, cfg WriterConfig) (*CopyWriter, error) {
	if o.cfg.Partition == listenerwire.RouterSlot {
		return nil, errors.New("store: the router writes no copy")
	}
	if _, err := native.FanoutCopyHeaderMaxBytes(cfg.ContextCap); err != nil {
		return nil, fmt.Errorf("store: a copy writer's context cap: %w", err)
	}
	if cfg.TTL != 0 && cfg.TTL < time.Second {
		return nil, fmt.Errorf("store: a copy writer's TTL is %s, below the second a stream takes", cfg.TTL)
	}
	w := &CopyWriter{owner: o, js: o.h.js, client: o.h.client, conn: o.h.js.Conn(), cfg: cfg, records: cfg.Records, unanswered: map[string][]string{}}
	if w.records == nil {
		w.records = StreamRecords(o.h.client)
	}
	if cfg.TTL != 0 && cfg.TTL != CopyTTL {
		w.ttl = cfg.TTL.String()
	}
	if err := w.readAfterHold(ctx); err != nil {
		return nil, err
	}
	return w, nil
}

// MailboxStreamID is the identity of ENVOY_MAILBOXES that the writer's next copy or marker names,
// read again first where the storage connection may have been held since the last read: the
// identity the owner's checkpoint records its copies under.
func (w *CopyWriter) MailboxStreamID(ctx context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.readAfterHold(ctx); err != nil {
		return "", err
	}
	return w.identity, nil
}

// NewestWrite is the identity of ENVOY_MAILBOXES the writer last stored under and the sequence of
// the newest copy or marker it stored, or confirmed as its own, under that identity; 0 before any.
// A writer that takes another identity after a restore starts again from 0.
func (w *CopyWriter) NewestWrite() (string, uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.newestIdentity, w.newest
}

func (w *CopyWriter) noteWriteLocked(seq uint64) {
	if w.newestIdentity != w.identity {
		w.newestIdentity, w.newest = w.identity, 0
	}
	w.newest = max(w.newest, seq)
}

// ForeignDuplicates counts duplicate answers whose exact read found another subject or identity.
// A missing or failed read is unconfirmed instead, even when the sequence has expired.
func (w *CopyWriter) ForeignDuplicates() uint64 { return w.foreignDuplicates.Load() }

// UnconfirmedDuplicates counts duplicate answers whose exact read did not identify any message.
func (w *CopyWriter) UnconfirmedDuplicates() uint64 { return w.unconfirmedDuplicates.Load() }

// MsgIDRefused is how many sources whose Nats-Msg-Id native.SourcePublicationID refuses the writer
// built copies of, each taking the source's stream position as its publication id: the count the
// series' msg_id_refused reads. A source counts once, by its position, however many copies of it
// the writer builds and stores again (countRefused).
func (w *CopyWriter) MsgIDRefused() uint64 { return w.msgIDRefused.Load() }

// countRefused counts the source at position in MsgIDRefused unless the writer counted it already.
// An owner writes the copies of its sources in their order, so a source at or below the newest one
// the writer counted on the same stream is one it counted, and the writer keeps that one alone.
func (w *CopyWriter) countRefused(position protocol.Position) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if position.StreamID == w.refusedThrough.StreamID && position.Seq <= w.refusedThrough.Seq {
		return
	}
	w.refusedThrough = position
	w.msgIDRefused.Add(1)
}

func (w *CopyWriter) rebuiltMarkerIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rebuilt
}

func (w *CopyWriter) setRebuilt(ids []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rebuilt = ids
}

// Store stores write, a copy or marker the protocol core owed, into its session mailbox, and
// answers the sequence of ENVOY_MAILBOXES that holds it. A copy copies src, the source at
// write.Source, whose stored subject is write.OriginSubject: its publication digest is computed
// from src's stated sender (native.StatedSender), its publication id (native.SourcePublicationID)
// of its position in the stream that first stored it (firstStored) and that subject, read for the
// digest alone. A marker is write's registration or repository_withheld marker; during a rebuild a
// registration marker is followed by the stream_replaced marker the rebuild owes its mailbox
// (StartRebuild). src owns the write: a nonce key the write needs settles with it, or, during a
// rebuild, with the later of it and the source past the rebuild's end (recordNonce, Recovery). A
// stopped owner stores nothing and answers its stop.
func (w *CopyWriter) Store(ctx context.Context, write protocol.Write, src protocol.Source) (uint64, error) {
	return w.storeOwned(ctx, write, src, src.Seq)
}

func (w *CopyWriter) storeOwned(ctx context.Context, write protocol.Write, src protocol.Source, owning uint64) (uint64, error) {
	switch write.Kind {
	case protocol.WriteCopy:
		mw, err := w.copyOf(ctx, write, src)
		if err != nil {
			return 0, err
		}
		mw.owning = owning
		return w.store(ctx, mw)
	case protocol.WriteMarker:
		m := markerOf(write)
		if ids := w.rebuiltMarkerIDs(); ids != nil && m.Kind == native.MarkerRegistration {
			m.RebuildPlace, m.RebuildRecoveryIDs = native.RebuildPlaceRebuilt, ids
		}
		seq, err := w.storeMarker(ctx, m, owning)
		if err != nil || write.Marker != native.MarkerRegistration {
			return seq, err
		}
		return seq, w.storeReplaced(ctx, write.Mailbox)
	}
	return 0, fmt.Errorf("store: a %s write goes to no session mailbox", write.Kind)
}

// Marker is a marker the writer stores into a session mailbox.
type Marker struct {
	// Kind is native.MarkerRegistration, native.MarkerRebuildComplete, or a session gap kind
	// (native.GapKindRetention, native.GapKindStreamReplaced, native.GapKindRepositoryWithheld).
	Kind    string
	Mailbox string
	// Registration is a registration marker's registration record, its position in
	// ENVOY_NOTIFICATIONS, and RegistrationOrigin and RegistrationRevision the registration identity
	// its head names (protocol.Write).
	Registration         protocol.Position
	RegistrationOrigin   string
	RegistrationRevision uint64
	// RecoveryID is a rebuild_complete marker's recovery.
	RecoveryID string
	// Gap is a gap marker's stream identity and the first sequence it covers.
	Gap protocol.Position
	// GapContext and GapLoss are a context_unknown gap marker's context and loss identity.
	GapContext string
	GapLoss    string
	// RebuildPlace and RebuildRecoveryIDs name a registration marker a rebuild stores
	// (native.FanoutMarker.RebuildPlace): native.RebuildPlaceEnd at the rebuild's end, before each
	// rebuild_complete, or native.RebuildPlaceRebuilt at the registration's own place in a rebuild
	// after a restore of ENVOY_MAILBOXES, with the recovery id of each rebuild_complete the rebuild
	// stores, in its order. Its id is then new for each rebuild and the same for each retry of it,
	// so it lands as a new message within ENVOY_MAILBOXES' duplicate window with no nonce, and a
	// rebuild stored again after a crash stores it once. Empty for every other marker.
	RebuildPlace       string
	RebuildRecoveryIDs []string
}

func markerOf(write protocol.Write) Marker {
	m := Marker{Kind: write.Marker, Mailbox: write.Mailbox}
	switch write.Marker {
	case native.MarkerRegistration:
		m.Registration, m.RegistrationOrigin, m.RegistrationRevision = write.Source, write.RegistrationOrigin, write.RegistrationRevision
	case native.GapKindContextUnknown:
		m.GapContext, m.GapLoss = write.GapContext, write.GapLoss
	default:
		m.Gap = write.Source
	}
	return m
}

// StoreMarker stores m into its mailbox, under the id native.FanoutMarkerID derives from its kind,
// its kind's inputs and its mailbox, so a marker stored again is the same message, and answers the
// sequence of ENVOY_MAILBOXES that holds it. A marker that names a position of ENVOY_NOTIFICATIONS,
// a registration marker its registration's pair and a repository_withheld or retention marker its
// gap's first sequence, names the identity that first stored that position, walking back through
// the writer's chain of recovery records (listenerwire.RecoveryChain.FirstStored), as a copy's
// publication id does; a registration marker names as the ENVOY_NOTIFICATIONS identity its pair was
// resolved under the chain's identity walked back the same way. So a rebuild that decides again a
// position a restore kept stores its marker under the id it was first stored under. A stopped owner
// stores nothing and answers its stop. No source owns the marker: a nonce key it needs settles one
// above the checkpoint in force, or, during a rebuild, past the rebuild's end.
func (w *CopyWriter) StoreMarker(ctx context.Context, m Marker) (uint64, error) {
	return w.storeMarker(ctx, m, 0)
}

func (w *CopyWriter) storeMarker(ctx context.Context, m Marker, owning uint64) (uint64, error) {
	return w.storeMarkerProgress(ctx, m, owning, RecipientWriter{}, RecipientCursor{})
}

func (w *CopyWriter) storeMarkerProgress(ctx context.Context, m Marker, owning uint64, writer RecipientWriter, cursor RecipientCursor) (uint64, error) {
	in := native.FanoutMarker{
		Kind:                 m.Kind,
		MailboxSubject:       m.Mailbox,
		SourceStreamID:       m.Registration.StreamID,
		SourceSeq:            m.Registration.Seq,
		RegistrationOrigin:   m.RegistrationOrigin,
		RegistrationRevision: m.RegistrationRevision,
		RecoveryID:           m.RecoveryID,
		GapStreamID:          m.Gap.StreamID,
		GapFirstSeq:          m.Gap.Seq,
		GapContext:           m.GapContext,
		GapLoss:              m.GapLoss,
		RebuildPlace:         m.RebuildPlace,
		RebuildRecoveryIDs:   m.RebuildRecoveryIDs,
		FencePartition:       uint64(w.owner.cfg.Partition),
	}
	switch m.Kind {
	case native.MarkerRegistration:
		pair, notifications, err := w.firstStoredIdentities(ctx, m.Registration)
		if err != nil {
			return 0, err
		}
		in.SourceStreamID, in.NotificationsStreamID = pair, notifications
	case native.GapKindRepositoryWithheld, native.GapKindRetention:
		first, err := w.firstStored(ctx, m.Gap)
		if err != nil {
			return 0, err
		}
		in.GapStreamID = first.StreamID
	}
	markerID, err := native.FanoutMarkerID(in)
	if err != nil {
		return 0, err
	}
	return w.store(ctx, mailboxWrite{
		mailbox: m.Mailbox,
		id:      markerID,
		owning:  owning,
		writer: writer,
		cursor: cursor,
		header: func(identity string, fenceSeq uint64, nonce string) (native.Headers, error) {
			in.MailboxStreamID, in.FenceSeq, in.Nonce = identity, fenceSeq, nonce
			return native.BuildFanoutMarkerHeader(in)
		},
		ours: func(msg bus.SubjectMessage) bool {
			rest, found := strings.CutPrefix(nats.Header(msg.Header).Get(jetstream.MsgIDHeader), native.FanoutMsgIDPrefix+markerID)
			return found && (rest == "" || strings.HasPrefix(rest, ":"))
		},
	})
}

// mailboxWrite is one copy or marker the writer stores: its mailbox, its id, the source of
// ENVOY_NOTIFICATIONS that owns it (0 for none), its header for an identity, a mailbox-fence
// sequence and a nonce ("" for none), its body, and whether a stored message is this write.
type mailboxWrite struct {
	mailbox string
	id      string
	owning  uint64
	writer RecipientWriter
	cursor RecipientCursor
	header  func(identity string, fenceSeq uint64, nonce string) (native.Headers, error)
	data    []byte
	ours    func(msg bus.SubjectMessage) bool
}

// copyOf is the copy write owes of src. Its position publication id names the identity of the
// stream that first stored src (firstStored). A Nats-Msg-Id of src's that
// native.SourcePublicationID refuses counts as none: the copy takes src's stream position as its
// publication id, and the writer counts src once (countRefused).
func (w *CopyWriter) copyOf(ctx context.Context, write protocol.Write, src protocol.Source) (mailboxWrite, error) {
	if src.Seq != write.Source.Seq {
		return mailboxWrite{}, fmt.Errorf("store: a copy of the source at %d is given the source at %d", write.Source.Seq, src.Seq)
	}
	first, err := w.firstStored(ctx, write.Source)
	if err != nil {
		return mailboxWrite{}, err
	}
	publication, refused := native.SourcePublicationID(nats.Header(src.Header).Get(jetstream.MsgIDHeader), first.StreamID, first.Seq)
	in := native.FanoutCopy{
		SourceSubject:   write.OriginSubject,
		SourceStreamID:  write.Source.StreamID,
		SourceSeq:       write.Source.Seq,
		Sender:          native.StatedSender(src.Data),
		PublicationID:   publication,
		OriginProject:   write.OriginProject,
		MailboxSubject:  write.Mailbox,
		SessionContexts: write.SessionContexts,
		ContextCap:      w.cfg.ContextCap,
		FencePartition:  uint64(w.owner.cfg.Partition),
	}
	digest, err := native.ComputePublicationDigest(in.Sender, in.PublicationID, in.SourceSubject)
	if err != nil {
		return mailboxWrite{}, fmt.Errorf("store: the publication digest of the source at %d: %w", write.Source.Seq, err)
	}
	if refused {
		w.countRefused(write.Source)
	}
	copyID, err := native.CopyID(digest, in.MailboxSubject)
	if err != nil {
		return mailboxWrite{}, fmt.Errorf("store: the copy id of the source at %d in %s: %w", write.Source.Seq, in.MailboxSubject, err)
	}
	return mailboxWrite{
		mailbox: write.Mailbox,
		id:      copyID,
		header: func(identity string, fenceSeq uint64, nonce string) (native.Headers, error) {
			in.MailboxStreamID, in.FenceSeq, in.Nonce = identity, fenceSeq, nonce
			return native.BuildFanoutCopyHeader(in)
		},
		data: src.Data,
		ours: func(msg bus.SubjectMessage) bool {
			return nats.Header(msg.Header).Get(native.HeaderPublicationDigest) == digest.String()
		},
	}, nil
}

// A nonce is persisted before its first republish and retained across every later attempt, so a
// lost acknowledgement or takeover cannot turn one logical copy into two nonce identities.
func (w *CopyWriter) store(ctx context.Context, mw mailboxWrite) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.owner.Err(); err != nil {
		return 0, err
	}
	if err := w.owner.cfg.ClockSkew.Held(); err != nil {
		return 0, err
	}
	if seq, ok := w.held[mw.id]; ok {
		return seq, nil
	}
	if seq, ok := w.contextHeld[mw.mailbox][mw.id]; ok {
		return seq, nil
	}
	nonce, recorded := w.owner.nonceFor(mw.id)
	seq, err := w.storeUnder(ctx, mw, nonce)
	if err == nil && recorded {
		w.owner.confirmNonce(mw.id)
	}
	if err == nil || !errors.Is(err, errDuplicateUnconfirmed) || recorded {
		return seq, err
	}
	owning := max(mw.owning, w.rebuildOwning)
	if nonce, err = w.owner.recordNonce(ctx, mw.id, id.New(), owning, mw.writer, mw.cursor); err != nil {
		return 0, err
	}
	if seq, err = w.storeUnder(ctx, mw, nonce); err == nil {
		w.owner.confirmNonce(mw.id)
	}
	return seq, err
}

// A duplicate that has not identified this copy can be republished only under its persisted nonce.
var errDuplicateUnconfirmed = fmt.Errorf("%w: the duplicate answer did not identify this copy", ErrUndecided)

func (w *CopyWriter) publish(ctx context.Context, pub *nats.Msg) (*jetstream.PubAck, error) {
	ctx, cancel := context.WithTimeout(ctx, copyRequestWait)
	defer cancel()
	return w.js.PublishMsg(ctx, pub)
}

// storeUnder publishes mw under nonce ("" for none), after reading ENVOY_MAILBOXES' identity again
// where a writer hold may have come since the last read, and answers the sequence that holds it.
// Only a matching exact-sequence read confirms a duplicate. A missing, failed or mismatched read
// cannot settle the source or move the mailbox tip, regardless of whether that sequence is gone.
func (w *CopyWriter) storeUnder(ctx context.Context, mw mailboxWrite, nonce string) (uint64, error) {
	if err := w.readAfterHold(ctx); err != nil {
		return 0, err
	}
	tip, err := w.tipOf(ctx, mw)
	if err != nil {
		return 0, err
	}
	header, err := mw.header(w.identity, w.owner.MailboxFence().Seq, nonce)
	if err != nil {
		return 0, err
	}
	h := nats.Header(header.Map())
	if w.ttl != "" {
		h.Set(native.HeaderNatsTTL, w.ttl)
	}
	if err := namePredecessor(h, tip); err != nil {
		return 0, err
	}
	pub := &nats.Msg{Subject: mw.mailbox, Header: h, Data: mw.data}
	if err := w.owner.h.mayServe(ctx); err != nil {
		return 0, err
	}
	published := w.owner.clock.Now()
	ack, err := w.publish(ctx, pub)
	if err != nil {
		return 0, fmt.Errorf("store: store %s on %s: %w", mw.id, mw.mailbox, bus.Reconnecting(err))
	}
	if ack.Stream != native.MailboxStream {
		return 0, fmt.Errorf("store: %s on %s was stored in %s, not %s", mw.id, mw.mailbox, ack.Stream, native.MailboxStream)
	}
	if !ack.Duplicate {
		w.tips[mw.mailbox] = w.acknowledgedTip(ack.Sequence, published)
		w.noteWriteLocked(ack.Sequence)
		return ack.Sequence, nil
	}
	msg, err := w.client.MessageAt(ctx, native.MailboxStream, ack.Sequence)
	switch {
	case err != nil:
		w.unconfirmedDuplicates.Add(1)
		w.owner.log.Warn("a duplicate answer could not be identified; the source stays unsettled until its persisted-nonce republish is confirmed",
			"mailbox", mw.mailbox, "copy_id", mw.id, "seq", ack.Sequence, "error", err)
		return 0, fmt.Errorf("store: read duplicate %s on %s at %d: %w: %w", mw.id, mw.mailbox, ack.Sequence, errDuplicateUnconfirmed, err)
	case msg.Subject == mw.mailbox && mw.ours(msg):
		// A copy a former owner stored, which this owner stores again, is a duplicate below the
		// term marker, which stays the newest message.
		if ack.Sequence >= tip.seq {
			w.tips[mw.mailbox] = mailboxTip{seq: ack.Sequence, unixMs: predecessorMillis(msg.Time)}
		}
		w.noteWriteLocked(ack.Sequence)
		return ack.Sequence, nil
	}
	w.foreignDuplicates.Add(1)
	return 0, fmt.Errorf("store: %s on %s at %d: %w", mw.id, mw.mailbox, ack.Sequence, errDuplicateUnconfirmed)
}

// mailboxTip is a message of a mailbox subject that a write names as its predecessor: its sequence
// and its write time in milliseconds since the Unix epoch; a zero seq is none.
type mailboxTip struct {
	seq      uint64
	unixMs   int64
	readBack bool
}

func (w *CopyWriter) acknowledgedTip(seq uint64, published time.Time) mailboxTip {
	arrived := w.owner.clock.Now()
	return mailboxTip{seq: seq, unixMs: predecessorMillis(arrived), readBack: arrived.Sub(published) > contracts.PublishAckWindow}
}

func predecessorMillis(at time.Time) int64 {
	ms := at.UnixMilli()
	if at.Nanosecond()%int(time.Millisecond) != 0 {
		ms++
	}
	return ms
}

func (w *CopyWriter) mailboxSequenceGone(ctx context.Context, seq uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gapReadWait)
	defer cancel()
	reply, err := w.conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+native.MailboxStream, []byte(`{"deleted_details":true}`))
	if err != nil {
		return false, fmt.Errorf("store: read the mailbox's expired sequences: %w", bus.Reconnecting(err))
	}
	var info struct {
		jetstream.StreamInfo
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return false, fmt.Errorf("store: decode the mailbox's expired sequences: %w", err)
	}
	if info.Error != nil {
		return false, fmt.Errorf("store: read the mailbox's expired sequences: %w", info.Error)
	}
	if info.Cluster == nil || info.Cluster.Leader == "" {
		return false, fmt.Errorf("store: %w: the mailbox's expired-sequence reading names no leader", ErrUndecided)
	}
	for _, peer := range info.Cluster.Replicas {
		if peer != nil && peer.Name == info.Cluster.Leader {
			return false, fmt.Errorf("store: %w: the mailbox's expired-sequence reading names another peer as leader", ErrUndecided)
		}
	}
	if info.Config.Metadata[bus.StreamIDMetadataKey] != w.identity {
		return false, fmt.Errorf("store: %w: the mailbox's identity changed during the expired-sequence read", ErrUndecided)
	}
	if seq < info.State.FirstSeq {
		return true, nil
	}
	for _, deleted := range info.State.Deleted {
		if deleted == seq {
			return true, nil
		}
	}
	return false, nil
}

// namePredecessor sets h's Envoy-Mailbox-Predecessor to tip, and sets none for no tip.
func namePredecessor(h nats.Header, tip mailboxTip) error {
	if tip.seq == 0 {
		return nil
	}
	value, err := native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: tip.seq, UnixMs: tip.unixMs})
	if err != nil {
		return fmt.Errorf("store: the predecessor %d: %w", tip.seq, err)
	}
	h.Set(native.HeaderMailboxPredecessor, value)
	return nil
}

// errTermMarkerRefused is a term marker store whose answer proves nothing of the tip it expected:
// a refusal of its expectation, or a duplicate answer. The writer reads the tip and stores again.
var errTermMarkerRefused = errors.New("store: the term marker's store proves no tip")

// tipOf names the newest write since mw's mailbox's latest term marker. An owner change or a
// mailbox identity change requires a new marker first; a refused marker is retried maxAttempts times.
func (w *CopyWriter) tipOf(ctx context.Context, mw mailboxWrite) (mailboxTip, error) {
	if tip, ok := w.tips[mw.mailbox]; ok {
		if tip.readBack {
			msg, err := w.client.MessageAt(ctx, native.MailboxStream, tip.seq)
			switch {
			case errors.Is(err, bus.ErrNoMessage):
				gone, readErr := w.mailboxSequenceGone(ctx, tip.seq)
				if readErr != nil {
					return mailboxTip{}, readErr
				}
				if !gone {
					return mailboxTip{}, fmt.Errorf("store: %w: the predecessor at %d has no stored-time answer", ErrUndecided, tip.seq)
				}
				tip.unixMs = 0
			case err != nil:
				return mailboxTip{}, fmt.Errorf("store: read the predecessor at %d: %w", tip.seq, err)
			case msg.Subject != mw.mailbox:
				return mailboxTip{}, fmt.Errorf("store: %w: the predecessor at %d belongs to %s, not %s", ErrUndecided, tip.seq, msg.Subject, mw.mailbox)
			default:
				tip.unixMs = predecessorMillis(msg.Time)
			}
			tip.readBack = false
			w.tips[mw.mailbox] = tip
		}
		return tip, nil
	}
	for range maxAttempts {
		tip, err := w.storeTermMarker(ctx, mw)
		if errors.Is(err, errTermMarkerRefused) {
			continue
		}
		if err != nil {
			return mailboxTip{}, err
		}
		if w.tips == nil {
			w.tips = map[string]mailboxTip{}
		}
		w.tips[mw.mailbox] = tip
		delete(w.unanswered, mw.mailbox)
		return tip, nil
	}
	return mailboxTip{}, fmt.Errorf("%w: the term marker on %s proved no tip in %d attempts", ErrUndecided, mw.mailbox, maxAttempts)
}

// storeTermMarker reads mw's mailbox subject's last message at the stream's leader, at Q (0 where
// the leader holds none). Where Q is a term marker the writer sent there with no answer
// (unansweredMarker), the stream stored it, and it is the tip, at its stored time. Otherwise it
// stores a term marker there expecting Q, under a fresh nonce, naming Q and its stored time, and
// answers the marker as the mailbox's tip, at the writer's clock when its acknowledgement arrived;
// a publish with no answer keeps the marker's Nats-Msg-Id for the next read. The read follows the
// guard's reader rule (readLast), so a mailbox the leader lists and cannot read stores no marker
// and answers ErrKeyUnavailable. A
// refused expectation, a wrong last sequence (JetStream 10071 or 10164), does not prove that
// another write landed, so the mailbox is read again: where its last message is this marker, under
// its own Nats-Msg-Id, the stream stored it and it is the tip, at its stored time; otherwise, and
// for a duplicate answer, the store is errTermMarkerRefused.
func (w *CopyWriter) storeTermMarker(ctx context.Context, mw mailboxWrite) (mailboxTip, error) {
	var expected mailboxTip
	last, found, err := readLast(ctx, w.owner.h, w.owner.log, native.MailboxStream, mw.mailbox, mw.mailbox)
	switch {
	case err != nil:
		return mailboxTip{}, fmt.Errorf("store: read the last message on %s for its term marker: %w", mw.mailbox, err)
	case found && w.unansweredMarker(mw.mailbox, last):
		return mailboxTip{seq: last.Sequence, unixMs: predecessorMillis(last.Time)}, nil
	case found:
		expected = mailboxTip{seq: last.Sequence, unixMs: predecessorMillis(last.Time)}
	}
	header, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind:            native.MarkerTerm,
		MailboxSubject:  mw.mailbox,
		MailboxStreamID: w.identity,
		ExpectedSeq:     expected.seq,
		Nonce:           id.New(),
	})
	if err != nil {
		return mailboxTip{}, err
	}
	h := nats.Header(header.Map())
	if w.ttl != "" {
		h.Set(native.HeaderNatsTTL, w.ttl)
	}
	if err := namePredecessor(h, expected); err != nil {
		return mailboxTip{}, err
	}
	pub := &nats.Msg{Subject: mw.mailbox, Header: h}
	if err := w.owner.h.mayServe(ctx); err != nil {
		return mailboxTip{}, err
	}
	published := w.owner.clock.Now()
	ack, err := w.publish(ctx, pub)
	var answered *jetstream.APIError
	if err != nil && !errors.As(err, &answered) {
		w.unanswered[mw.mailbox] = append(w.unanswered[mw.mailbox], h.Get(jetstream.MsgIDHeader))
	}
	var refused *jetstream.APIError
	switch {
	case errors.As(err, &refused) && (refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant):
		again, found, readErr := readLast(ctx, w.owner.h, w.owner.log, native.MailboxStream, mw.mailbox, mw.mailbox)
		switch {
		case readErr != nil:
			return mailboxTip{}, fmt.Errorf("store: read %s again after its term marker's refusal (%w): %w", mw.mailbox, err, readErr)
		case found && nats.Header(again.Header).Get(jetstream.MsgIDHeader) == h.Get(jetstream.MsgIDHeader):
			return mailboxTip{seq: again.Sequence, unixMs: predecessorMillis(again.Time)}, nil
		}
		return mailboxTip{}, fmt.Errorf("%w: %s's last sequence is no longer %d: %w", errTermMarkerRefused, mw.mailbox, expected.seq, err)
	case err != nil:
		return mailboxTip{}, fmt.Errorf("store: store the term marker on %s: %w", mw.mailbox, bus.Reconnecting(err))
	case ack.Stream != native.MailboxStream:
		return mailboxTip{}, fmt.Errorf("store: the term marker on %s was stored in %s, not %s", mw.mailbox, ack.Stream, native.MailboxStream)
	case ack.Duplicate:
		// Each publish takes a fresh nonce, so a duplicate answer names no store of this one, and the
		// leader checked no expectation for it.
		return mailboxTip{}, fmt.Errorf("%w: answered as a duplicate at %d", errTermMarkerRefused, ack.Sequence)
	}
	return w.acknowledgedTip(ack.Sequence, published), nil
}

func (w *CopyWriter) unansweredMarker(mailbox string, msg bus.SubjectMessage) bool {
	h := nats.Header(msg.Header)
	return h.Get(native.HeaderMailboxStreamID) == w.identity && slices.Contains(w.unanswered[mailbox], h.Get(jetstream.MsgIDHeader))
}

// readAfterHold reads the chains of recovery records, ENVOY_MAILBOXES' identity and
// ENVOY_NOTIFICATIONS' information again (readStreams) where the writer holds no identity, or where
// the storage connection may have been held since the last read: it reconnected, or the server
// reported a permissions violation on it other than the one it had reported then. It is the one
// read the writer makes at its owner's activation and after each writer hold, before its next
// write. A chain that holds a record the writer's last accepted read did not, a restore since then,
// leaves the writer with no identity and answers ErrRecoverInPlace, so it writes nothing until its
// owner recovers in place (RecoverInPlace). A read that fails leaves the writer with no identity,
// so it writes nothing until a read succeeds.
func (w *CopyWriter) readAfterHold(ctx context.Context) error {
	reconnects, violation := w.holdMarks()
	if w.identity != "" && reconnects == w.reconnects && violation == w.violation {
		return nil
	}
	w.identity = ""
	read, err := w.readStreams(ctx)
	if err != nil {
		return err
	}
	w.owner.ObserveNotifications(read.streams.notifications)
	if w.streams.read {
		if stream, link, ok := read.streams.newSince(w.streams); ok {
			w.restored = true
			return fmt.Errorf("%w: %s's recovery record %s, of the restore that gave it the identity %s, was read after a writer hold", ErrRecoverInPlace, stream, link.RecoveryID, link.To)
		}
	}
	w.identity, w.streams, w.tail, w.reconnects, w.violation = read.identity, read.streams, &read.tail, reconnects, violation
	return nil
}

// acceptRestore takes the chains of recovery records and ENVOY_MAILBOXES' identity, read now
// (readStreams), as the writer's, the restore Restored reported among them, so its next write names
// the identity they give, and as the identity its owner's fence deletes there are sent under. A
// restore that gave ENVOY_MAILBOXES another identity took the messages above its restored_through,
// so the writer forgets every mailbox's tip, and its next write to each comes after a term marker
// again.
func (w *CopyWriter) acceptRestore(ctx context.Context) error {
	reconnects, violation := w.holdMarks()
	w.identity = ""
	read, err := w.readStreams(ctx)
	if err != nil {
		return err
	}
	w.owner.ObserveNotifications(read.streams.notifications)
	if read.streams.mailboxes.Identity != w.streams.mailboxes.Identity {
		clear(w.tips)
	}
	w.owner.takeMailboxes(read.identity)
	w.identity, w.streams, w.tail, w.reconnects, w.violation, w.restored = read.identity, read.streams, &read.tail, reconnects, violation, false
	return nil
}

// streamsRead is one read of the chains of recovery records, ENVOY_MAILBOXES' identity and
// ENVOY_NOTIFICATIONS' information (readStreams).
type streamsRead struct {
	streams  recoveryStreams
	identity string
	tail     bus.StreamStatus
}

// readStreams reads the chains of recovery records (readRecoveryStreams), ENVOY_MAILBOXES' identity
// (readMailboxIdentity) and ENVOY_NOTIFICATIONS' information at its leader, all sent together, and
// answers once all have answered. It takes the identity only where the chain of ENVOY_MAILBOXES read
// beside it names the same one: a restore writes its record with the identity it gives, so that
// chain holds the record of the restore that gave the identity. Where they differ, a restore came
// between the reads, and it reads all again, maxAttempts times in all.
func (w *CopyWriter) readStreams(ctx context.Context) (streamsRead, error) {
	var differ error
	for range maxAttempts {
		var read streamsRead
		var streamsErr, identityErr, tailErr error
		var reads sync.WaitGroup
		reads.Go(func() { read.streams, streamsErr = readRecoveryStreams(ctx, w.records) })
		reads.Go(func() { read.identity, identityErr = readMailboxIdentity(ctx, w.owner.h) })
		reads.Go(func() { read.tail, tailErr = w.owner.h.status(ctx, bus.Stream, "") })
		reads.Wait()
		if err := errors.Join(streamsErr, identityErr, tailErr); err != nil {
			return streamsRead{}, err
		}
		if read.identity == read.streams.mailboxes.Identity {
			return read, nil
		}
		differ = fmt.Errorf("%s's identity read %q beside its chain of recovery records under %q", native.MailboxStream, read.identity, read.streams.mailboxes.Identity)
	}
	return streamsRead{}, fmt.Errorf("%w: a restore came between the reads of the chains of recovery records and of the identity they give, %d times: %w", ErrUndecided, maxAttempts, differ)
}

// holdMarks are the storage connection's marks of a writer hold (holdMarksOf).
func (w *CopyWriter) holdMarks() (uint64, error) {
	return holdMarksOf(w.conn)
}

// holdMarksOf are conn's marks of a writer hold: how often it reconnected, and the last permissions
// violation the server reported on it, nil for none.
func holdMarksOf(conn *nats.Conn) (uint64, error) {
	violation := conn.LastError()
	if !errors.Is(violation, nats.ErrPermissionViolation) {
		violation = nil
	}
	return conn.Stats().Reconnects, violation
}

// firstStored is position, a source's, in the identity of the stream that first stored the source,
// through ENVOY_NOTIFICATIONS' chain of recovery records (listenerwire.RecoveryChain.FirstStored),
// read again first where a writer hold may have come since the last read: the position the
// source's position publication id names.
func (w *CopyWriter) firstStored(ctx context.Context, position protocol.Position) (protocol.Position, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.readAfterHold(ctx); err != nil {
		return protocol.Position{}, err
	}
	return protocol.Position{StreamID: w.streams.notifications.FirstStored(position.StreamID, position.Seq), Seq: position.Seq}, nil
}

// firstStoredIdentities is the identity that first stored position and, walked back the same way,
// ENVOY_NOTIFICATIONS' identity, from the chain of recovery records read again first where a
// writer hold may have come since the last read.
func (w *CopyWriter) firstStoredIdentities(ctx context.Context, position protocol.Position) (string, string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.readAfterHold(ctx); err != nil {
		return "", "", err
	}
	chain := w.streams.notifications
	return chain.FirstStored(position.StreamID, position.Seq), chain.FirstStored(chain.Identity, position.Seq), nil
}

// readMailboxIdentity reads ENVOY_MAILBOXES' identity from its metadata
// (bus.StreamIDMetadataKey) through h, a reading of the replica's ClockSkew, refusing with
// ErrNoMailboxIdentity where the stream's information cannot be read or holds no stream identity.
func readMailboxIdentity(ctx context.Context, h handles) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, StorageRequestWait)
	defer cancel()
	status, err := h.status(ctx, native.MailboxStream, "")
	if err != nil {
		return "", fmt.Errorf("%w: read its information: %w", ErrNoMailboxIdentity, err)
	}
	identity := status.ID
	if !native.ValidStreamID(identity) {
		return "", fmt.Errorf("%w: its metadata holds %q under %s", ErrNoMailboxIdentity, identity, bus.StreamIDMetadataKey)
	}
	return identity, nil
}
