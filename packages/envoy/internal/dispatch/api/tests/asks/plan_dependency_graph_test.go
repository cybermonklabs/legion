//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func queueDependencyWrites(t *testing.T, tour *testserver.RouteTour, tree string, first, second *http.Request) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	ctx := t.Context()
	barrier, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	if err := core.LockIssueTreeForTest(ctx, barrier, tree); err != nil {
		t.Fatal(err)
	}
	queue := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(tour.Served)))
		results := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			results <- response
		}()
		if early, answered := storetest.WaitForQueuedBehind(t, barrier, pid, results); answered {
			t.Fatalf("backend %d answered %d before waiting on the tree of %s: %s", pid(), early.Code, tree, early.Body.String())
		}
		return results
	}
	firstResult, secondResult := queue(first), queue(second)
	if err := barrier.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return <-firstResult, <-secondResult
}

//nolint:paralleltest // Each phase installs a process-wide document writer schema.
func TestDirectPlanSelectionFollowsTheQualifiedNeedWriterSchema(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work")
	candidate := uuid.NewString()
	task := apitest.GraphTask("work", producer.Need("work"))
	withWriter := func(t *testing.T, version int) {
		t.Helper()
		restore, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, version))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
	}

	t.Run("staged need at version 26", func(t *testing.T) {
		withWriter(t, 26)
		got := tour.Serve(consumer.Selection(t, candidate, 2, task))
		apitest.AssertPlanDependencyRefusal(t, got, "cannot introduce needs into other issues")
		consumer.AssertSelected(t, consumer.Plan)
	})
	t.Run("enabled need at version 27", func(t *testing.T) {
		withWriter(t, 27)
		apitest.WantStatus(t, "select the same qualified need", tour.Serve(consumer.Selection(t, candidate, 2, task)), http.StatusOK)
		consumer.AssertSelected(t, candidate)
	})
	t.Run("retained need at version 26", func(t *testing.T) {
		withWriter(t, 26)
		consumer.Plan = candidate
		apitest.EditToVersion(t, tour.Handler, consumer.Issue.Document, 2, map[string]any{
			"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
		})
		apitest.WantStatus(t, "select a later version retaining the same need",
			tour.Serve(consumer.VersionSelection(t, candidate, 2, 2, task)), http.StatusOK)
		consumer.AssertSelectedVersion(t, 2)
	})
}

func TestPlanDependencyConcurrentSelections(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	a := testserver.NewDependencyPlanIssue(t, tour, "work")
	b := testserver.NewDependencyPlanIssue(t, tour, "work", "independent")
	for _, rig := range []testserver.DependencyPlanIssue{a, b} {
		apitest.EditToVersion(t, tour.Handler, rig.Issue.Document, 2, map[string]any{
			"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
		})
	}
	first, second := queueDependencyWrites(t, tour, b.Issue.Key,
		a.VersionSelection(t, a.Plan, 1, 2, apitest.GraphTask("work", b.Need("work"))),
		b.VersionSelection(t, b.Plan, 1, 2, apitest.GraphTask("work", a.Need("work")), apitest.GraphTask("independent")),
	)
	apitest.WantStatus(t, "first selection reaches the other issue's original task", first, http.StatusOK)
	apitest.AssertPlanDependencyRefusal(t, second, "cycle")
	a.AssertSelectedVersion(t, 2)
	b.AssertSelectedVersion(t, 1)
	independent := b.VersionSelection(t, b.Plan, 1, 2, apitest.GraphTask("work"), apitest.GraphTask("independent", a.Need("work")))
	apitest.WantStatus(t, "the reverse issue direction uses independent tasks", tour.Serve(independent), http.StatusOK)
	b.AssertSelectedVersion(t, 2)
}

func TestPlanDependencyConcurrentBlockedBy(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, planFirst := range []bool{true, false} {
		name := "blocker first"
		if planFirst {
			name = "plan first"
		}
		t.Run(name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			apitest.ActivateQualifiedNeedFixture(t, tour.Database)
			a := testserver.NewDependencyPlanIssue(t, tour, "work")
			b := testserver.NewDependencyPlanIssue(t, tour, "work")
			planID := uuid.NewString()
			selection := a.Selection(t, planID, 2, apitest.GraphTask("work", "dispatch://"+b.Issue.Key))
			patch := b.RequestFor(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"blocked_by": []string{a.Issue.Key}})
			if planFirst {
				first, second := queueDependencyWrites(t, tour, b.Issue.Key, selection, patch)
				apitest.WantStatus(t, "first plan waits for the whole issue", first, http.StatusOK)
				if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "ISSUE_CYCLE") {
					t.Fatalf("blocked_by must refuse cycle: %d %s", second.Code, second.Body.String())
				}
				a.AssertSelected(t, planID)
			} else {
				first, second := queueDependencyWrites(t, tour, a.Issue.Key, patch, selection)
				apitest.WantStatus(t, "first blocker write commits", first, http.StatusOK)
				apitest.AssertPlanDependencyRefusal(t, second, "cycle")
				a.AssertSelected(t, a.Plan)
			}
			var linked bool
			if err := tour.Database.Pool.QueryRow(t.Context(), `
				select exists (select from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = $2)
			`, b.Issue.Key, a.Issue.Key).Scan(&linked); err != nil || linked == planFirst {
				t.Fatalf("committed blocker edge=%t, want %t, err=%v", linked, !planFirst, err)
			}
		})
	}
}

func TestPlanDependencyRefusesUnavailableTaskEndpoints(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work")
	target := testserver.NewDependencyPlanIssue(t, tour, "work")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.WantStatus(t, "read the ordinary prose in the plan document",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/artifacts/"+target.Issue.Document+"/blocks", nil, "alice"), http.StatusOK))
	var prose string
	for _, block := range blocks {
		if block.Type == "heading" {
			prose = target.Need(block.ID)
			break
		}
	}
	if prose == "" {
		t.Fatal("the selected plan's document has no prose endpoint")
	}
	for _, ref := range []string{target.Need("missing"), prose} {
		t.Run(ref, func(t *testing.T) {
			apitest.AssertPlanDependencyRefusal(t, tour.Serve(consumer.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", ref))), ref)
			consumer.AssertSelected(t, consumer.Plan)
		})
	}
	project := core.LegionProjectOfForTest(target.Issue.Key)
	apitest.AccessWrite(t, tour.Database, "make "+project+" private", func(tx pgx.Tx) error {
		actor := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, api.ServerDepsForTest(tour.Served).Events, project, "alice", actor); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
			return err
		}
		return nil
	})
	ref := target.Need("work")
	apitest.AssertPlanDependencyRefusal(t, tour.Serve(consumer.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", ref))), ref)
	consumer.AssertSelected(t, consumer.Plan)
}

func TestPlanDependencyTargetRemovalAndRegistration(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, removalFirst := range []bool{true, false} {
		name := "register first"
		if removalFirst {
			name = "remove first"
		}
		t.Run(name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			apitest.ActivateQualifiedNeedFixture(t, tour.Database)
			producer := testserver.NewDependencyPlanIssue(t, tour, "target", "independent")
			consumer := testserver.NewDependencyPlanIssue(t, tour, "wait")
			secondConsumer := testserver.NewDependencyPlanIssue(t, tour, "wait")
			if !removalFirst {
				apitest.WantStatus(t, "register another waiting architect", tour.Serve(secondConsumer.Selection(t, uuid.NewString(), 2,
					apitest.GraphTask("wait", producer.Need("target")))), http.StatusOK)
			}
			removeID, waitID := uuid.NewString(), uuid.NewString()
			remove := producer.Selection(t, removeID, 2, apitest.GraphTask("independent"))
			register := consumer.Selection(t, waitID, 2, apitest.GraphTask("wait", producer.Need("target")))
			if removalFirst {
				first, second := queueDependencyWrites(t, tour, producer.Issue.Key, remove, register)
				apitest.WantStatus(t, "remove before registration", first, http.StatusOK)
				apitest.AssertPlanDependencyRefusal(t, second, producer.Need("target"))
				consumer.AssertSelected(t, consumer.Plan)
			} else {
				first, second := queueDependencyWrites(t, tour, producer.Issue.Key, register, remove)
				apitest.WantStatus(t, "bind a waiting edge before removal", first, http.StatusOK)
				apitest.WantStatus(t, "remove a target with committed dependents", second, http.StatusOK)
				consumer.AssertSelected(t, waitID)
				for _, waiting := range []testserver.DependencyPlanIssue{consumer, secondConsumer} {
					current := testserver.ReadDependencyWorkflow(t, waiting.TaskWorkflowRig)
					slots := current.Tasks
					if len(slots) != 1 || slots[0].ID != "wait" || slots[0].Ready {
						t.Fatalf("the removed target must leave the current slot waiting: %+v", slots)
					}
					var notices int
					if err := tour.Database.Pool.QueryRow(t.Context(), `
						select count(*) from events e join delivery_intents d on d.event_id = e.id
						where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
						  and e.payload->>'body' like '%' || $3 || '%'
					`, waiting.Issue.Key, "role:"+legionkit.LegionRoleTokenOfForTest(waiting.Issue.Key, "architect"), producer.Need("target")).Scan(&notices); err != nil {
						t.Fatal(err)
					}
					if notices != 1 {
						t.Fatalf("%s architect received %d durable removal notices, want 1", waiting.Issue.Key, notices)
					}
				}
			}
			producer.AssertSelected(t, removeID)
		})
	}
}

func TestPlanDependencyRemovalKeepsPrivateArchitectOutOfPublicNotice(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, test := range []struct {
		name              string
		privateDependency bool
		privateWaiter     bool
	}{
		{name: "public dependency"},
		{name: "inaccessible dependency", privateDependency: true},
		{name: "inaccessible waiting issue", privateWaiter: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const architect = "session-removal-current-architect"
			const publicComment = "This edit leaves a public record."
			listener := apitest.NewRoleRouteListener(t)
			broker := ciphertokentest.NewStubBroker(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.Server.URL, Relay: true, TestHooks: true, Admins: []string{"alice"},
				BrokerTokens: apitest.StubBrokerTokens(t, broker), PrivacyStores: testserver.PrivacyTestStores(),
			})
			tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
			apitest.ActivateQualifiedNeedFixture(t, database)
			producer := testserver.NewDependencyPlanIssue(t, tour, "target", "remaining")
			waiter := testserver.NewDependencyPlanIssue(t, tour, "one", "two")
			taker, team := testserver.ActiveTaskTeam(t, tour)
			privateProject := core.LegionProjectOfForTest(taker.Issue.Key)
			testserver.MakeDependencyNoticeProjectPrivate(t, tour, privateProject)

			ref := producer.Need("target")
			waitPlan := uuid.NewString()
			apitest.WantStatus(t, "select two waits for the same original task", tour.Serve(waiter.Selection(t, waitPlan, 2,
				apitest.GraphTask("one", ref), apitest.GraphTask("two", ref))), http.StatusOK)
			testserver.SetDefaultRepository(t, handler, core.LegionProjectOfForTest(waiter.Issue.Key), "acme/source")
			apitest.SetIssueStatus(t, handler, waiter.Issue.Key, "backlog")
			before := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the public waiting issue’s plan task",
				waiter.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			if before.PlanCustody == nil || !before.PlanCustody.Ready {
				t.Fatalf("missing open plan custody on the waiting issue: %+v", before.PlanCustody)
			}
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the public waiting issue’s plan from the private project",
				waiter.Call(t, http.MethodPost, "/tasks/@plan/take", taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key,
					team, before.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
			if grant.Attempt == "" || grant.TeamRun != team {
				t.Fatalf("the mounted take did not grant custody to the private team: %+v", grant)
			}
			apitest.WantStatus(t, "record the taking team’s replacement architect", taker.Call(t, http.MethodPut,
				"/role-holder-session-set", taker.Daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": architect}}}), http.StatusOK)
			role := legionkit.LegionRoleTokenOfForTest(taker.Issue.Key, "architect")
			listener.Claim(role, architect, true)
			current := taker.Worker(t, architect)
			if test.privateDependency {
				testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(producer.Issue.Key))
				apitest.WantStatus(t, "the taking architect cannot read the private dependency",
					producer.Call(t, http.MethodGet, "", current, nil), http.StatusNotFound)
			}
			if test.privateWaiter {
				testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(waiter.Issue.Key))
				apitest.WantStatus(t, "the taking architect cannot read the now-private waiting issue",
					waiter.Call(t, http.MethodGet, "", current, nil), http.StatusNotFound)
			}
			apitest.WantStatus(t, "a public reader cannot open the private team issue",
				taker.Call(t, http.MethodGet, "", testserver.TourPerson("bob"), nil), http.StatusNotFound)
			path := "/api/v1/issues/" + waiter.Issue.Key + "/comments"
			if !test.privateWaiter {
				apitest.WantStatus(t, "post a known public comment", apitest.DispatchRequest(t, handler, http.MethodPost, path,
					map[string]string{"body": publicComment}, "alice"), http.StatusCreated)
			}

			roles := &apitest.HeldRoles{}
			roles.Hold(role, architect)
			api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database, RoleClaims: roles, Sessions: roles}, ids)
			}
			removeID := uuid.NewString()
			remove := func() *httptest.ResponseRecorder {
				return apitest.WantStatus(t, "remove the original dependency and repeat the selection", tour.Serve(
					producer.Selection(t, removeID, 2, apitest.GraphTask("remaining"))), http.StatusOK)
			}
			told := apitest.DecodeBody[struct {
				Recipients *model.WriteRecipients `json:"write_recipients"`
			}](t, remove()).Recipients
			remove()
			if told == nil || !told.Known || len(told.EventIDs) == 0 {
				t.Fatalf("the removal answers the recipients %+v, want those of the plan", told)
			}
			if ofTeam := apitest.CountRows(t, database, `select count(*) from events where id = any($1) and issue_key = $2`, told.EventIDs, taker.Issue.Key); ofTeam != 0 {
				t.Errorf("the removal's answer names %d events of the private team's issue, want none: %v", ofTeam, told.EventIDs)
			}
			for _, item := range told.Items {
				if item.ID == role || item.ID == architect {
					t.Errorf("the removal's answer names the private team's architect: %+v", item)
				}
			}
			waiter.AssertSelected(t, waitPlan)
			var waiting int
			for _, slot := range testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig).Tasks {
				if slot.ID == "one" || slot.ID == "two" {
					waiting++
					if slot.Ready || slot.Cancelled {
						t.Errorf("the original dependent no longer waits: %+v", slot)
					}
				}
			}
			if waiting != 2 {
				t.Errorf("found %d original waiting slots, want two", waiting)
			}
			if !test.privateWaiter {
				public := apitest.WantStatus(t, "read the public comments as a nonmember", apitest.DispatchRequest(t, handler,
					http.MethodGet, path, nil, "bob"), http.StatusOK)
				if !strings.Contains(public.Body.String(), publicComment) {
					t.Fatal("the public comment reader did not return the known visible comment")
				}
				activity := apitest.WantStatus(t, "read the public issue's activity as a nonmember", waiter.Call(t, http.MethodGet,
					"/events", testserver.TourPerson("bob"), nil), http.StatusOK)
				for _, response := range []*httptest.ResponseRecorder{public, activity} {
					body := strings.ToLower(response.Body.String())
					if strings.Contains(body, strings.ToLower(taker.Issue.Key)) || strings.Contains(body, strings.ToLower(role)) {
						t.Errorf("public waiting issue disclosed the private taking architect %s", role)
					}
				}
			}

			private := apitest.DecodeBody[core.PageForTest[model.Comment]](t, apitest.WantStatus(t, "read the taking team's issue as its proven architect",
				taker.Call(t, http.MethodGet, "/comments", current, nil), http.StatusOK))
			notices := slices.DeleteFunc(private.Items, func(comment model.Comment) bool {
				return comment.Author.ID != "task-dependencies"
			})
			if len(notices) != 1 {
				t.Fatalf("the private team has %d removal notices for the repeated dependency, want one", len(notices))
			}
			notice := notices[0]
			if strings.Contains(notice.Body, waiter.Issue.Key) == test.privateWaiter {
				t.Errorf("the notice should name the waiting issue only when visible to the taking project: %s", notice.Body)
			}
			if test.privateDependency {
				if strings.Contains(notice.Body, producer.Issue.Key) || strings.Contains(notice.Body, ref) {
					t.Errorf("the private team’s notice disclosed its inaccessible dependency: %s", notice.Body)
				}
			} else if !strings.Contains(notice.Body, ref) {
				t.Errorf("the private team’s notice did not identify its accessible dependency: %s", notice.Body)
			}
			if attempts := testserver.SettledCommentDeliveries(t, database, notice.ID); len(attempts) != 1 ||
				attempts[0].Target != "role:"+role || attempts[0].State != "sent" ||
				attempts[0].SessionID == nil || *attempts[0].SessionID != architect {
				t.Fatalf("delivery settled as %+v, want one notice sent to %s", attempts, architect)
			}
		})
	}
}

