package delivery

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// githubCheckRun is one check run of acme/widgets at head as GitHub's listing of a commit's check
// runs answers it: completed with conclusion, or still in progress where conclusion is "".
func githubCheckRun(id int, name, head, conclusion string) map[string]any {
	run := map[string]any{"id": id, "name": name, "head_sha": head, "status": "in_progress", "app": map[string]any{"id": 15368},
		"html_url": "https://github.com/acme/widgets/runs/" + strconv.Itoa(id), "started_at": "2026-03-01T00:00:00Z"}
	if conclusion != "" {
		run["status"], run["conclusion"], run["completed_at"] = "completed", conclusion, "2026-03-01T00:10:00Z"
	}
	return run
}

// headChecks is what a stand-in GitHub answers for one head's checks: its check runs and its
// commit statuses, or status for both listings where that is not 0, and 403 for the statuses
// alone where statusesRefused is set.
type headChecks struct {
	runs            []map[string]any
	statuses        []map[string]any
	status          int
	statusesRefused bool
}

// checksGitHub is a client of a stand-in GitHub that answers the checks of acme/widgets at each
// head of heads, with tokens that read commit statuses, and counts each check-run listing it
// answers.
func checksGitHub(t *testing.T, heads map[string]headChecks) (*githubapp.Client, *atomic.Int32) {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.permissions["checks"], fake.permissions["statuses"] = "read", "read"
	fake.tokenPermissions = map[string]string{"checks": "read", "statuses": "read"}
	var reads atomic.Int32
	for head, answer := range heads {
		refuse := func(w http.ResponseWriter) bool {
			if answer.status == 0 {
				return false
			}
			w.WriteHeader(answer.status)
			_, _ = w.Write([]byte(`{"message":"Service Unavailable"}`))
			return true
		}
		fake.handle("GET /repos/acme/widgets/commits/"+head+"/check-runs", func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			if !refuse(w) {
				mustEncode(t, w, map[string]any{"total_count": len(answer.runs), "check_runs": answer.runs})
			}
		})
		fake.handle("GET /repos/acme/widgets/commits/"+head+"/status", func(w http.ResponseWriter, _ *http.Request) {
			if answer.statusesRefused {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				return
			}
			if !refuse(w) {
				mustEncode(t, w, map[string]any{"statuses": answer.statuses})
			}
		})
	}
	return fake.newTestClient(), &reads
}

// checkRunsGitHub is checksGitHub of one head, head, whose check runs are runs and which has no
// commit status, or whose listings answer status where that is not 0.
func checkRunsGitHub(t *testing.T, head string, status int, runs ...map[string]any) (*githubapp.Client, *atomic.Int32) {
	t.Helper()
	return checksGitHub(t, map[string]headChecks{head: {runs: runs, status: status}})
}

// settledGitHub is checkRunsGitHub of s's head whose check runs are those s names, each completed
// with its conclusion, or in progress where it names none: GitHub's answer to a settlement that is
// true.
func settledGitHub(t *testing.T, s cistore.Summary) *githubapp.Client {
	t.Helper()
	runs := make([]map[string]any, 0, len(s.CheckRuns))
	for _, run := range s.CheckRuns {
		runs = append(runs, githubCheckRun(int(run.ID), run.Name, s.SHA, run.Conclusion))
	}
	client, _ := checkRunsGitHub(t, s.SHA, 0, runs...)
	return client
}

// deliverSettlement hands the merge window a checks settlement of acme/widgets#7, as the intake
// hands it one it took off the bus (Intake.route), with github as the client its read of the head's
// checks goes through, and answers recordWindowFields' error.
func deliverSettlement(t *testing.T, ctx context.Context, pool *store.Pool, github *githubapp.Client, s cistore.Summary) error {
	t.Helper()
	s.Kind, s.Repo, s.Number = "checks", "acme/widgets", "7"
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	_, err = recordWindowFields(ctx, pool, github, []string{"acme/widgets"}, windowTestApprovalCheck, flatPayload(fields))
	return err
}

// A checks settlement on the bus is a hint that a head's checks changed, never their result: any
// session that can put a message on the GitHub lane can put this one there, with a run id above
// every real run's, which the window's order would keep over every later observation of that
// check. The window reads the head's check runs from GitHub and stores GitHub's answer, so a
// settlement GitHub contradicts stores what GitHub says, for one read of the listing.
//
// The control is a window that reduces the settlement's own check runs into the head's checks:
// ci-ok then passed on the forged run 901, which no run of GitHub's could take back.
func TestAForgedSettlementGitHubContradictsStoresGitHubsChecks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	github, reads := checkRunsGitHub(t, "h1", 0, githubCheckRun(900, "ci-ok", "h1", "failure"))

	if err := deliverSettlement(t, ctx, pool, github, windowSettlement("h1", 3, []windowSettledRun{{"ci-ok", 901, "success"}})); err != nil {
		t.Fatalf("deliver the settlement: %v", err)
	}
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h1 failed=[ci-ok] passed=[] running=[] unread=false"; got != want {
		t.Fatalf("after a settlement GitHub contradicts, #7 reads %s, want %s: GitHub's failed run", got, want)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for h1's check runs %d times, want once", got)
	}
}

