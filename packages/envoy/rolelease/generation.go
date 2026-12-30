package rolelease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// The refusals of the move's steps. Each writes nothing; the move reads again or starts again.
var (
	ErrReadBehind = errors.New("rolelease: the read reflects a stream sequence below the one the step needs")
	ErrNotMoving  = errors.New("rolelease: the generation object is not in a move")
	// ErrStreamReplaced is a stamp of the generation that names another identity of the lease bucket or
	// the mailbox stream than this attempt read. The generation is given up: the next start raises.
	ErrStreamReplaced = errors.New("rolelease: a stream of the generation was replaced since its move began")
	// ErrStampChanged is a stamp of another value than the move's step before put: another helper is a
	// step ahead, or the object was written again. The attempt begins again.
	ErrStampChanged = errors.New("rolelease: the stamp holds another value than the move's step before put")
)

// StartAnswer is what one step of the generation start decides.
type StartAnswer string

// The start's answers. Serve serves the copy that the attempt read first; NotReady serves nothing
// until the role service's lost-answer window anchor holds the token that it names; Move makes the move
// from the copy read first; Fence puts probe and takes the fenced reads; Raise raises the
// generation by one Replace; ReadAgain asks for another read of stamp and raises nothing;
// NewAttempt begins a new attempt; NoObject serves nothing and writes nothing.
const (
	StartServe      StartAnswer = "serve"
	StartNotReady   StartAnswer = "not_ready"
	StartMove       StartAnswer = "move"
	StartFence      StartAnswer = "fence"
	StartRaise      StartAnswer = "raise"
	StartReadAgain  StartAnswer = "read_again"
	StartNewAttempt StartAnswer = "new_attempt"
	StartNoObject   StartAnswer = "no_object"
)

// StartDecision is one step of the start. Copy is the copy that the attempt read first, with its
// read token: the one served, moved from or raised from. Token is the read token whose anchor
// the role service must set up before a not-ready replica serves. Probe is a fence's put of probe, and
// Next is the body that a raise writes.
type StartDecision struct {
	Answer StartAnswer
	Copy   GenerationCopy
	Token  string
	Probe  *Batch
	Next   *GenerationBody
}

// LeaderRead is a leader-tested read of the lease bucket's stream: the last sequence that it
// reports, and whether the check of a reading of absence taken with it finds stamp absent.
type LeaderRead struct {
	LastSequence uint64
	StampAbsent  bool
}

// StartReads is one attempt of the start: its reads in the order that it takes them. First is the
// object's copy; Leader the leader-tested stream read taken after it; Stamp a read of stamp, whose
// Entry.UpTo is the last sequence that its answer reports, with Found false for a 404; Streams the
// present identities of both streams, each from a leader-tested read, empty where it gave none; and
// Second the object read again. A nil copy is an object that is missing or cannot be read.
type StartReads struct {
	First   *GenerationCopy
	Leader  LeaderRead
	Stamp   KeyRead
	Streams StreamIdentities
	Second  *GenerationCopy
}

// FencedReads is the fenced half of an attempt, after the put of probe that the stream
// acknowledged at Probe: First, the copy of the attempt's first read; Stamp, a read of stamp;
// Absence, the check of a reading of absence taken for a 404 of that read (zero where none was
// taken); Streams, both identities read again; and Again, the object read again, nil where it is
// missing or cannot be read.
type FencedReads struct {
	First   GenerationCopy
	Probe   uint64
	Stamp   KeyRead
	Absence LeaderRead
	Streams StreamIdentities
	Again   *GenerationCopy
}

// DecideStart decides one attempt of the start from its reads and anchor, the read token whose
// lost-answer window anchor the role service holds ("" for none). A missing or unreadable object serves
// nothing and writes nothing. A second object read with another token, and an identity that was not
// read, begin a new attempt. It counts the bucket's stamp only from a read whose reported last sequence
// is at least the leader read's, and its absence only by the leader read's check; any other stamp read
// asks for another read.
//
// Then it decides on the first copy. A stamp of the copy's own generation that names another stream
// than a present one fences the attempt with the put of probe, whatever the object's state: a lease that
// was copied or served there can hold a position above the new stream's end. A stamp of an earlier
// generation gives no such fence, since the move that follows writes its own. Otherwise a moving object
// makes the move, a serving one whose stamp the bucket holds serves by ServeFrom's anchor rule, and a
// serving one with a different or absent stamp fences too.
func DecideStart(reads StartReads, anchor string) (StartDecision, error) {
	first, second := reads.First, reads.Second
	switch {
	case first == nil || second == nil:
		return StartDecision{Answer: StartNoObject}, nil
	case second.Token != first.Token || !reads.Streams.known():
		return StartDecision{Answer: StartNewAttempt}, nil
	}
	stamp, confirmed, err := confirmStamp(reads.Stamp, reads.Leader, reads.Leader.LastSequence)
	switch {
	case err != nil:
		return StartDecision{}, err
	case !confirmed:
		return StartDecision{Answer: StartReadAgain}, nil
	case stamp != nil && stamp.replaced(first.Body.Generation, reads.Streams):
	case first.Body.State == GenerationMoving:
		return StartDecision{Answer: StartMove, Copy: *first}, nil
	case stamp != nil && sameStamp(*first, *stamp):
		return ServeFrom(*first, anchor), nil
	}
	probe := ProbePut()
	return StartDecision{Answer: StartFence, Copy: *first, Probe: &probe}, nil
}

