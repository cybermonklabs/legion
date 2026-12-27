package rolelease

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleholder"
)

// ReadTryLimit bounds one try of ServiceRead or ListenerRead, or the caller's remaining deadline
// where that is shorter. A request to a server that still points to a dead leader can get no
// answer at all, so a try that gets none within its limit is asked again at once under a new
// limit while the caller's context lives, and one silent try never waits out the caller's whole
// deadline.
const ReadTryLimit = 2 * time.Second

// ErrReadUnavailable is a role read that tells nothing of the role: ServiceRead or ListenerRead
// failed, a request that got no answer and NATS's no-responders answer among the failures; an
// answer is none that the shared lease-read wire or the listener's role route gives; the listener
// names a record that is neither a lease nor a claim; or the role service's read that follows a
// listener answer of a lease answers no lease, or one whose pair is behind the listener's. It is no
// absence, no no_lease, no holder and no answer that the stack runs no role service, and it
// permits no effect.
var ErrReadUnavailable = errors.New("rolelease: the role read is unavailable")

// ReadAuthority is what grants a role read's answer: the role's lease, on either adapter side, or
// today's claim, which the listener's role route answers for a role that the role service answers
// no_lease for.
type ReadAuthority string

// The authorities of a role read. Only ReadLeased is canonical.
const (
	ReadLeased ReadAuthority = "leased"
	ReadLegacy ReadAuthority = "legacy"
)

// RoleRead is a Reader's answer for one role. A ReadLeased answer carries the lease's pair, whose
// generation is at least 1, and its serving side, with Holder for a held lease and nil for a
// vacant one. A ReadLegacy answer carries the pair of the old path's claim, whose generation is 0 for
// a claim that names none and whose count is 0 where the claim is from before claims had one, the side
// listener, and Holder with the holder state that the route gives, nil for a role that no claim holds.
// So the generation tells no lease from a claim: Authority does. No answer permits a mutation: the role
// service gates each new mutation on its own leader read of the lease (RoleRecord.Mutation), so an
// Activating lease, which reads no_lease, leaves every new mutation unavailable.
type RoleRead struct {
	Authority   ReadAuthority
	Holder      *native.RoleLeaseHolder
	Pair        Pair
	ServingSide native.ServingSide
}

// ListenerAnswer is one answer of the listener's role route GET /v1/roles/<role>: Holder for its
// 200, which names a live holder, or Refusal for its 404, which names a lapsed holder or none.
type ListenerAnswer struct {
	Holder  *listenerwire.RoleHolder
	Refusal *listenerwire.RoleRefusal
}

// Reader reads a role's holder for Dispatch and the daemon over the transport that its caller
// supplies, and reads no bucket.
type Reader struct {
	// ServiceRead sends a lease read's request, the text that native.EncodeRoleLeaseReadRequest
	// writes, to the role service's read endpoint envoy.roles.v1.read.<kind>.<caller> on the
	// caller's own connection, and returns the answer's bytes. Read passes each try a context that
	// ends at the try's limit, ReadTryLimit or the caller's deadline if that is sooner, and
	// ServiceRead returns when that context ends. A try that fails once its limit has passed, with
	// whatever error, got no answer, and Read asks again while the caller's deadline lasts; NATS's
	// no-responders answer and every other failure before the limit make the read unavailable.
	ServiceRead func(ctx context.Context, request []byte) ([]byte, error)
	// ListenerRead is the caller's reader of the listener's role route for role. Read bounds and
	// repeats its tries as it does ServiceRead's, and ListenerRead returns when its context ends;
	// every other failure makes the read unavailable.
	ListenerRead func(ctx context.Context, role string) (ListenerAnswer, error)
}

