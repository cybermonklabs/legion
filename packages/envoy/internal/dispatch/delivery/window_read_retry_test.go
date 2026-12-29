package delivery

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestATransientReviewFailureIsRetried(t *testing.T) {
	t.Parallel()
	testWindowHTTPRetry(t, "/graphql", "pullRequest(number:$number)", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) windowRetryProbe {
		fake.pulls[0] = withReviewPage(fake.pulls[0], windowMorePages())
		fake.nextReviews = map[int][]any{7: {map[string]any{
			"databaseId": 70, "state": "APPROVED", "submittedAt": "2026-01-02T00:00:00Z",
			"author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-7"},
		}}}
		return windowRetryProbe{verify: func() { requireWindowReview(t, r, "bob") }}
	})
}

func TestWindowGitHubFactReadsRetryGatewayFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path, query string
		prepare           func(*testing.T, *WindowReconcile, *windowTestGitHub) windowRetryProbe
	}{
		{name: "queue-and-default-branch", path: "/graphql", query: "mergeQueue"},
		{name: "branch-rules", path: "/repos/acme/widgets/rules/branches/main"},
		{name: "open-list", path: "/graphql", query: "pullRequests(states:OPEN"},
		{name: "installation-lookup", path: "/repos/acme/widgets/installation"},
		{name: "retained-batch", path: "/graphql", query: "p0:pullRequest(number:$n0)", prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) windowRetryProbe {
			r.WithEveryPullRequest([]string{"acme/widgets"})
			fake.direct[7], fake.pulls = fake.pulls[0], nil
			return windowRetryProbe{verify: func() { requireWindowReview(t, r, "alice") }}
		}},
		{name: "mergeability-repair", path: "/graphql", query: "{number state headRefOid baseRefName mergeable}", prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) windowRetryProbe {
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.direct[7] = windowTestPull(7, "main")
			fake.direct[7]["mergeable"] = "MERGEABLE"
			fake.mu.Unlock()
			return windowRetryProbe{
				read: func() error {
					return r.readMergeableTargets(t.Context(), windowRepo{"acme/widgets", "acme", "widgets"},
						[]windowMergeableTarget{{repo: "acme/widgets", number: 7, head: "head-7", base: "main"}}, &windowPassCost{})
				},
				verify: func() {
					if facts := windowFactsOf(t, r, 7).Facts; facts == nil || facts.Mergeable != "MERGEABLE" {
						t.Fatalf("mergeability repair did not record the returned answer: %+v", facts)
					}
				},
			}
		}},
		{name: "code-owners", path: "/graphql", query: "root:object", prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub) windowRetryProbe {
			var owners WindowCodeOwners
			return windowRetryProbe{
				read: func() (err error) {
					owners, err = r.readCodeOwnersFile(t.Context(), windowRepo{"acme/widgets", "acme", "widgets"}, "base", &windowPassCost{})
					return err
				},
				answer: func(w http.ResponseWriter) {
					mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{
						"root": map[string]any{"oid": "base"}, "a": map[string]any{"__typename": "Blob", "text": "* @alice"},
					}}})
				},
				verify: func() {
					if owners.Content != "* @alice" {
						t.Fatalf("CODEOWNERS content = %q, want * @alice", owners.Content)
					}
				},
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) { testWindowHTTPRetry(t, row.path, row.query, row.prepare) })
	}
}

type windowRetryProbe struct {
	read   func() error
	answer func(http.ResponseWriter)
	verify func()
}

func testWindowHTTPRetry(t *testing.T, path, query string, prepare func(*testing.T, *WindowReconcile, *windowTestGitHub) windowRetryProbe) {
	t.Helper()
	for _, row := range []struct {
		name  string
		codes []int
		want  int
	}{
		{"gateway-timeouts", []int{http.StatusBadGateway, http.StatusGatewayTimeout}, 3},
		{"forbidden", []int{http.StatusForbidden}, 1},
		{"exhausted", []int{http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			var attempts int
			r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			var probe windowRetryProbe
			if prepare != nil {
				probe = prepare(t, r, fake)
			}
			if probe.read == nil {
				probe.read = func() error { return r.Pass(t.Context()) }
			}
			fake.mu.Lock()
			fake.reply = func(w http.ResponseWriter, gotPath, gotQuery string) bool {
				if gotPath != path || !strings.Contains(gotQuery, query) {
					return false
				}
				attempts++
				if attempts <= len(row.codes) {
					w.WriteHeader(row.codes[attempts-1])
					return true
				}
				if probe.answer != nil {
					probe.answer(w)
					return true
				}
				return false
			}
			fake.mu.Unlock()
			var waits []time.Duration
			var wantWait time.Duration
			if row.want == 3 {
				waits = []time.Duration{time.Second, 2 * time.Second}
				wantWait = 3 * time.Second
			}
			err := callPastPageRetries(t, r, probe.read, waits...)
			fake.mu.Lock()
			got := attempts
			fake.mu.Unlock()
			if wantErr := row.name != "gateway-timeouts"; got != row.want || (err != nil) != wantErr {
				t.Fatalf("read %s (%s) tried %d times and returned %v; want %d attempts and error=%t", path, query, got, err, row.want, wantErr)
			}
			if elapsed := r.clock.Now().Sub(windowTestStart); elapsed != wantWait {
				t.Fatalf("retry waits took %s on the clock, want %s", elapsed, wantWait)
			}
			if err == nil && probe.verify != nil {
				probe.verify()
			}
		})
	}
}

