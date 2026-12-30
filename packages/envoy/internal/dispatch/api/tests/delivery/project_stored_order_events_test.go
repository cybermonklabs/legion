//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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
		name   string
		ctx    context.Context
		viewer model.Viewer
		keys   []string
	}{
		{"a limited member", limitedToQueue(t.Context(), "GET /projects/{key}/rank-order"),
			model.Viewer{Person: apitest.AccessRestricted, Sees: []string{"QUEUE"}, Restricted: true}, q},
		{"a full member", store.WithOwnerRules(store.WithViewer(t.Context(),
			store.Viewer{Person: apitest.AccessOwner, Sees: []string{"OPEN", "QUEUE"}, Open: true}), "GET /projects/{key}/rank-order", nil),
			model.Viewer{Person: apitest.AccessOwner, Sees: []string{"OPEN", "QUEUE"}, Open: true}, stored},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/QUEUE/rank-order", nil).WithContext(core.WithHeldViewerForTest(reader.ctx, reader.viewer))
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
