package delivery

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/lonecr"
)

const (
	workflowSideA = "WFPATHAA"
	workflowSideB = "WFPATHBB"
)

// workflowAnswers serves the runs listing of every workflow path of acme/widgets with the answer a
// row sets, so the rows of one test share one fake and change only what it answers.
type workflowAnswers struct {
	mu     sync.Mutex
	answer http.HandlerFunc
}

func (a *workflowAnswers) set(answer http.HandlerFunc) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answer = answer
}

func (a *workflowAnswers) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	answer := a.answer
	a.mu.Unlock()
	answer(w, r)
}

// textNamesTheWorkflowPath reports whether text spells the lone-CR workflow path in any form: its
// sides, its escaped carriage return or a raw lone carriage return.
func textNamesTheWorkflowPath(text string) bool {
	return strings.Contains(text, workflowSideA) || strings.Contains(text, workflowSideB) ||
		strings.Contains(text, "%0D") || lonecr.HoldsALoneCR(text)
}

// A regular reconciliation whose workflow path holds a lone carriage return fails its listing in
// each way a page read can: GitHub's 404 echoing the path, a page that does not decode, a dropped
// connection and a response past the size limit. Its returned failure, its log text, the read's
// noted cause and last_error show the scope with the path words and each request failure as GET
// and the path words with only its numbers, while the error keeps its type and GitHub's bytes. A
// clean path keeps its scope and its body, with GitHub's lone carriage return shown as a line
// feed, and the exported listing an unlisted caller reads keeps GitHub's text beside the
// protected scope.
func TestAWorkflowPathWithALoneCRStaysOutOfFailureOutputs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	lonePath := ".github/workflows/" + workflowSideA + "\r" + workflowSideB + ".yml"
	echo := `{"message":"Not Found","path":"` + url.PathEscape(lonePath) + `"}`

	answers := &workflowAnswers{}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/{workflow}/runs", answers.serve)
	client := fake.newTestClient()
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	scope := "list deploy workflow runs: " + lonecr.LoneCRPathWords + " workflow runs for acme/widgets in ["

	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
		shown  string
		noted  bool
		typed  func(error) bool
	}{
		{
			name: "404",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(echo))
			},
			shown: "GET " + lonecr.LoneCRPathWords + ": status 404",
			typed: func(err error) bool {
				var status *githubapp.StatusError
				return errors.As(err, &status) && status.Status == http.StatusNotFound && strings.Contains(status.Body, workflowSideA)
			},
		},
		{
			name: "decode",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"total_count":`))
			},
			shown: "decode workflow runs (page 1): GET " + lonecr.LoneCRPathWords,
			typed: func(err error) bool { return strings.Contains(err.Error(), "decode workflow runs (page 1)") },
		},
		{
			name: "dropped",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					return
				}
				_ = conn.Close()
			},
			shown: "GET " + lonecr.LoneCRPathWords,
			noted: true,
			typed: func(err error) bool { var request *url.Error; return errors.As(err, &request) },
		},
		{
			name: "response-cap",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(strings.Repeat("x", 1<<20) + echo))
			},
			shown: "GET " + lonecr.LoneCRPathWords + ": over the 1048576-byte response limit",
			noted: true,
			typed: func(err error) bool { var large *githubapp.ResponseTooLargeError; return errors.As(err, &large) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers.set(row.answer)
			attemptCtx, attempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
			err := reconcile.reconcileWorkflow(attemptCtx, "acme", "widgets", "acme/widgets", lonePath, DeliveryRunKindDeploy, Production{}, until)
			if err == nil {
				t.Fatal("reconcileWorkflow answered no failure")
			}
			text := err.Error()
			if textNamesTheWorkflowPath(text) {
				t.Errorf("the failure names the workflow path (%d bytes)", len(text))
			}
			if !strings.HasPrefix(text, scope) || !strings.Contains(text, row.shown) {
				t.Errorf("the failure (%d bytes) lacks the protected scope or the request %q", len(text), row.shown)
			}
			if !row.typed(err) {
				t.Errorf("the failure lost its type or GitHub's bytes")
			}
			_, failed, cause := attempt.Outcome()
			if failed != row.noted {
				t.Fatalf("the read's attempt failed = %t, want %t", failed, row.noted)
			}
			if row.noted && (textNamesTheWorkflowPath(cause) || !strings.Contains(cause, row.shown)) {
				t.Errorf("the cause (%d bytes) names the path or lacks the request %q", len(cause), row.shown)
			}
			reconcile.fail(ctx, err)
			settings, getErr := GetSettings(ctx, pool)
			if getErr != nil {
				t.Fatalf("read the settings: %v", getErr)
			}
			if settings.LastError == nil || textNamesTheWorkflowPath(*settings.LastError) {
				t.Errorf("last_error names the workflow path or is empty")
			}
		})
	}

	t.Run("clean-path", func(t *testing.T) {
		const body = `{"message":"Not` + "\r" + `Found"}`
		answers.set(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(body))
		})
		err := reconcile.reconcileWorkflow(ctx, "acme", "widgets", "acme/widgets", ".github/workflows/deploy.yml", DeliveryRunKindDeploy, Production{}, until)
		if err == nil {
			t.Fatal("reconcileWorkflow answered no failure")
		}
		text := err.Error()
		if !strings.HasPrefix(text, "list deploy workflow runs: .github/workflows/deploy.yml workflow runs for acme/widgets in [") ||
			!strings.HasSuffix(text, `status 404: {"message":"Not`+"\n"+`Found"}`) || strings.Contains(text, lonecr.LoneCRPathWords) {
			t.Errorf("clean failure = %q, want its scope and GitHub's body with a line feed", text)
		}
		var status *githubapp.StatusError
		if !errors.As(err, &status) || status.Body != body {
			t.Errorf("the clean failure lost GitHub's bytes")
		}
	})

	t.Run("unlisted-caller", func(t *testing.T) {
		answers.set(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(echo))
		})
		err := ListWorkflowRuns(ctx, clock.Real(), client, "acme", "widgets", lonePath, until.Add(-time.Hour), until, 100, nil,
			func(time.Time, []FetchedRun) error { return nil })
		if err == nil {
			t.Fatal("ListWorkflowRuns answered no failure")
		}
		text := err.Error()
		if !strings.HasPrefix(text, lonecr.LoneCRPathWords+" workflow runs for acme/widgets in [") || lonecr.HoldsALoneCR(text) {
			t.Errorf("the unlisted listing does not protect its scope (%d bytes)", len(text))
		}
		if !strings.Contains(text, "status 404: "+echo) {
			t.Errorf("the unlisted listing lost GitHub's text")
		}
	})
}

// A completed run whose jobs listing GitHub answers 404 is marked unfetchable with GitHub's text
// cut as before and each lone carriage return in it shown as a line feed, including one the cut
// splits from its line feed, and the pass still counts the run as no failure. A pull request
// whose completing fetch answers 404 is marked unfetchable with that fetch's error, GitHub's text
// in it shown the same way.
func TestPermanentJobsReasonKeepsItsOutcome(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
	}{
		{"interior", `{"message":"Not` + "\r" + `Found"}`},
		{"split-crlf", strings.Repeat("a", 511) + "\r\ntail"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{
					"total_count": 1,
					"workflow_runs": []map[string]any{{
						"id": 950, "head_sha": "cafef00d", "html_url": "https://github.com/acme/widgets/actions/runs/950",
						"status": "completed", "conclusion": "success",
						"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z",
						"updated_at":    "2024-01-01T02:10:00Z",
						"head_commit":   map[string]any{"timestamp": "2024-01-01T01:55:00Z"},
						"pull_requests": []any{},
					}},
				})
			})
			fake.handle("GET /repos/acme/widgets/actions/runs/950/jobs", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(row.body))
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
			if err := reconcile.reconcileWorkflow(ctx, "acme", "widgets", "acme/widgets", ".github/workflows/deploy.yml", DeliveryRunKindDeploy, Production{}, until); err != nil {
				t.Fatalf("reconcileWorkflow = %v, want the permanent 404 to fail nothing", err)
			}
			var reason *string
			if err := pool.QueryRow(ctx, `select jobs_unfetchable_reason from delivery_runs where repo = $1 and run_id = $2`, "acme/widgets", int64(950)).Scan(&reason); err != nil {
				t.Fatalf("read the run: %v", err)
			}
			if reason == nil || lonecr.HoldsALoneCR(*reason) || !strings.Contains(*reason, "status 404") || !strings.Contains(*reason, "\n") {
				t.Errorf("jobs_unfetchable_reason holds a lone carriage return or lost GitHub's text")
			}
			settings, err := GetSettings(ctx, pool)
			if err != nil {
				t.Fatalf("read the settings: %v", err)
			}
			if settings.LastError != nil {
				t.Errorf("the permanent 404 set last_error")
			}
		})
	}

	// GitHub's text in a gone pull request's reason is shown as the jobs reason shows it: each lone
	// carriage return in the body a line feed, one the cut splits from its line feed included, and
	// every other byte as the fetch's error holds it, so a body with no lone carriage return is
	// stored as that error's text.
	t.Run("pull-request-reason-shows-github-text-with-line-feeds", func(t *testing.T) {
		t.Parallel()
		const head = "fetch acme/widgets PR #71: pull request not found or gone: status 404: "
		cut := strings.Repeat("a", 511)
		for _, row := range []struct {
			name, body string
			// stored is what the reason holds after head where it is not the fetch's own text.
			stored string
		}{
			{"interior", `{"message":"Not` + "\r" + `Found"}`, `{"message":"Not` + "\n" + `Found"}`},
			{"crlf-split-by-the-cut", cut + "\r\ntail", cut + "\n… (517 bytes)"},
			{"beside-crlf-and-literal-backslash-r", `{"message":"Not` + "\r" + `Found` + "\r\n" + `gone \r"}`,
				`{"message":"Not` + "\n" + `Found` + "\r\n" + `gone \r"}`},
			{"ordinary", `{"message":"Not Found"}`, ""},
			{"lf", "Not\nFound", ""},
			{"crlf", "Not\r\nFound", ""},
			{"mixed", "Not\nFound\r\ngone", ""},
			{"literal-backslash-r", `{"message":"Not \r Found"}`, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				seedDeliverySettings(t, ctx, pool)
				merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: "acme/widgets", Number: 71, Title: "feat: gone", URL: "https://github.com/acme/widgets/pull/71",
					Author: "octocat", CreatedAt: &merged, Partial: true,
				}); err != nil {
					t.Fatalf("seed partial pull request: %v", err)
				}
				fake := newFakeGitHub(t)
				fake.handle("GET /repos/acme/widgets/pulls/71", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(row.body))
				})
				reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
				_, fetchErr := FetchPullRequest(ctx, reconcile.clock, reconcile.github, "acme", "widgets", 71)
				if !errors.Is(fetchErr, ErrPullRequestNotFound) || fetchErr.Error() != head+githubapp.ShownBody(row.body) {
					t.Fatalf("FetchPullRequest = %q, want ErrPullRequestNotFound carrying GitHub's body as githubapp.ShownBody shows it", fetchErr)
				}
				if err := reconcile.reconcilePartialPullRequests(ctx); err != nil {
					t.Fatalf("complete the partial rows: %v", err)
				}
				pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 71))
				if err != nil {
					t.Fatalf("read the pull request: %v", err)
				}
				want := fetchErr.Error()
				if row.stored != "" {
					want = head + row.stored
				}
				switch {
				case pr.UnfetchableReason == nil:
					t.Errorf("unfetchable_reason is null, want %q", want)
				case *pr.UnfetchableReason != want:
					t.Errorf("unfetchable_reason = %q, want %q", *pr.UnfetchableReason, want)
				}
			})
		}
	})
}
