package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestIntakeDedupesAMergedPullRequestEnvelope(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 42)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget\n\nOmp-Session: 01a1-test-session", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	client := fake.newTestClient()

	natsClient := intakeTestClient(t)

	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	envelopeFields := mergedPullRequest(42)
	envelopeFields["title"], envelopeFields["url"] = issue+": a widget", "https://github.com/acme/widgets/pull/42"
	envelopeFields["merge_commit_sha"], envelopeFields["updated_at"] = fmt.Sprintf("%040x", 43), "2024-01-01T02:00:00Z"
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, envelopeFields)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, envelopeFields)

	awaitAcknowledged(t, natsClient)
	if rows := count(t, ctx, pool, `select count(*) from pull_request_heads`); rows != 1 {
		t.Fatalf("pull_request_heads holds %d rows after two envelopes for the merge of acme/widgets#42, want exactly 1 (they must dedupe through the shared upsert)", rows)
	}
	head := readHead(t, ctx, pool, "acme/widgets", 42)
	if head.State != "merged" || head.HeadSHA != envelopeFields["head_sha"] || head.IssueKey == nil || *head.IssueKey != issue {
		t.Errorf("the head row of acme/widgets#42 is %s at %s and credits %q, want merged at %s and %s", head.State, head.HeadSHA, creditedTo(head.IssueKey), envelopeFields["head_sha"], issue)
	}
	if moved := attributionEvents(t, ctx, pool, issue); len(moved) != 1 {
		t.Errorf("%s carries %d attribution events after two envelopes for one merge, want 1: %+v", issue, len(moved), moved)
	}
}

func TestIntakeAcksAKindItDoesNotRecordWithoutLoggingOrWriting(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor()))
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
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads`); heads != 0 {
		t.Errorf("stored the heads of %d pull requests, want none: a kind intake does not record writes nothing", heads)
	}
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Errorf("minted %d installation tokens, want none: a kind intake does not record calls no GitHub", mints)
	}
}

func TestIntakeAcksAnEnvelopeWithNoPayloadSilently(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("unknown", "unknown", "comment"), "")
	awaitAcknowledged(t, natsClient)

	for _, record := range logs() {
		if record["level"] == "ERROR" && strings.HasPrefix(fmt.Sprint(record["msg"]), "dispatch delivery:") {
			t.Errorf("intake logged an ERROR for an envelope with no payload: %v", record)
		}
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads`); heads != 0 || fake.tokenMints.Load() != 0 {
		t.Errorf("an envelope with no payload wrote or fetched: %d head rows, %d token mints", heads, fake.tokenMints.Load())
	}
}

func TestIntakeHandlesAMergedPullRequestEnvelopeWithAMemberItDoesNotRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	startIntake(t, intake)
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
	if head := readHead(t, ctx, pool, "acme/widgets", 7); head.State != "merged" {
		t.Errorf("the stored head of acme/widgets#7 = %+v, want it merged", head)
	}
}

// If this test fails because it is brittle, delete it.
func TestIntakeGivesUpAWorkflowRunWhoseRunIDIsNotAString(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	intake.cancels = cancelTestEntries
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	topic := contracts.GithubWorkflowSubject("acme", "widgets", "ci.yaml", "completed")
	publishGitHubEnvelope(t, natsClient, topic,
		`{"kind":"workflow","action":"completed","repo":"acme/widgets","path":".github/workflows/ci.yaml","run_id":["1"],`+
			`"head_branch":"gh-readonly-queue/main/pr-7-h1","run_attempt":"1","updated_at":"2024-01-01T00:00:00Z"}`)
	awaitAcknowledged(t, natsClient)

	if lost := messagesOf(logs(), eventGivenUpLine); len(lost) != 1 || lost[0]["level"] != "ERROR" || lost[0]["part"] != string(partMergeGroup) || lost[0]["subject"] != topic ||
		!strings.HasPrefix(fmt.Sprint(lost[0]["error"]), errMalformedPayload.Error()+": a workflow run of acme/widgets names no run, attempt or update time ") {
		t.Errorf("the lines of what was given up are %v, want one ERROR of the merge group that names %s and the malformed run_id; logged %v", lost, topic, logs())
	}
	if runs := count(t, ctx, pool, `select count(*) from merge_group_cancel_runs`); runs != 0 || fake.tokenMints.Load() != 0 {
		t.Errorf("a run with no run_id wrote or fetched: %d runs, %d token mints", runs, fake.tokenMints.Load())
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
			logs := captureIntakeLogs(t)
			fake := newFakeGitHub(t)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			publishGitHubEnvelope(t, natsClient, topic, envelope.payload)
			awaitAcknowledged(t, natsClient)

			logged := false
			for _, record := range logs() {
				if record["level"] == "ERROR" && record["msg"] == eventGivenUpLine && record["part"] == string(partEnvelope) && record["subject"] == topic {
					logged = true
				}
			}
			if !logged {
				t.Errorf("no ERROR %q of the envelope for %s; logged %v", eventGivenUpLine, topic, logs())
			}
			if heads := count(t, ctx, pool, `select count(*) from pull_request_heads`); heads != 0 || fake.tokenMints.Load() != 0 {
				t.Errorf("a malformed envelope wrote or fetched: %d head rows, %d token mints", heads, fake.tokenMints.Load())
			}
		})
	}
}

