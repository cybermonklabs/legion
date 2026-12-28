package githubfacts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const headSHA = "0123456789abcdef0123456789abcdef01234567"

const (
	gitHubPull      = `{"state":"open","title":"From GitHub"}`
	gitHubCheckRuns = `{"check_runs":[{"id":1,"name":"from-github","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":2}}]}`
)

// gitHub is GitHub as the proxy reads it: the App installed on every repository, and every read
// the proxy forwards recorded.
type gitHub struct {
	mu    sync.Mutex
	reads []string
}

func (g *gitHub) seen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.reads...)
}

func newGitHub(t *testing.T) (*githubapp.Client, *gitHub) {
	t.Helper()
	fake := &gitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 11, "app_slug": "envoy",
			"permissions": map[string]string{"pull_requests": "read", "checks": "read", "actions": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_installation_11", "expires_at": time.Now().Add(time.Hour), "permissions": asked.Permissions})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.reads = append(fake.reads, r.Method+" "+r.URL.RequestURI())
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			fmt.Fprint(w, gitHubCheckRuns)
			return
		}
		fmt.Fprint(w, gitHubPull)
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.facts", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	return client, fake
}

// poll is a dashboard's read of path through the GitHub proxy, as the server mounts it.
func poll(t *testing.T, client *githubapp.Client, pool *store.Pool, path string) string {
	t.Helper()
	response := httptest.NewRecorder()
	githubapi.ProxyREST(response, httptest.NewRequest(http.MethodGet, githubapi.Prefix+path, nil), client, githubfacts.Store{DB: pool},
		func(context.Context, string) (refs.RepositoryUse, error) { return refs.RepositoryUse{}, nil },
		func(context.Context, string, api.RepositoryItem) (api.RepositoryItemUse, error) {
			return api.RepositoryItemUse{}, nil
		})
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d body %s, want 200", path, response.Code, response.Body.String())
	}
	return strings.TrimSuffix(response.Body.String(), "\n")
}

func wantAnswer(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s answered %s, want %s", what, got, want)
	}
}

func wantGitHubReads(t *testing.T, fake *gitHub, want int, why string) {
	t.Helper()
	if seen := fake.seen(); len(seen) != want {
		t.Fatalf("the proxy read GitHub %d times (%q), want %d: %s", len(seen), seen, want, why)
	}
}

// storeHead writes acme/web#number's head row as the delivery intake writes it from a pull_request
// event whose attribution read every source (Intake.recordPullRequestHead).
func storeHead(t *testing.T, pool *store.Pool, number int, sha, state, title string, at time.Time) {
	t.Helper()
	checked := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), pool, nil, delivery.PullRequestHead{
		Repo: "acme/web", Number: number, HeadSHA: sha, HeadRef: "feature", BaseRef: "main", State: state,
		AttributionSource: "none", AttributionComplete: true, Title: title,
		URL: fmt.Sprintf("https://github.com/acme/web/pull/%d", number), EventAt: &at, CheckedAt: &checked, FromEvent: true,
	}); err != nil {
		t.Fatalf("store the head of acme/web#%d: %v", number, err)
	}
}

func pullAnswer(sha string, merged bool, state, title string) string {
	return fmt.Sprintf(`{"head":{"sha":%q},"merged":%t,"state":%q,"title":%q}`, sha, merged, state, title)
}

func TestAPollOfAPullRequestWhoseEventsAreStoredMakesNoGitHubCall(t *testing.T) {
	database := storetest.Open(t)
	client, fake := newGitHub(t)
	at := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	storeHead(t, database.Pool, 701, headSHA, "open", "Ship it", at)
	storeHead(t, database.Pool, 702, headSHA, "closed", "Dropped", at)
	storeHead(t, database.Pool, 703, headSHA, "merged", "Landed", at)
	for range 3 {
		wantAnswer(t, "the open pull request", poll(t, client, database.Pool, "repos/Acme/Web/pulls/701"), pullAnswer(headSHA, false, "open", "Ship it"))
		wantAnswer(t, "the closed pull request", poll(t, client, database.Pool, "repos/acme/web/pulls/702"), pullAnswer(headSHA, false, "closed", "Dropped"))
		wantAnswer(t, "the merged pull request", poll(t, client, database.Pool, "repos/acme/web/pulls/703"), pullAnswer(headSHA, true, "closed", "Landed"))
	}
	wantGitHubReads(t, fake, 0, "the store holds every answer")
}

