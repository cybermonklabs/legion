package rolelease

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ReceiptRetryAfterMS is the interval that a receipt's retry answer carries: canonical retry
// with Retry-After 1.
const ReceiptRetryAfterMS = 1000

// ReceiptRequest is one handled receipt as the receipt endpoint takes it: the holder's session,
// client_instance_id and pair, the projects that the holder's current token sees, and the copy
// that it names by project, publication id and stream sequence.
type ReceiptRequest struct {
	Session          string
	ClientInstanceID string
	Pair             Pair
	Scope            ReadScope
	Project          string
	PublicationID    string
	Sequence         uint64
}

func (req ReceiptRequest) check() error {
	switch {
	case !native.ValidNativeSessionID(req.Session):
		return fmt.Errorf("%w: %q is no session id", ErrInvalidRequest, req.Session)
	case !isClientInstanceID(req.ClientInstanceID):
		return fmt.Errorf("%w: %q is no client_instance_id", ErrInvalidRequest, req.ClientInstanceID)
	case !isProjectToken(req.Project):
		return fmt.Errorf("%w: %q is no project", ErrInvalidRequest, req.Project)
	case !isRecordText(req.PublicationID):
		return fmt.Errorf("%w: %q is no publication id", ErrInvalidRequest, req.PublicationID)
	case req.Sequence == 0 || req.Sequence > MaxCounter:
		return fmt.Errorf("%w: sequence %d is not from 1 to 2^53-1", ErrInvalidRequest, req.Sequence)
	}
	return nil
}

// CopyEvidence is what the stores hold of the copy that a receipt names: Stored, the
// leader-stored copy at the named sequence, nil once the copy has left the stream, swept after
// handled progress or deleted under coverage, and Record, the read of its admission key. A receipt of a
// copy above the project's settled bound needs both: the record shows whether the copy's admission is
// complete and whether a decision on it is owed. Neither holds anything when neither the stream nor a
// record holds the copy, and the zero Record is one that nobody read. Copies are the own records of the
// role's copies. Record and Copies reflect the lease's revision at least (sendAsOf).
type CopyEvidence struct {
	Stored *MailboxCopy
	Record LeaseRead
	Copies CopyRecords
}

// sendAsOf returns the send's record that the read of its admission key holds, nil for a confirmed absence
// and for the zero read. A read from before revision, the lease's that the decision writes on, is
// ErrReadBehind, an absence too. Whatever decides a stored copy writes the lease as well (SendDecision), so
// the lease's compare-and-set covers every decision after that revision and none that an older read missed.
func (read LeaseRead) sendAsOf(revision uint64) (*SendRecord, error) {
	if read.Key == "" {
		return nil, nil
	}
	if _, err := keyOf(KindAdmission, read.Key); err != nil {
		return nil, err
	}
	_, stands, err := read.held(read.Key)
	switch {
	case err != nil:
		return nil, err
	case !stands:
		return nil, read.notBefore(revision)
	}
	if err := read.notBefore(revision); err != nil {
		return nil, err
	}
	send, err := readSend(read.Key, read.Entry)
	if err != nil {
		return nil, err
	}
	return &send, nil
}

func (read LeaseRead) notBefore(revision uint64) error {
	if read.reflects() < revision {
		return fmt.Errorf("%w: %s was read up to %d, before the lease's revision %d", ErrReadBehind, read.Key, read.reflects(), revision)
	}
	return nil
}

// ReceiptOutcome is the outcome of a receipt or a recipient refusal in the core's own terms.
// NotOwed and InputClaimed are refusals whose reasons the shared receipt answer does not carry:
// Answer maps neither, and the role service's adapter maps each onto the shared answer.
type ReceiptOutcome string

