//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestLegacyOpeningTesterRequiresCurrentRepositoryProof(t *testing.T) {
	for _, tc := range []struct {
		name    string
		claim   bool
		replace bool
		fresh   bool
	}{
		{name: "direct_current"},
		{name: "direct_replacement", replace: true},
		{name: "freshly_verified_replacement", replace: true, fresh: true},
		{name: "merge_bot_current", claim: true},
		{name: "merge_bot_replacement", claim: true, replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			ctx := t.Context()
			const repo, number = "acme/widgets", 73
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			apitest.SeedExec(t, rig.Database, "retain an opening reference from before immutable IDs were imported", `
				update events set payload = jsonb_set(payload, '{opening_github_reference}',
					jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request'))
				where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key, repo, number)
			originalID, originalPull := apitest.TestPullIDs(repo, number)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			head := delivery.PullRequestHead{
				Repo: repo, Number: number, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "opening-check", BaseRef: "main",
				State: "open", EventAt: &at, CheckedAt: &at, PullRepositoryID: originalID, PullRequestID: originalPull,
				IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				URL: "https://github.com/acme/widgets/pull/73",
			}
			if !tc.claim {
				head.VerifiedHeadRepository = repo
			}
			if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
				t.Fatal(err)
			}
			if tc.claim {
				apitest.SeedExec(t, rig.Database, "store only the merge-bot observation on the original opening", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					values ($1, $2, $3, $4, $5, true)`, repo, number, head.HeadSHA, at, rig.Issue.Key)
				var exactColumns bool
				if err := rig.Database.Pool.QueryRow(ctx, `select exists (select from information_schema.columns
					where table_schema = 'public' and table_name = 'merge_bot_pull_request_claims'
					and column_name = 'verified_pull_repository_id')`).Scan(&exactColumns); err != nil {
					t.Fatal(err)
				}
				if exactColumns {
					apitest.SeedExec(t, rig.Database, "attach the supplying provider IDs on schemas that record them", `
						update merge_bot_pull_request_claims set verified_pull_repository_id = $3, verified_pull_request_id = $4
						where repo = $1 and number = $2`, repo, number, originalID, originalPull)
				}
			}
			if got, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number); err != nil || got.InRepository == nil || !*got.InRepository {
				t.Fatalf("fixture premise: exact opening has current own-repository proof: %+v, %v", got, err)
			}
			opening := testserver.ReadOriginalPullWorkflow(t, rig).OpeningPullRequest
			if opening == nil || opening.Repository != repo || opening.Number != number || opening.RepositoryID != 0 || opening.PullID != 0 {
				t.Fatalf("fixture premise: use a legacy opening with no immutable IDs: %+v", opening)
			}
			apitest.WantStatus(t, "select the authenticated check-only default", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 1,
				"tasks": []map[string]any{
					{"id": "test", "role": "tester"},
					{"id": "acceptance", "role": "acceptance", "needs": []string{"test"}, "repository": repo, "pull_request": number, "merges": true},
				},
			}), http.StatusOK)
			var boundRepo, boundPull int64
			if err := rig.Database.Pool.QueryRow(ctx, `select original_repository_id, original_pull_request_id
				from workflow_task_pull_requests where repo = $1 and number = $2 and issue_key = $3`,
				repo, number, rig.Issue.Key).Scan(&boundRepo, &boundPull); err != nil || boundRepo != originalID || boundPull != originalPull {
				t.Fatalf("fixture premise: selected plan binds the original provider IDs: %d/%d, %v", boundRepo, boundPull, err)
			}
			team := uuid.NewString()
			attempt := rig.Take(t, "test", team)
			if tc.replace {
				head.State, head.MergeCommitSHA, head.MergedAt = "merged", strings.Repeat("e", 40), &at
				head.PullRepositoryID, head.PullRequestID = originalID+1, originalPull+1
				head.VerifiedHeadRepository = ""
				if tc.fresh {
					head.VerifiedHeadRepository = repo
				}
				head.FromEvent = true
				if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
					t.Fatal(err)
				}
				current, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
				if err != nil || current.RepositoryID != originalID+1 || current.PullRequestID != originalPull+1 ||
					current.Head != head.HeadSHA || current.State != "merged" || current.EventAt == nil || !current.EventAt.Equal(at) {
					t.Fatalf("fixture premise: exact replacement with the same head and time: %+v, %v", current, err)
				}
				if tc.fresh && (current.InRepository == nil || !*current.InRepository) {
					t.Fatalf("fixture premise: the replacement has fresh proof of its own repository: %+v", current)
				}
			}
			pullReads := testserver.ServeOriginalPull(t, rig, http.StatusServiceUnavailable, repo)
			path := "/runs/" + attempt + "/launches/1"
			worker := rig.Worker(t, "session-legacy-opening-test").Token
			binding := report.Binding{
				TeamRun: team, Session: worker, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, attempt), Revision: head.HeadSHA,
			}
			if tc.name == "direct_current" {
				binding.Session = ""
			}
			response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
			var launches int
			if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt).Scan(&launches); err != nil {
				t.Fatal(err)
			}
			if tc.replace {
				if response.Code != http.StatusConflict || launches != 0 || pullReads.Load() != 0 || !strings.Contains(response.Body.String(), "RUN_REPORT_CONFLICT") {
					t.Fatalf("legacy tester launch used a replaced opening: status=%d launches=%d provider reads=%d body=%s", response.Code, launches, pullReads.Load(), response.Body)
				}
				_, explanation := testserver.RefusalOf(t, response)
				if !strings.Contains(explanation, "pull request #73") ||
					!strings.Contains(explanation, "could not confirm the assigned pull and its current head") ||
					strings.Contains(explanation, repo) {
					t.Fatalf("replacement refusal gave %q, want pull number and proof failure without the repository name", explanation)
				}
				return
			}
			confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the tester with the still-current observation", response, http.StatusOK))
			if p := confirmation.Placement; p == nil || p.Repository != repo || p.PullRequest != number ||
				p.RepositoryID != originalID || p.PullID != originalPull ||
				p.Revision != head.HeadSHA || launches != 1 || pullReads.Load() != 0 {
				t.Fatalf("current legacy proof placement=%+v launches=%d provider reads=%d", p, launches, pullReads.Load())
			}
			apitest.SeedExec(t, rig.Database, "restore the zero-ID placement saved before upgrade", `
				update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
			if tc.claim {
				marked, err := delivery.NewAttributor().LeaveClosedHeadsUnread(ctx, rig.Database.Pool, repo, head.HeadRef, strings.Repeat("0", 40), "")
				if err != nil || marked != 1 {
					t.Fatalf("fixture premise: the ordinary deleted-branch observation marks the open head unread: count=%d err=%v", marked, err)
				}
				current, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
				if err != nil || current.InRepository != nil || current.RepositoryID != originalID || current.PullRequestID != originalPull {
					t.Fatalf("fixture premise: the same original pull temporarily has unread claim proof: %+v, %v", current, err)
				}
				workflow, err := workflowstore.ReadTaskWorkflow(ctx, rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				if projected := workflow.Pull(repo, number); projected == nil || projected.Head != "" || current.Head != head.HeadSHA {
					t.Fatalf("fixture premise: the locked read still has the exact head, but the workflow omits its unproved head: current=%+v workflow=%+v", current, projected)
				}
			}
			binding.Session = worker
			reconfirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the saved legacy placement",
				rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK))
			want := *confirmation.Placement
			want.RepositoryID, want.PullID = 0, 0
			if p := reconfirmed.Placement; p == nil || *p != want || pullReads.Load() != 0 {
				t.Fatalf("reconfirmation rewrote the saved placement or read GitHub: placement=%+v want=%+v reads=%d",
					p, want, pullReads.Load())
			}
			if tc.claim {
				wrongBinding := binding
				wrongBinding.BindingID = uuid.NewString()
				apitest.RequireRefusedNaming(t, "refuse a different binding for the same session while proof is unread",
					rig.Call(t, http.MethodPut, path, rig.Daemon, wrongBinding), http.StatusConflict, "RUN_REPORT_CONFLICT")
				apitest.SeedExec(t, rig.Database, "move the unread original pull to a different head", `
					update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`,
					repo, number, strings.Repeat("a", len(head.HeadSHA)))
				apitest.RequireRefusedNaming(t, "refuse replay after the unread original changes head",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict, "RUN_REPORT_CONFLICT")
				if pullReads.Load() != 0 {
					t.Fatalf("the refused replays read GitHub %d times, want zero", pullReads.Load())
				}
			}
			var storedSession, storedBinding string
			var storedPlacement report.Placement
			if err := rig.Database.Pool.QueryRow(ctx, `select session, binding_id::text, placement,
				(select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2)
				from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
				rig.Issue.Key, attempt).Scan(&storedSession, &storedBinding, &storedPlacement, &launches); err != nil ||
				storedSession != worker || storedBinding != binding.BindingID || storedPlacement != want || launches != 1 {
				t.Fatalf("reconfirmation changed the launch: session=%q binding=%q placement=%+v launches=%d err=%v",
					storedSession, storedBinding, storedPlacement, launches, err)
			}
		})
	}
}

