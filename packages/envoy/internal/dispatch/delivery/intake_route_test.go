package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestIntakeDedupesAMergedPullRequestEnvelope(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": "abc123", "additions": 10, "deletions": 2, "body": "",
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget\n\nOmp-Session: 01a1-test-session", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	client := fake.newTestClient()

	natsClient := intakeTestClient(t)

	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	envelopeFields := map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42",
		"title": "feat: a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"merged": "true", "merge_commit_sha": "abc123", "updated_at": "2024-01-01T02:00:00Z",
	}
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, envelopeFields)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, envelopeFields)

	awaitAcknowledged(t, natsClient)
	var count int
	if err := pool.QueryRow(ctx, "select count(*) from delivery_pull_requests where repo = $1 and number = $2", "acme/widgets", 42).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("delivery_pull_requests row count for acme/widgets#42 = %d, want exactly 1 (two envelopes for the same merge must dedupe through the shared upsert)", count)
	}

	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 42))
	if err != nil {
		t.Fatalf("scan pull request: %v", err)
	}
	if pr.Partial {
		t.Error("pr.Partial = true, want false (the completing fetch succeeded)")
	}
	if pr.Additions == nil || *pr.Additions != 10 {
		t.Errorf("pr.Additions = %v, want 10", pr.Additions)
	}
	if len(pr.Sessions) != 1 || pr.Sessions[0] != "01a1-test-session" {
		t.Errorf("pr.Sessions = %v, want [01a1-test-session]", pr.Sessions)
	}

	got, err := GetSettings(ctx, pool)
	if err != nil || got.LastEventAt == nil {
		t.Errorf("settings.LastEventAt not recorded after intake processed an event: %+v, %v", got, err)
	}
	_ = settings
}