// The receipt outcomes. Committed moves the project's position and is the one outcome that earns
// delivery credit; Settled is the canonical no-op success with the project's current position;
// Retry writes nothing; OtherHolder and OtherPair refuse a caller that is not the holder at the
// lease's pair. NotOwed refuses with the reason not_owed, writes nothing and names no position,
// floor or pending state: a copy whose project the holder's current token does not see, a request
// whose project or publication id is not the copy's, a copy that neither the stream nor a
// record holds and that the named project's progress does not pass, and a copy with a record of
// its own, which nobody gets. InputClaimed refuses with the reason input_claimed a recipient
// refusal of a copy that the project's input owner binds: it writes nothing, the hold stays, and
// the refusal stays pending at its caller, which sends it again until the host clears its claim.
// RefusalInstalled is a recipient refusal's install, answered retry until it completes.
const (
	ReceiptCommitted        ReceiptOutcome = "committed"
	ReceiptSettled          ReceiptOutcome = "settled"
	ReceiptRetry            ReceiptOutcome = "retry"
	ReceiptOtherHolder      ReceiptOutcome = "other_holder"
	ReceiptOtherPair        ReceiptOutcome = "other_pair"
	ReceiptNotOwed          ReceiptOutcome = "not_owed"
	ReceiptInputClaimed     ReceiptOutcome = "input_claimed"
	ReceiptRefusalInstalled ReceiptOutcome = "refusal_installed"
)

// ReceiptHelp names the work that a retry leaves to the role service before the receipt can
// commit: Scan advances the prefix scan with ScanPrefix; Complete completes the named copy's
// accepting admission; Blocker helps the scan's blocker, by completing its accepting admission,
// deciding its expiry once due and draining its pending notice, or waits for its receipt; Drain
// drains the project's pending slot.
type ReceiptHelp string

// The kinds of help.
const (
	HelpScan     ReceiptHelp = "scan"
	HelpComplete ReceiptHelp = "complete"
	HelpBlocker  ReceiptHelp = "blocker"
	HelpDrain    ReceiptHelp = "drain"
)

// ReceiptDecision is a receipt's or a recipient refusal's decision: its outcome, the project's
// current position on a success, the compare-and-set on the whole lease revision read (nil when
// it writes nothing) with the record that it commits, the prefix scan that the role service keeps
// for the next attempt, the help that a retry needs with the blocking copy, and whether it earns
// delivery credit.
type ReceiptDecision struct {
	Outcome  ReceiptOutcome
	Position uint64
	Write    *Batch
	Lease    *Lease
	Scan     PrefixScan
	Help     ReceiptHelp
	Blocker  *MailboxCopy
	Credit   bool
}

// Answer returns the decision as the shared receipt answer to the receipt of receiptSeq. It
// reports false for NotOwed and InputClaimed, whose reasons the shared answer does not carry.
func (d ReceiptDecision) Answer(receiptSeq uint64) (native.RoleReceiptAnswer, bool) {
	answer := native.RoleReceiptAnswer{ReceiptSeq: receiptSeq}
	switch d.Outcome {
	case ReceiptCommitted, ReceiptSettled:
		answer.Outcome, answer.Position = native.ReceiptOutcomeSuccess, d.Position
	case ReceiptRetry, ReceiptRefusalInstalled:
		answer.Outcome, answer.RetryAfterMs = native.ReceiptOutcomeRetry, ReceiptRetryAfterMS
	case ReceiptOtherHolder:
		answer.Outcome, answer.Reason = native.ReceiptOutcomeRefused, native.ReceiptRefusalOtherHolder
	case ReceiptOtherPair:
		answer.Outcome, answer.Reason = native.ReceiptOutcomeRefused, native.ReceiptRefusalOtherPair
	default:
		return native.RoleReceiptAnswer{}, false
	}
	return answer, true
}

// Landed returns the decision as its caller answers it once the apply of its write answered err:
// a write that a full store refuses stores nothing, and the receipt or the refusal answers retry.
// A failed condition or a lost answer returns err: the caller reads the lease again and decides
// again.
func (d ReceiptDecision) Landed(err error) (ReceiptDecision, error) {
	switch {
	case err == nil:
		return d, nil
	case errors.Is(err, ErrStoreFull):
		return ReceiptDecision{Outcome: ReceiptRetry, Scan: d.Scan}, nil
	}
	return ReceiptDecision{}, err
}