// DecideFencedStart decides the fenced reads of an attempt. It counts a stamp read only where its
// reported last sequence is at least the probe put's acknowledged sequence, and a 404 as absence
// only by a check of a reading of absence at or above it; any other read, and an identity that was not
// read, ask for another read. An attempt whose difference is gone begins anew, as does one whose object
// reads at another token. Otherwise it raises: one Replace of the first copy, conditional on its token,
// to that generation plus 1, moving, with from and stamp cleared. The recovery id is
// stream-identity:<the present lease identity>:<the present mailbox identity>:<the first copy's token>
// where the fenced stamp is of the first copy's generation and names another stream, and otherwise
// lease-bucket:<the fenced stamp, or none>:<the first copy's token>. At MaxGeneration it raises nothing:
// ErrGenerationExhausted.
func DecideFencedStart(f FencedReads) (StartDecision, error) {
	stamp, confirmed, err := confirmStamp(f.Stamp, f.Absence, f.Probe)
	if err != nil {
		return StartDecision{}, err
	}
	replaced := stamp != nil && stamp.replaced(f.First.Body.Generation, f.Streams)
	switch {
	case !confirmed || !f.Streams.known():
		return StartDecision{Answer: StartReadAgain}, nil
	case !replaced && (f.First.Body.State == GenerationMoving || stamp != nil && sameStamp(f.First, *stamp)):
		return StartDecision{Answer: StartNewAttempt}, nil
	case f.Again == nil:
		return StartDecision{Answer: StartNoObject}, nil
	case f.Again.Token != f.First.Token:
		return StartDecision{Answer: StartNewAttempt}, nil
	}
	cause := "lease-bucket:none"
	switch {
	case replaced:
		cause = "stream-identity:" + f.Streams.Lease + ":" + f.Streams.Mailbox
	case stamp != nil:
		cause = "lease-bucket:" + stamp.String()
	}
	raised, err := generationAfter(f.First.Body.Generation)
	if err != nil {
		return StartDecision{}, err
	}
	next := GenerationBody{Generation: raised, RecoveryID: cause + ":" + f.First.Token, State: GenerationMoving}
	return StartDecision{Answer: StartRaise, Copy: f.First, Next: &next}, nil
}

func generationAfter(generation uint64) (uint64, error) {
	if generation >= MaxGeneration {
		return 0, fmt.Errorf("%w: generation %d", ErrGenerationExhausted, generation)
	}
	return generation + 1, nil
}

// ProbePut is the put that fences a start's reads: one plain put of probe's empty object, with no
// expectation. The start uses only its acknowledged sequence.
func ProbePut() Batch {
	return NewBatch(LeaseBucket, []WriteKind{WriteProbe}, PutOp(ProbeKey, []byte("{}")))
}

// RaiseStart makes a raise's one Replace of the copy that its attempt read first, conditional on
// that copy's token. A Replace that gets no answer is settled by reading the object again: the
// raised generation with the raise's own recovery id means that it landed, and RaiseStart returns
// nil. Otherwise it returns the Replace's error. Either way the start then begins a new attempt.
func RaiseStart(ctx context.Context, object Object, raise StartDecision) error {
	if raise.Answer != StartRaise || raise.Next == nil {
		return fmt.Errorf("rolelease: a %q start decision raises nothing", raise.Answer)
	}
	if raise.Copy.Body.Generation >= MaxGeneration || raise.Next.Generation > MaxGeneration {
		return fmt.Errorf("%w: generation %d", ErrGenerationExhausted, raise.Copy.Body.Generation)
	}
	_, err := object.Replace(ctx, raise.Copy, *raise.Next)
	if !errors.Is(err, ErrAnswerLost) {
		return err
	}
	read, readErr := object.Read(ctx)
	if readErr == nil && read.Body.Generation == raise.Next.Generation && read.Body.RecoveryID == raise.Next.RecoveryID {
		return nil
	}
	return err
}

