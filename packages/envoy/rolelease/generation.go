package rolelease

import (
	"context"
	"errors"
	"fmt"
)

// The refusals of the move's steps. Each writes nothing; the move reads again or starts again.
var (
	ErrReadBehind = errors.New("rolelease: the read reflects a stream sequence below the one the step needs")
	ErrNotMoving  = errors.New("rolelease: the generation object is not in a move")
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

// StartReads is one attempt of the start: its four reads in the order that it takes them. First is
// the object's copy; Leader the leader-tested stream read taken after it; Stamp a read of stamp,
// whose Entry.UpTo is the last sequence that its answer reports, with Found false for a 404; and
// Second the object read again. A nil copy is an object that is missing or cannot be read.
type StartReads struct {
	First  *GenerationCopy
	Leader LeaderRead
	Stamp  KeyRead
	Second *GenerationCopy
}

// FencedReads is the fenced half of an attempt, after the put of probe that the stream
// acknowledged at Probe: First, the copy of the attempt's first read; Stamp, a read of stamp;
// Absence, the check of a reading of absence taken for a 404 of that read (zero where none was
// taken); and Again, the object read again, nil where it is missing or cannot be read.
type FencedReads struct {
	First   GenerationCopy
	Probe   uint64
	Stamp   KeyRead
	Absence LeaderRead
	Again   *GenerationCopy
}

// DecideStart decides one attempt of the start from its four reads and anchor, the read token
// whose lost-answer window anchor the role service holds ("" for none). A missing or unreadable object
// serves nothing and writes nothing, and a second object read with another token begins a new
// attempt. Otherwise it decides on the first copy: a moving object makes the move. A serving one
// counts the bucket's stamp only from a read whose reported last sequence is at least the leader
// read's, and its absence only by the leader read's check; any other stamp read asks for another
// read. A stamp equal to the object's serves by ServeFrom's anchor rule; a different or absent one
// fences the attempt with the put of probe.
func DecideStart(reads StartReads, anchor string) (StartDecision, error) {
	first, second := reads.First, reads.Second
	switch {
	case first == nil || second == nil:
		return StartDecision{Answer: StartNoObject}, nil
	case second.Token != first.Token:
		return StartDecision{Answer: StartNewAttempt}, nil
	case first.Body.State == GenerationMoving:
		return StartDecision{Answer: StartMove, Copy: *first}, nil
	}
	stamp, confirmed, err := confirmStamp(reads.Stamp, reads.Leader, reads.Leader.LastSequence)
	switch {
	case err != nil:
		return StartDecision{}, err
	case !confirmed:
		return StartDecision{Answer: StartReadAgain}, nil
	case stamp != nil && sameStamp(*first, *stamp):
		return ServeFrom(*first, anchor), nil
	}
	probe := ProbePut()
	return StartDecision{Answer: StartFence, Copy: *first, Probe: &probe}, nil
}

// DecideFencedStart decides the fenced reads of an attempt. It counts a stamp read only where its
// reported last sequence is at least the probe put's acknowledged sequence, and a 404 as absence
// only by a check of a reading of absence at or above it; any other read asks for another read. A
// fenced stamp equal to the object's begins a new attempt, as does an object read again at another
// token. Otherwise it raises: one Replace of the first copy, conditional on its token, to that
// generation plus 1, moving, with from and stamp cleared and the recovery id
// lease-bucket:<the fenced stamp, or none>:<the first copy's token>.
func DecideFencedStart(f FencedReads) (StartDecision, error) {
	stamp, confirmed, err := confirmStamp(f.Stamp, f.Absence, f.Probe)
	switch {
	case err != nil:
		return StartDecision{}, err
	case !confirmed:
		return StartDecision{Answer: StartReadAgain}, nil
	case stamp != nil && sameStamp(f.First, *stamp):
		return StartDecision{Answer: StartNewAttempt}, nil
	case f.Again == nil:
		return StartDecision{Answer: StartNoObject}, nil
	case f.Again.Token != f.First.Token:
		return StartDecision{Answer: StartNewAttempt}, nil
	}
	read := "none"
	if stamp != nil {
		read = stamp.String()
	}
	next := GenerationBody{Generation: f.First.Body.Generation + 1, RecoveryID: "lease-bucket:" + read + ":" + f.First.Token, State: GenerationMoving}
	return StartDecision{Answer: StartRaise, Copy: f.First, Next: &next}, nil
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
// the leader-confirmed read shows no stamp, the put is a create of moving:<generation>:<token>
// with the generation and token of the object copy read.
func MoveStampPut(object GenerationCopy, stamp KeyRead) (Batch, error) {
	if object.Body.State != GenerationMoving {
		return Batch{}, ErrNotMoving
	}
	if value, ok := stamp.value(); ok {
		if _, err := DecodeStamp(StampKey, value); err != nil {
			return Batch{}, err
		}
		return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stamp.Entry.Revision)), nil
	}
	value, err := EncodeStamp(MovingStamp(object.Body.Generation, object.Token))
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
// one read when a helper resumes a move whose keys name only its own generation and lower ones.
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
	next.Generation = max(generation, highest+1)
	var from uint64
	for _, complete := range completes {
		if complete < next.Generation {
			from = max(from, complete)
		}
	}
	next.From = &from
	return object.Replace(ctx, read, next)
}

