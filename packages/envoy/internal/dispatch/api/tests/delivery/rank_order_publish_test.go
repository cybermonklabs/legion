//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lateOrderRecording = "../../../../../../contracts/fixtures/dispatch-events/project-rank-order-late.json"

type orderRig struct {
	handler   http.Handler
	database  *store.Store
	events    *events.Broker
	publisher *api.ServerForTest
}

func newOrderRig(t *testing.T) orderRig {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	broker := events.NewBroker()
	return orderRig{handler, database, broker, testserver.DirectServer(core.Deps{Store: database, Events: broker})}
}

func (rig orderRig) heldPublisher(t *testing.T) (*api.ServerForTest, *apitest.HeldStatement) {
	t.Helper()
	held := apitest.NewHeldStatement(t, "subjects as")
	held.Armed.Store(true)
	traced := &store.Store{Pool: storetest.Traced(t, rig.database.Pool, held, nil)}
	return testserver.DirectServer(core.Deps{Store: traced, Events: rig.events}), held
}

func (rig orderRig) todo(t *testing.T, project string, ranks ...string) []string {
	t.Helper()
	keys := apitest.RankOrderIssues(t, rig.handler, rig.database, project, ranks...)
	apitest.SeedExec(t, rig.database, "the issues of "+project+" to do", `update issues set status = 'todo' where key = any($1)`, keys)
	return keys
}

func (rig orderRig) save(t *testing.T, issue, status string) {
	t.Helper()
	apitest.PatchRankOrderIssue(t, rig.handler, issue, map[string]any{"status": status})
}

func (rig orderRig) read(t *testing.T, project string) model.ProjectRankOrder {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/"+project+"/rank-order", nil, "alice")
	apitest.RequireTaken(t, "read the rank order of "+project, response, http.StatusOK)
	order := apitest.DecodeBody[apiissues.ProjectRankOrderAnswerForTest](t, response)
	return model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys}
}

func (rig orderRig) readPending(t *testing.T, project string) apiissues.PendingRankOrderForTest {
	t.Helper()
	pending, err := api.ServerReadPendingRankOrderForTest(rig.publisher, t.Context(), project)
	if err != nil {
		t.Fatalf("read the order of %s that waits to be published: %v", project, err)
	}
	return pending
}

func (rig orderRig) publish(t *testing.T, pending apiissues.PendingRankOrderForTest) {
	t.Helper()
	if err := api.ServerPublishRankOrderForTest(rig.publisher, t.Context(), pending); err != nil {
		t.Fatalf("publish the order that was read: %v", err)
	}
}

func (rig orderRig) publishAll(t *testing.T) {
	t.Helper()
	if err := api.ServerPublishRankOrdersForTest(rig.publisher, t.Context()); err != nil {
		t.Fatalf("publish the orders that wait: %v", err)
	}
}

func (rig orderRig) waiting(t *testing.T, project string) int {
	t.Helper()
	return int(apitest.CountRows(t, rig.database, `select count(*) from delivery_rank_order_wakes where project_key = $1`, project))
}

func (rig orderRig) published(t *testing.T, project string) []model.ProjectRankOrder {
	t.Helper()
	var orders []model.ProjectRankOrder
	for _, publication := range apitest.RankOrderPublications(t, rig.database, project) {
		orders = append(orders, publication.Payload.RankOrder)
	}
	return orders
}

func (rig orderRig) arrives(t *testing.T, project string) {
	t.Helper()
	testwait.Until(t, "the order of "+project, func() (int, bool) {
		orders := len(rig.published(t, project))
		return orders, orders == 1
	})
}

func TestASaveDoesNotWaitForTheReadOfTheOrder(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	publisher, held := rig.heldPublisher(t)
	rig.save(t, c, "backlog")
	published := make(chan error, 1)
	go func() { published <- api.ServerPublishRankOrdersForTest(publisher, t.Context()) }()
	testwait.Receive(t, "the publisher to hold its read of the order open", held.Reached)
	rig.save(t, b, "done")
	held.Let()
	if err := testwait.Receive(t, "the publisher to end", published); err != nil {
		t.Fatal(err)
	}
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "a close while the order before it was read", "CORE", 2, a)
}