// A settlement GitHub agrees with stores GitHub's answer whole, over a view an earlier read stored:
// that read found ci-ok's run 900 running, and the settlement's read, which began after it, answers
// the same run completed. The later read is the newer word, so its answer stands.
//
// The control is a write that keeps the stored view over a later answer, as one that discards an
// answer whose read did not begin after the row's last write would where the fence compared
// against the wrong clock: ci-ok then stays running.
func TestATrueSettlementStoresGitHubsAnswer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	if _, err := recordWindowRead(ctx, pool, "acme/widgets", 7, "h1", windowSettlement("h1", 5, []windowSettledRun{{"ci-ok", 900, ""}}), time.Time{}, nil); err != nil {
		t.Fatalf("store an earlier read of h1: %v", err)
	}
	github, reads := checkRunsGitHub(t, "h1", 0, githubCheckRun(900, "ci-ok", "h1", "success"))

	if err := deliverSettlement(t, ctx, pool, github, windowSettlement("h1", 6, []windowSettledRun{{"ci-ok", 900, "success"}})); err != nil {
		t.Fatalf("deliver the settlement: %v", err)
	}
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h1 failed=[] passed=[ci-ok] running=[] unread=false"; got != want {
		t.Fatalf("after a settlement GitHub agrees with, #7 reads %s, want %s", got, want)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for h1's check runs %d times, want once", got)
	}
}

// A read of the head's checks that fails stores nothing of the settlement: the view the head held
// stays as it was and is marked unread, so the window takes the head's checks as unknown until a
// read answers them, and a head with no view gets none. The control is a fallback that reduces the
// settlement when the read fails: ci-ok then passed on the settlement's word alone.
func TestASettlementWhoseReadFailsStoresNothingFromIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	if _, err := recordWindowRead(ctx, pool, "acme/widgets", 7, "h1", windowSettlement("h1", 5, []windowSettledRun{{"ci-ok", 900, ""}}), time.Time{}, nil); err != nil {
		t.Fatalf("store an earlier read of h1: %v", err)
	}
	github, reads := checkRunsGitHub(t, "h1", http.StatusServiceUnavailable)

	if err := deliverSettlement(t, ctx, pool, github, windowSettlement("h1", 6, []windowSettledRun{{"ci-ok", 901, "success"}})); err == nil {
		t.Fatal("a settlement whose read failed answered no error, want the read's failure")
	}
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h1 failed=[] passed=[] running=[ci-ok] unread=true"; got != want {
		t.Fatalf("after a settlement whose read failed, #7 reads %s, want %s: the held view, unread", got, want)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for h1's check runs %d times, want once", got)
	}

	other, _ := checkRunsGitHub(t, "h2", http.StatusServiceUnavailable)
	if err := deliverSettlement(t, ctx, pool, other, windowSettlement("h2", 1, []windowSettledRun{{"ci-ok", 902, "success"}})); err == nil {
		t.Fatal("a settlement of h2 whose read failed answered no error, want the read's failure")
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h2'`).Scan(&rows); err != nil {
		t.Fatalf("count h2's checks rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("h2 has %d checks rows after a settlement whose read failed, want none", rows)
	}
}

// A read whose status listing the token cannot read stores the check runs it read and no status:
// a status an earlier read stored passed is not kept as current, so a check only that status
// passed is not passed now. The control is a read that keeps the stored statuses where it read
// none: legacy then stays passed on an earlier answer.
func TestARefusedStatusListingKeepsNoEarlierStatus(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	earlier := windowSettlement("h1", 1, []windowSettledRun{{"ci-ok", 900, "success"}},
		cistore.StatusRef{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"})
	if _, err := recordWindowRead(ctx, pool, "acme/widgets", 7, "h1", earlier, time.Time{}, nil); err != nil {
		t.Fatalf("store an earlier read of h1: %v", err)
	}
	github, _ := checksGitHub(t, map[string]headChecks{"h1": {runs: []map[string]any{githubCheckRun(900, "ci-ok", "h1", "success")}, statusesRefused: true}})
	if err := deliverSettlement(t, ctx, pool, github, windowSettlement("h1", 2, nil)); err != nil {
		t.Fatalf("deliver the settlement: %v", err)
	}
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h1 failed=[] passed=[ci-ok] running=[] unread=false"; got != want {
		t.Fatalf("after a read whose statuses were refused, #7 reads %s, want %s", got, want)
	}
}

// A pending commit status GitHub lists beside a passed run of the same name holds that name back:
// GitHub's combined status lists each context's newest status, so pending is its current word on
// ci-ok, and the window takes ci-ok as running, not passed. The control is a read that maps
// statuses as the listener's record keeps them, terminal ones alone: ci-ok then passed on its run.
func TestAPendingStatusFromGitHubHoldsItsNameBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	github, _ := checksGitHub(t, map[string]headChecks{"h1": {
		runs:     []map[string]any{githubCheckRun(900, "ci-ok", "h1", "success")},
		statuses: []map[string]any{{"context": "ci-ok", "state": "pending", "created_at": "2026-03-01T00:20:00Z"}},
	}})
	if err := deliverSettlement(t, ctx, pool, github, windowSettlement("h1", 1, nil)); err != nil {
		t.Fatalf("deliver the settlement: %v", err)
	}
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h1 failed=[] passed=[] running=[ci-ok] unread=false"; got != want {
		t.Fatalf("after a read that found ci-ok's status pending, #7 reads %s, want %s", got, want)
	}
}
