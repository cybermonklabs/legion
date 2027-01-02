//go:build testhooks

package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/webhook"
)

func TestAttributedReviewFromOutsideAppStoresAnIssueFact(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const issue = "LEGION-17"
	const repo = "acme/widgets"
	const reviewed = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const current = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const submitted = "2026-09-03T12:03:00Z"
	const bodyText = "Use the returned error.\n\nThe test also needs a real failure."
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo)
		values ('LEGION', 'Legion', 'alice', 'acme/widgets') on conflict do nothing;
		insert into project_repository_ids (project, repo, repository_id) values ('LEGION', 'acme/widgets', 800);
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LEGION-17', 'LEGION', 17, 'An issue', 'todo', '{"kind":"system","id":"test"}', 'review-notice');
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, pull_repository_id, pull_request_id, verified_head_repository,
			event_at, verified_repository_head_sha, verified_repository_event_at,
			verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ('acme/widgets', 7, 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'legion/LEGION-17', 'main', 'open', 'LEGION-17',
			'branch', true, 800, 900, 'acme/widgets', now(), 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', now(), 800, 900)`); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	publisher := &capturedReviewWebhooks{}
	const secret = "test-webhook-secret"
	handler := webhook.GitHubHandler(secret, "", "", publisher, nil, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(true))
	body := func(number int, id int64, author, state string) map[string]any {
		value := windowReviewBody(number, id, author, state, reviewed, current, submitted)
		value["repository"].(map[string]any)["id"] = 800
		value["pull_request"].(map[string]any)["id"] = 900
		value["review"].(map[string]any)["body"] = bodyText
		value["review"].(map[string]any)["node_id"] = "PRR_test_review"
		value["review"].(map[string]any)["user"].(map[string]any)["node_id"] = "U_test_reviewer"
		user := value["review"].(map[string]any)["user"].(map[string]any)
		user["id"], user["type"] = 1700, "User"
		if strings.HasSuffix(author, "[bot]") {
			user["type"] = "Bot"
		}
		return value
	}
	post := func(delivery, key string, value map[string]any, status int) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(raw)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhook/github", bytes.NewReader(raw))
		req.Header.Set("X-GitHub-Event", "pull_request_review")
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("webhook %s returned %d %s, want %d", delivery, response.Code, response.Body, status)
		}
	}
	negative := body(7, 700, "unauthenticated", "approved")
	post("invalid-signature", "wrong-key", negative, http.StatusUnauthorized)
	if len(publisher.reviews) != 0 {
		t.Fatal("a request with the wrong signature reached GitHub publication")
	}
	post("ci-review-701", secret, body(7, 701, "ci-checker[bot]", "changes_requested"), http.StatusOK)
	post("ci-review-701-retry", secret, body(7, 701, "ci-checker[bot]", "changes_requested"), http.StatusOK)
	post("person-review-702", secret, body(7, 702, "octocat", "commented"), http.StatusOK)
	post("role-app-review-709", secret, body(7, 709, "legion-reviewer[bot]", "approved"), http.StatusOK)
	mismatch := body(7, 703, "octocat", "commented")
	mismatch["pull_request"].(map[string]any)["id"] = 999
	post("mismatched-id", secret, mismatch, http.StatusOK)
	early := body(8, 704, "octocat", "commented")
	early["pull_request"].(map[string]any)["id"] = 901
	post("unattributed-pull", secret, early, http.StatusOK)
	edit := body(7, 705, "octocat", "commented")
	edit["action"] = "edited"
	post("edited-review", secret, edit, http.StatusOK)
	if len(publisher.reviews) < 5 {
		t.Fatalf("only %d webhook review envelopes reached publication", len(publisher.reviews))
	}
	post("wrong-subject", secret, body(7, 706, "octocat", "commented"), http.StatusOK)
	wrongSubject := publisher.reviews[len(publisher.reviews)-1]
	publisher.reviews = publisher.reviews[:len(publisher.reviews)-1]
	wrongSubject.Topic = strings.ReplaceAll(wrongSubject.Topic, ".pr.7.", ".pr.8.")
	post("omitted-body", secret, body(7, 707, "octocat", "commented"), http.StatusOK)
	omitted := publisher.reviews[len(publisher.reviews)-1]
	publisher.reviews = publisher.reviews[:len(publisher.reviews)-1]
	omitted.GithubBody = ""
	omitted.GithubBodyOmitted = &contracts.EnvelopeGithubBodyOmitted{
		BodyOmitted: "test body limit", BodyBytes: 512, Event: "pull_request_review", Action: "submitted",
		Delivery: "omitted-body", Repository: repo, Number: "7",
	}
	malformed := publisher.reviews[0]
	malformed.GithubBody = `{"repository":`
	ignored := []contracts.Envelope{wrongSubject, omitted}
	fence, err := duty.AdvanceGeneration(ctx, pool, "test-review-intake")
	if err != nil {
		t.Fatal(err)
	}
	fenced, cancel := duty.WithFence(ctx, fence)
	defer cancel()
	for _, envelope := range append(publisher.reviews, ignored...) {
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		_, incoming, admitted := intakeKey(&nats.Msg{Subject: envelope.Topic, Data: raw}, nil, nil)
		if !admitted {
			continue
		}
		if _, failures := in.route(fenced, nil, incoming); len(failures) != 0 {
			t.Fatalf("review intake %s failed: %+v", envelope.SourceEventID, failures)
		}
	}
	t.Run("review before exact attribution", func(t *testing.T) {
		count := func() int {
			t.Helper()
			var n int
			if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2
				and payload->>'number' = '8'`, issue, wireevents.GitHubReviewSubmittedEvent).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := count(); n != 0 {
			t.Fatalf("a review with no attributed pull wrote %d issue events", n)
		}
		attribute := func(repositoryID, pullID int64, at time.Time) {
			t.Helper()
			pull := PullRequestHead{Repo: repo, Number: 8, HeadSHA: current, HeadRef: "legion/" + issue,
				BaseRef: "main", State: "open", IssueKey: new(issue), AttributionSource: "branch", AttributionComplete: true,
				PullRepositoryID: repositoryID, PullRequestID: pullID, VerifiedHeadRepository: repo, EventAt: &at, CheckedAt: &at}
			if err := UpsertPullRequestHead(fenced, pool, in.events, pull); err != nil {
				t.Fatal(err)
			}
		}
		at := time.Now()
		attribute(800, 999, at)
		if n := count(); n != 0 {
			t.Fatalf("an unrelated pull identity published %d pending reviews", n)
		}
		attribute(800, 901, at.Add(time.Second))
		if n := count(); n != 1 {
			t.Errorf("exact attribution published %d previously acknowledged reviews, want 1", n)
		}
		attribute(800, 901, at.Add(2*time.Second))
		if n := count(); n != 1 {
			t.Errorf("replaying exact attribution left %d review events, want 1", n)
		}
	})
	rows, err := pool.Query(ctx, `select id, seq, created_at, payload, target_project_keys from events
		where issue_key = $1 and type = $2 and payload->>'number' = '7' order by seq`, issue, wireevents.GitHubReviewSubmittedEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		event := model.Event{IssueKey: new(issue), Project: "LEGION", Type: wireevents.GitHubReviewSubmittedEvent}
		var payload json.RawMessage
		var targets []string
		if err := rows.Scan(&event.ID, &event.Seq, &event.CreatedAt, &payload, &targets); err != nil {
			t.Fatal(err)
		}
		var rawFields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &rawFields); err != nil {
			t.Fatal(err)
		}
		if _, hasBody := rawFields["body"]; hasBody || strings.Contains(string(payload), bodyText[:22]) {
			t.Errorf("raw event %d exposes the private body to a publisher that uses the stored payload", event.ID)
		}
		event.Payload, err = model.DecodeEventPayload(event.Type, payload)
		if err != nil {
			t.Fatal(err)
		}
		review, err := model.GitHubReviewSubmitted.Payload(event)
		if err != nil {
			t.Fatal(err)
		}
		want := map[int64][3]string{
			701: {"ci-checker[bot]", "CHANGES_REQUESTED", "ci-review-701"},
			702: {"octocat", "COMMENTED", "person-review-702"},
			709: {"legion-reviewer[bot]", "APPROVED", "role-app-review-709"},
		}
		if got := [3]string{review.Author, review.State, review.DeliveryID}; got != want[review.ReviewID] ||
			review.Repo != repo || review.ReviewedCommit != reviewed || review.WebhookHead != current ||
			review.CurrentHead != "" || review.SubmittedAt.Format(time.RFC3339) != submitted ||
			review.ReviewNodeID != "PRR_test_review" || review.AuthorNodeID != "U_test_reviewer" || len(targets) != 0 {
			t.Fatalf("unexpected stored review %+v, targets %v", review, targets)
		}
		wake, _, err := outbox.Envelope(event, "")
		if err != nil || !strings.Contains(wake.Topic, issue+".issue.github_review_submitted") ||
			strings.Contains(wake.Payload, "Use the returned error") || strings.Contains(wake.PayloadSummary, "Use the returned error") ||
			strings.Contains(wake.Payload, "review_id") {
			t.Fatalf("review wake %s carried %s, err %v", wake.Topic, wake.Payload, err)
		}
		t.Logf("event %d stores metadata for %s review %d by %s and wakes %s", event.ID, review.State, review.ReviewID, review.Author, wake.Topic)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if n != 3 {
		t.Fatalf("the database holds %d attributed issue review facts, want 3", n)
	}
	if _, failures := in.route(ctx, nil, &malformed); len(failures) != 1 || failures[0].part != partReviewNotice {
		t.Fatalf("malformed body returned %+v, want a review-intake failure", failures)
	}
	if _, err := duty.AdvanceGeneration(ctx, pool, "test-review-intake"); err != nil {
		t.Fatal(err)
	}
	post("previous-lease", secret, body(7, 708, "octocat", "commented"), http.StatusOK)
	late := publisher.reviews[len(publisher.reviews)-1]
	if _, failures := in.route(fenced, nil, &late); len(failures) != 1 || !errors.Is(context.Cause(fenced), duty.ErrFenced) {
		t.Fatalf("a review from the former lease was not fenced: %+v, cause %v", failures, context.Cause(fenced))
	}
	var commentedVerdicts int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_reviews where repo = $1 and reviewer = 'octocat'`, repo).Scan(&commentedVerdicts); err != nil || commentedVerdicts != 0 {
		t.Fatalf("the person's COMMENTED review left %d window verdicts, err %v", commentedVerdicts, err)
	}
}

// TestALongOutsideReviewStoresItsCutTextAndTheMark sends a review whose text is as long as GitHub
// lets a review be, longer than the listener keeps on the review's own envelope. The intake still
// stores one fact of it: its private text is the first part the envelope carries, a prefix of the
// review's text, and the fact says that the text is cut, which the read of its issue event returns.
func TestALongOutsideReviewStoresItsCutTextAndTheMark(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const issue = "LEGION-17"
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo)
		values ('LEGION', 'Legion', 'alice', 'acme/widgets') on conflict do nothing;
		insert into project_repository_ids (project, repo, repository_id) values ('LEGION', 'acme/widgets', 800);
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LEGION-17', 'LEGION', 17, 'An issue', 'todo', '{"kind":"system","id":"test"}', 'long-review');
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, pull_repository_id, pull_request_id, verified_head_repository,
			event_at, verified_repository_head_sha, verified_repository_event_at,
			verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ('acme/widgets', 7, 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'legion/LEGION-17', 'main', 'open', 'LEGION-17',
			'branch', true, 800, 900, 'acme/widgets', now(), 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', now(), 800, 900)`); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	publisher := &capturedReviewWebhooks{}
	const secret = "test-webhook-secret"
	handler := webhook.GitHubHandler(secret, "", "", publisher, nil, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(true))
	const gitHubMaxReviewRunes = 65536
	text := strings.Repeat("Use the returned error in each caller. ", gitHubMaxReviewRunes/39+1)[:gitHubMaxReviewRunes]
	value := windowReviewBody(7, 801, "octocat", "commented", head, head, "2026-09-03T12:03:00Z")
	value["repository"].(map[string]any)["id"] = 800
	value["pull_request"].(map[string]any)["id"] = 900
	value["pull_request"].(map[string]any)["updated_at"] = "2026-09-03T12:02:00Z"
	value["review"].(map[string]any)["node_id"] = "PRR_long_review"
	value["review"].(map[string]any)["user"] = map[string]any{"login": "octocat", "id": 583231, "node_id": "MDQ6VXNlcjU4MzIzMQ==", "type": "User"}
	value["review"].(map[string]any)["body"] = text
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhook/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", "pull_request_review")
	req.Header.Set("X-GitHub-Delivery", "long-review-801")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK || len(publisher.reviews) != 1 {
		t.Fatalf("the long review's webhook returned %d and published %d review envelopes, want 200 and one", response.Code, len(publisher.reviews))
	}
	fence, err := duty.AdvanceGeneration(ctx, pool, "test-long-review-intake")
	if err != nil {
		t.Fatal(err)
	}
	fenced, cancel := duty.WithFence(ctx, fence)
	defer cancel()
	envelope, err := json.Marshal(publisher.reviews[0])
	if err != nil {
		t.Fatal(err)
	}
	_, incoming, admitted := intakeKey(&nats.Msg{Subject: publisher.reviews[0].Topic, Data: envelope}, nil, nil)
	if !admitted {
		t.Fatalf("the intake does not take the review's envelope on %s", publisher.reviews[0].Topic)
	}
	if _, failures := in.route(fenced, nil, incoming); len(failures) != 0 {
		t.Fatalf("the long review's intake failed: %+v", failures)
	}
	var stored wireevents.GitHubReviewSubmitted
	if err := pool.QueryRow(ctx, `select review from github_review_intake where review_id = 801`).Scan(&stored); err != nil {
		t.Fatalf("read the long review's intake row: %v", err)
	}
	if !stored.BodyTruncated || stored.Body == "" || len(stored.Body) >= len(text) || !strings.HasPrefix(text, stored.Body) {
		t.Fatalf("the intake stored %d of the review's %d bytes of text, cut %t; want a first part of it, marked cut",
			len(stored.Body), len(text), stored.BodyTruncated)
	}
	rows, err := pool.Query(ctx, `select id, seq, created_at, actor, payload from events where issue_key = $1 and type = $2`,
		issue, wireevents.GitHubReviewSubmittedEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var facts []model.Event
	var payloads []json.RawMessage
	for rows.Next() {
		event := model.Event{IssueKey: new(issue), Project: "LEGION", Type: wireevents.GitHubReviewSubmittedEvent}
		var payload json.RawMessage
		if err := rows.Scan(&event.ID, &event.Seq, &event.CreatedAt, &event.Actor, &payload); err != nil {
			t.Fatal(err)
		}
		if event.Payload, err = model.DecodeEventPayload(event.Type, payload); err != nil {
			t.Fatal(err)
		}
		facts, payloads = append(facts, event), append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("the long review stored %d issue facts, want one", len(facts))
	}
	payloadcases.Require(t, "../model/testdata/event_payloads/issue.github_review_submitted-writer-cut.json", payloads[0], nil)
	read, err := ReadIssueReview(ctx, pool, issue, facts[0])
	if err != nil {
		t.Fatal(err)
	}
	review, err := model.GitHubReviewSubmitted.Payload(read)
	if err != nil {
		t.Fatal(err)
	}
	if review.ReviewID != 801 || review.Body != stored.Body || !review.BodyTruncated || !review.ScopedRead {
		t.Fatalf("the read of the long review's fact gives review %d with %d bytes of text, cut %t, scoped %t; want review 801 with the stored first part, marked cut",
			review.ReviewID, len(review.Body), review.BodyTruncated, review.ScopedRead)
	}
}

type capturedReviewWebhooks struct{ reviews []contracts.Envelope }

func (p *capturedReviewWebhooks) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	if strings.HasSuffix(item.Topic, ".review") {
		p.reviews = append(p.reviews, item)
	}
	published(item.Topic, false, false)
	return nil
}

func (*capturedReviewWebhooks) MaxPayload(context.Context) (int64, bool) {
	return 1 << 20, true
}