func TestTheReadOfTheOrderDoesNotWaitForASave(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n")
	rig.save(t, keys[1], "backlog")
	save, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = save.Rollback(context.Background()) }()
	if err := store.LockOwner(t.Context(), save, store.ProjectOwner("CORE")); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := api.ServerReadPendingRankOrderForTest(rig.publisher, t.Context(), "CORE")
		read <- err
	}()
	if err := testwait.Receive(t, "the read of the order while a save holds the project", read); err != nil {
		t.Fatal(err)
	}
}

func TestALateEventCarriesTheRevisionOfItsOwnOrder(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n")
	a, b := keys[0], keys[1]
	rig.save(t, b, "in_progress")
	pending := rig.readPending(t, "CORE")
	read := rig.read(t, "CORE")
	rig.save(t, b, "done")
	told, unsubscribe := rig.events.Subscribe()
	defer unsubscribe()
	rig.publish(t, pending)
	own := apitest.RecordedProject(t, rig.database, "CORE", map[string]any{"rank_order.keys": []string{a, b}, "rank_order.revision": read.Revision})
	if own["rank_revision"] == read.Revision {
		t.Fatalf("the save after the read left the revision of CORE at %d, want it raised", read.Revision)
	}
	own["rank_revision"] = read.Revision
	payloadcases.RequireNewest(t, rig.database.Pool, lateOrderRecording, own)
	event := testwait.Receive(t, "the event the process's own readers get", told)
	if payload, ok := event.Payload.(model.ProjectUpdatedEventPayload); !ok || payload.RankRevision == nil || *payload.RankRevision != read.Revision {
		t.Errorf("the published event carries %+v, want rank_revision %d", event.Payload, read.Revision)
	}
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "the save after the read", "CORE", 2, a)
}

func TestAnOrderThatComesBackIsPublishedAgain(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	rig.save(t, c, "backlog")
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "the first order", "CORE", 1, a, b)
	rig.save(t, b, "backlog")
	between := rig.read(t, "CORE")
	rig.save(t, b, "todo")
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "an order that went away and came back", "CORE", 2, a, b)
	if orders := rig.published(t, "CORE"); !slices.Equal(between.Keys, []string{a}) || orders[1].Revision <= between.Revision {
		t.Errorf("the order came back at revision %d, want one above the order %v of revision %d that was read before", orders[1].Revision, between.Keys, between.Revision)
	}
}

func TestASaveStagesItsProjectOnceWhateverTheSettingSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		planned, trigger bool
	}{
		{"planned deliveries off", false, false},
		{"planned deliveries on", true, false},
		{"planned deliveries on, and a trigger that stages the project too", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOrderRig(t)
			if row.planned {
				apitest.EnablePlannedBlockerDelivery(t, rig.database)
			}
			issue := rig.todo(t, "CORE", "m")[0]
			if row.trigger {
				apitest.SeedExec(t, rig.database, "a trigger that stages the project too", `
					create function stage_the_project() returns trigger language plpgsql as $$
					begin
						insert into delivery_rank_order_wakes (project_key) values (new.project_key) on conflict do nothing;
						return null;
					end $$;
					create trigger stage_the_project after update of status on issues for each row execute function stage_the_project()`)
			}
			before := rig.read(t, "CORE").Revision
			rig.save(t, issue, "in_progress")
			if waiting, after := rig.waiting(t, "CORE"), rig.read(t, "CORE").Revision; waiting != 1 || after != before+1 {
				t.Errorf("the save staged %d rows and took the revision from %d to %d, want one row and one step", waiting, before, after)
			}
		})
	}
}