func TestSignedDeletedHeadSupersedesSameUpdateDirectProof(t *testing.T) {
	for _, window := range []bool{false, true} {
		for _, directFirst := range []bool{false, true} {
			for _, closeIssue := range []bool{false, true} {
				t.Run(fmt.Sprintf("window=%t/direct_first=%t/close=%t", window, directFirst, closeIssue), func(t *testing.T) {
					checkSameUpdateDeletedHead(t, window, directFirst, closeIssue, false)
				})
			}
		}
	}
}

func TestSignedDeletionOfRenamedPullSupersedesItsFormerRepositoryProof(t *testing.T) {
	for _, directFirst := range []bool{false, true} {
		for _, closeIssue := range []bool{false, true} {
			t.Run(fmt.Sprintf("direct_first=%t/close=%t", directFirst, closeIssue), func(t *testing.T) {
				checkSameUpdateDeletedHead(t, false, directFirst, closeIssue, true)
			})
		}
	}
}

func checkSameUpdateDeletedHead(t *testing.T, window, directFirst, closeIssue, renamed bool) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	ctx := t.Context()
	const repo, number, revision = "acme/widgets", 73, apitest.TaskWorkflowHead
	repoID, pullID := apitest.TestPullIDs(repo, number)
	providerAt := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Truncate(time.Second).Add(-time.Minute)
	providerTime := providerAt.Format(time.RFC3339Nano)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.SeedExec(t, rig.Database, "keep the discovered default branch independently of merge-window intake", `
		insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())
		on conflict (repo) do update set default_branch = excluded.default_branch`, repo)
	pull := apitest.AfterMergePull(rig.Issue.Key, number, revision, "legion/work", "main", strings.Repeat("e", 40), providerTime)
	pull["updated_at"], pull["body"] = providerTime, "Dispatch: "+rig.Issue.Key
	action, wantState := "closed", "merged"
	if !closeIssue {
		action, wantState = "edited", "open"
		pull["state"], pull["merged"] = "open", false
		delete(pull, "merged_at")
		delete(pull, "merge_commit_sha")
		apitest.SeedExec(t, rig.Database, "keep the original opening without imported IDs", `
			update events set payload = jsonb_set(payload, '{opening_github_reference}',
				jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request'))
			where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key, repo, number)
	}
	base := pull["base"].(map[string]any)
	base["sha"] = strings.Repeat("b", 40)
	repository := base["repo"].(map[string]any)
	repository["name"], repository["owner"] = "widgets", map[string]string{"login": "acme"}
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	rig.Github.Answer(http.MethodGet, path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, []any{})
	})
	var reads atomic.Int64
	var hold atomic.Bool
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseRead) })
	defer release()
	rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, request *http.Request) {
		reads.Add(1)
		if hold.CompareAndSwap(true, false) {
			close(readStarted)
			select {
			case <-releaseRead:
			case <-request.Context().Done():
				return
			}
		}
		core.WriteJSON(w, http.StatusOK, pull)
	})

	deps := api.ServerDepsForTest(rig.Served)
	var repos []string
	if window {
		repos = []string{repo}
	}
	attributor := delivery.NewAttributor().WithMergeWindow(repos)
	direct := func(at time.Time) error {
		return attributor.RefreshPullRequestHead(ctx, rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, number, at)
	}
	current := func() workflowstore.TaskPullHead {
		t.Helper()
		h, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
		if err != nil || h.Head != revision || h.RepositoryID != repoID || h.PullRequestID != pullID ||
			h.EventAt == nil || !h.EventAt.Equal(providerAt) || h.State != wantState {
			t.Fatalf("observation does not name the unchanged provider subject: %+v, %v", h, err)
		}
		return h
	}
	if err := direct(time.Now()); err != nil {
		t.Fatal(err)
	}
	if h := current(); h.InRepository == nil || !*h.InRepository || h.Issue != rig.Issue.Key || reads.Load() != 1 {
		t.Fatalf("positive control did not prove the original attributed head: %+v, direct reads=%d", h, reads.Load())
	}
	t.Logf("direct positive: %s#%d IDs=%d/%d head=%s state=%s update=%s", repo, number, repoID, pullID, revision, wantState, providerTime)
	closeRig := testserver.CloseRig{RouteTour: rig.RouteTour, Issue: rig.Issue.Key, Daemon: rig.Daemon}
	worker := rig.Worker(t, "session-signed-head-deletion")
	team := uuid.NewString()
	var attempt string
	if closeIssue {
		rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
		attempt = rig.Take(t, "work", team)
		binding := rig.Confirm(t, attempt, team, worker)
		apitest.WantStatus(t, "accept work of the positively read original", rig.Submit(t, attempt, binding, worker, report.Facts{
			Summary: "Completed the original pull", Commit: revision, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID},
		}), http.StatusOK)
		if state := closeRig.CloseState(t, testserver.TourPerson("alice")); state.State != "open" || len(state.Blockers) != 0 {
			t.Fatalf("positive control: the same work must be eligible for verified close: %+v", state)
		}
	} else {
		rig.SetPlan(t, map[string]any{"id": "test", "role": "tester"},
			map[string]any{"id": "acceptance", "role": "acceptance", "needs": []string{"test"}, "repository": repo, "pull_request": number, "merges": true})
		attempt = rig.Take(t, "test", team)
		rig.RequireLaunchReady(t, attempt, true)
	}

	deliverDeletion := startSameUpdateSignedIntake(t, rig, attributor, repos)
	deletedHead := map[string]any{"ref": "legion/work", "sha": revision, "repo": nil}
	deletedPull := make(map[string]any, len(pull))
	for key, value := range pull {
		deletedPull[key] = value
	}
	deletedPull["head"] = deletedHead
	if renamed {
		alias := map[string]any{"id": repoID, "name": "widgets-renamed", "full_name": "acme/widgets-renamed",
			"owner": map[string]string{"login": "acme"}}
		deletedPull["base"] = map[string]any{"ref": "main", "sha": base["sha"], "repo": alias}
		repository = alias
	}
	raw, err := json.Marshal(map[string]any{"action": action, "number": number, "repository": repository,
		"sender": map[string]string{"login": "alice"}, "pull_request": deletedPull})
	if err != nil {
		t.Fatal(err)
	}
	directDone := make(chan error, 1)
	readCount := reads.Load()
	hold.Store(true)
	observedAt := time.Now()
	go func() { directDone <- direct(observedAt) }()
	testwait.Receive(t, "the REST read of the positive copy to reach GitHub", readStarted)
	finishDirect := func() {
		t.Helper()
		release()
		if err := testwait.Receive(t, "the positive REST read and stored write to finish", directDone); err != nil {
			t.Fatal(err)
		}
		t.Log("positive REST write completed")
	}
	if directFirst {
		finishDirect()
	}
	deliveryID := deliverDeletion(raw)
	headEffect := apitest.CountRows(t, rig.Database, `select count(*) from applied_deliveries where delivery_id = $1 and effect = 'pull_request_head'`, deliveryID)
	windowEffect := apitest.CountRows(t, rig.Database, `select count(*) from applied_deliveries where delivery_id = $1 and effect = 'merge_window'`, deliveryID)
	if headEffect != 1 || (windowEffect == 1) != window {
		t.Fatalf("signed event %s did not reach the expected storage: head receipts=%d window receipts=%d", deliveryID, headEffect, windowEffect)
	}
	t.Logf("later signed deletion %s committed: head receipts=%d window receipts=%d", deliveryID, headEffect, windowEffect)
	if renamed {
		h, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, "acme/widgets-renamed", number)
		if err != nil || h.RepositoryID != repoID || h.PullRequestID != pullID || h.EventAt == nil ||
			!h.EventAt.Equal(providerAt) || h.Head != revision || h.InRepository == nil || *h.InRepository {
			t.Fatalf("fixture premise: signed deletion did not record the same observation under the new name: %+v, %v", h, err)
		}
	}
	if !directFirst {
		finishDirect()
	}
	if got := reads.Load() - readCount; got != 1 {
		t.Fatalf("the input schedule made %d targeted REST reads, want one positive copy", got)
	}
	h := current()
	proved := h.InRepository != nil && *h.InRepository
	t.Logf("after both writes: own repository proof=%t attributed issue=%q", proved, h.Issue)
	if proved {
		t.Error("the later signed deleted-head repository observation left a fresh positive repository proof")
	}
	if closeIssue {
		response := closeRig.Close(t, rig.Daemon, uuid.NewString(), closeRig.Revision(t))
		closed := closeRig.Events(t, "issue.closed")
		t.Logf("verified close: HTTP %d, issue.closed events=%d", response.Code, closed)
		if closed != 0 {
			t.Errorf("verified close committed on the superseded repository proof: HTTP %d %s", response.Code, response.Body)
		}
		testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
		return
	}
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(), Revision: revision,
		ReadinessRevision: rig.LaunchRevision(t, attempt)}
	response := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, binding)
	launches := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
	t.Logf("fresh launch: HTTP %d, stored launches=%d", response.Code, launches)
	if launches != 0 || response.Code == http.StatusOK {
		t.Errorf("fresh launch used the superseded repository proof: HTTP %d %s", response.Code, response.Body)
	} else {
		apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
	}
}

type sameUpdatePullEnvelopes struct {
	published []contracts.Envelope
}

func (p *sameUpdatePullEnvelopes) PublishEachWithin(_ context.Context, item contracts.Envelope, done func(string, bool, bool)) error {
	p.published = append(p.published, item)
	if done != nil {
		done(item.Topic, false, false)
	}
	return nil
}

func (*sameUpdatePullEnvelopes) MaxPayload(context.Context) (int64, bool) { return 1 << 20, true }

func startSameUpdateSignedIntake(t *testing.T, rig testserver.TaskWorkflowRig, attributor *delivery.Attributor, repos []string) func([]byte) string {
	t.Helper()
	const secret = "signed-same-provider-update-fixture"
	urls := []string{testnats.URL(t)}
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{})
	connect := func(name string) (*bus.Client, error) { return bus.Connect(urls, bus.WithName(name)) }
	publisher, err := connect("same-update-signed-pull")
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
	ctx, cancel := context.WithCancel(t.Context())
	deps := api.ServerDepsForTest(rig.Served)
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: connect, Pool: rig.Database.Pool, Leases: leases, GitHub: deps.GitHub,
		Broker: deps.Events, Attributor: attributor, WindowRepos: repos,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })
	js := publisher.JS()
	testwait.Eventually(t, "the delivery intake to bind before publishing", func() bool {
		info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	return func(raw []byte) string {
		t.Helper()
		var captured sameUpdatePullEnvelopes
		handler := webhook.GitHubHandler(secret, "@legion", "", &captured, nil,
			bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(true))
		id := uuid.NewString()
		apitest.PostSignedDelivery(t, handler, secret, "pull_request", id, raw, nil)
		if len(captured.published) != 2 || captured.published[0].GithubBody == "" ||
			!strings.Contains(captured.published[0].Payload, `"head_repo_deleted":"true"`) {
			t.Fatalf("signed webhook did not produce the body-bearing deleted-head observation: %+v", captured.published)
		}
		if err := publisher.PublishEachWithin(ctx, captured.published[0], nil); err != nil {
			t.Fatal(err)
		}
		testnats.AwaitConsumed(t, js, testnatsstream.NotificationsStream, bus.DispatchDeliveryDurable, "the signed deletion to be acknowledged")
		return id
	}
}