// PrefixScan is the private read-only continuation of a stored-prefix scan: the lease generation,
// the pending import and the stream identity it scans under, the role and project it scans, that
// project's handled position, expiry floor, descriptor and pending state when it began, its target,
// the next sequence it inspects, and the first data copy below the target that it found, which
// blocks the target. A scan commits no progress and grants no receipt authority. It applies only
// while its stream identity and its project's state stay as it recorded them, so another project's
// write leaves it in force. It also starts again under another generation or another pending import:
// it passed the copies of an import that nothing had committed, and only a commit that sets a new
// pending import, or a new generation, can give those copies a record that counts.
type PrefixScan struct {
	Generation uint64
	Import     string
	StreamID   string
	Role       string
	Project    string
	Handled    uint64
	Floor      uint64
	Retention  *RetentionDescriptor
	Pending    *PendingSlot
	Target     uint64
	Next       uint64
	Blocker    *MailboxCopy
}

// NewPrefixScan starts the scan of project's stored prefix of lease's role mailbox from above its
// settled bound through target, exclusive.
func NewPrefixScan(lease Lease, project string, target uint64) (PrefixScan, error) {
	if lease.Active == nil {
		return PrefixScan{}, fmt.Errorf("%w: only an Active lease holds positions", ErrInvalidRequest)
	}
	state, ok := lease.Active.Projects[project]
	if !ok {
		return PrefixScan{}, fmt.Errorf("%w: the lease holds no project %s", ErrInvalidRequest, project)
	}
	return newPrefixScan(lease, project, state, target), nil
}

func newPrefixScan(lease Lease, project string, state ProjectState, target uint64) PrefixScan {
	return PrefixScan{
		Generation: lease.Generation, Import: pendingImportOf(lease), StreamID: state.StreamID, Role: lease.Role, Project: project,
		Handled: state.Handled, Floor: state.Floor, Retention: state.Retention, Pending: state.Pending,
		Target: target, Next: min(state.SettledThrough()+1, target),
	}
}

func pendingImportOf(lease Lease) string {
	if a := lease.Active; a != nil && a.PendingImport != nil {
		return a.PendingImport.ActivationID
	}
	return ""
}

func (s PrefixScan) under(lease Lease) bool {
	return s.Generation == lease.Generation && s.Role == lease.Role && s.Import == pendingImportOf(lease)
}

func (s PrefixScan) appliesTo(lease Lease, project string, state ProjectState, target uint64) bool {
	return s.under(lease) && s.StreamID == state.StreamID && s.Project == project && s.Handled == state.Handled &&
		s.Floor == state.Floor && ptrEqual(s.Retention, state.Retention) && samePending(s.Pending, state.Pending) && s.Target == target
}

// resume returns the scan where it still applies, and a new one otherwise. A blocker that got a record of its
// own since the scan stopped at it blocks nothing any more, and the project's state does not show that.
func (s PrefixScan) resume(lease Lease, project string, state ProjectState, target uint64, copies CopyRecords) (PrefixScan, error) {
	if s.appliesTo(lease, project, state, target) {
		if s.Blocker == nil {
			return s, nil
		}
		if own, err := copies.Of(*s.Blocker); err != nil || own == nil {
			return s, err
		}
	}
	return newPrefixScan(lease, project, state, target), nil
}

// Complete reports whether the scan inspected every copy below its target and found none that
// blocks it.
func (s PrefixScan) Complete() bool { return s.Blocker == nil && s.Next >= s.Target }