func TestPlanDependencyRemovalUsesThePublicWaitersVisibility(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, example := range []struct {
		name           string
		makePrivate    bool
		producerStatus int
	}{
		{name: "producer becomes private", makePrivate: true, producerStatus: http.StatusNotFound},
		{name: "producer stays public", producerStatus: http.StatusOK},
	} {
		t.Run(example.name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			apitest.ActivateQualifiedNeedFixture(t, tour.Database)
			producer := testserver.NewDependencyPlanIssue(t, tour, "target", "remaining")
			waiter := testserver.NewDependencyPlanIssue(t, tour, "one", "two")
			ref := producer.Need("target")
			waitPlan := uuid.NewString()
			apitest.WantStatus(t, "select two waits while the producer is public", tour.Serve(waiter.Selection(t, waitPlan, 2,
				apitest.GraphTask("one", ref), apitest.GraphTask("two", ref))), http.StatusOK)
			reader := testserver.TourPerson("bob")
			apitest.WantStatus(t, "verify the producer is initially visible to the reader",
				producer.Call(t, http.MethodGet, "", reader, nil), http.StatusOK)
			if example.makePrivate {
				testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(producer.Issue.Key))
			}
			apitest.WantStatus(t, "check whether the reader can still open the producer",
				producer.Call(t, http.MethodGet, "", reader, nil), example.producerStatus)

			before := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig)
			if before.PlanCustody != nil && before.PlanCustody.Attempt != "" {
				t.Fatalf("the public waiter already has plan custody: %+v", before.PlanCustody)
			}
			removeID := uuid.NewString()
			for range 2 {
				apitest.WantStatus(t, "remove the dependency and replay the selection",
					tour.Serve(producer.Selection(t, removeID, 2, apitest.GraphTask("remaining"))), http.StatusOK)
			}
			waiter.AssertSelected(t, waitPlan)
			comments := apitest.DecodeBody[core.PageForTest[model.Comment]](t, apitest.WantStatus(t, "read the waiting issue as the public reader",
				waiter.Call(t, http.MethodGet, "/comments", reader, nil), http.StatusOK))
			notices := slices.DeleteFunc(comments.Items, func(comment model.Comment) bool {
				return comment.Author.ID != "task-dependencies"
			})
			if len(notices) != 1 {
				t.Fatalf("got %d removal notices for the same dependency after replay, want one", len(notices))
			}
			notice := notices[0]
			if role := "role:" + legionkit.LegionRoleTokenOfForTest(waiter.Issue.Key, "architect"); len(notice.Mentions) != 1 || notice.Mentions[0].Target != role {
				t.Fatalf("got mentions %+v, want the waiting issue's own architect %s", notice.Mentions, role)
			}
			if example.makePrivate {
				if strings.Contains(strings.ToLower(notice.Body), strings.ToLower(producer.Issue.Key)) {
					t.Errorf("public removal notice disclosed the now-private producer %s", producer.Issue.Key)
				}
			} else if !strings.Contains(notice.Body, ref) {
				t.Errorf("public removal notice omitted the still-public dependency %s: %s", ref, notice.Body)
			}
			var cause string
			if err := tour.Database.Pool.QueryRow(t.Context(), `
				select coalesce(caused_by::text, 'nobody') from events where type = 'comment.created' and payload->>'id' = $1
			`, notice.ID).Scan(&cause); err != nil {
				t.Fatalf("read the notice's event: %v", err)
			}
			if want := "{" + apitest.BrokerTestPerson + "}"; cause != want {
				t.Errorf("the removal notice names %s as its cause, want the person who removed the task, %s", cause, want)
			}
		})
	}
}

func TestPlanEventKeepsMemberOrderOfVisibleNeeds(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	visible := testserver.NewDependencyPlanIssue(t, tour, "shared")
	private := testserver.NewDependencyPlanIssue(t, tour, "secret")
	waiter := testserver.NewDependencyPlanIssue(t, tour, "mixed", "untouched")
	plan := uuid.NewString()
	before := apitest.EventHead(t, tour.Database)
	apitest.WantStatus(t, "record the plan with both dependencies public", tour.Serve(waiter.Selection(t, plan, 2,
		apitest.GraphTask("mixed", private.Need("secret"), visible.Need("shared")),
		apitest.GraphTask("untouched", visible.Need("shared")))), http.StatusOK)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(private.Issue.Key))
	reader := testserver.TourPerson("bob")
	apitest.WantStatus(t, "the public reader can still read the visible dependency", visible.Call(t, http.MethodGet, "", reader, nil), http.StatusOK)
	apitest.WantStatus(t, "the public reader cannot read the private dependency", private.Call(t, http.MethodGet, "", reader, nil), http.StatusNotFound)

	var stored json.RawMessage
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select need from events
		cross join lateral jsonb_array_elements(payload->'tasks'->0->'qualified_needs') as needs(need)
		where type = 'plan.recorded' and payload->>'id' = $1 and need->>'issue' = $2`, plan, visible.Issue.Key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	ordered, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(ordered), `{"issue":`) {
		t.Fatalf("control: the stored need must name its issue first: %s", ordered)
	}
	path := "/api/v2/events?after=" + strconv.FormatInt(before, 10)
	body := apitest.AwaitHorizonRead(t, tour.Database, path, func() string {
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path, nil, "bob")
		return apitest.WantStatus(t, path, response, http.StatusOK).Body.String()
	}, func(body string) bool { return strings.Contains(body, plan) }, func(body string) string { return body })
	if strings.Contains(body, private.Issue.Key) {
		t.Fatalf("the public event disclosed its private dependency: %s", body)
	}
	if member := `"qualified_needs":[` + string(ordered) + `]`; strings.Count(body, member) != 2 {
		t.Fatalf("the mixed and untouched tasks must both retain the stored need %s: %s", member, body)
	}
}

func TestPlanDependencyCyclesWithParentWrites(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, planFirst := range []bool{true, false} {
		name := "parent first"
		if planFirst {
			name = "plan first"
		}
		t.Run(name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			apitest.ActivateQualifiedNeedFixture(t, tour.Database)
			parent := testserver.NewDependencyPlanIssue(t, tour, "work")
			child := testserver.NewDependencyPlanIssue(t, tour, "work")
			attach := child.RequestFor(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"parent": parent.Issue.Key})
			waitID := uuid.NewString()
			wait := child.Selection(t, waitID, 2, apitest.GraphTask("work", "dispatch://"+parent.Issue.Key))
			if planFirst {
				first, second := queueDependencyWrites(t, tour, child.Issue.Key, wait, attach)
				apitest.WantStatus(t, "unrelated issue can wait for the parent", first, http.StatusOK)
				apitest.WantStatus(t, "attaching the waiting child would block verified close", second, http.StatusConflict)
				if !strings.Contains(second.Body.String(), "ISSUE_CYCLE") {
					t.Fatalf("parent write refused for the wrong reason: %s", second.Body.String())
				}
				child.AssertSelected(t, waitID)
			} else {
				first, second := queueDependencyWrites(t, tour, child.Issue.Key, attach, wait)
				apitest.WantStatus(t, "attach the existing child", first, http.StatusOK)
				apitest.AssertPlanDependencyRefusal(t, second, "cycle")
				child.AssertSelected(t, child.Plan)
			}
			var actualParent *string
			if err := tour.Database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`,
				child.Issue.Key).Scan(&actualParent); err != nil {
				t.Fatal(err)
			}
			if planFirst && actualParent != nil || !planFirst && (actualParent == nil || *actualParent != parent.Issue.Key) {
				t.Fatalf("committed parent=%v for the plan-first order %t", actualParent, planFirst)
			}
		})
	}
}

func TestPlanDependencyMergeChangesWholeIssueMilestone(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "first", "second")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work")
	producerPlan, consumerPlan := uuid.NewString(), uuid.NewString()
	first := apitest.GraphTask("first")
	first["merges"] = true
	apitest.WantStatus(t, "one separately merging task", tour.Serve(producer.Selection(t, producerPlan, 2, first,
		apitest.GraphTask("second", consumer.Need("work")))), http.StatusOK)
	apitest.WantStatus(t, "independent merge releases a whole-issue wait", tour.Serve(consumer.Selection(t, consumerPlan, 2,
		apitest.GraphTask("work", "dispatch://"+producer.Issue.Key))), http.StatusOK)
	second := apitest.GraphTask("second", consumer.Need("work"))
	second["merges"] = true
	apitest.AssertPlanDependencyRefusal(t, tour.Serve(producer.Selection(t, uuid.NewString(), 3, first, second)), "cycle")
	producer.AssertSelected(t, producerPlan)
}

func TestQualifiedTaskDependencyUsesOriginalAttempt(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work", "independent")
	task := apitest.GraphTask("work")
	task["repository"] = "example/producer"
	apitest.WantStatus(t, "select the producer's repository", tour.Serve(producer.Selection(t, uuid.NewString(), 2, task)), http.StatusOK)
	apitest.WantStatus(t, "select the qualified waiter", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", producer.Need("work")), apitest.GraphTask("independent"))), http.StatusOK)
	source := testserver.SelectedDependencyTaskPath(t, producer, "work")
	waiter := testserver.SelectedDependencyTaskPath(t, consumer, "work")
	other := testserver.SelectedDependencyTaskPath(t, consumer, "independent")
	team := uuid.NewString()
	take := func(rig testserver.DependencyPlanIssue, taskID, pathKey string) *http.Request {
		body := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, taskID))
		for _, slot := range testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).Tasks {
			if slot.ID == taskID && !slot.Cancelled && len(slot.DependencyInputs) != 0 {
				body["dependency_inputs"] = slot.DependencyInputs
			}
		}
		return rig.RequestFor(t, http.MethodPost, "/tasks/"+pathKey+"/take", rig.Daemon, body)
	}
	staleRevision := consumer.Revision(t, "work")
	apitest.WantStatus(t, "the waiter has no current input result", tour.Serve(take(consumer, "work", waiter)), http.StatusConflict)
	apitest.WantStatus(t, "independent work can take a grant", tour.Serve(take(consumer, "independent", other)), http.StatusOK)
	prerequisite := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take original work", tour.Serve(take(producer, "work", source)), http.StatusOK))
	worker := producer.Worker(t, "session-qualified-source")
	binding := producer.Confirm(t, prerequisite.Attempt, team, worker)
	apitest.WantStatus(t, "report the original result", producer.Submit(t, prerequisite.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	barrier, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(t.Context())
	if err := issuekit.LockDeploymentIssueDependenciesForTest(t.Context(), barrier); err != nil {
		t.Fatal(err)
	}
	withoutDependencyLock := func(request *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(tour.Served)))
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		answer, ended := storetest.WaitForQueuedBehind(t, barrier, pid, answered)
		if !ended {
			t.Fatalf("%s %s waited on the deployment's dependency lock", request.Method, request.URL)
		}
		return answer
	}
	stale := consumer.RequestFor(t, http.MethodPost, "/tasks/"+waiter+"/take", consumer.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), staleRevision))
	apitest.WantStatus(t, "refuse a take from before the foreign result arrived", withoutDependencyLock(stale), http.StatusConflict)
	dependent := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the waiter using the original result",
		withoutDependencyLock(take(consumer, "work", waiter)), http.StatusOK))
	consumerWorker := consumer.Worker(t, "session-qualified-consumer")
	launch := consumer.RequestFor(t, http.MethodPut, "/runs/"+dependent.Attempt+"/launches/1", consumer.Daemon, map[string]any{
		"team_run": team, "session": consumerWorker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": consumer.LaunchRevision(t, dependent.Attempt),
	})
	apitest.WantStatus(t, "confirm the waiter using the same original result", withoutDependencyLock(launch), http.StatusOK)
	var original []struct {
		Issue      string `json:"issue"`
		Attempt    string `json:"attempt"`
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	}
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select task->'dependency_inputs' from workflow_task_attempts where issue_key = $1 and id = $2::uuid
	`, consumer.Issue.Key, dependent.Attempt).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if len(original) != 1 || original[0].Issue != producer.Issue.Key || original[0].Attempt != prerequisite.Attempt ||
		original[0].Repository != "example/producer" || original[0].Revision != apitest.TaskWorkflowHead {
		t.Fatalf("saved dependency inputs = %+v, want %s/%s at example/producer %s", original, producer.Issue.Key, prerequisite.Attempt, apitest.TaskWorkflowHead)
	}
}

// R29: a child's task can need its sibling's task in another repository. The consumer d, in
// example/first, waits for b's report alone, not for the sibling's unfinished task e or its
// close, and starts on b's reported revision in example/second, which no pull request merges.
func TestSiblingChildTaskNeedStartsOnTheOtherRepositorysRevision(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	parent := tour.Issue(t)
	producer := testserver.NewDependencyPlanIssue(t, tour, "b", "e")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "d")
	for _, child := range []testserver.DependencyPlanIssue{producer, consumer} {
		apitest.WantStatus(t, "attach the child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"parent": parent.Key}), http.StatusOK)
	}
	b, d := apitest.GraphTask("b"), apitest.GraphTask("d", producer.Need("b"))
	b["repository"], d["repository"] = "example/second", "example/first"
	apitest.WantStatus(t, "select the producing sibling", tour.Serve(producer.Selection(t, uuid.NewString(), 2, b, apitest.GraphTask("e"))), http.StatusOK)
	apitest.WantStatus(t, "select the consuming sibling", tour.Serve(consumer.Selection(t, uuid.NewString(), 2, d)), http.StatusOK)
	team := uuid.NewString()
	take := func(rig testserver.DependencyPlanIssue, task string, want int) string {
		t.Helper()
		body := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))
		if slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).TaskWorkflow, task); len(slot.DependencyInputs) != 0 {
			body["dependency_inputs"] = slot.DependencyInputs
		}
		taken := apitest.WantStatus(t, "take "+task, rig.Call(t, http.MethodPost, "/tasks/"+testserver.SelectedDependencyTaskPath(t, rig, task)+"/take",
			rig.Daemon, body), want)
		if want != http.StatusOK {
			return ""
		}
		return apitest.DecodeBody[apitest.TaskTakeResult](t, taken).Attempt
	}
	take(consumer, "d", http.StatusConflict)
	source := take(producer, "b", http.StatusOK)
	worker := producer.Worker(t, "session-sibling-source")
	binding := producer.Confirm(t, source, team, worker)
	apitest.WantStatus(t, "report b's change with no pull request", producer.Submit(t, source, binding, worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	started := take(consumer, "d", http.StatusOK)
	consumerWorker := consumer.Worker(t, "session-sibling-consumer")
	apitest.WantStatus(t, "start d", consumer.Call(t, http.MethodPut, "/runs/"+started+"/launches/1", consumer.Daemon, map[string]any{
		"team_run": team, "session": consumerWorker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": consumer.LaunchRevision(t, started),
	}), http.StatusOK)
	var inputs []workflowstore.TaskDependencyResult
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select task->'dependency_inputs' from workflow_task_attempts where issue_key = $1 and id = $2::uuid
	`, consumer.Issue.Key, started).Scan(&inputs); err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 1 || inputs[0].Issue != producer.Issue.Key || inputs[0].Attempt != source ||
		inputs[0].Repository != "example/second" || inputs[0].Revision != apitest.TaskWorkflowHead {
		t.Fatalf("d started on inputs %+v, want %s's attempt %s at example/second %s", inputs, producer.Issue.Key, source, apitest.TaskWorkflowHead)
	}
}

