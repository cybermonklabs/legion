package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/webhook"
)

type row831WebhookPublisher struct {
	published []contracts.Envelope
}

func (p *row831WebhookPublisher) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	p.published = append(p.published, item)
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

func (*row831WebhookPublisher) MaxPayload(context.Context) (int64, bool) { return 1 << 20, true }

func row831SignedPullEnvelope(t *testing.T, raw []byte, projected bool) contracts.Envelope {
	t.Helper()
	const signingSecret = "signed-window-observer-fixture"
	publisher := new(row831WebhookPublisher)
	handler := webhook.GitHubHandler(signingSecret, "@legion", "", publisher, nil,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(projected))
	send := func(secret string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(raw))
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-GitHub-Delivery", uuid.NewString())
		digest := hmac.New(sha256.New, []byte(secret))
		_, _ = digest.Write(raw)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(digest.Sum(nil)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if denied := send("different-window-observer-fixture"); denied.Code < 400 || len(publisher.published) != 0 {
		t.Fatalf("the incorrectly signed input wrote a delivery: status=%d envelopes=%d", denied.Code, len(publisher.published))
	}
	wantCount := 1
	if projected {
		wantCount = 2
	}
	if accepted := send(signingSecret); accepted.Code != http.StatusOK || len(publisher.published) != wantCount {
		t.Fatalf("the signed webhook did not publish its real envelope: status=%d body=%s envelopes=%d",
			accepted.Code, accepted.Body.String(), len(publisher.published))
	}
	return publisher.published[0]
}

func TestABodyBearingWindowEventOrdersTheExactRepositoryObservation(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		positiveBeforeDeletion bool
	}{
		{name: "GraphQL positive before projected deletion", positiveBeforeDeletion: true},
		{name: "projected deletion before older flat positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			const repo, number = "acme/widgets", 7
			head, merge := strings.Repeat("d", 40), strings.Repeat("e", 40)
			providerAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			repoID, pullID := testRepositoryID(repo), testPullRequestID(repo, number)
			if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
				Repo: repo, Number: number, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
				PullRepositoryID: repoID, PullRequestID: pullID, EventAt: &providerAt, CheckedAt: &providerAt,
				AttributionComplete: true, AttributionSource: string(sourceNone),
			}); err != nil {
				t.Fatal(err)
			}
			if tc.positiveBeforeDeletion {
				pull := windowTestPull(number, "main")
				pull["fullDatabaseId"], pull["repository"] = pullID, map[string]any{"fullDatabaseId": repoID}
				pull["updatedAt"], pull["isCrossRepository"], pull["headRefOid"] = providerAt, false, head
				fake.mu.Lock()
				fake.pulls = []map[string]any{pull}
				fake.mu.Unlock()
				if err := r.Pass(ctx); err != nil {
					t.Fatalf("store the earlier GraphQL answer: %v", err)
				}
				before, err := workflowstore.ReadTaskPullHead(ctx, r.pool, repo, number)
				if err != nil || before.Head != head || before.InRepository == nil || !*before.InRepository {
					t.Fatalf("fixture premise: exact prior GraphQL own proof: %+v, %v", before, err)
				}
			} else if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts
				(repo, number, head_sha, event_at, cross_repository) values ($1,$2,$3,$4,false)`, repo, number, head, providerAt); err != nil {
				t.Fatal(err)
			}
			intake := newIntake(tuningFor(t), nil, r.pool, deliveryTestLeases(t, r.pool), fake.app.newTestClient(), events.NewBroker(), nil, NewAttributor())
			intake.windowRepos = []string{repo}
			repository := map[string]any{"id": repoID, "full_name": repo, "name": "widgets", "owner": map[string]any{"login": "acme"}}
			envelope := func(received time.Time, deleted, projected bool) contracts.Envelope {
				t.Helper()
				var sourceRepo any = repository
				if deleted {
					sourceRepo = nil
				}
				body := map[string]any{"action": "closed", "number": number, "repository": repository,
					"sender": map[string]any{"login": "octocat"}, "pull_request": map[string]any{
						"id": pullID, "number": number, "state": "closed", "merged": true, "merge_commit_sha": merge,
						"updated_at": providerAt, "merged_at": providerAt, "title": "The work", "user": map[string]any{"login": "octocat"},
						"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
						"head":     map[string]any{"ref": "branch-7", "sha": head, "repo": sourceRepo},
						"base":     map[string]any{"ref": "main", "repo": repository},
					}}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				item := row831SignedPullEnvelope(t, raw, projected)
				if item.Topic != contracts.GithubSubject("acme", "widgets", "pr.7") {
					t.Fatalf("fixture premise: signed ingress returned the ordinary close: %s", item.Topic)
				}
				item.IssuedAt = received.UnixMilli()
				var fields map[string]string
				if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil || envelopePullIdentity(fields) != (pullIdentity{repositoryID: repoID, pullID: pullID}) ||
					fields["action"] != "closed" || (fields["head_repo_deleted"] == "true") != deleted || (item.GithubBody != "") != projected {
					t.Fatalf("fixture premise: exact normalized identity, body and deletion bit: %+v, %v", fields, err)
				}
				return item
			}
			received := time.Now().UTC().Add(time.Second)
			deleted := envelope(received, true, true)
			if _, err := intake.route(ctx, nil, &deleted); err != nil {
				t.Fatalf("route the ordinary body-bearing deletion: %v", err)
			}
			if !tc.positiveBeforeDeletion {
				earlier := envelope(received.Add(-time.Second), false, false)
				var rawFields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(earlier.Payload), &rawFields); err != nil {
					t.Fatal(err)
				}
				if err := intake.applyWindow(withReceivedAt(ctx, envelopeReceivedAt(&earlier)), &earlier, flatPayload(rawFields), rawFields); err != nil {
					t.Fatalf("finish the earlier flat window operation: %v", err)
				}
			}
			current, err := workflowstore.ReadTaskPullHead(ctx, r.pool, repo, number)
			if err != nil || current.State != "merged" || current.Head != head || current.EventAt == nil || !current.EventAt.Equal(providerAt) ||
				current.RepositoryID != repoID || current.PullRequestID != pullID {
				t.Fatalf("fixture premise: exact normalized merged head: %+v, %v", current, err)
			}
			if current.InRepository != nil {
				t.Fatalf("the body-bearing deletion retained or revived older repository proof: %t", *current.InRepository)
			}
			var queueClassKept bool
			if err := r.pool.QueryRow(ctx, `select cross_repository is false from pull_request_window_facts where repo=$1 and number=$2`, repo, number).
				Scan(&queueClassKept); err != nil || !queueClassKept {
				t.Fatalf("the queue's repository class was lost: kept=%t err=%v", queueClassKept, err)
			}
		})
	}
}
