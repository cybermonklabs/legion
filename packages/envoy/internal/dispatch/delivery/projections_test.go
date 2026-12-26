package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type projectionSample struct{ event, projection string }

func projectionSeries(t *testing.T, registry *metrics.Registry) (counts, sums map[projectionSample]float64) {
	t.Helper()
	counts, sums = map[projectionSample]float64{}, map[projectionSample]float64{}
	for line := range strings.SplitSeq(string(registry.Text(WebhookProjectionMetric)), "\n") {
		for suffix, into := range map[string]map[projectionSample]float64{"_count{": counts, "_sum{": sums} {
			rest, found := strings.CutPrefix(line, WebhookProjectionMetric+suffix)
			if !found {
				continue
			}
			var sample projectionSample
			labels, value, _ := strings.Cut(rest, "} ")
			for label := range strings.SplitSeq(labels, ",") {
				name, quoted, _ := strings.Cut(label, "=")
				unquoted, err := strconv.Unquote(quoted)
				if err != nil {
					t.Fatalf("the sample %q: %v", line, err)
				}
				switch name {
				case "event":
					sample.event = unquoted
				case "projection":
					sample.projection = unquoted
				}
			}
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			into[sample] = parsed
		}
	}
	return counts, sums
}

func encodedEnvelope(t *testing.T, payload map[string]string) *contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return &contracts.Envelope{Payload: string(raw)}
}