func TestIntakeDiscardsAnEnvelopeItDoesNotWantWithoutCallingGitHub(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("GitHub was called for an envelope the intake does not want: %s", r.URL.Path)
	})

	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	intake.windowRepos, intake.cancels = []string{"acme/widgets"}, cancelTestEntries
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	workflows := []string{"deploy.yml", "pr-checks.yml", "ci.yaml", "unrelated.yml"}
	for i, file := range workflows {
		workflowPath := ".github/workflows/" + file
		publishWorkflowEnvelope(t, natsClient, "acme", "widgets", workflowPath, int64(7000+2*i))
		publishWorkflowEnvelope(t, natsClient, "other-org", "other-repo", workflowPath, int64(7001+2*i))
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
		2*len(workflows), info.AckFloor.Stream, lastSeq, info.NumRedelivered)
	for _, table := range []string{"delivery_runs", "delivery_run_jobs", "pull_request_heads", "merge_group_cancel_runs", "merge_window_event_positions", "applied_deliveries"} {
		if stored := count(t, ctx, pool, `select count(*) from `+table); stored != 0 {
			t.Errorf("%s holds %d rows, want 0 (a discarded envelope stores nothing)", table, stored)
		}
	}
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Errorf("minted %d installation tokens, want none: a discarded envelope calls no GitHub", mints)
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
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: repo, Number: number, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatal(err)
			}
			client := intakeTestClient(t)
			intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t),
				events.NewBroker(), NewAttributor())
			intake.windowRepos = arm.repositories
			startIntake(t, intake)
			awaitBoundDurable(t, client)

			ack, err := client.PublishAckWithin(testwait.Context(t), envelope)
			if err != nil || ack.Sequence == 0 || ack.Duplicate {
				t.Fatalf("the fresh stream did not store the review: %+v, %v", ack, err)
			}
			stored, err := client.JS().GetMsg(testnatsstream.NotificationsStream, ack.Sequence)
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
			if err := in.route(ctx, &contracts.Envelope{Payload: payload}); err != nil {
				t.Fatalf("route(%s) with window repositories %v = %v; want no error", payload, repos, err)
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

func TestAMalformedWindowEventReturnsItsSourceWithoutParking(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := &contracts.Envelope{SourceEventID: "delivery-no-review-id", Payload: `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","state":"approved","author":"alice"}`}
	for range 2 {
		if failures := in.route(ctx, envelope); !errors.Is(joined(failures), errWindowMalformed) {
			t.Fatalf("route of a review the window cannot record = %v; want malformed", failures)
		}
	}
	var gaps int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_event_gaps where repo = 'acme/widgets'`).Scan(&gaps); err != nil {
		t.Fatal(err)
	}
	if gaps != 0 {
		t.Fatalf("%d gaps of acme/widgets after routing the malformed review twice, want none", gaps)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-no-review-id"); effects[effectMergeWindow] != 0 {
		t.Fatalf("the malformed review's delivery claimed %v, want no window effect", effects)
	}
}