// ServeFrom is the anchor rule of a serve, of a start or of a move's end: the replica serves copy
// once anchor, the read token whose lost-answer window anchor the role service holds, is the copy's
// token. Otherwise it answers not ready and names the copy's token.
func ServeFrom(copy GenerationCopy, anchor string) StartDecision {
	if anchor != "" && anchor == copy.Token {
		return StartDecision{Answer: StartServe, Copy: copy}
	}
	return StartDecision{Answer: StartNotReady, Token: copy.Token}
}

func confirmStamp(read KeyRead, check LeaderRead, bound uint64) (*Stamp, bool, error) {
	value, found := read.value()
	switch {
	case !found:
		return nil, check.StampAbsent && check.LastSequence >= bound, nil
	case read.Entry.UpTo < bound:
		return nil, false, nil
	}
	stamp, err := DecodeStamp(StampKey, value)
	if err != nil {
		return nil, false, err
	}
	return &stamp, true, nil
}

func sameStamp(copy GenerationCopy, stamp Stamp) bool {
	return copy.Body.Stamp != nil && *copy.Body.Stamp == stamp.String()
}

// MoveStampPut is step 1's first write, made after the move reads the object moving and before
// its reads: stamp put again with the value read, by compare-and-set on the revision read. Where
// the leader-confirmed read shows no stamp, the put is a create of the moving stamp with the
// generation and token of the object copy read and streams, the identities that the attempt's start
// read. A stamp of that generation that names another stream is ErrStreamReplaced.
func MoveStampPut(object GenerationCopy, streams StreamIdentities, stamp KeyRead) (Batch, error) {
	if object.Body.State != GenerationMoving {
		return Batch{}, ErrNotMoving
	}
	if value, ok := stamp.value(); ok {
		held, err := DecodeStamp(StampKey, value)
		if err != nil {
			return Batch{}, err
		}
		if held.replaced(object.Body.Generation, streams) {
			return Batch{}, fmt.Errorf("%w: the stamp is %s, and the start read %q and %q", ErrStreamReplaced, held, streams.Lease, streams.Mailbox)
		}
		return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stamp.Entry.Revision)), nil
	}
	value, err := EncodeStamp(MovingStamp(object.Body.Generation, object.Token, streams))
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, CreateOp(StampKey, value)), nil
}

// MoveRaise is the rest of step 1. It takes the bucket's leader listing, accepted only where its
// last sequence is at least putAck, the acknowledged sequence of the stamp put, and reads the
// highest generation that a key, or the value of stamp, names apart from the object's own
// generation. When that generation is at or above the object's, or from is not set, it replaces
// the copy read, by one Replace, with the higher of the object's generation and that generation
// plus 1, and from: the highest generation below the new one for which the bucket holds a
// complete key, or 0. It returns the copy that the move continues from: the one it wrote, or the
// one read when a helper resumes a move whose keys name only its own generation and lower ones. Where
// that generation is MaxGeneration, nothing is above it: it writes nothing and is ErrGenerationExhausted.
func MoveRaise(ctx context.Context, object Object, read GenerationCopy, putAck uint64, listing Listing) (GenerationCopy, error) {
	if read.Body.State != GenerationMoving {
		return GenerationCopy{}, ErrNotMoving
	}
	if listing.LastSequence < putAck {
		return GenerationCopy{}, ErrReadBehind
	}
	generation := read.Body.Generation
	var highest uint64
	var completes []uint64
	for _, entry := range listing.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return GenerationCopy{}, err
		}
		named := info.Generation
		switch {
		case info.Kind == KindStamp && !entry.Deleted:
			stamp, err := DecodeStamp(entry.Key, entry.Value)
			if err != nil {
				return GenerationCopy{}, err
			}
			named = stamp.Generation
		case info.Kind == KindComplete && !entry.Deleted:
			if _, err := DecodeComplete(entry.Key, entry.Value); err != nil {
				return GenerationCopy{}, err
			}
			completes = append(completes, info.Generation)
		}
		if named != generation {
			highest = max(highest, named)
		}
	}
	if highest < generation && read.Body.From != nil {
		return read, nil
	}
	next := read.Body
	if highest >= generation {
		raised, err := generationAfter(highest)
		if err != nil {
			return GenerationCopy{}, err
		}
		next.Generation = raised
	}
	var from uint64
	for _, complete := range completes {
		if complete < next.Generation {
			from = max(from, complete)
		}
	}
	next.From = &from
	return object.Replace(ctx, read, next)
}