func TestDelegatedPlanTaskUsesExistingChild(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	child := testserver.NewDependencyPlanIssue(t, tour, "work")
	parent := tour.Issue(t)
	doc := testserver.CreateIssueDocument(t, tour.Handler, parent.Key, "plan.md", ":::plan_task{#delegate issue=\"dispatch://"+child.Issue.Key+
		"\"}\nDelegate to the existing child.\n:::\n\n:::plan_task{#work}\nIndependent work.\n:::\n\n"+
		":::plan_task{#wait}\nNeeds the child result.\n:::\n")
	rig := testserver.DependencyPlanIssue{TaskWorkflowRig: testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: parent.Key, Document: doc.ID},
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parent.Key), nil).As}, Plan: uuid.NewString()}
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	tasks := []map[string]any{delegate, apitest.GraphTask("work"), apitest.GraphTask("wait", "delegate")}
	apitest.AssertPlanDependencyRefusal(t, tour.Serve(rig.Selection(t, rig.Plan, 1, tasks...)), child.Issue.Key)
	apitest.WantStatus(t, "attach the existing child with its original issue key",
		child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"parent": parent.Key}), http.StatusOK)
	mismatch := apitest.GraphTask("delegate")
	mismatch["child_issue"] = parent.Key
	apitest.AssertPlanDependencyRefusal(t, tour.Serve(rig.Selection(t, rig.Plan, 1, mismatch, tasks[1], tasks[2])), "child_issue")
	apitest.WantStatus(t, "select the documented child binding", tour.Serve(rig.Selection(t, rig.Plan, 1, tasks...)), http.StatusOK)
	current := testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig)
	if len(current.Plan.Tasks) != 3 || current.Plan.Tasks[0].ID != "delegate" || current.Plan.Tasks[0].ChildIssue != child.Issue.Key {
		t.Fatalf("selected plan does not show the original child: %+v", current.Plan)
	}
	ready := make(map[string]bool)
	for _, slot := range current.Tasks {
		ready[slot.ID] = slot.Ready
	}
	if len(ready) != 3 || ready["delegate"] || ready["wait"] || !ready["work"] {
		t.Fatalf("readiness with the original child open = %v; want only independent work ready", ready)
	}
}

func TestAnArchitectWithoutIssueCreateBindsOnlyAnExistingChild(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	api.ServerDepsForTest(tour.Served).IssueCreateScope = true
	child := testserver.NewDependencyPlanIssue(t, tour, "work")
	parentIssue := tour.Issue(t)
	project := core.LegionProjectOfForTest(parentIssue.Key)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue, Daemon: testserver.OutageByItsDaemon(t, tour, project, nil).As}
	testserver.SetDefaultRepository(t, tour.Handler, project, "acme/source")
	parent.SetPlan(t, apitest.GraphTask("work"))
	apitest.WantStatus(t, "a person attaches the existing child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	childTeam := uuid.NewString()
	childAttempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the child's own work", child.Call(t, http.MethodPost,
		"/tasks/"+testserver.SelectedDependencyTaskPath(t, child, "work")+"/take", child.Daemon,
		apitest.TakeTaskBody(childTeam, uuid.NewString(), child.Revision(t, "work"))), http.StatusOK)).Attempt
	child.Confirm(t, childAttempt, childTeam, child.Worker(t, "session-child-worker"))

	holder, holding := testserver.ActiveTaskTeam(t, tour)
	apitest.WantStatus(t, "the holding team takes the parent's plan", parent.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
		apitest.OutsideTaskTakeBody(holder.Issue.Key, holding, testserver.ReadDependencyWorkflow(t, parent).PlanCustody.ReadinessRevision,
			"acme/source", "planner")), http.StatusOK)
	architect := holder.Worker(t, "session-architect")
	counts := apitest.IssueCreateRowCounts(t, tour.Database)
	testserver.RequireIssueCreateRefused(t, tour.Database, tour.Send(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{
		RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/issues"},
	}), testserver.TourRequest{As: architect, Body: map[string]any{"project": project, "title": "A child the architect files", "parent": parentIssue.Key}}, ""), counts)

	selectPlan := func(tasks ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return parent.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), architect, map[string]any{"source": "default", "generation": 2, "tasks": tasks})
	}
	type footprint struct{ issues, attempts, launches int }
	measure := func() footprint {
		t.Helper()
		var f footprint
		if err := tour.Database.Pool.QueryRow(t.Context(), `select (select count(*) from issues),
			(select count(*) from workflow_task_attempts), (select count(*) from workflow_run_launches)`).Scan(&f.issues, &f.attempts, &f.launches); err != nil {
			t.Fatal(err)
		}
		return f
	}
	before, selected, childBefore := measure(), testserver.ReadDependencyWorkflow(t, parent), testserver.ReadDependencyWorkflow(t, child.TaskWorkflowRig)
	wait := apitest.GraphTask("wait", "delegate")
	check := apitest.GraphTester("check", "wait")
	unfiled := project + "-9999"
	newChild := apitest.GraphTask("delegate")
	newChild["child_issue"] = unfiled
	apitest.AssertPlanDependencyRefusal(t, selectPlan(newChild, wait, check), unfiled)
	if kept := testserver.ReadDependencyWorkflow(t, parent); kept.Plan == nil || kept.Plan.ID != selected.Plan.ID ||
		len(kept.Plan.Tasks) != 1 || kept.Plan.Tasks[0].ID != "work" {
		t.Fatalf("the refused new-child selection changed the selected plan from %+v to %+v", selected.Plan, kept.Plan)
	}
	if after := measure(); after != before || !maps.Equal(apitest.IssueCreateRowCounts(t, tour.Database), counts) {
		t.Fatalf("the refused new-child selection wrote %+v over %+v", after, before)
	}

	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	apitest.WantStatus(t, "the same architect binds the existing child", selectPlan(delegate, wait, check), http.StatusOK)
	bound := testserver.ReadDependencyWorkflow(t, parent)
	if bound.Plan == nil || len(bound.Plan.Tasks) != 3 || bound.Plan.Tasks[0].ChildIssue != child.Issue.Key {
		t.Fatalf("the selected plan does not bind the original child %s: %+v", child.Issue.Key, bound.Plan)
	}
	if slot := apitest.TaskSlotIn(t, *bound.TaskWorkflow, "delegate"); slot.Child == nil || slot.Child.Issue != child.Issue.Key || slot.Attempt != "" {
		t.Fatalf("the delegating task is not the original child's, or holds a grant: %+v", slot)
	}
	childAfter := testserver.ReadDependencyWorkflow(t, child.TaskWorkflowRig)
	work, kept := apitest.TaskSlotIn(t, *childBefore.TaskWorkflow, "work"), apitest.TaskSlotIn(t, *childAfter.TaskWorkflow, "work")
	if kept.Key != work.Key || kept.Attempt != childAttempt || len(childAfter.Attempts) != len(childBefore.Attempts) {
		t.Fatalf("binding changed the child's work from %+v to %+v", work, kept)
	}
	rows, want := apitest.IssueCreateRowCounts(t, tour.Database), maps.Clone(counts)
	delete(rows, "events")
	delete(want, "events")
	if after := measure(); after != before || !maps.Equal(rows, want) {
		t.Fatalf("binding the existing child wrote %+v over %+v, issue rows %v over %v", after, before, rows, want)
	}
}

func TestPlanDependencyRequiresCurrentVerifiedClose(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	child := testserver.NewDependencyPlanIssue(t, tour, "work")
	blocked := testserver.NewDependencyPlanIssue(t, tour, "work")
	parentIssue := tour.Issue(t)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parentIssue.Key), nil).As}
	contract := testserver.NewTourContract(t)
	issuePatch, workflowRead := tour.RequireMounted(t, http.MethodPatch, "/issues/{key}"), tour.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow")
	patch := func(what string, rig testserver.DependencyPlanIssue, change any) {
		t.Helper()
		contract.Hold(t, issuePatch, apitest.WantStatus(t, what, rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), change), http.StatusOK))
	}
	patch("attach the existing child", child, map[string]string{"parent": parentIssue.Key})
	patch("save an actual issue-level blocker", blocked, map[string]any{"blocked_by": []string{child.Issue.Key}})
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("wait", "delegate"), apitest.GraphTask("independent"))
	check := func(ready bool) string {
		t.Helper()
		var evidence string
		for _, test := range []struct {
			rig  testserver.TaskWorkflowRig
			task string
		}{{parent, "wait"}, {blocked.TaskWorkflowRig, "work"}} {
			read := apitest.WantStatus(t, "read current task dependency evidence",
				test.rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
			contract.Hold(t, workflowRead, read)
			current := apitest.DecodeBody[legion.IssueWorkflowReadForTest](t, read)
			var found bool
			for _, slot := range current.Tasks {
				if slot.ID != test.task {
					continue
				}
				found = true
				if !ready {
					if slot.Ready || len(slot.DependencyInputs) != 0 {
						t.Fatalf("%s/%s started to rely on an unverified close: %+v", test.rig.Issue.Key, test.task, slot)
					}
				} else if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != child.Issue.Key ||
					slot.DependencyInputs[0].Evidence == "" {
					t.Fatalf("%s/%s = %+v, want evidence of its original verified close on %s", test.rig.Issue.Key, test.task, slot, child.Issue.Key)
				} else if evidence != "" && evidence != slot.DependencyInputs[0].Evidence {
					t.Fatalf("the two waiters read different close evidence: %s and %s", evidence, slot.DependencyInputs[0].Evidence)
				} else {
					evidence = slot.DependencyInputs[0].Evidence
				}
			}
			if !found {
				t.Fatalf("task %s absent from %s", test.task, test.rig.Issue.Key)
			}
		}
		return evidence
	}
	check(false)
	patch("close administratively", child, map[string]string{"status": "done"})
	check(false)
	t.Log("The reader control supplies close dispositions on Dispatch's recorded close event.")
	mark := func(disposition string, requestID *string) {
		t.Helper()
		_, err := tour.Database.Pool.Exec(t.Context(), `
			update events set payload = payload || jsonb_build_object(
				'close', jsonb_build_object('disposition', $2::text, 'request_id', $3::text, 'actor', actor))
			where id = (
				select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1
			)`, child.Issue.Key, disposition, requestID)
		if err != nil {
			t.Fatal(err)
		}
	}
	mark("ordinary", nil)
	check(false)
	mark("verified", nil)
	check(false)
	mark("verified", new(uuid.NewString()))
	old := check(true)
	replay := func(evidence string) {
		t.Helper()
		ctx := t.Context()
		tx, err := tour.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		replayed, err := api.ServerDepsForTest(tour.Served).Events.Append(ctx, tx, core.OwnerEventForTest(core.IssueOwnerForTest(child.Issue.Key),
			"issue.closed", model.Actor{Kind: "system", ID: "verified-close"}, model.IssueEventPayload{}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `update events set payload = (select payload from events where id = $1::text::bigint) where id = $2`,
			evidence, replayed.ID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	replay(old)
	if got := check(true); got != old {
		t.Fatalf("a matching replay changed the close evidence from %s to %s", old, got)
	}
	patch("reopen the original child", child, map[string]string{"status": "todo"})
	check(false)
	patch("close the original child again", child, map[string]string{"status": "done"})
	replay(old)
	check(false)
	patch("reopen after the ordinary close", child, map[string]string{"status": "todo"})
	patch("close the original child a third time", child, map[string]string{"status": "done"})
	mark("verified", new(uuid.NewString()))
	current := check(true)
	replay(old)
	if got := check(true); got != current || got == old {
		t.Fatalf("an old replay changed the current close evidence %s to %s", current, got)
	}
}

// protectedMergeWaiters is a producer issue whose selected plan has two tasks, first and second,
// that each merge separately into protectedDeliveryRepo, whose default branch the merge window
// read as main, and two waiters on the producer's whole delivery: whole holds the producer in
// blocked_by and is queued for Legion admission, and the one task of qualified needs
// dispatch://<producer>. The cutover from the done-only blocker rule is on from the start, so
// whole's admission is judged by the planned-merge rule (store.IssueBlockerDecisionJoin) at every
// read, and each hold can fail for the evidence it names. newMergeWaiters with no branch builds the
// same issues before any read has recorded the default branch of protectedDeliveryRepo.
type protectedMergeWaiters struct {
	tour      *testserver.RouteTour
	producer  testserver.DependencyPlanIssue
	whole     testserver.DependencyPlanIssue
	qualified testserver.DependencyPlanIssue
	team      string
	repo      string
	worker    testserver.TourCaller
}

func newProtectedMergeWaiters(t *testing.T, tour *testserver.RouteTour) protectedMergeWaiters {
	t.Helper()
	return newMergeWaiters(t, tour, "main")
}

// newMergeWaiters builds protectedMergeWaiters whose merge window read windowBranch as the
// default branch of protectedDeliveryRepo. With windowBranch empty, neither the merge window nor a
// default-branch read holds a row for the repository.
func newMergeWaiters(t *testing.T, tour *testserver.RouteTour, windowBranch string) protectedMergeWaiters {
	t.Helper()
	w := newMergingProducer(t, tour, windowBranch, "first", "second")
	w.producer.ServeTaskPullIdentity(apitest.ProtectedDeliveryRepo, 71)
	w.whole = testserver.NewDependencyPlanIssue(t, tour, "work")
	w.qualified = testserver.NewDependencyPlanIssue(t, tour, "work")
	first, second := apitest.GraphTask("first"), apitest.GraphTask("second")
	first["merges"], second["merges"] = true, true
	apitest.WantStatus(t, "select two separately merging tasks", tour.Serve(w.producer.Selection(t, uuid.NewString(), 2, first, second)), http.StatusOK)
	apitest.WantStatus(t, "hold the other issue on whole delivery", w.whole.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string][]string{"blocked_by": {w.producer.Issue.Key}}), http.StatusOK)
	apitest.WantStatus(t, "queue the whole-issue waiter for Legion admission", w.whole.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"status": "todo", "labels": []string{"legion"}}), http.StatusOK)
	apitest.WantStatus(t, "hold a task on the original issue's whole delivery", tour.Serve(w.qualified.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", "dispatch://"+w.producer.Issue.Key))), http.StatusOK)
	return w
}

// newMergingProducer is the producer of protectedMergeWaiters alone, with the given task blocks
// and no waiter: its pull request #70 can bind to a task, and the merge window read windowBranch
// as the default branch of protectedDeliveryRepo.
func newMergingProducer(t *testing.T, tour *testserver.RouteTour, windowBranch string, tasks ...string) protectedMergeWaiters {
	t.Helper()
	apitest.UseQualifiedPlanWriter(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	apitest.EnablePlannedBlockerDelivery(t, tour.Database)
	w := protectedMergeWaiters{tour: tour, team: uuid.NewString(), repo: apitest.ProtectedDeliveryRepo}
	w.producer = testserver.NewDependencyPlanIssue(t, tour, tasks...)
	w.producer.ServeTaskPullIdentity(apitest.ProtectedDeliveryRepo, 70)
	testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(w.producer.Issue.Key), apitest.ProtectedDeliveryRepo)
	if windowBranch != "" {
		if _, err := tour.Database.Pool.Exec(t.Context(), `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, $2, $3, '{}', now())`, apitest.ProtectedDeliveryRepo, windowBranch, strings.Repeat("b", 40)); err != nil {
			t.Fatal(err)
		}
	}
	w.worker = w.producer.Worker(t, "session-qualified-merges")
	return w
}

// report opens the producer's pull request number at head against main, and task reports it as
// its result, which binds the pull request to the task's slot.
func (w protectedMergeWaiters) report(t *testing.T, task string, number int, head string) {
	t.Helper()
	w.Record(t, number, head, "main", "")
	key := testserver.SelectedDependencyTaskPath(t, w.producer, task)
	attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task, w.producer.Call(t, http.MethodPost,
		"/tasks/"+key+"/take", w.producer.Daemon, apitest.TakeTaskBody(w.team, uuid.NewString(), w.producer.Revision(t, task))), http.StatusOK))
	binding := w.producer.Confirm(t, attempt.Attempt, w.team, w.worker)
	apitest.WantStatus(t, "report exact pull request for "+task, w.producer.Submit(t, attempt.Attempt, binding, w.worker,
		report.Facts{Summary: "Finished the source task", Commit: head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: w.repo, Number: number}}), http.StatusOK)
}