// Each projection write that the intake commits for a webhook is observed once, under the
// envelope's kind and the write, from the time the stream stored the message - 2 s before the
// intake handles it here - to the write's commit, so each sample is at least 2 s. Each row routes
// one envelope and finds exactly the samples it names added: a deploy run's run, its jobs and the
// production deploys it recorded, then, once a pull request is attributed to it, the same run's
// issue.deployed; a merged pull request's head and delivery row; an edit of it, which forgets its
// attribution inputs and writes its head; a merged pull request outside the population, whose
// delivery row is deleted; an unmerged pull request's head, then a push deleting its branch, which
// leaves the head unread; a review's window facts and the row of the window's journal it writes.
// A review of a repository the window does not take, a workflow of a repository the settings do
// not deliver and a message the intake has no store time for add none. A merged pull request
// GitHub cannot be read for adds its head alone, a comment adds nothing, and a deploy run whose
// production deploys' write fails adds no deploy.
func TestEveryWebhookProjectionWriteIsTimed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC), deployedIssue)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 44, time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC), deployedOtherIssue)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, shippedRun(900))
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, shippedRunJobs())
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/902", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, shippedRun(902))
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/902/jobs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, shippedRunJobs())
	})
	fake.handle("GET /repos/acme/widgets/pulls/44", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 44, "title": "feat: a stranger's widget", "html_url": "https://github.com/acme/widgets/pull/44",
			"user": map[string]any{"login": "stranger"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": "abc144", "additions": 1, "deletions": 1, "body": "",
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": "abc123", "additions": 10, "deletions": 2, "body": "",
		})
	})
	commits := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget\n\nOmp-Session: 01a1-test-session", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	}
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", commits)
	fake.handle("GET /repos/acme/widgets/pulls/43/commits", commits)
	fake.handle("GET /repos/acme/widgets/pulls/44/commits", commits)
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", commits)
	registry := metrics.New()
	storedNow := time.Now()
	broker := events.NewBroker()
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), broker, nil, NewAttributor())
	intake.projections = NewProjectionTimer(registry)
	deploy := map[string]string{"kind": "workflow", "action": "completed", "repo": "acme/widgets", "path": settings.DeployWorkflowPath, "run_id": "900"}
	merged := map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42",
		"title": "feat: a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"merged": "true", "merge_commit_sha": "abc123", "updated_at": "2024-01-01T02:00:00Z",
	}
	edited := maps.Clone(merged)
	edited["action"] = "edited"
	outside := maps.Clone(merged)
	outside["number"], outside["url"] = "44", "https://github.com/acme/widgets/pull/44"
	approval := map[string]string{
		"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "7", "head_sha": "d7", "author": "alice",
		"review_id": "12", "state": "approved", "commit_id": "d7", "submitted_at": "2026-01-01T00:00:00Z",
	}
	outsideReview := maps.Clone(approval)
	outsideReview["repo"], outsideReview["review_id"] = "other/repo", "13"
	dismissal := maps.Clone(approval)
	dismissal["action"], dismissal["state"] = "dismissed", "dismissed"

	wantAdded := func(t *testing.T, name string, envelope *contracts.Envelope, stored bool, want map[projectionSample]float64) {
		t.Helper()
		added, err := routeAdding(t, intake, registry, &settings, envelope, stored, storedNow)
		if err != nil {
			t.Fatalf("%s: route = %v", name, err)
		}
		if !maps.Equal(added, want) && (len(added) != 0 || len(want) != 0) {
			t.Fatalf("%s added the samples %v, want %v", name, added, want)
		}
	}
	for _, row := range []struct {
		name    string
		before  func()
		stored  bool
		payload map[string]string
		want    map[projectionSample]float64
	}{
		{"a deploy run", nil, true, deploy, map[projectionSample]float64{
			{"workflow", projectionRun}: 1, {"workflow", projectionRunJobs}: 1, {"workflow", projectionProductionDeploys}: 1,
		}},
		{"the deploy run again once its pull request is attributed", func() {
			if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
				select 'acme/widgets', 501, $1, id from deploys where run_id = 900`, fmt.Sprintf("%040x", 501)); err != nil {
				t.Fatalf("attribute acme/widgets#501: %v", err)
			}
		}, true, deploy, map[projectionSample]float64{
			{"workflow", projectionRun}: 1, {"workflow", projectionRunJobs}: 1, {"workflow", projectionDeployedEvents}: 1,
		}},
		{"a merged pull request", nil, true, merged, map[projectionSample]float64{
			{"pr", projectionHead}: 1, {"pr", projectionPullRequest}: 1,
		}},
		{"an edit of the merged pull request", nil, true, edited, map[projectionSample]float64{
			{"pr", projectionAttributionForget}: 1, {"pr", projectionHead}: 1,
		}},
		{"an older open copy of the merged head", nil, true, map[string]string{
			"kind": "pr", "action": "labeled", "repo": "acme/widgets", "number": "42", "state": "open",
			"merged": "false", "head_sha": "old-42", "updated_at": "2024-01-01T01:59:59Z",
		}, nil},
		{"a merged pull request outside the population", nil, true, outside, map[projectionSample]float64{
			{"pr", projectionHead}: 1, {"pr", projectionPullRequestDelete}: 1,
		}},
		{"an unmerged pull request", nil, true, map[string]string{
			"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat", "head_sha": "d7", "base_ref": "main",
			"head_ref": "feature-7", "head_repo": "acme/widgets", "draft": "false",
		}, map[projectionSample]float64{{"pr", projectionHead}: 1}},
		{"a push deleting the open pull request's head branch", nil, true, map[string]string{
			"kind": "push", "repo": "acme/widgets", "ref": "refs/heads/feature-7", "after": deletedRef,
		}, map[projectionSample]float64{{"push", projectionClosedHeadsUnread}: 1}},
		{"a review", func() { intake.windowRepos = []string{"acme/widgets"} }, true, approval,
			map[projectionSample]float64{{"review", projectionWindowFacts}: 1, {"review", projectionWindowEvents}: 1}},
		{"the same review again", nil, true, approval, map[projectionSample]float64{{"review", projectionWindowFacts}: 1}},
		{"an undated dismissal", nil, true, dismissal,
			map[projectionSample]float64{{"review", projectionWindowFacts}: 1, {"review", projectionWindowEvents}: 1}},
		{"the undated dismissal again", nil, true, dismissal, map[projectionSample]float64{{"review", projectionWindowFacts}: 1}},
		{"a review of a repository the window does not take", nil, true, outsideReview, nil},
		{"a workflow of a repository the settings do not deliver", nil, true, map[string]string{
			"kind": "workflow", "action": "completed", "repo": "other/repo", "path": settings.DeployWorkflowPath, "run_id": "901",
		}, nil},
		{"a message with no store time", nil, false, map[string]string{
			"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "8", "author": "octocat", "head_sha": "d8", "base_ref": "main", "draft": "false",
		}, nil},
	} {
		if row.before != nil {
			row.before()
		}
		wantAdded(t, row.name, encodedEnvelope(t, row.payload), row.stored, row.want)
		if row.name == "the undated dismissal again" {
			var rows, undated int
			if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where event_at = recorded_at)
				from merge_window_events where repo = 'acme/widgets' and source = 'github'
					and kind = 'review_dismissed' and number = 7 and head = 'd7' and source_id = '12'`).
				Scan(&rows, &undated); err != nil || rows != 1 || undated != 1 {
				t.Fatalf("the NOT EXISTS dismissal guard left %d rows, %d stamped at recorded_at, error %v; want its one undated row", rows, undated, err)
			}
		}
	}

	queued := readinessQueuedRun(t, 31, "build", 15368)
	policy := readinessPolicy(t, "build")
	refreshedPolicy := *policy
	refreshedPolicy.SourceEventID += "-refresh"
	partialPolicy := *policy
	partialPolicy.SourceEventID += "-partial"
	partialPolicy.GithubBody = ""
	partialPolicyAgain := partialPolicy
	partialPolicyAgain.SourceEventID += "-repeat"
	stalePolicy := *policy
	stalePolicy.SourceEventID += "-stale"
	stalePolicy.GithubBody = strings.ReplaceAll(stalePolicy.GithubBody, "2026-09-03T12:03:00Z", "2026-09-03T12:02:00Z")
	for _, row := range []struct {
		name     string
		envelope *contracts.Envelope
		want     map[projectionSample]float64
	}{
		{"a check-run witness without a pull request", queued, map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}},
		{"the same check-run delivery", queued, nil},
		{"an older check-run witness without a pull request", readinessQueuedRun(t, 30, "build", 15368), nil},
		{"a repository ruleset witness", policy, map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}},
		{"the same ruleset delivery", policy, nil},
		{"an older ruleset witness", &stalePolicy, nil},
		{"a distinct equal-time ruleset delivery", &refreshedPolicy, map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}},
		{"a payload-only ruleset delivery", &partialPolicy, map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}},
		{"a distinct equal-time payload-only ruleset delivery", &partialPolicyAgain, map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}},
		{"the same payload-only ruleset delivery", &partialPolicyAgain, nil},
	} {
		wantAdded(t, row.name, row.envelope, true, row.want)
	}
	var checks, policies, pulls int
	if err := pool.QueryRow(ctx, `select
		(select count(*) from merge_window_readiness_check_runs where repo = 'acme/widgets' and sha = 'head-7'),
		(select count(*) from merge_window_readiness_policy_fences where repo = 'acme/widgets'),
		(select count(*) from pull_request_heads where repo = 'acme/widgets' and head_sha = 'head-7')`).
		Scan(&checks, &policies, &pulls); err != nil || checks != 1 || policies != 1 || pulls != 0 {
		t.Fatalf("readiness witnesses: checks %d, policies %d, pull requests %d, error %v; want 1, 1, 0", checks, policies, pulls, err)
	}

	intake.windowRepos = nil
	toolsHead := sha("c")
	toolsRecord := cistore.Key("acme", "tools", "9", toolsHead)
	unit := cistore.Check{Name: "unit", CheckRunID: 9001, URL: "https://github.com/acme/tools/runs/9001", Status: "completed",
		Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z", AppID: keptAppID}
	lint := unit
	lint.Name, lint.CheckRunID, lint.URL, lint.ObservedAt = "lint", 9002, "https://github.com/acme/tools/runs/9002", "2026-12-01T09:01:00Z"
	records := windowKeyedCI{toolsRecord: {Checks: map[string]cistore.Check{"unit": unit}}}
	intake.mergedHeadRecords = records
	intake.ciResults.github = newCIResultsGitHub(t).client
	intake.cancels = []cancel.Entry{{Repo: "acme/widgets", Workflow: "ci.yaml"}, {Repo: "acme/widgets", Workflow: "e2e.yaml"}}
	seedAuthorityGeneration(t, ctx, pool)
	settlement := encodedEnvelope(t, map[string]string{"kind": "checks", "repo": marksRepo, "number": "9", "sha": toolsHead})
	ciResultsRun := &contracts.Envelope{Payload: ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1")}
	queueRun := workflowEnvelope(t, "projection-run", cancelRunFields("acme/widgets", ".github/workflows/ci.yaml",
		"gh-readonly-queue/main/pr-7-"+strings.Repeat("ab", 20), "merge_group", "in_progress", 601, time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)))
	group := mergeGroupFields("acme/widgets", "checks_requested", "h1")
	for _, row := range []struct {
		name     string
		before   func()
		envelope *contracts.Envelope
		want     map[projectionSample]float64
	}{
		{"the merge of a pull request whose final head has CI runs", nil, encodedEnvelope(t, map[string]string{
			"kind": "pr", "action": "closed", "repo": marksRepo, "number": "9", "author": "stranger", "state": "closed",
			"merged": "true", "head_sha": toolsHead, "head_ref": "topic", "base_ref": "main", "updated_at": "2026-12-01T10:00:00Z",
		}), map[projectionSample]float64{{"pr", projectionHead}: 1, {"pr", projectionMergedHeadCI}: 1}},
		{"a settlement of its checks, whose record gained a run", func() {
			records[toolsRecord] = cistore.State{Checks: map[string]cistore.Check{"unit": unit, "lint": lint}}
		}, settlement, map[projectionSample]float64{{"checks", projectionCheckStatesOwed}: 1, {"checks", projectionMergedHeadCI}: 1}},
		{"the same settlement again, whose fold changes no row", nil, settlement, map[projectionSample]float64{{"checks", projectionCheckStatesOwed}: 1}},
		{"a completed CI-results run", nil, ciResultsRun, map[projectionSample]float64{{"workflow", projectionCIResultsRun}: 1}},
		{"the same CI-results run again, whose read is recorded already", nil, ciResultsRun, nil},
		{"a merge group event, recorded for each of the cancel's two workflows of its repository", nil,
			mergeGroupEnvelope(t, "projection-group", group), map[projectionSample]float64{{"merge_group", projectionMergeGroupCancel}: 2}},
		{"the same merge group delivery again", nil, mergeGroupEnvelope(t, "projection-group", group), nil},
		{"a run of one of the cancel's workflows on a merge queue branch", nil, queueRun,
			map[projectionSample]float64{{"workflow", projectionMergeGroupCancel}: 1}},
		{"the same run again, no newer than its row", nil, queueRun, nil},
		{"a GitHub authority event", nil, authorityTestEnvelope(t, "projection-authority", "privatized"),
			map[projectionSample]float64{{otherProjectionEvent, projectionGitHubAuthority}: 1}},
		{"the same authority delivery again", nil, authorityTestEnvelope(t, "projection-authority", "privatized"), nil},
	} {
		if row.before != nil {
			row.before()
		}
		wantAdded(t, row.name, row.envelope, true, row.want)
	}

	failed := maps.Clone(merged)
	failed["number"] = "43"
	if added, err := routeAdding(t, intake, registry, &settings, encodedEnvelope(t, failed), true, storedNow); err == nil || !maps.Equal(added, map[projectionSample]float64{{"pr", projectionHead}: 1}) {
		t.Fatalf("a merged pull request GitHub could not be read for added %v and answered %v, want the head's sample alone and an error", added, err)
	}
	if added, err := routeAdding(t, intake, registry, &settings, encodedEnvelope(t, map[string]string{"kind": "comment", "repo": "acme/widgets", "number": "7"}), true, storedNow); err != nil || len(added) != 0 {
		t.Fatalf("a comment added %v and answered %v, want nothing", added, err)
	}
	if _, err := pool.Exec(ctx, `
		create function refuse_deploy() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses every deploy'; end $$;
		create trigger refuse_deploy before insert on deploys for each row execute function refuse_deploy();
	`); err != nil {
		t.Fatalf("refuse the production deploys' write: %v", err)
	}
	failing := maps.Clone(deploy)
	failing["run_id"] = "902"
	if added, err := routeAdding(t, intake, registry, &settings, encodedEnvelope(t, failing), true, storedNow); err != nil ||
		!maps.Equal(added, map[projectionSample]float64{{"workflow", projectionRun}: 1, {"workflow", projectionRunJobs}: 1}) {
		t.Fatalf("a deploy run whose production deploys could not be written added %v and answered %v, want its run and its jobs alone", added, err)
	}

	intake.windowRepos = []string{"acme/widgets"}
	t.Run("a CODEOWNERS-only window change", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			insert into merge_window_repositories (repo, default_branch, base_sha, code_owners_owed, read_at)
			values ('acme/widgets', 'main', 'base-after', false, now())
			on conflict (repo) do update set base_sha = excluded.base_sha, code_owners_owed = false`); err != nil {
			t.Fatal(err)
		}
		if err := writeWindowEvent(ctx, pool, "acme/widgets", windowEvent{head: "base-after", kind: "main_push", id: "base-after"}); err != nil {
			t.Fatal(err)
		}
		push := encodedEnvelope(t, map[string]string{
			"kind": "push", "repo": "acme/widgets", "ref": "refs/heads/main",
			"before": "base-before", "after": "base-after", "forced": "false", "code_owners_owed": "true",
		})
		wantAdded(t, "a CODEOWNERS-only window change", push, true, map[projectionSample]float64{{"push", projectionWindowFacts}: 1})
		var base string
		var owed bool
		if err := pool.QueryRow(ctx, `select base_sha, code_owners_owed from merge_window_repositories where repo = 'acme/widgets'`).
			Scan(&base, &owed); err != nil || base != "base-after" || !owed {
			t.Fatalf("the CODEOWNERS-only change left base %q, owed %t, error %v; want base-after and owed", base, owed, err)
		}
		wantAdded(t, "an unchanged CODEOWNERS obligation", push, true, nil)
	})

}

func routeAdding(t *testing.T, intake *Intake, registry *metrics.Registry, settings *DeliverySettings, envelope *contracts.Envelope, stored bool, now time.Time) (map[projectionSample]float64, error) {
	t.Helper()
	beforeCounts, beforeSums := projectionSeries(t, registry)
	ctx := t.Context()
	if stored {
		ctx = withMessageStored(ctx, now.Add(-2*time.Second))
	}
	_, err := intake.route(ctx, settings, envelope)
	counts, sums := projectionSeries(t, registry)
	added := map[projectionSample]float64{}
	for sample, count := range counts {
		rise := count - beforeCounts[sample]
		if rise == 0 {
			continue
		}
		added[sample] = rise
		took := sums[sample] - beforeSums[sample]
		if took < 2*rise {
			t.Errorf("%+v observed %v samples summing %v s, want each at least the 2 s since the message was stored", sample, rise, took)
		}
	}
	return added, err
}

// The stream's stored timestamp, not the envelope's issue time, starts the projection sample.
func TestAWebhookFromTheStreamIsTimedFromItsStore(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	beforeCommit := make(chan time.Time, 1)
	var noteRead sync.Once
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		noteRead.Do(func() { beforeCommit <- time.Now() })
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	registry := metrics.New()
	broker := events.NewBroker()
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), broker,
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.projections = NewProjectionTimer(registry)
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	sequence := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat", "head_sha": "d7",
		"base_ref": "main", "head_ref": "feature-7", "head_repo": "acme/widgets", "draft": "false",
	})
	awaitAcknowledged(t, natsClient)
	after := time.Now()
	before := testwait.Receive(t, "the commit-message read before the head commit", beforeCommit)
	stored, err := natsClient.JS().GetMsg(bus.Stream, sequence)
	if err != nil {
		t.Fatalf("read the stream's record of the webhook at sequence %d: %v", sequence, err)
	}
	head := projectionSample{"pr", projectionHead}
	minimum, maximum := max(before.Sub(stored.Time), 0).Seconds(), max(after.Sub(stored.Time), 0).Seconds()
	if counts, sums := projectionSeries(t, registry); !maps.Equal(counts, map[projectionSample]float64{head: 1}) ||
		sums[head] < minimum || sums[head] > maximum {
		t.Fatalf("the webhook stored at %s added samples %v summing %v s, want one %+v sample between %v and %v s",
			stored.Time.Format(time.RFC3339Nano), counts, sums, head, minimum, maximum)
	}
}

// Each deployed event is sampled at its own commit, including one before a later failure or wait.
func TestEachDeployedEventIsTimedAtItsOwnCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"both commit", "the second fails", "the second waits"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeployedIssues(t, ctx, pool)
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
			seedMergedPullRequest(t, ctx, pool, "acme/widgets", 502, merged.Add(time.Minute), deployedOtherIssue)
			seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
			attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
			registry := metrics.New()
			broker := events.NewBroker()
			intake := &Intake{projections: NewProjectionTimer(registry)}
			observed := intake.projectionsFor(withMessageStored(ctx, time.Now().Add(-2*time.Second)), "workflow")
			deployed := projectionSample{"workflow", projectionDeployedEvents}
			requireSamples := func(what string, want float64) {
				t.Helper()
				counts, sums := projectionSeries(t, registry)
				if counts[deployed] != want || sums[deployed] < 2*want {
					t.Fatalf("%s: %v deployed_events samples summing %v s, want %v of at least 2 s", what, counts[deployed], sums[deployed], want)
				}
			}
			switch row {
			case "both commit":
				if written, err := RecordDeployedEvents(observed, pool, settings, broker); err != nil || written != 2 {
					t.Fatalf("RecordDeployedEvents wrote %d, %v; want both pull requests' events", written, err)
				}
				requireSamples("two pull requests committed", 2)
			case "the second fails":
				if _, err := pool.Exec(ctx, `
					create function refuse_second_mark() returns trigger language plpgsql as $$
					begin raise exception 'the test refuses the second pull request''s mark'; end $$;
					create trigger refuse_second_mark before update on delivery_pull_requests for each row
						when (new.number = 502 and new.deployed_event_at is not null) execute function refuse_second_mark();
				`); err != nil {
					t.Fatalf("refuse the second pull request's mark: %v", err)
				}
				if written, err := RecordDeployedEvents(observed, pool, settings, broker); err == nil || written != 1 {
					t.Fatalf("RecordDeployedEvents wrote %d, %v; want the first pull request's event and the second's error", written, err)
				}
				requireSamples("the second write failed after the first committed", 1)
			case "the second waits":
				holder, err := pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the hold: %v", err)
				}
				defer holder.Rollback(ctx)
				if _, err := holder.Exec(ctx, `select 1 from delivery_pull_requests where repo = 'acme/widgets' and number = 502 for update`); err != nil {
					t.Fatalf("hold the second pull request's row: %v", err)
				}
				writer := storetest.SingleConnection(t, &store.Store{Pool: pool}).Pool
				conn, err := writer.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire the pass's connection: %v", err)
				}
				pid := conn.Conn().PgConn().PID()
				conn.Release()
				done := make(chan error, 1)
				go func() {
					written, err := RecordDeployedEvents(observed, writer, settings, broker)
					if err == nil && written != 2 {
						err = fmt.Errorf("wrote %d issue.deployed events, want 2", written)
					}
					done <- err
				}()
				if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
					t.Fatalf("the pass answered %v before its second write queued behind the held row", err)
				}
				requireSamples("the second write waiting on its row", 1)
				if err := holder.Rollback(ctx); err != nil {
					t.Fatalf("let the hold go: %v", err)
				}
				if err := testwait.Receive(t, "the pass to finish once the hold was let go", done); err != nil {
					t.Fatalf("RecordDeployedEvents: %v", err)
				}
				requireSamples("the hold let go", 2)
			}
		})
	}
}

func TestTheCIIntakeTimesItsRelocatedProjections(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	window := []string{"Octo-Org/Octo-Repo"}
	head := strings.Repeat("a", 40)
	seedWindowLanePull(t, ctx, r.pool, window, "Octo-Org/Octo-Repo", 7, head, "build")
	registry := metrics.New()
	timer := NewProjectionTimer(registry)
	cieventstest.ActivateLongAgo(t, r.pool)
	release, reached := r.blockCommits(fmt.Errorf("the test refuses the first CI transaction"))
	defer release()
	startWindowIntake(r, CIWindow{Repos: window, Projections: timer})
	envelope := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: 803, app: 15368,
		status: "completed", conclusion: "failure"}, "delivery-803")
	seq := r.publish(envelope)
	testwait.Until(t, "the CI projection transaction waiting at commit", func() (int64, bool) {
		return reached(), reached() > 0
	})
	if counts, _ := projectionSeries(t, registry); len(counts) != 0 {
		t.Fatalf("the uncommitted CI transaction added samples %v, want none", counts)
	}
	release()
	r.awaitAckFloor(seq)
	want := map[projectionSample]float64{
		{otherProjectionEvent, projectionCheckStatesOwed}: 1,
		{otherProjectionEvent, projectionWindowFacts}:     1,
		{otherProjectionEvent, projectionWindowEvents}:    1,
	}
	testwait.Until(t, "the CI intake's relocated projection samples for run 803", func() (string, bool) {
		counts, _ := projectionSeries(t, registry)
		return fmt.Sprintf("%v", counts), maps.Equal(counts, want)
	})
	duplicate := ciMessage(t, envelope)
	duplicate.Header.Set("Nats-Msg-Id", "redelivery-803")
	ack, err := r.js.PublishMsg(duplicate)
	if err != nil {
		t.Fatalf("publish the duplicate CI delivery: %v", err)
	}
	r.awaitAckFloor(ack.Sequence)
	r.awaitFetches(2)
	if counts, _ := projectionSeries(t, registry); !maps.Equal(counts, want) {
		t.Fatalf("a duplicate CI delivery left samples %v, want %v", counts, want)
	}

	t.Run("repair and backfill are not webhooks", func(t *testing.T) {
		for i, reason := range []string{contracts.RepairOverdue, contracts.RepairColdStart} {
			conclusion := "success"
			if i == 1 {
				conclusion = "failure"
			}
			var body struct {
				Run json.RawMessage `json:"check_run"`
			}
			if err := json.Unmarshal([]byte(checkRunBodyAt(803, head, conclusion)), &body); err != nil {
				t.Fatal(err)
			}
			answer := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
				Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", ObjectID: 803, Need: "1", HeadSHA: head,
				Reason: reason, Boundary: r.consumer().AckFloor.Stream, BoundaryEpoch: r.streamEpoch(), ReadAt: time.Now(),
				Phase: contracts.RepairPhaseObject, Status: 200, Body: body.Run,
			})
			r.awaitAckFloor(r.publish(answer))
			testwait.Until(t, "the repaired window view", func() (bool, bool) {
				view, ok := windowViewRow(t, ctx, r.pool, window[0], 7, head)
				return ok, ok && len(view.Runs) == 1 && view.Runs[0].Conclusion == conclusion
			})
			r.awaitFetches(2)
			if counts, _ := projectionSeries(t, registry); !maps.Equal(counts, want) {
				t.Fatalf("a %s answer left samples %v, want %v", reason, counts, want)
			}
		}
	})

	t.Run("replay retains the original store time", func(t *testing.T) {
		original := time.Now().Add(-time.Hour)
		replayed := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: 804, app: 15368,
			status: "completed", conclusion: "failure"}, "delivery-804")
		replay := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", Reason: contracts.RepairReplay, Delivery: replayed.SourceEventID,
			ReplayOf: &contracts.ReplayOf{PublishedAt: original, StreamEpoch: r.streamEpoch(), StreamSeq: r.consumer().AckFloor.Stream + 1},
			Body:     json.RawMessage(replayed.Payload),
		})
		beforeCounts, beforeSums := projectionSeries(t, registry)
		r.awaitAckFloor(r.publish(replay))
		testwait.Until(t, "the replay's three projection samples", func() (map[projectionSample]float64, bool) {
			counts, _ := projectionSeries(t, registry)
			for sample := range want {
				if counts[sample] != beforeCounts[sample]+1 {
					return counts, false
				}
			}
			return counts, true
		})
		counts, sums := projectionSeries(t, registry)
		for sample := range want {
			if age := sums[sample] - beforeSums[sample]; age < time.Hour.Seconds() {
				t.Errorf("%+v replay age = %v s, want at least one hour from its original store", sample, age)
			}
		}
		want = counts
	})

	t.Run("a mixed replay and repair batch keeps each journal origin", func(t *testing.T) {
		mixed := newCIRig(t, cievents.Default(), ciRigOptions{})
		seedWindowLanePull(t, ctx, mixed.pool, window, window[0], 7, head, "build", "lint")
		cieventstest.ActivateLongAgo(t, mixed.pool)
		met := metrics.New()
		intake := newCIIntake(mixed.tuning, nil, mixed.pool, nil, cievents.Default(), met)
		intake.window = CIWindow{Repos: window, Projections: NewProjectionTimer(met)}
		original := time.Now().Add(-time.Hour)
		epoch := mixed.streamEpoch()
		replayed := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: 805, app: 15368,
			status: "completed", conclusion: "failure"}, "delivery-805")
		replay := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", Reason: contracts.RepairReplay, Delivery: replayed.SourceEventID,
			ReplayOf: &contracts.ReplayOf{PublishedAt: original, StreamEpoch: epoch, StreamSeq: 1},
			Body:     json.RawMessage(replayed.Payload),
		})
		repaired := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "lint", id: 806, app: 15368,
			status: "completed", conclusion: "success"}, "delivery-806")
		var body struct {
			Run json.RawMessage `json:"check_run"`
		}
		if err := json.Unmarshal([]byte(repaired.Payload), &body); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		repair := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", ObjectID: 806, Need: "1", HeadSHA: head,
			Reason: contracts.RepairOverdue, Boundary: 1, BoundaryEpoch: epoch, ReadAt: now,
			Phase: contracts.RepairPhaseObject, Status: 200, Body: body.Run,
		})
		raws := []cievents.Raw{
			{Subject: replay.Topic, Data: ciMessage(t, replay).Data, StreamEpoch: epoch, StreamSeq: 10, PublishedAt: now},
			{Subject: repair.Topic, Data: ciMessage(t, repair).Data, StreamEpoch: epoch, StreamSeq: 11, PublishedAt: now},
		}
		results, origins, err := intake.commit(ctx, epoch, raws, false, 11, now)
		if err != nil || len(results) != 2 {
			t.Fatalf("commit the mixed batch: %v, %v; want two results", results, err)
		}
		for i, result := range results {
			if len(result.Applied) != 1 || !result.Applied[0].Changed {
				t.Fatalf("mixed result %d = %+v; want a changed check run", i, result)
			}
		}
		intake.recordWindow(ctx, results, origins)
		var runs, journal int
		if err := mixed.pool.QueryRow(ctx, `select
			(select count(*) from ci_check_runs where check_run_id in (805, 806) and status = 'completed'),
			(select count(*) from merge_window_events where kind = 'check_run' and source_id in ('805', '806'))`).
			Scan(&runs, &journal); err != nil || runs != 2 || journal != 2 {
			t.Fatalf("the mixed batch committed %d runs and %d journal rows, error %v; want both of each", runs, journal, err)
		}
		counts, sums := projectionSeries(t, met)
		want := map[projectionSample]float64{
			{otherProjectionEvent, projectionCheckStatesOwed}: 1,
			{otherProjectionEvent, projectionWindowFacts}:     1,
			{otherProjectionEvent, projectionWindowEvents}:    1,
		}
		if !maps.Equal(counts, want) || sums[projectionSample{otherProjectionEvent, projectionWindowEvents}] < time.Hour.Seconds() {
			t.Fatalf("the mixed batch observed %v, sums %v; want %v with only the replay's hour-old journal sample", counts, sums, want)
		}
		now = time.Now()
		firstStored, secondStored := now.Add(-time.Hour), now.Add(-10*time.Minute)
		first := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: 807, app: 15368,
			status: "completed", conclusion: "success"}, "delivery-807")
		second := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "lint", id: 808, app: 15368,
			status: "completed", conclusion: "failure"}, "delivery-808")
		raws = []cievents.Raw{
			{Subject: first.Topic, Data: ciMessage(t, first).Data, StreamEpoch: epoch, StreamSeq: 12, PublishedAt: firstStored},
			{Subject: second.Topic, Data: ciMessage(t, second).Data, StreamEpoch: epoch, StreamSeq: 13, PublishedAt: secondStored},
		}
		results, origins, err = intake.commit(ctx, epoch, raws, false, 13, now)
		if err != nil || len(results) != 2 {
			t.Fatalf("commit two webhook origins: %v, %v; want two results", results, err)
		}
		intake.recordWindow(ctx, results, origins)
		if err := mixed.pool.QueryRow(ctx, `select count(*) from merge_window_events
			where kind = 'check_run' and source_id in ('807', '808')`).Scan(&journal); err != nil || journal != 2 {
			t.Fatalf("two webhook origins committed %d journal rows (%v), want both", journal, err)
		}
		nextCounts, nextSums := projectionSeries(t, met)
		sample := projectionSample{otherProjectionEvent, projectionWindowEvents}
		addedCount, addedSeconds := nextCounts[sample]-counts[sample], nextSums[sample]-sums[sample]
		minimum := now.Sub(firstStored).Seconds() + now.Sub(secondStored).Seconds()
		maximum := minimum + 2*time.Since(now).Seconds()
		if addedCount != 2 || addedSeconds < minimum || addedSeconds > maximum {
			t.Fatalf("two webhook origins added %g journal samples totaling %g s, want two totaling between %g and %g s",
				addedCount, addedSeconds, minimum, maximum)
		}

		for i, row := range []struct {
			name           string
			status         int
			conclusion     string
			changed        bool
			journalSamples float64
		}{
			{"a failed same-run repair retains the replay origin", 503, "failure", false, 1},
			{"a same-run repair replacement excludes the replay origin", 200, "success", true, 0},
		} {
			t.Run(row.name, func(t *testing.T) {
				id, seq := int64(809+i), uint64(14+2*i)
				now := time.Now()
				original := now.Add(-time.Hour)
				replayed := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: id, app: 15368,
					status: "completed", conclusion: "failure"}, fmt.Sprintf("delivery-%d", id))
				replay := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
					Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", Reason: contracts.RepairReplay, Delivery: replayed.SourceEventID,
					ReplayOf: &contracts.ReplayOf{PublishedAt: original, StreamEpoch: epoch, StreamSeq: seq},
					Body:     json.RawMessage(replayed.Payload),
				})
				var body struct {
					Run json.RawMessage `json:"check_run"`
				}
				if row.status == 200 {
					repaired := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: id, app: 15368,
						status: "completed", conclusion: row.conclusion}, fmt.Sprintf("repair-body-%d", id))
					if err := json.Unmarshal([]byte(repaired.Payload), &body); err != nil {
						t.Fatal(err)
					}
				}
				repair := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
					Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", ObjectID: id, Need: "1", HeadSHA: head,
					Reason: contracts.RepairOverdue, Boundary: seq, BoundaryEpoch: epoch, ReadAt: now,
					Phase: contracts.RepairPhaseObject, Status: row.status, Body: body.Run,
				})
				raws := []cievents.Raw{
					{Subject: replay.Topic, Data: ciMessage(t, replay).Data, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: now},
					{Subject: repair.Topic, Data: ciMessage(t, repair).Data, StreamEpoch: epoch, StreamSeq: seq + 1, PublishedAt: now},
				}
				beforeCounts, beforeSums := projectionSeries(t, met)
				results, origins, err := intake.commit(ctx, epoch, raws, false, seq+1, now)
				if err != nil || len(results) != 2 {
					t.Fatalf("commit the same-run batch: %v, %v; want two results", results, err)
				}
				for j, result := range results {
					if len(result.Applied) != 1 || result.Applied[0].CheckRunID != id ||
						result.Applied[0].Changed != (j == 0 || row.changed) || !result.Applied[0].EvidenceChanged() {
						t.Fatalf("same-run result %d = %+v; want run %d with changed %t and changed evidence",
							j, result, id, j == 0 || row.changed)
					}
				}
				intake.recordWindow(ctx, results, origins)
				var status, conclusion string
				var readStatus int
				if err := mixed.pool.QueryRow(ctx, `select status, conclusion, read_status from ci_check_runs where check_run_id = $1`, id).
					Scan(&status, &conclusion, &readStatus); err != nil || status != "completed" || conclusion != row.conclusion || readStatus != row.status {
					t.Fatalf("run %d stored %s/%s and read status %d (%v), want completed/%s and %d",
						id, status, conclusion, readStatus, err, row.conclusion, row.status)
				}
				view, held := windowViewRow(t, ctx, mixed.pool, window[0], 7, head)
				served := false
				for _, run := range view.Runs {
					if run.ID == id && run.Status == "completed" && run.Conclusion == row.conclusion && !run.Unresolved {
						served = true
					}
				}
				if !held || !served {
					t.Fatalf("the same-run window view = %+v, held %t; want completed run %d with %s", view, held, id, row.conclusion)
				}
				if err := mixed.pool.QueryRow(ctx, `select count(*) from merge_window_events
					where kind = 'check_run' and source_id = $1 and event_at = '2026-12-19T05:01:00Z'::timestamptz`,
					strconv.FormatInt(id, 10)).Scan(&journal); err != nil || journal != 1 {
					t.Fatalf("run %d committed %d completion journal rows (%v), want one", id, journal, err)
				}
				counts, sums := projectionSeries(t, met)
				want := maps.Clone(beforeCounts)
				want[projectionSample{otherProjectionEvent, projectionCheckStatesOwed}]++
				want[projectionSample{otherProjectionEvent, projectionWindowFacts}]++
				want[sample] += row.journalSamples
				minimum := row.journalSamples * now.Sub(original).Seconds()
				maximum := minimum + row.journalSamples*time.Since(now).Seconds()
				addedSeconds := sums[sample] - beforeSums[sample]
				if !maps.Equal(counts, want) || addedSeconds < minimum || addedSeconds > maximum {
					t.Fatalf("the same-run batch observed %v, added journal age %g s; want %v and age between %g and %g s",
						counts, addedSeconds, want, minimum, maximum)
				}
			})
		}
	})

	t.Run("operator control is not a webhook", func(t *testing.T) {
		control, err := contracts.GithubLaneControlEnvelope(contracts.CILaneControl{Op: contracts.LaneSuspend, Generation: 2, ID: "projection-suspend"})
		if err != nil {
			t.Fatal(err)
		}
		r.awaitAckFloor(r.publish(control))
		r.awaitFetches(2)
		var op string
		if err := r.pool.QueryRow(ctx, `select op from ci_lane_controls where generation = 2`).Scan(&op); err != nil || op != contracts.LaneSuspend {
			t.Fatalf("the control stored %q, %v; want suspend", op, err)
		}
		if counts, _ := projectionSeries(t, registry); !maps.Equal(counts, want) {
			t.Fatalf("an operator control left samples %v, want %v", counts, want)
		}
	})
}

func TestARolledBackWindowWriteAddsNoProjectionSample(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	registry := metrics.New()
	intake := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		projections: NewProjectionTimer(registry), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := pool.Exec(ctx, `
		create function refuse_window_event() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses this journal row at commit'; end $$;
		create constraint trigger refuse_window_event after insert on merge_window_events
			deferrable initially deferred for each row execute function refuse_window_event();
	`); err != nil {
		t.Fatalf("install the window journal refusal: %v", err)
	}
	approval := map[string]string{
		"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "7", "head_sha": "d7", "author": "alice",
		"review_id": "99", "state": "approved", "commit_id": "d7", "submitted_at": "2026-01-01T00:00:00Z",
	}
	if added, err := routeAdding(t, intake, registry, nil, encodedEnvelope(t, approval), true, time.Now()); err == nil || len(added) != 0 {
		t.Fatalf("a refused window commit added %v and answered %v, want an error and no sample", added, err)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse_window_event on merge_window_events`); err != nil {
		t.Fatalf("remove the window journal refusal: %v", err)
	}
	want := map[projectionSample]float64{{"review", projectionWindowFacts}: 1, {"review", projectionWindowEvents}: 1}
	if added, err := routeAdding(t, intake, registry, nil, encodedEnvelope(t, approval), true, time.Now()); err != nil || !maps.Equal(added, want) {
		t.Fatalf("the accepted window commit added %v and answered %v, want %v", added, err, want)
	}

	for _, witness := range []struct {
		table    string
		envelope *contracts.Envelope
	}{
		{"merge_window_readiness_check_runs", readinessQueuedRun(t, 31, "build", 15368)},
		{"merge_window_readiness_policy_fences", readinessPolicy(t, "build")},
	} {
		t.Run(witness.table, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `create constraint trigger refuse_readiness after insert or update on `+witness.table+`
				deferrable initially deferred for each row execute function refuse_window_event()`); err != nil {
				t.Fatal(err)
			}
			if added, err := routeAdding(t, intake, registry, nil, witness.envelope, true, time.Now()); err == nil || len(added) != 0 {
				t.Fatalf("a refused readiness commit added %v, error %v; want no sample and an error", added, err)
			}
			var rows int
			if err := pool.QueryRow(ctx, `select count(*) from `+witness.table).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("a refused readiness commit left %d witnesses, %v; want none", rows, err)
			}
			if _, err := pool.Exec(ctx, `drop trigger refuse_readiness on `+witness.table); err != nil {
				t.Fatal(err)
			}
			want := map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}
			if added, err := routeAdding(t, intake, registry, nil, witness.envelope, true, time.Now()); err != nil || !maps.Equal(added, want) {
				t.Fatalf("the accepted readiness commit added %v, error %v; want %v", added, err, want)
			}
			if err := pool.QueryRow(ctx, `select count(*) from `+witness.table).Scan(&rows); err != nil || rows != 1 {
				t.Fatalf("an accepted readiness commit left %d witnesses, %v; want one", rows, err)
			}
			if added, err := routeAdding(t, intake, registry, nil, witness.envelope, true, time.Now()); err != nil || len(added) != 0 {
				t.Fatalf("a duplicate readiness delivery added %v, error %v; want none", added, err)
			}
			repeated := *witness.envelope
			repeated.SourceEventID += "-repeat"
			var repeatWant map[projectionSample]float64
			if witness.table == "merge_window_readiness_policy_fences" {
				repeatWant = want
			}
			if added, err := routeAdding(t, intake, registry, nil, &repeated, true, time.Now()); err != nil || !maps.Equal(added, repeatWant) && (len(added) != 0 || len(repeatWant) != 0) {
				t.Fatalf("a distinct readiness delivery added %v, error %v; want %v", added, err, repeatWant)
			}
			if witness.table == "merge_window_readiness_check_runs" {
				var facts int
				if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_facts where head_sha = 'head-7'`).Scan(&facts); err != nil || facts != 0 {
					t.Fatalf("the repository check witness has %d pull request facts, %v; want none", facts, err)
				}
			}
		})
	}

	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("equal-time policy refresh partial=%t", partial), func(t *testing.T) {
			r, _, in := newPrimedReadinessIntake(t)
			policyRegistry := metrics.New()
			in.projections = NewProjectionTimer(policyRegistry)
			rules, err := json.Marshal(readGitHubReadinessTest(t, r)["rules"])
			if err != nil || string(rules) == "null" {
				t.Fatalf("the primed readiness has no rules: %s (%v)", rules, err)
			}
			policy := readinessPolicy(t, "build")
			if partial {
				policy.GithubBody = ""
			}
			want := map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}
			if added, err := routeAdding(t, in, policyRegistry, nil, policy, true, time.Now()); err != nil || !maps.Equal(added, want) {
				t.Fatalf("the first policy delivery added %v (%v), want %v", added, err, want)
			}
			restoreRules := func() {
				t.Helper()
				if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
					set github_readiness = jsonb_set(github_readiness, '{rules}', $1::jsonb),
						github_readiness_invalidated_at = null where repo = 'acme/widgets' and number = 7`, rules); err != nil {
					t.Fatal(err)
				}
			}
			readFence := func() (at time.Time, invalidated bool) {
				t.Helper()
				if err := r.pool.QueryRow(ctx, `select p.recorded_at,
						f.github_readiness_invalidated_at is not null and f.github_readiness->>'rules' is null
					from merge_window_readiness_policy_fences p join pull_request_window_facts f using (repo)
					where p.repo = 'acme/widgets' and p.ruleset_id = 71 and f.number = 7`).Scan(&at, &invalidated); err != nil {
					t.Fatal(err)
				}
				return
			}
			restoreRules()
			before, _ := readFence()
			policy.SourceEventID += "-refresh"
			if added, err := routeAdding(t, in, policyRegistry, nil, policy, true, time.Now()); err != nil || !maps.Equal(added, want) {
				t.Fatalf("the equal-time policy refresh added %v (%v), want %v", added, err, want)
			}
			after, invalidated := readFence()
			if !after.After(before) || !invalidated {
				t.Fatalf("equal-time policy fence %s -> %s, invalidated %t; want a later fence and invalidated rules", before, after, invalidated)
			}
			restoreRules()
			if added, err := routeAdding(t, in, policyRegistry, nil, policy, true, time.Now()); err != nil || len(added) != 0 {
				t.Fatalf("the same policy delivery added %v (%v), want none", added, err)
			}
			duplicate, invalidated := readFence()
			if !duplicate.Equal(after) || invalidated {
				t.Fatalf("duplicate policy fence %s -> %s, invalidated %t; want the same fence and restored rules", after, duplicate, invalidated)
			}
		})
	}

	t.Run("commit status invalidation", func(t *testing.T) {
		r, _, in := newPrimedReadinessIntake(t)
		statusRegistry := metrics.New()
		in.projections = NewProjectionTimer(statusRegistry)
		status := readinessDelivery(t, "status", map[string]any{
			"id": 31, "sha": "head-7", "context": "ci-ok", "state": "pending", "created_at": "2026-09-03T12:03:00Z",
			"repository": map[string]any{"full_name": "acme/widgets"},
		})
		want := map[projectionSample]float64{{otherProjectionEvent, projectionWindowFacts}: 1}
		if added, err := routeAdding(t, in, statusRegistry, nil, status, true, time.Now()); err != nil || !maps.Equal(added, want) {
			t.Fatalf("the status invalidation added %v, error %v; want %v", added, err, want)
		}
		var invalidated bool
		if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at is not null and github_readiness->>'head_checks' is null
			from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&invalidated); err != nil || !invalidated {
			t.Fatalf("the status invalidated head checks %t, error %v; want true", invalidated, err)
		}
		status.SourceEventID += "-repeat"
		if added, err := routeAdding(t, in, statusRegistry, nil, status, true, time.Now()); err != nil || len(added) != 0 {
			t.Fatalf("an unchanged status fence added %v, error %v; want none", added, err)
		}
	})
}