// MoveStampMoving is step 2: the moving stamp of the copy that step 1 returned, over streams, the
// identities of the attempt's start. read is a leader read of stamp made directly before it, and must
// hold the value of put, MoveStampPut's batch (ErrStampChanged). The write is a compare-and-set on read's
// revision, not on that of step 1's put: another replica that joins the move puts the same value again,
// and a condition on the earlier revision would have the replicas undo each other without end. From its
// acknowledgement on, no replica of an older generation answers a write.
func MoveStampMoving(copy GenerationCopy, streams StreamIdentities, put Batch, read KeyRead) (Batch, error) {
	if err := checkMoveCopy(copy); err != nil {
		return Batch{}, err
	}
	at := slices.IndexFunc(put.Ops, func(op KeyOp) bool { return op.Key == StampKey })
	value, ok := read.valueUnder(StampKey)
	switch {
	case at < 0:
		return Batch{}, fmt.Errorf("%w: step 1's batch puts no stamp", ErrInvalidRequest)
	case !ok || !bytes.Equal(value, put.Ops[at].Value):
		return Batch{}, fmt.Errorf("%w: %s, and it put %s", ErrStampChanged, value, put.Ops[at].Value)
	}
	moving, err := EncodeStamp(MovingStamp(copy.Body.Generation, copy.Token, streams))
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, moving, read.Entry.Revision)), nil
}

// CopyPlan is step 3's copy of the source generation into the move's generation: one batch of
// creates for each record that the new generation still lacks, and the lease keys of the source's
// Activating values, which the move aborts for a retry by their mover by carrying nothing of them.
// Stamp is the revision at which the plan's listing held the key stamp, 0 where it held none. Batches
// are written only as Take gives them.
type CopyPlan struct {
	Batches []Batch
	Aborted []string
	Stamp   uint64
}

// Take gives batch n of the plan for its write, with the stamp again at the pin, so that it lands only while
// no other helper has written and the generation has not served. Its creates alone do not show that: a key
// is also absent where the bucket was lost since and another helper decided that the role keeps no lease.
// The acknowledged batch moves the pin (RecoveryPin.Advance), and the next one is taken at the moved pin.
// Where a batch fails its condition, or the plan's listing was not made under the pin (ErrPinLost), the
// helper takes a new pin, lists and plans again: what another helper copied is then in the listing.
func (p CopyPlan) Take(n int, pin RecoveryPin) (Batch, error) {
	switch {
	case p.Stamp == 0:
		return Batch{}, fmt.Errorf("%w: the plan's listing holds no stamp", ErrIncompleteEvidence)
	case p.Stamp < pin.taken || p.Stamp > pin.revision:
		return Batch{}, fmt.Errorf("%w: the plan's listing holds the stamp at %d, and the pin holds it from %d to %d", ErrPinLost, p.Stamp, pin.taken, pin.revision)
	}
	return pin.with(p.Batches[n])
}

