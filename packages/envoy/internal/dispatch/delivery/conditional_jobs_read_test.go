package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// conditionalJobsGitHub answers a deploy workflow whose run listing holds one completed run, and
// that run's jobs listing under a weak ETag of its body: a jobs request whose If-None-Match names
// that ETag is answered 304 with no body, as GitHub answers an unchanged listing. A pass lists its
// window range one created window at a time, and GitHub lists a run only in the window it was
// created in, so the run listing holds the run for one request after each listOnce and is empty
// for the pass's other windows.
type conditionalJobsGitHub struct {
	fake *fakeGitHub

	mu      sync.Mutex
	listing bool
	answers []conditionalJobsAnswer
}

// conditionalJobsAnswer is one jobs request: the If-None-Match it sent, the ETag it was answered
// under, and its status.
type conditionalJobsAnswer struct {
	ifNoneMatch, etag string
	status            int
}

func newConditionalJobsGitHub(t *testing.T, run map[string]any, jobs ...map[string]any) *conditionalJobsGitHub {
	t.Helper()
	g := &conditionalJobsGitHub{fake: newFakeGitHub(t)}
	g.fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		listed := []map[string]any{}
		if g.listing {
			g.listing = false
			listed = append(listed, run)
		}
		g.mu.Unlock()
		mustEncode(t, w, map[string]any{"total_count": len(listed), "workflow_runs": listed})
	})
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	body, err := json.Marshal(map[string]any{"total_count": len(jobs), "jobs": jobs})
	if err != nil {
		t.Fatalf("encode the jobs listing: %v", err)
	}
	digest := sha256.Sum256(body)
	etag := `W/"` + hex.EncodeToString(digest[:8]) + `"`
	g.fake.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		answer := conditionalJobsAnswer{ifNoneMatch: r.Header.Get("If-None-Match"), etag: etag, status: http.StatusOK}
		if answer.ifNoneMatch == etag {
			answer.status = http.StatusNotModified
		}
		g.mu.Lock()
		g.answers = append(g.answers, answer)
		g.mu.Unlock()
		w.Header().Set("ETag", etag)
		w.WriteHeader(answer.status)
		if answer.status == http.StatusOK {
			_, _ = w.Write(body)
		}
	})
	return g
}

// listOnce makes the next run listing request hold the run, as the window it was created in.
func (g *conditionalJobsGitHub) listOnce() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listing = true
}

func (g *conditionalJobsGitHub) jobsAnswers() []conditionalJobsAnswer {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]conditionalJobsAnswer(nil), g.answers...)
}

// The delivery reconcile's jobs read of a run it reads on every pass is conditional: a completed
// run whose jobs listing still holds an unfinished job is read again at the next pass, which
// sends the ETag of the first answer, and GitHub answers 304. The pass stores the jobs the kept
// answer holds, so the stored jobs stay as the first pass left them.
func TestARepeatedJobsReadOfAnUnfinishedRunIsANotModified(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	run := map[string]any{
		"id": 960, "head_sha": "c0ffee960", "html_url": "https://github.com/acme/widgets/actions/runs/960",
		"status": "completed", "conclusion": "success",
		"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:10:00Z",
		"head_commit": map[string]any{"timestamp": "2024-01-01T01:55:00Z"}, "pull_requests": []any{},
	}
	github := newConditionalJobsGitHub(t, run,
		map[string]any{"name": "build", "status": "completed", "started_at": "2024-01-01T02:00:00Z", "completed_at": "2024-01-01T02:05:00Z", "conclusion": "success"},
		map[string]any{"name": "deploy", "status": "in_progress", "started_at": "2024-01-01T02:05:00Z", "completed_at": nil, "conclusion": nil},
	)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())

	github.listOnce()
	reconcile.runOnce(ctx)
	first, err := ListRunJobs(ctx, pool, "acme/widgets", 960)
	if err != nil {
		t.Fatalf("list the jobs the first pass stored: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("the first pass stored %d jobs of run 960, want its 2", len(first))
	}
	github.listOnce()
	reconcile.runOnce(ctx)
	second, err := ListRunJobs(ctx, pool, "acme/widgets", 960)
	if err != nil {
		t.Fatalf("list the jobs the second pass stored: %v", err)
	}

	answers := github.jobsAnswers()
	ok, notModified := 0, 0
	for _, answer := range answers {
		switch answer.status {
		case http.StatusOK:
			ok++
		case http.StatusNotModified:
			notModified++
		}
	}
	t.Logf("GitHub's answers to two jobs reads of an unchanged run: %d 200, %d 304", ok, notModified)
	if len(answers) != 2 {
		t.Fatalf("the two passes read run 960's jobs %d times, want once each: %+v", len(answers), answers)
	}
	if answers[0].ifNoneMatch != "" || answers[0].status != http.StatusOK {
		t.Fatalf("the first jobs read sent If-None-Match %q and was answered %d, want none and 200", answers[0].ifNoneMatch, answers[0].status)
	}
	if answers[1].ifNoneMatch != answers[0].etag || answers[1].status != http.StatusNotModified {
		t.Fatalf("the second jobs read sent If-None-Match %q and was answered %d, want the first answer's ETag %q and 304",
			answers[1].ifNoneMatch, answers[1].status, answers[0].etag)
	}
	if !reflect.DeepEqual(second, first) {
		t.Fatalf("the jobs of run 960 after the second pass are %+v, want them as the first pass stored them, %+v", second, first)
	}
}
