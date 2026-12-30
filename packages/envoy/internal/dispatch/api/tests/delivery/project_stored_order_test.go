//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestProjectStoredOrderCountsOnlyOwnAndPublicProjects(t *testing.T) {
	t.Parallel()
	for _, part := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a public project counts no hidden issue", storedOrderCountsNoHiddenIssue},
		{"the project's daemon reads the same order", storedOrderIsWhatItsDaemonReads},
		{"a private project counts no second private one", storedOrderOfAPrivateProjectCountsNoSecondOne},
		{"a restored project moves it once", storedOrderFollowsARestoredProjectOnce},
		{"a switch raises it before publication", storedOrderRisesWithASwitchBeforePublication},
		{"a switch under a fixed snapshot is refused", storedOrderRefusesASwitchUnderAFixedSnapshot},
		{"a delivery under a fixed snapshot is refused", storedOrderRefusesADeliveryUnderAFixedSnapshot},
		{"a write that a switch waits for", storedOrderFollowsAWriteThatASwitchWaitsFor},
		{"a switch that commits during a write", storedOrderRisesPastASwitchDuringAWrite},
		{"a switch that hides the writer's project", storedOrderLeavesAHiddenWriteToItsSwitch},
		{"a link that commits while a write waits", storedOrderFollowsALinkThatCommitsWhileAWriteWaits},
		{"every writer stores one order", storedOrderIsOneForEveryWriter},
		{"a state write of two projects stores it once", storedOrderIsStoredOnceByAStateWriteOfTwoProjects},
		{"a writer who cannot see the project", storedOrderMovesForAWriterWhoCannotSeeIt},
		{"each rule grants its own step", storedOrderRulesGrantOnlyTheirOwnStep},
		{"a hidden write records no other writer's move", storedOrderLeavesAnotherWritersMoveToIt},
		{"a return to the announced order is announced", storedOrderAnnouncesAReturnAtItsNewRevision},
		{"deliveries that move it and return it", storedOrderAnnouncesDeliveriesThatReturnIt},
		{"an order that cannot be read", storedOrderAnnouncesTheRevisionOfAnUnreadOrder},
		{"a limited member reads what they see", storedOrderReadCountsWhatItsReaderSees},
		{"its event is cut for its reader", storedOrderEventIsCutForItsReader},
		{"a delivered blocker moves the orders that count it", storedOrderFollowsADeliveryThatItCounts},
	} {
		t.Run(part.name, part.run)
	}
}

type storedOrderRig struct {
	testserver.AccessFixture
	served *api.ServerForTest
}

func storedOrderServing() testserver.TestServerOptions {
	var options testserver.TestServerOptions
	options.Admins = []string{apitest.AccessAdmin}
	return options
}

func newStoredOrderRig(t *testing.T) storedOrderRig {
	t.Helper()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, storedOrderServing())
	for email, kind := range map[string]string{"alice": "full", apitest.AccessOwner: "full", apitest.AccessFull: "full", apitest.AccessRestricted: "restricted"} {
		testserver.SeedMember(t, database, deps, email, kind, "")
	}
	return storedOrderRig{AccessFixture: testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}, served: served}
}