// MoveStampMoving is step 2: stamp written as moving:<generation>:<token> of the copy that step 1
// returned, by compare-and-set on the stamp's revision. From its acknowledgement on, no replica of
// an older generation answers a write.
func MoveStampMoving(copy GenerationCopy, stampRevision uint64) (Batch, error) {
	if err := checkMoveCopy(copy); err != nil {
		return Batch{}, err
	}
	value, err := EncodeStamp(MovingStamp(copy.Body.Generation, copy.Token))
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stampRevision)), nil
}

// CopyPlan is step 3's copy of the source generation into the move's generation: one batch of
// creates for each record that the new generation still lacks, and the lease keys of the source's
// Activating values, which the move aborts for a retry by their mover by carrying nothing of them.
type CopyPlan struct {
	Batches []Batch
	Aborted []string
}

// MoveCopy decides step 3 from one leader listing of the keys of the source generation, the
// copy's from, and of the move's generation, accepted only where its last sequence is at least
// movingAck, the acknowledged sequence of step 2's moving stamp. It carries each Active lease
// whole, ClaimedAt included, with the generation of its pair and of its input owners' pair set to
// the move's generation and the count kept, so no pair granted before the move is served after
// it; each unsettled SEND record (accepting, stored or uncertain), each terminal one whose decision
// is owed or stands in a carried lease's pending slot, and every CONTROL record byte for byte, a
// carried canonical or converted record that holds a copy with the index key derived from it, first
// in the record's batch; the import groups and the coverage record of each role whose lease it
// carries; and each staged decision whose move that lease's pending import names. It carries no Activating value, no ctl key, no index key of the source and no other
// settled or terminal SEND record. It writes fwd.<generation> with the count of the copied open
// legacy-form forwards, by RebuildForward's rule for basis, the recovery that the move serves. A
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
	for _, s := range source {
		if s.info.Kind != KindAdmission {
			continue
		}
		record, err := DecodeAdmissionRecord(s.info.Key, s.value)
		if err != nil {
			return CopyPlan{}, err
		}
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
		authorities[lease.Role] = RoleRecord{Key: s.info.Key, State: RecordActive, Lease: lease}
		carried[lease.Role] = true
		lease.Generation = to
		lease.Active.Pair.Generation = to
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
	var forward *ForwardRecord
	var outstanding uint64
	for _, s := range source {
		switch s.info.Kind {
		case KindAdmission:
			record, err := DecodeAdmissionRecord(s.info.Key, s.value)
			if err != nil {
				return CopyPlan{}, err
			}
			send := record.Send
			if send != nil && send.State != SendAccepting && send.State != SendStored && send.State != SendUncertain &&
				!pending[s.info.IDHash] && !send.StageDebt && (send.Decision == nil || !send.Decision.Owed) {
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
			if send != nil && roleMailCopy(*send) && ImportRecordEffective(authorities[send.Role], *send) {
				index, err := IndexWrite(key, *send, *send.Copy)
				if err != nil {
					return CopyPlan{}, err
				}
				ops = append(ops, index.Ops...)
			}
			if send != nil && openLegacyForward(*send) {
				outstanding++
			}
			plan.create(append(ops, CreateOp(key, s.value))...)
		case KindImportGroup, KindImportCoverage:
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
			key, value, _, err := CopyRecordToGeneration(s.info.Key, s.value, to)
			if err != nil {
				return CopyPlan{}, err
			}
			plan.create(CreateOp(key, value))
		case KindMoveDecision:
			decision, err := DecodeMoveDecision(s.info.Key, s.value)
			if err != nil {
				return CopyPlan{}, err
			}
			if !authorities[s.info.Role].Commits(decision.ActivationID) {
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

// MoveComplete is step 4's first write, made once every batch of step 3 has landed:
// complete.<generation> naming the copy's from, by a create. It is nil when the key already holds
// this move's value, and refuses any other value.
func MoveComplete(copy GenerationCopy, complete KeyRead) (*Batch, error) {
	if err := checkMoveCopy(copy); err != nil {
		return nil, err
	}
	key, err := CompleteKey(copy.Body.Generation)
	if err != nil {
		return nil, err
	}
	want := Complete{Generation: copy.Body.Generation, From: *copy.Body.From}
	if value, ok := complete.value(); ok {
		got, err := DecodeComplete(key, value)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("rolelease: %s names from %d, and the move copies from %d", key, got.From, want.From)
		}
		return nil, nil
	}
	value, err := EncodeComplete(want)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteGenerationComplete}, CreateOp(key, value))
	return &batch, nil
}

// MoveServingStamp is step 4's second write: stamp written as serving:<generation>:<token>:<nonce>
// with the attempt's own 128-bit nonce, by compare-and-set on the stamp's revision. It returns the
// stamp, which step 5 writes to the object. Each attempt draws a new nonce, so no helper's late
// write puts back the stamp of the attempt that won the object.
func MoveServingStamp(copy GenerationCopy, stampRevision uint64, nonce string) (Batch, Stamp, error) {
	if err := checkMoveCopy(copy); err != nil {
		return Batch{}, Stamp{}, err
	}
	stamp := ServingStamp(copy.Body.Generation, copy.Token, nonce)
	value, err := EncodeStamp(stamp)
	if err != nil {
		return Batch{}, Stamp{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stampRevision)), stamp, nil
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