func TestAPullRequestEventChangesTheNextPollsAnswer(t *testing.T) {
	database := storetest.Open(t)
	client, fake := newGitHub(t)
	at := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	const pushed = "89abcdef0123456789abcdef0123456789abcdef"
	storeHead(t, database.Pool, 704, headSHA, "open", "Ship it", at)
	wantAnswer(t, "the first poll", poll(t, client, database.Pool, "repos/acme/web/pulls/704"), pullAnswer(headSHA, false, "open", "Ship it"))
	storeHead(t, database.Pool, 704, pushed, "open", "Ship it now", at.Add(time.Minute))
	wantAnswer(t, "the poll after a push", poll(t, client, database.Pool, "repos/acme/web/pulls/704"), pullAnswer(pushed, false, "open", "Ship it now"))
	storeHead(t, database.Pool, 704, pushed, "merged", "Ship it now", at.Add(2*time.Minute))
	wantAnswer(t, "the poll after the merge", poll(t, client, database.Pool, "repos/acme/web/pulls/704"), pullAnswer(pushed, true, "closed", "Ship it now"))
	wantGitHubReads(t, fake, 0, "each event's write is the next poll's answer")
}

// A pull request with no head row, a row no complete write stamped, or a row a release before
// facts_at stamped (read time set, facts_at null) is no answer: the proxy reads it from GitHub, once.
func TestAPullRequestTheStoreCannotStandBehindIsReadFromGitHub(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state, title)
		values ('acme/web', 706, $1, 'open', 'Unread')`, headSHA); err != nil {
		t.Fatalf("store an unread head: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state, title, event_at, checked_at)
		values ('acme/web', 711, $1, 'open', 'Stamped by the release before', now(), now())`, headSHA); err != nil {
		t.Fatalf("store a head as the release before stamps one: %v", err)
	}
	for _, number := range []int{705, 706, 711} {
		if _, ok, err := (githubfacts.Store{DB: database.Pool}).PullRequest(t.Context(), "acme/web", number); err != nil || ok {
			t.Fatalf("PullRequest(acme/web#%d) = %t, %v; want no answer", number, ok, err)
		}
		client, fake := newGitHub(t)
		wantAnswer(t, fmt.Sprintf("pull request %d", number), poll(t, client, database.Pool, fmt.Sprintf("repos/acme/web/pulls/%d", number)), gitHubPull)
		wantGitHubReads(t, fake, 1, "the store holds no answer it stands behind")
	}
}

// ciRecordRuns is a whole head of acme/web at headSHA: two runs of a GitHub Actions suite and one
// of another App's.
func ciRecordRuns() []cieventstest.Run {
	return []cieventstest.Run{
		{Repo: "acme/web", SHA: headSHA, Name: "build", ID: 3, SuiteID: 6, Conclusion: "success"},
		{Repo: "acme/web", SHA: headSHA, Name: "lint", ID: 4, SuiteID: 6, Conclusion: "failure"},
		{Repo: "acme/web", SHA: headSHA, Name: "scan", ID: 9, SuiteID: 8, AppID: 42, Conclusion: "neutral"},
	}
}

const (
	checksPath = "repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1"
	runsPath   = "repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=1"
	buildRun   = `{"id":3,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}}`
	lintRun    = `{"id":4,"name":"lint","status":"completed","conclusion":"failure","app":{"id":15368},"check_suite":{"id":6}}`
	scanRun    = `{"id":9,"name":"scan","status":"completed","conclusion":"neutral","app":{"id":42},"check_suite":{"id":8}}`
	ciWorkflow = `{"check_suite_id":6,"event":"pull_request","path":".github/workflows/ci.yaml"}`
)