func requireWindowReview(t *testing.T, r *WindowReconcile, reviewer string) {
	t.Helper()
	p := windowFactsOf(t, r, 7)
	if p.Facts == nil || slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#7's reviews were not read: %+v", p.Facts)
	}
	if !slices.ContainsFunc(p.Reviews, func(review PullRequestReview) bool { return review.Reviewer == reviewer }) {
		t.Fatalf("#7's reviews = %+v, want the review from %s", p.Reviews, reviewer)
	}
}

type windowLegacyRead func() (cistore.State, bool, error)

func (read windowLegacyRead) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return read()
}

func TestWindowLegacyCIReadRetriesTimeouts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		failure error
		want    int
	}{
		{"timeout", context.DeadlineExceeded, 2},
		{"refused", errors.New("permission denied"), 1},
		{"absent", nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			attempts := 0
			r, _ := newWindowTestReconcile(t, nil)
			if err := cievents.SetServing(t.Context(), r.pool, 0, false); err != nil {
				t.Fatal(err)
			}
			r.WithLegacyCI(windowLegacyRead(func() (cistore.State, bool, error) {
				attempts++
				if attempts == 2 {
					return cistore.State{Checks: map[string]cistore.Check{"ci-ok": {
						Status: "completed", Conclusion: "success", CheckRunID: 1, AppID: "15368",
						StartedAt: windowRunStart.Format(time.RFC3339),
					}}}, true, nil
				}
				return cistore.State{}, false, row.failure
			}))
			var waits []time.Duration
			if row.want == 2 {
				waits = []time.Duration{time.Second}
			}
			if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }, waits...); err != nil {
				t.Fatal(err)
			}
			if attempts != row.want {
				t.Fatalf("CI record read tried %d times, want %d", attempts, row.want)
			}
			facts := windowFactsOf(t, r, 7).Facts
			if facts == nil {
				t.Fatal("#7 has no facts")
			}
			if row.name == "timeout" {
				if facts.ChecksHead != "head-7" || !slices.Contains(facts.PassedChecks, "ci-ok") || slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
					t.Fatalf("#7's checks after a timeout and a successful read: %+v", facts)
				}
			} else if !slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
				t.Fatalf("#7's checks did not stay unread: %+v", facts)
			}
		})
	}
}

func TestALegacyCIObservationStaysWhereItsReasonsCannotBeCleared(t *testing.T) {
	t.Parallel()
	const heldReason = "checks@other-head"
	r, _ := newWindowTestReconcile(t, nil)
	if err := cievents.SetServing(t.Context(), r.pool, 0, false); err != nil {
		t.Fatal(err)
	}
	known := false
	r.WithLegacyCI(windowLegacyRead(func() (cistore.State, bool, error) { return cistore.State{}, known, nil }))
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	observed := func() bool {
		t.Helper()
		var stored bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select from pull_request_window_checks
			where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7' and not unread)`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	if observed() {
		t.Fatal("control: a pass whose CI read found no record stored an observation of #7's checks")
	}
	for _, statement := range []string{
		`update pull_request_window_facts set unread_causes = coalesce(unread_causes, '{}') || jsonb_build_object('` + heldReason + `', 'an earlier read failed')
			where repo = 'acme/widgets' and number = 7`,
		`create function refuse_clearing() returns trigger language plpgsql as $$ begin raise exception 'the reason is held'; end; $$`,
		`create trigger refuse_clearing before update on pull_request_window_facts
			for each row when (old.unread_causes ? '` + heldReason + `' and not coalesce(new.unread_causes ? '` + heldReason + `', false))
			execute function refuse_clearing()`,
	} {
		if _, err := r.pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	fence, err := duty.AdvanceGeneration(t.Context(), r.pool, windowReconcileLease)
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := duty.WithFence(t.Context(), fence)
	t.Cleanup(end)
	known = true
	if err := r.readChecks(ctx, repo, 7, "head-7", &windowPassCost{}); err == nil || !strings.Contains(err.Error(), "the reason is held") {
		t.Fatalf("the read whose clearing is refused answered %v, want the refusal", err)
	}
	if storedUnreadCause(t, r, 7, heldReason) == nil {
		t.Fatal("control: the refused clearing cleared the reason")
	}
	if !observed() {
		t.Fatal("the observation of #7's checks went with the reasons that could not be cleared")
	}
}

func TestWindowStoredCIReadLeavesTimeoutUnreadWithoutRetrying(t *testing.T) {
	t.Parallel()
	attempts := 0
	ci := &windowTestCI{err: context.DeadlineExceeded, during: func() { attempts++ }}
	r, _ := newWindowTestReconcile(t, ci)
	if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	if facts := windowFactsOf(t, r, 7).Facts; attempts != 1 || facts == nil || !slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
		t.Fatalf("after a stored CI read timed out: %d reads, facts %+v; want one read and unread checks", attempts, facts)
	}
}
