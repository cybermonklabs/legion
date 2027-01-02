package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestLegacyOpeningPullRejectsRepositoryProofFromAReplacedPull(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 8341
	repository := repo
	head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	observed := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	issue := seedHeadIssue(t, ctx, pool, number)
	broker := events.NewBroker()
	actor := model.Actor{Kind: "system", ID: "delivery-test"}
	opening := model.IssueCreated.New(model.Event{IssueKey: &issue}, actor, model.IssueEventPayload{
		Issue: model.Issue{Key: issue},
		OpeningGitHubReference: &model.OpeningGitHubReference{
			Repository: repo, Number: number, Kind: "pull_request",
		},
	})
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := broker.Append(ctx, tx, opening)
		return err
	}); err != nil {
		t.Fatalf("record the legacy opening reference: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), broker, nil, NewAttributor())
	originalRepoID, originalPullID := testRepositoryID(repo), testPullRequestID(repo, number)
	replacementRepoID, replacementPullID := originalRepoID+1, originalPullID+1
	route := func(received time.Time, repositoryID, pullID int64, deleted bool) {
		t.Helper()
		fields := map[string]string{
			"kind": "pr", "action": "opened", "state": "open", "number": fmt.Sprint(number),
			"repo": repo, "head_sha": head, "base_ref": "main", "head_ref": "work", "author": "octocat",
			"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "title": "The work",
			"updated_at":         observed.Format(time.RFC3339Nano),
			"pull_repository_id": fmt.Sprint(repositoryID), "pull_request_id": fmt.Sprint(pullID),
		}
		if deleted {
			fields["action"], fields["state"], fields["merged"] = "closed", "closed", "true"
			fields["merged_at"], fields["merge_commit_sha"] = fields["updated_at"], merge
			fields["head_repo_deleted"] = "true"
		} else {
			fields["head_repo"], fields["body"] = repo, "Dispatch: "+issue
		}
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		_, failures := intake.route(ctx, nil, &contracts.Envelope{
			SourceEventID: uuid.NewString(),
			Topic:         contracts.GithubSubject("acme", "widgets", fmt.Sprintf("pr.%d", number)),
			Payload:       string(body),
			IssuedAt:      received.UnixMilli(),
		})
		if len(failures) != 0 {
			t.Fatalf("record the provider observation at IDs %d/%d: %v", repositoryID, pullID, failures)
		}
	}
	read := func(wantState string, repositoryID, pullID int64) workflowstore.TaskPullHead {
		t.Helper()
		ref, err := workflowstore.ReadOpeningGitHubReference(ctx, pool, issue, &repository)
		if err != nil || ref == nil || ref.Kind != "pull_request" || ref.Repository != repo || ref.Number != number || ref.RepositoryID != 0 || ref.PullID != 0 {
			t.Fatalf("read the stored legacy opening at zero IDs: %+v, %v", ref, err)
		}
		current, err := workflowstore.ReadTaskPullHead(ctx, pool, ref.Repository, ref.Number)
		if err != nil || current.Ambiguous || current.Head != head || current.State != wantState ||
			current.EventAt == nil || !current.EventAt.Equal(observed) || current.RepositoryID != repositoryID || current.PullRequestID != pullID {
			t.Fatalf("read the exact %s pull at IDs %d/%d: %+v, %v", wantState, repositoryID, pullID, current, err)
		}
		var checked, direct, window, deleted bool
		err = pool.QueryRow(ctx, `select h.checked_at is not null and h.base_ref = 'main',
			coalesce(h.verified_head_repository = h.repo and h.verified_repository_head_sha = h.head_sha
			         and h.verified_repository_event_at = h.event_at, false),
			exists (select from pull_request_window_facts w where w.repo = h.repo and w.number = h.number),
			coalesce(h.verified_head_repository = '' and h.verified_repository_head_sha = h.head_sha
			         and h.verified_repository_event_at = h.event_at
			         and h.verified_repository_pull_repository_id = h.pull_repository_id
			         and h.verified_repository_pull_request_id = h.pull_request_id, false)
			from pull_request_heads h where h.repo = $1 and h.number = $2`,
			ref.Repository, ref.Number).Scan(&checked, &direct, &window, &deleted)
		open := wantState == "open"
		if err != nil || checked != open || direct != open || window || deleted == open {
			t.Fatalf("fixture premise for %s pull: checked=%t direct=%t window=%t deleted=%t err=%v",
				wantState, checked, direct, window, deleted, err)
		}
		return current
	}

	route(observed.Add(time.Second), originalRepoID, originalPullID, false)
	original := read("open", originalRepoID, originalPullID)
	if original.InRepository == nil || !*original.InRepository {
		t.Fatalf("the opening pull has no positive repository proof before replacement: %+v", original)
	}
	route(observed.Add(2*time.Second), replacementRepoID, replacementPullID, true)
	replacement := read("merged", replacementRepoID, replacementPullID)
	if replacement.InRepository == nil || *replacement.InRepository {
		t.Fatalf("the signed deletion did not defeat the opening pull's repository proof: %+v", replacement)
	}
}

func TestAPullRequestReadBeforeAnyEventHasItsRepositoryProven(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 8342
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: number, HeadSHA: strings.Repeat("a", 40), HeadRef: "work", BaseRef: "main", State: "open",
		VerifiedHeadRepository: repo, PullRepositoryID: testRepositoryID(repo), PullRequestID: testPullRequestID(repo, number),
	}); err != nil {
		t.Fatalf("write the row as a read of GitHub does: %v", err)
	}
	current, err := workflowstore.ReadTaskPullHead(ctx, pool, repo, number)
	if err != nil || current.EventAt != nil || current.InRepository == nil || !*current.InRepository {
		t.Fatalf("a pull request with no time of an event, read at its present commit = %+v, %v; want its branch proven in the repository", current, err)
	}
}
