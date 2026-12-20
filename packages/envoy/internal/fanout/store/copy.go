package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/softlimit"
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
	// its owner's activation and after each writer hold, before ENVOY_MAILBOXES' identity; nil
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
// envoy_fanout are read first, each time, so the identity is read only after the record of the
// restore that gave it. A writer that cannot read them stores nothing. A record read after a writer
// hold that the writer did not read when it was made, a restore since its owner's activation, stops
// the owner (ErrRestored) before any later copy: the replica that acquires the partition next
// recovers from the restore at its activation (Recover, Rebuild). A copy's position publication id
// names the identity of the stream that first stored its source, through ENVOY_NOTIFICATIONS'
// chain (listenerwire.RecoveryChain.FirstStored), so a copy rebuilt after a restore has the copy
// id it had before.
//
// A store answered as a duplicate counts as stored only once a read at the stream's leader of the
// answered sequence finds the write's own mailbox subject and its digest or marker identity.
// Otherwise the writer records a 128-bit nonce in its own key of envoy_fanout, which it creates
// first (nonce.go), stores the write again under its id and that nonce, and counts the event
// (ForeignDuplicates). A source's Nats-Msg-Id that native.SourcePublicationID refuses, one that is
// not UTF-8, counts as no id: the copy takes the source's stream position as its publication id,
// and the writer counts the source once, by that position (MsgIDRefused). A store refused for a
// passing cause (a full stream, no leader, no acknowledgement) answers its error, and its caller
// stores the same write again, under the same id, its source unsettled meanwhile. Its stores are
// serialized.
//
// Each store is admitted first through the owner's admission of ENVOY_MAILBOXES
// (Config.Mailboxes), by its stored size: a copy, a marker and a store again under a nonce as an
// ordinary write, which stops at the stream's soft limit, and the copy of a sender notice
// (protocol.Write.Settling) as a settling write from the stream's reserve. A write the admission
// refuses is not published, and Store answers the *softlimit.Refusal (softlimit.ErrRefused): its
// caller keeps the source unsettled, stores nothing of the partition past it but what may settle,
// and stores the same write again, under the same id, once a reading shows room. Each publication's
// answer goes back to the admission: an acknowledgement, or a duplicate answer verified as the
// write's own, as stored; a refusal by the stream, or a duplicate answer of another message, as not
// stored; and no answer as neither, so the write stays counted until its store again, under the
// same Nats-Msg-Id, takes its place.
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
	// are the chains of recovery records read before it, and reconnects and violation the storage
	// connection's marks of a writer hold at that read.
	identity   string
	streams    recoveryStreams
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

	foreignDuplicates atomic.Uint64
	msgIDRefused      atomic.Uint64
}

