package envoy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

// RoleHolder is the session that holds a role, and its process that took the role, which is empty where that process
// gave no id. Epoch rises with each new holder of the role and with each new process of one.
type RoleHolder struct {
	SessionID        string
	ClientInstanceID string
	Epoch            uint64
}

// RoleReadClient is what a RoleReader needs of envoybus.RoleService, whose comments say what each error
// means.
type RoleReadClient interface {
	Read(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error)
}

// RoleReader reads from Envoy's role service who holds a role. A listener knows that of no role which the
// role service serves, and the role service asks a listener about each of the others.
type RoleReader struct {
	caller  RoleCaller
	service RoleReadClient
	clock   clock.Clock
	log     *slog.Logger

	mu    sync.Mutex
	lines roleLines
}

// NewRoleReader reads as caller on service, whose connection the RoleSender of the same process can share.
func NewRoleReader(caller RoleCaller, service RoleReadClient, clk clock.Clock, log *slog.Logger) *RoleReader {
	return &RoleReader{caller: caller, service: service, clock: clk, log: log, lines: roleLines{}}
}

// Holder asks for the holder of role, for at most CallWindow. Its error matches ErrNoRoleHolder where nobody
// holds the role, and ErrUnavailable and ErrUnreachable where nobody can say: a caller then asks again, and
// never takes it for "nobody".
func (r *RoleReader) Holder(ctx context.Context, role string) (RoleHolder, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil || !contracts.ValidRoleName(claim.Role) {
		return RoleHolder{}, nobodyHolds(role)
	}
	request, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: claim.Role, Project: claim.Project})
	if err != nil {
		return RoleHolder{}, nobodyHolds(role)
	}
	read, err := r.ask(ctx, request)
	switch {
	case err != nil:
	case read.Result == native.LeaseResultNoLease, read.Result == native.LeaseResultLease && read.Holder == nil:
		return RoleHolder{}, nobodyHolds(role)
	case read.Result == native.LeaseResultLease:
		return RoleHolder{
			SessionID: read.Holder.Session, ClientInstanceID: read.Holder.ClientInstanceID, Epoch: read.HolderEpoch,
		}, nil
	default:
		err = fmt.Errorf("the role service answered %s", read.Result)
		if read.Result == native.LeaseResultNotAllowed {
			r.fault(string(read.Result), err.Error())
		}
	}
	return RoleHolder{}, unreachable(fmt.Errorf("%w: who holds the role %s cannot be read: %w", ErrUnavailable, role, err))
}

// RoleClaim is Holder for a reader of claims (roleresolution.ClaimStore): a role that nobody holds has an empty claim
// and no error.
func (r *RoleReader) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	holder, err := r.Holder(ctx, role)
	if errors.Is(err, ErrNoRoleHolder) {
		return roleresolution.RoleClaim{}, nil
	}
	return roleresolution.RoleClaim{HolderSessionID: holder.SessionID, BoundEpoch: holder.Epoch}, err
}

func nobodyHolds(role string) error {
	return roleRefusalError{kind: ErrNoRoleHolder, reason: "no holder for role " + role}
}

func (r *RoleReader) ask(ctx context.Context, request []byte) (native.RoleLeaseRead, error) {
	asking, cancel := r.clock.WithTimeout(ctx, CallWindow)
	defer cancel()
	answer, err := r.service.Read(asking, r.caller.stated, request)
	if err != nil {
		if words, refused := envoybus.ServerRefusal(err); refused || errors.Is(err, envoybus.ErrRefused) {
			r.fault(roleRightRefused, cmp.Or(words, err.Error()))
		}
		return native.RoleLeaseRead{}, err
	}
	if _, words, failed := roleServiceError(answer); failed {
		return native.RoleLeaseRead{}, errors.New(words)
	}
	read, err := native.DecodeRoleLeaseRead(answer.Body)
	if err != nil {
		return native.RoleLeaseRead{}, fmt.Errorf("the role service's answer cannot be read: %w", err)
	}
	return read, nil
}

func (r *RoleReader) fault(reason, words string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if count, due := r.lines.count(r.clock.Now(), reason); due {
		r.log.Error("dispatch: Envoy does not let Dispatch read who holds a role", "reason", reason, "count", count, "error", words)
	}
}

// Role is the session that holds role and how it stands. A holder that no longer runs is gone and no
// ErrNoRoleHolder: its claim stands, and the post that waits for the role can still come to it.
func (d *Direct) Role(ctx context.Context, role string) (Session, error) {
	if d.roles == nil {
		return d.roleRoutes.Role(ctx, role)
	}
	held, err := d.roles.Holder(ctx, role)
	if err != nil {
		return Session{}, err
	}
	holder, _, err := d.running(ctx, held.SessionID, &held.ClientInstanceID)
	err = d.sessionFailure(held.SessionID, err)
	if errors.Is(err, ErrNotFound) {
		holder, err = Session{SessionID: held.SessionID, State: StateGone}, nil
	}
	if err != nil {
		return Session{}, err
	}
	holder.Roles, holder.HolderEpoch = []string{role}, held.Epoch
	return holder, nil
}
