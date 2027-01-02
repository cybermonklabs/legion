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

// HeldRoles is every role that Envoy's role service serves and that somebody can hold, by its claim key
// (contracts.RoleClaimKey), the form of a Session's Roles. Holders gives each one's session. Unreadable names
// those whose holder the role service cannot read: one of them can be held, so nobody takes it for free.
type HeldRoles struct {
	Holders    map[string]string
	Unreadable map[string]struct{}
}

// RoleReadClient is what a RoleReader needs of envoybus.RoleService, whose comments say what each error
// means.
type RoleReadClient interface {
	Read(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error)
	Holders(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error)
}

// RoleReader reads from Envoy's role service who holds a role. A listener knows that of no role which the
// role service serves, and the role service asks a listener about each of the others.
type RoleReader struct {
	caller  RoleCaller
	service RoleReadClient
	clock   clock.Clock
	log     *slog.Logger
	waits   *roleWaits

	mu    sync.Mutex
	lines roleLines
}

// NewRoleReader reads as caller on service.
func NewRoleReader(caller RoleCaller, service RoleReadClient, clk clock.Clock, log *slog.Logger) *RoleReader {
	return &RoleReader{caller: caller, service: service, clock: clk, log: log, waits: newRoleWaits(clk, log), lines: roleLines{}}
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
	read, err := askRoleService(ctx, r, r.service.Read, request, native.DecodeRoleLeaseRead)
	if err == nil && read.Result != native.LeaseResultLease && read.Result != native.LeaseResultNoLease {
		err = fmt.Errorf("the role service answered %s", read.Result)
	}
	if err != nil {
		unread := roleUnreadError{fmt.Errorf("the role service did not say who holds the role %s: %w", role, err)}
		switch {
		case read.Result == native.LeaseResultNotAllowed:
			r.fault(string(read.Result), err.Error())
		case r.rightRefused(err):
		case !errors.Is(ctx.Err(), context.Canceled):
			r.waits.unavailable(roleMessage{role: role}, unread.Error())
		}
		return RoleHolder{}, unreachable(unread)
	}
	r.waits.answered()
	if read.Result == native.LeaseResultNoLease || read.Holder == nil {
		return RoleHolder{}, nobodyHolds(role)
	}
	return RoleHolder{
		SessionID: read.Holder.Session, ClientInstanceID: read.Holder.ClientInstanceID, Epoch: read.HolderEpoch,
	}, nil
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

// Holders asks for every held role, page by page, each for at most CallWindow. It gives every page or an
// error that matches ErrUnavailable and ErrUnreachable, and then nothing of the pages before it.
func (r *RoleReader) Holders(ctx context.Context) (HeldRoles, error) {
	held := HeldRoles{Holders: map[string]string{}, Unreadable: map[string]struct{}{}}
	for after := ""; ; {
		page, err := r.page(ctx, after)
		if err != nil {
			return HeldRoles{}, err
		}
		for _, role := range page.Unreadable {
			held.Unreadable[contracts.RoleClaimKey(role.Project, role.Role)] = struct{}{}
		}
		for _, role := range page.Holders {
			held.Holders[contracts.RoleClaimKey(role.Project, role.Role)] = role.Session
		}
		if after = page.Next; after == "" {
			break
		}
	}
	for role := range held.Holders {
		delete(held.Unreadable, role)
	}
	return held, nil
}

// ListenerServesAll asks once, for at most CallWindow, whether the listener still serves every group of
// roles. It is false from the first moment of the move of a group.
func (r *RoleReader) ListenerServesAll(ctx context.Context) (bool, error) {
	page, err := r.page(ctx, "")
	return page.ListenerServesAll, err
}

func (r *RoleReader) page(ctx context.Context, after string) (native.RoleHoldersAnswer, error) {
	var page native.RoleHoldersAnswer
	request, err := native.EncodeRoleHoldersRequest(native.RoleHoldersRequest{After: after})
	if err == nil {
		page, err = askRoleService(ctx, r, r.service.Holders, request, native.DecodeRoleHoldersAnswer)
	}
	if err == nil && page.Result != native.RoleHoldersResultPage {
		err = fmt.Errorf("the role service answered %s", page.Result)
	}
	if err != nil {
		r.rightRefused(err)
		return native.RoleHoldersAnswer{}, unreachable(roleUnreadError{fmt.Errorf("the role service did not say who holds each role: %w", err)})
	}
	return page, nil
}

func askRoleService[T any](
	ctx context.Context, r *RoleReader, ask func(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error), request []byte,
	decode func([]byte) (T, error),
) (T, error) {
	var none T
	asking, cancel := r.clock.WithTimeout(ctx, CallWindow)
	defer cancel()
	answer, err := ask(asking, r.caller.stated, request)
	if err != nil {
		return none, err
	}
	if _, words, failed := roleServiceError(answer); failed {
		return none, errors.New(words)
	}
	read, err := decode(answer.Body)
	if err != nil {
		return none, fmt.Errorf("the role service's answer cannot be read: %w", err)
	}
	return read, nil
}

func (r *RoleReader) rightRefused(err error) bool {
	words, refused := envoybus.ServerRefusal(err)
	if !refused && !errors.Is(err, envoybus.ErrRefused) {
		return false
	}
	r.fault(roleRightRefused, cmp.Or(words, err.Error()))
	return true
}

func (r *RoleReader) fault(reason, words string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if count, due := r.lines.count(r.clock.Now(), reason); due {
		r.log.Error("dispatch: Envoy does not let Dispatch read who holds a role", "reason", reason, "count", count, "error", words)
	}
}

// roleUnreadError is an ErrUnavailable whose text names the role service, which ErrUnavailable's own does not.
type roleUnreadError struct{ error }

func (roleUnreadError) Is(target error) bool { return target == ErrUnavailable }

func (e roleUnreadError) Unwrap() error { return e.error }

func (r *RoleReader) role(ctx context.Context, role string, session func(ctx context.Context, held RoleHolder) (Session, error)) (Session, error) {
	held, err := r.Holder(ctx, role)
	if err != nil {
		return Session{}, err
	}
	holder, err := session(ctx, held)
	if errors.Is(err, ErrNotFound) {
		holder, err = Session{SessionID: held.SessionID, State: StateGone}, nil
	}
	if err != nil {
		return Session{}, err
	}
	holder.Roles, holder.HolderEpoch = []string{role}, held.Epoch
	return holder, nil
}

// Role is the session that holds role and how it stands. A holder that no longer runs is gone and no
// ErrNoRoleHolder: its claim stands, and the post that waits for the role can still come to it.
func (d *Direct) Role(ctx context.Context, role string) (Session, error) {
	if d.roles == nil {
		return d.roleRoutes.Role(ctx, role)
	}
	return d.roles.role(ctx, role, func(ctx context.Context, held RoleHolder) (Session, error) {
		holder, _, err := d.running(ctx, held.SessionID, &held.ClientInstanceID)
		return holder, d.sessionFailure(held.SessionID, err)
	})
}