// ScanPrefix advances scan by one page of at most limit leader-stored copies of its project's
// role mailbox subject, read through mailbox from scan.Next. It skips markers and stops at the
// first data copy below the target, the scan's blocker. The sequence index plays no part: only
// the copies that the stream leader holds are evidence.
//
// It passes an imported copy that no import committed, which a move or a recovery published before it
// stopped: the copy is delivered to nobody, so nothing would ever decide it. bucket shows that by the
// imported key of the copy's publication id, which holds no record that counts under lease
// (FindAdmission), or a record of another copy. A copy whose import is committed and not complete
// still blocks. A copy with a record of its own is passed too, whatever the record says and whether or not a
// build reads the copy: its end is that record's. lease is the read that the decision which returned scan
// took, and another one refuses with ErrInvalidRequest. ErrReadBehind asks the caller for the same page again.
func ScanPrefix(ctx context.Context, bucket Bucket, lease RoleRecord, mailbox Mailbox, scan PrefixScan, limit int) (PrefixScan, error) {
	if scan.Blocker != nil || scan.Next >= scan.Target {
		return scan, nil
	}
	if limit < 1 {
		return scan, fmt.Errorf("%w: a scan page holds at least one copy", ErrInvalidRequest)
	}
	if !scan.under(lease.Lease) {
		return scan, fmt.Errorf("%w: the scan of %s in generation %d under import %q is not of %s", ErrInvalidRequest, scan.Role, scan.Generation, scan.Import, lease.Key)
	}
	subject, err := roleMailbox(scan.Role, scan.Project)
	if err != nil {
		return scan, err
	}
	copies, err := mailbox.Copies(ctx, subject, scan.Next-1, limit)
	if err != nil {
		return scan, err
	}
	for _, c := range copies {
		if c.Sequence >= scan.Target {
			scan.Next = scan.Target
			return scan, nil
		}
		passes := c.StreamID == scan.StreamID
		if passes && !isMarker(c) {
			if passes, err = passedCopy(ctx, bucket, lease, c); err != nil {
				return scan, err
			}
		}
		if !passes {
			blocker := c
			scan.Blocker, scan.Next = &blocker, c.Sequence
			return scan, nil
		}
		scan.Next = c.Sequence + 1
	}
	if len(copies) < limit {
		scan.Next = scan.Target
	}
	return scan, nil
}

func passedCopy(ctx context.Context, bucket Bucket, lease RoleRecord, c MailboxCopy) (bool, error) {
	key, err := FormatKey(KeyInfo{Kind: KindCopyRecord, Generation: lease.Lease.Generation, Role: lease.Lease.Role, Sequence: c.Sequence})
	if err != nil {
		return false, err
	}
	read, held, err := leaderRead(ctx, bucket, key)
	if err != nil {
		return false, err
	}
	if held {
		record, err := DecodeCopyRecord(key, read.Value)
		if err != nil || record.StreamID == c.StreamID && record.StoredAt.Equal(c.StoredAt) {
			return err == nil, err
		}
	} else if err := reflects(read, lease.Revision); err != nil {
		return false, err
	}
	return abandonedImport(ctx, bucket, lease, c)
}

func abandonedImport(ctx context.Context, bucket Bucket, lease RoleRecord, c MailboxCopy) (bool, error) {
	if _, wrapper, err := DecodeStoredRoleCopy(c.Body); err == nil && wrapper.Anchor != nil {
		found, held, err := findRecord(ctx, bucket, lease, ImportedKeyHash(wrapper.PublicationID), time.Time{})
		return err == nil && (!held || found.Record.Send == nil || !found.Record.Send.ownsCopy(c)), err
	}
	return false, nil
}

func (r SendRecord) ownsCopy(c MailboxCopy) bool {
	return r.State == SendAccepting || r.Copy != nil && r.Copy.Sequence == c.Sequence && r.Copy.StreamID == storedStreamID(c)
}

type receiptCase struct {
	r           RoleRecord
	project     string
	state       ProjectState
	publication string
	stream      string
	stored      string
	send        *SendRecord
}

func settledAnswer(state ProjectState, seq uint64) ReceiptDecision {
	position := state.SettledThrough()
	if seq > position {
		position = state.Retention.Through
	}
	return ReceiptDecision{Outcome: ReceiptSettled, Position: position}
}

