package delivery

import (
	"fmt"
	"sync"
	"testing"
)

// recordWindowApproval records author's submitted approval of acme/widgets#number at its head, as
// review id, through the intake.
func recordWindowApproval(t *testing.T, r *WindowReconcile, author string, number, id int) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"%d","head_sha":"head-%d","author":%q,"review_id":"%d","state":"approved","commit_id":"head-%d","submitted_at":"2026-01-01T00:%02d:00Z"}`,
		number, number, author, id, number, id%60)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
		t.Fatal(err)
	}
}

// A newer event fences the list's write. A retained subject then gets a fresh
// direct read during the same pass; a nonretained subject does not.
func TestAFencedListWriteOnlyRereadsRetainedSubjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		decision any
		retained bool
	}{
		{"approved", "APPROVED", true},
		{"no review decision", nil, true},
		{"no readiness observation", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			fixture := readinessTestPull("MERGEABLE", "base")
			fixture["reviewDecision"] = row.decision
			fake.pulls = []map[string]any{fixture}
			if row.retained {
				primeReadiness(t, r)
				want := row.decision
				if want == nil {
					want = "NONE"
				}
				if got := readGitHubReadinessTest(t, r)["review"]; got != want {
					t.Fatalf("setup: readiness review = %v, want %v", got, want)
				}
			} else if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}

			// The listed pull is not a draft; the concurrent event is. Only the
			// newer, directly read observation also knows that the pull is stacked.
			fresh := windowTestPull(7, "main")
			fresh["reviewDecision"], fresh["isDraft"] = row.decision, true
			fresh["stack"] = map[string]any{"number": 80, "baseRefName": "main"}
			fake.direct[7] = fresh
			fake.beforeList = sync.OnceFunc(func() {
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"7","head_sha":"head-7"}`); err != nil {
					t.Error(err)
				}
			})
			before := fake.directReads
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			var draft bool
			var stack int
			if err := r.pool.QueryRow(t.Context(), `select draft, coalesce(stack_number, 0)
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&draft, &stack); err != nil {
				t.Fatal(err)
			}
			wantReads, wantStack := 0, 0
			if row.retained {
				wantReads, wantStack = 1, 80
			}
			if got := fake.directReads - before; !draft || stack != wantStack || got != wantReads {
				t.Fatalf("after fenced list: draft=%t stack=%d direct reads=%d; want draft=true stack=%d direct reads=%d", draft, stack, got, wantStack, wantReads)
			}
		})
	}
}

// A dismissal invalidates the observed approval immediately. A refused
// targeted read must not restore it; the next complete readiness sweep can
// record GitHub's answer even though it is no longer an approving decision.
func TestARefusedReadinessRepairLeavesADismissedApprovalUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	requireReview := func(step, want string) {
		t.Helper()
		got := readGitHubReadinessTest(t, r)["review"]
		if got != want {
			t.Fatalf("%s: observed review=%v, want %q", step, got, want)
		}
	}
	requireReview("setup", "APPROVED")
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	body := windowReviewBody(7, 701, "bob", "dismissed", "head-7", "head-7", "2026-09-03T12:03:00Z")
	body["action"] = "dismissed"
	wake := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	event := windowBodyEnvelope(t, "dismissed", "pr.7.review", "pull_request_review", body)
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatal(err)
	}
	nextNotification(t, wake, "the committed dismissal's refresh wake")
	requireReview("dismissal before repair", "")
	fake.directRefused = true
	if _, err := r.refreshGitHubReadiness(ctx); err == nil {
		t.Fatal("the refused readiness repair reported success")
	}
	requireReview("after refusal", "")

	pull := readinessTestPull("MERGEABLE", "base")
	pull["reviewDecision"] = "REVIEW_REQUIRED"
	fake.directRefused = false
	fake.pulls, fake.direct[7] = []map[string]any{pull}, pull
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	requireReview("after the sweep", "REVIEW_REQUIRED")
}