func TestOneEventCoversTheSavesThatWait(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n")
	a, b := keys[0], keys[1]
	rig.save(t, b, "in_progress")
	pending := rig.readPending(t, "CORE")
	for range 5 {
		rig.save(t, b, "done")
		rig.save(t, b, "in_progress")
	}
	rig.save(t, a, "backlog")
	rig.publish(t, pending)
	if orders := rig.published(t, "CORE"); len(orders) != 1 || !slices.Equal(orders[0].Keys, []string{a, b}) {
		t.Fatalf("the order read before the burst was published as %v, want one order [%s %s]", orders, a, b)
	}
	if rig.waiting(t, "CORE") == 0 {
		t.Fatal("the publish of an older order took the rows of the saves after it")
	}
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "eleven saves that waited", "CORE", 2, b)
	if waiting := rig.waiting(t, "CORE"); waiting != 0 {
		t.Errorf("%d rows still wait, want none", waiting)
	}
}

func TestTheFirstOrderOfAProjectIsPublishedAlsoWhereItIsEmpty(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	rig.save(t, rig.todo(t, "CORE", "m")[0], "done")
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "the close of the only issue", "CORE", 1)
	if lists := apitest.CountRows(t, rig.database, `
		select count(*) from events where project_key = 'CORE' and payload #> '{rank_order,keys}' = '[]'::jsonb`); lists != 1 {
		t.Errorf("%d events name the empty order as [], want the one event", lists)
	}
}

func TestAnOrderThatCannotBeReadIsPublishedAfterTheNextSaveThatCanBe(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	rig.save(t, c, "backlog")
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "the first order", "CORE", 1, a, b)
	apitest.SeedExec(t, rig.database, "two issues that block each other", `
		insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2), ($2, 'blocked_by', $1)`, a, b)
	rig.save(t, c, "todo")
	rig.publishAll(t)
	if orders, waiting := rig.published(t, "CORE"), rig.waiting(t, "CORE"); len(orders) != 1 || waiting != 0 {
		t.Fatalf("an order that cannot be read left %d events and %d rows, want the first event alone and no row", len(orders), waiting)
	}
	apitest.SeedExec(t, rig.database, "the circle goes", `delete from issue_links where kind = 'blocked_by' and issue_key = any($1)`, []string{a, b})
	rig.save(t, c, "backlog")
	testserver.RequirePublishedOrder(t, rig.handler, rig.database, "the next save, with the keys of the last event", "CORE", 2, a, b)
}

func TestTheOrderOfOneProjectDoesNotWaitForAnother(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	slow, quick := rig.todo(t, "SLOW", "m")[0], rig.todo(t, "QUICK", "m")[0]
	publisher, held := rig.heldPublisher(t)
	wake := runPublisher(t, publisher)
	rig.save(t, slow, "in_progress")
	wake <- struct{}{}
	testwait.Receive(t, "the publisher to hold its read of SLOW open", held.Reached)
	rig.save(t, quick, "in_progress")
	wake <- struct{}{}
	rig.arrives(t, "QUICK")
	if orders := rig.published(t, "SLOW"); len(orders) != 0 {
		t.Fatalf("SLOW published %v while its read was held open", orders)
	}
	held.Let()
	rig.arrives(t, "SLOW")
}

func TestHeldProjectsDoNotHoldUpTheOrderOfAnother(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	held := []string{"HELDA", "HELDB", "HELDC", "HELDD", "HELDE", "HELDF", "HELDG", "HELDH"}
	var owners []store.Owner
	for _, project := range held {
		rig.save(t, rig.todo(t, project, "m")[0], "in_progress")
		owners = append(owners, store.ProjectOwner(project))
	}
	release := storetest.HoldInTurn(t, rig.database, owners...)
	rig.save(t, rig.todo(t, "FREE", "m")[0], "in_progress")
	wake := runPublisher(t, rig.publisher)
	wake <- struct{}{}
	rig.arrives(t, "FREE")
	for _, project := range held {
		if orders := rig.published(t, project); len(orders) != 0 {
			t.Errorf("%s published %v while another write held it", project, orders)
		}
	}
	release()
	for _, project := range held {
		rig.arrives(t, project)
	}
}