// CopyWriter is the owner's copy writer, which reads the chains of recovery records and then
// ENVOY_MAILBOXES' identity first: a configuration it cannot store with, chains it cannot read and
// an identity it cannot read (ErrNoMailboxIdentity) refuse it, so an owner with no identity writes
// nothing. The chains it reads are those its owner's activation recovers from (Recover).
func (o *Owner) CopyWriter(ctx context.Context, cfg WriterConfig) (*CopyWriter, error) {
	if o.cfg.Partition == RouterSlot {
		return nil, errors.New("store: the router writes no copy")
	}
	if _, err := native.FanoutCopyHeaderMaxBytes(cfg.ContextCap); err != nil {
		return nil, fmt.Errorf("store: a copy writer's context cap: %w", err)
	}
	if cfg.TTL != 0 && cfg.TTL < time.Second {
		return nil, fmt.Errorf("store: a copy writer's TTL is %s, below the second a stream takes", cfg.TTL)
	}
	w := &CopyWriter{owner: o, js: o.h.js, client: o.h.client, conn: o.h.js.Conn(), cfg: cfg, records: cfg.Records}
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

// ForeignDuplicates is how many stores of the writer's were answered as a duplicate of a message
// that is not their own, each of which it stored again under a nonce.
func (w *CopyWriter) ForeignDuplicates() uint64 { return w.foreignDuplicates.Load() }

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

// Store stores write, a copy or marker the protocol core owed, into its session mailbox, and
// answers the sequence of ENVOY_MAILBOXES that holds it. A copy copies src, the source at
// write.Source, whose stored subject is write.OriginSubject: its publication digest is computed
// from src's stated sender (native.StatedSender), its publication id (native.SourcePublicationID)
// of its position in the stream that first stored it (firstStored) and that subject, read for the
// digest alone. A marker is write's registration or repository_withheld marker. A stopped owner
// stores nothing and answers its stop.
func (w *CopyWriter) Store(ctx context.Context, write protocol.Write, src protocol.Source) (uint64, error) {
	switch write.Kind {
	case protocol.WriteCopy:
		mw, err := w.copyOf(ctx, write, src)
		if err != nil {
			return 0, err
		}
		return w.store(ctx, mw)
	case protocol.WriteMarker:
		return w.StoreMarker(ctx, markerOf(write))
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
}

// markerOf is the marker write owes: its registration record's, or the withheld source's
// repository_withheld marker.
func markerOf(write protocol.Write) Marker {
	m := Marker{Kind: write.Marker, Mailbox: write.Mailbox}
	if write.Marker == native.MarkerRegistration {
		m.Registration, m.RegistrationOrigin, m.RegistrationRevision = write.Source, write.RegistrationOrigin, write.RegistrationRevision
	} else {
		m.Gap = write.Source
	}
	return m
}

// StoreMarker stores m into its mailbox, under the id native.FanoutMarkerID derives from its kind,
// its kind's inputs and its mailbox, so a marker stored again is the same message, and answers the
// sequence of ENVOY_MAILBOXES that holds it. A registration marker names ENVOY_NOTIFICATIONS'
// identity in the writer's chain of recovery records as the one its pair was resolved under. A
// stopped owner stores nothing and answers its stop.
func (w *CopyWriter) StoreMarker(ctx context.Context, m Marker) (uint64, error) {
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
		FencePartition:       uint64(w.owner.cfg.Partition),
	}
	if m.Kind == native.MarkerRegistration {
		notifications, err := w.notificationsIdentity(ctx)
		if err != nil {
			return 0, err
		}
		in.NotificationsStreamID = notifications
	}
	markerID, err := native.FanoutMarkerID(in)
	if err != nil {
		return 0, err
	}
	// A registration marker and a repository_withheld marker name a source of
	// ENVOY_NOTIFICATIONS; another marker names none a nonce can settle with.
	var source uint64
	switch m.Kind {
	case native.MarkerRegistration:
		source = m.Registration.Seq
	case native.GapKindRepositoryWithheld:
		source = m.Gap.Seq
	}
	return w.store(ctx, mailboxWrite{
		class:   softlimit.Ordinary,
		mailbox: m.Mailbox,
		id:      markerID,
		source:  source,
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
// ENVOY_NOTIFICATIONS it names (0 for none), its admission class, its header for an identity, a
// mailbox-fence sequence and a nonce ("" for none), its body, and whether a stored message is this
// write.
type mailboxWrite struct {
	mailbox string
	id      string
	source  uint64
	class   softlimit.Class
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
	class := softlimit.Ordinary
	if write.Settling {
		class = softlimit.Settling
	}
	return mailboxWrite{
		class:   class,
		mailbox: write.Mailbox,
		id:      copyID,
		source:  write.Source.Seq,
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

// store stores mw: under its id, or under its id and the nonce a key of the partition holds for
// it; and, where a duplicate answer names a message that is not mw's own, under its id and a nonce
// whose key it creates first. It answers the sequence that holds mw. A copy a rebuild holds as
// stored in the restored mailbox stream (Recovery.held) is not stored again.
func (w *CopyWriter) store(ctx context.Context, mw mailboxWrite) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.owner.Err(); err != nil {
		return 0, err
	}
	if seq, ok := w.held[mw.id]; ok {
		return seq, nil
	}
	nonce, recorded := w.owner.nonceFor(mw.id)
	seq, err := w.storeUnder(ctx, mw, nonce)
	if err == nil || !errors.Is(err, errForeignDuplicate) || recorded {
		return seq, err
	}
	if nonce, err = w.owner.recordNonce(ctx, mw.id, id.New(), mw.source); err != nil {
		return 0, err
	}
	return w.storeUnder(ctx, mw, nonce)
}

// errForeignDuplicate is wrapped by the error of a store answered as a duplicate of a message that
// is not its own.
var errForeignDuplicate = errors.New("store: answered as a duplicate of a message that is not its own")

// storeUnder publishes mw under nonce ("" for none), after reading ENVOY_MAILBOXES' identity again
// where a writer hold may have come since the last read and admitting it through the owner's
// admission of ENVOY_MAILBOXES as mw's class says, and answers the sequence that holds it. A
// duplicate answer counts as stored only once a read at the stream's leader of the answered
// sequence finds mw's own mailbox subject and mw's digest or marker identity there; another
// message found at that sequence is errForeignDuplicate, counted. A stream answers a duplicate from
// the dedupe map of messages it stored, naming the sequence it stored the first at (nats-server
// v2.15.4, jetstream_batching.go), so that sequence is committed and a read that answers no message
// there decides nothing (ErrUndecided): mw stays unstored under its copy id, and its next store
// reads again.
func (w *CopyWriter) storeUnder(ctx context.Context, mw mailboxWrite, nonce string) (uint64, error) {
	if err := w.readAfterHold(ctx); err != nil {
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
	pub := &nats.Msg{Subject: mw.mailbox, Header: h, Data: mw.data}
	admitted, err := w.owner.cfg.Mailboxes.Admit(mw.class, h.Get(jetstream.MsgIDHeader), softlimit.StoredSize(pub.Subject, pub.Header, pub.Data))
	if err != nil {
		return 0, fmt.Errorf("store: store %s on %s: %w", mw.id, mw.mailbox, err)
	}
	ack, err := w.js.PublishMsg(ctx, pub)
	if err != nil {
		answer(admitted, err)
		return 0, fmt.Errorf("store: store %s on %s: %w", mw.id, mw.mailbox, bus.Reconnecting(err))
	}
	if ack.Stream != native.MailboxStream {
		admitted.NotStored()
		return 0, fmt.Errorf("store: %s on %s was stored in %s, not %s", mw.id, mw.mailbox, ack.Stream, native.MailboxStream)
	}
	if !ack.Duplicate {
		admitted.Stored()
		return ack.Sequence, nil
	}
	msg, err := w.client.MessageAt(ctx, native.MailboxStream, ack.Sequence)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return 0, fmt.Errorf("store: %w: the read of the message %s on %s was answered as a duplicate of, at %d, answered no message: %w", ErrUndecided, mw.id, mw.mailbox, ack.Sequence, err)
	case err != nil:
		return 0, fmt.Errorf("store: read the message %s on %s was answered as a duplicate of, at %d: %w", mw.id, mw.mailbox, ack.Sequence, err)
	case msg.Subject == mw.mailbox && mw.ours(msg):
		admitted.Stored()
		return ack.Sequence, nil
	}
	admitted.NotStored()
	w.foreignDuplicates.Add(1)
	return 0, fmt.Errorf("store: %s on %s at %d: %w", mw.id, mw.mailbox, ack.Sequence, errForeignDuplicate)
}

// readAfterHold reads the chains of recovery records and then ENVOY_MAILBOXES' identity again
// where the writer holds no identity, or where the storage connection may have been held since the
// last read: it reconnected, or the server reported a permissions violation on it other than the
// one it had reported then. It is the one read the writer makes at its owner's activation and after
// each writer hold, before its next write. A chain that holds a record the writer's last accepted
// read did not, a restore since then, leaves the writer with no identity and answers
// ErrRecoverInPlace, so it writes nothing until its owner recovers in place (RecoverInPlace). A
// read that fails leaves the writer with no identity, so it writes nothing until a read succeeds.
func (w *CopyWriter) readAfterHold(ctx context.Context) error {
	reconnects, violation := w.holdMarks()
	if w.identity != "" && reconnects == w.reconnects && violation == w.violation {
		return nil
	}
	w.identity = ""
	streams, err := readRecoveryStreams(ctx, w.records)
	if err != nil {
		return err
	}
	w.owner.ObserveNotifications(streams.notifications)
	if w.streams.read {
		if stream, link, ok := streams.newSince(w.streams); ok {
			w.restored = true
			return fmt.Errorf("%w: %s's recovery record %s, of the restore that gave it the identity %s, was read after a writer hold", ErrRecoverInPlace, stream, link.RecoveryID, link.To)
		}
	}
	identity, err := readMailboxIdentity(ctx, w.js)
	if err != nil {
		return err
	}
	w.identity, w.streams, w.reconnects, w.violation = identity, streams, reconnects, violation
	return nil
}

// acceptRestore takes the chains of recovery records and ENVOY_MAILBOXES' identity, read now, as
// the writer's, the restore Restored reported among them, so its next write names the identity
// they give.
func (w *CopyWriter) acceptRestore(ctx context.Context) error {
	reconnects, violation := w.holdMarks()
	w.identity = ""
	streams, err := readRecoveryStreams(ctx, w.records)
	if err != nil {
		return err
	}
	w.owner.ObserveNotifications(streams.notifications)
	identity, err := readMailboxIdentity(ctx, w.js)
	if err != nil {
		return err
	}
	w.identity, w.streams, w.reconnects, w.violation, w.restored = identity, streams, reconnects, violation, false
	return nil
}

// holdMarks are the storage connection's marks of a writer hold: how often it reconnected, and the
// last permissions violation the server reported on it, nil for none.
func (w *CopyWriter) holdMarks() (uint64, error) {
	violation := w.conn.LastError()
	if !errors.Is(violation, nats.ErrPermissionViolation) {
		violation = nil
	}
	return w.conn.Stats().Reconnects, violation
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

// notificationsIdentity is ENVOY_NOTIFICATIONS' identity in its chain of recovery records, read
// again first where a writer hold may have come since the last read.
func (w *CopyWriter) notificationsIdentity(ctx context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.readAfterHold(ctx); err != nil {
		return "", err
	}
	return w.streams.notifications.Identity, nil
}

// readMailboxIdentity reads ENVOY_MAILBOXES' identity from its metadata
// (bus.StreamIDMetadataKey), refusing with ErrNoMailboxIdentity where the stream's information
// cannot be read or holds no stream identity.
func readMailboxIdentity(ctx context.Context, js jetstream.JetStream) (string, error) {
	ctx, cancel := bounded(ctx, js)
	defer cancel()
	stream, err := js.Stream(ctx, native.MailboxStream)
	if err != nil {
		return "", fmt.Errorf("%w: read its information: %w", ErrNoMailboxIdentity, bus.Reconnecting(err))
	}
	identity := stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(identity) {
		return "", fmt.Errorf("%w: its metadata holds %q under %s", ErrNoMailboxIdentity, identity, bus.StreamIDMetadataKey)
	}
	return identity, nil
}
