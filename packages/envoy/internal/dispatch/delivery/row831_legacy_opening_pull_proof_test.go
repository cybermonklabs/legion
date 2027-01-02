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
	for _, tc := range []struct {
		name   string
		number int
		claim  bool
	}{
		{name: "direct", number: 8341},
		{name: "merge_bot", number: 8342, claim: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			repository := repo
			head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
			observed := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
			issue := seedHeadIssue(t, ctx, pool, tc.number)
			broker := events.NewBroker()
			actor := model.Actor{Kind: "system", ID: "delivery-test"}
			opening := model.IssueCreated.New(model.Event{IssueKey: &issue}, actor, model.IssueEventPayload{
				Issue: model.Issue{Key: issue},
				OpeningGitHubReference: &model.OpeningGitHubReference{
					Repository: repo, Number: tc.number, Kind: "pull_request",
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
			attributor := NewAttributor()
			if tc.claim {
				attributor = attributor.WithMergeBotClaims([]string{repo})
			}
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), broker, nil, attributor)
			originalRepoID, originalPullID := testRepositoryID(repo), testPullRequestID(repo, tc.number)
			replacementRepoID, replacementPullID := originalRepoID+1, originalPullID+1
			route := func(received time.Time, repositoryID, pullID int64, deleted bool) {
				t.Helper()
				fields := map[string]string{
					"kind": "pr", "action": "opened", "state": "open", "number": fmt.Sprint(tc.number),
					"repo": repo, "head_sha": head, "base_ref": "main", "head_ref": "work", "author": "octocat",
					"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, tc.number), "title": "The work",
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
					Topic:         contracts.GithubSubject("acme", "widgets", fmt.Sprintf("pr.%d", tc.number)),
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
				if err != nil || ref == nil || ref.Kind != "pull_request" || ref.Repository != repo || ref.Number != tc.number || ref.RepositoryID != 0 || ref.PullID != 0 {
					t.Fatalf("read the stored legacy opening at zero IDs: %+v, %v", ref, err)
				}
				current, err := workflowstore.ReadTaskPullHead(ctx, pool, ref.Repository, ref.Number)
				if err != nil || current.Ambiguous || current.Head != head || current.State != wantState ||
					current.EventAt == nil || !current.EventAt.Equal(observed) || current.RepositoryID != repositoryID || current.PullRequestID != pullID {
					t.Fatalf("read the exact %s pull at IDs %d/%d: %+v, %v", wantState, repositoryID, pullID, current, err)
				}
				var checked, direct, claim, window, deleted bool
				err = pool.QueryRow(ctx, `select h.checked_at is not null and h.base_ref = 'main',
					coalesce(h.verified_head_repository = h.repo and h.verified_repository_head_sha = h.head_sha
					         and h.verified_repository_event_at = h.event_at, false),
					exists (select from merge_bot_pull_request_claims c where c.repo = h.repo and c.number = h.number
					        and c.head_sha = h.head_sha and c.updated_at = h.event_at and c.body_issue_key = $3 and c.head_in_repo),
					exists (select from pull_request_window_facts w where w.repo = h.repo and w.number = h.number),
					coalesce(h.verified_head_repository = '' and h.verified_repository_head_sha = h.head_sha
					         and h.verified_repository_event_at = h.event_at
					         and h.verified_repository_pull_repository_id = h.pull_repository_id
					         and h.verified_repository_pull_request_id = h.pull_request_id, false)
					from pull_request_heads h where h.repo = $1 and h.number = $2`,
					ref.Repository, ref.Number, issue).Scan(&checked, &direct, &claim, &window, &deleted)
				open := wantState == "open"
				if err != nil || checked != open || direct != (open && !tc.claim) || claim != tc.claim || window || deleted == open {
					t.Fatalf("fixture premise for %s pull: checked=%t direct=%t claim=%t window=%t deleted=%t err=%v",
						wantState, checked, direct, claim, window, deleted, err)
				}
				return current
			}

			route(observed.Add(time.Second), originalRepoID, originalPullID, false)
			if tc.claim {
				tag, err := pool.Exec(ctx, `update pull_request_heads set verified_head_repository = null,
					verified_repository_head_sha = null, verified_repository_event_at = null
					where repo = $1 and number = $2 and verified_head_repository = repo`, repo, tc.number)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("reproduce a claim without a direct stamp: rows=%d, err=%v", tag.RowsAffected(), err)
				}
			}
			original := read("open", originalRepoID, originalPullID)
			if original.InRepository == nil || !*original.InRepository {
				t.Fatalf("the opening pull has no positive %s repository proof before replacement: %+v", tc.name, original)
			}
			tag, err := pool.Exec(ctx, `update pull_request_heads
				set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at,
				    task_repository_refresh_after = 'infinity'::timestamptz
				where repo = $1 and number = $2`, repo, tc.number, strings.Repeat("c", 40))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store the original pull's base and terminal repository read: rows=%d, err=%v", tag.RowsAffected(), err)
			}
			route(observed.Add(2*time.Second), replacementRepoID, replacementPullID, true)
			replacement := read("merged", replacementRepoID, replacementPullID)
			if replacement.InRepository == nil || *replacement.InRepository {
				t.Fatalf("the signed deletion did not defeat the opening pull's %s repository proof: %+v", tc.name, replacement)
			}
			var unknownBase, noRefusal bool
			err = pool.QueryRow(ctx, `select base_sha is null, task_repository_refresh_after is null
				from pull_request_heads where repo = $1 and number = $2`, repo, tc.number).Scan(&unknownBase, &noRefusal)
			if err != nil || !unknownBase || !noRefusal {
				t.Fatalf("the replacement inherited evidence from the original pull: unknown base=%t, no refusal=%t, err=%v",
					unknownBase, noRefusal, err)
			}
		})
	}
}