func TestTwelveHeldProjectsTakeTurns(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	var owners []store.Owner
	for n := range 12 {
		project := "HELD" + string(rune('A'+n))
		rig.save(t, rig.todo(t, project, "m")[0], "in_progress")
		owners = append(owners, store.ProjectOwner(project))
	}
	storetest.HoldInTurn(t, rig.database, owners[:11]...)
	release := storetest.HoldInTurn(t, rig.database, owners[11])
	rig.save(t, rig.todo(t, "FREE", "m")[0], "in_progress")
	started := time.Now()
	wake := runPublisher(t, rig.publisher)
	wake <- struct{}{}
	rig.arrives(t, "FREE")
	t.Logf("FREE came after %s", time.Since(started))
	release()
	released := time.Now()
	rig.arrives(t, "HELDL")
	t.Logf("HELDL came %s after it was free", time.Since(released))
}

func runPublisher(t *testing.T, publisher *api.ServerForTest) chan<- struct{} {
	t.Helper()
	wake := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		api.ServerRunRankOrdersFuncForTest(publisher)(ctx, wake)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the publisher to stop", stopped)
	})
	return wake
}

func TestAnOrderWhoseNoticeWasLostIsPublishedAtTheNextLook(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	issue := rig.todo(t, "CORE", "m")[0]
	fake := clocktest.New(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	runPublisher(t, testserver.DirectServer(core.Deps{Store: rig.database, Events: rig.events, Clock: fake}))
	look := fake.Now().Add(5 * time.Second)
	for count := 1; count <= 2; count++ {
		fake.AwaitArmedAt(t, "the publisher's next look at the rows", look)
		rig.save(t, issue, []string{"in_progress", "todo"}[count-1])
		fake.Set(look.Add(-time.Nanosecond))
		if orders := rig.published(t, "CORE"); len(orders) != count-1 {
			t.Fatalf("CORE published %v before the look and with no notice, want %d orders", orders, count-1)
		}
		fake.Set(look)
		testwait.Until(t, "the order whose notice was lost", func() (int, bool) {
			orders := len(rig.published(t, "CORE"))
			return orders, orders == count
		})
		look = look.Add(5 * time.Second)
	}
}

func TestAReadOfAnOrderThatNeverReturnsEndsAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	issue := rig.todo(t, "CORE", "m")[0]
	rig.save(t, issue, "in_progress")
	fake := clocktest.New(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `lock table issue_links in access exclusive mode`); err != nil {
		t.Fatalf("hold the table of the links: %v", err)
	}
	wake := runPublisher(t, testserver.DirectServer(core.Deps{Store: rig.database, Events: rig.events, Clock: fake}))
	started := time.Now()
	wake <- struct{}{}
	apitest.WaitForDatabaseLocks(t, holder, 1)
	saved := fake.Now()
	fake.Set(saved.Add(5 * time.Second))
	fake.AwaitArmedAt(t, "the rest after the read that was ended", saved.Add(6*time.Second))
	if held := time.Since(started); held >= store.RoleStatementTimeout {
		t.Errorf("the read ended after %s, by the database's limit of %s and not by the publisher's", held, store.RoleStatementTimeout)
	}
	apitest.WaitForDatabaseLocks(t, holder, 0)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("give the table of the links back: %v", err)
	}
	fake.Set(saved.Add(6 * time.Second))
	testwait.Until(t, "the order whose first read never returned", func() (int, bool) {
		orders := len(rig.published(t, "CORE"))
		return orders, orders == 1
	})
}

const (
	saveOne     = "save 1"
	saveTwo     = "save 2"
	readFirst   = "read A"
	writeFirst  = "write A"
	readSecond  = "read B"
	writeSecond = "write B"
)

func orderSteps() [][]string {
	var all [][]string
	var extend func(taken []string)
	extend = func(taken []string) {
		if len(taken) == 6 {
			all = append(all, taken)
		}
		for _, step := range [][2]string{{saveOne}, {saveTwo, saveOne}, {readFirst}, {writeFirst, readFirst}, {readSecond, readFirst}, {writeSecond, readSecond}} {
			if !slices.Contains(taken, step[0]) && (step[1] == "" || slices.Contains(taken, step[1])) {
				extend(append(slices.Clone(taken), step[0]))
			}
		}
	}
	extend(nil)
	return all
}

