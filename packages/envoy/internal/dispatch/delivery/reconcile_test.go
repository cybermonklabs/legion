package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestDeliveryReconcileReportsProjectRepositoriesWithoutTheApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "PRESENT", "Present", "acme/widgets")
	seedProjectRepository(t, ctx, pool, "MISSING", "Missing", "acme/gone")
	fake := newFakeGitHub(t)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	records := &logtest.Recorder{}
	reconcile.log = slog.New(records)
	now := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	reconcile.clock = now

	warnings := func() []string {
		var missing []string
		for _, record := range records.Records() {
			if record.Level != slog.LevelWarn {
				continue
			}
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "repositories_without_app" {
					missing = append(missing, attr.Value.String())
				}
				return true
			})
		}
		return missing
	}

	reconcile.runOnce(ctx)
	if got := warnings(); !reflect.DeepEqual(got, []string{"acme/gone"}) {
		t.Fatalf("first pass reported %v, want acme/gone alone", got)
	}
	now.Advance(time.Hour - time.Second)
	reconcile.runOnce(ctx)
	if got := warnings(); !reflect.DeepEqual(got, []string{"acme/gone"}) {
		t.Fatalf("pass within the hour reported again: %v", got)
	}
	now.Advance(time.Second)
	reconcile.runOnce(ctx)
	if got := warnings(); !reflect.DeepEqual(got, []string{"acme/gone", "acme/gone"}) {
		t.Fatalf("pass after an hour reported %v, want both hourly reports", got)
	}
}

func TestReconcilePullRequestHeadsStopsOnRateLimitInsteadOfRetryingAtFullConcurrency(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const total = 20
	for number := 1; number <= total; number++ {
		seedUnreadHead(t, ctx, pool, number)
	}

	var attempts atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	reads := &readRecorder{}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).RecordGitHubReads(reads.record).runOnce(ctx)

	got := attempts.Load()
	if got < 1 {
		t.Fatal("expected at least the first batch of head reads to have been attempted")
	}
	if got > reconcileHeadConcurrency {
		t.Errorf("GET pulls attempts = %d, want at most reconcileHeadConcurrency (%d): the rate-limit stop must not let more than one wave start after the first limit response", got, reconcileHeadConcurrency)
	}
	if got >= total {
		t.Errorf("GET pulls attempts = %d out of %d unread heads, want it to stop well short of retrying every head at full concurrency", got, total)
	}
	if recorded := reads.take(); len(recorded) != 1 || recorded[0].read != githubreads.DeliveryReconcile || recorded[0].succeeded || recorded[0].failure.Kind != githubreads.RateLimited {
		t.Fatalf("the pass recorded %+v, want one failed %s attempt that a rate limit ended", recorded, githubreads.DeliveryReconcile)
	}
}

func TestReconcileRefreshesAnUnreadPullRequestHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 5)

	const (
		headWas = "1515151515151515151515151515151515151515"
		headNow = "2525252525252525252525252525252525252525"
	)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/55", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 55, "title": key + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/55",
			"state": "open", "merged": false, "updated_at": "2026-02-06T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/" + key, "sha": headNow,
				"repo": map[string]any{"full_name": "acme/widgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/55/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 55, HeadSHA: headWas, HeadRef: "legion/" + key, BaseRef: "main",
		State: "open", IssueKey: &key, AttributionSource: "title_body", AttributionComplete: true,
		Title: key + " the work", URL: "https://github.com/acme/widgets/pull/55",
	}); err != nil {
		t.Fatalf("store the unread head: %v", err)
	}

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	head := readHead(t, ctx, pool, "acme/widgets", 55)
	if head.HeadSHA != headNow {
		t.Fatalf("the head after a pass = %q, want GitHub's %q", head.HeadSHA, headNow)
	}
	atOld, err := NewAttributor().HeadAttributedTo(ctx, pool, key, headWas)
	if err != nil || atOld {
		t.Fatalf("HeadAttributedTo(%s, the head it left) = %v, %v; want false: that commit is no basis",
			key, atOld, err)
	}
	atNew, err := NewAttributor().HeadAttributedTo(ctx, pool, key, headNow)
	if err != nil || !atNew {
		t.Fatalf("HeadAttributedTo(%s, the head it moved to) = %v, %v; want true", key, atNew, err)
	}
}