// record stores the producer's attributed pull request number at head, merged into base at merge
// unless merge is empty, and appends no event: a merge it stores has no Dispatch outcome until
// finalize records one.
func (w protectedMergeWaiters) Record(t *testing.T, number int, head, base, merge string) {
	t.Helper()
	w.WriteHead(t, false, true, number, head, base, merge)
}

// land stores the producer's pull request number at head, merged into base at merge, through the
// head write delivery runs with Dispatch's events broker. That write appends the
// pull_request.finalized outcome Dispatch owes the merge, protected exactly when base is the
// default branch, and withholds it while attributed is false.
func (w protectedMergeWaiters) land(t *testing.T, number int, head, base, merge string, attributed bool) {
	t.Helper()
	w.WriteHead(t, true, attributed, number, head, base, merge)
}

func (w protectedMergeWaiters) WriteHead(t *testing.T, judged, attributed bool, number int, head, base, merge string) {
	t.Helper()
	w.writeHeadOf(t, w.producer.Issue.Key, "legion/work", judged, attributed, number, head, base, merge)
}

func (w protectedMergeWaiters) writeContaining(t *testing.T, containing, head, merge string, judged bool) {
	t.Helper()
	w.writeHeadOf(t, containing, "legion/containing", judged, true, 72, head, "main", merge)
}

func (w protectedMergeWaiters) writeHeadOf(t *testing.T, issue, ref string, judged, attributed bool, number int, head, base, merge string) {
	t.Helper()
	now := time.Now().UTC()
	pull := delivery.PullRequestHead{
		Repo: w.repo, Number: number, HeadSHA: head, HeadRef: ref, BaseRef: base,
		State: "open", IssueKey: &issue, AttributionComplete: attributed, AttributionSource: "title",
		VerifiedHeadRepository: w.repo,
		EventAt:                &now, CheckedAt: &now,
	}
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &now
	}
	broker := api.ServerDepsForTest(w.tour.Served).Events
	if !judged {
		broker = nil
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), w.tour.Database.Pool, broker, apitest.WithTestPullIDs(pull)); err != nil {
		t.Fatal(err)
	}
}

// finalize appends, on issue, the pull_request.finalized outcome Dispatch records for a merged
// head, and answers the event's id.
func (w protectedMergeWaiters) finalize(t *testing.T, issue string, number int, head, base, merge string, protected bool) string {
	t.Helper()
	tx, err := w.tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := api.ServerDepsForTest(w.tour.Served).Events.Append(t.Context(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(issue),
		"pull_request.finalized", model.Actor{Kind: "system", ID: "fixture-delivery"}, model.PullRequestFinalizedEventPayload{
			Repository: apitest.ProtectedDeliveryRepo, Number: number, Head: head, Base: base,
			Merge: merge, State: "merged", Protected: protected,
		}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(event.ID, 10)
}

// outcome answers the newest pull_request.finalized outcome Dispatch recorded on the producer for
// its pull request number: the event's id, empty when there is none, and whether it judged the
// merge protected.
func (w protectedMergeWaiters) outcome(t *testing.T, number int) (id string, protected bool) {
	t.Helper()
	if err := w.tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce((array_agg(id::text order by seq desc))[1], ''),
		       coalesce((array_agg((payload->>'protected')::boolean order by seq desc))[1], false)
		from events
		where issue_key = $1 and type = 'pull_request.finalized'
		  and payload @> jsonb_build_object('number', $2::int)`, w.producer.Issue.Key, number).Scan(&id, &protected); err != nil {
		t.Fatal(err)
	}
	return id, protected
}

func (w protectedMergeWaiters) requireOutcome(t *testing.T, number int, protected bool) string {
	t.Helper()
	id, judged := w.outcome(t, number)
	if id == "" || judged != protected {
		t.Fatalf("the outcome of %s#%d is event %q protected=%t, want an event protected=%t",
			apitest.ProtectedDeliveryRepo, number, id, judged, protected)
	}
	return id
}

// rankRevision reads the delivery-rank revision of whole's project. A wake of the rank's inputs
// (delivery_rank_queue_inputs, migration 20261227025657) on the producer advances it at commit.
func (w protectedMergeWaiters) rankRevision(t *testing.T) int64 {
	t.Helper()
	var revision int64
	if err := w.tour.Database.Pool.QueryRow(t.Context(), `select `+
		store.ProjectRankRevisionOf("(select project_key from issues where key = $1)"), w.whole.Issue.Key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

// eligibilityNotices counts the eligibility notices Dispatch recorded for whole after event id
// after.
func (w protectedMergeWaiters) eligibilityNotices(t *testing.T, after int64) int {
	t.Helper()
	var count int
	if err := w.tour.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events where issue_key = $1 and type = $2 and id > $3`,
		w.whole.Issue.Key, model.IssueEligibilityChangedEventType, after).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// check reads the one waiting task of rig, work. It is ready exactly when revisions are given,
// and its dependency evidence is then the producer's protected merges at those revisions, in plan
// order. For whole, Legion admission agrees: eligible with no blocker, or ineligible with the
// producer among its blockers.
func (w protectedMergeWaiters) Check(t *testing.T, rig testserver.DependencyPlanIssue, revisions ...string) {
	t.Helper()
	current := testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig)
	if len(current.Tasks) != 1 || current.Tasks[0].ID != "work" {
		t.Fatalf("the intended waiting slot was absent from %s: %+v", rig.Issue.Key, current.Tasks)
	}
	if rig.Issue.Key == w.whole.Issue.Key {
		ready := len(revisions) != 0
		if current.Admission.Eligible != ready {
			t.Fatalf("%s admission = %+v after source revisions %v, want eligible=%t", rig.Issue.Key, current.Admission, revisions, ready)
		}
		if !ready && !slices.Contains(current.Admission.BlockedBy, w.producer.Issue.Key) || ready && len(current.Admission.BlockedBy) != 0 {
			t.Fatalf("%s admission blockers = %v after source revisions %v", rig.Issue.Key, current.Admission.BlockedBy, revisions)
		}
	}
	slot := current.Tasks[0]
	if slot.Ready != (len(revisions) != 0) || len(slot.DependencyInputs) != len(revisions) {
		t.Fatalf("%s readiness/evidence = %+v, want revisions %v", rig.Issue.Key, slot, revisions)
	}
	for i, revision := range revisions {
		proof := slot.DependencyInputs[i]
		if proof.Issue != w.producer.Issue.Key || proof.Repository != apitest.ProtectedDeliveryRepo || proof.Revision != revision {
			t.Fatalf("%s protected evidence %d = %+v, want %s %s %s", rig.Issue.Key, i, proof, w.producer.Issue.Key, apitest.ProtectedDeliveryRepo, revision)
		}
	}
}

// requireWaiting checks that neither waiter can start.
func (w protectedMergeWaiters) requireWaiting(t *testing.T) {
	t.Helper()
	w.Check(t, w.whole)
	w.Check(t, w.qualified)
}

// requireReleased checks that both waiters can start on the producer's protected merges at
// revisions, the merge at each place proved by the outcome event at the same place of outcomes,
// while the producer is still open.
func (w protectedMergeWaiters) requireReleased(t *testing.T, revisions, outcomes []string) {
	t.Helper()
	if len(outcomes) != len(revisions) {
		t.Fatalf("%d outcomes for %d revisions", len(outcomes), len(revisions))
	}
	for _, waiter := range []testserver.DependencyPlanIssue{w.whole, w.qualified} {
		w.Check(t, waiter, revisions...)
		inputs := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig).Tasks[0].DependencyInputs
		for i, outcome := range outcomes {
			if inputs[i].Evidence != outcome {
				t.Fatalf("%s used evidence %+v, want the finalization events %v", waiter.Issue.Key, inputs, outcomes)
			}
		}
	}
	if current := testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig); !current.Open {
		t.Fatal("the producer was closed before the whole-issue blocker released")
	}
}

// R40: the whole-issue waiters start only once Dispatch has recorded a protected outcome for both
// planned merges, and then at once, with the producer open. The first task merges before the
// second opens its pull request, so a rule that ends the wait at the first merge while no other
// pull request is open (the blocker rule of INFRA-6366) starts them early and fails here. Between
// the two outcomes, each of these holds both waiters: a merge that has no outcome yet, an
// unprotected merge into an intermediate base by a pull request bound to no task, and a protected
// outcome recorded on another issue. The sibling needs only the first task, so the first merge
// starts it.
func TestPlanDependencyWaitsForEachProtectedMerge(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	producer, whole := w.producer, w.whole
	sibling := testserver.NewDependencyPlanIssue(t, tour, "work")
	apitest.WantStatus(t, "select the sibling's named prerequisite", tour.Serve(sibling.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", producer.Need("first")))), http.StatusOK)
	secondHead := strings.Repeat("d", 40)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	w.report(t, "first", 70, apitest.TaskWorkflowHead)
	w.Check(t, sibling)
	w.requireWaiting(t)
	w.Record(t, 70, apitest.TaskWorkflowHead, "main", firstMerge)
	w.Check(t, sibling, firstMerge)
	w.requireWaiting(t)
	firstEvidence := w.finalize(t, producer.Issue.Key, 70, apitest.TaskWorkflowHead, "main", firstMerge, true)
	w.requireWaiting(t)
	w.report(t, "second", 71, secondHead)
	w.Check(t, sibling, firstMerge)
	w.requireWaiting(t)
	intermediate := strings.Repeat("f", 40)
	w.Record(t, 72, secondHead, "intermediate", intermediate)
	w.finalize(t, producer.Issue.Key, 72, secondHead, "intermediate", intermediate, false)
	w.requireWaiting(t)
	w.Record(t, 71, secondHead, "main", secondMerge)
	w.Check(t, sibling, firstMerge)
	w.requireWaiting(t)
	w.finalize(t, sibling.Issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireWaiting(t)
	secondEvidence := w.finalize(t, producer.Issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{firstEvidence, secondEvidence})
	apitest.DisablePlannedBlockerDelivery(t, tour.Database)
	testserver.RequireListedEligibility(t, tour.Handler, "before cutover, delivery without done holds admission", whole.Issue.Key, false, []string{producer.Issue.Key})
	apitest.EnablePlannedBlockerDelivery(t, tour.Database)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{firstEvidence, secondEvidence})
}

// R7: in one plan, the implementer that needs the merging task m starts only on m's protected
// delivery, once, while its twin that needs a, which merges nothing, starts on a's reported
// revision while m's pull request is still open. A replay of m's merge starts nothing again. The
// twins differ only in their needs, and swapping the needs swaps which twin waits.
func TestPlanTwinsStartOnTheReportedRevisionOrOnTheProtectedDelivery(t *testing.T) {
	for _, swapped := range []bool{false, true} {
		name := "x needs a, y needs m"
		if swapped {
			name = "x needs m, y needs a"
		}
		t.Run(name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			w := newMergingProducer(t, tour, "main", "a", "m", "x", "y")
			onA, onM := "x", "y"
			if swapped {
				onA, onM = "y", "x"
			}
			needs := map[string]string{onA: "a", onM: "m"}
			m := apitest.GraphTask("m")
			m["merges"] = true
			apitest.WantStatus(t, "select the twins", tour.Serve(w.producer.Selection(t, uuid.NewString(), 2,
				apitest.GraphTask("a"), m, apitest.GraphTask("x", needs["x"]), apitest.GraphTask("y", needs["y"]))), http.StatusOK)
			take := func(task string, want int) string {
				t.Helper()
				key := testserver.SelectedDependencyTaskPath(t, w.producer, task)
				taken := apitest.WantStatus(t, "take "+task, w.producer.Call(t, http.MethodPost, "/tasks/"+key+"/take", w.producer.Daemon,
					apitest.TakeTaskBody(w.team, uuid.NewString(), w.producer.Revision(t, task))), want)
				if want != http.StatusOK {
					return ""
				}
				return apitest.DecodeBody[apitest.TaskTakeResult](t, taken).Attempt
			}
			ready := func() map[string]bool {
				t.Helper()
				ready := make(map[string]bool)
				for _, slot := range testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig).Tasks {
					ready[slot.ID] = slot.Ready
				}
				return ready
			}
			startedOn := func(twin, input string) workflowstore.TaskAttempt {
				t.Helper()
				current := *testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig).TaskWorkflow
				started := apitest.TaskAttemptIn(t, current, apitest.TaskSlotIn(t, current, twin).Attempt)
				used := apitest.TaskAttemptIn(t, current, apitest.TaskSlotIn(t, current, input).Attempt)
				if !slices.Equal(started.Inputs, []workflowstore.AttemptInput{{Attempt: used.ID}}) {
					t.Fatalf("%s started on inputs %+v, want %s's attempt %s", twin, started.Inputs, input, used.ID)
				}
				return used
			}
			aHead, mHead, mMerge := apitest.DeliveryHeadSHA(60), apitest.DeliveryHeadSHA(70), strings.Repeat("c", 40)
			attempt := take("a", http.StatusOK)
			binding := w.producer.Confirm(t, attempt, w.team, w.worker)
			apitest.WantStatus(t, "report a's change", w.producer.Submit(t, attempt, binding, w.worker,
				report.Facts{Summary: "Made the change", Commit: aHead, Body: "{}"}), http.StatusOK)
			w.report(t, "m", 70, mHead)
			if got := ready(); !got[onA] || got[onM] {
				t.Fatalf("readiness with a reported and m's pull request open = %v, want only %s", got, onA)
			}
			take(onA, http.StatusOK)
			if used := startedOn(onA, "a"); used.Report == nil || used.Report.Commit != aHead || used.Delivered {
				t.Fatalf("%s started on %+v, want a's reported revision %s", onA, used, aHead)
			}
			take(onM, http.StatusConflict)
			intermediate := strings.Repeat("e", 40)
			w.land(t, 70, mHead, "intermediate", intermediate, true)
			w.requireOutcome(t, 70, false)
			if got := ready(); got[onM] {
				t.Fatalf("intermediate delivery released %s: %v", onM, got)
			}
			take(onM, http.StatusConflict)
			oldReadiness := w.producer.Revision(t, onM)
			w.Record(t, 70, mHead, "main", "")
			w.land(t, 70, mHead, "main", mMerge, true)
			w.requireOutcome(t, 70, true)
			if got := ready(); !got[onM] {
				t.Fatalf("readiness after m's protected merge = %v, want %s ready", got, onM)
			}
			taken := take(onM, http.StatusOK)
			currentReadiness := w.producer.Revision(t, onM)
			if oldReadiness <= 0 || oldReadiness == currentReadiness {
				t.Fatalf("protected delivery did not advance readiness for %s: before %d, after %d", onM, oldReadiness, currentReadiness)
			}
			worker := w.producer.Worker(t, "session-protected-dependent")
			confirmation := report.Binding{TeamRun: w.team, BindingID: uuid.NewString(), Session: worker.Token, AgentKey: worker.Token,
				Repository: apitest.ProtectedDeliveryRepo, Revision: mMerge, ReadinessRevision: oldReadiness}
			confirm := func(want int) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.WantStatus(t, "confirm the dependent's first launch", w.producer.Call(t, http.MethodPut,
					"/runs/"+taken+"/launches/1"+apitest.DurableReportBind, w.producer.Daemon, confirmation), want)
			}
			confirm(http.StatusConflict)
			confirmation.ReadinessRevision = currentReadiness
			if launched := apitest.DecodeBody[report.Confirmation](t, confirm(http.StatusOK)); launched.Placement == nil || launched.Placement.Revision != mMerge {
				t.Fatalf("%s launch = %+v, want the accepted protected revision %s", onM, launched.Placement, mMerge)
			}
			if used := startedOn(onM, "m"); !used.Delivered {
				t.Fatalf("%s started on %+v, want m's protected delivery", onM, used)
			}
			w.land(t, 70, mHead, "main", mMerge, true)
			take(onM, http.StatusConflict)
			if current := *testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig).TaskWorkflow; apitest.TaskSlotIn(t, current, onM).Attempt != taken {
				t.Fatalf("the replayed merge moved %s off its one start %s: %+v", onM, taken, apitest.TaskSlotIn(t, current, onM))
			}
		})
	}
}

