package envoy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RoleHolder is a session that holds a role, as Envoy's role service names it. Its State is StateLive,
// StateUnresponsive or StateGone, and a session in each of them holds the role. LastSeen is in Unix
// milliseconds, or 0 where nobody has seen the session. Epoch rises with each new holder of the role
// and with each new process of one.
type RoleHolder struct {
	SessionID string
	State     string
	LastSeen  int64
	Epoch     uint64
}

// HeldRole is a role and the session that holds it. Role is the role's claim key (contracts.RoleClaimKey),
// the form of a Session's Roles.
type HeldRole struct{ Role, SessionID string }

// RoleHolders says who holds a role. Holder's error matches ErrNoRoleHolder where nobody does, and
// ErrUnavailable and ErrUnreachable where nobody can say: a caller then asks again, and never takes it
// for "nobody". Holders gives every held role whose holder Envoy's role service knows, or such an error
// and none of them.
type RoleHolders interface {
	Holder(ctx context.Context, role string) (RoleHolder, error)
	Holders(ctx context.Context) ([]HeldRole, error)
}

// RoleReadClient is what a RoleReader needs of envoybus.RoleService, whose comments say what each error
// means.
type RoleReadClient interface {
	Read(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error)
	Holders(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error)
}

// RoleReader reads from Envoy's role service who holds a role.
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

// Holder asks for the holder of role, for at most CallWindow.
func (r *RoleReader) Holder(ctx context.Context, role string) (RoleHolder, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return RoleHolder{}, nobodyHolds(role)
	}
	request, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: claim.Role, Project: claim.Project})
	if err != nil {
		return RoleHolder{}, nobodyHolds(role)
	}
	read, err := askRoleService(ctx, r, r.service.Read, request, native.DecodeRoleLeaseRead)
	switch {
	case err != nil:
	case read.Result == native.LeaseResultNoLease, read.Result == native.LeaseResultLease && read.Holder == nil:
		return RoleHolder{}, nobodyHolds(role)
	case read.Result == native.LeaseResultLease:
		holder := RoleHolder{SessionID: read.Holder.Session, State: string(read.Holder.HolderState), Epoch: read.HolderEpoch}
		if read.Holder.LastSeen != nil {
			holder.LastSeen = *read.Holder.LastSeen
		}
		return holder, nil
	default:
		err = fmt.Errorf("the role service answered %s", read.Result)
		if read.Result == native.LeaseResultNotAllowed {
			r.fault(string(read.Result), err.Error())
		}
	}
	return RoleHolder{}, unreachable(fmt.Errorf("%w: who holds the role %s cannot be read: %w", ErrUnavailable, role, err))
}

// Holders asks for every held role, page by page, each for at most CallWindow.
func (r *RoleReader) Holders(ctx context.Context) ([]HeldRole, error) {
	var held []HeldRole
	after := ""
	for {
		page, err := r.page(ctx, after)
		if err != nil {
			return nil, err
		}
		for _, holder := range page.Holders {
			held = append(held, HeldRole{Role: contracts.RoleClaimKey(holder.Project, holder.Role), SessionID: holder.Session})
		}
		if page.Next == "" {
			return held, nil
		}
		after = page.Next
	}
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
		return native.RoleHoldersAnswer{}, unreachable(fmt.Errorf("%w: who holds each role cannot be read: %w", ErrUnavailable, err))
	}
	return page, nil
}

func nobodyHolds(role string) error {
	return roleRefusalError{kind: ErrNoRoleHolder, reason: "no session holds the role " + role}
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
		if words, refused := envoybus.ServerRefusal(err); refused || errors.Is(err, envoybus.ErrRefused) {
			r.fault(roleRightRefused, cmp.Or(words, err.Error()))
		}
		return none, err
	}
	if words, failed := roleServiceError(answer); failed {
		return none, errors.New(words)
	}
	read, err := decode(answer.Body)
	if err != nil {
		return none, fmt.Errorf("the role service's answer cannot be read: %w", err)
	}
	return read, nil
}

func roleServiceError(reply envoybus.RoleServiceAnswer) (words string, failed bool) {
	code := reply.Headers[micro.ErrorCodeHeader]
	if len(code) == 0 {
		return "", false
	}
	return fmt.Sprintf("the role service answered %s: %s", code[0], strings.Join(reply.Headers[micro.ErrorHeader], ", ")), true
}

func (r *RoleReader) fault(reason, words string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if count, due := r.lines.count(r.clock.Now(), reason); due {
		r.log.Error("dispatch: Envoy does not let Dispatch read who holds a role", "reason", reason, "count", count, "error", words)
	}
}