func TestTheNewestOrderEventIsRightWhereTheSecondSaveMovesTheOrderOn(t *testing.T) {
	t.Parallel()
	newestOrderEventIsRight(t, func(t *testing.T, rig orderRig, keys []string) { rig.save(t, keys[1], "backlog") })
}

func TestTheNewestOrderEventIsRightWhereTheSecondSavePutsThePublishedOrderBack(t *testing.T) {
	t.Parallel()
	newestOrderEventIsRight(t, func(t *testing.T, rig orderRig, keys []string) { rig.save(t, keys[2], "todo") })
}

func TestTheNewestOrderEventIsRightWhereAnEarlierServerPutsThePublishedOrderBack(t *testing.T) {
	t.Parallel()
	newestOrderEventIsRight(t, func(t *testing.T, rig orderRig, keys []string) { rig.saveOfAnEarlierServer(t, keys[2], "todo") })
}

func TestALateOrderIsNotPublishedOnceAnEarlierServerTookItsRows(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n", "o")
	rig.save(t, keys[0], "in_progress")
	rig.publishAll(t)
	rig.save(t, keys[2], "backlog")
	late := rig.readPending(t, "CORE")
	rig.save(t, keys[2], "todo")
	rig.publishOfAnEarlierServer(t, "CORE")
	rig.publish(t, late)
	want, orders := rig.read(t, "CORE"), rig.published(t, "CORE")
	if newest := orders[len(orders)-1]; !slices.Equal(newest.Keys, want.Keys) {
		t.Errorf("the newest event names %v, want %v (all events: %+v)", newest.Keys, want.Keys, orders)
	}
	if waiting := rig.waiting(t, "CORE"); waiting != 0 {
		t.Errorf("%d rows wait, want none: no later publish would put a wrong order right", waiting)
	}
}

func TestAnOrderFollowsAnEventThatNamesNoRevision(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n")
	rig.save(t, keys[0], "in_progress")
	rig.publishAll(t)
	apitest.SeedExec(t, rig.database, "take the revision out of the newest event, as an old one has none",
		`update events set payload = payload - 'rank_revision' where project_key = 'CORE' and type = 'project.updated' and payload ? 'rank_order'`)
	rig.save(t, keys[1], "done")
	rig.publishAll(t)
	if orders := rig.published(t, "CORE"); len(orders) != 2 || !slices.Equal(orders[1].Keys, keys[:1]) {
		t.Errorf("after the next save the publisher stored %+v, want a second order of %v", orders, keys[:1])
	}
}

func TestAnOrderReadBeforeARereadIsNotPublishedAfterIt(t *testing.T) {
	t.Parallel()
	rig := newOrderRig(t)
	keys := rig.todo(t, "CORE", "m", "n")
	rig.save(t, keys[0], "in_progress")
	late := rig.readPending(t, "CORE")
	apitest.SeedExec(t, rig.database, "owe CORE a reread", `insert into delivery_rank_order_wakes (writer, project_key) values (0, 'CORE')`)
	if err := api.ServerPublishOwedRereadForTest(rig.publisher, t.Context(), "CORE"); err != nil {
		t.Fatalf("publish the reread: %v", err)
	}
	rig.publish(t, late)
	if orders := rig.published(t, "CORE"); len(orders) != 0 {
		t.Errorf("the publisher stored %+v after the reread, which is older than the reread's revision", orders)
	}
	if waiting := rig.waiting(t, "CORE"); waiting != 0 {
		t.Errorf("%d rows wait after the late order, want none", waiting)
	}
	rig.save(t, keys[1], "done")
	rig.publishAll(t)
	if orders := rig.published(t, "CORE"); len(orders) != 1 || !slices.Equal(orders[0].Keys, keys[:1]) {
		t.Errorf("after the next save the publisher stored %+v, want one order of %v", orders, keys[:1])
	}
}

