// Package store is a fan-out partition owner's hold on the stores: the owner key of envoy_fanout,
// the copy fence in ENVOY_NOTIFICATIONS that guards its control records and the mailbox fence in
// ENVOY_MAILBOXES that guards its copies, the state batches that carry the partition's state and
// checkpoint, the acknowledgement bound, and its liveness.
//
// # Acquisition
//
// A replica acquires a partition in ordered steps (Contender): it writes the owner key
// owner.<partition> at a term above the key's and above the term each fence's current version
// names, phase acquiring, so an owner key a restore of envoy_fanout took back below a later
// takeover's fences leaves no partition unowned; it installs that term's copy fence and mailbox
// fence, each by compare-and-set on its own subject's last sequence, with no Nats-Msg-Id and no
// TTL; and it writes the owner key active with both fence sequences, by compare-and-set on the
// revision it wrote. Only that activation makes an Owner, so nothing is processed before all three
// are installed. A contender that stops part way is superseded by the next one's higher term: its
// later fence installs find a higher term's version and are refused, and its activation finds the
// owner key moved and is refused. The read-once arm's router holds a slot of its own by the same
// steps (listenerwire.RouterSlot), with no mailbox fence.
//
// # Fences
//
// Each fence is one subject whose last sequence every write it guards expects, so a write under
// any version but the newest is refused. An owner deletes no copy-fence version: each leaves
// ENVOY_NOTIFICATIONS at the stream's age. ENVOY_MAILBOXES keeps every message without a TTL for
// ever, so the mailbox fence's versions are written in one order: before an owner stores a new
// version, it deletes every version older than the fence's current one, a former owner's leftover
// among them; then it stores; then it deletes the version it replaced, a refresh at once and a
// takeover's owner once the partition's first copy of its term is stored (Owner.CleanUpFence), so
// that delete's wait never delays the copy, and in any case before its next fence store. So a
// mailbox fence holds at most two versions at any read, and one from the end of that delete to the
// owner's next fence store. The owner deletes only by sequence ($JS.API.STREAM.MSG.DELETE), and
// only once a read at the stream's leader shows that sequence holding the fence's own subject and
// a fence version below the one it keeps or stores; it never purges, since NATS grants the delete
// for a whole stream, and the stream holds every other writer's messages beside the fence.
//
// # State batches and the acknowledgement bound
//
// An owner writes the partition's state and checkpoint in one NATS atomic batch on envoy_fanout's
// stream, each message conditional on the owner key's last sequence being the owner's revision, so
// a batch commits whole only while the owner key is the owner's. A repair after a recovery in place
// that writes more than maxRepairKeys keys (Owner.CommitRepair) sends batches of state alone first,
// each conditional the same way, and the checkpoint in its last batch with the rest of the state,
// so state and checkpoint are then not one batch, and no checkpoint lands before the state it
// covers. It never writes the owner key in a batch. It acknowledges a source only once a batch it
// committed carries a checkpoint at or past it, a source with no recipients included, so a source a
// new owner must process again stays on the partition's durable.
//
// # Copies and markers
//
// An owner's CopyWriter stores the copies and markers the protocol core owes into session
// mailboxes in ENVOY_MAILBOXES, each under envoy-fanout: and its deterministic copy or marker id,
// conditional on the owner's mailbox fence, with a 72-hour Nats-TTL and a header built from bounded
// fields alone, ENVOY_MAILBOXES' identity among them, which it reads at the owner's activation and
// after each writer hold. A duplicate answer counts as stored only once a read at the stream's
// leader finds the write's own message at the answered sequence; otherwise the write is stored
// again under a nonce whose own key of envoy_fanout, nonce.<partition>.<copy id>, the owner creates
// first and purges, by a marker that leaves after a second, once its checkpoint settles the source
// that owed the write, so no count of such nonces stalls a partition.
//
// # Full streams
//
// Each stream and bucket an owner writes has a byte limit of its own and discards new writes past
// it: a full stream answers a write with an error and stores nothing. A copy or marker a full
// stream refuses answers the refusal from its store, so the arm keeps the source unsettled under
// its copy id and stores it again, in source order, once the stream accepts: nothing is dropped,
// and the checkpoint stays below the first unsettled source. A fence store a full stream refuses
// waits rather than stops: it is made again each retry interval until it lands. A refresh waits so
// with the owner writing under the versions it holds meanwhile, so a refused copy-fence refresh
// keeps the copies going, and alerts once it has waited a day; a copy fence whose version leaves
// ENVOY_NOTIFICATIONS by age while it waits stops the owner. A contender whose install waits so
// activates only once both fences hold its versions.
//
// # Recovery
//
// A restore of ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES or envoy_fanout gives the restored stream a new
// identity and writes its recovery record into the stream's configuration before writers resume
// (RecoveryRecords, StreamRecords): the previous and new identities, the recovery id and
// restored_through, the restored stream's last sequence, at and below which every message keeps its
// sequence. The copy writer reads the chains of these records beside ENVOY_MAILBOXES' identity, at
// its owner's activation and after each writer hold, and takes the identity only where that
// stream's chain names it too. A position publication id names the identity
// of the stream that first stored its source, through ENVOY_NOTIFICATIONS' chain, so a rebuilt copy
// has the copy id it had before; a record read after a writer hold that the activation did not read
// stops the owner. At its activation an owner recovers (CopyWriter.Recover): it rebuilds from at or
// before the oldest source whose copies the restored mailbox stream may lack, never from a
// checkpoint newer than that stream, nor from an old source identity's checkpoint; stores a
// stream_replaced marker for a new identity of either stream, and a retention marker where
// retention passed the checkpoint, in each registered mailbox before any later copy; hands its arm
// each source of the rebuild in order; and stores rebuild_complete in each registered mailbox once
// the rebuild passes the restore boundary (CopyWriter.Rebuild). The core maps the agent-input cut
// through the same chain (Recovery.Chain).
//
// # Recovery points
//
// A partition's owner keeps a series of recovery points in envoy_fanout, from which a recovery after
// a restore of ENVOY_MAILBOXES picks where to start. Each is the head of a checkpoint the owner
// committed: the source the checkpoint names, or an open rebuild's progress, or its start before any
// progress, where that is lower (the rebuild in place's checkpoint names the source the owner had
// reached), with the open rebuild's floor (listenerwire.FanoutCheckpoint.OpenCopyFloorSeq). A held
// session or a backfill moves no point's head. Its key, PointKey, names the checkpoint's identity of
// ENVOY_MAILBOXES, the head's identity of ENVOY_NOTIFICATIONS and the checkpoint's covered copy
// sequence, the newest write of the partition in ENVOY_MAILBOXES under that identity, so a point
// whose covered copy sequence is at or below a restore's restored_through came after no write the
// restored stream lacks. The owner stores one point in each minute of its clock in which it commits,
// in the checkpoint's own state batch, or, where nothing is pending, at its checkpoint tick, alone
// in a batch of its own conditional on its revision as every state batch is; the router slot stores
// none. A point keeps its Nats-TTL of 24 hours, and the first in each hour of the owner's clock one
// of 96 hours, the oldest snapshot the default chooser restores, so a partition keeps 1,440 + 72.
//
// A mailbox restore chooses the newest point whose covered copy sequence is at or below its
// restored_through under the snapshot's mailbox identity. Its mapped source head is the global
// start, and the lower of its coverage and open-rebuild floor starts a stream-order mailbox walk.
// The walk makes one leader STREAM.MSG.GET with next_by_subj on the session-mailbox wildcard per
// message in that range, plus the end read. Each kept copy is taken as stored by its copy id,
// regardless of the order of the sources its mailbox records. An open rebuild persists that
// floor and a resumed rebuild walks from it through the current mailbox tail.
//
// A drain or backfill whose record is open, or whose last mailbox sequence is above the restore's
// tail, adds only its own context: its kept copies are read on that mailbox's subject from the
// record's first sequence, and that context alone re-decides from the writer's source start up to
// the global start before the global rebuild goes on. A settled record entirely at or below the
// tail adds nothing. A held context's kept-copy map lasts through the checkpoint that removes
// that existing hold; it is duplicate-suppression evidence, never a prerequisite for another
// mailbox's rebuild_complete or for the held session's ordered end phase.
//
// A snapshot older than every point starts before the first retained source and logs the
// partition, restored_through, oldest point and fallback floor. Expired copies do not widen that
// source window: ENVOY_NOTIFICATIONS' streamCfg.MaxAge and FanoutCopyTTL are both 72 hours;
// recoverFrom's retention floor excludes sources already gone under the stored-time gone rule.
// INFRA-7053 permits "A retry after the guaranteed window can be delivered again".
//
// # Context heads
//
// A context's state reaches the protocol core only through the head-record adapter (HeadRecords),
// from the heads of envoy_context_records that the bucket's source stores in ENVOY_NOTIFICATIONS.
// Before the core applies a registration whose head names no position, the owner confirms it on the
// registration's revision (Owner.ConfirmRegistration), the one write it makes to the bucket.
// A message on a head subject is a record only when its Nats-Stream-Source names the bucket's
// stream through an epoch's consumer and the head key it came from; a delete or purge marker is
// none. The epoch a head belongs to is the one whose consumer its header names, and the owner
// knows each epoch up to the one catch-up's rule gives it at its activation (ReadContextEpoch), 0
// read as the first; an unknown epoch makes the adapter reread the rule and holds only the head's
// session until the epoch is known. A context's scope, read_only and projects come from
// its authority parts, which carry no approve-only flag, since the context id hashes none, so a
// context's scope is never approve-only. The state the owner keeps of a context in envoy_fanout
// (ContextStateValue) holds its topics by digest and its authority by the count of its parts,
// and no ctx beside the one its key context.<partition>.<sid>.<ctx> names; a context whose head in force
// carries a loss mark is kept there with the status unknown, and whether the mark was kept or
// stale stays in the head records, where the follow state at an earlier position reads it.
//
// # Clock skew
//
// A replica's contenders, owners, writers' readings and router share one ClockSkew, which takes
// each STREAM.INFO they read at a stream's leader as a reading of the replica's clock against that
// leader's: the leader's time in the answer less the replica's clock at the request's midpoint.
// Past half of contracts.ClockSkewBound in magnitude the replica logs an alert. Past the bound every
// owner of the replica holds its writes: no copy, marker, state batch with its checkpoint, fence
// refresh, control record or registration confirmation is sent, each answers ErrClockSkewHold, no
// owner stops, and each source that owes one stays unsettled, until a later reading is below half
// the bound. The production service releases owned partitions on a hold instead of keeping them.
//
// # Liveness
//
// An owner renews its partition's liveness key each LivenessEvery on a goroutine beside its writes,
// which reads the owner's stop without the owner's lock, so no write that waits for its answer holds
// a renewal back past the key's age. Each renewal is a compare-and-set on the revision the owner's
// last renewal stored, so one that arrives late, held in the client while its connection was down
// or slow on its way, is refused once another replica wrote the key, and the owner it was refused
// for stops.
//
// # Stops
//
// A state batch that fails where a read finds its owner key moved, a fence write the owner cannot
// make for a cause other than room, a retirement request refused by its copy fence, an authority
// record, index, pass record or validation record with no answer within its wait, a liveness
// renewal refused while its key holds another owner's renewal or none, a refused activation and a
// restore read after a writer hold each stop the owner: it makes no further write, acknowledges
// nothing, renews nothing, ends the context its pulls run under, and answers a StopError from then
// on. A replica that is to own the partition again acquires it at a new term. A state batch that
// fails for any cause, its answer lost to a writer hold among them, and a control record the stream
// answers as a wrong last sequence stop the owner only once a read of its condition, the owner key
// or the copy fence, at its stream's leader finds another writer's record there
// (ErrWriteUnavailable). A fence refresh's store or read whose outcome is unknown, with no answer,
// lost with its connection or answered by no stream, is no refusal (R8) and stops nothing: the
// refresh reads the fence again after a retry interval with its locks let go
// (Owner.RefreshFences).
//
// # The expect-empty guard
//
// Each write that expects its subject to hold nothing, the owner key's create, a nonce key's
// create and each fence's first install, goes through bus.CreateIfAbsent, and each leader read
// whose "no message" answer starts such a write, the term marker's and the validation record's tip
// reads, goes on to the guard's reads (readLast). A fence-version read makes the same absence check
// (currentVersion). A record the stream's leader lists and cannot read writes nothing, answers
// ErrKeyUnavailable, and is counted on Config.Unreadable.
//
// # Request waits
//
// Each request a replica's contenders, owners, arms and router send on its storage connection
// waits for its answer a bound of its class, never a library default: a request the stream's
// leader drops, as an old leader does at a leader change and a stream with no leader does, then
// costs that bound, and the retry its caller makes lands within R5's 15 s resume. A takeover's
// writes, each attempt of the owner-key write, the activation's and every owner-key write after it,
// each fence install and each validation record, wait 1 s each, attempted again within the
// takeover's attempts; an owner-key write with no answer, which may have stored, is decided by a
// read of the key at envoy_fanout's leader. A refusal while another write of the subject is still
// being applied (JetStream 10164, server/jetstream_batching.go in nats-server v2.15.4) proves no
// other value, unlike a moved subject's 10071, so the writer waits a retry interval and reads and
// writes again within that second. The requests that open an activation's handles wait
// OpenRequestWait, and each arm opens the liveness bucket so at each round until one open succeeds.
// A copy or term marker waits 2 s, at least ten times the copy write's acknowledgement p99.9 that
// the deciding run measures at ten times the load, which must stay at or under 200 ms for that wait
// to stand: the partition's loop holds every later copy behind it, and a refused copy is stored
// again at the retry interval under the same copy id. A nonce key's create waits 2 s, and only the
// copy that needs the key waits on it. Each request of a state batch, its first message and its
// commit, waits 2 s: Owner.Run's commit, a drain's commit step and the fence refreshes wait on it,
// and maxAttempts batches with no answer take 10 s before the commit answers ErrWriteUnavailable.
// Each read of a stream's deleted list waits 2 s, every other request of the replica's storage
// client (StorageClient) and pinned client and each read of the expect-empty guard waits
// StorageRequestWait, and each request on a liveness key, both drains' among them, waits
// LivenessRequestWait.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// The times fan-out keeps: CheckpointEvery, LivenessEvery and FenceRefreshEvery are the defaults of
// an owner's Config fields, LivenessReadEvery of an arm's ContendEvery; DeleteTimeout is fixed.
const (
	// CheckpointEvery is how long an owner leaves its progress uncommitted at most: it commits a
	// state batch of its pending progress at this interval, and acknowledges a source only once a
	// batch it committed covers it.
	CheckpointEvery = time.Second
	// LivenessEvery is how often an owner renews its partition's liveness key, which its bucket
	// forgets seven seconds after the last write (topology.FanoutLivenessFixedSettings).
	LivenessEvery = 2 * time.Second
	// LivenessReadEvery is how often a contender reads each partition's liveness key. An owner that
	// crashes right after a renewal is seen within the bucket's seven seconds and one read, 8 s,
	// which leaves a takeover 7 s of the 15 s in which each partition of a lost replica resumes.
	LivenessReadEvery = time.Second
	// DeleteTimeout is how long a fence delete waits for its answer before it is sent again. An
	// answer slower than it counts as lost (MaxLostDeleteAnswers), so it must stay above the
	// latency of the stream's delete answers under peak load.
	DeleteTimeout = 700 * time.Millisecond
	// FenceRefreshEvery is how often an owner stores a new version of both fences, so the copy fence
	// never ages out of ENVOY_NOTIFICATIONS, whose age limit is 72 hours.
	FenceRefreshEvery = 24 * time.Hour
)