func TestReconcileAttributesAMergedHeadAnEarlierPassLeftCreditedToNobody(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 60)
	own := seedGadgetsIssue(t, ctx, pool, 60)
	const sha = "6060606060606060606060606060606060606060"
	title := foreign + ": the other repository's issue, and " + own + " (this one)"

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/60", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 60, "title": title, "body": "", "html_url": "https://github.com/acme/gadgets/pull/60",
			"state": "closed", "merged": true, "updated_at": "2026-02-07T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/" + own, "sha": sha,
				"repo": map[string]any{"full_name": "acme/gadgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/gadgets/pulls/60/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	stamped := time.Now().Add(-24 * time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/gadgets", Number: 60, HeadSHA: sha, HeadRef: "legion/" + own, BaseRef: "main",
		State: "merged", IssueKey: nil, AttributionSource: "none", AttributionComplete: true,
		Title: title, URL: "https://github.com/acme/gadgets/pull/60", CheckedAt: &stamped,
	}); err != nil {
		t.Fatalf("store the merged head the old rule left: %v", err)
	}
	stampLegacyAttributionRule(t, ctx, pool, "acme/gadgets", 60)

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	head := readHead(t, ctx, pool, "acme/gadgets", 60)
	if head.IssueKey == nil || *head.IssueKey != own {
		t.Fatalf("the merged head after a pass = %v, want %s: %s resolves to acme/widgets, %s to this repository",
			head.IssueKey, own, foreign, own)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, own, sha)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s, its merged head) = %v, %v; want true: a result stands at it",
			own, attributed, err)
	}
}

func TestReconcileReadsAMergedHeadItReJudgedOnlyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 61)
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	if _, err := pool.Exec(ctx, `update project_repository_ids set recorded_at = now() - interval '1 day'`); err != nil {
		t.Fatalf("date the repositories' ids before the read: %v", err)
	}
	const sha = "6161616161616161616161616161616161616161"
	title := foreign + ": the other repository's issue, and no issue of this one"

	var pullReads atomic.Int32
	repository := map[string]any{"id": testRepositoryID(gadgetsRepo), "full_name": gadgetsRepo}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/61", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, map[string]any{
			"id": testPullRequestID(gadgetsRepo, 61), "number": 61, "title": title, "body": "", "html_url": "https://github.com/acme/gadgets/pull/61",
			"state": "closed", "merged": true, "merge_commit_sha": "6262626262626262626262626262626262626262", "updated_at": "2026-02-07T00:00:00Z",
			"head": map[string]any{
				"ref": "topic", "sha": sha,
				"repo": repository,
			},
			"base": map[string]any{"ref": "main", "repo": repository},
		})
	})
	fake.handle("GET /repos/acme/gadgets/pulls/61/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	stamped := time.Now().Add(-24 * time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/gadgets", Number: 61, HeadSHA: sha, HeadRef: "topic", BaseRef: "main",
		State: "merged", IssueKey: nil, AttributionSource: "none", AttributionComplete: true,
		Title: title, URL: "https://github.com/acme/gadgets/pull/61", CheckedAt: &stamped,
	}); err != nil {
		t.Fatalf("store the merged head the old rule left: %v", err)
	}
	stampLegacyAttributionRule(t, ctx, pool, "acme/gadgets", 61)

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)
	head := readHead(t, ctx, pool, "acme/gadgets", 61)
	if head.IssueKey != nil {
		t.Fatalf("the merged head after the first pass = %v, want nobody: %s resolves to acme/widgets, and the title names no issue of acme/gadgets",
			head.IssueKey, foreign)
	}
	if head.attributionRule != attributionRuleUncredited {
		t.Fatalf("the merged head's attribution_rule after the first pass = %d, want %d: it names an issue that an id recorded later could credit",
			head.attributionRule, attributionRuleUncredited)
	}

	reconcile.runOnce(ctx)
	if reads := pullReads.Load(); reads != 1 {
		t.Fatalf("the two passes read the merged pull request from GitHub %d times, want once: no id was recorded after the first read",
			reads)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(stale) != 0 {
		t.Fatalf("a third pass would read %+v, want nothing: no id was recorded after the first read", stale)
	}
	if again := readHead(t, ctx, pool, "acme/gadgets", 61); again.IssueKey != nil {
		t.Fatalf("the merged head after the second pass = %v, want nobody still", again.IssueKey)
	}
}

type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	failure   githubreads.Failure
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, failure githubreads.Failure) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, failure: failure})
	return nil
}

func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

func answerGitHub(t *testing.T, fake *fakeGitHub, handlers map[string]http.HandlerFunc) {
	t.Helper()
	for pattern, handler := range handlers {
		fake.handle(pattern, handler)
	}
}