func TestPlanDependencyUsesTheContainingIssuesProtectedFinalization(t *testing.T) {
	planDependencyUsesContainingFinalization(t, testserver.NewRouteTour(t), false)
}

func TestExplicitMergeUpgradeKeepsContainingPullGrant(t *testing.T) {
	database := storetest.OpenBeforeExplicitMergeUpgrade(t)
	planDependencyUsesContainingFinalization(t, testserver.NewRouteTourOnStore(t, database), true)
}

func planDependencyUsesContainingFinalization(t *testing.T, tour *testserver.RouteTour, upgrade bool) {
	t.Helper()
	w := newProtectedMergeWaiters(t, tour)
	named := testserver.NewDependencyPlanIssue(t, tour, "work")
	namedPlanID := uuid.NewString()
	apitest.WantStatus(t, "select the named prerequisite", tour.Serve(named.Selection(t, namedPlanID, 2,
		apitest.GraphTask("work", w.producer.Need("first")))), http.StatusOK)
	containing := tour.Issue(t).Key
	firstHead, secondHead := apitest.DeliveryHeadSHA(70), apitest.DeliveryHeadSHA(71)
	joinedHead, joinedMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	secondEvidence := w.requireOutcome(t, 71, true)
	w.writeContaining(t, containing, joinedHead, "", false)
	w.land(t, 70, firstHead, "main", joinedHead, true)
	w.requireOutcome(t, 70, false)
	w.requireWaiting(t)

	w.writeContaining(t, containing, joinedHead, joinedMerge, false)
	w.finalize(t, w.producer.Issue.Key, 72, joinedHead, "main", joinedMerge, true)
	w.requireWaiting(t)
	w.Check(t, named)

	beforeFinalization, rank := apitest.LastEventID(t, tour.Database), w.rankRevision(t)
	w.writeContaining(t, containing, joinedHead, joinedMerge, true)
	w.Check(t, w.qualified, joinedMerge, secondMerge)
	var containingEvidence string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select id::text from events where issue_key = $1 and type = 'pull_request.finalized'
		  and payload @> jsonb_build_object('number', 72, 'merge', $2::text, 'protected', true)`,
		containing, joinedMerge).Scan(&containingEvidence); err != nil {
		t.Fatal(err)
	}
	w.Check(t, named, joinedMerge)
	if input := testserver.ReadDependencyWorkflow(t, named.TaskWorkflowRig).Tasks[0].DependencyInputs[0]; input.Evidence != containingEvidence {
		t.Fatalf("the named task used finalization %s, want the containing event %s", input.Evidence, containingEvidence)
	}
	inputs := testserver.ReadDependencyWorkflow(t, w.qualified.TaskWorkflowRig).Tasks[0].DependencyInputs
	if inputs[0].Evidence != containingEvidence || inputs[1].Evidence != secondEvidence {
		t.Fatalf("release inputs = %+v, want containing outcome %s and exact second outcome %s", inputs, containingEvidence, secondEvidence)
	}
	if upgrade {
		requireContainingGrantThroughExplicitUpgrade(t, tour, named, namedPlanID, w.producer.Issue.Key, containingEvidence)
	}
	t.Run("whole issue admission", func(t *testing.T) {
		w.requireReleased(t, []string{joinedMerge, secondMerge}, []string{containingEvidence, secondEvidence})
		if got := w.rankRevision(t); got <= rank {
			t.Errorf("the terminal finalization left %s's rank revision at %d, want above %d", w.whole.Issue.Key, got, rank)
		}
		if got := w.eligibilityNotices(t, beforeFinalization); got != 1 {
			t.Errorf("the terminal finalization posted %d eligibility notices on %s, want one", got, w.whole.Issue.Key)
		}
	})
	t.Run("containing issue visibility", func(t *testing.T) {
		reader := testserver.TourPerson("bob")
		readContaining := func(want int) {
			t.Helper()
			apitest.WantStatus(t, "read the containing issue", apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
				"/api/v2/issues/"+containing, nil, "bob"), want)
		}
		readWorkflow := func(caller testserver.TourCaller) legionkit.IssueWorkflowSnapshotForTest {
			t.Helper()
			snapshot := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the public waiter as a limited reader",
				w.qualified.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK))
			if len(snapshot.Tasks) != 1 || snapshot.Tasks[0].ID != "work" {
				t.Fatalf("the public workflow omitted its waiting task: %+v", snapshot.Tasks)
			}
			return snapshot
		}
		hasEvidence := func(inputs []workflowstore.TaskDependencyResult) bool {
			return slices.ContainsFunc(inputs, func(input workflowstore.TaskDependencyResult) bool {
				return input.Evidence == containingEvidence
			})
		}
		readContaining(http.StatusOK)
		if !hasEvidence(readWorkflow(reader).Tasks[0].DependencyInputs) {
			t.Fatal("the public containing event was absent before the privacy change")
		}
		task := testserver.SelectedDependencyTaskPath(t, w.qualified, "work")
		slot := readWorkflow(w.qualified.Daemon).Tasks[0]
		missingInputs := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		apitest.WantStatus(t, "the ready task still binds both finalization results", w.qualified.Call(t, http.MethodPost,
			"/tasks/"+task+"/take", w.qualified.Daemon, missingInputs), http.StatusConflict)
		take := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		take["dependency_inputs"] = slot.DependencyInputs
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the waiting task while the containing issue is public",
			w.qualified.Call(t, http.MethodPost, "/tasks/"+task+"/take", w.qualified.Daemon, take), http.StatusOK))
		storedInputs := func(snapshot legionkit.IssueWorkflowSnapshotForTest) []workflowstore.TaskDependencyResult {
			t.Helper()
			attempt := apitest.TaskAttemptIn(t, *snapshot.TaskWorkflow, grant.Attempt)
			return attempt.Definition.DependencyInputs
		}
		if !hasEvidence(storedInputs(readWorkflow(reader))) {
			t.Fatal("the stored attempt did not identify the containing event before the privacy change")
		}
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(containing))
		readContaining(http.StatusNotFound)
		apitest.WantStatus(t, "the producer remains readable", w.producer.Call(t, http.MethodGet, "", reader, nil), http.StatusOK)
		limited := readWorkflow(reader)
		if hasEvidence(limited.Tasks[0].DependencyInputs) {
			t.Errorf("the public slot disclosed protected finalization event %s on an unreadable issue", containingEvidence)
		}
		if hasEvidence(storedInputs(limited)) {
			t.Errorf("the public attempt disclosed protected finalization event %s on an unreadable issue", containingEvidence)
		}
		if !hasEvidence(storedInputs(readWorkflow(testserver.TourPerson("alice")))) {
			t.Fatal("the containing project's owner lost the retained delivery evidence")
		}
	})
}

func requireContainingGrantThroughExplicitUpgrade(t *testing.T, tour *testserver.RouteTour, waiter testserver.DependencyPlanIssue, planID, producerIssue, evidence string) {
	t.Helper()
	ctx := t.Context()
	view := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig)
	if len(view.Tasks) != 1 || len(view.Tasks[0].DependencyInputs) != 1 ||
		view.Tasks[0].DependencyInputs[0].Issue != producerIssue || view.Tasks[0].DependencyInputs[0].Evidence != evidence {
		t.Fatalf("the held task did not derive the existing containing pull: %+v", view.Tasks)
	}
	slot := view.Tasks[0]
	take := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
	take["dependency_inputs"] = slot.DependencyInputs
	path := "/tasks/" + testserver.SelectedDependencyTaskPath(t, waiter, "work") + "/take"
	readGrant := func() apitest.TaskTakeResult {
		t.Helper()
		return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take or replay the exact containing pull grant",
			waiter.Call(t, http.MethodPost, path, waiter.Daemon, take), http.StatusOK))
	}
	grant := readGrant()
	if grant.Attempt == "" {
		t.Fatal("the pre-upgrade request returned no attempt")
	}
	earlierWrite := `update workflow_nodes
		set attributes = jsonb_set(attributes, '{tasks,0,role}', '"tester"')
		where kind = 'plan' and id = $1`
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, earlierWrite, planID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier structural write did not reach the selected plan: %s (%v)", tag, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tour.Database.Migrate(ctx); err != nil {
		t.Fatalf("upgrade with the live qualified grant %s: %v", grant.Attempt, err)
	}
	var refusal *pgconn.PgError
	if _, err := tour.Database.Pool.Exec(ctx, earlierWrite, planID); !errors.As(err, &refusal) || refusal.Code != pgerrcode.CheckViolation ||
		refusal.Message != "this writer cannot replace the selected merge graph" {
		t.Fatalf("the migrated schema accepted or misclassified the earlier structural write: %v", err)
	}
	source := slot.DependencyInputs[0]
	var mergeSlot string
	if err := tour.Database.Pool.QueryRow(ctx, `select attributes #>> array['legacy_merge_waits', $2, $3]
		from workflow_nodes where kind = 'plan' and id = $1`, planID, slot.Key, producerIssue+"/"+source.TaskKey).Scan(&mergeSlot); err != nil ||
		mergeSlot != "generated/merger/2/"+source.TaskKey {
		t.Fatalf("the migrated graph did not keep the selected merge task of %s/%s: %q (%v)", producerIssue, source.TaskKey, mergeSlot, err)
	}
	after := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig)
	held := apitest.TaskAttemptIn(t, *after.TaskWorkflow, grant.Attempt)
	if !held.Current || !slices.Equal(held.Definition.DependencyInputs, slot.DependencyInputs) {
		t.Fatalf("upgrade changed the current grant's containing pull evidence: before %+v, after %+v", slot.DependencyInputs, held)
	}
	if replayed := readGrant(); replayed != grant {
		t.Fatalf("upgrade and replay changed grant %+v to %+v", grant, replayed)
	}
}

// A pull request whose head moved after its task's report delivers the task only with a recorded
// proof that the merged head holds the reported commit: a comparison of the two, or a carry of the
// report onto that head. Here it lands through a pull request of another issue, so no outcome of
// its own ends the wait first. A row that differs from the proof in one column proves nothing. The
// repository has capital letters in the stored report and the recorded heads, and none in the
// proofs.
//
//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestPlanDependencyNeedsProofThatAMovedHeadHoldsTheReport(t *testing.T) {
	const (
		comparison = `insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, accepted_attempt,
				accepted_report, repository_id, pull_number, pull_request_id, included)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			on conflict on constraint workflow_merge_inclusions_pkey do update set included = excluded.included`
		carry = `insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref,
				head_sha, joined_withdrawn, landed_sha, base_sha)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			on conflict on constraint workflow_task_carried_heads_pkey do update
			set joined_withdrawn = excluded.joined_withdrawn, landed_sha = excluded.landed_sha`
	)
	reported, secondHead := apitest.DeliveryHeadSHA(70), apitest.DeliveryHeadSHA(71)
	moved, base, joined, joinedMerge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	secondMerge, other := strings.Repeat("e", 40), strings.Repeat("9", 40)
	repositoryID, pullID := apitest.TestPullIDs(apitest.ProtectedDeliveryRepo, 70)
	for _, proof := range []struct {
		name, insert string
		rows         func(w protectedMergeWaiters, first, second workflowstore.TaskAttempt) (proves, differs []any)
	}{
		{"comparison", comparison, func(_ protectedMergeWaiters, first, second workflowstore.TaskAttempt) (proves, differs []any) {
			return []any{apitest.ProtectedDeliveryRepo, reported, moved, joinedMerge, first.ID, first.Report.ID, repositoryID, 70, pullID, true},
				[]any{"acme/gadgets", other, other, other, second.ID, second.Report.ID, repositoryID + 1, 71, pullID + 1, false}
		}},
		{"carry", carry, func(w protectedMergeWaiters, first, second workflowstore.TaskAttempt) (proves, differs []any) {
			return []any{w.producer.Issue.Key, first.Report.ID, apitest.ProtectedDeliveryRepo, 70, "main", moved, false, nil, base},
				[]any{w.whole.Issue.Key, second.Report.ID, "acme/gadgets", 71, "release", other, true}
		}},
		{"withdrawn carry that landed", carry, func(w protectedMergeWaiters, first, _ workflowstore.TaskAttempt) (proves, differs []any) {
			return []any{w.producer.Issue.Key, first.Report.ID, apitest.ProtectedDeliveryRepo, 70, "main", moved, true, joined, base},
				[]any{7: other}
		}},
	} {
		t.Run(proof.name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			w := newProtectedMergeWaiters(t, tour)
			w.repo = "Acme/Widgets"
			w.report(t, "first", 70, reported)
			w.report(t, "second", 71, secondHead)
			apitest.SeedExec(t, tour.Database, "store the reports' repository in the letter case an import keeps", `
				update workflow_run_reports set result_pull_request = jsonb_set(result_pull_request, '{repository}', to_jsonb($2::text))
				where issue_key = $1`, w.producer.Issue.Key, w.repo)
			w.land(t, 71, secondHead, "main", secondMerge, true)
			containing := tour.Issue(t).Key
			w.writeContaining(t, containing, joined, "", false)
			w.land(t, 70, moved, "main", joined, true)
			w.writeContaining(t, containing, joined, joinedMerge, true)
			current := *testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig).TaskWorkflow
			attempt := func(task string) workflowstore.TaskAttempt {
				return apitest.TaskAttemptIn(t, current, apitest.TaskSlotIn(t, current, task).Attempt)
			}
			proves, differs := proof.rows(w, attempt("first"), attempt("second"))
			for column, value := range differs {
				if value != nil {
					row := slices.Clone(proves)
					row[column] = value
					apitest.SeedExec(t, tour.Database, "record a row that differs from the proof", proof.insert, row...)
				}
			}
			w.requireWaiting(t)
			apitest.SeedExec(t, tour.Database, "record the proof", proof.insert, proves...)
			w.Check(t, w.whole, joinedMerge, secondMerge)
			w.Check(t, w.qualified, joinedMerge, secondMerge)
		})
	}
}

// R40 and R51: a merge whose attribution is pending is no delivery. The second planned merge lands
// on main while its attribution is pending, so Dispatch records no outcome for it and both waiters
// hold. The head write that completes the attribution records the protected outcome, and both
// waiters can start at once, with the producer open.
func TestPlanDependencyPendingAttributionHoldsTheWholeWait(t *testing.T) {
	w := newProtectedMergeWaiters(t, testserver.NewRouteTour(t))
	firstHead, secondHead := apitest.DeliveryHeadSHA(70), apitest.DeliveryHeadSHA(71)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 70, firstHead, "main", firstMerge, true)
	first := w.requireOutcome(t, 70, true)
	w.requireWaiting(t)
	w.land(t, 71, secondHead, "main", secondMerge, false)
	if id, _ := w.outcome(t, 71); id != "" {
		t.Fatalf("event %s is an outcome of %s#71 while its attribution is pending", id, apitest.ProtectedDeliveryRepo)
	}
	w.requireWaiting(t)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	second := w.requireOutcome(t, 71, true)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{first, second})
}

// R40 and R51: an intermediate merge is no delivery. The second task's own pull request, bound to
// its slot by its report, is retargeted to an intermediate branch and merges there. Dispatch
// records that merge unprotected, and both waiters hold beside the first task's protected merge.
func TestPlanDependencyIntermediateOnlyMergeHoldsTheWholeWait(t *testing.T) {
	w := newProtectedMergeWaiters(t, testserver.NewRouteTour(t))
	firstHead, secondHead := apitest.DeliveryHeadSHA(70), apitest.DeliveryHeadSHA(71)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 70, firstHead, "main", strings.Repeat("c", 40), true)
	w.requireOutcome(t, 70, true)
	w.land(t, 71, secondHead, "intermediate", strings.Repeat("e", 40), true)
	w.requireOutcome(t, 71, false)
	w.requireWaiting(t)
}

// R40: the newest outcome Dispatch recorded for a merge decides it. Both planned merges land on main
// through the head write, each protected outcome sends whole an eligibility notice, and both
// waiters start. A newer outcome then judges the second merge unprotected at the same head: both
// waiters hold again, though the older protected outcome stands, and the delivery rank of whole's
// project is woken. A still newer protected outcome starts them, and it is the evidence of that
// merge, also after a replay of the same outcome. The scheduler change records at most one outcome
// per merge, so this test appends the newer outcomes as the event rows the correction writer of
// #13831 appends (delivery's finalizedCorrections); the combined proof drives that writer
// (TestPlanDependencyADefaultBranchCorrectionTakesTheDeliveryBack).
func TestPlanDependencyANewerUnprotectedOutcomeTakesTheDeliveryBack(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	firstHead, secondHead := apitest.DeliveryHeadSHA(70), apitest.DeliveryHeadSHA(71)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	revisions := []string{firstMerge, secondMerge}
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	before := apitest.EventHead(t, tour.Database)
	w.land(t, 70, firstHead, "main", firstMerge, true)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	if got := w.eligibilityNotices(t, before); got != 2 {
		t.Fatalf("%s has %d eligibility notices after two protected outcomes, want 2", w.whole.Issue.Key, got)
	}
	first, second := w.requireOutcome(t, 70, true), w.requireOutcome(t, 71, true)
	w.requireReleased(t, revisions, []string{first, second})
	rank := w.rankRevision(t)
	w.finalize(t, w.producer.Issue.Key, 71, secondHead, "main", secondMerge, false)
	if got := w.rankRevision(t); got <= rank {
		t.Fatalf("the delivery rank revision of %s's project is %d after the unprotected outcome, want above %d",
			w.whole.Issue.Key, got, rank)
	}
	w.requireOutcome(t, 71, false)
	w.requireWaiting(t)
	restored := w.finalize(t, w.producer.Issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, revisions, []string{first, restored})
	w.finalize(t, w.producer.Issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, revisions, []string{first, restored})
}

// R40: a merge into a base Dispatch cannot judge is no delivery. No read has recorded the default
// branch of protectedDeliveryRepo, so the head write judges both planned merges on main
// unprotected, sends whole no eligibility notice for them, and both waiters hold. The combined
// proof then reads the default branch and starts them
// (TestPlanDependencyStartsWhenTheDefaultBranchIsFirstRead).
func TestPlanDependencyHoldsWhileTheDefaultBranchIsUnknown(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newMergeWaiters(t, tour, "")
	firstHead, secondHead := apitest.DeliveryHeadSHA(70), apitest.DeliveryHeadSHA(71)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	apitest.SeedExec(t, tour.Database, "remove the default branch learned during project setup", `
		delete from repository_default_branches where repo = $1`, apitest.ProtectedDeliveryRepo)
	before := apitest.EventHead(t, tour.Database)
	w.land(t, 70, firstHead, "main", strings.Repeat("c", 40), true)
	w.land(t, 71, secondHead, "main", strings.Repeat("e", 40), true)
	w.requireOutcome(t, 70, false)
	w.requireOutcome(t, 71, false)
	if got := w.eligibilityNotices(t, before); got != 0 {
		t.Fatalf("%s has %d eligibility notices after two first unprotected outcomes, want none", w.whole.Issue.Key, got)
	}
	w.requireWaiting(t)
}

// passWithoutCommit takes task of the producer's plan, a writer, and reports its pass with no
// commit and no pull request: work that is unchanged. A writer has no handoff phase
// (report.HandoffPhase), so its report carries no handoff body.
func (w protectedMergeWaiters) passWithoutCommit(t *testing.T, task string) {
	t.Helper()
	key := testserver.SelectedDependencyTaskPath(t, w.producer, task)
	attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task, w.producer.Call(t, http.MethodPost,
		"/tasks/"+key+"/take", w.producer.Daemon, apitest.TakeTaskBody(w.team, uuid.NewString(), w.producer.Revision(t, task))), http.StatusOK))
	binding := w.producer.Confirm(t, attempt.Attempt, w.team, w.worker)
	apitest.WantStatus(t, "report "+task+"'s pass with no commit", w.producer.Submit(t, attempt.Attempt, binding, w.worker,
		report.Facts{Summary: "Wrote the notes"}), http.StatusOK)
}

// R40: a planned merge whose task passes with no commit and names no pull request merges nothing,
// and needs no protected write. Task readiness (workflowstore's issueDelivery) and whole-issue
// admission (store.IssueBlockerDecisionJoin) both take that pass as the task's delivery, so both
// waiters start on the other planned merge alone, once both have settled, in either order: until
// the writer reports, its merge is unfinished, not unchanged, and holds both. The unchanged task
// leaves no pull request on the producer. The first task is a writer that merges: a task that
// produces work must report a commit.
func TestPlanDependencyAMergingPassWithNoCommitReleasesReadinessAndAdmission(t *testing.T) {
	for _, unchangedFirst := range []bool{true, false} {
		name := "unchanged work settles last"
		if unchangedFirst {
			name = "unchanged work settles first"
		}
		t.Run(name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			w := newProtectedMergeWaiters(t, tour)
			writer, second := apitest.GraphTask("first"), apitest.GraphTask("second")
			writer["role"], writer["merges"], second["merges"] = "writer", true, true
			apitest.WantStatus(t, "select a merging writer before the second merge", tour.Serve(w.producer.Selection(t, uuid.NewString(), 3, writer, second)),
				http.StatusOK)
			secondHead, secondMerge := apitest.DeliveryHeadSHA(71), strings.Repeat("e", 40)
			var evidence string
			deliver := func() {
				w.report(t, "second", 71, secondHead)
				w.land(t, 71, secondHead, "main", secondMerge, true)
				evidence = w.requireOutcome(t, 71, true)
			}
			if unchangedFirst {
				w.passWithoutCommit(t, "first")
				w.requireWaiting(t)
				deliver()
			} else {
				deliver()
				w.requireWaiting(t)
				w.passWithoutCommit(t, "first")
			}
			w.requireReleased(t, []string{secondMerge}, []string{evidence})
			if pulls := testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig).PullRequests; len(pulls) != 1 || pulls[0].Number != 71 {
				t.Fatalf("%s holds pull requests %+v, want only the second task's #71", w.producer.Issue.Key, pulls)
			}
		})
	}
}

// A planned merge that the issue's newest plan no longer holds is cancelled, and owes nothing: the
// waiters start on the other merge alone once the plan drops the first task.
//
//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestPlanDependencyACancelledMergeHoldsNothing(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	secondHead, secondMerge := apitest.DeliveryHeadSHA(71), strings.Repeat("e", 40)
	w.report(t, "second", 71, secondHead)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	evidence := w.requireOutcome(t, 71, true)
	w.requireWaiting(t)
	second := apitest.GraphTask("second")
	second["merges"] = true
	apitest.WantStatus(t, "drop the first merge from the plan", tour.Serve(w.producer.Selection(t, uuid.NewString(), 3, second)), http.StatusOK)
	w.requireReleased(t, []string{secondMerge}, []string{evidence})
}

// R40 takes an unchanged pass as delivery only while the inputs it ran on stand. Each blocker of
// an issue is an input of every one of its tasks, so a blocker the producer gains after the
// writer's pass takes the pass back, even a verified-closed one: task readiness holds the writer's
// merge again, and whole-issue admission (store.IssueBlockerDecisionJoin) holds with it.
func TestPlanDependencyAnUnchangedPassHoldsAgainWhenItsIssueGainsABlocker(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	writer, second := apitest.GraphTask("first"), apitest.GraphTask("second")
	writer["role"], writer["merges"], second["merges"] = "writer", true, true
	apitest.WantStatus(t, "select a merging writer before the second merge", tour.Serve(w.producer.Selection(t, uuid.NewString(), 3, writer, second)),
		http.StatusOK)
	w.passWithoutCommit(t, "first")
	secondHead, secondMerge := apitest.DeliveryHeadSHA(71), strings.Repeat("e", 40)
	w.report(t, "second", 71, secondHead)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, []string{secondMerge}, []string{w.requireOutcome(t, 71, true)})
	blocker := testserver.NewDependencyPlanIssue(t, tour, "work")
	apitest.WantStatus(t, "close the producer's new blocker", blocker.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"status": "done"}), http.StatusOK)
	apitest.SeedExec(t, tour.Database, "record the blocker's close as verified", `
		update events set payload = payload || jsonb_build_object(
			'close', jsonb_build_object('disposition', 'verified', 'request_id', $2::text, 'actor', actor))
		where id = (select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1)`,
		blocker.Issue.Key, uuid.NewString())
	apitest.WantStatus(t, "hold the producer on it", w.producer.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string][]string{"blocked_by": {blocker.Issue.Key}}), http.StatusOK)
	w.requireWaiting(t)
}

// R40: with only unchanged work no task delivers a change, so the whole-issue wait needs the
// producer's verified close. Both planned merges pass with no commit and no pull request, and
// both waiters hold, through an ordinary close too. The verified close starts both on its
// evidence.
func TestPlanDependencyOnlyUnchangedWorkWaitsForTheVerifiedClose(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	first, second := apitest.GraphTask("first"), apitest.GraphTask("second")
	first["role"], first["merges"], second["role"], second["merges"] = "writer", true, "writer", true
	apitest.WantStatus(t, "select two merging writers", tour.Serve(w.producer.Selection(t, uuid.NewString(), 3, first, second)), http.StatusOK)
	w.passWithoutCommit(t, "first")
	w.passWithoutCommit(t, "second")
	w.requireWaiting(t)
	apitest.WantStatus(t, "close the producer", w.producer.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"status": "done"}), http.StatusOK)
	var closed string
	mark := func(disposition string, requestID *string) {
		t.Helper()
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			update events set payload = payload || jsonb_build_object(
				'close', jsonb_build_object('disposition', $2::text, 'request_id', $3::text, 'actor', actor))
			where id = (select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1)
			returning id::text`, w.producer.Issue.Key, disposition, requestID).Scan(&closed); err != nil {
			t.Fatal(err)
		}
	}
	mark("ordinary", nil)
	w.requireWaiting(t)
	mark("verified", new(uuid.NewString()))
	for _, waiter := range []testserver.DependencyPlanIssue{w.whole, w.qualified} {
		current := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig)
		slot := current.Tasks[0]
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != w.producer.Issue.Key ||
			slot.DependencyInputs[0].Evidence != closed {
			t.Fatalf("%s/%s = %+v after the verified close, want its evidence %s", waiter.Issue.Key, slot.ID, slot, closed)
		}
		if waiter.Issue.Key == w.whole.Issue.Key && (!current.Admission.Eligible || len(current.Admission.BlockedBy) != 0) {
			t.Fatalf("%s admission = %+v after the verified close", waiter.Issue.Key, current.Admission)
		}
	}
}