func TestIntakeKeepsAnAttributedMergeFinalized(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		readFirst bool
	}{
		{name: "newer unmerged close"},
		{name: "merge webhook after confirming read", readFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const number = 7416
			const mergedAt = "2026-11-23T21:10:00Z"
			const mergedHead = "1212121212121212121212121212121212121212"
			const otherHead = "3434343434343434343434343434343434343434"
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			seedDefaultBranch(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, number)
			dependent := seedHeadIssue(t, ctx, pool, number+1)
			if _, err := pool.Exec(ctx, `
				insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`,
				dependent, issue); err != nil {
				t.Fatalf("make %s depend on %s: %v", dependent, issue, err)
			}

			merge := pullRequestWebhook(issue, "closed", number, mergedHead, "main", finalizedMerge, mergedAt, mergedAt)
			pull := merge["pull_request"].(map[string]any)
			pull["created_at"] = "2026-11-23T21:00:00Z"
			pull["user"] = map[string]any{"login": "octocat"}
			pull["labels"] = []any{map[string]any{"name": "non-task"}}
			fake := newFakeGitHub(t)
			pullPath := fmt.Sprintf("GET /repos/%s/pulls/%d", deliveryRepo, number)
			fake.handle(pullPath, func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, pull)
			})
			fake.handle(pullPath+"/commits", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "2" {
					mustEncode(t, w, []any{})
					return
				}
				mustEncode(t, w, []any{map[string]any{"sha": mergedHead, "commit": map[string]any{
					"message": "feat: a widget", "author": map[string]any{"date": pull["created_at"]},
				}}})
			})
			github := fake.newTestClient()
			broker, attributor := events.NewBroker(), NewAttributor()
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
				github, broker, loadedSettingsCache(t, ctx, pool), attributor))
			awaitBoundDurable(t, natsClient)
			deliver := func(body map[string]any) {
				t.Helper()
				publishPullRequestEnvelope(t, natsClient, "acme", "widgets", number, envelopePayload(t, body))
				awaitAcknowledged(t, natsClient)
			}
			wantFinalized := PullRequestFinalizedEventPayload{
				Repository: deliveryRepo, Number: number, Head: mergedHead, Merge: finalizedMerge,
				State: "merged", Base: "main", Protected: true,
			}
			requireFinalization := func(stage string) {
				t.Helper()
				head := readHead(t, ctx, pool, deliveryRepo, number)
				if head.State != "merged" || head.HeadSHA != mergedHead || head.IssueKey == nil || *head.IssueKey != issue {
					t.Fatalf("%s: #%d is %s at %s for %v, want merged at %s for %s",
						stage, number, head.State, head.HeadSHA, head.IssueKey, mergedHead, issue)
				}
				finalized := finalizedPayloads(t, ctx, pool, issue)
				var notices, named int
				if err := pool.QueryRow(ctx, `
					select count(*), count(*) filter (where payload->>'key' = $1)
					from events where issue_key = $1 and type = $2`,
					dependent, model.IssueEligibilityChangedEventType).Scan(&notices, &named); err != nil {
					t.Fatalf("%s: read the eligibility notices of %s: %v", stage, dependent, err)
				}
				if len(finalized) != 1 || finalized[0] != wantFinalized || notices != 1 || named != 1 {
					t.Fatalf("%s: finalizations = %+v, eligibility notices = %d (%d naming %s); want one %+v and one notice naming %s",
						stage, finalized, notices, named, dependent, wantFinalized, dependent)
				}
			}

			deliver(pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:00:00Z"))
			stage := "after the merge webhook"
			if tc.readFirst {
				readAt := mergeTestTime(t, mergedAt).Add(time.Minute)
				if err := attributor.RefreshPullRequestHead(ctx, pool, github, broker, nil, deliveryRepo, number, readAt); err != nil {
					t.Fatalf("read the merge of #%d from GitHub: %v", number, err)
				}
				requireFinalization("after the confirming GitHub read")
				head := readHead(t, ctx, pool, deliveryRepo, number)
				if head.CheckedAt == nil || !head.CheckedAt.Equal(readAt) {
					t.Fatalf("after the confirming GitHub read #%d is checked at %v, want %v", number, head.CheckedAt, readAt)
				}
				stage = "after replaying the merge webhook"
			}
			deliver(merge)
			requireFinalization(stage)
			stored, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+`
				from delivery_pull_requests where repo = $1 and number = $2`, deliveryRepo, number))
			if err != nil || stored.Partial || stored.MergeCommitSHA == nil || *stored.MergeCommitSHA != finalizedMerge {
				t.Fatalf("%s: verified delivery of #%d = %+v, %v; want a complete delivery of %s", stage, number, stored, err, finalizedMerge)
			}
			if !tc.readFirst {
				close := pullRequestStateEvent(issue, "closed", "closed", number, "2026-11-23T21:15:00Z")
				close["pull_request"].(map[string]any)["head"].(map[string]any)["sha"] = otherHead
				deliver(close)
				requireFinalization("after the newer unmerged close")
			}
		})
	}
}

func TestIntakeAcksAKindItDoesNotRecordWithoutLoggingOrWriting(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	const checks = `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"abc123","check_runs":[{"name":"test","id":11}],` +
		`"generation":3,"snapshot":"snapshot","failed":{"count":0,"checks":[]},"running":{"count":0,"checks":[]},` +
		`"passed":{"count":1,"checks":["test"]},"queued":{"count":0,"checks":[]},"cancelled":{"count":0,"checks":[]},` +
		`"skipped":{"count":0,"checks":[]},"failing_checks":[]}`
	publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("acme", "widgets", "pr.7.checks"), checks)
	publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("acme", "widgets", "pr.7.comment"),
		`{"kind":"comment","action":"created","repo":"acme/widgets","number":"7","author":"octocat"}`)
	awaitAcknowledged(t, natsClient)

	for _, record := range logs() {
		if record["level"] == "ERROR" && strings.HasPrefix(fmt.Sprint(record["msg"]), "dispatch delivery:") {
			t.Errorf("intake logged an ERROR for a kind it does not record: %v", record)
		}
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if settings.LastEventAt != nil {
		t.Errorf("last_event_at = %v, want null: a kind intake does not record writes nothing", *settings.LastEventAt)
	}
	var prs int
	if err := pool.QueryRow(ctx, "select count(*) from delivery_pull_requests").Scan(&prs); err != nil {
		t.Fatalf("count pull requests: %v", err)
	}
	if runs := countRuns(t, ctx, pool); prs != 0 || runs != 0 {
		t.Errorf("stored %d pull requests and %d runs, want none", prs, runs)
	}
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Errorf("minted %d installation tokens, want none: a kind intake does not record calls no GitHub", mints)
	}
}

