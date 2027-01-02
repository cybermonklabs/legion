//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	const providerOnly, retargeted, retained, rolledBack, merged, mixedCase, inferredOpen = 73, 74, 75, 76, 77, 78, 79
	const legacyReturnedHead, returnedHead, lateApplied = 71, 72, 80
	const githubSpelling = "Acme/Widgets"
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

	at := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Truncate(time.Second).Add(-time.Minute)
	repositoryID, _ := apitest.TestPullIDs(repo, 0)
	body := "Dispatch: " + rig.Issue.Key
	listener := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	send := func(eventRepo string, number int, eventHead string, eventAt time.Time, action string) {
		t.Helper()
		owner, name, _ := strings.Cut(eventRepo, "/")
		repository := map[string]any{"id": repositoryID, "full_name": eventRepo, "name": name, "owner": map[string]any{"login": owner}}
		_, pullID := apitest.TestPullIDs(repo, number)
		pull := map[string]any{
			"id": pullID, "number": number, "state": "open", "title": "Add widget support", "body": body,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", eventRepo, number), "user": map[string]any{"login": "example-author"},
			"updated_at": eventAt.Format(time.RFC3339), "head": map[string]any{"sha": eventHead, "ref": "legion/work", "repo": repository},
			"base": map[string]any{"sha": signedPullBase, "ref": "main", "repo": repository},
		}
		if number == inferredOpen {
			delete(pull, "state")
		}
		if action == "closed" {
			pull["state"], pull["merged"] = "closed", true
			pull["merged_at"], pull["merge_commit_sha"] = eventAt.Format(time.RFC3339), strings.Repeat("a", 40)
		}
		payload, err := json.Marshal(map[string]any{"action": action, "number": number, "repository": repository, "pull_request": pull})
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
	send(repo, legacyReturnedHead, head, at, "opened")
	send(repo, returnedHead, head, at, "opened")
	send(repo, retained, head, at, "opened")
	send(repo, retargeted, head, at, "opened")
	send(repo, retained, strings.Repeat("e", 40), at.Add(-time.Second), "opened")
	send(repo, rolledBack, head, at, "opened")
	send(repo, merged, head, at, "closed")
	send(githubSpelling, mixedCase, head, at, "opened")
	send(repo, inferredOpen, head, at, "opened")
	apitest.SeedExec(t, rig.Database, "retain the row key at the spelling used by plan registration",
		`update pull_request_heads set repo = lower(repo) where lower(repo) = $1 and number = $2`, repo, mixedCase)
	providerReads := testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repo, body)
	_, lateID := apitest.TestPullIDs(repo, lateApplied)
	readAt := at.Add(2 * time.Second)
	serveSignedLaunchRefresh(t, rig, repo, lateApplied, repositoryID, lateID, head, "main", readAt)
	rig.SetPlan(t,
		map[string]any{"id": "returned-head", "role": "tester", "repository": repo, "pull_request": returnedHead},
		map[string]any{"id": "legacy-returned-head", "role": "tester", "repository": repo, "pull_request": legacyReturnedHead},
		map[string]any{"id": "late-applied", "role": "tester", "repository": repo, "pull_request": lateApplied},
		map[string]any{"id": "retained", "role": "tester", "repository": repo, "pull_request": retained},
		map[string]any{"id": "provider", "role": "tester", "repository": repo, "pull_request": providerOnly},
		map[string]any{"id": "retargeted", "role": "tester", "repository": repo, "pull_request": retargeted},
		map[string]any{"id": "rolled-back", "role": "tester", "repository": repo, "pull_request": rolledBack},
		map[string]any{"id": "merged", "role": "tester", "repository": repo, "pull_request": merged},
		map[string]any{"id": "mixed-case", "role": "tester", "repository": repo, "pull_request": mixedCase},
		map[string]any{"id": "inferred-open", "role": "tester", "repository": repo, "pull_request": inferredOpen},
	)
	if got := providerReads.Load(); got != 1 {
		t.Fatalf("plan registration made %d reads of the provider-only pull, want one", got)
	}
	_, retainedID := apitest.TestPullIDs(repo, retained)
	serveSignedLaunchRefresh(t, rig, repo, retained, repositoryID, retainedID, head, "main", readAt)
	deps := api.ServerDepsForTest(rig.Served)
	if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, retained, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = $2 and event_at = $3 and checked_at is not null`, repo, retained, readAt); got != 1 {
		t.Fatalf("the provider read left %d current rows for the retained pull at %s, want one", got, readAt)
	}
	if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, lateApplied, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = $2 and event_at = $3 and head_sha = $4 and signed_launch_observation is null`,
		repo, lateApplied, readAt, head); got != 1 {
		t.Fatalf("before the first signed event the provider supplied %d matching rows, want one", got)
	}
	send(repo, lateApplied, head, at, "opened")
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = $2 and event_at = $3 and head_sha = $4`, repo, lateApplied, readAt, head); got != 1 {
		t.Fatalf("the late application changed the provider's timestamp or head (matching rows: %d)", got)
	}
	_, legacyID := apitest.TestPullIDs(repo, legacyReturnedHead)
	legacy := delivery.PullRequestHead{
		Repo: repo, Number: legacyReturnedHead, PullRepositoryID: repositoryID, PullRequestID: legacyID,
		HeadSHA: strings.Repeat("c", 40), HeadRef: "legion/work", BaseRef: "main", State: "open", VerifiedHeadRepository: repo,
		IssueKey: &rig.Issue.Key, AttributionComplete: true, AttributionSource: "body",
		URL:     fmt.Sprintf("https://github.com/%s/pull/%d", repo, legacyReturnedHead),
		EventAt: &at, FromEvent: true, Before: head,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, legacy); err != nil {
		t.Fatal(err)
	}
	serveSignedLaunchRefresh(t, rig, repo, legacyReturnedHead, repositoryID, legacyID, head, "main", at)
	for range 2 {
		if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, legacyReturnedHead, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads h
		join pull_request_former_heads f using (repo, number, head_sha)
		where h.repo = $1 and h.number = $2 and h.head_sha = $3 and h.event_at = $4
		  and h.checked_at is not null and h.verified_repository_head_sha = h.head_sha
		  and h.verified_repository_event_at = h.event_at`,
		repo, legacyReturnedHead, head, at); got != 1 {
		t.Fatalf("the legacy pull now at the replaced head has %d matching former-head rows, want one", got)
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
	apitest.SeedExec(t, rig.Database, "restore the pre-upgrade schema with the applied delivery receipts intact", `
		drop trigger if exists record_pull_launch_receipt_order on public.applied_deliveries;
		drop function if exists public.record_pull_launch_receipt_order();
		alter table public.applied_deliveries drop column if exists pull_launch_receipt_order;
		drop trigger if exists invalidate_signed_launch_observation on public.pull_request_heads;
		drop function if exists public.invalidate_signed_launch_observation();
		alter table public.pull_request_heads drop column signed_launch_observation,
		    drop column if exists signed_launch_facts_order;
		drop sequence if exists public.pull_launch_write_order`)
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
	waitForObservation := func(t *testing.T, what string, number int) {
		t.Helper()
		testwait.WithinPolling(t, 8*time.Second, 25*time.Millisecond, what, func() bool {
			return apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = $2 and signed_launch_observation is not null`, repo, number) == 1
		})
	}
	waitForObservation(t, "recovery to process the retained open pull", rolledBack)
	for _, tc := range []struct {
		task   string
		number int
		status int
	}{
		{"retained", retained, http.StatusOK},
		{"late-applied", lateApplied, http.StatusOK},
		{"legacy-returned-head", legacyReturnedHead, http.StatusServiceUnavailable},
		{"provider", providerOnly, http.StatusServiceUnavailable},
		{"retargeted", retargeted, http.StatusServiceUnavailable},
		{"merged", merged, http.StatusOK},
		{"mixed-case", mixedCase, http.StatusOK},
		{"inferred-open", inferredOpen, http.StatusOK},
	} {
		t.Run(tc.task, func(t *testing.T) {
			if tc.status == http.StatusOK {
				waitForObservation(t, "recovery to record the matching signed notification", tc.number)
			}
			team := uuid.NewString()
			attempt := rig.Take(t, tc.task, team)
			binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo, PullRequest: tc.number,
				Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt)}
			answer := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
			count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
			t.Logf("launch confirmation HTTP %d, saved launches %d", answer.Code, count)
			if tc.status != http.StatusOK {
				apitest.RequireRefused(t, answer, tc.status, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if count != 0 {
					t.Fatalf("%s wrote %d launch rows, want zero", tc.task, count)
				}
				return
			}
			got := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the queued task to the retained signed pull", answer, tc.status)).Placement
			_, pullID := apitest.TestPullIDs(repo, tc.number)
			want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: repo, PullRequest: tc.number, Revision: head, RepositoryID: repositoryID, PullID: pullID}
			if got == nil || *got != want || count != 1 {
				t.Fatalf("placement = %+v with %d saved launches, want %+v with one", got, count, want)
			}
		})
	}
	stop()
	apitest.SeedExec(t, rig.Database, "leave the observation owed for the full intake",
		`update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`, repo, retained)
	stop = start(true)
	t.Cleanup(stop)
	t.Run("full-intake", func(t *testing.T) {
		waitForObservation(t, "the full intake to recover the retained signed observation", retained)
	})
	if got := rig.Github.Requests() - before; got != 0 {
		t.Fatalf("upgrade and launch attempts sent %d GitHub requests, want zero", got)
	}
	stop()
	var oldObservation []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select signed_launch_observation from pull_request_heads
		where repo = $1 and number = $2`, repo, rolledBack).Scan(&oldObservation); err != nil || len(oldObservation) == 0 {
		t.Fatalf("read the observation saved before rolling back: %s, %v", oldObservation, err)
	}
	stop = start(false)
	t.Cleanup(stop)
	nextHead := strings.Repeat("c", 40)
	send(repo, rolledBack, nextHead, at.Add(3*time.Second), "synchronize")
	stop()
	apitest.SeedExec(t, rig.Database, "restore the stale mark an older intake would have left alone",
		`update pull_request_heads set signed_launch_observation = $3::jsonb where repo = $1 and number = $2`, repo, rolledBack, oldObservation)
	team := uuid.NewString()
	attempt := rig.Take(t, "rolled-back", team)
	binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo, PullRequest: rolledBack, Revision: nextHead}
	confirm := func() *httptest.ResponseRecorder {
		t.Helper()
		binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
		return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
	}
	apitest.RequireRefused(t, confirm(), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	launches := func() int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
	}
	if got := launches(); got != 0 {
		t.Fatalf("confirmation with the stale mark saved %d launches, want zero", got)
	}
	stop = start(false)
	t.Cleanup(stop)
	testwait.Eventually(t, "the restarted intake to replace the stale mark left by the older build", func() bool {
		return apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
			where repo = $1 and number = $2 and head_sha = $3 and signed_launch_observation is not null
			  and signed_launch_observation <> $4::jsonb`, repo, rolledBack, nextHead, oldObservation) == 1
	})
	_, rolledBackID := apitest.TestPullIDs(repo, rolledBack)
	placement := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind after recovering past a stale mark", confirm(), http.StatusOK)).Placement
	if placement == nil || placement.Repository != repo || placement.PullRequest != rolledBack || placement.Revision != nextHead ||
		placement.RepositoryID != repositoryID || placement.PullID != rolledBackID || launches() != 1 {
		t.Fatalf("recovered placement = %+v with %d launches, want the updated signed pull and one launch", placement, launches())
	}
	if got := rig.Github.Requests() - before; got != 0 {
		t.Fatalf("rollout recovery and launch confirmation sent %d GitHub requests, want zero", got)
	}
	stop()
	t.Run("unsigned-return-to-signed-head", func(t *testing.T) {
		_, pullID := apitest.TestPullIDs(repo, returnedHead)
		for i, revision := range []string{nextHead, head} {
			updated := at.Add(time.Duration(4+i) * time.Second)
			serveSignedLaunchRefresh(t, rig, repo, returnedHead, repositoryID, pullID, revision, "main", updated)
			if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, returnedHead, time.Now()); err != nil {
				t.Fatal(err)
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = $2 and head_sha = $3 and event_at = $4 and signed_launch_observation is null`,
				repo, returnedHead, revision, updated); got != 1 {
				t.Fatalf("the provider read left %d rows with head %s, time %s and no signed observation, want one", got, revision, updated)
			}
		}
		apitest.SeedExec(t, rig.Database, "leave the later pull owed for the restarted intake",
			`update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`, repo, retained)
		stop := start(false)
		t.Cleanup(stop)
		waitForObservation(t, "the restarted intake to check past the twice-refreshed pull", retained)
		team := uuid.NewString()
		attempt := rig.Take(t, "returned-head", team)
		binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo, PullRequest: returnedHead,
			Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt)}
		requests := rig.Github.Requests()
		answer := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
		count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches
			where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
		t.Logf("launch confirmation HTTP %d, saved launches %d, GitHub calls %d", answer.Code, count, rig.Github.Requests()-requests)
		apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
		if count != 0 || rig.Github.Requests() != requests {
			t.Fatalf("the pending launch saved %d rows and made %d GitHub calls, want zero of each", count, rig.Github.Requests()-requests)
		}
		send(repo, returnedHead, head, at.Add(3*time.Second), "synchronize")
		stop()
		apitest.SeedExec(t, rig.Database, "leave the late-applied signed observation for recovery",
			`update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`, repo, returnedHead)
		stop = start(false)
		t.Cleanup(stop)
		waitForObservation(t, "the restarted intake to recover the later Dispatch receipt with the older GitHub time", returnedHead)
		if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
			where repo = $1 and number = $2 and event_at = $3 and head_sha = $4`, repo, returnedHead, at.Add(5*time.Second), head); got != 1 {
			t.Fatalf("recovery left %d rows with the unchanged provider timestamp and head, want one", got)
		}
		updated := at.Add(6 * time.Second)
		serveSignedLaunchRefresh(t, rig, repo, returnedHead, repositoryID, pullID, nextHead, "main", updated)
		if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, returnedHead, time.Now()); err != nil {
			t.Fatal(err)
		}
		send(repo, returnedHead, head, updated.Add(time.Second), "synchronize")
		stop()
		apitest.SeedExec(t, rig.Database, "leave the second signed observation for recovery",
			`update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`, repo, returnedHead)
		t.Cleanup(start(false))
		waitForObservation(t, "the restarted intake to recover the second signed event after the unsigned replacement", returnedHead)
		binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
		answer = rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
		placement := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the returned head after a new signed event", answer, http.StatusOK)).Placement
		if placement == nil || placement.RepositoryID != repositoryID || placement.PullID != pullID || placement.Revision != head {
			t.Fatalf("confirmation after the signed event = %+v, want the original pull IDs and confirmed head", placement)
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches
			where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt); count != 1 {
			t.Fatalf("confirmation after recovering the second event saved %d launches, want one", count)
		}
	})
}