func leasedReconciles(t *testing.T, ctx context.Context, pool *store.Pool, reconcile *Reconcile) (pass func(), reads *readRecorder) {
	t.Helper()
	leases := deliveryTestLeases(t, pool)
	reads = &readRecorder{}
	reconcile.RecordGitHubReads(reads.record)
	due := time.Now()
	return func() {
		reconcile.leasedPass(ctx, leases, due)
		due = due.Add(ReconcileInterval)
	}, reads
}

type testPullRequestCloser func(context.Context, time.Time) error

func (close testPullRequestCloser) ClosePass(ctx context.Context, now time.Time) error {
	return close(ctx, now)
}

// If this test fails because it is brittle, delete it.
func TestAReconcilePassRunsTheCloseAfterTheHeadRefresh(t *testing.T) {
	t.Parallel()
	closeErr := errors.New("GitHub would not answer the close step")
	for _, tt := range []struct {
		name     string
		closeErr error
	}{
		{"close fails", closeErr},
		{"close succeeds", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			const number = 56
			const freshSHA = "5656565656565656565656565656565656565656"
			issue := seedHeadIssue(t, ctx, pool, number)
			seedUnreadHead(t, ctx, pool, number)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/56": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": number, "title": issue + ": the work", "state": "open",
						"head": map[string]any{
							"ref": "topic", "sha": freshSHA, "repo": map[string]any{"full_name": deliveryRepo},
						},
						"base": map[string]any{"ref": "main"},
					})
				},
				"GET /repos/acme/widgets/pulls/56/commits": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{})
				},
			})
			var calls []time.Time
			closer := testPullRequestCloser(func(ctx context.Context, now time.Time) error {
				calls = append(calls, now)
				head := readHead(t, ctx, pool, deliveryRepo, number)
				if head.HeadSHA != freshSHA || head.CheckedAt == nil || !head.CheckedAt.Equal(now.Truncate(time.Microsecond)) {
					t.Errorf("at ClosePass, head = %q, checked_at = %v; want %q and the pass time %v",
						head.HeadSHA, head.CheckedAt, freshSHA, now)
				}
				return tt.closeErr
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ClosePullRequests(closer)
			pass, reads := leasedReconciles(t, ctx, pool, reconcile)

			pass()

			if len(calls) != 1 {
				t.Fatalf("ClosePass called %d times, want once", len(calls))
			}
			wantSucceeded, wantCause := tt.closeErr == nil, ""
			if tt.closeErr != nil {
				wantCause = "close pull requests: " + tt.closeErr.Error()
			}
			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile ||
				got[0].succeeded != wantSucceeded || got[0].failure.Cause != wantCause {
				t.Fatalf("the pass recorded %+v, want one %s attempt with succeeded = %v, cause = %q",
					got, githubreads.DeliveryReconcile, wantSucceeded, wantCause)
			}
		})
	}
}

func TestEachLeasedReconcilePassRecordsItsAttemptAtReadingGitHub(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, linkTestPull(42, "feat: a widget"))
	})
	pass, reads := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()))

	pass()
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("a pass with no head to read recorded %+v, want nothing", got)
	}
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("the pass with nothing to read minted %d installation tokens, want none", mints)
	}

	seedUnreadHead(t, ctx, pool, 42)
	fake.answerInstallation("acme/widgets", http.StatusServiceUnavailable)
	pass()
	installation := "/repos/acme/widgets/installation"
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded ||
		!strings.Contains(got[0].failure.Cause, installation) || !strings.Contains(got[0].failure.Cause, "status 503") {
		t.Fatalf("the pass GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is that 503", got, githubreads.DeliveryReconcile)
	}

	fake.answerInstallation("acme/widgets", 0)
	pass()
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
		t.Fatalf("the pass GitHub answered recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.DeliveryReconcile)
	}
	if head := readHead(t, ctx, pool, deliveryRepo, 42); head.CheckedAt == nil || head.HeadSHA != "head-42" {
		t.Fatalf("after the pass GitHub answered, #42 is at %s, read at %v; want the head that GitHub answers", head.HeadSHA, head.CheckedAt)
	}
}