func TestAPollOfAHeadWholeInTheCIRecordMakesNoGitHubCall(t *testing.T) {
	database := storetest.Open(t)
	cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
	cieventstest.ServeForTest(t, database.Pool)
	client, fake := newGitHub(t)
	for range 3 {
		wantAnswer(t, "the check runs", poll(t, client, database.Pool, checksPath), `{"check_runs":[`+buildRun+`,`+lintRun+`,`+scanRun+`]}`)
		wantAnswer(t, "the workflow runs", poll(t, client, database.Pool, runsPath), `{"total_count":1,"workflow_runs":[`+ciWorkflow+`]}`)
	}
	wantAnswer(t, "the second page of check runs", poll(t, client, database.Pool, "repos/acme/web/commits/"+headSHA+"/check-runs?per_page=2&page=2"), `{"check_runs":[`+scanRun+`]}`)
	wantGitHubReads(t, fake, 0, "the CI record holds the head whole")
}

func TestACIEventChangesTheNextPollsAnswer(t *testing.T) {
	database := storetest.Open(t)
	writer := cieventstest.New(t, database.Pool)
	writer.Head(ciRecordRuns()...)
	cieventstest.ServeForTest(t, database.Pool)
	client, fake := newGitHub(t)
	wantAnswer(t, "the first poll", poll(t, client, database.Pool, checksPath), `{"check_runs":[`+buildRun+`,`+lintRun+`,`+scanRun+`]}`)

	// A re-run of lint in a suite of its own, delivered whole.
	writer.Head(cieventstest.Run{Repo: "acme/web", SHA: headSHA, Name: "lint", ID: 11, SuiteID: 12, Conclusion: "success"})
	rerun := `{"id":11,"name":"lint","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":12}}`
	wantAnswer(t, "the check runs after the re-run", poll(t, client, database.Pool, checksPath), `{"check_runs":[`+buildRun+`,`+lintRun+`,`+scanRun+`,`+rerun+`]}`)
	wantAnswer(t, "the workflow runs after the re-run", poll(t, client, database.Pool, runsPath),
		`{"total_count":2,"workflow_runs":[`+ciWorkflow+`,{"check_suite_id":12,"event":"pull_request","path":".github/workflows/ci.yaml"}]}`)
	wantGitHubReads(t, fake, 0, "each delivery's write is the next poll's answer")

	// A run that starts in a suite the record does not hold leaves the head short of whole: the next
	// poll reads GitHub instead of answering what the record held before.
	writer.Runs(cieventstest.Run{Repo: "acme/web", SHA: headSHA, Name: "deploy", ID: 20, SuiteID: 21, Status: "in_progress"})
	wantAnswer(t, "the poll after the head left whole", poll(t, client, database.Pool, checksPath), gitHubCheckRuns)
	wantGitHubReads(t, fake, 1, "a head short of whole is no answer")
}

func TestTheCIRecordAnswersNoPollBeforeTheOperatorServesIt(t *testing.T) {
	database := storetest.Open(t)
	cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
	if _, ok, err := (githubfacts.Store{DB: database.Pool}).Head(t.Context(), "acme/web", headSHA); err != nil || ok {
		t.Fatalf("Head before ci-lane serve = %t, %v; want no answer", ok, err)
	}
	client, fake := newGitHub(t)
	wantAnswer(t, "the check runs", poll(t, client, database.Pool, checksPath), gitHubCheckRuns)
	wantGitHubReads(t, fake, 1, "Dispatch's CI readers still read GitHub")
}

func TestAnAbbreviatedCommitIsNoAnswerOfTheCIRecord(t *testing.T) {
	database := storetest.Open(t)
	cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
	cieventstest.ServeForTest(t, database.Pool)
	if _, ok, err := (githubfacts.Store{DB: database.Pool}).Head(t.Context(), "acme/web", headSHA[:12]); err != nil || ok {
		t.Fatalf("Head(%s) = %t, %v; want no answer: the record keys a head by its full SHA", headSHA[:12], ok, err)
	}
	client, fake := newGitHub(t)
	wantAnswer(t, "the check runs", poll(t, client, database.Pool, "repos/acme/web/commits/"+headSHA[:12]+"/check-runs"), gitHubCheckRuns)
	wantGitHubReads(t, fake, 1, "an abbreviated commit is no answer")
}

