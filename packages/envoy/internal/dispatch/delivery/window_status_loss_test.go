package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const statusLossCheck = "ci/required"

var statusLossColdCredentials = []string{
	"GET /repos/o/r/installation", "POST /app/installations/1/access_tokens",
	"GET /repos/o/r", "POST /app/installations/1/access_tokens",
	"GET /repos/o/r", "POST /app/installations/1/access_tokens",
}

type statusLossWindow struct {
	*mergewindowtest.Harness
	start time.Time
}

func newStatusLossWindow(t *testing.T) statusLossWindow {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t), mergewindowtest.CountGitHub())
	h.RequireChecks(statusLossCheck, checknames.MergeWindowCheck)
	w := statusLossWindow{Harness: h, start: time.Now().UTC().Truncate(time.Microsecond).Add(-3 * time.Minute)}
	w.watch(t, 0, 101, 11, 0)
	w.watch(t, time.Minute, 202, 11, 1)
	return w
}

func (w statusLossWindow) watch(t *testing.T, at time.Duration, consumer int64, first uint64, want int) {
	t.Helper()
	if got := delivery.ObserveCICopyPositionForTest(t, w.Store.Pool, w.start.Add(at), consumer, first); got != want {
		t.Fatalf("copy position %d/%d counted %d losses, want %d", consumer, first, got, want)
	}
}

