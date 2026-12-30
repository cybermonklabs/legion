//go:build testhooks

package legion_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type mergerConflictRig struct {
	boundMergerFixture
	head                         string
	clean, collides, alsoCollide string
	askedMu                      sync.Mutex
	asked                        []conflicts.Request
	answer                       func(w http.ResponseWriter, real http.HandlerFunc)
}

func newMergerConflictRig(t *testing.T) *mergerConflictRig {
	t.Helper()
	r := &mergerConflictRig{boundMergerFixture: newBoundMergerFixture(t)}
	origin := mergewindowtest.NewOrigin(t)
	work, trunk := origin.Clone(t), origin.SHA("main")
	r.head = origin.Commit(t, work, trunk, "The merger's work", map[string]string{"settings.txt": "ours\n"})
	r.collides = origin.Commit(t, work, trunk, "Another change of the file", map[string]string{"settings.txt": "theirs\n"})
	r.alsoCollide = origin.Commit(t, work, r.collides, "An unrelated push", map[string]string{"other.txt": "other\n"})
	r.clean = origin.Commit(t, work, r.alsoCollide, "The same change of the file", map[string]string{"settings.txt": "ours\n"})
	worker := conflicts.NewHandler(t.TempDir(), origin.URL(), 1)
	r.answer = func(w http.ResponseWriter, real http.HandlerFunc) { real(w, nil) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		var asked conflicts.Request
		if err := json.NewDecoder(request.Body).Decode(&asked); err != nil {
			t.Errorf("decode the worker's question: %v", err)
		}
		r.askedMu.Lock()
		r.asked = append(r.asked, asked)
		r.askedMu.Unlock()
		r.answer(w, func(w http.ResponseWriter, _ *http.Request) {
			asked.Repo, asked.Questions = mergewindowtest.Repo, slices.Clone(asked.Questions)
			for i := range asked.Questions {
				asked.Questions[i].Head = strings.Replace(asked.Questions[i].Head, apitest.TaskWorkflowHead, r.head, 1)
			}
			body, err := json.Marshal(asked)
			if err != nil {
				t.Errorf("encode the worker's question: %v", err)
			}
			answered := httptest.NewRecorder()
			worker.ServeHTTP(answered, httptest.NewRequestWithContext(request.Context(), http.MethodPost, request.URL.Path, bytes.NewReader(body)))
			w.WriteHeader(answered.Code)
			fmt.Fprint(w, strings.ReplaceAll(answered.Body.String(), r.head, apitest.TaskWorkflowHead))
		})
	}))
	t.Cleanup(server.Close)
	api.ServerDepsForTest(r.Served).ConflictWorker = conflicts.NewClient(server.URL, server.Client())
	repositoryID, _ := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	r.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_merger","expires_at":%q,"permissions":{"contents":"read","metadata":"read"},
			"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
			time.Now().UTC().Add(time.Hour).Format(time.RFC3339), repositoryID, apitest.SettlementRepo)
	})
	apitest.SeedExec(t, r.Database, "watch the pull request's repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, apitest.SettlementRepo)
	return r
}

func (r *mergerConflictRig) questions() []conflicts.Request {
	r.askedMu.Lock()
	defer r.askedMu.Unlock()
	return slices.Clone(r.asked)
}

func (r *mergerConflictRig) recordTip(t *testing.T, tip string) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "record the tip of the base branch", `
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
		values ($1, 'main', $2, clock_timestamp()) on conflict (repo, base_ref) do update
		set sha = excluded.sha, observed_at = excluded.observed_at`, apitest.SettlementRepo, tip)
}

func (r *mergerConflictRig) storeAnswer(t *testing.T, conflict, base string) {
	t.Helper()
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, r.Database, "store GitHub's answer about the conflict", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
			'conflict', $5::text, 'conflict_read_at', clock_timestamp(), 'review', 'NONE', 'open_review_requests', 0,
			'read_at', clock_timestamp(), 'conflict_pull', jsonb_build_object('repository_id', $6::bigint, 'pull_id', $7::bigint)))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
		apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, base, conflict, repositoryID, pullID)
}

