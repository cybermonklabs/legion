package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// projectionSample is one series of WebhookProjectionMetric: its event and projection labels.
type projectionSample struct{ event, projection string }

// projectionSeries is the count and the sum of every series of WebhookProjectionMetric registry
// holds.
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
// leaves the head unread; a review's window facts. A review of a repository the window does not
// take, a workflow of a repository the settings do not deliver and a message the intake has no
// store time for add none. Then: the merge of a pull request whose final head has CI runs, which
// writes its head and keeps the runs; a settlement of its checks, which marks its check states owed
// and keeps the run its record gained; the same settlement again, which marks alone; a CI-results
// run's read; a merge group event the merge-group cancel records once for each of its two workflows
// of the repository, two samples; a run of one of those workflows on a merge queue branch; a GitHub
// authority event's apply. The same CI-results run, merge group delivery, run and authority
// delivery again add none. A merged pull request GitHub cannot be read for adds its head alone, a
// comment adds nothing, and a deploy run whose production deploys' write fails adds no deploy.
func TestEveryWebhookProjectionWriteIsTimed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC), deployedIssue)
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
	// #44's envelope names an author of the population and GitHub another: it is outside it.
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
	// #43's own read fails (no handler answers it, so the fake answers 404); its commits read.
	fake.handle("GET /repos/acme/widgets/pulls/43/commits", commits)
	fake.handle("GET /repos/acme/widgets/pulls/44/commits", commits)
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", commits)
	registry := metrics.New()
	// The broker's timer of live deliveries runs on a clock that does not move, so a write that
	// takes its commit time from it (events.Broker.Now) ends its sample exactly 2 s after the store.
	deliveries := clocktest.New(time.Now())
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(metrics.New(), deliveries))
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

	wantAdded := func(name string, envelope *contracts.Envelope, stored bool, want map[projectionSample]float64) {
		t.Helper()
		added, err := routeAdding(t, intake, registry, &settings, envelope, stored, deliveries.Now())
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
		{"a merged pull request outside the population", nil, true, outside, map[projectionSample]float64{
			{"pr", projectionHead}: 1, {"pr", projectionPullRequestDelete}: 1,
		}},
		// Its head is of its own repository and its commits are read, so its row is stamped read,
		// which is the row a lost close leaves unread (LeaveClosedHeadsUnread).
		{"an unmerged pull request", nil, true, map[string]string{
			"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat", "head_sha": "d7", "base_ref": "main",
			"head_ref": "feature-7", "head_repo": "acme/widgets", "draft": "false",
		}, map[projectionSample]float64{{"pr", projectionHead}: 1}},
		{"a push deleting the open pull request's head branch", nil, true, map[string]string{
			"kind": "push", "repo": "acme/widgets", "ref": "refs/heads/feature-7", "after": deletedRef,
		}, map[projectionSample]float64{{"push", projectionClosedHeadsUnread}: 1}},
		// The window takes acme/widgets from here on: a pull request of it is a window fact too,
		// which the rows above leave out so each names its own writes.
		{"a review", func() { intake.windowRepos = []string{"acme/widgets"} }, true, map[string]string{
			"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "7", "head_sha": "d7", "author": "alice",
			"review_id": "12", "state": "approved", "commit_id": "d7", "submitted_at": "2026-01-01T00:00:00Z",
		}, map[projectionSample]float64{{"review", projectionWindowFacts}: 1}},
		{"a review of a repository the window does not take", nil, true, map[string]string{
			"kind": "review", "action": "submitted", "repo": "other/repo", "number": "7", "head_sha": "d7", "author": "alice",
			"review_id": "13", "state": "approved", "commit_id": "d7", "submitted_at": "2026-01-01T00:00:00Z",
		}, nil},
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
		wantAdded(row.name, encodedEnvelope(t, row.payload), row.stored, row.want)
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
	// These rows route whole envelopes: the merge-group cancel and the authority apply read the
	// envelope's dedupe key, delivery GUID and source beside its payload.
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
		wantAdded(row.name, row.envelope, true, row.want)
	}

	// A merged pull request whose read of GitHub fails writes its head and no delivery row: the
	// head's sample alone, and the route's error.
	failed := maps.Clone(merged)
	failed["number"] = "43"
	if added, err := routeAdding(t, intake, registry, &settings, encodedEnvelope(t, failed), true, deliveries.Now()); err == nil || !maps.Equal(added, map[projectionSample]float64{{"pr", projectionHead}: 1}) {
		t.Fatalf("a merged pull request GitHub could not be read for added %v and answered %v, want the head's sample alone and an error", added, err)
	}
	// A kind the intake records nothing of, whose handling writes the freshness stamp alone.
	if added, err := routeAdding(t, intake, registry, &settings, encodedEnvelope(t, map[string]string{"kind": "comment", "repo": "acme/widgets", "number": "7"}), true, deliveries.Now()); err != nil || len(added) != 0 {
		t.Fatalf("a comment added %v and answered %v, want nothing", added, err)
	}
	// A deploy run whose production deploys' write fails commits its run and its jobs and no deploy.
	if _, err := pool.Exec(ctx, `
		create function refuse_deploy() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses every deploy'; end $$;
		create trigger refuse_deploy before insert on deploys for each row execute function refuse_deploy();
	`); err != nil {
		t.Fatalf("refuse the production deploys' write: %v", err)
	}
	failing := maps.Clone(deploy)
	failing["run_id"] = "902"
	if added, err := routeAdding(t, intake, registry, &settings, encodedEnvelope(t, failing), true, deliveries.Now()); err != nil ||
		!maps.Equal(added, map[projectionSample]float64{{"workflow", projectionRun}: 1, {"workflow", projectionRunJobs}: 1}) {
		t.Fatalf("a deploy run whose production deploys could not be written added %v and answered %v, want its run and its jobs alone", added, err)
	}
}