// A read that brought no facts (the repository unreadable, the pull request gone) stamps the row
// refused, and a refused row is no answer until a write that carries the facts stamps it again.
func TestAPullRequestStampedByARefusedReadIsNoAnswer(t *testing.T) {
	database := storetest.Open(t)
	at := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	storeHead(t, database.Pool, 709, headSHA, "open", "Ship it", at)
	store := githubfacts.Store{DB: database.Pool}
	if _, ok, err := store.PullRequest(t.Context(), "acme/web", 709); err != nil || !ok {
		t.Fatalf("PullRequest before the refusal = %t, %v; want the stored head", ok, err)
	}
	refused := time.Now()
	if err := delivery.MarkPullRequestHeadChecked(t.Context(), database.Pool, "acme/web", 709, refused); err != nil {
		t.Fatalf("stamp the refused read: %v", err)
	}
	if _, ok, err := store.PullRequest(t.Context(), "acme/web", 709); err != nil || ok {
		t.Fatalf("PullRequest after the refusal = %t, %v; want no answer", ok, err)
	}
	// A delayed copy of the event the row holds, of its own second and head and state, keeps the
	// row's read time (delivery.UpsertPullRequestHead), so it proves no facts past the refusal,
	// whether it carries no read time of its own or one equal to the refusal's.
	for _, copied := range []*time.Time{nil, &refused} {
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
			Repo: "acme/web", Number: 709, HeadSHA: headSHA, HeadRef: "feature", BaseRef: "main", State: "open",
			AttributionSource: "none", AttributionComplete: copied != nil, Title: "Ship it",
			URL: "https://github.com/acme/web/pull/709", EventAt: &at, CheckedAt: copied, FromEvent: true,
		}); err != nil {
			t.Fatalf("store the delayed copy read at %v: %v", copied, err)
		}
		if _, ok, err := store.PullRequest(t.Context(), "acme/web", 709); err != nil || ok {
			t.Fatalf("PullRequest after the refusal and a delayed copy of one second read at %v = %t, %v; want no answer", copied, ok, err)
		}
	}
	client, fake := newGitHub(t)
	wantAnswer(t, "the refused pull request", poll(t, client, database.Pool, "repos/acme/web/pulls/709"), gitHubPull)
	wantGitHubReads(t, fake, 1, "a refused row is no answer")
	storeHead(t, database.Pool, 709, headSHA, "closed", "Ship it", at.Add(time.Minute))
	if pull, ok, err := store.PullRequest(t.Context(), "acme/web", 709); err != nil || !ok || pull.State != "closed" {
		t.Fatalf("PullRequest after the next event = %+v, %t, %v; want the event's closed head", pull, ok, err)
	}
}

// A suite re-run past attempt 1 lists only its newest attempt's runs, as GitHub lists a commit's
// check runs by default (filter=latest): an earlier attempt's cancelled run, of a name the re-run
// does not repeat, would otherwise read as the head's failure.
func TestARerunSuiteListsOnlyItsNewestAttemptsRuns(t *testing.T) {
	database := storetest.Open(t)
	writer := cieventstest.New(t, database.Pool)
	writer.Runs(
		cieventstest.Run{Repo: "acme/web", SHA: headSHA, Name: "build", ID: 3, SuiteID: 6, Conclusion: "failure"},
		cieventstest.Run{Repo: "acme/web", SHA: headSHA, Name: "flaky", ID: 4, SuiteID: 6, Conclusion: "cancelled"},
		cieventstest.Run{Repo: "acme/web", SHA: headSHA, Name: "build", ID: 5, SuiteID: 6, Conclusion: "success"},
	)
	writer.Place("acme/web", headSHA, 7, 1, 3, 4)
	writer.Place("acme/web", headSHA, 7, 2, 5)
	writer.Suite(cieventstest.Suite{Repo: "acme/web", SHA: headSHA, ID: 6, Count: 1, Attempt: 2})
	cieventstest.ServeForTest(t, database.Pool)
	client, fake := newGitHub(t)
	wantAnswer(t, "the re-run head's check runs", poll(t, client, database.Pool, checksPath),
		`{"check_runs":[{"id":5,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}}]}`)
	wantAnswer(t, "the re-run head's workflow runs", poll(t, client, database.Pool, runsPath), `{"total_count":1,"workflow_runs":[`+ciWorkflow+`]}`)
	wantGitHubReads(t, fake, 0, "the CI record holds the re-run head whole")
}