func TestIntakeAcksAnEnvelopeWithNoPayloadSilently(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("unknown", "unknown", "comment"), "")
	awaitAcknowledged(t, natsClient)

	for _, record := range logs() {
		if record["level"] == "ERROR" && strings.HasPrefix(fmt.Sprint(record["msg"]), "dispatch delivery:") {
			t.Errorf("intake logged an ERROR for an envelope with no payload: %v", record)
		}
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if settings.LastEventAt != nil || fake.tokenMints.Load() != 0 {
		t.Errorf("an envelope with no payload wrote or fetched: last_event_at %v, %d token mints", settings.LastEventAt, fake.tokenMints.Load())
	}
}

func TestIntakeHandlesAMergedPullRequestEnvelopeWithAMemberItDoesNotRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/7", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 7, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/7",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": "abc123", "additions": 10, "deletions": 2, "body": "",
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	topic := contracts.GithubResourceSubject("acme", "widgets", "pr", "7")
	publishGitHubEnvelope(t, natsClient, topic,
		`{"kind":"pr","action":"closed","repo":"acme/widgets","number":"7","author":"octocat",`+
			`"merged":"true","merge_commit_sha":"abc123","labels":["non-task"],"draft":false,"review":{"state":"approved"}}`)
	awaitAcknowledged(t, natsClient)

	for _, record := range logs() {
		if record["level"] == "ERROR" && strings.HasPrefix(fmt.Sprint(record["msg"]), "dispatch delivery:") {
			t.Errorf("intake logged an ERROR for a pull request with a member it does not read: %v", record)
		}
	}
	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 7))
	if err != nil {
		t.Fatalf("read the stored pull request acme/widgets#7: %v", err)
	}
	if pr.Partial || pr.Additions == nil || *pr.Additions != 10 {
		t.Errorf("stored pull request = %+v, want the completed fetch (not partial, 10 additions)", pr)
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if settings.LastEventAt == nil {
		t.Error("last_event_at = null, want the handled envelope's time recorded")
	}
}

// If this test fails because it is brittle, delete it.
func TestIntakeWarnsOfAWorkflowRunWhoseRunIDIsNotAString(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	topic := contracts.GithubWorkflowSubject("acme", "widgets", "deploy_yml", "completed")
	publishGitHubEnvelope(t, natsClient, topic,
		`{"kind":"workflow","action":"completed","repo":"acme/widgets","path":".github/workflows/deploy.yml","run_id":["1"]}`)
	awaitAcknowledged(t, natsClient)

	warned := false
	for _, record := range logs() {
		if record["level"] == "WARN" && record["msg"] == "dispatch delivery: process event" && record["subject"] == topic &&
			strings.HasPrefix(fmt.Sprint(record["error"]), `workflow envelope: malformed run_id ""`) {
			warned = true
		}
		if record["level"] == "ERROR" && strings.HasPrefix(fmt.Sprint(record["msg"]), "dispatch delivery:") {
			t.Errorf("intake logged an ERROR for a workflow run whose run_id is not a string: %v", record)
		}
	}
	if !warned {
		t.Errorf("no WARN \"dispatch delivery: process event\" naming the malformed run_id for %s; logged %v", topic, logs())
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if settings.LastEventAt != nil || countRuns(t, ctx, pool) != 0 || fake.tokenMints.Load() != 0 {
		t.Errorf("a run with no run_id wrote or fetched: last_event_at %v, %d runs, %d token mints",
			settings.LastEventAt, countRuns(t, ctx, pool), fake.tokenMints.Load())
	}
}

// If this test fails because it is brittle, delete it.
func TestIntakeLogsAMalformedEnvelopePayload(t *testing.T) {
	t.Parallel()
	topic := contracts.GithubResourceSubject("acme", "widgets", "pr", "7")
	for _, envelope := range []struct{ name, payload string }{
		{"not an object", `["pr","closed"]`},
		{"kind not a string", `{"kind":["pr"],"action":"closed","repo":"acme/widgets","number":"7","merged":"true"}`},
	} {
		t.Run(envelope.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			logs := captureIntakeLogs(t)
			fake := newFakeGitHub(t)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			publishGitHubEnvelope(t, natsClient, topic, envelope.payload)
			awaitAcknowledged(t, natsClient)

			logged := false
			for _, record := range logs() {
				if record["level"] == "ERROR" && record["msg"] == "dispatch delivery: decode envelope payload" && record["subject"] == topic {
					logged = true
				}
			}
			if !logged {
				t.Errorf("no ERROR \"dispatch delivery: decode envelope payload\" for %s; logged %v", topic, logs())
			}
			settings, err := GetSettings(ctx, pool)
			if err != nil {
				t.Fatalf("read settings: %v", err)
			}
			if settings.LastEventAt != nil || countRuns(t, ctx, pool) != 0 || fake.tokenMints.Load() != 0 {
				t.Errorf("a malformed envelope wrote or fetched: last_event_at %v, %d runs, %d token mints",
					settings.LastEventAt, countRuns(t, ctx, pool), fake.tokenMints.Load())
			}
		})
	}
}

