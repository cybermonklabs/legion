//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

const (
	sightVisibleIssueFollower    = "session-that-follows-a-visible-issue"
	sightVisibleQuestionFollower = "session-that-follows-a-visible-question"
	sightVisibleDocumentFollower = "session-that-follows-a-visible-document"
	sightNobodysFollower         = "session-of-nobody-0001"
)

type sightRoleHolders struct {
	roleresolution.Windows
	f *testserver.SightFixture
}

func (h sightRoleHolders) RoleClaim(_ context.Context, role string) (roleresolution.RoleClaim, error) {
	holder, _ := h.f.RoleHolders.Load(role)
	session, _ := holder.(string)
	return roleresolution.RoleClaim{HolderSessionID: session, ClaimedAt: time.Now().UnixMilli()}, nil
}

func (h sightRoleHolders) Holder(_ context.Context, session string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SessionID: session, UpdatedAt: time.Now().UnixMilli(), Capabilities: []string{"aside", "btw", "steer"}}, nil
}

func (h sightRoleHolders) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{UpdatedAt: time.Now().UnixMilli()}
}

func nameSightRecipients(tour *testserver.RouteTour, f *testserver.SightFixture) {
	holders := sightRoleHolders{f: f}
	deps := outbox.Deps{Store: tour.Database, RoleClaims: holders, Sessions: holders}
	api.ServerDepsForTest(tour.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, deps, ids)
	}
}

type sightRouted struct {
	above, visible, below, waiting sightSeeded
	past                           map[string]*sightPast
	kept                           []sightKept
	pins                           map[string][]string
	silent                         sightSilent
}

func (p sightPlanter) hiddenSession(session string, topics ...string) {
	p.t.Helper()
	p.exec("the place of "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightHidden)
	if len(topics) > 0 {
		p.tour.Listener.Mu.Lock()
		p.tour.Listener.Interests[session] = topics
		p.tour.Listener.Mu.Unlock()
	}
}

func (p sightPlanter) routeTo(issue sightSeeded, word, what string) {
	p.t.Helper()
	if issue.Key == "" {
		return
	}
	role, holder, follower := "legion-hidden-"+word+"role", "session-"+word+"holder", "session-"+word+"follower"
	p.f.Plant(word+"role", "the role that is the route of "+what, issue.Key)
	p.f.Plant(word+"holder", "the session that holds that role", issue.Key)
	p.f.Plant(word+"follower", "a session that follows "+what, issue.Key)
	p.f.RoleHolders.Store(role, holder)
	p.hiddenSession(holder)
	p.hiddenSession(follower, contracts.DispatchIssueSubject(apitest.SightHidden, issue.Key, ">"))
	p.wrote("the route of "+what, p.as("alice", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:" + role}), http.StatusOK, word+"role", word+"holder")
}

func (p sightPlanter) plantRouted() (routed sightRouted) {
	p.t.Helper()
	routed.above = p.inHidden("planted100title", "a hidden issue above a visible one, with a role as its route", map[string]any{})
	routed.visible = p.issue("the visible issue below it", nil, map[string]any{"project": apitest.SightSeen, "title": "A visible issue whose status moves",
		"spec": "# Spec\n\nA visible passage.\n", "parent": routed.above.Key})
	if routed.above.Key == "" || routed.visible.Key == "" {
		return routed
	}
	routed.below = p.inHidden("planted101title", "a hidden issue below that visible one", map[string]any{"parent": routed.visible.Key})
	routed.waiting = p.inHidden("planted102title", "a hidden issue that waits for that visible one", map[string]any{"blocked_by": []string{routed.visible.Key}})
	p.routeTo(routed.above, "planted100parent", "the hidden issue above the visible "+routed.visible.Key)
	p.routeTo(routed.below, "planted101child", "the hidden issue below the visible "+routed.visible.Key)
	p.routeTo(routed.waiting, "planted102waiting", "the hidden issue that waits for the visible "+routed.visible.Key)
	p.hiddenSession(sightVisibleQuestionFollower)
	p.hiddenSession(sightVisibleIssueFollower, contracts.DispatchIssueSubject(apitest.SightSeen, routed.visible.Key, ">"))
	p.hiddenSession(sightVisibleDocumentFollower)
	p.f.Plant(sightActorTitle, "the session title a hidden agent carries on the posts that the writers act on", routed.visible.Key)
	p.f.Plant(sightDirectAnswer, "the hidden agent's answer to a direct message by somebody who does not see HIDDEN", "messages, session "+p.f.HiddenSession)
	p.f.Plant(sightObserved, "what a hidden child's result of the visible issue's check observed", routed.below.Key)
	routed.past = p.plantOwnPast(routed.above)
	return routed
}