// MaxLostDeleteAnswers is how many fence deletes of one takeover attempt, or of one refresh, may
// each cost it a DeleteTimeout: deletes sent before a store, of a crashed owner's leftover, and
// deletes sent again because no answer came, together. The delete of the version a takeover's
// store replaced comes after the partition's first copy, and costs the takeover nothing. After an
// 8 s detection, the 15 s bound less 1.6 to 2.3 s for the takeover's other round trips, as
// measured at the benchmark rig's 45 ms round trip (its reads at the streams' leaders, its
// owner-key and fence writes, and its copy writer's and readers' openings), holds two whole
// DeleteTimeouts with at least 3 s to spare, so a takeover that meets a leftover and a lost answer
// still resumes within it.
// Past it NATS is not answering (ErrUnavailable): a delete before a store that gets no answer
// twice is past it, and the install stores nothing beside the version it could not delete.
const MaxLostDeleteAnswers = 2

// Why an owner stops, each a StopError's Cause.
var (
	// ErrStateWriteRefused is the stop at a state batch that failed where a read of the owner key
	// at envoy_fanout's leader found another revision or value there, or none.
	ErrStateWriteRefused = errors.New("store: a state batch was not committed")
	// ErrFenceWriteFailed is the stop at a fence write the owner could not make: a version it could
	// not store for a cause other than room, an older one it could not delete before storing, the
	// owner revision it could not confirm before the write or record after it, or a copy fence whose
	// version left ENVOY_NOTIFICATIONS by age while its refresh waited for room.
	ErrFenceWriteFailed = errors.New("store: a fence write failed")
	// ErrUnavailable is NATS not answering a takeover's or a refresh's fence deletes: more than
	// MaxLostDeleteAnswers of them came before a store or went unanswered. The fence write it ends
	// fails with it.
	ErrUnavailable = errors.New("store: NATS is unavailable")
	// ErrFenceRefused is the stop at a control record the stream refused because the owner's
	// copy-fence sequence is no longer current: a retirement request, or an authority change or pass
	// record.
	ErrFenceRefused = errors.New("store: the copy fence refused a control record")
	// ErrActivationRefused is the stop at a contender's activation: the owner key is no longer at
	// the revision the contender wrote, or the contender has not installed both fences. An owner
	// that held its slot in the phase damaged stops with it too where its write of the key active
	// finds the key moved (Owner.HoldDamaged).
	ErrActivationRefused = errors.New("store: the activation was refused")
	// ErrRestored is the stop at a restore since the owner's activation that left it no version to
	// write under or a stream under another identity than its writes need. Owner.checkFences and
	// checkOwnerKey answer it where a fence no longer holds the owner's own version or the owner key
	// no longer holds the owner's revision, as read by the copy writer's recovery in place from a
	// restore read after a writer hold (CopyWriter.RecoverInPlace), by partition 0's authority writer
	// where ENVOY_CONTROL took another identity (readControlIdentity) or, after a writer hold,
	// ENVOY_NOTIFICATIONS did (readNamesAfterHold), and by an owner that reads a writer hold outside a
	// copy writer's recovery (Owner.HoldsOwnerKey). A fence refresh answers it where the fence no
	// longer holds the owner's version (RefreshFences); a recovery at activation, where envoy_fanout
	// took another identity since the acquisition read it (CopyWriter.Recover); and a delete of a
	// mailbox-fence version, where ENVOY_MAILBOXES is under another identity than its owner's or
	// contender's (install, deleteOwed), which sends no delete. A contender's activation is refused
	// with it beside ErrActivationRefused where its state read finds envoy_fanout under another
	// identity (Contender.Activate). The replica that acquires the partition next recovers from the
	// restore at its activation.
	ErrRestored = errors.New("store: a stream was restored since the owner's activation")
	// ErrDamaged is the stop at a record of ENVOY_NOTIFICATIONS that the stream stores and cannot
	// load, or at partition 0's broken lead of ENVOY_CONTROL (DamagedError): the owner takes no
	// source past it, so nothing past it is decided as if it were absent. Its alert is only a
	// candidate for INFRA-7052's stream-damage entry, which confirms it under a writer hold before
	// any restore: fan-out starts no restore of its own. At a record, the owner records the stop in
	// its owner key, in the phase damaged, and holds its slot there, copying nothing and renewing
	// its liveness while its replica lives (Owner.stopAtDamage); whichever replica takes the slot
	// after a loss of that replica holds it there too, until a read of the record finds the damage
	// ended (Owner.HoldDamaged). At a broken lead, which no owner key records, the owner stops, and
	// a scan arm whose owner stopped so contends for the partition again only once a read of the
	// lead each DamageRelease finds it ended (DamageHold).
	ErrDamaged = errors.New("store: a stored record cannot be loaded")
	// ErrLeftByAge is the stop at a jump of the partition's durable past sources the partition never
	// decided that left the stream's front by age (Owner.ReadSkipped): the partition's next
	// activation recovers from below the stream's first sequence, behind a retention marker.
	ErrLeftByAge = errors.New("store: undecided sources left the stream by age")
	// ErrUnanswered is the stop at an authority record, the authority index, a pass record or a
	// validation record of partition 0's owner whose publish had no answer within its wait:
	// partition 0 copies no source past a pass that stored nothing, so an owner whose renewal went
	// on while those publishes went unanswered would hold a partition it copies nothing for. The
	// replica that takes the partition over writes them again.
	ErrUnanswered = errors.New("store: an authority write had no answer within its wait")
	// ErrLivenessLost is the stop at a liveness renewal its key refused, or that had no answer, where
	// a read of the key at its stream's leader finds another owner's renewal there, or none, the key
	// having aged out: another replica may be taking the partition over.
	ErrLivenessLost = errors.New("store: the liveness key no longer holds the owner's renewal")
	// ErrAbandoned is the stop of an owner whose arm's loop ended with an error that stopped
	// nothing (Owner.Abandon): nothing runs the partition after it, so the owner renews its liveness
	// no more, and another replica takes the partition once the key ages out.
	ErrAbandoned = errors.New("store: the owner's loop ended")
)