// MoveCopy decides step 3 from one leader listing of the keys of the source generation, the
// copy's from, and of the move's generation, accepted only where its last sequence is at least
// movingAck, the acknowledged sequence of step 2's moving stamp. It carries each Active lease
// whole, ClaimedAt included, with its pair and its input owners' pair set to the first pair of the
// move's generation (FirstPair), so no pair granted before the move is served after it, and a pending
// refusal's pair as it was recorded;
// each SEND record that carried names, each other one that stands in a carried lease's pending
// slot, and every CONTROL record byte for byte, a carried canonical or converted record that holds a
// copy and is not finished with the index key derived from it, first in the record's batch; the
// import groups and the coverage record of each role whose lease it carries; and each staged decision
// whose move that lease's pending import names, with the record of its action in whatever state,
// since the import's completion reads both. A group whose copy belongs to a record that the move
// leaves behind gets that record's outcome as its final state, because nothing else can end it once
// its owner lies in an earlier generation. A stage that still owes its report loses the activation id
// that staged it, which is how an import knows that no move of this generation staged it
// (PlannedImport.Target). It carries an undecided mark, beside an Active lease or alone, and with it that a
// record can have been lost where the recovery that wrote it, or basis, can have lost one. It carries each
// copy's own record whose stream is the mailbox stream of basis, and drops those of a stream that was replaced,
// which the recovery writes anew from the copies that it finds. It carries no Activating value, no ctl key, no
// index key of the source and no other SEND record. It writes fwd.<generation> with the count of the copied
// open legacy-form forwards, by RebuildForward's rule for basis, the recovery that the move serves. A
// malformed source key or value refuses the whole copy.
func MoveCopy(copy GenerationCopy, movingAck uint64, listing Listing, basis RecoveryBasis) (CopyPlan, error) {
	if err := checkMoveCopy(copy); err != nil {
		return CopyPlan{}, err
	}
	if basis.Generation != copy.Body.Generation {
		return CopyPlan{}, fmt.Errorf("%w: the basis is of generation %d and the move goes to %d", ErrInvalidRequest, basis.Generation, copy.Body.Generation)
	}
	if listing.LastSequence < movingAck {
		return CopyPlan{}, ErrReadBehind
	}
	to, from := copy.Body.Generation, *copy.Body.From
	if from == 0 {
		return CopyPlan{}, nil
	}
	type sourceKey struct {
		info  KeyInfo
		value []byte
	}
	present := map[string]bool{}
	var source []sourceKey
	for _, entry := range listing.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return CopyPlan{}, err
		}
		switch {
		case entry.Deleted:
		case info.Generation == to:
			present[entry.Key] = true
		case info.Generation == from:
			source = append(source, sourceKey{info, entry.Value})
		}
	}
	plan := copyPlan{present: present}
	carried, pending := map[string]bool{}, map[string]bool{}
	authorities := map[string]RoleRecord{}
	debts := importSnapshot{}
	records := map[string]AdmissionRecord{}
	for _, s := range source {
		if s.info.Kind != KindAdmission {
			continue
		}
		record, err := DecodeAdmissionRecord(s.info.Key, s.value)
		if err != nil {
			return CopyPlan{}, err
		}
		records[s.info.Key] = record
		if record.Send != nil && record.Send.StageDebt {
			debts.sends = append(debts.sends, importSendEntry{send: *record.Send})
		}
	}
	for _, s := range source {
		if s.info.Kind != KindLease {
			continue
		}
		lease, err := DecodeLease(s.info.Key, s.value)
		if err != nil {
			return CopyPlan{}, err
		}
		if lease.Activating != nil {
			plan.Aborted = append(plan.Aborted, s.info.Key)
			continue
		}
		if lease.Undecided != nil {
			mark := *lease.Undecided
			mark.PossibleLoss = mark.PossibleLoss || basis.Lossy
			lease.Undecided = &mark
		}
		if lease.Active != nil {
			authorities[lease.Role] = RoleRecord{Key: s.info.Key, State: RecordActive, Lease: lease}
			carried[lease.Role] = true
			lease.Active.Pair = FirstPair(to, lease.Active.Holder != nil)
			for _, state := range lease.Active.Projects {
				if state.Owner != nil {
					state.Owner.Pair = lease.Active.Pair
				}
				switch p := state.Pending; {
				case p == nil:
				case p.Notice != nil:
					pending[p.Notice.IDHash] = true
				default:
					pending[p.Refusal.IDHash] = true
				}
			}
		}
		lease.Generation = to
		key, err := lease.Key()
		if err != nil {
			return CopyPlan{}, err
		}
		value, err := EncodeLease(lease)
		if err != nil {
			return CopyPlan{}, err
		}
		plan.create(CreateOp(key, value))
	}
	staged := map[string]bool{}
	for _, s := range source {
		if s.info.Kind != KindMoveDecision {
			continue
		}
		decision, err := DecodeMoveDecision(s.info.Key, s.value)
		if err != nil {
			return CopyPlan{}, err
		}
		if authorities[s.info.Role].Commits(decision.ActivationID) {
			staged[s.info.IDHash] = true
		}
	}
	left := map[StreamPosition]SendRecord{}
	for _, s := range source {
		send := records[s.info.Key].Send
		if send == nil || send.carried() || pending[s.info.IDHash] || staged[s.info.IDHash] {
			continue
		}
		for _, at := range []*StoredCopy{send.OriginalCopy(), send.Copy} {
			if at != nil {
				left[StreamPosition{StreamID: at.StreamID, Sequence: at.Sequence}] = *send
			}
		}
	}
	var forward *ForwardRecord
	var outstanding uint64
	for _, s := range source {
		switch s.info.Kind {
		case KindAdmission:
			record := records[s.info.Key]
			send := record.Send
			named := pending[s.info.IDHash] || staged[s.info.IDHash]
			if send != nil && !send.carried() && !named {
				continue
			}
			info := s.info
			if send != nil && !ImportRecordEffective(authorities[send.Role], *send) && !send.StageDebt {
				continue
			}
			info.Generation = to
			key, err := FormatKey(info)
			if err != nil {
				return CopyPlan{}, err
			}
			var ops []KeyOp
			if send != nil && roleMailCopy(*send) && (named || !send.finished()) && ImportRecordEffective(authorities[send.Role], *send) {
				index, err := IndexWrite(key, *send, *send.Copy)
				if err != nil {
					return CopyPlan{}, err
				}
				ops = append(ops, index.Ops...)
			}
			if send != nil && openLegacyForward(*send) {
				outstanding++
			}
			value := s.value
			if send != nil && send.StageDebt && !ImportRecordEffective(authorities[send.Role], *send) {
				send.StagedBy = ""
				if value, err = EncodeAdmissionRecord(key, record); err != nil {
					return CopyPlan{}, err
				}
			}
			plan.create(append(ops, CreateOp(key, value))...)
		case KindImportGroup, KindImportCoverage:
			value := s.value
			if s.info.Kind == KindImportGroup {
				group, err := DecodeImportGroup(s.info.Key, s.value)
				if err != nil {
					return CopyPlan{}, err
				}
				debt := importGroupDebt(group, debts)
				if group.StagedBy != "" && !authorities[s.info.Role].Commits(group.StagedBy) && !debt {
					continue
				}
				if !carried[s.info.Role] && !debt {
					continue
				}
				at := StreamPosition{StreamID: group.Target.StreamID, Sequence: group.Target.Sequence}
				if owner, ok := left[at]; ok && group.Outcome.Final == "" && owner.Role == group.Role && owner.ownsTarget(group.Target) {
					group.Outcome = owner.finalOutcome()
					if value, err = EncodeImportGroup(s.info.Key, group); err != nil {
						return CopyPlan{}, err
					}
				}
			} else {
				if !carried[s.info.Role] {
					continue
				}
				coverage, err := DecodeImportCoverage(s.info.Key, s.value)
				if err != nil {
					return CopyPlan{}, err
				}
				if coverage.StagedBy != "" && !authorities[s.info.Role].Commits(coverage.StagedBy) {
					continue
				}
			}
			key, value, _, err := CopyRecordToGeneration(s.info.Key, value, to)
			if err != nil {
				return CopyPlan{}, err
			}
			plan.create(CreateOp(key, value))
		case KindMoveDecision:
			if !staged[s.info.IDHash] {
				continue
			}
			key, value, _, err := CopyRecordToGeneration(s.info.Key, s.value, to)
			if err != nil {
				return CopyPlan{}, err
			}
			plan.create(CreateOp(key, value))
		case KindCopyRecord:
			record, err := DecodeCopyRecord(s.info.Key, s.value)
			if err != nil {
				return CopyPlan{}, err
			}
			if record.StreamID != basis.StreamID {
				continue
			}
			key, value, _, err := CopyRecordToGeneration(s.info.Key, s.value, to)
			if err != nil {
				return CopyPlan{}, err
			}
			plan.create(CreateOp(key, value))
		case KindForward:
			record, err := DecodeForwardRecord(s.info.Key, s.value)
			if err != nil {
				return CopyPlan{}, err
			}
			forward = &record
		}
	}
	if forward != nil || outstanding > 0 {
		_, batch, err := RebuildForward(ForwardRebuild{Generation: to, Source: forward, Outstanding: outstanding, Lossy: basis.Lossy, RecoveryStart: basis.Start})
		if err != nil {
			return CopyPlan{}, err
		}
		plan.create(batch.Ops...)
	}
	if stamp := listing.live(StampKey); stamp != nil {
		plan.Stamp = stamp.Revision
	}
	return plan.CopyPlan, nil
}

