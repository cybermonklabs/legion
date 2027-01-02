//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	pinnedRetryRole   = "legion-priv-priv-1-reviewer"
	pinnedRetryHolder = "priv-held-session"
)

type pinnedRoleRetryRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	sends    func() int
	front    *apitest.RoleHolderFront
}

func newPinnedRoleRetryRig(t *testing.T) pinnedRoleRetryRig {
	t.Helper()
	listener := apitest.NewStoppedAgentListener(t)
	front := apitest.NewRoleHolderFront(t, listener, pinnedRetryRole, pinnedRetryHolder, "live")
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: front.URL})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	apitest.SeedExec(t, database, "the projects that the holder's logins named", `
		insert into agent_sessions (id, target_project_keys) values ($1, $2::text[])
		on conflict (id) do update set target_project_keys = excluded.target_project_keys`,
		pinnedRetryHolder, []string{apitest.PrivateTestProject, "TEST"})
	sends := func() int { return len(listener.Sent()) + len(listener.Published()) }
	return pinnedRoleRetryRig{handler: handler, database: database, deps: deps, sends: sends, front: front}
}

func (rig pinnedRoleRetryRig) listCarolOnPriv(t *testing.T, listed bool) {
	t.Helper()
	change, what := access.AddPrincipal, "list carol on "+apitest.PrivateTestProject
	if !listed {
		change, what = access.RemovePrincipal, "take carol off "+apitest.PrivateTestProject
	}
	apitest.AccessWrite(t, rig.database, what, func(tx pgx.Tx) error {
		_, _, err := change(t.Context(), tx, rig.deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.RestrictedCarol,
			model.Actor{Kind: "user", ID: "bob"})
		return err
	})
}

