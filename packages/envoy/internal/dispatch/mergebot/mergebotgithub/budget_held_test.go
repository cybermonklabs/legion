package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// spentAfter is a caller budget that holds every call once spent is set.
type spentAfter struct{ spent *atomic.Bool }

func (b spentAfter) Take(_ context.Context, _ string, write bool) (bool, error) {
	return write || !b.spent.Load(), nil
}

// A cancelled job's annotation read that the bot's GitHub budget held is no evidence: the run's
// jobs are unread, and the job is not read as an outside cancellation.
func TestABudgetHeldAnnotationReadLeavesTheJobsUnread(t *testing.T) {
	t.Parallel()
	var spent atomic.Bool
	reads, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
			started := time.Unix(1, 0).UTC()
			job := map[string]any{"name": "lint", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed",
				"conclusion": "cancelled", "started_at": started, "completed_at": started.Add(45 * time.Minute)}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{job}})
			spent.Store(true)
		default:
			t.Errorf("a read the budget should have held reached GitHub: %s", r.URL)
			http.NotFound(w, r)
		}
	})
	githubapp.WithCallerBudget(mergebot.GitHubCaller, spentAfter{&spent})(client)
	jobs, err := reads.ForStaging(nil).RunJobs(t.Context(), repo, 100)
	var held *githubapp.CallerBudgetError
	if !errors.As(err, &held) {
		t.Fatalf("a held annotation read answered jobs %+v, %v; want the budget's hold", jobs, err)
	}
}