// Read reads role, a role claim key such as <project>.<role>. The role service's lease answer,
// held or vacant on either adapter side, is the answer. Only its explicit no_lease answer makes
// Read call ListenerRead. A listener answer of a lease, held or vacant (holder_record), shows that the
// role's lease was acquired between the reads, so Read reads the role service again and answers its
// lease unless that is behind the listener's. An answer of a claim is that claim. A listener older than
// holder_record names no record: beside a generation above 0 its answer is taken for a lease's, since
// that listener writes none with a claim, and otherwise it gives the claim. Every other outcome is
// ErrReadUnavailable, wrapping its cause, and so is a read whose caller's deadline ends with no
// answer. A role that names no role mailbox is ErrInvalidRequest, and Read sends nothing for it.
func (r Reader) Read(ctx context.Context, role string) (RoleRead, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return RoleRead{}, fmt.Errorf("%w: %q is no role key: %w", ErrInvalidRequest, role, err)
	}
	request, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: claim.Role, Project: claim.Project})
	if err != nil {
		return RoleRead{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	lease, err := r.serviceRead(ctx, request)
	switch {
	case err != nil:
		return RoleRead{}, err
	case lease.Result == native.LeaseResultLease:
		return leasedRead(lease)
	}
	answer, err := askAgain(ctx, func(try context.Context) (ListenerAnswer, error) { return r.ListenerRead(try, role) })
	if err != nil {
		return RoleRead{}, fmt.Errorf("%w: the listener's role route: %w", ErrReadUnavailable, err)
	}
	read, record, err := answer.claim()
	if err != nil {
		return RoleRead{}, err
	}
	named := read.Pair
	switch {
	case record == listenerwire.HolderRecordClaim, record == "" && named.Generation == 0:
		return read, nil
	case record != "" && record != listenerwire.HolderRecordLease:
		return RoleRead{}, fmt.Errorf("%w: the listener read a record %q of the role, which is neither a lease nor a claim", ErrReadUnavailable, record)
	}
	lease, err = r.serviceRead(ctx, request)
	switch {
	case err != nil:
		return RoleRead{}, err
	case lease.Result != native.LeaseResultLease:
		return RoleRead{}, fmt.Errorf("%w: the listener names the pair %+v of a record %q, and the role service's next read answers %s", ErrReadUnavailable, named, record, lease.Result)
	}
	leased, err := leasedRead(lease)
	if err != nil {
		return RoleRead{}, err
	}
	if leased.Pair.Less(named) {
		return RoleRead{}, fmt.Errorf("%w: the listener names the pair %+v, and the role service's next read is behind it at %+v", ErrReadUnavailable, named, leased.Pair)
	}
	return leased, nil
}

func (r Reader) serviceRead(ctx context.Context, request []byte) (native.RoleLeaseRead, error) {
	answer, err := askAgain(ctx, func(try context.Context) ([]byte, error) { return r.ServiceRead(try, request) })
	if err != nil {
		return native.RoleLeaseRead{}, fmt.Errorf("%w: the role service's lease read: %w", ErrReadUnavailable, err)
	}
	read, err := native.DecodeRoleLeaseRead(answer)
	if err != nil {
		return native.RoleLeaseRead{}, fmt.Errorf("%w: the role service's answer: %w", ErrReadUnavailable, err)
	}
	return read, nil
}

func askAgain[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	for {
		deadline, bounded := ctx.Deadline()
		now := time.Now()
		if bounded && !now.Before(deadline) {
			var none T
			return none, context.DeadlineExceeded
		}
		limit := now.Add(ReadTryLimit)
		last := bounded && !deadline.After(limit)
		if last {
			limit = deadline
		}
		try, cancel := context.WithDeadline(ctx, limit)
		answer, err := ask(try)
		silent := !last && err != nil && !time.Now().Before(limit) && ctx.Err() == nil
		cancel()
		if !silent {
			return answer, err
		}
	}
}

func leasedRead(lease native.RoleLeaseRead) (RoleRead, error) {
	pair := Pair{Generation: lease.HolderGeneration, Count: lease.HolderEpoch}
	if err := CheckPair(pair); err != nil {
		return RoleRead{}, fmt.Errorf("%w: the role service's answer: %w", ErrReadUnavailable, err)
	}
	return RoleRead{
		Authority:   ReadLeased,
		Holder:      lease.Holder,
		Pair:        pair,
		ServingSide: lease.ServingSide,
	}, nil
}

func (a ListenerAnswer) claim() (RoleRead, listenerwire.HolderRecord, error) {
	var (
		holder, instance string
		state            listenerwire.SessionState
		record           listenerwire.HolderRecord
		epoch            uint64
		generation       *uint64
	)
	switch {
	case a.Holder != nil && a.Refusal == nil && a.Holder.Holder != "":
		h := a.Holder
		holder, instance, state, record, epoch, generation = h.Holder, h.ClientInstanceID, h.HolderState, h.HolderRecord, h.HolderEpoch, h.HolderGeneration
	case a.Refusal != nil && a.Holder == nil && roleholder.IsNoHolderReason(string(a.Refusal.Reason)):
		f := a.Refusal
		holder, instance, state, record, epoch, generation = f.Holder, f.ClientInstanceID, f.HolderState, f.HolderRecord, f.HolderEpoch, f.HolderGeneration
	default:
		return RoleRead{}, "", fmt.Errorf("%w: the listener's role route answers neither a holder nor a role that no live session holds", ErrReadUnavailable)
	}
	read := RoleRead{Authority: ReadLegacy, Pair: Pair{Count: epoch}, ServingSide: native.ServingListener}
	if generation != nil {
		read.Pair.Generation = *generation
	}
	if claimed := record == listenerwire.HolderRecordClaim || record == "" && read.Pair.Generation == 0; claimed && epoch != 0 {
		pair, err := LegacyPair(read.Pair.Generation+1, epoch)
		if err != nil {
			return RoleRead{}, "", fmt.Errorf("%w: the listener's claim: %w", ErrReadUnavailable, err)
		}
		read.Pair = pair
	}
	if holder == "" {
		return read, record, nil
	}
	switch s := native.HolderState(state); s {
	case native.HolderLive, native.HolderUnresponsive, native.HolderGone:
		read.Holder = &native.RoleLeaseHolder{Session: holder, ClientInstanceID: instance, HolderState: s}
		return read, record, nil
	}
	return RoleRead{}, "", fmt.Errorf("%w: the listener names holder %s in state %q, which is no holder state", ErrReadUnavailable, holder, state)
}
