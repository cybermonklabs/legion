//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

func TestSignedLaunchObservationUpgrade(t *testing.T) {
	t.Parallel()
	const migration = 20270102055144
	const repo, head = apitest.SettlementRepo, apitest.TaskWorkflowHead
	const providerOnly, retargeted, retained = 73, 74, 75
	const secret = "test-upgrade-webhook"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)

	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("example-worker", natslayout.StoreAccountWords())
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	publisher, err := envoybustest.ConnectOwningStream([]string{server.AdminURL}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	js := publisher.JS()
	const stream, durable = testnatsstream.NotificationsStream, "delivery-pull-requests"
	callers, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	start := func(withReader bool) func() {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		serverDeps := api.ServerDepsForTest(rig.Served)
		intake := delivery.IntakeDeps{
			Connect: func(name string) (*envoybustest.Client, error) {
				return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name), envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
			},
			Pool: rig.Database.Pool, Leases: leases, Broker: serverDeps.Events, Attributor: delivery.NewAttributor(),
		}
		if withReader {
			intake.GitHub = serverDeps.GitHub
			if intake.GitHub == nil {
				t.Fatal("the full intake fixture has no GitHub reader")
			}
		}
		stop, err := delivery.StartIntakes(ctx, intake)
		if err != nil {
			t.Fatal(err)
		}
		return func() { cancel(); stop() }
	}
	stop := start(false)
	t.Cleanup(stop)
	read := natsgo.Context(testwait.ReadingContext(t))
	testwait.Until(t, "the original pull intake to bind", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, read)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprint(info.PushBound), info.PushBound
	})

	owner, name, _ := strings.Cut(repo, "/")
	repositoryID, _ := apitest.TestPullIDs(repo, 0)
	repository := map[string]any{"id": repositoryID, "full_name": repo, "name": name, "owner": map[string]any{"login": owner}}
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	listener := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	for _, event := range []struct {
		number int
		head   string
		at     time.Time
	}{{retained, head, at}, {retargeted, head, at}, {retained, strings.Repeat("e", 40), at.Add(-time.Second)}} {
		number := event.number
		_, pullID := apitest.TestPullIDs(repo, number)
		payload, err := json.Marshal(map[string]any{"action": "opened", "number": number, "repository": repository, "pull_request": map[string]any{
			"id": pullID, "number": number, "state": "open", "title": "Add widget support", "body": body,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "user": map[string]any{"login": "example-author"},
			"updated_at": event.at.Format(time.RFC3339), "head": map[string]any{"sha": event.head, "ref": "legion/work", "repo": repository},
			"base": map[string]any{"sha": signedPullBase, "ref": "main", "repo": repository},
		}})
		if err != nil {
			t.Fatal(err)
		}
		apitest.PostSignedDelivery(t, listener, secret, "pull_request", uuid.NewString(), payload, nil)
		message, err := js.GetLastMsg(stream, contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(number)), read)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the original intake to acknowledge the signed delivery", func() (string, bool) {
			info, err := js.ConsumerInfo(stream, durable, read)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor %d, signed message %d", info.AckFloor.Stream, message.Sequence), info.AckFloor.Stream >= message.Sequence
		})
	}
	providerReads := testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repo, body)
	rig.SetPlan(t,
		map[string]any{"id": "retained", "role": "tester", "repository": repo, "pull_request": retained},
		map[string]any{"id": "provider", "role": "tester", "repository": repo, "pull_request": providerOnly},
		map[string]any{"id": "retargeted", "role": "tester", "repository": repo, "pull_request": retargeted},
	)
	if got := providerReads.Load(); got != 1 {
		t.Fatalf("plan registration made %d reads of the provider-only pull, want one", got)
	}
	_, retargetedID := apitest.TestPullIDs(repo, retargeted)
	checked := time.Now()
	url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, retargeted)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: retargeted, PullRepositoryID: repositoryID, PullRequestID: retargetedID, HeadSHA: head,
		HeadRef: "legion/work", BaseRef: "release", State: "open", VerifiedHeadRepository: repo, CheckedAt: &checked,
		IssueKey: &rig.Issue.Key, AttributionComplete: true, AttributionSource: "body", URL: url,
	}); err != nil {
		t.Fatal(err)
	}
	if err := delivery.NewAttributor().LeaveLinkedHeadsUnread(t.Context(), rig.Database.Pool, []string{url}); err != nil {
		t.Fatal(err)
	}
	stop()
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = $2 and base_ref = 'release' and event_at = $3 and checked_at is null`, repo, retargeted, at); got != 1 {
		t.Fatalf("provider retarget followed by normal invalidation leaves %d rows with the old event time and no check time, want one", got)
	}
	apitest.SeedExec(t, rig.Database, "restore the pre-upgrade schema with the applied delivery receipts intact",
		`alter table pull_request_heads drop column signed_launch_observation`)
	apitest.SeedExec(t, rig.Database, "restore pre-upgrade migration history", `delete from schema_migrations where version = $1`, migration)
	applied, err := storetest.MigrateVersions(t.Context(), rig.Database, []int{migration})
	if err != nil || !slices.Equal(applied, []int{migration}) {
		t.Fatalf("upgrade the populated database: applied %v: %v", applied, err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where repo = $1 and signed_launch_observation is not null`, repo); got != 0 {
		t.Fatalf("before restarting the intake, %d pulls have new launch observations, want zero", got)
	}
	before := rig.Github.Requests()
	stop = start(false)
	t.Cleanup(stop)
	waitForObservation := func(what string) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			return apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = $2 and signed_launch_observation is not null`, repo, retained) == 1
		})
	}
	waitForObservation("the restarted readerless intake to recover the retained exact signed observation")
	for _, tc := range []struct {
		task   string
		number int
		status int
	}{{"retained", retained, http.StatusOK}, {"provider", providerOnly, http.StatusServiceUnavailable}, {"retargeted", retargeted, http.StatusServiceUnavailable}} {
		team := uuid.NewString()
		attempt := rig.Take(t, tc.task, team)
		binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo, PullRequest: tc.number,
			Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt)}
		answer := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
		count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
		if tc.status != http.StatusOK {
			apitest.RequireRefused(t, answer, tc.status, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			if count != 0 {
				t.Fatalf("%s wrote %d launch rows, want zero", tc.task, count)
			}
			continue
		}
		got := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the queued task to the retained signed pull", answer, tc.status)).Placement
		_, pullID := apitest.TestPullIDs(repo, retained)
		want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: repo, PullRequest: retained, Revision: head, RepositoryID: repositoryID, PullID: pullID}
		if got == nil || *got != want || count != 1 {
			t.Fatalf("placement = %+v with %d saved launches, want %+v with one", got, count, want)
		}
	}
	stop()
	apitest.SeedExec(t, rig.Database, "leave the observation owed for the full intake",
		`update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`, repo, retained)
	t.Cleanup(start(true))
	waitForObservation("the new full intake to recover the retained exact signed observation")
	if got := rig.Github.Requests() - before; got != 0 {
		t.Fatalf("upgrade and launch attempts sent %d GitHub requests, want zero", got)
	}
}