type copyPlan struct {
	CopyPlan
	present map[string]bool
}

func (p *copyPlan) create(ops ...KeyOp) {
	var absent []KeyOp
	for _, op := range ops {
		if !p.present[op.Key] {
			absent = append(absent, op)
		}
	}
	if len(absent) > 0 {
		p.Batches = append(p.Batches, NewBatch(LeaseBucket, []WriteKind{WriteGenerationCopy}, absent...))
	}
}

func openLegacyForward(send SendRecord) bool {
	return send.Path == PathAction && send.Action != nil && send.Action.Kind == ActionForward && send.Action.IDForm == ForwardIDLegacy &&
		!send.Converted && (send.State == SendAccepting || send.State == SendUncertain)
}

// MoveFilters are the filters of a listing that the end of a move into generation takes: the key stamp,
// every lease and every admission record of the generation, and its complete key.
func MoveFilters(generation uint64) []string {
	g := strconv.FormatUint(generation, 10)
	return []string{StampKey, "lease." + g + ".>", "adm." + g + ".*", "complete." + g}
}

type moveEnd struct {
	decided  []KeyOp
	rebuilt  []recoveredRecord
	complete *Complete
}

func readMoveEnd(copy GenerationCopy, pin RecoveryPin, listing Listing) (moveEnd, error) {
	var end moveEnd
	if err := checkMoveCopy(copy); err != nil {
		return end, err
	}
	if err := pin.of(copy); err != nil {
		return end, err
	}
	generation := copy.Body.Generation
	if err := listing.whole(MoveFilters(generation)...); err != nil {
		return end, err
	}
	if err := pin.holds(listing); err != nil {
		return end, err
	}
	for _, e := range listing.Entries {
		info, err := ParseKey(e.Key)
		if err != nil {
			return end, err
		}
		switch {
		case e.Deleted || info.Generation != generation:
		case info.Kind == KindComplete:
			held, err := DecodeComplete(e.Key, e.Value)
			if err != nil {
				return end, err
			}
			end.complete = &held
		case info.Kind == KindLease:
			lease, err := DecodeLease(e.Key, e.Value)
			if err != nil {
				return end, err
			}
			if lease.Activating == nil {
				continue
			}
			if lease.Activating.Phase != PhaseUnleased {
				return end, fmt.Errorf("%w: role %s is %s, and the recovery has not decided it", ErrIncompleteEvidence, info.Role, lease.Activating.Phase)
			}
			end.decided = append(end.decided, DeleteOp(e.Key, e.Revision))
		case info.Kind == KindAdmission:
			record, err := DecodeAdmissionRecord(e.Key, e.Value)
			if err != nil {
				return end, err
			}
			if record.Send != nil && record.Send.Rebuilt {
				end.rebuilt = append(end.rebuilt, recoveredRecord{key: e.Key, revision: e.Revision, send: *record.Send})
			}
		}
	}
	return end, nil
}