// ErrUndecided is wrapped by the error of a read whose answer decides nothing, so the caller reads
// again: a next read that returned no message (ReadNoMessage) where a bound the owner holds proves
// a message there, and a read that a conditional write refused or could not witness. At
// nats-server v2.15.4 a deposed stream leader answers leader reads with its older committed prefix
// for 10 to 20 seconds after it loses quorum, and the server answers "no message" for any error
// loading a message, not only for an absent one (jsMsgGetRequest, server/jetstream_api.go;
// getDirectRequest, server/stream.go).
var ErrUndecided = errors.New("store: the read decides nothing yet")

// ReadNoMessage reports whether err is that of a next read (bus.Client.NextBySubject) that returned
// no message: the leader's "no message", or a message the leader shows on the filter and cannot read
// (bus.ErrUnreadableSubject).
func ReadNoMessage(err error) bool {
	return errors.Is(err, bus.ErrNoMessage) || errors.Is(err, bus.ErrUnreadableSubject)
}

// DamagedError names damage the owner stopped at, by its Kind. DamageRecord is a record that the
// stream stores and no read returns: a delivery past it proves it committed, and two reads of it by
// its own sequence at least DamageRecheck apart answer no message while the stream's deleted list,
// read at its leader in an answer that reaches past it, does not list it; StreamID is the stream's
// identity in that reading. DamageLead is a lead of ENVOY_CONTROL over ENVOY_NOTIFICATIONS the write
// order makes impossible, at ENVOY_CONTROL's newest copy, Seq.
type DamagedError struct {
	Stream   string
	StreamID string
	Seq      uint64
	Kind     DamageKind
}