//nolint:paralleltest // The fixture enables the qualified plan writer for the process.
func TestConsumersOfAnUnchangedJoinerWaitForItsChangedInput(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	w := newMergingProducer(t, tour, "main", "input", "join", "work")
	join := apitest.GraphTask("join", "input")
	join["role"], join["merges"] = "joiner", true
	apitest.WantStatus(t, "select the joiner and its local consumer", tour.Serve(w.producer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("input"), join, apitest.GraphTask("work", "join"))), http.StatusOK)
	named := testserver.NewDependencyPlanIssue(t, tour, "work")
	apitest.WantStatus(t, "select another issue's consumer of the join", tour.Serve(named.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", w.producer.Need("join")))), http.StatusOK)

	head, merged, base := apitest.DeliveryHeadSHA(70), strings.Repeat("c", 40), strings.Repeat("b", 40)
	w.report(t, "input", 70, head)
	joinAttempt := w.reportUnchangedAtBase(t, "join", base, "{}")
	consumers := []testserver.DependencyPlanIssue{w.producer, named}
	for _, consumer := range consumers {
		workflow := testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig)
		if slot := apitest.TaskSlotIn(t, *workflow.TaskWorkflow, "work"); slot.Ready || slot.Attempt != "" {
			t.Errorf("%s was ready on the joiner's report while its changed input was undelivered: %+v", consumer.Issue.Key, slot)
		}
	}
	w.land(t, 70, head, "main", merged, true)
	w.requireOutcome(t, 70, true)
	for _, consumer := range consumers {
		workflow := testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig)
		slot := apitest.TaskSlotIn(t, *workflow.TaskWorkflow, "work")
		if !slot.Ready {
			t.Fatalf("%s still waits after the changed input delivered: %+v", consumer.Issue.Key, slot)
		}
		key := testserver.SelectedDependencyTaskPath(t, consumer, "work")
		take := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		take["dependency_inputs"] = slot.DependencyInputs
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the consumer after delivery",
			consumer.Call(t, http.MethodPost, "/tasks/"+key+"/take", consumer.Daemon, take), http.StatusOK))
		taken := testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig)
		attempt := apitest.TaskAttemptIn(t, *taken.TaskWorkflow, grant.Attempt)
		if consumer.Issue.Key == w.producer.Issue.Key {
			if !slices.Equal(attempt.Inputs, []workflowstore.AttemptInput{{Attempt: joinAttempt}}) {
				t.Fatalf("local consumer took inputs %+v, want join attempt %s", attempt.Inputs, joinAttempt)
			}
		} else if inputs := attempt.Definition.DependencyInputs; len(inputs) != 1 ||
			inputs[0].Issue != w.producer.Issue.Key || inputs[0].Attempt != joinAttempt || inputs[0].Revision != base {
			t.Fatalf("qualified consumer took inputs %+v, want join attempt %s at %s", inputs, joinAttempt, base)
		}
	}
}

//nolint:paralleltest // The fixture enables the qualified plan writer for the process.
func TestAnIssueWithOnlyUnchangedWorkMeetsItsWaiterOnVerifiedClose(t *testing.T) {
	for _, commit := range []struct{ name, revision string }{
		{"no commit", ""},
		{"recorded base", strings.Repeat("b", 40)},
	} {
		t.Run(commit.name, func(t *testing.T) {
			requireCloseOnUnchangedWork(t, commit.revision)
		})
	}
}