func (rig orderRig) publishOfAnEarlierServer(t *testing.T, project string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(t.Context(), tx, store.ProjectOwner(project)); err != nil {
			return err
		}
		tag, err := tx.Exec(t.Context(), `delete from delivery_rank_order_wakes where project_key = $1 and advanced`, project)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		order, err := deliveryrank.ReadProjectOrder(t.Context(), tx, project)
		if err != nil {
			return err
		}
		var previous []string
		if err := tx.QueryRow(t.Context(), `select payload #> '{rank_order,keys}' from events
			where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
			order by seq desc limit 1`, project).Scan(&previous); err != nil || slices.Equal(previous, order.Keys) {
			return err
		}
		return rig.appendOrder(t, tx, project, order)
	}); err != nil {
		t.Fatalf("the publish of an earlier server: %v", err)
	}
}

func (rig orderRig) appendOrder(t *testing.T, tx pgx.Tx, project string, order deliveryrank.ProjectOrder) error {
	t.Helper()
	_, err := rig.events.Append(t.Context(), tx, model.ProjectUpdated.New(model.Event{ProjectKey: &project}, model.Actor{Kind: "user", ID: "alice"},
		model.ProjectUpdatedEventPayload{Changed: []string{model.ProjectRankOrderField}, RankOrder: &model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys}}))
	return err
}

func (rig orderRig) saveOfAnEarlierServer(t *testing.T, issue, status string) {
	t.Helper()
	project := core.LegionProjectOfForTest(issue)
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(t.Context(), tx, store.ProjectOwner(project)); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `update issues set status = $2 where key = $1`, issue, status); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `select delivery_rank_advance_project($1)`, project); err != nil {
			return err
		}
		order, err := deliveryrank.ReadProjectOrder(t.Context(), tx, project)
		if err != nil {
			return err
		}
		return rig.appendOrder(t, tx, project, order)
	}); err != nil {
		t.Fatalf("the save of an earlier server: %v", err)
	}
}