// MoveComplete is step 4's first write, made once every batch of step 3 has landed and DecideRecovery
// answered Ready under pin for every role of the recovery's census: each role that a lease or an undecided
// record names, an admission record, a message on a role mailbox subject, any message on a fence subject
// F(R), or a suspended.<sid> record. The write is complete.<generation> naming the copy's from and the two
// stream identities of the pin's stamp, by a create at the revision of the pin, whose answer moves the pin
// (RecoveryPin.Advance). The identities are the ones that the move began with, never a later read: a stream
// that was replaced since can have lost what this recovery made, and only the older identity shows that to
// the next move (RecoveryEvidence).
//
// listing is the leader's whole listing of MoveFilters at the pin. A guard in it that the recovery has
// not decided refuses, and the guards of the roles that keep no lease still stand: an absent lease key
// shows a decision only beside this key, so no guard is deleted before it. A role whose undecided mark stands,
// beside its lease or alone, holds back no other: DecideUndecided decides it while the generation serves. The
// batch is nil when the key already holds this move's value, and any other value refuses.
func MoveComplete(copy GenerationCopy, pin RecoveryPin, listing Listing) (*Batch, error) {
	end, err := readMoveEnd(copy, pin, listing)
	if err != nil {
		return nil, err
	}
	want := Complete{Generation: copy.Body.Generation, From: *copy.Body.From, StreamID: pin.streams.Lease, MailboxStreamID: pin.streams.Mailbox}
	if end.complete != nil {
		if *end.complete != want {
			return nil, fmt.Errorf("rolelease: generation %d is complete as %+v, and the move completes it as %+v", want.Generation, *end.complete, want)
		}
		return nil, nil
	}
	key, err := CompleteKey(want.Generation)
	if err != nil {
		return nil, err
	}
	value, err := EncodeComplete(want)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteGenerationComplete}, CreateOp(key, value), pin.op())
	return &batch, nil
}

// MoveFinish is step 4's second write, repeated until it is nil: the last writes of the recovery that the
// complete key ended, at their revisions and the pin, as many as one batch holds. It deletes the guards
// that the recovery decided for no lease. Then each record that the recovery rebuilt from its mailbox
// copy counts as answered once, at now. A recovery can stop and go on hours later, so a time from before
// the complete key could end AnswerWindow too early, and a later retry would then store the message
// again. listing is the listing of MoveComplete, made again after each answer that moved the pin, and it
// must hold the complete key. A crash between two batches leaves the rest to the next helper.
func MoveFinish(copy GenerationCopy, pin RecoveryPin, listing Listing, now time.Time) (*Batch, error) {
	end, err := readMoveEnd(copy, pin, listing)
	switch {
	case err != nil:
		return nil, err
	case end.complete == nil:
		return nil, fmt.Errorf("%w: generation %d is not complete", ErrIncompleteEvidence, copy.Body.Generation)
	case !RecordTime(now).valid():
		return nil, fmt.Errorf("%w: the end of the recovery has the time %s", ErrInvalidRequest, now)
	}
	const most = MaxBatchOps - 1
	kind, ops := WriteRecoveryGuard, slices.Clone(end.decided[:min(len(end.decided), most)])
	if len(ops) == 0 {
		kind = WriteAdmissionTransition
		for _, r := range end.rebuilt[:min(len(end.rebuilt), most)] {
			r.send.AnsweredAt, r.send.Rebuilt = now.UTC(), false
			value, err := EncodeAdmissionRecord(r.key, AdmissionRecord{Send: &r.send})
			if err != nil {
				return nil, err
			}
			ops = append(ops, UpdateOp(r.key, value, r.revision))
		}
	}
	if len(ops) == 0 {
		return nil, nil
	}
	batch := NewBatch(LeaseBucket, []WriteKind{kind}, append(ops, pin.op())...)
	return &batch, nil
}