func requireCloseOnUnchangedWork(t *testing.T, revision string) {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	writer := apitest.GraphTask("first")
	writer["role"], writer["merges"] = "writer", true
	apitest.WantStatus(t, "select one merging writer", tour.Serve(w.producer.Selection(t, uuid.NewString(), 3, writer)), http.StatusOK)
	named := testserver.NewDependencyPlanIssue(t, tour, "work")
	apitest.WantStatus(t, "select a task waiting on the writer's result", tour.Serve(named.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", w.producer.Need("first")))), http.StatusOK)
	w.Check(t, named)
	if revision == "" {
		w.passWithoutCommit(t, "first")
	} else {
		w.reportUnchangedAtBase(t, "first", revision, "")
	}
	w.requireWaiting(t)
	namedSlot := testserver.ReadDependencyWorkflow(t, named.TaskWorkflowRig).Tasks[0]
	source := testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig).Tasks[0]
	if !namedSlot.Ready || len(namedSlot.DependencyInputs) != 1 || namedSlot.DependencyInputs[0].Issue != w.producer.Issue.Key ||
		namedSlot.DependencyInputs[0].Attempt == "" || namedSlot.DependencyInputs[0].Attempt != source.Attempt ||
		namedSlot.DependencyInputs[0].Revision != revision {
		t.Errorf("named waiter = %+v before close, want the writer's result %s", namedSlot, source.Attempt)
	}

	close := testserver.CloseRig{RouteTour: tour, Issue: w.producer.Issue.Key, Daemon: w.producer.Daemon}
	requestID := uuid.NewString()
	testserver.WantClosed(t, close.Close(t, close.Daemon, requestID, close.Revision(t)), core.CloseOutcomeClosedForTest)
	if state := close.CloseState(t, close.Daemon); state.Disposition == nil || *state.Disposition != "verified" {
		t.Fatalf("close disposition = %v, want verified", state.Disposition)
	}
	var evidence string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select id::text from events
		where issue_key = $1 and type = 'issue.closed' and payload->'close'->>'request_id' = $2`,
		close.Issue, requestID).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	for _, waiter := range []testserver.DependencyPlanIssue{w.whole, w.qualified} {
		current := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig)
		slot := current.Tasks[0]
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != close.Issue ||
			slot.DependencyInputs[0].Evidence != evidence || slot.DependencyInputs[0].Revision != "" {
			t.Fatalf("%s/%s after verified close = %+v, want ready on the close event %s", waiter.Issue.Key, slot.ID, slot, evidence)
		}
		if waiter.Issue.Key == w.whole.Issue.Key && (!current.Admission.Eligible || len(current.Admission.BlockedBy) != 0) {
			t.Fatalf("%s admission = %+v after verified close, want eligible", waiter.Issue.Key, current.Admission)
		}
		key := testserver.SelectedDependencyTaskPath(t, waiter, "work")
		take := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		take["dependency_inputs"] = slot.DependencyInputs
		apitest.WantStatus(t, "take the task waiting for the verified close", waiter.Call(t, http.MethodPost,
			"/tasks/"+key+"/take", waiter.Daemon, take), http.StatusOK)
	}
}

func (w protectedMergeWaiters) reportUnchangedAtBase(t *testing.T, task, revision, body string) string {
	t.Helper()
	key := testserver.SelectedDependencyTaskPath(t, w.producer, task)
	taken := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task, w.producer.Call(t,
		http.MethodPost, "/tasks/"+key+"/take", w.producer.Daemon,
		apitest.TakeTaskBody(w.team, uuid.NewString(), w.producer.Revision(t, task))), http.StatusOK))
	binding := uuid.NewString()
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+task+" at the protected base",
		w.producer.Call(t, http.MethodPut, "/runs/"+taken.Attempt+"/launches/1"+apitest.DurableReportBind, w.producer.Daemon,
			report.Binding{TeamRun: w.team, Session: w.worker.Token, AgentKey: w.worker.Token, BindingID: binding,
				Repository: w.repo, Revision: revision, ReadinessRevision: w.producer.LaunchRevision(t, taken.Attempt)}), http.StatusOK))
	if confirmation.ReviewBase != revision {
		t.Fatalf("launch base = %q, want %s", confirmation.ReviewBase, revision)
	}
	apitest.WantStatus(t, "report the protected base", w.producer.Submit(t, taken.Attempt, binding, w.worker,
		report.Facts{Summary: "The notes needed no change", Commit: revision, Body: body}), http.StatusOK)
	return taken.Attempt
}

func TestDependentTaskPlansFollowSelectionAndDelegation(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.NewDependencyPlanIssue(t, tour, "work")
	kept := testserver.NewDependencyPlanIssue(t, tour, "wait")
	old := testserver.NewDependencyPlanIssue(t, tour, "wait")
	for _, rig := range []testserver.DependencyPlanIssue{kept, old} {
		apitest.WantStatus(t, "register the qualified prerequisite", tour.Serve(rig.Selection(t, uuid.NewString(), 2,
			apitest.GraphTask("wait", source.Need("work")))), http.StatusOK)
	}
	apitest.WantStatus(t, "select a plan without the earlier prerequisite", tour.Serve(old.Selection(t, uuid.NewString(), 3,
		apitest.GraphTask("wait"))), http.StatusOK)
	parentIssue := tour.Issue(t)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parentIssue.Key), nil).As}
	apitest.WantStatus(t, "attach the existing child", source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = source.Issue.Key
	parent.SetPlan(t, delegate)
	plans, err := workflowstore.DependentTaskPlans(t.Context(), tour.Database.Pool, source.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	issues := make(map[string]bool)
	for _, plan := range plans {
		issues[plan.Issue] = true
	}
	if len(plans) != 2 || !issues[kept.Issue.Key] || !issues[parentIssue.Key] {
		t.Fatalf("dependent selected plans of %s = %v, want %s and %s, without retired %s",
			source.Issue.Key, issues, kept.Issue.Key, parentIssue.Key, old.Issue.Key)
	}
}

func TestPlanDependencyRefusesMergeThatItsAttesterWaitsOn(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work", "check")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work")
	work := apitest.GraphTask("work")
	work["merges"] = true
	check := map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}}
	prior := uuid.NewString()
	apitest.WantStatus(t, "select a separately merging task and its attester", tour.Serve(producer.Selection(t, prior, 2,
		work, check)), http.StatusOK)
	apitest.WantStatus(t, "select a consumer of that task's delivery", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", producer.Need("work")))), http.StatusOK)
	check["needs"] = []string{consumer.Need("work")}
	apitest.AssertPlanDependencyRefusal(t, tour.Serve(producer.Selection(t, uuid.NewString(), 3, work, check)), "cycle")
	producer.AssertSelected(t, prior)
}

// Dispatch refuses a plan whose check of a merge waits for that merge when the check names its waits
// by full reference and when the wait runs through a task of another issue. In one issue, accept
// needs work's review and next, which needs work, by their full references. Across two issues, the
// join reaches runner by attests or by needs, and runner's review, or an acceptance that needs it,
// needs the task of another issue that needs the join. Controls: the acceptance that needs only the
// review, and a review of runner that is no check of the join's merge.
func TestPlanDependencyRefusesAMergeThatItsCheckWaitsOnByAFullReference(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	implementer := func(id string, merges bool, needs ...string) map[string]any {
		return map[string]any{"id": id, "role": "implementer", "merges": merges, "needs": needs}
	}
	check := func(id, role string, attests []string, needs ...string) map[string]any {
		task := map[string]any{"id": id, "role": role, "needs": needs}
		if attests != nil {
			task["attests"] = attests
		}
		return task
	}
	t.Run("one issue", func(t *testing.T) {
		for _, waitsOnNext := range []bool{true, false} {
			name := "accept needs the review and next"
			if !waitsOnNext {
				name = "control: accept needs the review alone"
			}
			t.Run(name, func(t *testing.T) {
				rig := testserver.NewDependencyPlanIssue(t, tour, "work", "review", "next", "accept")
				needs := []string{rig.Need("review")}
				if waitsOnNext {
					needs = append(needs, rig.Need("next"))
				}
				plan := uuid.NewString()
				got := tour.Serve(rig.Selection(t, plan, 2, implementer("work", true), check("review", "reviewer", []string{"work"}),
					implementer("next", true, "work"), check("accept", "acceptance", nil, needs...)))
				if !waitsOnNext {
					apitest.WantStatus(t, "select the acceptance of the review", got, http.StatusOK)
					rig.AssertSelected(t, plan)
					return
				}
				apitest.AssertPlanDependencyRefusal(t, got, "cycle")
				rig.AssertSelected(t, rig.Plan)
			})
		}
	})
	t.Run("two issues", func(t *testing.T) {
		for _, tc := range []struct {
			name              string
			joinNeedsRunner   bool
			joinAttestsRunner bool
			runnerMerges      bool
			reviewWaits       bool
			acceptWaits       bool
			refused           bool
		}{
			{name: "runner's review waits, and the join attests runner", joinAttestsRunner: true, reviewWaits: true, refused: true},
			{name: "control: runner's review waits, and the join needs runner", joinNeedsRunner: true, reviewWaits: true, refused: true},
			{name: "the acceptance waits, and the join attests runner", joinAttestsRunner: true, acceptWaits: true, refused: true},
			{name: "the acceptance waits, and the join needs runner", joinNeedsRunner: true, acceptWaits: true, refused: true},
			{name: "control: runner's review waits, and runner merges apart from the join", runnerMerges: true, reviewWaits: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				producer := testserver.NewDependencyPlanIssue(t, tour, "api", "runner", "join", "runner-review", "accept")
				consumer := testserver.NewDependencyPlanIssue(t, tour, "next")
				tasks := func(waiting bool) []map[string]any {
					join := check("join", "joiner", nil, "api")
					join["merges"] = true
					if tc.joinNeedsRunner {
						join["needs"] = []string{"api", "runner"}
					}
					if tc.joinAttestsRunner {
						join["attests"] = []string{"runner"}
					}
					review, accept := check("runner-review", "reviewer", []string{"runner"}), check("accept", "acceptance", nil, "runner-review")
					if waiting && tc.reviewWaits {
						review["needs"] = []string{consumer.Need("next")}
					}
					if waiting && tc.acceptWaits {
						accept["needs"] = []string{"runner-review", consumer.Need("next")}
					}
					return []map[string]any{implementer("api", false), implementer("runner", tc.runnerMerges), join, review, accept}
				}
				prior := uuid.NewString()
				apitest.WantStatus(t, "select the join and the checks of runner", tour.Serve(producer.Selection(t, prior, 2, tasks(false)...)), http.StatusOK)
				apitest.WantStatus(t, "select a task of another issue that needs the join", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
					apitest.GraphTask("next", producer.Need("join")))), http.StatusOK)
				plan := uuid.NewString()
				got := tour.Serve(producer.Selection(t, plan, 3, tasks(true)...))
				if !tc.refused {
					apitest.WantStatus(t, "select the review of runner that waits on the other issue", got, http.StatusOK)
					producer.AssertSelected(t, plan)
					return
				}
				apitest.AssertPlanDependencyRefusal(t, got, "cycle")
				producer.AssertSelected(t, prior)
			})
		}
	})
}

// A later version of the same plan can change accept from a review to an acceptance and keep its
// needs. As a review that attests nothing, accept checks no merge, so its need of the task of
// another issue that needs the join is no cycle. As an acceptance that needs runner's review, it
// checks the merge of the join, which then waits for itself, and Dispatch refuses the version.
// Control: a version that changes accept from a review to a test, which checks no merge either.
func TestPlanDependencyRefusesAVersionThatMakesAReviewAnAcceptanceOfTheMergeItWaitsOn(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	for _, tc := range []struct {
		name    string
		role    string
		refused bool
	}{
		{name: "accept becomes an acceptance", role: "acceptance", refused: true},
		{name: "control: accept becomes a test", role: "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			producer := testserver.NewDependencyPlanIssue(t, tour, "api", "runner", "join", "runner-review", "accept")
			consumer := testserver.NewDependencyPlanIssue(t, tour, "next")
			tasks := func(role string, needs ...string) []map[string]any {
				return []map[string]any{
					{"id": "api", "role": "implementer", "merges": false},
					{"id": "runner", "role": "implementer", "merges": false},
					{"id": "join", "role": "joiner", "merges": true, "needs": []string{"api"}, "attests": []string{"runner"}},
					{"id": "runner-review", "role": "reviewer", "attests": []string{"runner"}},
					{"id": "accept", "role": role, "needs": append([]string{"runner-review"}, needs...)},
				}
			}
			apitest.WantStatus(t, "select the join and the checks of runner", tour.Serve(producer.Selection(t, uuid.NewString(), 2, tasks("reviewer")...)), http.StatusOK)
			apitest.WantStatus(t, "select a task of another issue that needs the join", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
				apitest.GraphTask("next", producer.Need("join")))), http.StatusOK)
			plan := uuid.NewString()
			apitest.WantStatus(t, "select the review that waits on the other issue", tour.Serve(producer.Selection(t, plan, 3,
				tasks("reviewer", consumer.Need("next"))...)), http.StatusOK)
			producer.Plan = plan
			apitest.EditToVersion(t, tour.Handler, producer.Issue.Document, 2, map[string]any{
				"op": "replace", "find": "Carry out accept.", "with": "Carry out the revised accept.",
			})
			got := tour.Serve(producer.VersionSelection(t, plan, 3, 2, tasks(tc.role, consumer.Need("next"))...))
			if !tc.refused {
				apitest.WantStatus(t, "select the version that makes accept a test", got, http.StatusOK)
				producer.AssertSelectedVersion(t, 2)
				return
			}
			apitest.AssertPlanDependencyRefusal(t, got, "cycle")
			producer.AssertSelectedVersion(t, 1)
		})
	}
}

func TestSameBlockPlanSelectionsKeepOriginalChildExecution(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	child := testserver.NewDependencyPlanIssue(t, tour, "work")
	parent := tour.Issue(t)
	doc := testserver.CreateIssueDocument(t, tour.Handler, parent.Key, "plan.md", ":::plan_task{#delegate issue=\"dispatch://"+child.Issue.Key+
		"\"}\nDelegate to the existing child.\n:::\n\n:::plan_task{#left}\nLeft work.\n:::\n\n:::plan_task{#right}\nRight work.\n:::\n")
	rig := testserver.DependencyPlanIssue{TaskWorkflowRig: testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: parent.Key, Document: doc.ID},
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parent.Key), nil).As}, Plan: uuid.NewString()}
	apitest.WantStatus(t, "attach the child before selecting the original plan", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	apitest.WantStatus(t, "select the original child binding", tour.Serve(rig.Selection(t, rig.Plan, 1,
		delegate, apitest.GraphTask("left", "delegate"), apitest.GraphTask("right", "delegate"))), http.StatusOK)
	originalBlock := testserver.SelectedDependencyTaskPath(t, rig, "delegate")
	childTask := testserver.SelectedDependencyTaskPath(t, child, "work")
	team := uuid.NewString()
	attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the original child work",
		child.Call(t, http.MethodPost, "/tasks/"+childTask+"/take", child.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), child.Revision(t, "work"))), http.StatusOK)).Attempt
	if attempt == "" {
		t.Fatal("the original child take did not return an attempt")
	}
	worker := child.Worker(t, "session-original-child")
	binding := child.Confirm(t, attempt, team, worker)

	apitest.EditToVersion(t, tour.Handler, doc.ID, 2, map[string]any{"op": "replace", "find": "Left work.", "with": "Revised left work."})
	older, winner := uuid.NewString(), uuid.NewString()
	first, second := queueDependencyWrites(t, tour, parent.Key,
		rig.VersionSelection(t, older, 2, 2, delegate, apitest.GraphTask("left", "delegate"), apitest.GraphTask("right")),
		rig.VersionSelection(t, winner, 2, 2, delegate, apitest.GraphTask("left"), apitest.GraphTask("right", "delegate")),
	)
	apitest.WantStatus(t, "first selection of the observed version", first, http.StatusOK)
	apitest.WantStatus(t, "second selection of the observed version", second, http.StatusOK)
	rig.AssertSelected(t, winner)
	picked := testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig)
	if picked.Plan == nil || picked.Plan.ID != winner || len(picked.Plan.Tasks) != 3 ||
		picked.Plan.Tasks[0].ID != "delegate" || picked.Plan.Tasks[0].ChildIssue != child.Issue.Key ||
		testserver.SelectedDependencyTaskPath(t, rig, "delegate") != originalBlock {
		t.Fatalf("winning plan did not retain child %s at %s: %+v", child.Issue.Key, originalBlock, picked.Plan)
	}
	ready := make(map[string]bool)
	for _, slot := range picked.Tasks {
		ready[slot.ID] = slot.Ready
		if slot.ID == "delegate" && (slot.Child == nil || slot.Child.Issue != child.Issue.Key) {
			t.Fatalf("the graph does not retain child %s: %+v", child.Issue.Key, slot.Child)
		}
	}
	if len(ready) != 3 || ready["delegate"] || !ready["left"] || ready["right"] {
		t.Fatalf("winning graph readiness = %v, want only left ready while the original child is open", ready)
	}
	apitest.WantStatus(t, "the delegated block cannot grant another execution", rig.Call(t, http.MethodPost,
		"/tasks/"+originalBlock+"/take", rig.Daemon, apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), rig.Revision(t, "delegate"))), http.StatusConflict)
	apitest.WantStatus(t, "the original child cannot grant another execution", child.Call(t, http.MethodPost,
		"/tasks/"+childTask+"/take", child.Daemon, apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), child.Revision(t, "work"))), http.StatusConflict)
	requireOriginalChild := func(after string) {
		t.Helper()
		current := testserver.ReadDependencyWorkflow(t, child.TaskWorkflowRig)
		if current.Parent == nil || current.Parent.Issue != parent.Key || url.PathEscape(current.Parent.TaskKey) != originalBlock {
			t.Fatalf("after %s, %s has parent task %+v, want %s of %s", after, child.Issue.Key, current.Parent, originalBlock, parent.Key)
		}
		if current.TaskWorkflow == nil || !current.TaskWorkflow.Open {
			t.Fatalf("after %s, the original child workflow is closed: %+v", after, current.TaskWorkflow)
		}
		if work := apitest.TaskSlotIn(t, *current.TaskWorkflow, "work"); work.Attempt != attempt || work.Cancelled || work.ClosedAt != nil {
			t.Fatalf("after %s, %s has task %+v, want it open and held by original attempt %s", after, child.Issue.Key, work, attempt)
		}
		var originalAttempt string
		var attempts, launches int
		var originalLaunchOpen bool
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select coalesce(min(id::text), ''), count(*),
			       (select count(*) from workflow_run_launches where issue_key in ($1, $2)),
			       exists (select 1 from workflow_run_launches
			               where issue_key = $2 and run_id = $3 and launch = 1
			                 and binding_id = $4 and session = $5
			                 and not retired and ended_at is null and scope_end is null)
			from workflow_task_attempts where issue_key in ($1, $2)
		`, parent.Key, child.Issue.Key, attempt, binding, worker.Token).Scan(&originalAttempt, &attempts, &launches, &originalLaunchOpen); err != nil {
			t.Fatal(err)
		}
		if originalAttempt != attempt || attempts != 1 || launches != 1 || !originalLaunchOpen {
			t.Fatalf("after %s, attempt %s, %d attempts, %d launches, original launch open: %t, want original child attempt %s with its one open launch",
				after, originalAttempt, attempts, launches, originalLaunchOpen, attempt)
		}
	}
	requireOriginalChild("the later plan selections")

	ancestor := tour.Issue(t)
	apitest.WantStatus(t, "put the task-owning parent under an unrelated ancestor", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": ancestor.Key}), http.StatusOK)
	requireOriginalChild("the parent's move under the ancestor")
	testserver.WriteTaskApprovalSpec(t, rig.TaskWorkflowRig, ancestor, 2, "Return two entries from the unrelated archive.")
	requireOriginalChild("the ancestor's later spec draft")
	apitest.ApproveVersion(t, tour.Handler, ancestor.Document, "alice", 2)
	requireOriginalChild("the approval of the ancestor's later spec")
}