func (r storedOrderRig) issues(t *testing.T, project string, ranks ...string) []string {
	t.Helper()
	apitest.RequireTaken(t, "create "+project, r.Send(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": project}, apitest.AccessOwner), http.StatusCreated)
	apitest.AccessWrite(t, r.Database, "give "+project+" to its owner", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, r.Deps.Events, project, apitest.AccessOwner, model.Actor{Kind: "user", ID: apitest.AccessOwner})
		return err
	})
	keys := make([]string, len(ranks))
	for index, rank := range ranks {
		keys[index] = apitest.CreatedIssue(t, "file an issue of "+project, r.Send(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": fmt.Sprintf("%s work %d", project, index), "force": true}, apitest.AccessOwner)).Key
		apitest.SetBoardRank(t, r.Database, keys[index], rank)
	}
	apitest.SeedExec(t, r.Database, project+"'s issues to do", `update issues set status = 'todo' where key = any($1)`, keys)
	return keys
}

func (r storedOrderRig) patch(t *testing.T, login, key string, body map[string]any) {
	t.Helper()
	apitest.RequireTaken(t, fmt.Sprintf("PATCH %s %v as %s", key, body, login),
		r.Send(t, http.MethodPatch, "/api/v1/issues/"+key, body, login), http.StatusOK)
}

func (r storedOrderRig) send(t *testing.T, key string, body map[string]any) <-chan error {
	t.Helper()
	answered := make(chan error, 1)
	go func() {
		response := r.Send(t, http.MethodPatch, "/api/v1/issues/"+key, body, apitest.AccessOwner)
		if response.Code != http.StatusOK {
			answered <- fmt.Errorf("PATCH %s %v: %d %s", key, body, response.Code, response.Body.String())
			return
		}
		answered <- nil
	}()
	return answered
}

func (r storedOrderRig) gate(t *testing.T) pgx.Tx {
	t.Helper()
	gate, err := r.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.WithoutCancel(t.Context())) })
	return gate
}

func (r storedOrderRig) setState(t *testing.T, key string, body map[string]any) {
	t.Helper()
	apitest.RequireTaken(t, fmt.Sprintf("set the state of %s to %v", key, body),
		r.Send(t, http.MethodPut, "/api/v2/issues/"+key+"/state", body, apitest.AccessOwner), http.StatusOK)
}

func (r storedOrderRig) publishOrders(t *testing.T) {
	t.Helper()
	for more := true; more; {
		var err error
		if more, err = api.ServerPublishPendingRankOrderForTest(r.served, t.Context()); err != nil {
			t.Fatalf("publish the orders that a commit woke: %v", err)
		}
	}
}

func (r storedOrderRig) turnPrivate(t *testing.T, project string) {
	t.Helper()
	r.MakePrivate(t, project)
	r.publishOrders(t)
}

func (r storedOrderRig) turnPublic(t *testing.T, project string) {
	t.Helper()
	apitest.RequireTaken(t, "make "+project+" public", r.Send(t, http.MethodPut, "/api/v2/projects/"+project+"/access",
		map[string]any{"visibility": model.ProjectPublic}, apitest.AccessOwner), http.StatusOK)
	r.publishOrders(t)
}

func (r storedOrderRig) order(t *testing.T, project, login string) api.ProjectRankOrderAnswerForTest {
	t.Helper()
	response := r.Send(t, http.MethodGet, "/api/v2/projects/"+project+"/rank-order", nil, login)
	apitest.RequireTaken(t, "read "+project+"'s order as "+login, response, http.StatusOK)
	return apitest.DecodeBody[api.ProjectRankOrderAnswerForTest](t, response)
}

func (r storedOrderRig) requireStoredOrder(t *testing.T, what, project string, count int, keys ...string) {
	t.Helper()
	published := apitest.RankOrderPublications(t, r.Database, project)
	if len(published) != count {
		t.Fatalf("after %s, %s holds %d order events %+v, want %d", what, project, len(published), published, count)
	}
	if newest := published[count-1].Payload; !slices.Equal(newest.RankOrder.Keys, keys) || newest.RankRevision != newest.RankOrder.Revision {
		t.Errorf("after %s, %s stored %+v, want the keys %v at the event's revision", what, project, newest, keys)
	}
	if read := r.order(t, project, apitest.AccessOwner); !slices.Equal(read.Keys, keys) {
		t.Errorf("after %s, the owner of every project reads %s's order %v, want %v", what, project, read.Keys, keys)
	}
}

