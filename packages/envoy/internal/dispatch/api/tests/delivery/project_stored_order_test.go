//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
		{"every writer stores one order", storedOrderIsOneForEveryWriter},
		{"every writer stores one order beside a hidden project", storedOrderIsOneBesideAHiddenProject},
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

func storedOrderFollowsARestoredProjectOnce(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the link of a public issue", "QUEUE", 1, q[1], q[0])
	for _, want := range []access.Restoration{access.PrivacyRestored, access.PrivacyStands} {
		apitest.AccessWrite(t, r.Database, "restore HIDE", func(tx pgx.Tx) error {
			restored, err := access.RestorePrivate(t.Context(), tx, r.Deps.Events,
				access.LostPrivacy{Project: "HIDE", Revision: 1, State: "committed"}, nil)
			if err == nil && restored.Did != want {
				return fmt.Errorf("the repair did %d, want %d", restored.Did, want)
			}
			return err
		})
		r.publishOrders(t)
		testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the repair of HIDE", "QUEUE", 2, q[0], q[1])
	}
}

func storedOrderRisesWithASwitchBeforePublication(t *testing.T) {
	t.Parallel()
	for _, plainSQL := range []bool{false, true} {
		for _, blocker := range []int{0, 1} {
			t.Run(fmt.Sprintf("plain SQL %t, blocker %d", plainSQL, blocker), func(t *testing.T) {
				t.Parallel()
				r := newStoredOrderRig(t)
				q := r.issues(t, "QUEUE", "m", "n")
				h := r.issues(t, "HIDE", "a")
				r.issues(t, "UNLINKED", "z")
				apitest.SeedExec(t, r.Database, "the link, before any order is announced",
					`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, h[0], q[blocker])
				before := r.order(t, "QUEUE", apitest.AccessFull)
				unlinked := r.order(t, "UNLINKED", apitest.AccessFull)
				if plainSQL {
					apitest.SeedExec(t, r.Database, "make HIDE private with SQL", `update projects set visibility = 'private' where key = 'HIDE'`)
				} else {
					r.MakePrivate(t, "HIDE")
				}
				after := r.order(t, "QUEUE", apitest.AccessFull)
				if after.Revision != before.Revision+1 || !slices.Equal(after.Keys, q) {
					t.Fatalf("the committed switch left QUEUE at %+v, was %+v; want the keys %v at the next revision", after, before, q)
				}
				if published := apitest.RankOrderPublications(t, r.Database, "QUEUE"); len(published) != 0 {
					t.Fatalf("the paused publisher left %d order events, want none", len(published))
				}
				if got := r.order(t, "UNLINKED", apitest.AccessFull); got.Revision != unlinked.Revision {
					t.Errorf("the switch raised an unconnected project's revision from %d to %d", unlinked.Revision, got.Revision)
				}
				r.publishOrders(t)
				testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the switch", "QUEUE", 1, q...)
				r.publishOrders(t)
				r.requireStoredOrder(t, "a second publisher pass", "QUEUE", 1, q...)
			})
		}
	}
}

func (r storedOrderRig) hiddenBesideQueue(t *testing.T) (queue []string, hidden string) {
	t.Helper()
	queue = r.issues(t, "QUEUE", "m", "n")
	hidden = r.issues(t, "HIDE", "a")[0]
	r.turnPrivate(t, "HIDE")
	apitest.SeedExec(t, r.Database, "a revision row for each project", `select delivery_rank_advance_project(key) from unnest(array['HIDE', 'QUEUE']) key`)
	return queue, hidden
}

const withoutTheIsolationGuard = `create or replace function delivery_rank_read_committed(p_function text) returns void language sql stable as $$ select $$`

func storedOrderRefusesASwitchUnderAFixedSnapshot(t *testing.T) {
	t.Parallel()
	for _, guarded := range []bool{true, false} {
		t.Run(fmt.Sprintf("guarded %t", guarded), func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q, hidden := r.hiddenBesideQueue(t)
			if !guarded {
				apitest.SeedExec(t, r.Database, "take the isolation guard away", withoutTheIsolationGuard)
			}
			fixed, err := r.Database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = fixed.Rollback(context.WithoutCancel(t.Context())) }()
			var links int
			if err := fixed.QueryRow(t.Context(), `select count(*) from issue_links`).Scan(&links); err != nil || links != 0 {
				t.Fatalf("the snapshot holds %d links (%v), want none", links, err)
			}
			r.patch(t, apitest.AccessOwner, hidden, map[string]any{"needs_add": []string{q[1]}})
			before, head := r.order(t, "QUEUE", apitest.AccessFull), apitest.EventHead(t, r.Database)

			_, err = fixed.Exec(t.Context(), `update projects set visibility = 'public' where key = 'HIDE'`)
			if !guarded {
				if err == nil {
					err = fixed.Commit(t.Context())
				}
				after := r.order(t, "QUEUE", apitest.AccessFull)
				if err != nil || after.Revision != before.Revision || !slices.Equal(after.Keys, []string{q[1], q[0]}) {
					t.Errorf("control: the unguarded switch (%v) left QUEUE at %+v, was %+v; want the moved order [%s %s] at the old revision", err, after, before, q[1], q[0])
				}
				return
			}
			if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
				t.Errorf("the switch of HIDE: %v, want SQLSTATE %s", err, pgerrcode.ObjectNotInPrerequisiteState)
			}
			if err := fixed.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.publishOrders(t)
			var visibility string
			if err := r.Database.Pool.QueryRow(t.Context(), `select visibility from projects where key = 'HIDE'`).Scan(&visibility); err != nil {
				t.Fatal(err)
			}
			after := r.order(t, "QUEUE", apitest.AccessFull)
			if visibility != model.ProjectPrivate || after.Revision != before.Revision || !slices.Equal(after.Keys, q) || apitest.EventHead(t, r.Database) != head {
				t.Errorf("the refused switch left HIDE %s, QUEUE at %+v and event head %d; want private, the keys %v at revision %d and head %d",
					visibility, after, apitest.EventHead(t, r.Database), q, before.Revision, head)
			}
		})
	}
}

func storedOrderRefusesADeliveryUnderAFixedSnapshot(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	apitest.EnablePlannedBlockerDelivery(t, r.Database)
	q := r.issues(t, "QUEUE", "m")
	blocker := r.issues(t, "SIDE", "b")[0]
	r.patch(t, apitest.AccessOwner, q[0], map[string]any{"needs_add": []string{blocker}})
	r.publishOrders(t)
	plan := func(isolation pgx.TxIsoLevel, task string) error {
		return pgx.BeginTxFunc(t.Context(), r.Database.Pool, pgx.TxOptions{IsoLevel: isolation}, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, 'default/' || $2::text, $2::text, true)`, blocker, task)
			return err
		})
	}
	planned := func() (count int) {
		if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_slots where issue_key = $1`, blocker).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before, head := r.order(t, "QUEUE", apitest.AccessFull), apitest.EventHead(t, r.Database)
	if err := plan(pgx.RepeatableRead, "one"); !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Errorf("the planned merge at %s: %v, want SQLSTATE %s", pgx.RepeatableRead, err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	r.publishOrders(t)
	if after := r.order(t, "QUEUE", apitest.AccessFull); planned() != 0 || after.Revision != before.Revision || apitest.EventHead(t, r.Database) != head {
		t.Errorf("the refused delivery input left %d planned merges, QUEUE at %+v and event head %d; want none, revision %d and head %d",
			planned(), after, apitest.EventHead(t, r.Database), before.Revision, head)
	}
	if err := plan(pgx.ReadCommitted, "one"); err != nil {
		t.Fatal(err)
	}
	if after := r.order(t, "QUEUE", apitest.AccessFull); planned() != 1 || after.Revision != before.Revision+1 {
		t.Errorf("the same write at %s left %d planned merges and QUEUE at %+v, want one and revision %d", pgx.ReadCommitted, planned(), after, before.Revision+1)
	}
	apitest.SeedExec(t, r.Database, "take the isolation guard away", withoutTheIsolationGuard)
	if err := plan(pgx.RepeatableRead, "two"); err != nil || planned() != 2 {
		t.Errorf("control: without the guard the write at %s answers %v and leaves %d planned merges, want it committed", pgx.RepeatableRead, err, planned())
	}
}

func storedOrderFollowsAWriteThatASwitchWaitsFor(t *testing.T) {
	t.Parallel()
	type crossing struct {
		queue []string
		write func() error
	}
	link := func(t *testing.T, r storedOrderRig) crossing {
		q, hidden := r.hiddenBesideQueue(t)
		return crossing{q, func() error {
			response := r.Send(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"needs_add": []string{q[1]}}, apitest.AccessOwner)
			if response.Code != http.StatusOK {
				return fmt.Errorf("link %s to %s: %d %s", hidden, q[1], response.Code, response.Body.String())
			}
			return nil
		}}
	}
	delivery := func(t *testing.T, r storedOrderRig) crossing {
		apitest.EnablePlannedBlockerDelivery(t, r.Database)
		q, blocker := r.tieOnABlocker(t, "HIDE")
		r.recordMerge(t, blocker)
		r.turnPrivate(t, "HIDE")
		return crossing{q, func() error { return r.finalizeMerge(t.Context(), blocker) }}
	}
	for _, test := range []struct {
		name          string
		seed          func(*testing.T, storedOrderRig) crossing
		to            string
		order         [2]int
		raised, event int
	}{
		{"an issue write, the project shown", link, model.ProjectPublic, [2]int{1, 0}, 1, 1},
		{"an issue write, the project hidden", link, model.ProjectPrivate, [2]int{0, 1}, 2, 2},
		{"a delivery, the project shown", delivery, model.ProjectPublic, [2]int{1, 0}, 1, 1},
		{"a delivery, the project hidden", delivery, model.ProjectPrivate, [2]int{1, 0}, 2, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			crossed := test.seed(t, r)
			if test.to == model.ProjectPrivate {
				r.turnPublic(t, "HIDE")
			}
			before, published := r.order(t, "QUEUE", apitest.AccessFull), len(apitest.RankOrderPublications(t, r.Database, "QUEUE"))
			gate, err := r.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = gate.Rollback(context.WithoutCancel(t.Context())) }()
			if tag, err := gate.Exec(t.Context(), `select 1 from delivery_rank_project_revisions where project_key = 'HIDE' for update`); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("hold HIDE's revision: %d rows, %v", tag.RowsAffected(), err)
			}
			written, switched := make(chan error, 1), make(chan error, 1)
			go func() { written <- crossed.write() }()
			apitest.WaitForDatabaseLocks(t, gate, 1)
			go func() {
				_, err := r.Database.Pool.Exec(context.WithoutCancel(t.Context()), `update projects set visibility = $1 where key = 'HIDE'`, test.to)
				switched <- err
			}()
			apitest.WaitForDatabaseLocks(t, gate, 2)
			if err := gate.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			for what, done := range map[string]chan error{"the write": written, "the switch of HIDE": switched} {
				if err := testwait.Receive(t, what, done); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			want := []string{crossed.queue[test.order[0]], crossed.queue[test.order[1]]}
			if after := r.order(t, "QUEUE", apitest.AccessFull); after.Revision != before.Revision+int64(test.raised) || !slices.Equal(after.Keys, want) {
				t.Errorf("the crossing left QUEUE at %+v, was %+v; want the keys %v at revision %d", after, before, want, before.Revision+int64(test.raised))
			}
			r.publishOrders(t)
			r.requireStoredOrder(t, "the crossing", "QUEUE", published+test.event, want...)
		})
	}
}

func limitedToQueue(ctx context.Context, route string, rules ...store.OwnerRule) context.Context {
	return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: apitest.AccessRestricted, Sees: []string{"QUEUE"}}), route, rules)
}

func (r storedOrderRig) storeStatus(ctx context.Context, pool *store.Pool, actor model.Actor, key, status string, meanwhile ...func()) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		project, _, _ := strings.Cut(key, "-")
		orders, err := core.SelectRankOrdersForTest(ctx, tx, project, []string{key})
		if err != nil {
			return err
		}
		if err := r.Deps.Events.LockOwners(ctx, tx, core.RankOrdersOwnersForTest(orders, actor)...); err != nil {
			return err
		}
		if err := core.RankOrdersReadBeforeForTest(&orders, ctx, tx); err != nil {
			return err
		}
		for _, act := range meanwhile {
			act()
		}
		if _, err := tx.Exec(ctx, `update issues set status = $2 where key = $1`, key, status); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			return core.ServerQueueMovedRankOrdersForTest(r.served.Server, ctx, tx, batch, actor, orders, func(model.Event) {})
		})
	})
}

func storedOrderIsOneForEveryWriter(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name  string
		write func(t *testing.T, r storedOrderRig, key string)
	}{
		{"a full member", func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, apitest.AccessOwner, key, map[string]any{"status": "backlog"})
		}},
		{"a full member's state write", func(t *testing.T, r storedOrderRig, key string) {
			r.setState(t, key, map[string]any{"state": "backlog"})
		}},
		{"a limited member's request", func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, apitest.AccessRestricted, key, map[string]any{"status": "backlog"})
		}},
		{"a limited member under row security", func(t *testing.T, r storedOrderRig, key string) {
			ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerReadsProjectOrderInputs, store.OwnerRecordsProjectOrder)
			if err := r.storeStatus(ctx, storetest.Request(t, r.Database).Pool,
				model.Actor{Kind: "user", ID: apitest.AccessRestricted}, key, "backlog"); err != nil {
				t.Fatal(err)
			}
		}},
		{"Dispatch itself", func(t *testing.T, r storedOrderRig, key string) {
			if err := r.storeStatus(t.Context(), r.Database.Pool, model.Actor{Kind: "system", ID: "dispatch"}, key, "backlog"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q := r.issues(t, "QUEUE", "m", "n", "o")
			open := r.issues(t, "OPEN", "b")
			r.turnPrivate(t, "QUEUE")
			testserver.SeedMember(t, r.Database, r.Deps, apitest.AccessRestricted, string(model.MemberRestricted), "QUEUE")
			r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
			r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[2], q[0], q[1])

			before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
			writer.write(t, r, q[1])
			r.requireStoredOrder(t, "the write of "+writer.name, "QUEUE", 2, q[2], q[0])
			if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
				t.Errorf("%s moved QUEUE's revision from %d to %d, want one more", writer.name, before, after)
			}
		})
	}
}

func storedOrderIsOneBesideAHiddenProject(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name  string
		write func(t *testing.T, r storedOrderRig, key string)
	}{
		{"a member of both projects", func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, apitest.AccessOwner, key, map[string]any{"status": "backlog"})
		}},
		{"a person who cannot see HIDE", func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, apitest.AccessFull, key, map[string]any{"status": "backlog"})
		}},
		{"Dispatch itself", func(t *testing.T, r storedOrderRig, key string) {
			if err := r.storeStatus(t.Context(), r.Database.Pool, model.Actor{Kind: "system", ID: "dispatch"}, key, "backlog"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q := r.issues(t, "QUEUE", "m", "n", "o")
			h := r.issues(t, "HIDE", "a")
			r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[2]}})
			r.turnPrivate(t, "HIDE")
			r.requireStoredOrder(t, "the switch of HIDE to private", "QUEUE", 2, q...)

			before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
			writer.write(t, r, q[1])
			r.requireStoredOrder(t, "the write of "+writer.name, "QUEUE", 3, q[0], q[2])
			if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
				t.Errorf("%s moved QUEUE's revision from %d to %d, want one more", writer.name, before, after)
			}
		})
	}
}

func storedOrderIsStoredOnceByAStateWriteOfTwoProjects(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	open := r.issues(t, "OPEN", "b", "c")
	r.patch(t, apitest.AccessOwner, q[1], map[string]any{"parent": open[0]})
	r.turnPrivate(t, "QUEUE")
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[2], q[0], q[1])
	announced := len(apitest.RankOrderPublications(t, r.Database, "OPEN"))

	before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	r.setState(t, open[0], map[string]any{"state": "done", "include_children": true})
	r.requireStoredOrder(t, "the close of an issue with its child", "QUEUE", 2, q[0], q[2])
	r.requireStoredOrder(t, "the close of an issue with its child", "OPEN", announced+1, open[1])
	if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
		t.Errorf("one state write moved QUEUE's revision from %d to %d, want one more", before, after)
	}
}

func storedOrderMovesForAWriterWhoCannotSeeIt(t *testing.T) {
	t.Parallel()
	unseen := func(ctx context.Context) context.Context {
		return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: apitest.AccessFull, Sees: []string{"OPEN"}, Open: true}),
			"PATCH /api/v1/issues/{key}", []store.OwnerRule{store.OwnerReadsProjectOrderInputs, store.OwnerRecordsProjectOrder})
	}
	for _, writer := range []struct {
		name  string
		write func(t *testing.T, r storedOrderRig, key string)
	}{
		{"by request", func(t *testing.T, r storedOrderRig, key string) {
			read := r.Send(t, http.MethodGet, "/api/v1/issues/"+key, nil, apitest.AccessFull)
			apitest.RequireTaken(t, "read "+key, read, http.StatusOK)
			response := r.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, apitest.AccessFull)
			apitest.RequireTaken(t, "close "+key, response, http.StatusOK)
			if written := response.Body.String(); strings.Count(written, "QUEUE") > strings.Count(read.Body.String(), "QUEUE") || strings.Contains(written, "rank_order") {
				t.Errorf("the writer's answer says more of the project that they cannot see than a read of the issue: %s", written)
			}
		}},
		{"under row security", func(t *testing.T, r storedOrderRig, key string) {
			if err := r.storeStatus(unseen(t.Context()), storetest.Request(t, r.Database).Pool, model.Actor{Kind: "user", ID: apitest.AccessFull}, key, "done"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q := r.issues(t, "QUEUE", "m", "n", "o")
			open := r.issues(t, "OPEN", "b")
			r.turnPrivate(t, "QUEUE")
			r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
			r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[2], q[0], q[1])
			if hidden := r.Send(t, http.MethodGet, "/api/v2/projects/QUEUE/rank-order", nil, apitest.AccessFull); hidden.Code != http.StatusNotFound {
				t.Fatalf("the writer reads QUEUE's order: %d %s", hidden.Code, hidden.Body.String())
			}

			before, head := r.order(t, "QUEUE", apitest.AccessOwner).Revision, apitest.EventHead(t, r.Database)
			writer.write(t, r, open[0])
			r.requireStoredOrder(t, "the write "+writer.name, "QUEUE", 2, q...)
			if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
				t.Errorf("the write %s moved QUEUE's revision from %d to %d, want one more", writer.name, before, after)
			}
			response := r.Send(t, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d", head), nil, apitest.AccessOwner)
			apitest.RequireTaken(t, "read the events of the write", response, http.StatusOK)
			ordered := 0
			for _, event := range apitest.DecodeBody[[]struct {
				Project string          `json:"project"`
				Payload json.RawMessage `json:"payload"`
			}](t, response) {
				carries := strings.Contains(string(event.Payload), `"rank_order"`) && strings.Contains(string(event.Payload), "QUEUE")
				if carries {
					ordered++
				}
				if carries && event.Project != "QUEUE" {
					t.Errorf("after the write %s, an event of %s holds QUEUE's order: %s", writer.name, event.Project, event.Payload)
				}
			}
			if ordered != 1 {
				t.Errorf("after the write %s, %d events hold QUEUE's order, want one on its own project", writer.name, ordered)
			}
		})
	}
}

func storedOrderRulesGrantOnlyTheirOwnStep(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	r.turnPrivate(t, "QUEUE")
	before := r.order(t, "QUEUE", apitest.AccessOwner)
	head := apitest.EventHead(t, r.Database)
	ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerReadsProjectOrderInputs)
	err := r.storeStatus(ctx, storetest.Request(t, r.Database).Pool,
		model.Actor{Kind: "user", ID: apitest.AccessRestricted}, q[1], "backlog")
	if !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a reader-only declaration answered %v, want an undeclared writer refusal", err)
	}
	var status string
	if err := r.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, q[1]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	after := r.order(t, "QUEUE", apitest.AccessOwner)
	if status != "todo" || after.Revision != before.Revision || !slices.Equal(after.Keys, before.Keys) ||
		apitest.EventHead(t, r.Database) != head {
		t.Errorf("the refused writer left status %s, order %+v and event head %d; want todo, %+v and %d",
			status, after, apitest.EventHead(t, r.Database), before, head)
	}

	for _, other := range []store.OwnerRule{store.OwnerReadsProjectOrderInputs, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerManagesProjectAccess} {
		ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerRecordsProjectOrder)
		err := pgx.BeginFunc(ctx, storetest.Request(t, r.Database).Pool, func(tx pgx.Tx) error {
			return store.AsOwner(ctx, tx, other, func(pgx.Tx) error {
				return errors.New("the step ran")
			})
		})
		if !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("a declaration that records an order alone lets a request %q: %v, want it undeclared", other, err)
		}
	}
}

func storedOrderLeavesAnotherWritersMoveToIt(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	open := r.issues(t, "OPEN", "b")
	r.turnPrivate(t, "HIDE")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[1]}})
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[1], q[0])

	before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	if err := r.storeStatus(t.Context(), r.Database.Pool, model.Actor{Kind: "user", ID: apitest.AccessOwner}, h[0], "in_progress", func() {
		apitest.SeedExec(t, r.Database, "OPEN turns private during the hidden write", `update projects set visibility = 'private' where key = 'OPEN'`)
	}); err != nil {
		t.Fatal(err)
	}
	if published := apitest.RankOrderPublications(t, r.Database, "QUEUE"); len(published) != 1 {
		t.Errorf("the hidden write left QUEUE with %d order events, want the 1 before it", len(published))
	}
	if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
		t.Errorf("the switch and the hidden write moved QUEUE's revision from %d to %d, want the switch's one more", before, after)
	}
	r.publishOrders(t)
	r.requireStoredOrder(t, "the switch of OPEN", "QUEUE", 2, q...)
}

func storedOrderAnnouncesAReturnAtItsNewRevision(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	announced := r.order(t, "QUEUE", apitest.AccessOwner)
	count := len(apitest.RankOrderPublications(t, r.Database, "QUEUE"))
	apitest.SeedExec(t, r.Database, "the first move before publication", `update projects set visibility = 'private' where key = 'HIDE'`)
	middle := r.order(t, "QUEUE", apitest.AccessOwner)
	if !slices.Equal(middle.Keys, q) || middle.Revision <= announced.Revision {
		t.Fatalf("the reader at B got %+v after A %+v", middle, announced)
	}
	apitest.SeedExec(t, r.Database, "the return move before publication", `update projects set visibility = 'public' where key = 'HIDE'`)
	newest := r.order(t, "QUEUE", apitest.AccessOwner)
	if !slices.Equal(newest.Keys, announced.Keys) || newest.Revision <= middle.Revision {
		t.Fatalf("the return to A got %+v after B %+v", newest, middle)
	}
	r.publishOrders(t)
	publications := apitest.RankOrderPublications(t, r.Database, "QUEUE")
	if len(publications) != count+1 {
		t.Fatalf("the return to A has %d events, want %d", len(publications), count+1)
	}
	event := publications[count].Payload
	if event.RankRevision != newest.Revision || event.RankOrder.Revision != newest.Revision ||
		!slices.Equal(event.RankOrder.Keys, announced.Keys) {
		t.Errorf("the reader at B receives %+v, want A %v at revision %d", event, announced.Keys, newest.Revision)
	}
	r.publishOrders(t)
	if got := len(apitest.RankOrderPublications(t, r.Database, "QUEUE")); got != count+1 {
		t.Errorf("a second pass published %d order events, want %d", got, count+1)
	}
}

func storedOrderAnnouncesTheRevisionOfAnUnreadOrder(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	apitest.EnablePlannedBlockerDelivery(t, r.Database)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.patch(t, apitest.AccessOwner, q[1], map[string]any{"needs_add": []string{q[0]}})
	closeCircle := func() {
		t.Helper()
		apitest.SeedExec(t, r.Database, "blockers in a circle, which the API refuses", `insert into issue_links (issue_key, kind, target_key)
			values ($1, 'blocked_by', $2)`, q[0], q[1])
		r.publishOrders(t)
	}

	type update struct {
		Changed      []string                `json:"changed"`
		RankRevision int64                   `json:"rank_revision"`
		RankOrder    *model.ProjectRankOrder `json:"rank_order"`
		Withheld     []string                `json:"withheld"`
	}
	updatesAfter := func(head int64, viewer model.Viewer) (updates []update) {
		t.Helper()
		for _, event := range r.orderEvents(t, viewer, head) {
			encoded, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			if event.Notify || strings.Contains(string(encoded), "HIDE") {
				t.Errorf("the message %s is not quiet or names HIDE", encoded)
			}
			var sent struct{ Payload update }
			if err := json.Unmarshal(encoded, &sent); err != nil {
				t.Fatal(err)
			}
			updates = append(updates, sent.Payload)
		}
		return updates
	}
	settled := func(after string) (revision int64) {
		t.Helper()
		var wakes int
		if err := r.Database.Pool.QueryRow(t.Context(), `select (select count(*) from delivery_rank_order_wakes),
			(select revision from delivery_rank_project_revisions where project_key = 'QUEUE')`).Scan(&wakes, &revision); err != nil {
			t.Fatal(err)
		}
		if wakes != 0 {
			t.Errorf("%s left %d wakes, want none", after, wakes)
		}
		return revision
	}
	limited := model.Viewer{Person: apitest.AccessRestricted, Restricted: true, AnyPrivate: true, Sees: []string{"QUEUE"}}
	requireRevisionAlone := func(what string, act func()) {
		t.Helper()
		head, before := apitest.EventHead(t, r.Database), settled("the write before "+what)
		act()
		revision := settled(what)
		if revision <= before {
			t.Errorf("%s left QUEUE at revision %d, was %d", what, revision, before)
		}
		for _, reader := range []struct {
			viewer   model.Viewer
			withheld []string
		}{{*model.ServerViewer, nil}, {limited, []string{"rank_order"}}} {
			updates := updatesAfter(head, reader.viewer)
			if len(updates) != 1 || updates[0].RankOrder != nil || updates[0].RankRevision != revision ||
				!slices.Equal(updates[0].Changed, []string{"rank_order"}) || !slices.Equal(updates[0].Withheld, reader.withheld) {
				t.Errorf("%s sent %+v to %q, want one message of revision %d with no order and %v withheld", what, updates, reader.viewer.Person, revision, reader.withheld)
			}
		}
	}
	requireNothing := func(what string, act func()) {
		t.Helper()
		head := apitest.EventHead(t, r.Database)
		act()
		settled(what)
		if updates := updatesAfter(head, *model.ServerViewer); len(updates) != 0 {
			t.Errorf("%s, with no private project, sent %+v; want no message", what, updates)
		}
	}
	planMerge := func(task string) func() {
		return func() {
			apitest.SeedExec(t, r.Database, "a planned merge of "+q[1], `insert into workflow_task_slots (issue_key, task_key, task_id, merges)
				values ($1, 'default/' || $2::text, $2, true)`, q[1], task)
			r.publishOrders(t)
		}
	}

	closeCircle()
	requireRevisionAlone("HIDE's switch to private", func() { r.turnPrivate(t, "HIDE") })
	requireRevisionAlone("a delivery input beside private HIDE", planMerge("one"))

	head, before := apitest.EventHead(t, r.Database), settled("the delivery input")
	r.patch(t, apitest.AccessOwner, q[0], map[string]any{"needs_remove": []string{q[1]}})
	r.publishOrders(t)
	updates := updatesAfter(head, *model.ServerViewer)
	if len(updates) != 1 || updates[0].RankOrder == nil || updates[0].RankOrder.Revision <= before || !slices.Equal(updates[0].RankOrder.Keys, q) {
		t.Errorf("the change that opens the circle sent %+v; want one message with the order %v after revision %d", updates, q, before)
	}

	closeCircle()
	requireNothing("HIDE's switch to public", func() { r.turnPublic(t, "HIDE") })
	requireNothing("a delivery input beside public HIDE", planMerge("two"))
	requireRevisionAlone("HIDE's second switch to private", func() { r.turnPrivate(t, "HIDE") })
	r.issues(t, "VAULT", "a")
	r.turnPrivate(t, "VAULT")
	requireRevisionAlone("HIDE's switch to public beside private VAULT", func() { r.turnPublic(t, "HIDE") })
}

func storedOrderAnnouncesDeliveriesThatReturnIt(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	apitest.EnablePlannedBlockerDelivery(t, r.Database)
	q, blocker := r.tieOnABlocker(t, "SIDE")
	announced := r.order(t, "QUEUE", apitest.AccessFull)
	count := len(apitest.RankOrderPublications(t, r.Database, "QUEUE"))
	r.recordMerge(t, blocker)
	if err := r.finalizeMerge(t.Context(), blocker); err != nil {
		t.Fatal(err)
	}
	middle := r.order(t, "QUEUE", apitest.AccessFull)
	if !slices.Equal(announced.Keys, q) || !slices.Equal(middle.Keys, []string{q[1], q[0]}) || middle.Revision <= announced.Revision {
		t.Fatalf("the delivery moved QUEUE from %+v to %+v, want [%s %s] at a newer revision", announced, middle, q[1], q[0])
	}
	apitest.SeedExec(t, r.Database, "a second planned merge of the blocker", `insert into workflow_task_slots (issue_key, task_key, task_id, merges)
		values ($1, 'default/two', 'two', true)`, blocker)
	newest := r.order(t, "QUEUE", apitest.AccessFull)
	if !slices.Equal(newest.Keys, announced.Keys) || newest.Revision <= middle.Revision {
		t.Fatalf("the second planned merge left QUEUE at %+v, want the keys %v above revision %d", newest, announced.Keys, middle.Revision)
	}
	if got := len(apitest.RankOrderPublications(t, r.Database, "QUEUE")); got != count {
		t.Fatalf("the stopped publisher left %d order events, want %d", got, count)
	}
	r.publishOrders(t)
	r.requireStoredOrder(t, "two deliveries that return the order", "QUEUE", count+1, announced.Keys...)
	if got := apitest.RankOrderPublications(t, r.Database, "QUEUE")[count].Payload.RankRevision; got != newest.Revision {
		t.Errorf("the order is announced at revision %d, want the newest %d", got, newest.Revision)
	}
}

func storedOrderReadCountsWhatItsReaderSees(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	open := r.issues(t, "OPEN", "b")
	r.turnPrivate(t, "QUEUE")
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
	stored := []string{q[2], q[0], q[1]}
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, stored...)

	requests := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: storetest.Request(t, r.Database)}})
	revision := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	for _, reader := range []struct {
		name string
		ctx  context.Context
		keys []string
	}{
		{"a limited member", limitedToQueue(t.Context(), "GET /projects/{key}/rank-order"), q},
		{"a full member", store.WithOwnerRules(store.WithViewer(t.Context(),
			store.Viewer{Person: apitest.AccessOwner, Sees: []string{"OPEN", "QUEUE"}, Open: true}), "GET /projects/{key}/rank-order", nil), stored},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/QUEUE/rank-order", nil).WithContext(reader.ctx)
		request.SetPathValue("key", "QUEUE")
		response := httptest.NewRecorder()
		api.ServerGetProjectRankOrderForTest(requests, response, request)
		apitest.RequireTaken(t, "read QUEUE's order as "+reader.name, response, http.StatusOK)
		if read := apitest.DecodeBody[api.ProjectRankOrderAnswerForTest](t, response); read.Revision != revision || !slices.Equal(read.Keys, reader.keys) {
			t.Errorf("%s reads %+v, want revision %d and the keys %v", reader.name, read, revision, reader.keys)
		}
	}
}

func (r storedOrderRig) orderEvents(t *testing.T, viewer model.Viewer, after int64) []model.Event {
	t.Helper()
	rows, err := r.served.ReadEventRows(core.WithHeldViewerForTest(t.Context(), viewer), model.Actor{}, core.EventSelectForTest+`
		where e.id > $1 and e.project_key = 'QUEUE' and e.type = 'project.updated' order by e.id`, after)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

type orderFrames struct{ sent []core.QueuedLiveEventForTest }

func (f *orderFrames) SendWait(_ context.Context, frame any) error {
	event, ok := frame.(core.QueuedLiveEventForTest)
	if !ok {
		return fmt.Errorf("the events view sent %T", frame)
	}
	f.sent = append(f.sent, event)
	return nil
}

func (*orderFrames) Holds(string) bool { return true }

func storedOrderEventIsCutForItsReader(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	r.issues(t, "HIDE", "a")
	r.turnPrivate(t, "QUEUE")
	r.turnPrivate(t, "HIDE")
	first := apitest.EventHead(t, r.Database)
	r.patch(t, apitest.AccessOwner, q[1], map[string]any{"status": "backlog"})
	hide := "HIDE"
	agent := model.Actor{Kind: "session", ID: "hidden-agent", Project: &hide, Proven: true}
	if err := r.storeStatus(t.Context(), r.Database.Pool, agent, q[2], "backlog"); err != nil {
		t.Fatal(err)
	}

	type orderEvent struct {
		ID      int64       `json:"id"`
		Actor   model.Actor `json:"actor"`
		Payload struct {
			Key          string                  `json:"key"`
			Changed      []string                `json:"changed"`
			RankRevision int64                   `json:"rank_revision"`
			RankOrder    *model.ProjectRankOrder `json:"rank_order"`
			Withheld     []string                `json:"withheld"`
		} `json:"payload"`
	}

	live := func(t *testing.T, viewer model.Viewer) []json.RawMessage {
		t.Helper()
		stored := r.orderEvents(t, *model.ServerViewer, first)
		page := make([]core.RelayedEventForTest, len(stored))
		for index, event := range stored {
			encoded, err := core.EncodeLiveEventForTest(event)
			if err != nil {
				t.Fatal(err)
			}
			page[index] = core.RelayedEventForTest{Event: event, Encoded: encoded}
		}
		stream := &orderFrames{}
		if !api.SendEventsPageForTest(r.served, stream, core.WithHeldViewerForTest(t.Context(), viewer), first, page) {
			t.Fatal("the events view ended")
		}
		frames := make([]json.RawMessage, len(stream.sent))
		for index := range stream.sent {
			frames[index] = core.QueuedLiveEventWireForTest(&stream.sent[index]).Event
		}
		return frames
	}
	system := model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	revision := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	want := []model.ProjectRankOrder{{Revision: revision - 1, Keys: []string{q[0], q[2]}}, {Revision: revision, Keys: []string{q[0]}}}
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		whole  bool
		agent  string
	}{
		{"a limited member", model.Viewer{Person: apitest.AccessRestricted, Restricted: true, AnyPrivate: true, Sees: []string{"QUEUE"}}, false, system.ID},
		{"a full member outside the writer's project", model.Viewer{Person: apitest.AccessFull, Open: true, AnyPrivate: true, Sees: []string{"QUEUE"}}, true, system.ID},
		{"a member of both projects", model.Viewer{Person: apitest.AccessOwner, Open: true, AnyPrivate: true, Sees: []string{"HIDE", "QUEUE"}}, true, agent.ID},
	} {
		check := func(t *testing.T, frames []json.RawMessage) {
			t.Helper()
			if len(frames) != len(want) {
				t.Fatalf("%s got %d order events, want %d", reader.name, len(frames), len(want))
			}
			for index, frame := range frames {
				var event orderEvent
				if err := json.Unmarshal(frame, &event); err != nil {
					t.Fatal(err)
				}
				payload := event.Payload
				if payload.Key != "QUEUE" || !slices.Equal(payload.Changed, []string{"rank_order"}) || payload.RankRevision != want[index].Revision {
					t.Errorf("%s got %s, want QUEUE's changed rank_order at revision %d", reader.name, frame, want[index].Revision)
				}
				if reader.whole {
					if payload.RankOrder == nil || payload.RankOrder.Revision != want[index].Revision ||
						!slices.Equal(payload.RankOrder.Keys, want[index].Keys) || payload.Withheld != nil {
						t.Errorf("%s got %s, want the whole order %+v", reader.name, frame, want[index])
					}
				} else if payload.RankOrder != nil || !slices.Equal(payload.Withheld, []string{"rank_order"}) || strings.Contains(string(frame), q[0]) {
					t.Errorf("%s got %s, want rank_order withheld by name", reader.name, frame)
				}
				actor := apitest.AccessOwner
				if index == 1 {
					actor = reader.agent
				}
				if event.Actor.ID != actor || (actor == system.ID) != (event.Actor.Kind == system.Kind) || actor == system.ID && event.Actor.Project != nil {
					t.Errorf("%s got the writer %+v of event %d, want %s", reader.name, event.Actor, index, actor)
				}
			}
		}
		t.Run(reader.name+", listed", func(t *testing.T) {
			rows := r.orderEvents(t, reader.viewer, first)
			frames := make([]json.RawMessage, len(rows))
			for index, row := range rows {
				encoded, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				frames[index] = encoded
			}
			check(t, frames)
		})
		t.Run(reader.name+", live", func(t *testing.T) { check(t, live(t, reader.viewer)) })
	}
}

func (r storedOrderRig) tieOnABlocker(t *testing.T, project string) (queue []string, blocker string) {
	t.Helper()
	queue = r.issues(t, "QUEUE", "m", "m")
	blocker = r.issues(t, project, "b")[0]
	r.patch(t, apitest.AccessOwner, queue[1], map[string]any{"status": "in_progress"})
	r.patch(t, apitest.AccessOwner, queue[1], map[string]any{"needs_add": []string{blocker}})
	r.publishOrders(t)
	r.requireStoredOrder(t, "the open blocker of "+project, "QUEUE", 2, queue...)
	return queue, blocker
}

const storedOrderPull = 71

func storedOrderMerge() (head, merge string) {
	return apitest.DeliveryHeadSHA(storedOrderPull), fmt.Sprintf("%040d", 900000+storedOrderPull)
}

func (r storedOrderRig) recordMerge(t *testing.T, issue string) {
	t.Helper()
	head, merge := storedOrderMerge()
	apitest.SeedExec(t, r.Database, "the planned merge of "+issue, `insert into workflow_task_slots (issue_key, task_key, task_id, merges)
		values ($1, 'default/one', 'one', true)`, issue)
	apitest.SeedExec(t, r.Database, "the pull request of the planned merge", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ($1, $2, $3, 'default/one')`, apitest.ProtectedDeliveryRepo, storedOrderPull, issue)
	apitest.SeedExec(t, r.Database, "its merge", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, merge_commit_sha)
		values ($1, $2, $3, 'legion/work-71', 'main', 'merged', $4, 'title', $5)`, apitest.ProtectedDeliveryRepo, storedOrderPull, head, issue, merge)
}

func (r storedOrderRig) finalizeMerge(ctx context.Context, issue string) error {
	head, merge := storedOrderMerge()
	return pgx.BeginFunc(ctx, r.Database.Pool, func(tx pgx.Tx) error {
		_, err := r.Deps.Events.Append(ctx, tx, core.OwnerEventForTest(core.IssueOwnerForTest(issue), "pull_request.finalized", model.Actor{Kind: "system", ID: "delivery"},
			map[string]any{"repository": apitest.ProtectedDeliveryRepo, "number": storedOrderPull, "base": "main", "state": "merged", "protected": true,
				"head": head, "merge": merge}))
		return err
	})
}

func storedOrderFollowsADeliveryThatItCounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		private bool
	}{{"a private blocker", true}, {"a public blocker", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			apitest.EnablePlannedBlockerDelivery(t, r.Database)
			q, blocker := r.tieOnABlocker(t, "SIDE")
			waiting, active := q[0], q[1]
			count := 2
			if row.private {
				r.turnPrivate(t, "SIDE")
				count = 3
				testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the blocker's switch to private", "QUEUE", count, active, waiting)
			}
			var unmet []string
			if err := r.Database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), active).Scan(&unmet); err != nil ||
				!slices.Equal(unmet, []string{blocker}) {
				t.Errorf("%s waits on %v (%v) while its blocker is open, want %s", active, unmet, err, blocker)
			}

			before := r.order(t, "QUEUE", apitest.AccessFull).Revision
			if row.private {
				for _, status := range []string{"done", "todo"} {
					r.patch(t, apitest.AccessOwner, blocker, map[string]any{"status": status})
					r.publishOrders(t)
					testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the private blocker's status "+status, "QUEUE", count, active, waiting)
				}
			}
			r.recordMerge(t, blocker)
			r.publishOrders(t)
			bound := r.order(t, "QUEUE", apitest.AccessFull)
			if row.private != (bound.Revision == before) {
				t.Errorf("the binding of the %s's pull request moved QUEUE's revision from %d to %d", row.name[2:], before, bound.Revision)
			}
			if !row.private {
				testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the binding of a public blocker's pull request", "QUEUE", count+1, waiting, active)
			}
			if err := r.finalizeMerge(t.Context(), blocker); err != nil {
				t.Fatal(err)
			}
			r.publishOrders(t)
			after := r.order(t, "QUEUE", apitest.AccessFull).Revision
			if row.private {
				testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the delivery of a private blocker", "QUEUE", count, active, waiting)
				if after != before {
					t.Errorf("the delivery of a private blocker raised QUEUE's revision from %d to %d", before, after)
				}
				return
			}
			testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the delivery of a public blocker", "QUEUE", count+2, active, waiting)
			if after <= before {
				t.Errorf("the delivery of a public blocker left QUEUE's revision at %d, was %d", after, before)
			}
		})
	}
}
