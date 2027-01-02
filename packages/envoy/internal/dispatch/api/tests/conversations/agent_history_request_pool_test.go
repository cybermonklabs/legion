//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnAgentsHistoryAnswersTheSameInEachStateOfRowSecurity reads the history of agents beside a request pool, in each state
// of row security: a reader gets the page of an agent that they may read, and of any other what an agent that doesn't exist
// answers. Each request asks about the agent before the agent answers and again afterwards, and each of the two has to run as
// the state's role. At the end, each row that places an agent or ties it to a person is hidden from the role of requests, and no answer
// changes: the function that judges the agent reads those rows as their owner.
func TestAnAgentsHistoryAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const ownAgent = "01a0e090-4848-7473-acc5-0000000000dd"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newPublicRigWith(t, nil, false, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	rig.answersFor(ownAgent)
	rig.usedBy(t, ownAgent, dave, "OPEN")
	apitest.SeedSession(t, rig.Database, ownAgent, "OPEN")
	if _, err := access.TieSession(t.Context(), rig.Database.Pool, ownAgent, dave, access.ProofHeld); err != nil {
		t.Fatal(err)
	}
	rig.list(t, access.PrincipalPerson, bob)
	rig.hideVault(t)
	var untilTheAgent atomic.Pointer[storetest.RequestRoles]
	relayed := rig.source.history
	rig.source.history = func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		untilTheAgent.Store(roles.Load().Take())
		return relayed(ctx, session, before)
	}

	type reader struct {
		who, login string
		reads      []string
	}
	full := []reader{
		{"a full member on the private project's list", bob, []string{vaultAgent, openAgent, ownAgent}},
		{"a full member who isn't on it", carol, []string{openAgent, ownAgent}},
	}
	withLimited := append(slices.Clone(full), reader{"a limited member, who alone uses one agent", dave, []string{ownAgent}})
	page := `200 {"v":1,"kind":"history","session_id":"the agent","frames":[` + vaultFrame + `]}`
	requireAnswers := func(when, role string, readers []reader) {
		t.Helper()
		for _, reader := range readers {
			for _, version := range []string{"/api/v1", "/api/v2"} {
				answer := func(agent string) string {
					asked, request := &storetest.RequestRoles{}, fmt.Sprintf("while %s, when %s reads the agent %s on %s", when, reader.who, agent, version)
					roles.Store(asked)
					untilTheAgent.Store(nil)
					response := rig.history(t, reader.login, version, agent, "cursor")
					if first := untilTheAgent.Load(); first != nil {
						first.Require(t, request+", before the agent answers", role)
						request += ", after the agent answers"
					}
					asked.Require(t, request, role)
					return strings.ReplaceAll(fmt.Sprintf("%d %s", response.Code, response.Body), agent, "the agent")
				}
				absent := answer(absentAgent)
				if !strings.HasPrefix(absent, "409 ") {
					t.Errorf("while %s, an agent that doesn't exist answers %s on %s: %s, want 409", when, reader.who, version, absent)
				}
				for _, agent := range []string{vaultAgent, openAgent, ownAgent} {
					want := absent
					if slices.Contains(reader.reads, agent) {
						want = page
					}
					if got := answer(agent); got != want {
						t.Errorf("while %s, %s gets of the agent %s on %s\n%s\nwant\n%s", when, reader.who, agent, version, got, want)
					}
				}
			}
		}
	}

	limit := func() { rig.setMemberKind(t, dave, model.MemberRestricted) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		readers, role := full, store.OpenRole
		if state.Policies {
			readers, role = withLimited, store.RequestRole
		}
		requireAnswers(state.Name, role, readers)
	})

	agents := `('` + strings.Join([]string{vaultAgent, openAgent, ownAgent}, `', '`) + `')`
	for table, session := range map[string]string{"session_projects": "session_id", "session_reached_projects": "session_id", "session_owners": "session_id", "agent_sessions": "id"} {
		storetest.HideFromRequests(t, rig.Database, table, session+` in `+agents)
	}
	requireAnswers("the rows about the agents are hidden from the role of requests", store.RequestRole, withLimited)
}