func TestAnIgnoredHeadTimesOnlyItsCommittedCompanionChanges(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	merged := PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "merged-head", State: "merged", EventAt: &at}
	if err := UpsertPullRequestHead(ctx, pool, nil, merged); err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	timer := NewProjectionTimer(registry)
	stale := PullRequestHead{Repo: merged.Repo, Number: merged.Number, HeadSHA: "old-head", State: "open", EventAt: &at, FromEvent: true}
	write := func(delivery string, head PullRequestHead, want float64, wantError bool) {
		t.Helper()
		before, _ := projectionSeries(t, registry)
		observed := timer.forMessage(withDeliveryID(ctx, delivery), "pr", time.Now().Add(-2*time.Second))
		err := UpsertPullRequestHead(observed, pool, nil, head)
		counts, _ := projectionSeries(t, registry)
		sample := projectionSample{"pr", projectionHead}
		if added := counts[sample] - before[sample]; added != want || (err != nil) != wantError {
			t.Fatalf("%s added %v head samples, error %v; want %v, error %t", delivery, added, err, want, wantError)
		}
	}
	write("claim-only", stale, 0, false)
	var claims int
	if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = 'claim-only' and effect = $1`, effectPullRequestHead).
		Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("the ignored head stored %d claims, error %v; want one", claims, err)
	}
	if _, err := pool.Exec(ctx, `insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, now() + interval '1 hour', true)`,
		stale.Repo, stale.HeadSHA); err != nil {
		t.Fatal(err)
	}
	write("held-companion", stale, 1, false)
	var holds int
	if err := pool.QueryRow(ctx, `select count(*) from commit_pull_reads where repo = $1 and sha = $2`, stale.Repo, stale.HeadSHA).
		Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("the companion change left %d holds, error %v; want none", holds, err)
	}
	write("held-companion", stale, 0, false)
	write("claim-only-again", stale, 0, false)
	reopened := stale
	reopened.Reopened = true
	later := at.Add(time.Second)
	reopened.EventAt = &later
	write("lifetime-companion", reopened, 1, false)
	write("unchanged-lifetime", reopened, 0, false)
	var opened *time.Time
	if err := pool.QueryRow(ctx, `select opened_at from pull_request_heads where repo = $1 and number = $2`, merged.Repo, merged.Number).
		Scan(&opened); err != nil || opened == nil || !opened.Equal(later) {
		t.Fatalf("the ignored reopen stored opened_at %v, error %v; want %v", opened, err, later)
	}
	if _, err := pool.Exec(ctx, `
		create function refuse_head_companion() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses the head companion at commit'; end $$;
		create constraint trigger refuse_head_companion after update on pull_request_heads
			deferrable initially deferred for each row execute function refuse_head_companion()`); err != nil {
		t.Fatal(err)
	}
	latest := later.Add(time.Second)
	reopened.EventAt = &latest
	write("rolled-back-companion", reopened, 0, true)
	if err := pool.QueryRow(ctx, `select opened_at from pull_request_heads where repo = $1 and number = $2`, merged.Repo, merged.Number).
		Scan(&opened); err != nil || opened == nil || !opened.Equal(later) {
		t.Fatalf("the refused companion stored opened_at %v, error %v; want %v", opened, err, later)
	}
}