func TestAStoredCheckPollKeepsCompleteIntegrityUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change string
		stored       bool
	}{
		{"whole", "", true},
		{"uncovered status only", `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
			values ('acme/web', 1, '` + headSHA + `', 'status', 0, 'a status nobody needs', 0, 'status-debt', 99, 1, now())`, true},
		{"uncovered check", `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
			values ('acme/web', 1, '` + headSHA + `', 'check_run', 3, 'protected gap context', 0, 'check-debt', 99, 1, now())`, false},
		{"a status-only lane hold", `insert into ci_lane_head_holds
			(generation, repo, head_sha, held_at, cause_kind, cause_delivery)
			values (1, 'acme/web', '` + headSHA + `', now(), 'status', 'held-status')`, true},
		{"a check lane hold", `insert into ci_lane_head_holds
			(generation, repo, head_sha, held_at, cause_kind, cause_delivery)
			values (1, 'acme/web', '` + headSHA + `', now(), 'check_run', 'held-check')`, false},
		{"a repair that gave up", `update ci_check_runs set status = 'in_progress', conclusion = '',
			last_delivery_at = now() - interval '3 days', first_delivery_at = now() - interval '3 days',
			first_stored_at = now() - interval '3 days', read_at = now(), read_status = 200 where check_run_id = 3;
			update ci_check_suites set last_delivery_at = now() - interval '2 days', first_stored_at = now() - interval '2 days',
				ok_read_at = null where check_suite_id = 6;
			update ci_workflow_runs set last_delivery_at = now() - interval '2 days', first_stored_at = now() - interval '2 days',
				ok_read_at = null where check_suite_id = 6`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
			cieventstest.ServeForTest(t, database.Pool)
			storeHead(t, database.Pool, 704, headSHA, "open", "Work", time.Now())
			if tc.change != "" {
				if _, err := database.Pool.Exec(t.Context(), tc.change); err != nil {
					t.Fatalf("change integrity: %v", err)
				}
			}
			if tc.name == "a repair that gave up" {
				var found bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (select from ci_repair_needs
					where repo = 'acme/web' and head_sha = $1 and gave_up_at <= now() and kind <> 'status')`, headSHA).Scan(&found); err != nil || !found {
					t.Fatalf("the real repair view holds the give-up: %t, %v", found, err)
				}
			}
			requests := storetest.Request(t, database)
			ctx := api.BrowserRepositoryReadContext(t.Context(), api.Deps{Store: requests}, "reader@example.com")
			tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
				t.Fatalf("content role is %q, %v, want %s", role, err, store.RequestRole)
			}
			view, err := cievents.ReadWholeChecks(ctx, tx, "acme/web", headSHA)
			if err != nil {
				t.Fatalf("read request-role checks: %v", err)
			}
			for _, gap := range view.Missing {
				if gap.Reason == cievents.GapRepairGaveUp || gap.Reason == cievents.GapCICopyNotApplied {
					if gap.Name != "" || gap.SuiteID != 0 {
						t.Errorf("owner integrity returned an identity: %+v", gap)
					}
				}
			}
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
				t.Fatalf("role after integrity is %q, %v, want %s", role, err, store.RequestRole)
			}
			_ = tx.Rollback(ctx)
			_, stored, err := (githubfacts.Store{DB: requests.Pool}).Head(ctx, "acme/web", headSHA)
			if err != nil || stored != tc.stored {
				t.Fatalf("stored check answer = %t, %v, want %t", stored, err, tc.stored)
			}
			client, fake := newGitHub(t)
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, githubapi.Prefix+checksPath, nil).WithContext(ctx)
			githubapi.ProxyREST(response, request, client, githubfacts.Store{DB: requests.Pool},
				func(context.Context, string) (refs.RepositoryUse, error) { return refs.RepositoryUse{}, nil },
				func(context.Context, string, api.RepositoryItem) (api.RepositoryItemUse, error) {
					return api.RepositoryItemUse{}, nil
				})
			from, reads := githubapi.SourceGitHub, 1
			if tc.stored {
				from, reads = githubapi.SourceStored, 0
			}
			if response.Code != http.StatusOK || response.Header().Get(githubapi.SourceHeader) != from {
				t.Errorf("poll answered %d %v %s, want %s 200", response.Code, response.Header(), response.Body.String(), from)
			}
			wantGitHubReads(t, fake, reads, "incomplete integrity is no stored answer, not an empty answer")
		})
	}
}

// The stored rename says where GitHub would redirect the old name, so what is hidden there is refused before it is asked for.
// A project that names the old name does not hide the new one.
func TestAStoredRenameHidesUnderTheOldNameWhatTheNewOneHides(t *testing.T) {
	t.Parallel()
	const owner, outsider = "owner@example.com", "outsider@example.com"
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('` + owner + `', 'full'), ('` + outsider + `', 'full')`,
		`insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('HIDE', 'Hidden', '` + owner + `', '` + owner + `', 'private', 'acme/new'),
			('HUSH', 'Hidden too', '` + owner + `', '` + owner + `', 'private', 'acme/closed'),
			('PUB', 'Public', '` + owner + `', '` + owner + `', 'public', 'acme/shared-new')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001'),
				('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000001')`,
		`insert into issue_external_links (issue_key, url, kind) values
			('HIDE-1', 'https://github.com/acme/shared-new/pull/7/files', 'url'),
			('HIDE-1', 'https://github.com/acme/shared-new/pull/9', 'url')`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
			select 'acme/shared-old', number, 'Work', 'https://github.com/acme/shared-old/pull/' || number, 'octocat', now(), 'PUB-1',
				'{}', '{}', '{PUB-1}', '{}', '{}', '{}', '{}', 'acme/shared-old' from generate_series(8, 10) number`,
		`insert into pull_request_heads (repo, number, head_sha, state, title, issue_key, attribution_source, event_at, checked_at, facts_at)
			select 'acme/shared-old', number, '` + headSHA + `', 'open', 'Stored work', 'PUB-1', 'branch', now(), now(), now() from generate_series(9, 10) number`,
		`insert into github_repository_observations
			(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at) values
			('github_delivery', 'renamed', 9, 'Acme/New', 'Acme/Old', 'renamed', now(), now()),
			('github_delivery', 'shared', 10, 'acme/shared-new', 'acme/shared-old', 'renamed', now(), now()),
			('github_delivery', 'opened', 14, 'acme/opened', 'acme/closed', 'renamed', now(), now())`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("write the fixture: %v\n%s", err, statement)
		}
	}
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatalf("settle the claims of the fixture: %v", err)
	}
	requests := storetest.Request(t, database)
	if _, err := requests.Pool.Exec(t.Context(), `select 1`); !errors.Is(err, store.ErrNoViewer) {
		t.Fatalf("control: the request pool answers a statement without a reader with %v, want %v", err, store.ErrNoViewer)
	}
	connections := map[string]*store.Store{"as the tables' owner": database, "on the request pool": requests}
	stored := pullAnswer(headSHA, false, "open", "Stored work")
	for _, tc := range []struct {
		name, person, path, want string
		status, reads            int
	}{
		{"a hidden repository", outsider, "repos/acme/old/pulls/7", `the GitHub App is not installed on acme/old"`, http.StatusNotFound, 0},
		{"a hidden item", outsider, "repos/acme/shared-old/pulls/7", `{"message":"Not Found"`, http.StatusNotFound, 0},
		{"a visible item", outsider, "repos/acme/shared-old/pulls/8", gitHubPull, http.StatusOK, 1},
		{"a stored answer of a hidden item", outsider, "repos/acme/shared-old/pulls/9", `{"message":"Not Found"`, http.StatusNotFound, 0},
		{"a stored answer of a visible item", outsider, "repos/acme/shared-old/pulls/10", stored, http.StatusOK, 0},
		{"the old name that a hidden project uses", outsider, "repos/acme/closed/pulls/7", `the GitHub App is not installed on acme/closed"`, http.StatusNotFound, 0},
		{"the new name that no project uses", outsider, "repos/acme/opened/pulls/7", gitHubPull, http.StatusOK, 1},
		{"the owner's repository", owner, "repos/acme/old/pulls/7", gitHubPull, http.StatusOK, 1},
		{"the owner's item", owner, "repos/acme/shared-old/pulls/7", gitHubPull, http.StatusOK, 1},
		{"the owner's stored answer", owner, "repos/acme/shared-old/pulls/9", stored, http.StatusOK, 0},
	} {
		for connection, served := range connections {
			t.Run(tc.name+", read "+connection, func(t *testing.T) {
				deps := api.Deps{Store: served}
				client, fake := newGitHub(t)
				response := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodGet, githubapi.Prefix+tc.path, nil)
				githubapi.ProxyREST(response, request.WithContext(api.BrowserRepositoryReadContext(t.Context(), deps, tc.person)), client,
					githubfacts.Store{DB: served.Pool}, api.BrowserRepositoryGate(deps)(tc.person), api.BrowserRepositoryItemGate(deps)(tc.person))
				if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.want) {
					t.Errorf("answered %d %s, want %d %s", response.Code, response.Body.String(), tc.status, tc.want)
				}
				wantGitHubReads(t, fake, tc.reads, "the stored rename decides before the item is asked for")
			})
		}
	}
	observed := 20
	for connection, served := range connections {
		observed++
		if err := api.BrowserObservedPullRequestQueuer(api.Deps{Store: served})(outsider)(t.Context(), "acme/opened", observed); err != nil {
			t.Errorf("note an observed pull request %s: %v", connection, err)
		}
		var noted bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pull_request_items where repo = 'acme/opened' and number = $1)`, observed).Scan(&noted); err != nil || !noted {
			t.Errorf("a pull request observed %s is noted: %t, %v; want true", connection, noted, err)
		}
	}
	deps := api.Deps{Store: requests}
	for id, want := range map[int64]string{9: "Acme/New", 11: ""} {
		name, known, err := (githubfacts.Store{DB: requests.Pool}).RepositoryName(api.BrowserRepositoryReadContext(t.Context(), deps, outsider), id)
		if err != nil || name != want || known != (want != "") {
			t.Errorf("RepositoryName(%d) = %q, %t, %v; want %q", id, name, known, err, want)
		}
	}
}

// Both snapshots belong to one request, and the grant goes between them.
func TestTheProxysSnapshotReadsItsReadersGrantsItself(t *testing.T) {
	t.Parallel()
	const owner, member = "owner@example.com", "member@example.com"
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('` + owner + `', 'full'), ('` + member + `', 'full')`,
		`insert into projects (key, name, default_assignee, owner, visibility) values ('HIDE', 'Hidden', '` + owner + `', '` + owner + `', 'private')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('HIDE', 'person', '` + member + `', '{"kind":"user","id":"` + owner + `"}')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("write the fixture: %v\n%s", err, statement)
		}
	}
	requests := storetest.Request(t, database)
	ctx := api.BrowserRepositoryReadContext(t.Context(), api.Deps{Store: requests}, member)
	want := func(when string, issues int) {
		t.Helper()
		tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var read int
		if err := tx.QueryRow(ctx, `select count(*) from issues`).Scan(&read); err != nil || read != issues {
			t.Errorf("%s, a snapshot shows the member %d issues, %v; want %d", when, read, err, issues)
		}
	}
	want("while the member may see the project", 1)
	if _, err := database.Pool.Exec(t.Context(), `delete from project_access where project_key = 'HIDE'`); err != nil {
		t.Fatal(err)
	}
	want("once the grant is gone", 0)
}