// If this test fails because it is brittle, delete it.
func TestALeasedReconcilePassRecordsAReadOfGitHubItGaveUpAsFailed(t *testing.T) {
	t.Parallel()
	answer := func(status int, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, message)
		}
	}
	for _, row := range []struct {
		name        string
		arrange     func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc
		succeeded   bool
		causeHas    []string
		causeStarts string
		kind        githubreads.Kind
		after       func(t *testing.T, ctx context.Context, pool *store.Pool)
	}{{
		name: "a pull request head whose re-read GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedUnreadHead(t, ctx, pool, 8)
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/8": answer(http.StatusUnprocessableEntity, "Validation Failed"),
			}
		},
		causeHas: []string{"re-read the head of acme/widgets PR #8", "422"},
		kind:     githubreads.Refused,
	}, {
		name: "a pull request head whose commit messages GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
			seedUnreadHead(t, ctx, pool, 9)
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/9": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": 9, "title": "Tidy the walk", "body": "", "html_url": "https://github.com/acme/widgets/pull/9",
						"state": "open", "merged": false, "updated_at": "2026-02-06T00:00:00Z",
						"head": map[string]any{
							"ref": "topic", "sha": "9999999999999999999999999999999999999999",
							"repo": map[string]any{"full_name": "acme/widgets"},
						},
						"base": map[string]any{"ref": "main"},
					})
				},
				"GET /repos/acme/widgets/pulls/9/commits": answer(http.StatusUnprocessableEntity, "Validation Failed"),
			}
		},
		causeHas: []string{"attribute the head of acme/widgets PR #9 without its commit messages", "422"},
		kind:     githubreads.Refused,
	}, {
		name: "a page GitHub answers 502 on every try",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedUnreadHead(t, ctx, pool, 12)
			return map[string]http.HandlerFunc{"GET /repos/acme/widgets/pulls/12": answer(http.StatusBadGateway, "Server Error")}
		},
		causeStarts: "GET ",
		causeHas:    []string{"/repos/acme/widgets/pulls/12", "status 502"},
		kind:        githubreads.NoAnswer,
	}, {
		name: "a page GitHub answers 502 once and then reads",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedUnreadHead(t, ctx, pool, 12)
			var asks atomic.Int32
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/12": func(w http.ResponseWriter, _ *http.Request) {
					if asks.Add(1) == 1 {
						answer(http.StatusBadGateway, "Server Error")(w, nil)
						return
					}
					mustEncode(t, w, linkTestPull(12, "feat: a widget"))
				},
			}
		},
		succeeded: true,
		after: func(t *testing.T, ctx context.Context, pool *store.Pool) {
			if head := readHead(t, ctx, pool, deliveryRepo, 12); head.CheckedAt == nil || head.HeadSHA != "head-12" {
				t.Fatalf("after the pass #12 is at %s, read at %v; want the head that GitHub answers at the second try", head.HeadSHA, head.CheckedAt)
			}
		},
	}, {
		name: "a pass whose only 404 is on a pull request of a deleted repository",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: "acme/gone", Number: 13, HeadSHA: sha("c"), HeadRef: "topic", BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatalf("store the head of the deleted repository's pull request: %v", err)
			}
			fake.answerInstallation("acme/gone", http.StatusNotFound)
			return nil
		},
		succeeded: true,
		after: func(t *testing.T, ctx context.Context, pool *store.Pool) {
			if head := readHead(t, ctx, pool, "acme/gone", 13); head.CheckedAt == nil {
				t.Fatal("the deleted repository's pull request is left unread, want it stamped so that no later pass asks for it")
			}
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var handlers map[string]http.HandlerFunc
			if row.arrange != nil {
				handlers = row.arrange(t, ctx, pool, fake)
			}
			answerGitHub(t, fake, handlers)
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			waits := clocktest.New(time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC))
			reconcile.clock = waits
			pass, reads := leasedReconciles(t, ctx, pool, reconcile)

			movePastPageRetries(t, waits, pass)

			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile {
				t.Fatalf("the pass recorded %+v, want one %s attempt", got, githubreads.DeliveryReconcile)
			}
			if row.after != nil {
				row.after(t, ctx, pool)
			}
			if row.succeeded {
				if !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
					t.Fatalf("the pass recorded %+v, want succeeded with no cause", got[0])
				}
				return
			}
			if got[0].succeeded {
				t.Fatal("the pass recorded succeeded, want failed")
			}
			if !strings.HasPrefix(got[0].failure.Cause, row.causeStarts) {
				t.Fatalf("the recorded cause %q does not begin with %q", got[0].failure.Cause, row.causeStarts)
			}
			if got[0].failure.Kind != row.kind {
				t.Errorf("the failure %q is recorded as %q, want %q", got[0].failure.Cause, got[0].failure.Kind, row.kind)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].failure.Cause, text) {
					t.Fatalf("the recorded cause %q does not name %q", got[0].failure.Cause, text)
				}
			}
		})
	}
}