func TestIntakeDiscardsAnEnvelopeItDoesNotWantWithoutCallingGitHub(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("GitHub was called for an envelope the intake does not want: %s", r.URL.Path)
	})

	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	const unwanted = 8
	for i := range unwanted {
		workflowPath, owner, repo := ".github/workflows/unrelated.yml", "acme", "widgets"
		if i%2 == 1 {
			workflowPath, owner, repo = ".github/workflows/deploy.yml", "other-org", "other-repo"
		}
		publishWorkflowEnvelope(t, natsClient, owner, repo, workflowPath, int64(7000+i))
	}

	var info *natsgo.ConsumerInfo
	var lastSeq uint64
	waitFor(t, func() bool {
		stream, err := natsClient.JS().StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatalf("read stream info: %v", err)
		}
		info, err = natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			t.Fatalf("read consumer info: %v", err)
		}
		lastSeq = stream.State.LastSeq
		return info.AckFloor.Stream >= lastSeq && info.NumPending == 0
	}, func() string {
		return fmt.Sprintf("the intake did not acknowledge every envelope it discarded\n%s", intakeStateReport(t, natsClient))
	})
	t.Logf("discarded %d envelopes: ack_floor=%d last_seq=%d redelivered=%d",
		unwanted, info.AckFloor.Stream, lastSeq, info.NumRedelivered)
	if stored := countRuns(t, ctx, pool); stored != 0 {
		t.Fatalf("delivery_runs rows = %d, want 0 (a discarded envelope stores no run)", stored)
	}
}

