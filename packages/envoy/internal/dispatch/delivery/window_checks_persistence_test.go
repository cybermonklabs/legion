package delivery

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestTheWindowReadsVerificationRecordsFromAnOldChecksRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const head = "head-7"
	seedApprovedSeven(t, ctx, pool, head)

	// In the stored row, the winning run is from acme/Widgets. The copies from both
	// physical records are needed to reject a replay of acme/widgets's lower generation.
	const legacy = `{
		"kind":"checks", "repo":"", "number":"", "sha":"",
		"generation":3, "snapshot":"alias",
		"check_runs":[{"name":"Dispatch verification","id":200,"app_id":5341305,"conclusion":"success"}],
		"failed":{"count":0,"checks":[]}, "cancelled":{"count":0,"checks":[]},
		"running":{"count":0,"checks":null}, "passed":{"count":0,"checks":null},
		"queued":{"count":0,"checks":null}, "skipped":{"count":0,"checks":null}, "failing_checks":null,
		"verification_updates":{"200":{"repo":"acme/Widgets","generation":3,"observed_at":"2026-11-22T00:20:00Z","updated_at":20}},
		"verification_records":[
			{"run":{"name":"Dispatch verification","id":200,"app_id":5341305,"conclusion":"success"},
			 "order":{"repo":"acme/Widgets","generation":3,"observed_at":"2026-11-22T00:20:00Z","updated_at":20}},
			{"run":{"name":"Dispatch verification","id":200,"app_id":5341305,"conclusion":"failure"},
			 "order":{"repo":"acme/widgets","generation":2,"observed_at":"2026-11-22T00:10:00Z","updated_at":10}}
		]
	}`
	if _, err := pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks, unread)
		values ('acme/widgets', 7, $1, $2::jsonb, '{}', true)`, head, legacy); err != nil {
		t.Fatal(err)
	}

	const name = "Dispatch verification"
	recordWindowSettlement(t, ctx, pool, cistore.Summary{
		SHA: head, Generation: 1, Snapshot: "older-generation",
		CheckRuns: []cistore.CheckRunRef{{Name: name, ID: 200, AppID: 5341305, Conclusion: "failure"}},
		VerificationUpdates: map[uint64]cistore.VerificationUpdate{
			200: {Repo: "acme/widgets", Generation: 1, ObservedAt: "2026-11-22T00:30:00Z", UpdatedAt: 30},
		},
	})
	facts := windowAppsFacts(t, ctx, pool, head)
	if slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
		t.Fatal("the replay did not mark the old checks row read")
	}
	want := []mergewindow.CheckRun{{Name: name, Conclusion: "success", App: 5341305}}
	if got := facts.CheckRuns; !slices.Equal(got, want) {
		t.Fatalf("the old row lost its verification record's generation fence: got %+v, want %+v", got, want)
	}
}