// TestChildRunWithoutMergeReleasesParentOnVerifiedClose: the parent's delegate task binds an
// existing child, whose work fails its review, returns, and passes in a replacement attempt. The
// child's workflow holds each actual attempt once, with its one launch, session and receipt. The
// parent's workflow holds no copy of them and starts no execution: its delegate slot, its Children
// and the child's Parent name the same child and task, at the child's own status, and after the
// child's verified close the delegate slot's result and the waiting task's input are that close.
// Mutant: the parent's delegate slot shows a copy of the child (the open child it first bound).
func TestChildRunWithoutMergeReleasesParentOnVerifiedClose(t *testing.T) {
	t.Parallel()
	closed := testserver.NewCloseRig(t, "VNMERGE")
	tour := closed.RouteTour
	child := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: closed.Issue}, Daemon: closed.Daemon}
	parentIssue := tour.Issue(t)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parentIssue.Key), nil).As}
	apitest.WantStatus(t, "attach the child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("wait", "delegate"))
	child.SetPlan(t, apitest.GraphTask("work"), map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	apitest.PublishGatedSteps(t, tour.Handler, closed.Project, []string{})
	closed.Verification(t, apitest.CloseDocumentCheck)

	waiter := func() workflowstore.TaskSlot {
		t.Helper()
		for _, slot := range testserver.ReadDependencyWorkflow(t, parent).Tasks {
			if slot.ID == "wait" {
				return slot
			}
		}
		t.Fatal("the waiting parent task is absent")
		return workflowstore.TaskSlot{}
	}
	assertWaiting := func() {
		t.Helper()
		if slot := waiter(); slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("parent released before verified close: %+v", slot)
		}
	}
	assertWaiting()

	team := uuid.NewString()
	sessions, receipts := make(map[string]string), make(map[string]string)
	run := func(attempt, session string, facts report.Facts) report.Receipt {
		t.Helper()
		worker := child.Worker(t, session)
		receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the child's report with no parts or pull request",
			child.Submit(t, attempt, child.Confirm(t, attempt, team, worker), worker, facts), http.StatusOK))
		sessions[attempt], receipts[attempt] = session, receipt.ID
		return receipt
	}
	original := child.Take(t, "work", team)
	produced := run(original, "session-child-without-merge", report.Facts{Summary: "Finished document work", Commit: apitest.HeadCommit, Body: "{}"})
	failed := run(child.Take(t, "review", team), "session-child-reviewer", report.Facts{Summary: "Correct the document", Verdict: "fail", Commit: apitest.HeadCommit, Body: "{}"})
	replacement := child.TakeReturned(t, "work", "", produced, []string{failed.ID})
	run(replacement, "session-child-replacement", report.Facts{Summary: "Corrected document work", Commit: apitest.MergeCommit, Body: "{}"})
	run(child.Take(t, "review", team), "session-child-reviewer-again", report.Facts{Summary: "The correction passes", Verdict: "pass", Commit: apitest.MergeCommit, Body: "{}"})
	identical := func(open bool) report.TaskSlot {
		t.Helper()
		parentView, childView := testserver.ReadDependencyWorkflow(t, parent), testserver.ReadDependencyWorkflow(t, child)
		if len(childView.PullRequests) != 0 {
			t.Fatalf("the document-only child has pull requests: %+v", childView.PullRequests)
		}
		slot := apitest.TaskSlotIn(t, *parentView.TaskWorkflow, "delegate")
		bound := report.TaskChild{Issue: child.Issue.Key, Status: childView.WorkflowIssueFacts.Status, Open: childView.Open}
		if childView.Open != open || slot.Child == nil || *slot.Child != bound || slot.Attempt != "" || (slot.DelegatedResult == nil) != open ||
			!slices.Equal(parentView.Children, []report.WorkflowChildSnapshot{{TaskChild: bound, TaskKey: slot.Key, Labeled: childView.Labeled}}) ||
			childView.Parent == nil || *childView.Parent != (report.WorkflowParentTask{Issue: parentIssue.Key, TaskKey: slot.Key}) || len(parentView.Attempts) != 0 {
			t.Fatalf("the parent's view of %s (slot %+v, children %+v, attempts %+v) is not the child's own (%+v, parent %+v)",
				child.Issue.Key, slot, parentView.Children, parentView.Attempts, bound, childView.Parent)
		}
		if len(childView.Attempts) != len(sessions) {
			t.Fatalf("the child holds %d attempts, want one for each of its %d actual attempts: %+v", len(childView.Attempts), len(sessions), childView.Attempts)
		}
		for _, attempt := range childView.Attempts {
			if len(attempt.Launches) != 1 || attempt.Launches[0].Session != sessions[attempt.ID] || attempt.Report == nil ||
				attempt.Report.ID != receipts[attempt.ID] || attempt.Report.Session != sessions[attempt.ID] ||
				attempt.ID == replacement && (attempt.Previous != original || !attempt.PassStands) {
				t.Fatalf("the child's attempt is not the one that ran with its session and receipt: %+v", attempt)
			}
		}
		return slot
	}
	identical(true)
	testserver.WantCloseRefused(t, closed.Close(t, closed.Daemon, uuid.NewString(), closed.Revision(t)), apicode.CloseCheckPending, "d1")
	assertWaiting()
	closed.Record(t, "d1", "pass", apitest.MergeCommit)
	closed.PassStands(t, "d1", model.PassStandsYes)
	assertWaiting()
	identical(true)

	request := uuid.NewString()
	testserver.WantClosed(t, closed.Close(t, closed.Daemon, request, closed.Revision(t)), core.CloseOutcomeClosedForTest)
	mark := closed.ClosedMark(t)
	if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
		t.Fatalf("child close mark = %+v, want verified close for request %s", mark, request)
	}
	var event string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from events where issue_key = $1 and type = 'issue.closed'`, child.Issue.Key).Scan(&event); err != nil {
		t.Fatal(err)
	}
	result := identical(false).DelegatedResult
	slot := waiter()
	if *result != (report.TaskDependencyResult{Issue: child.Issue.Key, Evidence: event}) || !slot.Ready ||
		!slices.Equal(slot.DependencyInputs, []report.TaskDependencyResult{*result}) {
		t.Fatalf("after the verified close the parent's delegated result %+v and waiting task %+v are not the child's close %s", result, slot, event)
	}
	body := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
	body["dependency_inputs"] = slot.DependencyInputs
	apitest.WantStatus(t, "the verified close lets the parent take the waiting task",
		parent.Call(t, http.MethodPost, "/tasks/wait/take", parent.Daemon, body), http.StatusOK)
}

// v-merge: the parent's independent work delivers through its own protected merge while its
// child is open, and the open child does not hold that merge. The parent task that needs the
// child waits for the child's verified close, and that merge alone does not close the parent.
// The parent closes verified once, after the child's verified close and the waiting task's work.
func TestIndependentParentWorkDeliversWhileItsChildIsOpen(t *testing.T) {
	childClose := testserver.NewCloseRig(t, "VNKID")
	tour := childClose.RouteTour
	const parentProject = "VNPAR"
	parentIssue := testserver.IssueInRepository(t, tour.Handler, parentProject, apitest.CloseRepo, "The parent of an open child")
	parentDaemon := testserver.NewBrokerCaller(t)
	tour.BrokerSays("a-close-daemon-token-"+parentProject, testserver.LiveDaemonTokenOf(parentDaemon.Jkt, parentProject))
	closed := testserver.CloseRig{RouteTour: tour, Project: parentProject, Issue: parentIssue.Key,
		Daemon: testserver.TourCaller{Token: "a-close-daemon-token-" + parentProject, Broker: parentDaemon}}
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: parentIssue.Key}, Daemon: closed.Daemon}
	child := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: childClose.Issue}, Daemon: childClose.Daemon}
	childIssue := child.Issue
	apitest.WantStatus(t, "attach the child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = childIssue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("wait", "delegate"),
		map[string]any{"id": "ship", "role": "implementer", "merges": true})
	child.SetPlan(t, apitest.GraphTask("work"))
	for _, project := range []string{childClose.Project, parentProject} {
		apitest.PublishGatedSteps(t, tour.Handler, project, []string{})
	}
	childClose.Verification(t, apitest.CloseDocumentCheck)

	waiter := func() workflowstore.TaskSlot {
		t.Helper()
		for _, slot := range testserver.ReadDependencyWorkflow(t, parent).Tasks {
			if slot.ID == "wait" {
				return slot
			}
		}
		t.Fatal("the waiting parent task is absent")
		return workflowstore.TaskSlot{}
	}
	requireParentOpen := func(label string) {
		t.Helper()
		if slot := waiter(); slot.Ready || slot.Attempt != "" {
			t.Fatalf("%s: the parent task that needs the child did not wait: %+v", label, slot)
		}
		testserver.WantCloseRefused(t, closed.Close(t, closed.Daemon, uuid.NewString(), closed.Revision(t)), apicode.CloseChildOpen, childIssue.Key)
		if closed.Status(t) == "done" || closed.Events(t, "issue.closed") != 0 {
			t.Fatalf("%s: the parent closed while its child is open", label)
		}
	}

	ship := uuid.NewString()
	closed.SeedAttempt(t, "ship", ship, uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":70}`)
	closed.ProtectedMerge(t, 70)
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), tour.Database.Pool, closed.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if attempt := workflow.Attempt(ship); attempt == nil || !attempt.Delivered {
		t.Fatalf("the parent's independent work did not deliver while its child is open: %+v", attempt)
	}
	requireParentOpen("after the parent's protected merge")
	state := closed.CloseState(t, closed.Daemon)
	for _, blocker := range state.Blockers {
		if slices.Contains(blocker.Keys, "ship") {
			t.Fatalf("the open child held the parent's delivered merge: %+v", state.Blockers)
		}
	}

	team := uuid.NewString()
	work := child.Take(t, "work", team)
	worker := child.Worker(t, "session-open-child-work")
	apitest.WantStatus(t, "accept the child's report", child.Submit(t, work, child.Confirm(t, work, team, worker), worker,
		report.Facts{Summary: "Finished document work", Commit: apitest.MergeCommit, Body: "{}"}), http.StatusOK)
	childClose.Record(t, "d1", "pass", apitest.MergeCommit)
	childClose.PassStands(t, "d1", model.PassStandsYes)
	requireParentOpen("after the child's work merged and passed")
	testserver.WantClosed(t, childClose.Close(t, childClose.Daemon, uuid.NewString(), childClose.Revision(t)), core.CloseOutcomeClosedForTest)

	slot := waiter()
	if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != childIssue.Key {
		t.Fatalf("the child's verified close did not release the waiting parent task: %+v", slot)
	}
	if closed.Status(t) == "done" || closed.Events(t, "issue.closed") != 0 {
		t.Fatal("the child's close closed the parent before its waiting task finished")
	}
	body := apitest.TakeTaskBody(team, uuid.NewString(), slot.ReadinessRevision)
	body["dependency_inputs"] = slot.DependencyInputs
	wait := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the released parent task",
		parent.Call(t, http.MethodPost, "/tasks/wait/take", parent.Daemon, body), http.StatusOK)).Attempt
	waitWorker := parent.Worker(t, "session-released-parent-task")
	apitest.WantStatus(t, "accept the released parent task's report", parent.Submit(t, wait, parent.Confirm(t, wait, team, waitWorker), waitWorker,
		report.Facts{Summary: "Used the child's verified result", Commit: apitest.MergeCommit, Body: "{}"}), http.StatusOK)

	request := uuid.NewString()
	revision := closed.Revision(t)
	testserver.WantClosed(t, closed.Close(t, closed.Daemon, request, revision), core.CloseOutcomeClosedForTest)
	testserver.WantClosed(t, closed.Close(t, closed.Daemon, request, revision), core.CloseOutcomeClosedForTest)
	mark := closed.ClosedMark(t)
	if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request ||
		closed.Events(t, "issue.closed") != 1 || closed.CloseRecords(t) == 0 {
		t.Fatalf("the parent close mark is %+v with %d close events, want one verified close for request %s",
			mark, closed.Events(t, "issue.closed"), request)
	}
}

// TestRemovingAChildViewKeepsItsAgreedCheckRequired: the parent's plan binds an existing child
// whose agreed check d1 is pending, and the child's work is done. The parent then selects a plan
// without that child view. The child's verified close is still refused while d1 is pending, and it
// closes once d1 passes. Mutant: a child that no selected plan binds loses its pending checks.
func TestRemovingAChildViewKeepsItsAgreedCheckRequired(t *testing.T) {
	t.Parallel()
	closed := testserver.NewCloseRig(t, "VCHVIEW")
	tour := closed.RouteTour
	child := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: closed.Issue}, Daemon: closed.Daemon}
	parentIssue := tour.Issue(t)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parentIssue.Key), nil).As}
	apitest.WantStatus(t, "attach the child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("other"))
	child.SetPlan(t, apitest.GraphTask("work"))
	apitest.PublishGatedSteps(t, tour.Handler, closed.Project, []string{})
	closed.ApproveVerification(t, apitest.CloseDocumentCheck)
	team := uuid.NewString()
	attempt := child.Take(t, "work", team)
	worker := child.Worker(t, "session-child-of-a-removed-view")
	apitest.WantStatus(t, "accept the child's document work", child.Submit(t, attempt, child.Confirm(t, attempt, team, worker), worker,
		report.Facts{Summary: "Finished document work", Commit: apitest.MergeCommit, Body: "{}"}), http.StatusOK)

	apitest.WantStatus(t, "remove the child view", parent.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), parent.Daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{apitest.GraphTask("other")},
	}), http.StatusOK)
	if view := testserver.ReadDependencyWorkflow(t, parent); len(view.Children) != 0 || slices.ContainsFunc(view.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Child != nil
	}) {
		t.Fatalf("the parent still shows the removed child view: children %+v, tasks %+v", view.Children, view.Tasks)
	}
	testserver.WantCloseRefused(t, closed.Close(t, closed.Daemon, uuid.NewString(), closed.Revision(t)), apicode.CloseCheckPending, "d1")
	if closed.Status(t) == "done" || closed.Events(t, "issue.closed") != 0 {
		t.Fatal("the child closed with its agreed check pending after its view was removed")
	}
	closed.Record(t, "d1", "pass", apitest.MergeCommit)
	closed.PassStands(t, "d1", model.PassStandsYes)
	testserver.WantClosed(t, closed.Close(t, closed.Daemon, uuid.NewString(), closed.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := closed.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("the child's close mark = %+v, want a verified close on its agreed pass", mark)
	}
}
