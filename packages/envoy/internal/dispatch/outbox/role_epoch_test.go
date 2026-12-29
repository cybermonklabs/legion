package outbox

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

type leasedRoles struct {
	claims  Deps
	service dispatchenvoy.RoleHolders

	mu   sync.Mutex
	held map[string]dispatchenvoy.RoleHolder
}

func (h *leasedRoles) set(role, session string, epoch uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]dispatchenvoy.RoleHolder{}
	}
	h.held[role] = dispatchenvoy.RoleHolder{SessionID: session, State: dispatchenvoy.StateLive, Epoch: epoch}
}

func (h *leasedRoles) Holder(ctx context.Context, role string) (dispatchenvoy.RoleHolder, error) {
	if h.service != nil {
		return h.service.Holder(ctx, role)
	}
	h.mu.Lock()
	holder, held := h.held[role]
	h.mu.Unlock()
	switch {
	case held:
		return holder, nil
	case h.claims.RoleClaims == nil:
		return holder, dispatchenvoy.ErrNoRoleHolder
	}
	claimed, err := roleresolution.ResolveHolder(ctx, h.claims.RoleClaims, h.claims.Sessions, role)
	switch {
	case err != nil:
		return holder, errors.Join(dispatchenvoy.ErrUnavailable, dispatchenvoy.ErrUnreachable, err)
	case claimed.Holder == "":
		return holder, dispatchenvoy.ErrNoRoleHolder
	}
	return dispatchenvoy.RoleHolder{
		SessionID: claimed.Holder, State: string(claimed.HolderState), LastSeen: claimed.LastSeen, Epoch: max(claimed.HolderEpoch, 1),
	}, nil
}

func (h *leasedRoles) Holders(context.Context) ([]dispatchenvoy.HeldRole, error) {
	return nil, errors.New("the outbox reads every holder")
}

func raiseRole(t *testing.T, database *store.Store, role string, epoch uint64) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return rolefence.Raise(t.Context(), tx, role, epoch)
	}); err != nil {
		t.Fatalf("raise %s to %d: %v", role, epoch, err)
	}
}

func requireRoleEpoch(t *testing.T, database *store.Store, role string, want uint64) {
	t.Helper()
	var got uint64
	if err := database.Pool.QueryRow(t.Context(), `select holder_epoch from role_epochs where role = $1`, role).Scan(&got); err != nil {
		t.Fatalf("read the epoch of %s: %v", role, err)
	}
	if got != want {
		t.Errorf("the epoch of %s is %d, want %d", role, got, want)
	}
}

func requireRoleOfSession(t *testing.T, database *store.Store, session, want string) {
	t.Helper()
	parts, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindSession, session, []string{graphstore.TuplePartOf})
	if err != nil {
		t.Fatalf("read what %s is part of: %v", session, err)
	}
	got := ""
	if len(parts) != 0 {
		got = parts[0].ToID
	}
	if got != want {
		t.Errorf("%s is part of %q, want %q", session, got, want)
	}
}

func eventForRoles(t *testing.T, rig *roleRig, roles ...string) model.Event {
	t.Helper()
	seedIssue(t, rig.database, "T-1", nil)
	named := make([]string, len(roles))
	for index, role := range roles {
		named[index] = "role:" + role
	}
	return appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.AskAnsweredEventPayload{NamedTargets: named},
	})
}

func deliveredAt(session string, epoch uint64) rolesend.Answer {
	return rolesend.Answer{Outcome: rolesend.Delivered, EventID: "stored", Holder: session, HolderEpoch: epoch}
}

func TestALateAnswerNamesNoFormerHolder(t *testing.T) {
	t.Parallel()
	const (
		movedRole, former, later = "moved-role", "ses_former", "ses_later"
		steadyRole, steady       = "steady-role", "ses_steady"
	)
	t.Run("a batch with two roles", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		var sends sync.Map
		deps := rig.deps()
		deps.RoleHolders = &leasedRoles{}
		deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
			if _, again := sends.LoadOrStore(request.Role, true); again {
				t.Errorf("the copy for %s was sent again", request.Role)
			}
			if request.Role == steadyRole {
				return deliveredAt(steady, 9)
			}
			raiseRole(t, rig.database, movedRole, 6)
			return deliveredAt(former, 5)
		})
		event := eventForRoles(t, rig, movedRole, steadyRole)
		outbox := holding(t, deps)
		outbox.scan(t.Context(), unfenced{})
		outbox.scan(t.Context(), unfenced{})

		if publishedAt(t, rig.database, event.ID) == nil {
			t.Error("the event is still owed, want it settled: both roles have their copy")
		}
		if holder := currentHolder(t, rig.database, movedRole); holder != "" {
			t.Errorf("%s is held by %q, want nobody: the answer came after its later holder acted", movedRole, holder)
		}
		requireRoleOfSession(t, rig.database, former, "")
		requireRoleEpoch(t, rig.database, movedRole, 6)
		if holder := currentHolder(t, rig.database, steadyRole); holder != steady {
			t.Errorf("%s is held by %q, want %s", steadyRole, holder, steady)
		}
		requireRoleOfSession(t, rig.database, steady, steadyRole)
		requireRoleEpoch(t, rig.database, steadyRole, 9)
	})
	t.Run("a repeat answered with the holder of its first try", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		told := &toldRoles{}
		told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "a third send"}, deliveredAt(later, 6), deliveredAt(former, 5))
		deps := rig.deps()
		deps.RoleHolders, deps.RoleSender = &leasedRoles{}, told
		written := routedEvents(t, rig.database, rig.broker, "T-1", movedRole, model.Actor{Kind: "user", ID: "alice"}, 2)
		holding(t, deps).scan(t.Context(), unfenced{})

		for _, event := range written {
			if publishedAt(t, rig.database, event.ID) == nil {
				t.Errorf("event %d is still owed, want it settled", event.ID)
			}
		}
		if holder := currentHolder(t, rig.database, movedRole); holder != later {
			t.Errorf("%s is held by %q, want %s, whose answer has the higher epoch", movedRole, holder, later)
		}
		requireRoleOfSession(t, rig.database, former, "")
		requireRoleEpoch(t, rig.database, movedRole, 6)
	})
}

func TestABatchRaisesItsRolesInTheOrderOfTheirKeys(t *testing.T) {
	t.Parallel()
	const first, last = "a-role", "b-role"
	rig := newRoleRig(t)
	raiseRole(t, rig.database, first, 1)
	raiseRole(t, rig.database, last, 1)
	deps := rig.deps()
	deps.RoleHolders = &leasedRoles{}
	deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer { return deliveredAt("ses_"+request.Role, 2) })
	event := eventForRoles(t, rig, last, first)

	hold, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if err := rolefence.Raise(t.Context(), hold, first, 1); err != nil {
		t.Fatalf("hold %s: %v", first, err)
	}
	scanned := make(chan struct{})
	outbox := holding(t, deps)
	go func() {
		defer close(scanned)
		outbox.scan(context.Background(), unfenced{})
	}()
	storetest.WaitForLockWaiters(t, hold, 1)
	var epoch int64
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select holder_epoch from role_epochs where role = $1 for update nowait`, last).Scan(&epoch); err != nil {
		t.Errorf("the batch holds %s while it waits for %s: %v", last, first, err)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the batch to end", scanned)
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Error("the event is still owed, want it settled")
	}
	requireRoleEpoch(t, rig.database, first, 2)
	requireRoleEpoch(t, rig.database, last, 2)
}