func (e *DamagedError) Error() string {
	if e.Kind == DamageLead {
		return fmt.Sprintf("store: %s's newest pass copy at %d leads ENVOY_NOTIFICATIONS by more than one pass, or over an empty pass subject, with no restore of ENVOY_NOTIFICATIONS since its newest pass", e.Stream, e.Seq)
	}
	return fmt.Sprintf("store: %s (identity %s) stores a record at %d that no read returns and its deleted list does not list", e.Stream, e.StreamID, e.Seq)
}

// ErrRecoverInPlace is wrapped by the error of each store of a copy writer that read a restore
// after a writer hold and has not recovered from it in place yet (CopyWriter.Restored,
// CopyWriter.RecoverInPlace). The owner does not stop: its source stays unsettled.
var ErrRecoverInPlace = errors.New("store: a stream was restored since the copy writer's last read; its owner recovers in place first")

// ErrSuperseded is wrapped by an error where a higher term holds the partition: the owner key moved
// past the revision a write named, or a fence holds a version of a higher term.
var ErrSuperseded = errors.New("store: a higher term holds the partition")

// ErrWriteUnavailable is wrapped by the error of an owner's write conditioned on the owner key's
// revision or on its copy fence, a checkpoint's state batch or a nonce purge that failed, or a
// control record the stream answered as a wrong last sequence (JetStream 10071 or 10164), where a
// read of the condition's subject at its stream's leader found the owner's own record there,
// maxAttempts times, or could not decide: neither that answer, which no server version tells apart
// from a fault, nor a batch with no answer proves that another writer moved the condition. Nothing
// more is written, the owner keeps its term and liveness, acknowledges nothing past its last
// committed checkpoint and does not stop, and the write is made again at its next cycle.
var ErrWriteUnavailable = errors.New("store: a conditional write failed while its condition held, or its condition could not be read")