func TestALeasedReconcilePassReadsACommitsPagePastOneMiB(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first, last := seedHeadIssue(t, ctx, pool, 20), seedHeadIssue(t, ctx, pool, 21)
	seedUnreadHead(t, ctx, pool, 20)
	fake := newFakeGitHub(t)
	firstPage := make([]string, 100)
	for i := range firstPage {
		firstPage[i] = "feat: a long step\n\n" + strings.Repeat("x", 20_000)
	}
	firstPage[99] += "\n\n" + first
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"GET /repos/acme/widgets/pulls/20": func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, mergedPullOfNoIssue(20)) },
		"GET /repos/acme/widgets/pulls/20/commits": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				githubtest.LinkNextPage(w, r, 2)
				encodeCommitPage(t, w, firstPage)
				return
			}
			encodeCommitPage(t, w, []string{"fix: the last step of " + last})
		},
	})
	pass, reads := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newHoldingClient(), events.NewBroker(), NewAttributor()))

	pass()

	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
		t.Fatalf("the pass recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.DeliveryReconcile)
	}
	keys, err := storedCommitKeys(ctx, pool, deliveryRepo, 20, "head-20", "main", testPullRequestID(deliveryRepo, 20))
	if err != nil || keys == nil || !slices.Equal(slices.Sorted(slices.Values(keys.keys)), []string{first, last}) {
		t.Fatalf("#20 after the pass: its commits name %+v, %v; want %s and %s, the issues of both pages", keys, err, first, last)
	}
	if head := readHead(t, ctx, pool, deliveryRepo, 20); head.CheckedAt == nil || head.AttributionSource != string(sourceCommitMessage) {
		t.Fatalf("#20 after the pass is attributed from %q, read at %v; want it read and attributed from its commit messages", head.AttributionSource, head.CheckedAt)
	}
}

// If this test fails because it is brittle, delete it.
func TestALeasedReconcilePassAttributesAHeadWhoseCommitsPageIsPastItsLimitToNobody(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 23)
	seedUnreadHead(t, ctx, pool, 22)
	seedUnreadHead(t, ctx, pool, 23)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"GET /repos/acme/widgets/pulls/22": func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, mergedPullOfNoIssue(22)) },
		"GET /repos/acme/widgets/pulls/22/commits": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, strings.Repeat("x", commitPageLimit+1))
		},
		"GET /repos/acme/widgets/pulls/23": func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, mergedPullOfNoIssue(23)) },
		"GET /repos/acme/widgets/pulls/23/commits": func(w http.ResponseWriter, _ *http.Request) {
			encodeCommitPage(t, w, []string{"fix: a step of " + issue})
		},
	})
	pass, reads := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newHoldingClient(), events.NewBroker(), NewAttributor()))

	pass()

	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded {
		t.Fatalf("the pass recorded %+v, want one failed %s attempt", got, githubreads.DeliveryReconcile)
	}
	for _, text := range []string{"/repos/acme/widgets/pulls/22/commits", fmt.Sprintf("exceeds the %d-byte limit", commitPageLimit)} {
		if !strings.Contains(got[0].failure.Cause, text) {
			t.Fatalf("the recorded cause %q does not name %q", got[0].failure.Cause, text)
		}
	}
	if large := readHead(t, ctx, pool, deliveryRepo, 22); large.HeadSHA != "head-22" || large.State != "merged" || large.CheckedAt == nil || large.IssueKey != nil {
		t.Fatalf("#22, whose page is past the limit, is %+v; want GitHub's merged head stored as read and attributed to nobody", large)
	}
	if read := readHead(t, ctx, pool, deliveryRepo, 23); read.IssueKey == nil || *read.IssueKey != issue || read.AttributionSource != string(sourceCommitMessage) {
		t.Fatalf("#23 after the pass is %+v; want it attributed to %s from its commit messages: the pass does not stop on #22", read, issue)
	}
}

func mergedPullOfNoIssue(number int) map[string]any {
	pull := linkTestPull(number, "feat: a widget")
	pull["state"], pull["merged"], pull["merged_at"] = "closed", true, pull["updated_at"]
	pull["merge_commit_sha"] = fmt.Sprintf("%040d", number)
	return pull
}

func encodeCommitPage(t *testing.T, w http.ResponseWriter, messages []string) {
	t.Helper()
	commits := make([]map[string]any, len(messages))
	for i, message := range messages {
		commits[i] = map[string]any{"commit": map[string]any{"message": message}}
	}
	mustEncode(t, w, commits)
}

func seedUnreadHead(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "cccccccccccccccccccccccccccccccccccccccc",
		HeadRef: "topic", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatalf("store the head of #%d: %v", number, err)
	}
}