func TestIntakeRoutesByTheSettingsInForceWhenAnEnvelopeArrives(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	oldPath, newPath := settings.DeployWorkflowPath, ".github/workflows/release.yml"

	var mu sync.Mutex
	fetched := map[int64]bool{}
	created := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	rerun := created.Add(30 * time.Minute)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		if err != nil {
			t.Errorf("parse run id %q: %v", r.PathValue("run_id"), err)
		}
		mu.Lock()
		fetched[id] = true
		mu.Unlock()
		served := smallRun(id, created)
		served["run_started_at"] = rerun.Format(time.RFC3339)
		mustEncode(t, w, served)
	})

	natsClient := intakeTestClient(t)
	wake := settingsWake(t, pool)
	var settingsCache *SettingsCache
	waits := recordSettingsWaits(t, wake, func() bool {
		held := settingsCache.Load()
		return held != nil && held.DeployWorkflowPath == newPath
	})
	settingsCache = newSettingsCache(pool, wake, tuningFor(t))
	runSettingsCache(t, settingsCache)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), settingsCache, NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	testwait.Until(t, "the settings cache to wait after its first two reads with no retry armed and no wake pending", func() ([]settingsWait[bool], bool) {
		seen := waits.all()
		if len(seen) < 2 {
			return seen, false
		}
		last := seen[len(seen)-1]
		return seen, !last.retrying && last.pending == 0
	})

	settings.DeployWorkflowPath = newPath
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
		t.Fatalf("change the deploy workflow path: %v", err)
	}
	waitFor(t, func() bool {
		held := settingsCache.Load()
		return held != nil && held.DeployWorkflowPath == newPath
	}, func() string {
		return fmt.Sprintf("the running intake's settings = %+v after the write, want deploy workflow path %s", settingsCache.Load(), newPath)
	})
	seen := waits.all()
	for i, wait := range seen {
		if wait.seen {
			break
		}
		if wait.retrying {
			t.Fatalf("the settings cache's wait %d of %+v had its retry armed before it took the new path: the change did not come by the write's wake alone", i+1, seen)
		}
	}

	const onNewPath, onOldPath = int64(8001), int64(8002)
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", newPath, onNewPath)
	awaitRuns(t, ctx, pool, natsClient, 1)
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", oldPath, onOldPath)

	awaitAcknowledged(t, natsClient)
	mu.Lock()
	defer mu.Unlock()
	if !fetched[onNewPath] {
		t.Fatalf("the run on the new deploy workflow path %s was never fetched", newPath)
	}
	if fetched[onOldPath] {
		t.Fatalf("the run on the old deploy workflow path %s was fetched after the settings moved off it", oldPath)
	}
	if stored := countRuns(t, ctx, pool); stored != 1 {
		t.Fatalf("delivery_runs rows = %d, want 1 (only the new path's run)", stored)
	}
	run, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = $1`, onNewPath))
	if err != nil || run.CreatedAt == nil || !run.CreatedAt.Equal(created) || !run.StartedAt.Equal(rerun) {
		t.Fatalf("stored run = %+v, %v: want created_at %v beside started_at %v", run, err, created, rerun)
	}
}

func TestReviewIntakeRecordsTheSameDeliveryOnlyForAnEnrolledRepository(t *testing.T) {
	t.Parallel()
	const repo, number, reviewID, author = "acme/widgets", 7, 1099511627777, "alice"
	const head = "0123456789abcdef0123456789abcdef01234567"
	const delivery = "review-intake-same-head"
	envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "pull_request_review", Delivery: delivery, EventID: delivery, TraceID: delivery,
		Body: windowReviewBody(number, reviewID, author, "approved", head, head, "2026-09-03T12:03:00Z"),
	})
	for _, arm := range []struct {
		name         string
		repositories []string
		want         int
	}{
		{name: "omitted"},
		{name: "enrolled", repositories: []string{repo}, want: 1},
	} {
		t.Run(arm.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: repo, Number: number, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatal(err)
			}
			client := intakeTestClient(t)
			intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t),
				events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			intake.windowRepos = arm.repositories
			startIntake(t, intake)
			awaitBoundDurable(t, client)

			ack, err := client.PublishAckWithin(testwait.Context(t), envelope)
			if err != nil || ack.Sequence == 0 || ack.Duplicate {
				t.Fatalf("the fresh stream did not store the review: %+v, %v", ack, err)
			}
			stored, err := client.JS().GetMsg(bus.Stream, ack.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			var observed contracts.Envelope
			if err := json.Unmarshal(stored.Data, &observed); err != nil {
				t.Fatal(err)
			}
			var fields map[string]string
			if err := json.Unmarshal([]byte(observed.Payload), &fields); err != nil {
				t.Fatal(err)
			}
			if stored.Subject != "notifications.github.acme.widgets.pr.7.review" ||
				observed.SourceEventID != delivery || observed.Payload != envelope.Payload ||
				fields["repo"] != repo || fields["number"] != strconv.Itoa(number) ||
				fields["review_id"] != strconv.FormatInt(reviewID, 10) ||
				fields["commit_id"] != head || fields["head_sha"] != head {
				t.Fatalf("stream sequence %d stored a different review: %s %+v", ack.Sequence, stored.Subject, fields)
			}

			awaitAcknowledged(t, client)
			var total, exact int
			if err := pool.QueryRow(ctx, `
				select count(*), count(*) filter (
					where repo = $1 and number = $2 and reviewer = $3
						and review_id = $4 and commit_sha = $5 and state = 'APPROVED'
				)
				from pull_request_reviews`,
				repo, number, author, reviewID, head).Scan(&total, &exact); err != nil {
				t.Fatal(err)
			}
			if total != arm.want || exact != arm.want {
				t.Fatalf("%s after acknowledging stream sequence %d: %d total receipts, %d exact, want %d each",
					delivery, ack.Sequence, total, exact, arm.want)
			}
			t.Logf("%s on %s#%d review %d at %s: published sequence %d, exact receipts %d",
				delivery, repo, number, reviewID, head, ack.Sequence, exact)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheIntakeRecordsWindowFacts(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
		t.Fatalf("seed the head row of #7: %v", err)
	}
	steps := []struct {
		name    string
		payload map[string]any
		wrote   bool
		want    string
	}{
		{"a review approved at h1",
			map[string]any{"kind": "review", "action": "submitted", "author": "alice", "review_id": "12", "state": "approved", "commit_id": "h1", "head_sha": "h1", "submitted_at": "2026-01-01T00:00:00Z"}, true,
			"facts head=h1 draft=<nil> queued=false request=<nil> failed=[] checks= stack=/:<nil>/<nil> unread=[state]\nreview alice 12 APPROVED h1"},
		{"a settlement at h1",
			map[string]any{"kind": "checks", "sha": "h1", "failed": map[string]any{"checks": []string{"ci-ok"}}, "cancelled": map[string]any{"checks": []string{"lint"}}, "statuses": []any{map[string]any{"context": "legacy", "state": "error"}, map[string]any{"context": "fine", "state": "success"}}}, true,
			"facts head=h1 draft=<nil> queued=false request=<nil> failed=[ci-ok legacy lint] checks=h1 stack=/:<nil>/<nil> unread=[state]\nreview alice 12 APPROVED h1"},
		{"an enqueue",
			map[string]any{"kind": "pr", "action": "enqueued", "head_sha": "h1", "base_ref": "main", "draft": "false"}, true,
			"facts head=h1 draft=false queued=false request=1 failed=[ci-ok legacy lint] checks=h1 stack=/:<nil>/<nil> unread=[]\nreview alice 12 APPROVED h1"},
		{"a dequeue",
			map[string]any{"kind": "pr", "action": "dequeued", "head_sha": "h1", "base_ref": "main", "draft": "false"}, true,
			"facts head=h1 draft=false queued=false request=2 failed=[ci-ok legacy lint] checks=h1 stack=/:<nil>/<nil> unread=[]\nreview alice 12 APPROVED h1"},
		{"a push to h2 that read the stack",
			map[string]any{"kind": "pr", "action": "synchronize", "head_sha": "h2", "base_ref": "feature-base", "draft": "false", "stack_read": "true", "stack_number": "3", "stack_base_ref": "main"}, true,
			"facts head=h2 draft=false queued=false request=3 failed=[] checks= stack=h2/feature-base:3/main unread=[]\nreview alice 12 APPROVED h1"},
		{"the settlement of h2",
			map[string]any{"kind": "checks", "sha": "h2"}, true,
			"facts head=h2 draft=false queued=false request=3 failed=[] checks=h2 stack=h2/feature-base:3/main unread=[]\nreview alice 12 APPROVED h1"},
		{"a merge group asked checks of",
			map[string]any{"kind": "merge_group", "action": "checks_requested", "head_sha": "group", "head_ref": "gh-readonly-queue/main/pr-7", "base_sha": "base"}, true,
			"facts head=h2 draft=false queued=false request=3 failed=[] checks=h2 stack=h2/feature-base:3/main unread=[]\ngroup group gh-readonly-queue/main/pr-7 base\nreview alice 12 APPROVED h1"},
		{"the merge group destroyed",
			map[string]any{"kind": "merge_group", "action": "destroyed", "head_sha": "group"}, true,
			"facts head=h2 draft=false queued=false request=3 failed=[] checks=h2 stack=h2/feature-base:3/main unread=[]\ngroup group gh-readonly-queue/main/pr-7 base destroyed\nreview alice 12 APPROVED h1"},
	}
	for _, step := range steps {
		step.payload["repo"], step.payload["number"] = "acme/widgets", "7"
		payload, err := json.Marshal(step.payload)
		if err != nil {
			t.Fatal(err)
		}
		if wrote, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, string(payload)); err != nil || wrote != step.wrote {
			t.Fatalf("%s: wrote %t, %v; want wrote %t and no error", step.name, wrote, err, step.wrote)
		}
		if got := windowRows(t, ctx, pool); got != step.want {
			t.Fatalf("the window's rows after %s:\n%s\nwant\n%s", step.name, got, step.want)
		}
	}
	before := windowRows(t, ctx, pool)
	if wrote, err := RecordWindowEnvelope(ctx, pool, []string{"other/repo"}, `{"kind":"pr","action":"enqueued","repo":"acme/widgets","number":"7","head_sha":"h3"}`); err != nil || wrote {
		t.Fatalf("an envelope of a repository outside the setting: wrote %t, %v; want nothing written", wrote, err)
	}
	if after := windowRows(t, ctx, pool); after != before {
		t.Fatalf("an envelope of a repository outside the setting changed the rows:\n%s\nwant\n%s", after, before)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRouteRecordsWindowFacts(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, repos := range [][]string{nil, {"acme/widgets"}} {
		in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: repos, heldDurable: heldDurable{tuning: tuningFor(t)}}
		for _, payload := range []string{
			`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":"h1","author":"alice","review_id":"12","state":"approved","commit_id":"h1","submitted_at":"2026-01-01T00:00:00Z"}`,
			`{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h1","failed":{"checks":["ci-ok"]}}`,
			`{"kind":"merge_group","action":"checks_requested","repo":"acme/widgets","head_sha":"group","head_ref":"queue","base_sha":"base"}`,
		} {
			if handled, err := in.route(ctx, nil, &contracts.Envelope{Payload: payload}); err != nil || handled {
				t.Fatalf("route(%s) with window repositories %v = %t, %v; want not handled and no error", payload, repos, handled, err)
			}
		}
		want := ""
		if repos != nil {
			want = "facts head=h1 draft=<nil> queued=false request=<nil> failed=[ci-ok] checks=h1 stack=/:<nil>/<nil> unread=[state]\ngroup group queue base\nreview alice 12 APPROVED h1"
		}
		if got := windowRows(t, ctx, pool); got != want {
			t.Fatalf("the window's rows with window repositories %v:\n%s\nwant\n%s", repos, got, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAMalformedWindowEventIsParkedAsAGapOfItsRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := &contracts.Envelope{SourceEventID: "delivery-no-review-id", Payload: `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","state":"approved","author":"alice"}`}
	for range 2 {
		if handled, err := in.route(ctx, nil, envelope); err != nil || handled {
			t.Fatalf("route of a review the window cannot record = %t, %v; want not handled and no error", handled, err)
		}
	}
	var gaps int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_event_gaps where repo = 'acme/widgets'`).Scan(&gaps); err != nil {
		t.Fatal(err)
	}
	if gaps != 1 {
		t.Fatalf("%d gaps of acme/widgets after the malformed review came twice, want one", gaps)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-no-review-id"); effects[effectMergeWindow] != 1 {
		t.Fatalf("the malformed review's delivery claimed %v, want the window's effect once", effects)
	}
	var logged []map[string]any
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: parked a merge window event; the repair pass reads what it names" {
			logged = append(logged, record)
		}
	}
	if len(logged) != 1 || logged[0]["level"] != "ERROR" || logged[0]["repo"] != "acme/widgets" || !strings.Contains(fmt.Sprint(logged[0]["error"]), "review id") {
		t.Fatalf("the intake logged %v of the park, want one error naming acme/widgets and the missing review id", logged)
	}
}