// StopError is why an owner stopped, or why a contender's activation was refused. Cause is
// ErrStateWriteRefused, ErrFenceWriteFailed, ErrFenceRefused, ErrActivationRefused, ErrRestored,
// ErrDamaged, ErrLeftByAge, ErrUnanswered, ErrLivenessLost or ErrAbandoned, and Err what failed;
// errors.Is matches either.
type StopError struct {
	Partition uint32
	Term      uint64
	Cause     error
	Err       error
}

func (e *StopError) Error() string {
	return fmt.Sprintf("store: the owner of %s at term %d stopped: %v: %v", slotName(e.Partition), e.Term, e.Cause, e.Err)
}

// Unwrap is the stop's Cause and Err.
func (e *StopError) Unwrap() []error { return []error{e.Cause, e.Err} }

// OwnerKey is partition's owner key in topology.FanoutStateBucket (listenerwire.FanoutOwner).
func OwnerKey(partition uint32) string { return "owner." + listenerwire.PartitionToken(partition) }

// LivenessKey is partition's key in topology.FanoutLivenessBucket (listenerwire.FanoutLiveness).
func LivenessKey(partition uint32) string { return listenerwire.PartitionToken(partition) }

// WakeKey is the key in topology.FanoutStateBucket of the wakes partition's owner owes the session
// sid (listenerwire.FanoutWake): wake.<partition>.<h>, h the lowercase hexadecimal SHA-256 of sid,
// so the key's length does not grow with the session id's.
func WakeKey(partition uint32, sid string) string {
	sum := sha256.Sum256([]byte(sid))
	return WakePrefix(partition) + hex.EncodeToString(sum[:])
}

// WakePrefix is the start of each of partition's wake keys (WakeKey), which an owner's takeover
// reads with the partition's other state keys.
func WakePrefix(partition uint32) string {
	return "wake." + listenerwire.PartitionToken(partition) + "."
}

const wakeMarkerTTL = time.Second

// slotName is partition as a message names it.
func slotName(partition uint32) string {
	if partition == listenerwire.RouterSlot {
		return "the router"
	}
	return "partition " + strconv.FormatUint(uint64(partition), 10)
}

// Fence is one of an owner's fences as a write it guards names it: the write expects Seq to be the
// last sequence of Subject in Stream (Nats-Expected-Last-Subject-Sequence, with
// Nats-Expected-Last-Subject-Sequence-Subject naming Subject).
type Fence struct {
	Stream, Subject string
	Seq             uint64
}

// ControlFenceSubject is partition 0's control fence in ENVOY_CONTROL (topology.ControlStream),
// which guards its pass copies on ControlPassSubject, the leading copy of each pass record it
// stores before the pass record itself in ENVOY_NOTIFICATIONS.
const (
	ControlFenceSubject = topology.ControlFanoutPrefix + "fence.0"
	ControlPassSubject  = topology.ControlFanoutPrefix + "pass"
)