func checkReceipt(read LeaseRead, req ReceiptRequest, evidence CopyEvidence) (receiptCase, *ReceiptDecision, error) {
	end := func(outcome ReceiptOutcome) (receiptCase, *ReceiptDecision, error) {
		return receiptCase{}, &ReceiptDecision{Outcome: outcome}, nil
	}
	if err := req.check(); err != nil {
		return receiptCase{}, nil, err
	}
	r, gate, err := read.gate()
	if err != nil {
		return receiptCase{}, nil, err
	}
	switch gate {
	case MutationNoLease:
		return end(ReceiptOtherHolder)
	case MutationUnavailable:
		return end(ReceiptRetry)
	}
	a := r.Lease.Active
	switch h := a.Holder; {
	case h == nil || h.Session != req.Session || h.ClientInstanceID != req.ClientInstanceID:
		return end(ReceiptOtherHolder)
	case a.Pair != req.Pair:
		return end(ReceiptOtherPair)
	}
	if err := evidence.Copies.since(r.Lease.Generation, r.Lease.Role, r.Revision); err != nil {
		return receiptCase{}, nil, err
	}
	send, err := evidence.Record.sendAsOf(r.Revision)
	if err != nil {
		return receiptCase{}, nil, err
	}
	c := receiptCase{r: r, send: send}
	var own *CopyRecord
	switch {
	case evidence.Stored != nil:
		project, ok := copyProjectOf(r.Lease.Role, *evidence.Stored)
		if !ok || evidence.Stored.Sequence != req.Sequence {
			return end(ReceiptNotOwed)
		}
		held, err := evidence.Copies.Of(*evidence.Stored)
		if err != nil {
			return receiptCase{}, nil, err
		}
		own = held.own()
		c.project, c.publication, c.stream, c.stored = project, evidence.Stored.PublicationID, evidence.Stored.StreamID, storedStreamID(*evidence.Stored)
	case send != nil:
		if send.Role != r.Lease.Role || send.Copy == nil || send.Copy.Sequence != req.Sequence {
			return end(ReceiptNotOwed)
		}
		if own, err = evidence.Copies.ofSend(*send, r.Lease.Generation, r.Revision); err != nil {
			return receiptCase{}, nil, err
		}
		c.project, c.publication, c.stream, c.stored = send.Project, send.PublicationID, send.Copy.StreamID, send.Copy.StreamID
	default:
		if !req.Scope.Sees(req.Project) {
			return end(ReceiptNotOwed)
		}
		state := a.Projects[req.Project]
		if evidence.Copies.at(state.StreamID, req.Sequence) != nil {
			return end(ReceiptNotOwed)
		}
		if req.Sequence <= state.SettledThrough() || state.Retention.Covers(req.Sequence) {
			d := settledAnswer(state, req.Sequence)
			return receiptCase{}, &d, nil
		}
		return end(ReceiptNotOwed)
	}
	if own != nil || !req.Scope.Sees(c.project) || c.project != req.Project || c.publication != req.PublicationID {
		return end(ReceiptNotOwed)
	}
	state, held := a.Projects[c.project]
	switch {
	case !held:
		state = ProjectState{StreamID: c.stream}
	case evidence.Stored != nil && state.StreamID != c.stream:
		return end(ReceiptRetry)
	}
	c.state = state
	return c, nil, nil
}

func recordsCopy(record SendRecord, role, project string, stored MailboxCopy) (digest, idHash string, err error) {
	digest, idHash, err = sendIdentity(record)
	if err != nil {
		return "", "", err
	}
	own := record.Role == role && record.Project == project && record.PublicationID == stored.PublicationID && digest == stored.Digest.String()
	if own {
		_, wrapper, err := DecodeStoredRoleCopy(stored.Body)
		if err != nil {
			return "", "", err
		}
		own = idHash == admissionIDHash(AdmissionRecord{Send: &SendRecord{Caller: wrapper.Caller, PublicationID: wrapper.PublicationID}})
	}
	if !own {
		return "", "", fmt.Errorf("%w: the record of %q is of another send than the copy at %d", ErrInvalidRequest, record.PublicationID, stored.Sequence)
	}
	return digest, idHash, nil
}

func (c receiptCase) prefix(req ReceiptRequest, evidence CopyEvidence, scan PrefixScan) (*ReceiptDecision, error) {
	if c.send != nil && c.send.State == SendAccepting {
		return &ReceiptDecision{Outcome: ReceiptRetry, Help: HelpComplete, Scan: scan}, nil
	}
	scan, err := scan.resume(c.r.Lease, c.project, c.state, req.Sequence, evidence.Copies)
	switch {
	case err != nil:
		return nil, err
	case scan.Blocker != nil:
		return &ReceiptDecision{Outcome: ReceiptRetry, Help: HelpBlocker, Blocker: scan.Blocker, Scan: scan}, nil
	case scan.Next < scan.Target:
		return &ReceiptDecision{Outcome: ReceiptRetry, Help: HelpScan, Scan: scan}, nil
	}
	return nil, nil
}