func newestOrderEventIsRight(t *testing.T, second func(t *testing.T, rig orderRig, keys []string)) {
	t.Helper()
	rig := newOrderRig(t)
	runs := orderSteps()
	if len(runs) != 45 {
		t.Fatalf("the steps have %d orders, want 45", len(runs))
	}
	apitest.SeedExec(t, rig.database, "a project with three issues for each run", `
		insert into projects (key, name, default_assignee)
		select 'RUN' || chr(65 + n / 26) || chr(65 + n % 26), 'Run ' || n, 'alice' from generate_series(0, $1::int - 1) n`, len(runs))
	apitest.SeedExec(t, rig.database, "the issues of each run", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select p.key || '-' || n, p.key, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', chr(108 + n)
		  from projects p, generate_series(1, 3) n where p.key like 'RUN__'`)
	apitest.SeedExec(t, rig.database, "the first order of each run", `insert into delivery_rank_order_wakes (project_key) select key from projects where key like 'RUN__'`)
	rig.publishAll(t)
	for n, steps := range runs {
		project := "RUN" + string(rune('A'+n/26)) + string(rune('A'+n%26))
		t.Run(strings.Join(steps, ", "), func(t *testing.T) {
			keys := []string{project + "-1", project + "-2", project + "-3"}
			first := rig.published(t, project)
			if len(first) != 1 || !slices.Equal(first[0].Keys, keys) {
				t.Fatalf("%s starts with the orders %v, want one of %v", project, first, keys)
			}
			held := first
			var reads [2]apiissues.PendingRankOrderForTest
			for _, step := range steps {
				switch step {
				case saveOne:
					rig.save(t, keys[2], "backlog")
					held = append(held, rig.read(t, project))
				case saveTwo:
					second(t, rig, keys)
					held = append(held, rig.read(t, project))
				case readFirst:
					reads[0] = rig.readPending(t, project)
				case readSecond:
					reads[1] = rig.readPending(t, project)
				case writeFirst:
					rig.publish(t, reads[0])
				case writeSecond:
					rig.publish(t, reads[1])
				}
			}
			rig.publishAll(t)
			want, orders := rig.read(t, project), rig.published(t, project)
			if newest := orders[len(orders)-1]; newest.Revision != want.Revision || !slices.Equal(newest.Keys, want.Keys) {
				t.Errorf("the newest event names %+v, want %+v (all events: %+v)", newest, want, orders)
			}
			for _, daemon := range held {
				for i, event := range orders {
					if i > 0 && event.Revision <= orders[i-1].Revision {
						t.Errorf("event %d has revision %d after %d", i, event.Revision, orders[i-1].Revision)
					}
					if event.Revision > daemon.Revision {
						daemon = event
					}
				}
				if !slices.Equal(daemon.Keys, want.Keys) {
					t.Errorf("a daemon that read an order on the way ends with %v, want %v", daemon.Keys, want.Keys)
				}
			}
		})
	}
}

func TestAnOrderThatWaitedForAProcessIsPublishedWithNoNotice(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	keys := apitest.RankOrderIssues(t, tour.Handler, tour.Database, "CORE", "m", "n")
	apitest.SeedExec(t, tour.Database, "both to do", `update issues set status = 'todo' where key = any($1)`, keys)
	apitest.PatchRankOrderIssue(t, tour.Handler, keys[0], map[string]any{"status": "done"})
	testserver.RunTaskDependencyOutbox(t, tour)
	testwait.Until(t, "the order that waited while no process published", func() (int, bool) {
		orders := apitest.RankOrderPublications(t, tour.Database, "CORE")
		return len(orders), len(orders) == 1 && slices.Equal(orders[0].Payload.RankOrder.Keys, keys[1:])
	})
}

func TestAnOrderIsPublishedWithinTenSecondsOfItsSave(t *testing.T) {
	t.Parallel()
	const ordered, oneByOne, atOnce, limit = 11_160, 20, 10, 10
	tour := testserver.NewRouteTour(t)
	keys := apitest.CreateListedIssues(t, tour.Handler, "CORE", oneByOne+atOnce)
	apitest.SeedExec(t, tour.Database, "the order of CORE", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'In the order', 'todo', '{"kind":"user","id":"alice"}', 'm' || lpad(n::text, 5, '0')
		  from generate_series(1001, 1000 + $1::int) n`, ordered)
	apitest.SeedExec(t, tour.Database, "the issues to close", `update issues set status = 'in_progress' where key = any($1)`, keys)
	testserver.RunTaskDependencyOutbox(t, tour)
	answers := make(chan error, len(keys))
	closes := func(key string) {
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"}, "alice")
		if response.Code != http.StatusOK {
			answers <- fmt.Errorf("close %s: %d %s", key, response.Code, response.Body.String())
		}
	}
	go func() {
		for _, key := range keys[:oneByOne] {
			closes(key)
		}
		for _, key := range keys[oneByOne:] {
			go closes(key)
		}
	}()
	late := map[string]float64{}
	testwait.Until(t, "an order without each closed issue", func() (int, bool) {
		select {
		case err := <-answers:
			t.Fatal(err)
		default:
		}
		rows, err := tour.Database.Pool.Query(t.Context(), `
			select key, extract(epoch from clock_timestamp() - closed_at)::float8 from issues
			 where key = any($1) and closed_at is not null and exists (
				select 1 from events where project_key = 'CORE' and type = 'project.updated'
				   and jsonb_typeof(payload->'rank_order') = 'object' and not payload #> '{rank_order,keys}' ? issues.key)`, keys)
		if err != nil {
			t.Fatal(err)
		}
		var key string
		var since float64
		if _, err := pgx.ForEachRow(rows, []any{&key, &since}, func() error {
			if _, known := late[key]; !known {
				late[key] = since
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return len(late), len(late) == len(keys)
	})
	worst := slices.Max(slices.Collect(maps.Values(late)))
	if worst > limit {
		t.Errorf("an order was seen %.1f s after its close, want at most %d s", worst, limit)
	}
	t.Logf("each order was seen at most %.1f s after its close", worst)
	orders := apitest.RankOrderPublications(t, tour.Database, "CORE")
	if newest := orders[len(orders)-1].Payload.RankOrder.Keys; len(newest) != ordered {
		t.Errorf("the last event names %d issues, want %d", len(newest), ordered)
	}
}