func (w statusLossWindow) open(t *testing.T, n int, file string, stored time.Duration) string {
	t.Helper()
	repo := mergewindowtest.Repo
	name, issue := fmt.Sprintf("feature-%d", n), fmt.Sprintf("ACME-%d", n)
	head := w.Commit(w.Origin.SHA("main"), name, map[string]string{file: name + "\n"})
	w.Issue(issue, "ACME", n, fmt.Sprintf("%04d", n))
	w.Open(n, issue, head, name, "main")
	w.Approve(n, head)
	w.GitHub.SetHeadRollup(head, mergewindow.GitHubCheckEvidence{Name: statusLossCheck, State: "SUCCESS", At: w.start.Add(stored)})
	w.ReadGitHub(n)
	w.Exec(`update pull_request_window_facts set github_readiness=jsonb_set(github_readiness, '{read_at}', to_jsonb($3::timestamptz))
		where repo=$1 and number=$2`, repo, n, w.start.Add(stored))
	w.Exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id,
		state, created_at, first_stored_at, last_delivery_at, last_message_at, newer_at, stream_seq, stream_epoch, delivery)
		values ($1,$2,$3,$4,$5,'success',$6,$6,$6,$6,$6,12,101,$7)`,
		repo, mergewindowtest.RepositoryID, head, statusLossCheck, 710+n, w.start.Add(stored), name)
	w.project(t, head)
	return head
}

func (w statusLossWindow) project(t *testing.T, head string) {
	t.Helper()
	repo := mergewindowtest.Repo
	window := delivery.CIWindow{Repos: []string{repo}}
	if err := window.RecordHead(t.Context(), w.Store.Pool, cievents.StoreReader{Queryer: w.Store.Pool}, repo, head); err != nil {
		t.Fatal(err)
	}
}

func (w statusLossWindow) requireLossAt(t *testing.T, head string, lost bool) {
	t.Helper()
	s, err := w.Evaluator.Load(t.Context(), mergewindowtest.Repo, w.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.PullRequests {
		if p.Head == head {
			if slices.Contains(p.LostStatusContexts, statusLossCheck) != lost {
				t.Fatalf("head %s lost statuses %v, want loss of %s: %t", head, p.LostStatusContexts, statusLossCheck, lost)
			}
			return
		}
	}
	t.Fatalf("head %s missing from the %d loaded heads", head, len(s.PullRequests))
}

func (w statusLossWindow) assertPass(t *testing.T, stage, conclusion string, heads, want []string) {
	t.Helper()
	start, posted := len(w.Counter.Requests()), len(w.Posted())
	w.Pass()
	requests := w.Counter.Requests()[start:]
	var endpoints []string
	for _, request := range requests {
		endpoints = append(endpoints, request.Method+" "+request.Path)
	}
	t.Logf("%s sent %d requests: %v", stage, len(endpoints), endpoints)
	other := slices.DeleteFunc(slices.Clone(endpoints), func(endpoint string) bool {
		return endpoint == "GET /repos/o/r/rules/branches/main"
	})
	if len(endpoints)-len(other) > 1 {
		t.Errorf("%s sent more than one branch-rules GET: %v", stage, endpoints)
	}
	if want != nil && !slices.Equal(want, other) {
		t.Errorf("%s sends %v besides the branch-rules GET, want %v", stage, other, want)
	}
	var written []string
	for _, run := range w.Posted()[posted:] {
		written = append(written, run.Head)
		if run.Method != http.MethodPost || run.Conclusion != conclusion {
			t.Errorf("%s wrote %s %s at %s, want %q via POST", stage, run.Method, run.Conclusion, run.Head, conclusion)
		}
	}
	slices.Sort(written)
	expected := slices.Clone(heads)
	slices.Sort(expected)
	if !slices.Equal(expected, written) {
		t.Errorf("%s wrote heads %v, want %v", stage, written, expected)
	}
}

func TestAConfirmedStatusLossKeepsTheIndependentGitHubVerdict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		heads        int
		cold, absent bool
	}{
		{name: "one success", heads: 1},
		{name: "two successes", heads: 2},
		{name: "no posted check", heads: 1, absent: true},
		{name: "two successes on a cold replica", heads: 2, cold: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newStatusLossWindow(t)
			var heads []string
			for n := range row.heads {
				heads = append(heads, w.open(t, n+1, fmt.Sprintf("feature-%d.txt", n), 90*time.Second))
			}
			quiet := []string{}
			if row.absent {
				w.Evaluator.ReadOnly = true
				w.assertPass(t, "read-only setup", "", nil, statusLossColdCredentials[:2])
			} else {
				w.assertPass(t, "initial", "success", heads, nil)
			}
			if len(w.Counter.Requests()) == 0 {
				t.Fatal("the request counter saw no setup or initial verdict request")
			}
			if t.Failed() {
				return
			}
			w.assertPass(t, "quiet", "", nil, quiet)
			if row.cold {
				warm := w.Evaluator
				w.Evaluator = &mergewindow.Evaluator{Pool: warm.Pool, GitHub: w.GitHubClient(), Worker: warm.Worker,
					Repos: warm.Repos, Load: warm.Load, Clock: warm.Clock}
				w.assertPass(t, "cold quiet", "", nil, statusLossColdCredentials)
			}
			w.watch(t, 2*time.Minute, 202, 12, 1)
			after, err := w.Evaluator.Load(t.Context(), mergewindowtest.Repo, w.Clock.Now())
			if err != nil || len(after.PullRequests) != row.heads {
				t.Fatalf("loss snapshot has %d pulls, want %d: %v", len(after.PullRequests), row.heads, err)
			}
			for _, p := range after.PullRequests {
				if !slices.Contains(p.Unread, mergewindow.UnreadChecks) {
					t.Fatalf("loss left checks readable at %s", p.Head)
				}
			}
			if row.absent {
				w.Evaluator.ReadOnly = false
				w.assertPass(t, "first public verdict after local coverage loss", "success", heads, nil)
			} else {
				w.assertPass(t, "local coverage loss", "", nil, quiet)
			}
			w.assertPass(t, "repeat loss", "", nil, quiet)
			for _, head := range heads {
				w.project(t, head)
			}
			w.assertPass(t, "after projecting the still missing status", "", nil, quiet)
			for _, head := range heads {
				w.Exec(`update ci_commit_statuses set last_message_at=$1, last_delivery_at=$1, newer_at=$1, stream_seq=13
					where repo=$2 and head_sha=$3`, w.start.Add(150*time.Second), mergewindowtest.Repo, head)
				w.project(t, head)
			}
			w.assertPass(t, "local coverage restored", "", nil, quiet)
			snapshot, err := w.Evaluator.Load(t.Context(), mergewindowtest.Repo, w.Clock.Now())
			if err != nil || len(snapshot.PullRequests) != len(heads) {
				t.Fatalf("restored snapshot has %d heads: %v", len(snapshot.PullRequests), err)
			}
			for _, p := range snapshot.PullRequests {
				if slices.Contains(p.LostStatusContexts, statusLossCheck) {
					t.Fatalf("the repaired status at %s is still unproved: %v", p.Head, p.LostStatusContexts)
				}
			}
			w.assertPass(t, "quiet after restoration", "", nil, quiet)
		})
	}
}

func TestIndependentHeadPublishesWhileAnOlderHeadLacksCoverage(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	original := w.open(t, 2, "original.txt", 90*time.Second)
	onePost := []string{"POST /repos/o/r/check-runs"}
	quiet := []string{}
	w.assertPass(t, "initial covered head", "success", []string{original}, nil)
	w.assertPass(t, "quiet covered head", "", nil, quiet)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.assertPass(t, "confirmed local loss", "", nil, quiet)
	independent := w.open(t, 1, "independent.txt", 150*time.Second)
	w.assertPass(t, "independent input", "success", []string{independent}, onePost)
	w.assertPass(t, "quiet independent input", "", nil, quiet)
}

func TestAnAcknowledgedCoverageLossCanRestoreItsSuccess(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	const repo = mergewindowtest.Repo
	head := w.open(t, 1, "feature.txt", 90*time.Second)
	heads := []string{head}
	post := "POST /repos/o/r/check-runs"
	requireVerdict := func(stage string, run mergewindowtest.PostedCheckRun, wantConfirmed bool) {
		t.Helper()
		var id int64
		var conclusion, title string
		var confirmed bool
		err := w.Store.Pool.QueryRow(t.Context(), `select check_run_id, conclusion, title, confirmed
			from merge_window_verdicts where repo=$1 and head_sha=$2`, repo, head).Scan(&id, &conclusion, &title, &confirmed)
		if err != nil || id != run.ID || conclusion != run.Conclusion || title != run.Title || confirmed != wantConfirmed {
			t.Fatalf("%s: verdict = run %d %s %q confirmed=%t (%v), want run %d %s %q confirmed=%t",
				stage, id, conclusion, title, confirmed, err, run.ID, run.Conclusion, run.Title, wantConfirmed)
		}
	}
	w.assertPass(t, "initial success", "success", heads, nil)
	if t.Failed() {
		return
	}
	success := w.Posted()[0]
	requireVerdict("initial success", success, true)

	w.Exec(`create function refuse_coverage_loss_verdict() returns trigger language plpgsql as $$
		begin raise exception 'injected coverage loss verdict write failure'; end $$;
		create trigger refuse_coverage_loss_verdict before update of check_run_id on merge_window_verdicts
		for each row when (old.conclusion = 'success' and new.conclusion = 'action_required'
			and old.check_run_id <> new.check_run_id) execute function refuse_coverage_loss_verdict()`)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.GitHub.HideHeadRollup(head)
	w.ReadGitHub(1)
	w.assertPass(t, "acknowledged coverage loss", "action_required", heads, []string{post})
	if t.Failed() {
		return
	}
	loss := w.Posted()[1]
	requireVerdict("refused confirmation", success, false)
	requireReceipt := func(stage string, wantUnresolved bool) {
		t.Helper()
		var received int64
		var createsRun, unresolved bool
		err := w.Store.Pool.QueryRow(t.Context(), `select received_run_id, creates_run, unresolved
			from merge_window_post_attempts where repo=$1 and head_sha=$2 and head_sha || ':' || id=$3`,
			repo, head, loss.ExternalID).Scan(&received, &createsRun, &unresolved)
		if err != nil || received != loss.ID || !createsRun || unresolved != wantUnresolved {
			t.Fatalf("%s: attempt %q recorded run %d creates=%t unresolved=%t (%v), want run %d creates=true unresolved=%t",
				stage, loss.ExternalID, received, createsRun, unresolved, err, loss.ID, wantUnresolved)
		}
	}
	requireReceipt("acknowledged coverage loss", true)
	w.Exec(`drop trigger refuse_coverage_loss_verdict on merge_window_verdicts; drop function refuse_coverage_loss_verdict()`)

	w.Clock.Advance(time.Minute)
	list := "GET /repos/o/r/commits/" + head + "/check-runs"
	w.assertPass(t, "adopt acknowledged coverage loss", "", nil, []string{"GET /app", list, list})
	requireVerdict("adopted coverage loss", loss, true)
	requireReceipt("adopted coverage loss", false)

	w.Exec(`update ci_commit_statuses set last_message_at=$1, last_delivery_at=$1, newer_at=$1, stream_seq=13
		where repo=$2 and head_sha=$3`, w.start.Add(150*time.Second), repo, head)
	w.project(t, head)
	w.GitHub.SetHeadRollup(head, mergewindow.GitHubCheckEvidence{Name: statusLossCheck, State: "SUCCESS", At: w.start.Add(150 * time.Second)})
	w.ReadGitHub(1)
	warm := w.Evaluator
	w.Evaluator = &mergewindow.Evaluator{Pool: warm.Pool, GitHub: w.GitHubClient(), Worker: warm.Worker,
		Repos: warm.Repos, Load: warm.Load, Clock: warm.Clock}
	w.assertPass(t, "restored success on a cold replica", "success", heads,
		slices.Concat(statusLossColdCredentials, []string{post}))
	restored, ok := w.GitHub.LatestCheckRun(head)
	if !ok || restored.ID <= loss.ID || restored.Conclusion != "success" || restored.Title != success.Title || restored.Summary != success.Summary {
		t.Errorf("coverage repair left run %d %s %q (%t), want a new success with the original title and summary from run %d",
			restored.ID, restored.Conclusion, restored.Title, ok, success.ID)
	}
	w.assertPass(t, "quiet after restoration", "", nil, []string{})
}

type statusLossLabelWriter struct{ client *githubapp.Client }

func (l statusLossLabelWriter) AddHeld(ctx context.Context, repo string, number int) ([]string, error) {
	owner, name, _ := strings.Cut(repo, "/")
	return l.client.AddIssueLabel(ctx, "fixture-label-token", owner, name, number, mergewindow.HeldLabel)
}

func (l statusLossLabelWriter) RemoveHeld(ctx context.Context, repo string, number int) ([]string, error) {
	owner, name, _ := strings.Cut(repo, "/")
	return l.client.RemoveIssueLabel(ctx, "fixture-label-token", owner, name, number, mergewindow.HeldLabel)
}

func TestAConfirmedStatusLossLeavesAnAlreadyFailingHeldCheckAlone(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	labels := githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-label-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			t.Error("the label endpoint received an unexpected authorization")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		path := githubtest.Path(r.URL.Path)
		switch {
		case r.Method == http.MethodPost && path == "/repos/o/r/issues/2/labels":
			_, _ = fmt.Fprintf(w, `[{"name":%q}]`, mergewindow.HeldLabel)
		case r.Method == http.MethodDelete && path == "/repos/o/r/issues/2/labels/"+mergewindow.HeldLabel:
			_, _ = fmt.Fprint(w, `[]`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 809, ClientID: "label-probe", PEM: pem}, labels.URL())
	if err != nil {
		t.Fatal(err)
	}
	w.Evaluator.CIGate, w.Evaluator.Labels = []string{mergewindowtest.Repo}, statusLossLabelWriter{client: client}
	higher := w.open(t, 1, "both.txt", 150*time.Second)
	lower := w.open(t, 2, "both.txt", 90*time.Second)
	w.Exec(`update pull_request_window_facts set labels='{}' where repo=$1`, mergewindowtest.Repo)
	w.Pass()
	want := map[string]string{higher: "success", lower: "failure"}
	for _, check := range w.Posted() {
		if check.Conclusion != want[check.Head] {
			t.Fatalf("initial check at %s is %s, want %s", check.Head, check.Conclusion, want[check.Head])
		}
		delete(want, check.Head)
	}
	add := labels.Requests()
	if len(want) != 0 || len(add) != 1 || add[0].Method != http.MethodPost || add[0].Path != "/repos/o/r/issues/2/labels" {
		t.Fatalf("fixture did not publish both checks and add the lower head's held label: missing=%v labels=%v", want, add)
	}
	w.assertPass(t, "quiet", "", nil, []string{})
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.assertPass(t, "held head's loss", "", nil, []string{})
	if got := labels.Requests()[len(add):]; len(got) != 0 {
		t.Errorf("CI loss changed the held label: %v", got)
	}
}