// MoveServingStamp is step 4's last write: the serving stamp over the streams of the pin's moving stamp,
// with the attempt's own 128-bit nonce, by compare-and-set at the revision of the helper's pin. A pin is
// lost to another replica's first step too, and the helper then takes a new one from a new read; it
// begins no new attempt, whose own first step would undo the other's pin in turn. A step
// of another helper on any role since the pin was taken breaks it, and the condition fails. listing is
// the listing of MoveComplete, made after the last write that moved the pin. It must hold the complete
// key and nothing that MoveFinish still ends: a role that kept a guard would refuse its old path for as
// long as the generation serves, and a rebuilt record that no sender asks about would never be purged.
// The pin does not show which roles this helper asked: the caller writes the stamp only once
// DecideRecovery answered Ready under this pin for every role of the recovery's census. It returns the
// stamp, which step 5 writes to the object. Each attempt draws a new nonce, so no helper's late write
// puts back the stamp of the attempt that won the object.
func MoveServingStamp(copy GenerationCopy, pin RecoveryPin, listing Listing, nonce string) (Batch, Stamp, error) {
	end, err := readMoveEnd(copy, pin, listing)
	switch {
	case err != nil:
		return Batch{}, Stamp{}, err
	case end.complete == nil || len(end.decided) != 0 || len(end.rebuilt) != 0:
		return Batch{}, Stamp{}, fmt.Errorf("%w: generation %d is complete %t and keeps %d guards and %d rebuilt records",
			ErrIncompleteEvidence, copy.Body.Generation, end.complete != nil, len(end.decided), len(end.rebuilt))
	}
	stamp := ServingStamp(copy.Body.Generation, copy.Token, nonce, pin.streams)
	value, err := EncodeStamp(stamp)
	if err != nil {
		return Batch{}, Stamp{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, pin.revision)), stamp, nil
}

// MoveServe is step 5: the object's state serving with the stamp that step 4 acknowledged, by one
// Replace of the copy that the move continued from. It returns the version that it wrote, from
// which the replica serves by ServeFrom's anchor rule; a failed Replace restarts the attempt.
func MoveServe(ctx context.Context, object Object, copy GenerationCopy, serving Stamp) (GenerationCopy, error) {
	if err := checkMoveCopy(copy); err != nil {
		return GenerationCopy{}, err
	}
	if serving.State != GenerationServing || serving.Generation != copy.Body.Generation || serving.Token != copy.Token {
		return GenerationCopy{}, fmt.Errorf("rolelease: the stamp %s is not a serving stamp of the copy at generation %d, token %q", serving, copy.Body.Generation, copy.Token)
	}
	next := copy.Body
	text := serving.String()
	next.State, next.Stamp = GenerationServing, &text
	return object.Replace(ctx, copy, next)
}

func checkMoveCopy(copy GenerationCopy) error {
	switch {
	case copy.Body.State != GenerationMoving:
		return ErrNotMoving
	case copy.Body.From == nil:
		return fmt.Errorf("%w: from is not set, so step 1 has not run", ErrNotMoving)
	}
	return nil
}

// RightToAnswer is the decision on a replica's answer to, or act on, one lease write.
type RightToAnswer string

// The decisions: answer, read stamp again, or end the attempt and start again.
const (
	AnswerPermitted  RightToAnswer = "permitted"
	AnswerReadAgain  RightToAnswer = "read_again"
	AnswerEndAttempt RightToAnswer = "end_attempt"
)

// DecideRightToAnswer decides a replica's answer to a lease write acknowledged at writeAck, from
// the read of stamp that follows the write: one multi_last direct get whose Entry.UpTo is its
// Nats-UpTo-Sequence. A read below writeAck, or a 404, permits nothing and asks for another read,
// since in a serving generation stamp stands from step 4 of its move on. An accepted read permits
// the answer only when its stamp equals started's, the serving object's stamp as read at the
// attempt's start; any other stamp ends the attempt.
func DecideRightToAnswer(started GenerationBody, writeAck uint64, read KeyRead) RightToAnswer {
	value, ok := read.value()
	if !ok || read.Entry.UpTo < writeAck {
		return AnswerReadAgain
	}
	stamp, err := DecodeStamp(StampKey, value)
	if err != nil || started.State != GenerationServing || started.Stamp == nil || stamp.String() != *started.Stamp {
		return AnswerEndAttempt
	}
	return AnswerPermitted
}

// KeepServing is the decision of the object's minute read: serving goes on only while the object
// reads serving with every field of started, the body that the replica read at its start. Any
// changed field, the moving state, and a missing or unreadable object, err, end serving.
func KeepServing(started GenerationBody, read GenerationCopy, err error) bool {
	body := read.Body
	return err == nil && body.State == GenerationServing && body.State == started.State &&
		body.Generation == started.Generation && body.RecoveryID == started.RecoveryID &&
		samePointee(body.From, started.From) && samePointee(body.Stamp, started.Stamp)
}

func samePointee[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