// routeAdding routes envelope through intake, stored 2 s before now when stored is set, and answers
// the samples of WebhookProjectionMetric it added and the route's error. It fails t for a sample of
// under 2 s, and for a head, deployed_events or github_authority sample - which end at the commit
// time the write gives events.Broker.Publish, on the broker's still clock - of other than exactly
// 2 s.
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
		exact := sample.projection == projectionHead || sample.projection == projectionDeployedEvents || sample.projection == projectionGitHubAuthority
		if took < 2*rise || exact && took != 2*rise {
			t.Errorf("%+v observed %v samples summing %v s, want each at least the 2 s since the message was stored, and exactly 2 s for a write timed by its Publish time", sample, rise, took)
		}
	}
	return added, err
}

// A webhook a running intake takes from the stream is timed from the moment the stream stored it,
// which the intake reads off the message itself: a pull request's opening, published to the
// intake's durable, commits its head and is observed once, under pr and head, at the time from the
// store that the stream's own record of the message names to the commit. The broker's clock
// stands at a moment a minute on, which the head write reads as its commit time, so the sample is
// exactly that moment less the store.
func TestAWebhookFromTheStreamIsTimedFromItsStore(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	registry := metrics.New()
	committedAt := time.Now().Add(time.Minute)
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(metrics.New(), clocktest.New(committedAt)))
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
	stored, err := natsClient.JS().GetMsg(bus.Stream, sequence)
	if err != nil {
		t.Fatalf("read the stream's record of the webhook at sequence %d: %v", sequence, err)
	}
	head := projectionSample{"pr", projectionHead}
	want := committedAt.Sub(stored.Time).Seconds()
	if counts, sums := projectionSeries(t, registry); !maps.Equal(counts, map[projectionSample]float64{head: 1}) || sums[head] != want {
		t.Fatalf("the webhook stored at %s added the samples %v summing %v s, want one %+v sample of %v s, from that store to the head's commit at %s",
			stored.Time.Format(time.RFC3339Nano), counts, sums, head, want, committedAt.Format(time.RFC3339Nano))
	}
}

// Each deployed event of one pass of RecordDeployedEvents is observed at its own commit, from the
// time the message that ran the pass was stored, 2 s before on the broker's clock, which does not
// move, so each sample is exactly 2 s. Two pull requests whose writes both commit give two samples.
// A pass whose second write fails after the first committed gives the first one's sample and the
// error. With the second pull request's row held by a transaction of the test's own, which the
// second write's mark waits on, the first one's sample is there while the second waits, and the
// second's comes once the hold is let go.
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
			deliveries := clocktest.New(time.Now())
			broker := events.NewBroker()
			broker.TimeDelivery(events.NewLiveDelivery(metrics.New(), deliveries))
			intake := &Intake{projections: NewProjectionTimer(registry)}
			observed := intake.projectionsFor(withMessageStored(ctx, deliveries.Now().Add(-2*time.Second)), "workflow")
			deployed := projectionSample{"workflow", projectionDeployedEvents}
			requireSamples := func(what string, want float64) {
				t.Helper()
				counts, sums := projectionSeries(t, registry)
				if counts[deployed] != want || sums[deployed] != 2*want {
					t.Fatalf("%s: %v deployed_events samples summing %v s, want %v of exactly 2 s", what, counts[deployed], sums[deployed], want)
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
				done := make(chan error, 1)
				go func() {
					written, err := RecordDeployedEvents(observed, pool, settings, broker)
					if err == nil && written != 2 {
						err = fmt.Errorf("wrote %d issue.deployed events, want 2", written)
					}
					done <- err
				}()
				testwait.Until(t, "the first pull request's sample while the second waits on its row", func() (string, bool) {
					counts, _ := projectionSeries(t, registry)
					var waiting int
					if err := pool.QueryRow(ctx, `
						select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
					`).Scan(&waiting); err != nil {
						t.Fatalf("count the lock waits: %v", err)
					}
					return fmt.Sprintf("%v samples, %d waiting on a lock", counts[deployed], waiting), counts[deployed] == 1 && waiting == 1
				})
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