func (rig pinnedRoleRetryRig) restorePinnedAttempt(t *testing.T, id string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = $2 and attempt = 1
	`, id, "role:"+pinnedRetryRole); err != nil {
		t.Fatalf("restore the pending role attempt of %s: %v", id, err)
	}
	apitest.StrandIntentsForARetry(t, rig.database, id)
}

func (rig pinnedRoleRetryRig) resumePinnedAttempt(t *testing.T, id string) model.CommentDelivery {
	t.Helper()
	apitest.StrandIntentsOf(t, rig.database, id)
	settled := testserver.SettledCommentDeliveries(t, rig.database, id)
	if len(settled) != 1 || settled[0].Attempt != 1 {
		t.Fatalf("retry %s settled attempts %#v, want the pinned attempt 1 resumed", id, settled)
	}
	return settled[0]
}

func TestAPinnedRoleMessageRetryRechecksTheWritersAccess(t *testing.T) {
	t.Parallel()
	rig := newPinnedRoleRetryRig(t)
	post := func() string {
		t.Helper()
		id, attempt := testserver.MessageRole(t, rig.handler, rig.database, "TEST-1", pinnedRetryRole, apitest.RestrictedCarol)
		if attempt.State != model.DeliveryStateSent || attempt.SessionID != pinnedRetryHolder || attempt.EnvelopeID == nil {
			t.Fatalf("initial role attempt = %#v, want a send pinned to %s", attempt, pinnedRetryHolder)
		}
		return id
	}
	stranded := func() string {
		t.Helper()
		id := post()
		strandMessageAttempt(t, rig.database, id)
		return id
	}
	retry := func(id string) model.MessageDelivery {
		t.Helper()
		response := apitest.RetryDelivery(t, rig.handler, id, "btw", apitest.RestrictedCarol)
		if response.Code != http.StatusCreated {
			t.Fatalf("retry %s: status=%d body=%s", id, response.Code, response.Body.String())
		}
		return testserver.SettledMessageDelivery(t, rig.database, id, 2)
	}

	rig.listCarolOnPriv(t, true)
	resumed := post()
	rig.restorePinnedAttempt(t, resumed)
	before, roleReads := rig.sends(), rig.front.Reads.Load()
	if attempt := rig.resumePinnedAttempt(t, resumed); attempt.State != model.DeliveryStateSent ||
		core.DerefForTest(attempt.SessionID) != pinnedRetryHolder || rig.sends() != before+1 {
		t.Fatalf("resumed pinned attempt = %#v, new sends = %d, want one send to %s", attempt, rig.sends()-before, pinnedRetryHolder)
	}
	if rig.front.Reads.Load() != roleReads {
		t.Errorf("resumed pinned attempt made %d role reads, want none: the attempt names its session", rig.front.Reads.Load()-roleReads)
	}

	allowed, revoked := stranded(), stranded()
	before, roleReads = rig.sends(), rig.front.Reads.Load()
	if attempt := retry(allowed); attempt.State != model.DeliveryStateSent || attempt.SessionID != pinnedRetryHolder || rig.sends() != before+1 {
		t.Fatalf("authorized retry = %#v, new sends = %d, want one send to %s", attempt, rig.sends()-before, pinnedRetryHolder)
	}
	if reads := rig.front.Reads.Load() - roleReads; reads != 1 {
		t.Errorf("authorized retry made %d role reads, want one: the Retry opens a new attempt that names no session, which looks the holder up", reads)
	}

	rig.listCarolOnPriv(t, false)
	before, roleReads = rig.sends(), rig.front.Reads.Load()
	attempt := retry(revoked)
	if attempt.State != model.DeliveryStateFailed || attempt.EnvelopeID != nil || core.DerefForTest(attempt.Error) != listenerwire.NoRoleHolderError(pinnedRetryRole) {
		t.Errorf("retry after access removal = %#v, want an ordinary no-holder failure without an envelope", attempt)
	}
	if rig.sends() != before || rig.front.Reads.Load() != roleReads {
		t.Errorf("retry after access removal made %d sends and %d role reads, want none", rig.sends()-before, rig.front.Reads.Load()-roleReads)
	}
}

// TestAPinnedRoleMentionRetryRechecksTheWritersAccess has the relay try attempt 1 again, the attempt
// that names the role's holder, and then has the writer Retry: a person's Retry of a mention opens a
// new attempt that names no session, which asks the writer rule as a first send does. The restore of
// attempt 1 leaves its intent tried with no cause, which reads as a try that began and was never
// recorded, so the attempt keeps that the mention may have arrived (rolesend.EarlierCause), with the
// writer rule's refusal as its resolve error.
func TestAPinnedRoleMentionRetryRechecksTheWritersAccess(t *testing.T) {
	t.Parallel()
	rig := newPinnedRoleRetryRig(t)
	post := func() string {
		t.Helper()
		id, attempt := testserver.MentionRole(t, rig.handler, rig.database, "TEST-1", pinnedRetryRole, apitest.RestrictedCarol)
		if attempt.State != model.DeliveryStateSent || core.DerefForTest(attempt.SessionID) != pinnedRetryHolder || attempt.EnvelopeID == nil {
			t.Fatalf("initial role mention attempt = %#v, want a send pinned to %s", attempt, pinnedRetryHolder)
		}
		rig.restorePinnedAttempt(t, id)
		return id
	}

	rig.listCarolOnPriv(t, true)
	allowed, revoked := post(), post()
	before, roleReads := rig.sends(), rig.front.Reads.Load()
	if attempt := rig.resumePinnedAttempt(t, allowed); attempt.State != model.DeliveryStateSent || core.DerefForTest(attempt.SessionID) != pinnedRetryHolder || rig.sends() != before+1 {
		t.Fatalf("authorized retry = %#v, new sends = %d, want one send to %s", attempt, rig.sends()-before, pinnedRetryHolder)
	}
	if rig.front.Reads.Load() != roleReads {
		t.Errorf("authorized retry made %d role reads, want none: the attempt names its session", rig.front.Reads.Load()-roleReads)
	}

	rig.listCarolOnPriv(t, false)
	before, roleReads = rig.sends(), rig.front.Reads.Load()
	attempt := rig.resumePinnedAttempt(t, revoked)
	if attempt.State != model.DeliveryStateFailed || attempt.EnvelopeID != nil ||
		core.DerefForTest(attempt.ResolveError) != listenerwire.NoRoleHolderError(pinnedRetryRole) ||
		core.DerefForTest(attempt.Error) != rolesend.UnconfirmedCause {
		t.Errorf("retry after access removal = %#v with the failure %q and the resolve error %q, want it failed without an envelope, refused by the writer rule and keeping that the earlier try may have arrived",
			attempt, core.DerefForTest(attempt.Error), core.DerefForTest(attempt.ResolveError))
	}
	if rig.sends() != before || rig.front.Reads.Load() != roleReads {
		t.Errorf("retry after access removal made %d sends and %d role reads, want none", rig.sends()-before, rig.front.Reads.Load()-roleReads)
	}

	before, roleReads = rig.sends(), rig.front.Reads.Load()
	response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+revoked+"/deliveries",
		map[string]any{"delivery": "btw"}, apitest.RestrictedCarol)
	if response.Code != http.StatusCreated {
		t.Fatalf("carol's Retry of %s: status=%d body=%s", revoked, response.Code, response.Body.String())
	}
	settled := testserver.SettledCommentDeliveries(t, rig.database, revoked)
	if len(settled) != 2 || settled[1].Attempt != 2 || settled[1].State != model.DeliveryStateFailed ||
		settled[1].EnvelopeID != nil || core.DerefForTest(settled[1].Error) != listenerwire.NoRoleHolderError(pinnedRetryRole) {
		t.Errorf("carol's Retry after access removal settled %#v, want a new attempt 2 with the ordinary no-holder failure and no envelope", settled)
	}
	if rig.sends() != before || rig.front.Reads.Load() != roleReads {
		t.Errorf("carol's Retry after access removal made %d sends and %d role reads, want none", rig.sends()-before, rig.front.Reads.Load()-roleReads)
	}
}