func storedOrderCountsNoHiddenIssue(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	h := r.issues(t, "HIDE", "a", "b")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[2]}})
	testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the link of a public issue", "QUEUE", 1, q[2], q[0], q[1])

	r.turnPrivate(t, "HIDE")
	testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the switch of HIDE to private", "QUEUE", 2, q[0], q[1], q[2])
	for _, reader := range []string{apitest.AccessOwner, apitest.AccessFull} {
		if read := r.order(t, "QUEUE", reader); !slices.Equal(read.Keys, q) {
			t.Errorf("%s reads QUEUE's order %v beside the private HIDE, want %v", reader, read.Keys, q)
		}
	}
	var stored string
	if err := r.Database.Pool.QueryRow(t.Context(), `select row_to_json(e)::text from events e
		where project_key = 'QUEUE' and payload ? 'rank_order' order by seq desc limit 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "HIDE") {
		t.Errorf("the event of QUEUE's order names the hidden project: %s", stored)
	}

	revision := r.order(t, "QUEUE", apitest.AccessFull).Revision
	for _, change := range []map[string]any{
		{"needs_remove": []string{q[2]}},
		{"needs_add": []string{q[2]}},
		{"rank": map[string]string{"after": h[1]}},
		{"status": "done"},
		{"status": "todo"},
	} {
		r.patch(t, apitest.AccessOwner, h[0], change)
		r.publishOrders(t)
		r.requireStoredOrder(t, fmt.Sprintf("the hidden change %v", change), "QUEUE", 2, q...)
		if read := r.order(t, "QUEUE", apitest.AccessFull); read.Revision != revision {
			t.Errorf("the hidden change %v raised QUEUE's revision from %d to %d", change, revision, read.Revision)
		}
	}

	r.turnPublic(t, "HIDE")
	testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the switch of HIDE to public", "QUEUE", 3, q[2], q[0], q[1])
	r.publishOrders(t)
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"status": "done"})
	testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the same change of a public issue", "QUEUE", 4, q[0], q[1], q[2])
}

func storedOrderIsWhatItsDaemonReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, storedOrderServing())
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessOwner, "full", "")
	r := storedOrderRig{AccessFixture: testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}, served: rig.Served}
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	caller := testserver.NewBrokerCaller(t)
	const daemonToken = "the-queue-daemons-broker-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(caller.Jkt, "QUEUE"))
	for _, want := range []struct {
		what string
		keys []string
	}{{"while HIDE is public", []string{q[1], q[0]}}, {"once HIDE is private", q}} {
		response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/projects/QUEUE/rank-order", daemonToken, nil))
		apitest.RequireTaken(t, "the daemon's read of QUEUE's order "+want.what, response, http.StatusOK)
		read, owner := apitest.DecodeBody[api.ProjectRankOrderAnswerForTest](t, response), r.order(t, "QUEUE", apitest.AccessOwner)
		if !slices.Equal(read.Keys, want.keys) || read.Revision != owner.Revision {
			t.Errorf("%s QUEUE's daemon reads %+v, want the keys %v at the owner's revision %d", want.what, read, want.keys, owner.Revision)
		}
		if owner.Keys[0] == q[1] {
			r.turnPrivate(t, "HIDE")
		}
	}
}

func storedOrderOfAPrivateProjectCountsNoSecondOne(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	open := r.issues(t, "OPEN", "b")
	h := r.issues(t, "HIDE", "a")
	r.turnPrivate(t, "QUEUE")
	r.turnPrivate(t, "HIDE")
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
	r.requireStoredOrder(t, "the link of a public issue", "QUEUE", 1, q[2], q[0], q[1])

	revision := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.publishOrders(t)
	r.requireStoredOrder(t, "the link of a second private project's issue", "QUEUE", 1, q[2], q[0], q[1])
	if read := r.order(t, "QUEUE", apitest.AccessOwner); read.Revision != revision {
		t.Errorf("a second private project raised QUEUE's revision from %d to %d", revision, read.Revision)
	}

	r.turnPublic(t, "HIDE")
	r.requireStoredOrder(t, "the switch of HIDE to public", "QUEUE", 2, q[1], q[2], q[0])
}