func (r *mergerConflictRig) readOwed(t *testing.T) bool {
	t.Helper()
	var owed bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select exists (select from pull_request_window_facts
		where repo = $1 and number = $2 and github_readiness_invalidated_at is not null)`,
		apitest.SettlementRepo, apitest.SettlementPull).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

// TestAMergersReturnNeedsAConflictThatExistsNow returns a merger's work because of a conflict, while
// GitHub's stored answer says something else than the commits do.
func TestAMergersReturnNeedsAConflictThatExistsNow(t *testing.T) {
	unavailable := func(w http.ResponseWriter, _ http.HandlerFunc) {
		http.Error(w, "the worker is away", http.StatusServiceUnavailable)
	}
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, r *mergerConflictRig)
		returns bool
		tips    func(r *mergerConflictRig) []string
		refusal string
		owes    bool
	}{
		{name: "a push resolved the conflict that GitHub stored", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.storeAnswer(t, "CONFLICTING", r.collides)
			r.recordTip(t, r.clean)
		}, tips: func(r *mergerConflictRig) []string { return []string{r.clean} }, refusal: "without a conflict"},
		{name: "GitHub stored a conflict for a tip that has none", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.storeAnswer(t, "CONFLICTING", r.clean)
			r.recordTip(t, r.clean)
		}, tips: func(r *mergerConflictRig) []string { return []string{r.clean} }, refusal: "without a conflict"},
		{name: "no read of GitHub stored the conflict", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.recordTip(t, r.collides)
		}, tips: func(r *mergerConflictRig) []string { return []string{r.collides} }, returns: true},
		{name: "GitHub still says that it merges", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.storeAnswer(t, "MERGEABLE", r.clean)
			r.recordTip(t, r.collides)
		}, tips: func(r *mergerConflictRig) []string { return []string{r.collides} }, returns: true},
		{name: "a push came while the worker answered and left the conflict", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.recordTip(t, r.collides)
			r.answer = func(w http.ResponseWriter, real http.HandlerFunc) {
				if len(r.questions()) == 1 {
					r.recordTip(t, r.alsoCollide)
				}
				real(w, nil)
			}
		}, tips: func(r *mergerConflictRig) []string { return []string{r.collides, r.alsoCollide} }, returns: true},
		{name: "a push came while the worker answered and resolved the conflict", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.recordTip(t, r.collides)
			r.answer = func(w http.ResponseWriter, real http.HandlerFunc) {
				if len(r.questions()) == 1 {
					r.recordTip(t, r.clean)
				}
				real(w, nil)
			}
		}, tips: func(r *mergerConflictRig) []string { return []string{r.collides, r.clean} }, refusal: "without a conflict"},
		{name: "the worker is away and GitHub stored the conflict for the tip", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.storeAnswer(t, "CONFLICTING", r.collides)
			r.recordTip(t, r.collides)
			r.answer = unavailable
		}, tips: func(r *mergerConflictRig) []string { return []string{r.collides} }, returns: true},
		{name: "the worker is away and GitHub stored the conflict for an older commit", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.storeAnswer(t, "CONFLICTING", r.collides)
			r.recordTip(t, r.alsoCollide)
			r.answer = unavailable
		}, tips: func(r *mergerConflictRig) []string { return []string{r.alsoCollide} }, refusal: "send this report again", owes: true},
		{name: "the worker takes too long", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.recordTip(t, r.collides)
			stop := make(chan struct{})
			t.Cleanup(func() { close(stop) })
			r.answer = func(http.ResponseWriter, http.HandlerFunc) { <-stop }
		}, tips: func(r *mergerConflictRig) []string { return []string{r.collides} }, refusal: "send this report again", owes: true},
		{name: "the repository has no worker", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.recordTip(t, r.collides)
			api.ServerDepsForTest(r.Served).ConflictWorker = nil
		}, refusal: "send this report again", owes: true},
		{name: "another pull request took the name", arrange: func(t *testing.T, r *mergerConflictRig) {
			r.recordTip(t, r.collides)
			apitest.SeedExec(t, r.Database, "replace the pull request", `update pull_request_heads
				set pull_request_id = pull_request_id + 1 where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
		}, refusal: "no required check", owes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMergerConflictRig(t)
			tc.arrange(t, r)
			started := time.Now()
			response := r.Submit(t, r.merger, r.binding, r.mergerWorker, report.Facts{Summary: "The settings collide with the target branch.",
				Commit: apitest.TaskWorkflowHead, Verdict: "fail", FailedTasks: []string{"work"}})
			if took := time.Since(started); took > 10*time.Second {
				t.Errorf("the report took %s", took)
			}
			var tips []string
			for _, asked := range r.questions() {
				if len(asked.Questions) != 1 || asked.Questions[0].Below != "" || asked.Questions[0].Protected != asked.Base ||
					asked.Questions[0].Head != apitest.TaskWorkflowHead || !asked.Deadline.IsZero() {
					t.Errorf("the worker was asked %+v", asked)
				}
				tips = append(tips, asked.Base)
			}
			var want []string
			if tc.tips != nil {
				want = tc.tips(r)
			}
			if !slices.Equal(tips, want) {
				t.Errorf("the worker was asked about the base commits %v, want %v", tips, want)
			}
			if owed := r.readOwed(t); owed != tc.owes {
				t.Errorf("a read of GitHub is owed = %t, want %t", owed, tc.owes)
			}
			after := r.Workflow(t)
			returned := slices.ContainsFunc(after.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == r.work })
			if tc.returns {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the return", response, http.StatusOK))
				if !returned || apitest.TaskAttemptIn(t, after, r.merger).Report == nil || receipt.Status != report.Accepted {
					t.Fatalf("the accepted return %+v left the work with its merger", receipt)
				}
				return
			}
			refused := apitest.DecodeBody[struct {
				Error string `json:"error"`
			}](t, apitest.WantStatus(t, "refuse the return", response, http.StatusConflict))
			if !strings.Contains(refused.Error, tc.refusal) {
				t.Errorf("the refusal says %q, want %q in it", refused.Error, tc.refusal)
			}
			if returned || apitest.TaskAttemptIn(t, after, r.merger).Report != nil {
				t.Fatal("the refused return changed the workflow")
			}
		})
	}
}
