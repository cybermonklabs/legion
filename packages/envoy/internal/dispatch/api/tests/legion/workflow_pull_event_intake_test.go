//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	"github.com/cybermonklabs/legion/packages/envoy/webhooktest"
)

func TestSignedPullIntakeWithoutGitHub(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)

	t.Run("a recreated repository supersedes the old merged pull", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		observe(number, repositoryID, pullID, at, "opened", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
		observe(number, repositoryID, pullID, at.Add(time.Second), "closed", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
		observe(number, repositoryID+1, pullID+1, at.Add(2*time.Second), "opened", "A new project under the same repository name.")
		checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "open", "", true, false)
		observe(number, repositoryID, pullID, at.Add(time.Second), "closed", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "open", "", true, false)
	})

	t.Run("a signed edit supplies attribution previously owed", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		observe(number, repositoryID, pullID, at, "opened", "This change addresses "+rig.Issue.Key+".")
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", "", false, true)
		observe(number, repositoryID, pullID, at.Add(time.Second), "edited", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	})
}

const signedPullBase = "0000000000000000000000000000000000000001"

func startSignedPullIntake(t *testing.T, rig testserver.TaskWorkflowRig) func(number int, repositoryID, pullID int64, at time.Time, action, body string) {
	t.Helper()
	rig.ServeRepositoryRead(apitest.SettlementRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.SettlementRepo)

	rejectRead := func(w http.ResponseWriter, request *http.Request) {
		t.Errorf("the pull request intake made a GitHub request: %s %s", request.Method, request.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}
	repoPath := "/repos/" + apitest.SettlementRepo
	rig.Github.Answer(http.MethodGet, repoPath+"/installation", rejectRead)
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, apitest.SettlementPull), rejectRead)
	rig.Github.Answer(http.MethodGet, repoPath, rejectRead)
	rig.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), rejectRead)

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
	callers, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	deps := api.ServerDepsForTest(rig.Served)
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name), envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
		},
		Pool: rig.Database.Pool, Leases: leases, Broker: deps.Events, Attributor: deps.Attributor,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })
	js := publisher.JS()
	const stream, durable = testnatsstream.NotificationsStream, "delivery-pull-requests"
	wait := natsgo.Context(testwait.ReadingContext(t))
	testwait.Until(t, "the pull request durable to bind", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push bound = %t", info.PushBound), info.PushBound
	})

	const secret = "report-pull-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	owner, name, _ := strings.Cut(apitest.SettlementRepo, "/")
	return func(number int, repositoryID, pullID int64, at time.Time, action, body string) {
		t.Helper()
		repository := map[string]any{"id": repositoryID, "full_name": apitest.SettlementRepo, "name": name, "owner": map[string]any{"login": owner}}
		pull := map[string]any{
			"id": pullID, "number": number, "state": "open", "title": "Add widget support",
			"body": body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SettlementRepo, number),
			"user": map[string]any{"login": "example-author"}, "updated_at": at.Format(time.RFC3339),
			"head": map[string]any{"sha": apitest.TaskWorkflowHead, "ref": "legion/work", "repo": repository},
			"base": map[string]any{"sha": signedPullBase, "ref": "main", "repo": repository},
		}
		if action == "closed" {
			pull["state"], pull["merged"] = "closed", true
			pull["merge_commit_sha"], pull["merged_at"] = apitest.TaskWorkflowHead, at.Format(time.RFC3339)
		}
		payload, err := json.Marshal(map[string]any{"action": action, "number": number, "repository": repository, "pull_request": pull})
		if err != nil {
			t.Fatal(err)
		}
		apitest.PostSignedDelivery(t, route, secret, "pull_request", uuid.NewString(), payload, nil)
		wait := natsgo.Context(testwait.Context(t))
		subject := contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(number))
		stored, err := js.GetLastMsg(stream, subject, wait)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the pull request durable to acknowledge the webhook", func() (string, bool) {
			info, err := js.ConsumerInfo(stream, durable, wait)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("acknowledged through %d, want %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
	}
}

func checkSignedPullHead(t *testing.T, rig testserver.TaskWorkflowRig, number int, repositoryID, pullID int64, state, issue string, complete, readDue bool) {
	t.Helper()
	var gotRepository, gotPull int64
	var gotHead, gotBase, gotBaseSHA, gotState, gotIssue string
	var gotComplete, awaitingRead bool
	err := rig.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, head_sha, base_ref,
		base_sha, state, coalesce(issue_key, ''), attribution_complete, checked_at is null
		from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, number).
		Scan(&gotRepository, &gotPull, &gotHead, &gotBase, &gotBaseSHA, &gotState, &gotIssue, &gotComplete, &awaitingRead)
	if err != nil {
		t.Fatal(err)
	}
	if gotRepository != repositoryID || gotPull != pullID || gotHead != apitest.TaskWorkflowHead || gotBase != "main" || gotBaseSHA != signedPullBase ||
		gotState != state || gotIssue != issue || gotComplete != complete || awaitingRead != readDue {
		t.Fatalf("stored pull = (%d, %d) at %s against %s (%s), state %q, issue %q, complete %t, read due %t; want (%d, %d) at %s against main (%s), state %q, issue %q, complete %t, read due %t",
			gotRepository, gotPull, gotHead, gotBase, gotBaseSHA, gotState, gotIssue, gotComplete, awaitingRead,
			repositoryID, pullID, apitest.TaskWorkflowHead, signedPullBase, state, issue, complete, readDue)
	}
}