// DecideReceipt decides one handled receipt on a read of the role's lease. It first checks that
// the caller is the holder at the lease's pair (OtherHolder, OtherPair), even for a sequence below
// the position. It then takes the project and publication id from the leader-stored copy at the
// named sequence, or from the copy's admission record once the copy has left the stream, never
// from the request: a copy whose project the holder's current token does not see, and a request
// that names another project or publication id, is NotOwed, before any no-op success. So is a copy
// with a record of its own, in every state of that record and before any look at the project's
// progress: nobody gets it as mail, and a success at its sequence would call an unhandled copy below
// it handled. A copy that neither holds is Settled only where the token sees the named project and
// its handled position, floor or descriptor passes the sequence, and NotOwed otherwise. A stored
// copy read under another stream identity than the project's waits (Retry); a record's copy keeps the
// identity stored with
// it. A copy that a pending recipient refusal names, or that comes after one, waits until that
// refusal's slot is clear, also once its position has moved (Retry), and so does a copy whose
// record holds an owed decision, until a drain finishes it. A copy at or below the project's
// settled bound, or inside its descriptor, is Settled with no write, no delivery credit and no
// descriptor removed. Above it, a copy that the stream does not show, or one read without its
// record, waits (Retry), and a record of another send refuses. Otherwise the copy's accepting admission
// is completed first, and the stored-prefix rule applies through scan: an earlier data copy of
// the project blocks the receipt, and an unfinished scan answers Retry with the scan to continue.
// Only then does one compare-and-set on the whole revision read move the project's handled
// position to the sequence, drop an input owner and a descriptor that the position passes, and
// keep every other piece of the lease, the pending slot among them.
func DecideReceipt(read LeaseRead, req ReceiptRequest, evidence CopyEvidence, scan PrefixScan) (ReceiptDecision, error) {
	c, ended, err := checkReceipt(read, req, evidence)
	if err != nil || ended != nil {
		return derefDecision(ended), err
	}
	seq := req.Sequence
	if slot := c.state.Pending; slot != nil && slot.Refusal != nil && slot.Refusal.movesTo() <= seq {
		return ReceiptDecision{Outcome: ReceiptRetry, Help: HelpDrain, Scan: scan}, nil
	}
	if seq <= c.state.SettledThrough() || c.state.Retention.Covers(seq) {
		return settledAnswer(c.state, seq), nil
	}
	if evidence.Stored == nil || c.send == nil {
		return ReceiptDecision{Outcome: ReceiptRetry, Scan: scan}, nil
	}
	if _, _, err := recordsCopy(*c.send, c.r.Lease.Role, c.project, *evidence.Stored); err != nil {
		return ReceiptDecision{}, err
	}
	if c.send.owed(seq) {
		return ReceiptDecision{Outcome: ReceiptRetry, Help: HelpDrain, Scan: scan}, nil
	}
	if d, err := c.prefix(req, evidence, scan); err != nil || d != nil {
		return derefDecision(d), err
	}
	next := c.r.Lease.Active.clone()
	state := c.state
	state.Handled = seq
	if state.Retention != nil && seq > state.Retention.Through {
		state.Retention = nil
	}
	if state.Owner != nil && state.Owner.Sequence <= seq {
		state.Owner = nil
	}
	next.Projects[c.project] = state
	lease := c.r.with(next)
	write, err := c.r.write(WriteReceipt, lease)
	if err != nil {
		return ReceiptDecision{}, err
	}
	return ReceiptDecision{Outcome: ReceiptCommitted, Position: seq, Write: write, Lease: &lease, Credit: true}, nil
}

func derefDecision(d *ReceiptDecision) ReceiptDecision {
	if d == nil {
		return ReceiptDecision{}
	}
	return *d
}

func ptrEqual[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func samePending(a, b *PendingSlot) bool {
	return a == b || a != nil && b != nil && ptrEqual(a.Notice, b.Notice) && ptrEqual(a.Refusal, b.Refusal)
}
