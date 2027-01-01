package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

func readinessDismissal(t *testing.T) *contracts.Envelope {
	t.Helper()
	return readinessDismissalAt(t, "head-7", "head-7")
}

func readinessDismissalAt(t *testing.T, commit, head string) *contracts.Envelope {
	t.Helper()
	body := windowReviewBody(7, 701, "alice", "dismissed", commit, head, "2026-09-03T12:00:00Z")
	body["action"] = "dismissed"
	body["review"].(map[string]any)["node_id"] = "review-701"
	return windowBodyEnvelope(t, "dismissed-701", "pr.7.review", "pull_request_review", body)
}

func readinessIntake(t *testing.T, r *WindowReconcile) *Intake {
	t.Helper()
	return &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
}

// approvedReadiness gives a reconcile whose first read of #7 stored GitHub's APPROVED under a rule
// that requires one approval.
func approvedReadiness(t *testing.T) (*WindowReconcile, *windowTestGitHub, map[string]any) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["reviewDecision"] = "APPROVED"
	fake.readinessBranchRules = []any{map[string]any{"ruleset_id": 71, "type": "pull_request",
		"parameters": map[string]any{"required_approving_review_count": 1}}}
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r)["review"]; got != "APPROVED" {
		t.Fatalf("setup: the first read stored the review %v, want APPROVED", got)
	}
	return r, fake, pull
}

func readinessBranchRule(context string) map[string]any {
	return map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": context, "integration_id": 15368}}}}
}

func readinessCheckRollup(sha, name, state, conclusion string, id int64) map[string]any {
	return map[string]any{"commit": map[string]any{"oid": sha},
		"contexts": map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{map[string]any{"__typename": "CheckRun", "id": "run", "databaseId": id, "name": name,
				"status": state, "conclusion": conclusion, "checkSuite": map[string]any{"app": map[string]any{"databaseId": 15368}}}}}}
}

// GitHub keeps an approval at an earlier commit across pushes, so its dismissal matters whichever
// head the event names: a later head the record has not seen yet, or an earlier head when the
// event arrives after a later push. The dismissal makes the review fact unread as one that names
// the head does, and the next read takes GitHub's decision.
//
// Fails where a dismissal that names another head leaves the stored decision standing.
func TestADismissalWhoseEventNamesAnotherHeadIsHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, head string }{
		{"control: the event names the recorded head", "head-7"},
		{"the event names a later head", "head-8"},
		{"the event names an earlier head", "head-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake, pull := approvedReadiness(t)
			if _, err := readinessIntake(t, r).route(ctx, nil, readinessDismissalAt(t, "approved-7", tc.head)); err != nil {
				t.Fatal(err)
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
				t.Fatalf("the dismissal left the review fact %v, want it unread until the next read", got)
			}
			fake.mu.Lock()
			pull["reviewDecision"] = "REVIEW_REQUIRED"
			fake.mu.Unlock()
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("the read after the dismissal: %v", err)
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != "REVIEW_REQUIRED" {
				t.Fatalf("the read after the dismissal stored the review %v, want GitHub's REVIEW_REQUIRED", got)
			}
		})
	}
}
func TestReadinessFenceCoversEventsBeforeTheFirstObservation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"dismissal"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(fake.pulls[0])
			if err != nil {
				t.Fatal(err)
			}
			var p windowGitHubPull
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
			// A read keeps the rules read before its facts (readReadinessBatch).
			cost := &windowPassCost{}
			r.readinessRules(ctx, scope, "main", cost)
			started, err := r.windowClock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			o := r.githubReadiness(ctx, scope, p, started, cost)
			if o == nil || o.Review != "APPROVED" || o.Rules == nil {
				t.Fatalf("the pending first read must be positive: %+v", o)
			}
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			e := readinessDismissal(t)
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			if _, err := r.storeReadinessSubject(ctx, scope, p, started, o); err != nil {
				t.Fatal(err)
			}
			var positive bool
			if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness->>'review' = 'APPROVED'
				and github_readiness->'rules' <> 'null'::jsonb, false) from pull_request_window_facts
				where repo='acme/widgets' and number=7`).Scan(&positive); err != nil || positive {
				t.Fatalf("%s accepted a positive first read that began before the event: positive=%t, err=%v", kind, positive, err)
			}
		})
	}
}

// A review event, a dismissal, an approval or a change request, makes the pull request's review fact
// unread, and a read proves the event by its order alone (spec v190: "The reader reads no review,
// CODEOWNERS file or team"): a read of #7 that started before the event's receipt stores nothing,
// and the next read, which started after it, stores GitHub's review decision as GitHub answers it
// then. In dismissal_of_one_of_two, GitHub still approves #7 after Alice's dismissal, as Bob's
// approval stands: the read after the event takes that APPROVED with no read of the review.
//
// Fails where a read needs a read of the review itself, its node or the pull request's reviews, to
// take GitHub's decision after a review event, or where a read that started before the event stores
// its decision.
func TestTheReadAfterAReviewEventTakesGitHubsDecision(t *testing.T) {
	t.Parallel()
	dismissal := func(t *testing.T) *contracts.Envelope { return readinessDismissal(t) }
	review := func(state string) func(*testing.T) *contracts.Envelope {
		return func(t *testing.T) *contracts.Envelope {
			body := windowReviewBody(7, 702, "bob", state, "head-7", "head-7", "2026-09-03T12:05:00Z")
			body["review"].(map[string]any)["node_id"] = "review-702"
			return windowBodyEnvelope(t, state+"-702", "pr.7.review", "pull_request_review", body)
		}
	}
	for _, tc := range []struct {
		name, before, after string
		event               func(*testing.T) *contracts.Envelope
	}{
		{"dismissal", "APPROVED", "REVIEW_REQUIRED", dismissal},
		{"dismissal_of_one_of_two", "APPROVED", "APPROVED", dismissal},
		{"approval", "REVIEW_REQUIRED", "APPROVED", review("approved")},
		{"change_request", "APPROVED", "CHANGES_REQUESTED", review("changes_requested")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			pull := readinessTestPull("MERGEABLE", "base")
			pull["reviewDecision"] = tc.before
			pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok"), map[string]any{"ruleset_id": 71, "type": "pull_request",
				"parameters": map[string]any{"required_approving_review_count": 1}}}
			fake.pulls = []map[string]any{pull}
			primeReadiness(t, r)
			if got := readGitHubReadinessTest(t, r)["review"]; got != tc.before {
				t.Fatalf("setup: the first read stored the review %v, want %s", got, tc.before)
			}
			// A read of #7 that starts before the event's receipt, with GitHub's answer of then.
			fake.mu.Lock()
			raw, err := json.Marshal(pull)
			fake.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			var early windowGitHubPull
			if err := json.Unmarshal(raw, &early); err != nil {
				t.Fatal(err)
			}
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
			started, err := r.windowClock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readinessIntake(t, r).route(ctx, nil, tc.event(t)); err != nil {
				t.Fatal(err)
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
				t.Fatalf("the %s left the review fact %v, want it unread until a read that started after it", tc.name, got)
			}
			if _, err := r.storeReadinessSubjects(ctx, scope, []windowReadinessSubject{{pull: early, started: started}}, &windowPassCost{}); err != nil {
				t.Fatal(err)
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
				t.Fatalf("a read that started before the %s stored its review %v", tc.name, got)
			}
			fake.mu.Lock()
			pull["reviewDecision"] = tc.after
			fake.mu.Unlock()
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("the read after the %s: %v", tc.name, err)
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != tc.after {
				t.Fatalf("the read after the %s stored the review %v, want GitHub's %s", tc.name, got, tc.after)
			}
		})
	}
}

// readinessReviewEvent is GitHub's pull_request_review event of #7's review id by reviewer, in state
// (approved, changes_requested, or dismissed for the review's dismissal), submitted at submittedAt,
// where GitHub names head as #7's head. readinessReviewEventBy gives the reviewer a GitHub node ID.
func readinessReviewEvent(t *testing.T, id int64, reviewer, state, head, submittedAt string) *contracts.Envelope {
	t.Helper()
	return readinessReviewEventBy(t, id, reviewer, "", state, head, submittedAt)
}

func readinessReviewEventBy(t *testing.T, id int64, reviewer, reviewerNode, state, head, submittedAt string) *contracts.Envelope {
	t.Helper()
	body := windowReviewBody(7, id, reviewer, state, head, head, submittedAt)
	review := body["review"].(map[string]any)
	review["node_id"] = fmt.Sprintf("review-%d", id)
	if reviewerNode != "" {
		review["user"].(map[string]any)["node_id"] = reviewerNode
	}
	if state == "dismissed" {
		body["action"] = "dismissed"
	}
	return windowBodyEnvelope(t, fmt.Sprintf("%s-%d-%s-%s", state, id, head, reviewer), "pr.7.review", "pull_request_review", body)
}

// reviewAfter delivers events and then runs a sweep, in which GitHub answers #7's review decision
// APPROVED, as a decision that lags a change request does. It answers the review fact the sweep
// stored and the sweep's error.
func reviewAfter(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, events ...*contracts.Envelope) (any, error) {
	t.Helper()
	for _, e := range events {
		if _, err := readinessIntake(t, r).route(t.Context(), nil, e); err != nil {
			t.Fatal(err)
		}
	}
	reads := readinessReadsOfSeven(fake)
	err := r.sweepGitHubReadiness(t.Context())
	if readinessReadsOfSeven(fake) == reads {
		t.Fatal("the sweep did not read #7, so no read was checked")
	}
	return readGitHubReadinessTest(t, r)["review"], err
}

func primedReviewReadiness(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	return r, fake
}

// wantReviewHeld fails the test unless the sweep after a change request left the review fact
// unread and #7 uncovered (an error).
func wantReviewHeld(t *testing.T, step string, review any, err error) {
	t.Helper()
	if review != "" || err == nil {
		t.Fatalf("%s: the read, GitHub answering APPROVED, stored the review %v (sweep error %v); want it unread and #7 uncovered", step, review, err)
	}
}

func wantReviewTaken(t *testing.T, step string, review any, err error) {
	t.Helper()
	if review != "APPROVED" || err != nil {
		t.Fatalf("%s: the read stored the review %v (sweep error %v); want GitHub's APPROVED", step, review, err)
	}
}

// A change request stands until an event of its reviewer lifts it: the dismissal of the change
// request lifts it, and a read after the dismissal takes GitHub's APPROVED. The dismissal of an
// earlier review of the same reviewer, one GitHub took before the change request, lifts nothing.
// Reviewers' logins are compared in any case.
//
// Fails where a read after a change request stores GitHub's APPROVED, where the dismissal of the
// change request does not lift it, or where the dismissal of an earlier review does.
func TestADismissalOfAChangeRequestLiftsItsHold(t *testing.T) {
	t.Parallel()
	t.Run("the_change_request", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewHeld(t, "after Bob's change request", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "Bob", "dismissed", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewTaken(t, "after the dismissal of Bob's change request", review, err)
	})
	t.Run("an_earlier_review", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 700, "bob", "approved", "head-7", "2026-09-03T12:02:00Z"))
		wantReviewTaken(t, "setup: after Bob's approval", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewHeld(t, "after Bob's change request", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 700, "bob", "dismissed", "head-7", "2026-09-03T12:02:00Z"))
		wantReviewHeld(t, "after the dismissal of Bob's earlier approval", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "dismissed", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewTaken(t, "control: after the dismissal of Bob's change request", review, err)
	})
}

// Each reviewer's change request stands on its own: after Bob's change request is lifted, Carol's
// later change request holds, Bob's own approval lifts nothing of hers, and her approval lifts it.
//
// Fails where one reviewer's event lifts another reviewer's change request, or where a change request
// after an earlier one was lifted does not hold.
func TestALaterChangeRequestOfAnotherReviewerHoldsOnItsOwn(t *testing.T) {
	t.Parallel()
	r, fake := primedReviewReadiness(t)
	review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
	wantReviewHeld(t, "after Bob's change request", review, err)
	review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "dismissed", "head-7", "2026-09-03T12:03:00Z"))
	wantReviewTaken(t, "after the dismissal of Bob's change request", review, err)
	review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "carol", "changes_requested", "head-7", "2026-09-03T12:05:00Z"))
	wantReviewHeld(t, "after Carol's change request", review, err)
	review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 703, "bob", "approved", "head-7", "2026-09-03T12:06:00Z"))
	wantReviewHeld(t, "after Bob's approval", review, err)
	review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 704, "carol", "approved", "head-7", "2026-09-03T12:07:00Z"))
	wantReviewTaken(t, "after Carol's approval", review, err)
}

// A change request fails closed: with no event of its reviewer, no later read lifts it, however
// much time passes and however often the readiness repair and the sweep read #7 while GitHub
// answers APPROVED. The reviewer's own approval lifts it, so the hold does not block for ever.
//
// Fails where time or repeated reads lift a change request, or where its reviewer's approval does not.
func TestAChangeRequestHoldsUntilAnEventOfItsReviewerLiftsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
	wantReviewHeld(t, "after Bob's change request", review, err)
	for round := range 3 {
		clk.Advance(2 * time.Hour)
		reads := readinessReadsOfSeven(fake)
		_, _ = r.refreshGitHubReadiness(ctx)
		if readinessReadsOfSeven(fake) == reads {
			t.Fatalf("round %d: the readiness repair two hours on did not read #7, whose read stayed uncovered", round+1)
		}
		if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
			t.Fatalf("round %d: the repair's read with no event of Bob's stored the review %v; want it unread", round+1, got)
		}
		review, err := reviewAfter(t, r, fake)
		wantReviewHeld(t, fmt.Sprintf("round %d, the sweep with no event of Bob's", round+1), review, err)
	}
	review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "bob", "approved", "head-7", "2026-09-03T12:04:00Z"))
	wantReviewTaken(t, "control: after Bob's approval", review, err)
}

// GitHub keeps a change request across pushes, so a change request holds whichever head the pull
// request moves to: one made before a push holds at the new head, and one whose event names an
// earlier head, as a delivery after a later push does, holds too. The reviewer's approval at the new
// head lifts it.
//
// Fails where a read at a new head, or the facts' move to it, drops a change request, or where a
// change request whose event names an earlier head holds nothing.
func TestAChangeRequestStandsAcrossAPush(t *testing.T) {
	t.Parallel()
	push := pushReadinessHead
	t.Run("a_request_before_the_push", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewHeld(t, "after Bob's change request", review, err)
		push(t, r, fake, "head-8")
		review, err = reviewAfter(t, r, fake)
		wantReviewHeld(t, "the read at the new head", review, err)
		if got := readGitHubReadinessTest(t, r)["head"]; got != "head-8" {
			t.Fatalf("the read at the new head stored the facts of %v, want head-8", got)
		}
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "bob", "approved", "head-8", "2026-09-03T12:05:00Z"))
		wantReviewTaken(t, "control: after Bob's approval at the new head", review, err)
	})
	t.Run("a_request_that_names_an_earlier_head", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		push(t, r, fake, "head-8")
		review, err := reviewAfter(t, r, fake)
		wantReviewTaken(t, "setup: the read at the new head", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewHeld(t, "after Bob's change request that names head-7", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "bob", "approved", "head-8", "2026-09-03T12:05:00Z"))
		wantReviewTaken(t, "control: after Bob's approval at the new head", review, err)
	})
}

// pushReadinessHead moves #7 to head: GitHub answers it there, and its head rows and facts name it.
func pushReadinessHead(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, head string) {
	t.Helper()
	ctx := t.Context()
	fake.mu.Lock()
	pull := fake.pulls[0]
	pull["headRefOid"] = head
	pull["potentialMergeCommit"] = map[string]any{"oid": "test-merge-" + head, "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
	fake.mu.Unlock()
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set head_sha = $1 where lower(repo) = 'acme/widgets' and number = 7`, head); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set head_sha = $1 where repo = 'acme/widgets' and number = 7`, head); err != nil {
		t.Fatal(err)
	}
	var row, facts string
	if err := r.pool.QueryRow(ctx, `select (select string_agg(distinct head_sha, ',') from pull_request_heads
			where lower(repo) = 'acme/widgets' and number = 7),
		(select head_sha from pull_request_window_facts where repo = 'acme/widgets' and number = 7)`).Scan(&row, &facts); err != nil ||
		row != head || facts != head {
		t.Fatalf("setup: after the push #7's head rows are at %s and its facts at %s (%v), want %s", row, facts, err, head)
	}
}

// GitHub can deliver a reviewer's events out of order. An approval or a dismissal of the reviewer
// that arrives before an earlier change request of theirs is kept (review_lifts), so the change
// request, taken by GitHub no later than it, holds nothing: an approval before an earlier change
// request, a dismissal of the change request before the change request itself, and an approval whose
// event names an earlier head than the facts hold. A change request after the reviewer's approval
// still holds.
//
// Fails where an approval or dismissal that finds no change request is dropped, so the change
// request delivered after it holds with nothing left to lift it, or where the kept approval covers a
// later change request.
func TestAnApprovalDeliveredBeforeAnEarlierChangeRequestLeavesNoHold(t *testing.T) {
	t.Parallel()
	t.Run("an_approval_before_an_earlier_change_request", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "bob", "approved", "head-7", "2026-09-03T12:04:00Z"))
		wantReviewTaken(t, "after Bob's approval", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewTaken(t, "after Bob's earlier change request, delivered late", review, err)
	})
	t.Run("a_dismissal_before_its_change_request", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "dismissed", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewTaken(t, "after the dismissal of Bob's change request", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewTaken(t, "after the dismissed change request itself, delivered late", review, err)
	})
	t.Run("an_approval_that_names_an_earlier_head", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		pushReadinessHead(t, r, fake, "head-8")
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "bob", "approved", "head-7", "2026-09-03T12:04:00Z"))
		wantReviewTaken(t, "after Bob's approval that names head-7", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 701, "bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewTaken(t, "after Bob's earlier change request, delivered late", review, err)
	})
	t.Run("control_a_change_request_after_the_approval", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		review, err := reviewAfter(t, r, fake, readinessReviewEvent(t, 702, "bob", "approved", "head-7", "2026-09-03T12:04:00Z"))
		wantReviewTaken(t, "after Bob's approval", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 703, "bob", "changes_requested", "head-7", "2026-09-03T12:05:00Z"))
		wantReviewHeld(t, "after Bob's later change request", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEvent(t, 704, "bob", "approved", "head-7", "2026-09-03T12:06:00Z"))
		wantReviewTaken(t, "after Bob's approval after it", review, err)
	})
}

// A reviewer is the same reviewer by GitHub's node ID wherever both events carry one, and by login
// otherwise: after Bob renames himself Robert, Robert's approval lifts Bob's change request, and the
// approval of another user who took the login bob lifts nothing.
//
// Fails where reviewers match by login alone: the new bob lifts Bob's change request, and Robert's
// approval lifts nothing.
func TestAChangeRequestIsLiftedByItsReviewerWhateverTheirLogin(t *testing.T) {
	t.Parallel()
	r, fake := primedReviewReadiness(t)
	review, err := reviewAfter(t, r, fake, readinessReviewEventBy(t, 701, "bob", "node-bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
	wantReviewHeld(t, "after Bob's change request", review, err)
	review, err = reviewAfter(t, r, fake, readinessReviewEventBy(t, 702, "bob", "node-new-bob", "approved", "head-7", "2026-09-03T12:04:00Z"))
	wantReviewHeld(t, "after the approval of another user who took the login bob", review, err)
	review, err = reviewAfter(t, r, fake, readinessReviewEventBy(t, 703, "Robert", "node-bob", "approved", "head-7", "2026-09-03T12:05:00Z"))
	wantReviewTaken(t, "after the approval of Bob, renamed Robert", review, err)
}

// The fence of the release before this one (origin/main's window_github_readiness_events.go) keeps
// its change requests (change_requests) and dismissals in these forms.
type mainReadinessReviewRef struct {
	Node   string `json:"node"`
	Commit string `json:"commit"`
}

type mainReadinessApproval struct {
	mainReadinessReviewRef
	ID int64     `json:"id"`
	At time.Time `json:"at"`
}

type mainReadinessChangeRequest struct {
	mainReadinessReviewRef
	ID          int64                  `json:"id"`
	Reviewer    string                 `json:"reviewer"`
	ReviewerID  string                 `json:"reviewer_id,omitempty"`
	At          time.Time              `json:"at"`
	Replacement *mainReadinessApproval `json:"replacement,omitempty"`
}

type mainReadinessFence struct {
	Head       string                       `json:"head,omitempty"`
	Review     bool                         `json:"review,omitempty"`
	Dismissals []mainReadinessReviewRef     `json:"dismissals,omitempty"`
	Requests   []mainReadinessChangeRequest `json:"change_requests,omitempty"`
	Retry      bool                         `json:"retry,omitempty"`
	Retries    int                          `json:"retries,omitempty"`
}

// A change request that stands in the fence of the release before this one, at its deploy, holds as
// one this release recorded: a read's APPROVED stays unread. Only the reviewer's latest request
// counts, and one that the reviewer's later approval replaced, or whose dismissal the fence holds,
// seeds nothing. Once an approval of the reviewer lifts a seeded change request, this release stops
// writing the old fence's keys, so a later read does not seed it again.
//
// Fails where this release ignores the old fence's change requests, so a change request that stands
// at the deploy holds nothing, where a replaced or dismissed one seeds a hold, or where a lifted one
// comes back.
func TestAChangeRequestInTheFenceOfTheReleaseBeforeHolds(t *testing.T) {
	t.Parallel()
	at := func(clock string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, "2026-09-03T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	request := earlierReleaseRequest()
	seed := func(t *testing.T, fence mainReadinessFence) (*WindowReconcile, *windowTestGitHub) {
		t.Helper()
		return seedEarlierReleaseFence(t, fence)
	}
	oldKeys := func(t *testing.T, r *WindowReconcile) bool {
		t.Helper()
		var held bool
		if err := r.pool.QueryRow(t.Context(), `select coalesce(github_readiness_fence ?| array['change_requests', 'dismissals'], false)
			from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	t.Run("a_standing_request", func(t *testing.T) {
		t.Parallel()
		r, fake := seed(t, mainReadinessFence{Head: "head-7", Requests: []mainReadinessChangeRequest{request}})
		review, err := reviewAfter(t, r, fake)
		wantReviewHeld(t, "the read after the deploy", review, err)
	})
	t.Run("a_replaced_request", func(t *testing.T) {
		t.Parallel()
		replaced := request
		replaced.Replacement = &mainReadinessApproval{mainReadinessReviewRef: mainReadinessReviewRef{Node: "review-702", Commit: "head-7"},
			ID: 702, At: at("12:04:00")}
		r, fake := seed(t, mainReadinessFence{Head: "head-7", Requests: []mainReadinessChangeRequest{replaced}})
		review, err := reviewAfter(t, r, fake)
		wantReviewTaken(t, "the read after the deploy", review, err)
	})
	t.Run("a_dismissed_request", func(t *testing.T) {
		t.Parallel()
		r, fake := seed(t, mainReadinessFence{Head: "head-7", Requests: []mainReadinessChangeRequest{request},
			Dismissals: []mainReadinessReviewRef{request.mainReadinessReviewRef}})
		review, err := reviewAfter(t, r, fake)
		wantReviewTaken(t, "the read after the deploy", review, err)
	})
	t.Run("an_earlier_request_beside_a_replaced_latest_one", func(t *testing.T) {
		t.Parallel()
		earlier := request
		earlier.mainReadinessReviewRef, earlier.ID, earlier.At = mainReadinessReviewRef{Node: "review-700", Commit: "head-7"}, 700, at("12:01:00")
		latest := request
		latest.Replacement = &mainReadinessApproval{mainReadinessReviewRef: mainReadinessReviewRef{Node: "review-702", Commit: "head-7"},
			ID: 702, At: at("12:04:00")}
		r, fake := seed(t, mainReadinessFence{Head: "head-7", Requests: []mainReadinessChangeRequest{earlier, latest}})
		review, err := reviewAfter(t, r, fake)
		wantReviewTaken(t, "the read after the deploy", review, err)
	})
	t.Run("a_lifted_request_does_not_come_back", func(t *testing.T) {
		t.Parallel()
		r, fake := seed(t, mainReadinessFence{Head: "head-7", Requests: []mainReadinessChangeRequest{request}})
		review, err := reviewAfter(t, r, fake)
		wantReviewHeld(t, "the read after the deploy", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEventBy(t, 702, "bob", "node-bob", "approved", "head-7", "2026-09-03T12:04:00Z"))
		wantReviewTaken(t, "after Bob's approval", review, err)
		if oldKeys(t, r) {
			t.Fatal("the fence written after Bob's approval still holds the old fence's keys, which would seed the change request again")
		}
		review, err = reviewAfter(t, r, fake)
		wantReviewTaken(t, "a later read", review, err)
	})
}

// earlierReleaseRequest is Bob's change request 701 at 12:03, as the fence of the release before
// keeps it.
func earlierReleaseRequest() mainReadinessChangeRequest {
	return mainReadinessChangeRequest{mainReadinessReviewRef: mainReadinessReviewRef{Node: "review-701", Commit: "head-7"},
		ID: 701, Reviewer: "bob", ReviewerID: "node-bob", At: time.Date(2026, 9, 3, 12, 3, 0, 0, time.UTC)}
}

// seedEarlierReleaseFence primes #7 and stores fence, in the form of the release before, as #7's.
// GitHub lists reviews as #7's reviews, or where none is given, Bob's change request 701, standing.
func seedEarlierReleaseFence(t *testing.T, fence mainReadinessFence, reviews ...any) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := primedReviewReadiness(t)
	if len(reviews) == 0 {
		reviews = []any{gitHubReview(701, "bob", "node-bob", "CHANGES_REQUESTED", "12:03:00")}
	}
	fake.mu.Lock()
	fake.reviews = map[int][]any{7: reviews}
	fake.mu.Unlock()
	raw, err := json.Marshal(fence)
	if err != nil {
		t.Fatal(err)
	}
	if tag, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_fence = $1::jsonb
		where repo = 'acme/widgets' and number = 7`, string(raw)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("setup: store the old fence %s: %v (%d rows)", raw, err, tag.RowsAffected())
	}
	return r, fake
}

// gitHubReview is review id of #7 as GitHub lists it: by login, whose node ID is node, in state,
// submitted at clock on 2026-09-03.
func gitHubReview(id int64, login, node, state, clock string) map[string]any {
	return map[string]any{"id": fmt.Sprintf("review-%d", id), "databaseId": id, "state": state, "submittedAt": "2026-09-03T" + clock + "Z",
		"author": map[string]any{"__typename": "User", "login": login, "id": node}}
}

// reviewReads is how many reads of a pull request's reviews the fake GitHub has answered.
func reviewReads(fake *windowTestGitHub) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.reviewReads
}

// A change request seeded from the fence of the release before is not confirmed: that release lost
// track of some dismissals and approvals. At the pull request's next readiness read, Dispatch reads
// its reviews from GitHub once. GitHub showing the change request's review DISMISSED, or a later
// approval of its reviewer, by node ID and otherwise by login, lifts it, and the read takes GitHub's
// APPROVED. Otherwise it stands: an earlier approval of its reviewer, another reviewer's approval,
// and one of a user who took its reviewer's login lift nothing, and its reviewer's approval event
// still does. Once GitHub answered, no later read asks again; after a failed read, the next asks
// again. A change request from a live event asks GitHub for no review.
//
// Fails where a seeded change request stands whatever GitHub's reviews answer, where a review that
// is not its reviewer's later approval lifts it, where a read asks for reviews again after GitHub
// answered, or not again after a failed read, or where a live change request asks for reviews.
func TestASeededChangeRequestIsSettledByOneReadOfItsReviews(t *testing.T) {
	t.Parallel()
	standing := mainReadinessFence{Head: "head-7", Requests: []mainReadinessChangeRequest{earlierReleaseRequest()}}
	wantReads := func(t *testing.T, step string, fake *windowTestGitHub, want int) {
		t.Helper()
		if got := reviewReads(fake); got != want {
			t.Fatalf("%s: GitHub answered %d reads of #7's reviews, want %d", step, got, want)
		}
	}
	t.Run("a_dismissed_review", func(t *testing.T) {
		t.Parallel()
		r, fake := seedEarlierReleaseFence(t, standing, gitHubReview(701, "bob", "node-bob", "DISMISSED", "12:03:00"))
		review, err := reviewAfter(t, r, fake)
		wantReviewTaken(t, "the read after the deploy", review, err)
		wantReads(t, "the read after the deploy", fake, 1)
		review, err = reviewAfter(t, r, fake)
		wantReviewTaken(t, "the next read", review, err)
	})
	t.Run("a_later_approval_of_its_reviewer", func(t *testing.T) {
		t.Parallel()
		r, fake := seedEarlierReleaseFence(t, standing,
			gitHubReview(701, "bob", "node-bob", "CHANGES_REQUESTED", "12:03:00"),
			gitHubReview(702, "robert", "node-bob", "APPROVED", "12:04:00"))
		review, err := reviewAfter(t, r, fake)
		wantReviewTaken(t, "the read after Bob, renamed Robert, approved", review, err)
		wantReads(t, "the read after Bob, renamed Robert, approved", fake, 1)
	})
	t.Run("control_a_standing_review", func(t *testing.T) {
		t.Parallel()
		r, fake := seedEarlierReleaseFence(t, standing,
			gitHubReview(700, "bob", "node-bob", "APPROVED", "12:02:00"),
			gitHubReview(701, "bob", "node-bob", "CHANGES_REQUESTED", "12:03:00"),
			gitHubReview(703, "alice", "node-alice", "APPROVED", "12:05:00"),
			gitHubReview(704, "bob", "node-new-bob", "APPROVED", "12:06:00"))
		review, err := reviewAfter(t, r, fake)
		wantReviewHeld(t, "the read after the deploy", review, err)
		review, err = reviewAfter(t, r, fake)
		wantReviewHeld(t, "the next read", review, err)
		review, err = reviewAfter(t, r, fake, readinessReviewEventBy(t, 705, "bob", "node-bob", "approved", "head-7", "2026-09-03T12:07:00Z"))
		wantReviewTaken(t, "control: after Bob's approval event", review, err)
	})
	t.Run("a_read_that_answered_is_not_asked_again", func(t *testing.T) {
		t.Parallel()
		r, fake := seedEarlierReleaseFence(t, standing)
		review, err := reviewAfter(t, r, fake)
		wantReviewHeld(t, "the read after the deploy", review, err)
		wantReads(t, "the read after the deploy", fake, 1)
		review, err = reviewAfter(t, r, fake)
		wantReviewHeld(t, "the next read", review, err)
		wantReads(t, "the next read", fake, 1)
	})
	t.Run("control_a_live_change_request_reads_no_review", func(t *testing.T) {
		t.Parallel()
		r, fake := primedReviewReadiness(t)
		fake.mu.Lock()
		fake.reviews = map[int][]any{7: {gitHubReview(701, "bob", "node-bob", "DISMISSED", "12:03:00")}}
		fake.mu.Unlock()
		review, err := reviewAfter(t, r, fake, readinessReviewEventBy(t, 701, "bob", "node-bob", "changes_requested", "head-7", "2026-09-03T12:03:00Z"))
		wantReviewHeld(t, "after Bob's change request", review, err)
		review, err = reviewAfter(t, r, fake)
		wantReviewHeld(t, "the next read", review, err)
		wantReads(t, "the reads after Bob's change request", fake, 0)
	})
	t.Run("a_failed_read_asks_again", func(t *testing.T) {
		t.Parallel()
		r, fake := seedEarlierReleaseFence(t, standing, gitHubReview(701, "bob", "node-bob", "DISMISSED", "12:03:00"))
		fake.mu.Lock()
		fake.refuseReviews = 1
		fake.mu.Unlock()
		review, err := reviewAfter(t, r, fake)
		wantReviewHeld(t, "the read whose read of the reviews GitHub refused", review, err)
		wantReads(t, "the read whose read of the reviews GitHub refused", fake, 1)
		review, err = reviewAfter(t, r, fake)
		wantReviewTaken(t, "the next read", review, err)
		wantReads(t, "the next read", fake, 2)
	})
}

// A readiness pass reads a branch's rules once and keeps them for each later batch of the pass. A
// ruleset wake after that read invalidates each pull request's facts; a later batch that reads a
// pull request after the wake still holds the rules read before it, so it stores nothing: the
// facts stay owed to the readiness repair, which reads them under the rules GitHub applies now.
//
// Fails where the store compares the invalidation only with when the batch read the pull request,
// so facts under rules read before the wake replace the owed facts and the repair passes them over.
func TestReadinessFenceRefusesRulesReadBeforeARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	raw, err := json.Marshal(fake.pulls[0])
	if err != nil {
		t.Fatal(err)
	}
	var p windowGitHubPull
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	cost := &windowPassCost{}
	r.readinessRules(ctx, scope, "main", cost)
	first, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := r.githubReadiness(ctx, scope, p, first, cost)
	if read == nil || read.Rules == nil {
		t.Fatalf("setup: the first batch read no rules: %+v", read)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	wake := readinessDelivery(t, "repository_ruleset", map[string]any{"action": "edited",
		"repository_ruleset": map[string]any{"id": 71, "target": "branch"},
		"repository":         map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}})
	if _, err := in.route(ctx, nil, wake); err != nil {
		t.Fatal(err)
	}
	// Past the settle margin, the wake's own invalidation of the facts refuses the read.
	settleRulesetWake(t, r)
	later, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := r.githubReadiness(ctx, scope, p, later, cost)
	if o == nil || o.Rules == nil || !o.Rules.ReadAt.Equal(read.Rules.ReadAt) || !o.Rules.ReadAt.Before(later) {
		t.Fatalf("setup: the later batch at %s did not keep the rules the first batch read at %s: %+v", later, read.Rules.ReadAt, o)
	}
	if _, err := r.storeReadinessSubject(ctx, scope, p, later, o); err != nil {
		t.Fatal(err)
	}
	var owed bool
	if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_invalidated_at >=
			coalesce((github_readiness->>'read_at')::timestamptz, '-infinity'), false)
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&owed); err != nil || !owed {
		t.Fatalf("facts read under rules read before the ruleset wake were stored as current: owed=%t, %v", owed, err)
	}
}

// deliverRulesetWake routes a repository_ruleset delivery of acme/widgets, which wakes the
// window and the readiness repair (writeRulesetWake).
func deliverRulesetWake(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if err := rulesetWake(t, r)(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// rulesetWake is the route of a repository_ruleset delivery of acme/widgets (deliverRulesetWake),
// for a test to run where it chooses.
func rulesetWake(t *testing.T, r *WindowReconcile) func(context.Context) error {
	t.Helper()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	wake := readinessDelivery(t, "repository_ruleset", map[string]any{"action": "edited",
		"repository_ruleset": map[string]any{"id": 71, "target": "branch"},
		"repository":         map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}})
	return func(ctx context.Context) error {
		_, failures := in.route(ctx, nil, wake)
		return joined(failures)
	}
}

// queuedBehind waits until a backend queues behind the locks holder holds, or until finished, the
// buffered channel of the call expected to queue, holds its answer. It fails the test where the
// call answered without queuing.
func queuedBehind[T any](t *testing.T, holder pgx.Tx, what string, finished chan T) {
	t.Helper()
	waiting := testwait.Until(t, what+" to queue behind the held lock, or to answer (the count of waiters)", func() (int, bool) {
		if len(finished) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	if waiting == 0 {
		t.Fatalf("%s answered without waiting for the held lock: %v", what, <-finished)
	}
}

// settleRulesetWake moves each ruleset wake of acme/widgets an hour back, past its settle margin,
// as if that margin had passed.
func settleRulesetWake(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update merge_window_readiness_policy_fences
		set recorded_at = recorded_at - interval '1 hour' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
}

// releaseBeforePolicy is a row of merge_window_readiness_policy_fences as the release before this
// reader, legion-envoy-v67.4.1, decodes it: each row is a delivered ruleset policy
// (readReadinessPolicies there), its witness a windowReadinessPolicy of action and ruleset.
type releaseBeforePolicy struct {
	Action      string            `json:"action"`
	ID          int64             `json:"id"`
	Enforcement string            `json:"enforcement"`
	Rules       []json.RawMessage `json:"rules"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

// acceptedByReleaseBefore is legion-envoy-v67.4.1's check of a policy row against the branch's
// effective rules of that ruleset (windowReadinessPolicy.matches and verifyReadinessPolicies
// there), copied: a row with no positive ruleset id never matches, a deleted, disabled or evaluate
// ruleset matches while GitHub applies no rule of it. The copy is stricter for an active ruleset,
// which here never matches, as a wake's fence holds no rules to compare; the release re-reads from
// GitHub only a positive, not deleted ruleset with no rules and an update time. The two-build case
// TestTheReleaseBeforeReadsTheRulesOverARulesetWakesFence runs the release itself.
func acceptedByReleaseBefore(p releaseBeforePolicy, effective int) bool {
	if p.ID <= 0 {
		return false
	}
	if p.Action == "deleted" || p.Enforcement == "disabled" || p.Enforcement == "evaluate" {
		return effective == 0
	}
	return false
}

// A ruleset wake's fence is a row of a table the release before this reader also reads, as a
// delivered ruleset policy that the branch's effective rules must show. Rolled back to that
// release, a row it cannot accept fails each of its rules reads, so every pull request's rules stay
// unread. The fence is the policy of a deleted ruleset no rule of GitHub's carries, which that
// release accepts, and a later wake keeps it so.
//
// Fails where the wake's fence is a row the release before rejects, as a ruleset id of 0 is.
func TestARulesetWakesFenceIsAPolicyTheReleaseBeforeAccepts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	effective := func(id int64) int {
		n := 0
		for _, rule := range fake.readinessBranchRules {
			if ruleset, _ := rule.(map[string]any)["ruleset_id"].(int); int64(ruleset) == id {
				n++
			}
		}
		return n
	}
	for wake := range 2 {
		deliverRulesetWake(t, r)
		rows, err := r.pool.Query(ctx, `select ruleset_id, witness from merge_window_readiness_policy_fences
			where repo = 'acme/widgets' order by ruleset_id`)
		if err != nil {
			t.Fatal(err)
		}
		type fence struct {
			id      int64
			witness releaseBeforePolicy
		}
		fences, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (fence, error) {
			var f fence
			err := row.Scan(&f.id, &f.witness)
			return f, err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(fences) != 1 {
			t.Fatalf("after wake %d the repository holds %d fence rows, want the wake's one: %+v", wake+1, len(fences), fences)
		}
		f := fences[0]
		if f.witness.ID != f.id || !acceptedByReleaseBefore(f.witness, effective(f.witness.ID)) {
			t.Fatalf("after wake %d the release before rejects the wake's fence of ruleset %d, witness %+v: "+
				"it would fail each rules read with \"effective branch rules do not show the delivered policy of ruleset %d\"",
				wake+1, f.id, f.witness, f.witness.ID)
		}
	}
}

// readinessRequired is the required checks of the rules #7's stored GitHub facts were read under,
// none where they hold no rules.
func readinessRequired(t *testing.T, r *WindowReconcile) []string {
	t.Helper()
	var required []string
	if err := r.pool.QueryRow(t.Context(), `select array(select jsonb_array_elements_text(f.github_readiness#>'{rules,required}'))
		from pull_request_window_facts f where repo = 'acme/widgets' and number = 7`).Scan(&required); err != nil {
		t.Fatal(err)
	}
	return required
}

func readinessTestSubject(t *testing.T, pull map[string]any) windowGitHubPull {
	t.Helper()
	raw, err := json.Marshal(pull)
	if err != nil {
		t.Fatal(err)
	}
	var p windowGitHubPull
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// GitHub's rules endpoint can answer the rules from before a change for a time after the ruleset
// delivery reached Dispatch. So until a settle margin after the wake has passed, a readiness read
// stores no facts: they stay owed to the readiness repair, which waits for the margin to pass and
// reads them then.
//
// Fails where a read that started after the wake, within its settle margin, stores facts under the
// rules the endpoint still answered, or where the repair sets no time to read them after the margin.
func TestReadinessFenceRefusesRulesReadWithinTheSettleOfARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	_ = r.sweepGitHubReadiness(ctx)
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a read within the settle margin of the wake stored the rules the endpoint still answered: %v", required)
	}
	if next, _ := r.refreshGitHubReadiness(ctx); next.IsZero() {
		t.Fatal("within the settle margin of the wake the repair set no time to read the owed facts again")
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("the repair within the settle margin stored the rules %v", required)
	}
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
	fake.mu.Unlock()
	_, _ = r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-new"}) {
		t.Fatalf("after the settle margin the repair stored the rules %v, want [ci-new]", required)
	}
}

// GitHub's answers of a readiness batch (a review decision, the runs a check rollup keeps) answer
// the rules GitHub applied when it answered. A pass reads the rules a pull request's facts are kept
// with before it reads the facts: rules that change between the two reads leave facts that answer
// newer rules than the ones kept with them, which the window finds other than the rules it reads
// now, never facts kept with rules newer than the ones they answer.
//
// Fails where the pass reads the rules after the facts, so facts GitHub answered under the old
// rules are kept with the new rules' Version.
func TestReadinessReadsTheRulesBeforeThePullRequestFacts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest(number:$n0)") {
			fake.mu.Lock()
			fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
			fake.mu.Unlock()
		}
	}
	fake.mu.Unlock()
	_ = r.sweepGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("facts read under the rules of ci-old are kept with the rules %v; want [ci-old], read before the facts", required)
	}
}

// A pull request with no facts row has nothing for a ruleset wake to invalidate. A read of it that
// started before the wake answers the rules from before the change, so the wake fences the
// repository: no read that started before it stores facts, and the pull request stays owed to the
// readiness repair, which reads it once the settle margin has passed.
//
// Fails where the store compares a read only with its row's own invalidation, which the row the
// read creates after the wake does not have, or where the repair passes over the pull request.
func TestReadinessFenceRefusesAFirstReadStartedBeforeARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	deliverRulesetWake(t, r)
	if _, err := r.storeReadinessSubject(ctx, scope, p, started, o); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a first read that started before the ruleset wake stored facts under the rules %v", required)
	}
	settleRulesetWake(t, r)
	_, _ = r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("after the settle margin the repair stored the rules %v; want [ci-old], read after the wake", required)
	}
}

// A ruleset wake locks the repository's row before the pull requests' facts rows, as a push to the
// default branch does (recordWindowPush, then invalidateWindowReadiness), so a wake that meets such
// a push waits for it, and neither fails.
//
// Fails where the wake locks the facts rows first: it then waits for the push's row while the push
// waits for the facts rows, and Postgres ends one of them.
func TestARulesetWakeLocksInThePushOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("setup: #7's facts hold the rules %v, want [ci-old]", required)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set reviews_read = true where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	push, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = push.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := push.Exec(ctx, `update merge_window_repositories set code_owners_owed = not code_owners_owed where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	route := rulesetWake(t, r)
	routed := make(chan error, 1)
	go func() { routed <- route(ctx) }()
	queuedBehind(t, push, "the ruleset wake", routed)
	if _, err := push.Exec(ctx, `select from pull_request_window_facts where repo = 'acme/widgets' order by number for update`); err != nil {
		t.Fatalf("the push's lock of the facts rows, with the ruleset wake waiting: %v", err)
	}
	if err := push.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the push commits", routed); err != nil {
		t.Fatalf("the ruleset wake that waited for the push: %v", err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("the ruleset wake left #7's facts with the rules %v", required)
	}
}

// A readiness write holds the repository's row shared from before it inserts a pull request's first
// facts row until it commits, and a ruleset wake locks that row before it drops the rules of the
// facts rows: a wake that meets such a write waits for it, then drops the rules of the row the write
// inserted, which the wake's update would not see before the write commits.
//
// Fails where the wake updates the facts rows before it waits for the repository's row.
func TestARulesetWakeDropsTheRulesOfAFirstWriteItWaitedFor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	var observation []byte
	if err := r.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&observation); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `delete from pull_request_window_facts where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	census, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = census.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := census.Exec(ctx, `select from merge_window_repositories where repo = 'acme/widgets' for share`); err != nil {
		t.Fatal(err)
	}
	if _, err := census.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ('acme/widgets', 7, $1::jsonb->>'head', $1)`, observation); err != nil {
		t.Fatal(err)
	}
	route := rulesetWake(t, r)
	routed := make(chan error, 1)
	go func() { routed <- route(ctx) }()
	queuedBehind(t, census, "the ruleset wake", routed)
	if err := census.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the first write commits", routed); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("the ruleset wake left the rules %v on the facts row a first write inserted while the wake waited", required)
	}
}

// A ruleset wake (writeRulesetWake) that has not committed holds a readiness write of a pull request
// with no facts row: the write waits for the wake, then reads its fence and stores nothing.
//
// Fails where the write takes no lock that orders it with the wake, so it reads no fence of the wake,
// which has not committed, and stores facts under the rules it read before the wake.
func TestAFirstReadinessWriteWaitsForARulesetWakeOfItsRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	wake, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wake.Rollback(context.WithoutCancel(ctx)) }()
	if err := writeRulesetWake(ctx, wake, windowSource{repo: "acme/widgets", p: map[string]string{"kind": "ruleset"},
		wakes: []string{"acme/widgets"}}); err != nil {
		t.Fatal(err)
	}
	stored := make(chan error, 1)
	go func() {
		_, err := r.storeReadinessSubject(ctx, scope, p, started, o)
		stored <- err
	}()
	queuedBehind(t, wake, "the readiness write", stored)
	if err := wake.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the readiness write after the wake commits", stored); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a first write that waited for a ruleset wake stored facts under the rules %v, read before the wake", required)
	}
}

// readFirstObservation reads #7's GitHub facts as a first read does, with no facts row: the rules,
// then the facts (githubReadiness). It answers what storeReadinessSubject takes to store them.
func readFirstObservation(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) (windowReadinessRepo, windowGitHubPull, time.Time, *mergewindow.GitHubReadiness) {
	t.Helper()
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, `delete from pull_request_window_facts where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	p := readinessTestSubject(t, fake.pulls[0])
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope, cost := windowReadinessRepo{windowRepo: repo, trunk: "main"}, &windowPassCost{}
	rulesStarted, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := r.readRules(ctx, repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	cost.rememberReadinessRules(repo, "main", rules, nil, rulesStarted)
	started, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := r.githubReadiness(ctx, scope, p, started, cost)
	if o == nil || o.Rules == nil {
		t.Fatalf("setup: the read read no rules: %+v", o)
	}
	return scope, p, started, o
}

// renameWindowRepository renames the repository of a row of merge_window_repositories from from to
// to. Renamed away, a repository has no row, as before a pass records it.
func renameWindowRepository(t *testing.T, r *WindowReconcile, from, to string) {
	t.Helper()
	tag, err := r.pool.Exec(t.Context(), `update merge_window_repositories set repo = $2 where repo = $1`, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("setup: renamed %d rows of %s, want one", tag.RowsAffected(), from)
	}
}

// A readiness write of a repository whose row no pass has recorded yet has no row to hold against
// a ruleset wake of the repository, which may be dropping its facts now: it stores nothing, and the
// pull request stays uncovered for a later pass. Once the row is recorded, the same write stores.
//
// Fails where the write stores facts with no repository row to order it with a ruleset wake.
func TestAReadinessWriteOfARepositoryWithNoRowStoresNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	stored := func() bool {
		t.Helper()
		var stored bool
		if err := r.pool.QueryRow(ctx, `select exists(select from pull_request_window_facts where repo = 'acme/widgets' and number = 7)`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	renameWindowRepository(t, r, "acme/widgets", "acme/widgets-unrecorded")
	covered, err := r.storeReadinessSubject(ctx, scope, p, started, o)
	if err != nil {
		t.Fatal(err)
	}
	if covered || stored() {
		t.Fatalf("with no row of its repository a readiness write covered #7 (%t) or stored its facts (%t)", covered, stored())
	}
	renameWindowRepository(t, r, "acme/widgets-unrecorded", "acme/widgets")
	if _, err := r.storeReadinessSubject(ctx, scope, p, started, o); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("control: with the repository's row recorded the write stored the rules %v, want [ci-old]", required)
	}
}

// A pass records a repository's merge window row under the lock that the record of the
// repository's default branch holds alone (writeRepositoryBranch). A ruleset wake shares that lock
// before it locks any row: a wake that meets a record creating the row waits for it, then locks the
// row, so a readiness write that holds the row next waits for the wake and reads its fence.
//
// Fails where the wake locks the rows of its repositories without waiting for a record that is
// creating one: the new row then holds no lock of the wake for a readiness write to wait on.
func TestARulesetWakeWaitsForTheRecordOfItsRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	// The fence of an earlier wake, past its settle margin: the test holds its row to stop the wake
	// before it writes its own fence. The wake is the test's one delivery, as each has one id.
	if _, err := r.pool.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ('acme/widgets', $1, clock_timestamp() - interval '1 hour', '{}')`, mergewindow.RulesetWakeFenceID); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	renameWindowRepository(t, r, "acme/widgets", "acme/widgets-unrecorded")
	record, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = record.Rollback(context.WithoutCancel(ctx)) }()
	if err := store.LockAdvisory(ctx, record, store.AdvisoryLock{Key: repositoryBranchLockKey, Arg: "acme/widgets"}); err != nil {
		t.Fatal(err)
	}
	if _, err := record.Exec(ctx, `update merge_window_repositories set repo = 'acme/widgets' where repo = 'acme/widgets-unrecorded'`); err != nil {
		t.Fatal(err)
	}
	fence, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := fence.Exec(ctx, `select from merge_window_readiness_policy_fences where repo = 'acme/widgets' and ruleset_id = $1 for update`,
		mergewindow.RulesetWakeFenceID)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("setup: the test holds %d fence rows, want one", tag.RowsAffected())
	}
	route := rulesetWake(t, r)
	routed := make(chan error, 1)
	go func() { routed <- route(ctx) }()
	waiters := func(holder pgx.Tx) int {
		t.Helper()
		n, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	behind := testwait.Until(t, "the ruleset wake to queue behind the record or the fence, or to answer", func() (string, bool) {
		switch {
		case len(routed) > 0:
			return "its answer", true
		case waiters(record) > 0:
			return "the record", true
		case waiters(fence) > 0:
			return "the fence", true
		}
		return "", false
	})
	if behind != "the record" {
		t.Fatalf("the ruleset wake went on to %s without waiting for the record that creates its repository's row", behind)
	}
	if err := record.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	queuedBehind(t, fence, "the ruleset wake after the record", routed)
	stored := make(chan error, 1)
	go func() {
		_, err := r.storeReadinessSubject(ctx, scope, p, started, o)
		stored <- err
	}()
	if err := fence.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the fence's holder commits", routed); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the readiness write", stored); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a first write of a repository whose row was recorded during a ruleset wake stored the rules %v, read before the wake", required)
	}
}

// A failed read of the rules leaves a pull request's facts uncovered. Where a ruleset wake owes the
// read, the facts stay owed: the readiness repair runs again on its own, at the time it asked for,
// with no wake to come, and the read after the rules answer stores them.
//
// Fails where the observation the failed read stores, with no rules and newer than the wake, drops
// the pull request from the repair, or where the repair asks for no later run.
func TestReadinessRepairReadsAgainAfterAFailedRulesReadOfAWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.rulesRefused = true
	fake.mu.Unlock()
	before := r.clock.Now()
	next, _ := r.refreshGitHubReadiness(ctx)
	if next.IsZero() || next.After(r.clock.Now().Add(windowReadinessRetryAfter)) || next.Before(before) {
		t.Fatalf("after a failed rules read the repair asked to run again at %v; want within %s after %s", next, windowReadinessRetryAfter, before)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("setup: a failed rules read stored the rules %v", required)
	}
	fake.mu.Lock()
	fake.rulesRefused = false
	fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
	fake.mu.Unlock()
	clk.Set(next)
	_, _ = r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-new"}) {
		t.Fatalf("after the rules answered, the repair stored the rules %v; want [ci-new], read again", required)
	}
}

// Before a pull request's first observation the intake keeps a check status only of a check the
// rules the window recorded require. A ruleset change can require other checks, so the wake makes
// those recorded rules unread, and the intake keeps every status until the window records the rules
// GitHub applies now.
//
// Fails where the intake still filters by the rules recorded before the change, so the status of a
// check the change made required is dropped.
func TestReadinessKeepsANewlyRequiredStatusAfterARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set required_checks = '{pr-title}',
		required_check_apps = '{"pr-title":[15368]}'::jsonb, merge_queue = false, reviews_read = true
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	deliverRulesetWake(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, readinessQueuedRun(t, 41, "new-check", 15368)); err != nil {
		t.Fatal(err)
	}
	var statuses []windowReadinessStatus
	if err := r.pool.QueryRow(ctx, `select github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&statuses); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(statuses, func(s windowReadinessStatus) bool { return s.Run == 41 }) {
		t.Fatalf("after the ruleset wake the intake kept %+v; want new-check's run 41", statuses)
	}
}

// Required checks count at the head alone. A pending status or a queued check run of a required
// check at GitHub's test merge commit asks nothing of readiness: the intake keeps no fence for it and
// owes no read, and the sweep, where GitHub has made a new test merge on a new base, still covers the
// pull request by its head's checks and keeps none of the test merge's. The control delivers the same
// event at the head, where it makes the head's checks unread and owes a read.
func TestReadinessFenceKeepsNothingOfGitHubsTestMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, event, sha string
		head             bool
	}{
		{"status_at_test_merge", "status", "test-merge", false},
		{"check_run_at_test_merge", "check_run", "test-merge", false},
		{"status_at_head", "status", "head-7", true},
		{"check_run_at_head", "check_run", "head-7", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			primeReadiness(t, r)
			invalidatedAt := func() string {
				t.Helper()
				var at string
				if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_invalidated_at::text, '')
					from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			before := invalidatedAt()
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			e := readinessDelivery(t, "status", map[string]any{"id": 31, "sha": tc.sha, "context": "ci-ok", "state": "pending",
				"created_at": "2026-09-03T12:03:00Z", "repository": map[string]any{"full_name": "acme/widgets"}})
			if tc.event == "check_run" {
				e = readinessDelivery(t, "check_run", map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/widgets"},
					"check_run": map[string]any{"id": 20, "head_sha": tc.sha, "name": "ci-ok", "status": "queued", "app": map[string]any{"id": 15368}}})
			}
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			var statuses []windowReadinessStatus
			if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_fence->'statuses', '[]'::jsonb)
				from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&statuses); err != nil {
				t.Fatal(err)
			}
			got := readGitHubReadinessTest(t, r)
			// The prime keeps ci-ok's run 10 at the head in the fence; the event's own status is a
			// pending ci-ok status or queued run 20 at tc.sha.
			kept := slices.ContainsFunc(statuses, func(s windowReadinessStatus) bool {
				return s.SHA == tc.sha && (s.Run == 20 || strings.EqualFold(s.State, "pending"))
			})
			if tc.head {
				if got["head_checks"] != nil || invalidatedAt() == before || !kept {
					t.Fatalf("control: a pending ci-ok at the head left its checks %v, owed no read (%t), or kept no fence of it %+v",
						got["head_checks"], invalidatedAt() == before, statuses)
				}
				return
			}
			if got["head_checks"] == nil || invalidatedAt() != before || kept {
				t.Fatalf("a %s at GitHub's test merge made the head's checks %v, owed a read (%t), or kept it in the fence %+v",
					tc.event, got["head_checks"], invalidatedAt() != before, statuses)
			}
			p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
			p["potentialMergeCommit"] = map[string]any{"oid": "test-merge-2",
				"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base-2"}, map[string]any{"oid": "head-7"}}}}
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("GitHub's test merge kept the pull request uncovered: %v", err)
			}
			got = readGitHubReadinessTest(t, r)
			if _, held := got["merge_checks"]; held || got["head_checks"] == nil || got["base"] != "base-2" {
				t.Fatalf("the sweep at the new base kept checks of the test merge or lost the head's: %v", got)
			}
		})
	}
}

// A new run of the window's own check from Dispatch's App, under either of its names, or of
// merge-bot from the bot's App, counts for nothing in the admission (AdmissionProducer.
// CountsForNothing), so it asks nothing of readiness: the intake keeps no fence for it, leaves the
// head's checks and owes no read, and the sweep, which finds the run among the recent checks, keeps
// the head's checks and completes. The controls deliver the window's name from another App, and the
// window's run to an intake and a sweep that know no Dispatch App: each makes the head's checks
// unread, owes a read and keeps the run in the fence, and the sweep leaves the checks unread.
func TestReadinessKeepsTheHeadsChecksBesideARunOfDispatchsOwnCheck(t *testing.T) {
	t.Parallel()
	const dispatchApp, other = 555, 777
	for _, tc := range []struct {
		name  string
		check string
		app   int
		known int64
		owes  bool
	}{
		{"window_run", checknames.MergeWindowCheck, dispatchApp, dispatchApp, false},
		{"merge_order_run", checknames.MergeOrderCheck, dispatchApp, dispatchApp, false},
		{"merge_bot_run", checknames.MergeBotCheck, int(mergewindow.MergeBotApp), dispatchApp, false},
		{"window_name_from_another_app", checknames.MergeWindowCheck, other, dispatchApp, true},
		{"window_run_with_no_dispatch_app", checknames.MergeWindowCheck, dispatchApp, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			r.WithDispatchApp(tc.known)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 71,
				"parameters": map[string]any{"required_status_checks": []any{
					map[string]any{"context": "ci-ok", "integration_id": 15368}, map[string]any{"context": tc.check}}}}}
			primeReadiness(t, r)
			invalidatedAt := func() string {
				t.Helper()
				var at string
				if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_invalidated_at::text, '')
					from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			before := invalidatedAt()
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
				heldDurable: heldDurable{tuning: tuningFor(t)}, dispatchApp: tc.known}
			if _, err := in.route(ctx, nil, readinessQueuedRun(t, 20, tc.check, tc.app)); err != nil {
				t.Fatal(err)
			}
			var statuses []windowReadinessStatus
			if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_fence->'statuses', '[]'::jsonb)
				from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&statuses); err != nil {
				t.Fatal(err)
			}
			got := readGitHubReadinessTest(t, r)
			kept := slices.ContainsFunc(statuses, func(s windowReadinessStatus) bool { return s.Context == tc.check && s.Run == 20 })
			if (got["head_checks"] == nil) != tc.owes || (invalidatedAt() != before) != tc.owes || kept != tc.owes {
				t.Fatalf("a queued %s of App %d left the head's checks %v, invalidated at %q (was %q), fence %+v; want a read owed = %t",
					tc.check, tc.app, got["head_checks"], invalidatedAt(), before, statuses, tc.owes)
			}
			err := r.sweepGitHubReadiness(ctx)
			got = readGitHubReadinessTest(t, r)
			if (got["head_checks"] == nil) != tc.owes || (err != nil) != tc.owes {
				t.Fatalf("the sweep beside the queued %s of App %d left the head's checks %v (sweep %v); want them unread = %t",
					tc.check, tc.app, got["head_checks"], err, tc.owes)
			}
		})
	}
}

func TestReadinessFenceKeepsNewestDirectlyReadRun(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "QUEUED", "", 20)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	got := readGitHubReadinessTest(t, r)["head_checks"].(map[string]any)
	if runs := got["contexts"].([]any); len(runs) != 1 || runs[0].(map[string]any)["run"] != float64(20) {
		t.Fatalf("the first read did not save queued run 20: %v", got)
	}
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
	for range 2 {
		err := r.sweepGitHubReadiness(t.Context())
		if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil || !errors.Is(err, errReadinessIncomplete) {
			t.Errorf("a later read exposed superseded successful run 10: %v (sweep %v)", got, err)
		}
	}
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 21)
	if err := r.sweepGitHubReadiness(t.Context()); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("a newer run did not restore head checks: %v", err)
	}
}

// TestGitHubReadinessCompletesBesideACheckRecordWithNoApp: the CI record of #7's head holds a run
// of its required check with no App id, as a check run GitHub sent without its App leaves, and the
// rule names no App. GitHub's rollup shows run 7001 of that check by App 15368. A record that names
// no App matches only GitHub's run with the same run id, so a record of run 7001 leaves the rollup
// current, #7's head checks are read and the read completes. A record of an earlier run may come
// from another App whose run the rollup does not show, and a record of a later run is newer than
// the rollup: each holds the rollup behind, #7's head checks stay unread and the read stays
// incomplete. Each read lists every open pull request, so it records the first coverage and the
// window is read.
func TestGitHubReadinessCompletesBesideACheckRecordWithNoApp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		run      uint64
		complete bool
	}{
		{"a record of the same run", 7001, true},
		{"a record of an earlier run", 1, false},
		{"a record of a later run", 7002, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 7001)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 71,
				"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}}}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: row.run, Conclusion: "success"}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
				values ('acme/widgets', 7, 'head-7', $1::jsonb, '{}')
				on conflict (repo, number, head_sha) do update set settlement = excluded.settlement, unread = false`, string(settlement)); err != nil {
				t.Fatal(err)
			}
			err = r.sweepGitHubReadiness(ctx)
			if row.complete && err != nil || !row.complete && !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read of GitHub's readiness ended with %v, want it complete = %t", err, row.complete)
			}
			snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.Unread == "GitHub not read yet" {
				t.Fatalf("the window's unread fact = %q, want it read", snapshot.Unread)
			}
			if got := readGitHubReadinessTest(t, r)["head_checks"]; (got != nil) != row.complete {
				t.Fatalf("#7's head checks = %v, want them read = %t", got, row.complete)
			}
		})
	}
}

// TestReadinessChecksCannotReplaceAnUnknownProducerWithAnotherApp: the CI record holds failing run
// 100 of lint with no App id. A rollup that shows only passing run 110 of App 22 is behind, because
// run 100 can come from another App. The rollup that also shows run 100 with its failure has
// caught up.
func TestReadinessChecksCannotReplaceAnUnknownProducerWithAnotherApp(t *testing.T) {
	t.Parallel()
	rules := &mergewindow.GitHubReadinessRules{Required: []string{"lint"}}
	settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "failure"}}})
	if err != nil {
		t.Fatal(err)
	}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "lint", App: 22, Run: 110, State: "COMPLETED", Conclusion: "SUCCESS"}}}
	if readinessChecksNotBehind(checks, rules, settlement, nil, readinessProducer(0)) {
		t.Error("a passing run of App 22 hid the missing failing run 100")
	}
	checks.Contexts = append(checks.Contexts, mergewindow.GitHubCheckEvidence{Name: "lint", App: 11, Run: 100, State: "COMPLETED", Conclusion: "FAILURE"})
	if !readinessChecksNotBehind(checks, rules, settlement, nil, readinessProducer(0)) {
		t.Error("the rollup with the exact run and conclusion did not catch up")
	}
}

// TestReadinessChecksHoldAPinnedCheckBehindARecordWithNoApp: the rule pins lint to App 22, and the
// CI record holds failing run 100 of lint with no App id, which can be App 22's run. A rollup that
// shows only App 22's earlier passing run 90 is behind. The rollup that also shows run 100 with its
// failure has caught up.
func TestReadinessChecksHoldAPinnedCheckBehindARecordWithNoApp(t *testing.T) {
	t.Parallel()
	rules := &mergewindow.GitHubReadinessRules{Required: []string{"lint"},
		Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"lint": {22}}}}
	settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "failure"}}})
	if err != nil {
		t.Fatal(err)
	}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "lint", App: 22, Run: 90, State: "COMPLETED", Conclusion: "SUCCESS"}}}
	if readinessChecksNotBehind(checks, rules, settlement, nil, readinessProducer(0)) {
		t.Error("App 22's earlier passing run 90 hid the failing run 100 of an unknown App")
	}
	checks.Contexts = append(checks.Contexts, mergewindow.GitHubCheckEvidence{Name: "lint", App: 22, Run: 100, State: "COMPLETED", Conclusion: "FAILURE"})
	if !readinessChecksNotBehind(checks, rules, settlement, nil, readinessProducer(0)) {
		t.Error("the rollup with the exact run and conclusion did not catch up")
	}
}

// TestReadinessChecksAreNotBehindARecordedRunOfDispatchsOwnCheck: the CI record holds queued run
// 100 of the window's own check from Dispatch's App, which the head's checks do not show. The
// admission counts that run for nothing, so the checks are not behind it. The controls: the same run
// from another App, and the same run where the reader knows no Dispatch App, hold the checks behind.
func TestReadinessChecksAreNotBehindARecordedRunOfDispatchsOwnCheck(t *testing.T) {
	t.Parallel()
	const dispatchApp = 555
	rules := &mergewindow.GitHubReadinessRules{Required: []string{"ci-ok", checknames.MergeWindowCheck},
		Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}}}}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "ci-ok", App: 15368, Run: 10, State: "COMPLETED", Conclusion: "SUCCESS"}}}
	for _, tc := range []struct {
		name   string
		app    uint64
		known  int64
		behind bool
	}{
		{"own_run", dispatchApp, dispatchApp, false},
		{"another_app", 777, dispatchApp, true},
		{"no_dispatch_app", dispatchApp, 0, true},
	} {
		settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{
			{Name: "ci-ok", ID: 10, AppID: 15368, Conclusion: "success"},
			{Name: checknames.MergeWindowCheck, ID: 100, AppID: tc.app}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := !readinessChecksNotBehind(checks, rules, settlement, nil, readinessProducer(tc.known)); got != tc.behind {
			t.Errorf("%s: the head's checks behind a recorded run of App %d = %t, want %t", tc.name, tc.app, got, tc.behind)
		}
	}
}

func readinessLintRule() map[string]any {
	return map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "lint"}}}}
}

func readinessRollupOf(runs ...cirecord.CheckRunRef) map[string]any {
	nodes := make([]any, len(runs))
	for i, run := range runs {
		nodes[i] = map[string]any{"__typename": "CheckRun", "id": fmt.Sprintf("run-%d", run.ID), "databaseId": run.ID, "name": run.Name,
			"status": "COMPLETED", "conclusion": strings.ToUpper(run.Conclusion), "checkSuite": map[string]any{"app": map[string]any{"databaseId": run.AppID}}}
	}
	return map[string]any{"commit": map[string]any{"oid": "head-7"},
		"contexts": map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}
}

func recordReadinessLintRun(t *testing.T, pool *store.Pool, run cirecord.CheckRunRef, generation uint64) {
	t.Helper()
	failed, passed := []string{}, []string{run.Name}
	if run.Conclusion == "failure" {
		failed, passed = passed, failed
	}
	payload, err := json.Marshal(cirecord.Summary{Kind: "checks", Repo: "acme/widgets", Number: "7", SHA: "head-7", CheckRuns: []cirecord.CheckRunRef{run},
		Generation: generation, Failed: cirecord.StatusGroup{Count: len(failed), Checks: failed}, Passed: cirecord.StatusGroup{Count: len(passed), Checks: passed}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(t.Context(), pool, []string{"acme/widgets"}, string(payload)); err != nil {
		t.Fatalf("record run %d of %s: %v", run.ID, run.Name, err)
	}
}

func answerReadinessCheckRun(t *testing.T, w http.ResponseWriter, app int64) {
	t.Helper()
	if app == 0 {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	mustEncode(t, w, map[string]any{"id": 100, "name": "lint", "head_sha": strings.Repeat("7", 40), "status": "completed", "conclusion": "failure",
		"app": map[string]any{"id": app}})
}

// TestReadinessChecksStayBehindARunWithNoAppANewerRunReplaced: the CI writer records failing run
// 100 of lint with no App id, then passing run 110 of App 22. GitHub's rollup shows only run 110,
// and the rule names no App for lint. Run 100 can be another App's failure that the rollup does
// not show yet, so the read of #7 stays incomplete, with its head checks unread, until GitHub names
// run 100's App by its id. App 22: run 110 replaced run 100, and the read completes. App 11: the
// read stays incomplete until the rollup shows App 11's run 100. No answer: the read stays
// incomplete, and the next read asks again. Fails when the writer drops run 100 once run 110
// arrives, or when the read never asks GitHub for the run's App.
func TestReadinessChecksStayBehindARunWithNoAppANewerRunReplaced(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		app      int64
		complete bool
	}{
		{"GitHub names App 22", 22, true},
		{"GitHub names App 11", 11, false},
		{"GitHub does not answer", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			var app, asked atomic.Int64
			app.Store(row.app)
			fake.app.handle("GET /repos/acme/widgets/check-runs/100", func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				answerReadinessCheckRun(t, w, app.Load())
			})
			passed := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessRollupOf(passed)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessLintRule()}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			recordReadinessLintRun(t, r.pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure"}, 1)
			recordReadinessLintRun(t, r.pool, passed, 2)
			err := r.sweepGitHubReadiness(ctx)
			if row.complete && err != nil || !row.complete && !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read beside run 100 with no App ended with %v, want it complete = %t", err, row.complete)
			}
			if got := readGitHubReadinessTest(t, r)["head_checks"]; (got != nil) != row.complete {
				t.Fatalf("#7's head checks = %v, want them read = %t", got, row.complete)
			}
			if asked.Load() == 0 {
				t.Fatal("the read did not ask GitHub for the App of run 100")
			}
			switch row.app {
			case 22:
				return
			case 11:
				p["statusCheckRollup"] = readinessRollupOf(cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure", AppID: 11}, passed)
			default:
				app.Store(22)
			}
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
				t.Fatalf("the next read did not read #7's head checks: %v", err)
			}
		})
	}
}

// TestReadinessChecksEventHoldsALateRunWithNoAppAsTheReadDoes: the CI writer records passing run
// 110 of lint by App 22, and the read of #7 reads its head checks from GitHub's rollup, which
// shows run 110 alone. Failing run 100 of lint with no App id arrives after it. The writer keeps
// run 100 beside run 110, and the checks event leaves #7's head checks unread, as the read does
// while GitHub has not named run 100's App. Once GitHub names App 22, the read reads the head
// checks again, and a later checks event keeps them. Fails when the writer drops the late run, or
// when the checks event takes a settlement the read holds behind as caught up.
func TestReadinessChecksEventHoldsALateRunWithNoAppAsTheReadDoes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	var app atomic.Int64
	fake.app.handle("GET /repos/acme/widgets/check-runs/100", func(w http.ResponseWriter, _ *http.Request) {
		answerReadinessCheckRun(t, w, app.Load())
	})
	passed := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}
	p := readinessTestPull("MERGEABLE", "base")
	p["statusCheckRollup"] = readinessRollupOf(passed)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessLintRule()}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	recordReadinessLintRun(t, r.pool, passed, 2)
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("the read beside run 110 did not read #7's head checks: %v", err)
	}
	recordReadinessLintRun(t, r.pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure"}, 1)
	if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil {
		t.Fatalf("the checks event of run 100 with no App kept #7's head checks %v", got)
	}
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["head_checks"] != nil {
		t.Fatalf("the read beside run 100 with no App ended with %v, want it incomplete with #7's head checks unread", err)
	}
	app.Store(22)
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("the read after GitHub named App 22 did not read #7's head checks: %v", err)
	}
	recordReadinessLintRun(t, r.pool, passed, 3)
	if got := readGitHubReadinessTest(t, r)["head_checks"]; got == nil {
		t.Fatal("a checks event after GitHub named run 100's App left #7's head checks unread")
	}
}

// TestReadinessChecksLearnTheAppOfALoneRunWithNoApp: the CI writer records passing run 100 of
// lint with no App id, and no other run of lint. GitHub's rollup shows only App 22's later run
// 110, and the rule names no App for lint. The read asks GitHub for run 100's App by its id. App
// 22: run 110 replaced run 100, and the read completes. App 11: the read stays incomplete until
// the rollup shows App 11's run 100. Fails when the read holds #7's head checks behind a run that
// GitHub's rollup no longer shows without asking GitHub for the run's App.
func TestReadinessChecksLearnTheAppOfALoneRunWithNoApp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		app      int64
		complete bool
	}{
		{"GitHub names App 22", 22, true},
		{"GitHub names App 11", 11, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			var asked atomic.Int64
			fake.app.handle("GET /repos/acme/widgets/check-runs/100", func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				answerReadinessCheckRun(t, w, row.app)
			})
			later := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessRollupOf(later)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessLintRule()}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			recordReadinessLintRun(t, r.pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "success"}, 1)
			err := r.sweepGitHubReadiness(ctx)
			if row.complete && err != nil || !row.complete && !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read beside lone run 100 with no App ended with %v, want it complete = %t", err, row.complete)
			}
			if got := readGitHubReadinessTest(t, r)["head_checks"]; (got != nil) != row.complete {
				t.Fatalf("#7's head checks = %v, want them read = %t", got, row.complete)
			}
			if asked.Load() == 0 {
				t.Fatal("the read did not ask GitHub for the App of lone run 100")
			}
			if row.complete {
				return
			}
			p["statusCheckRollup"] = readinessRollupOf(cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "success", AppID: 11}, later)
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
				t.Fatalf("the read after the rollup showed App 11's run 100 did not read #7's head checks: %v", err)
			}
		})
	}
}

// TestTheWindowStillJudgesLintByTheRunThatReplacedARunWithNoApp: the CI writer records failing run
// 100 of lint with no App id, then passing run 110 of App 22. The window's check lists and runs,
// which the snapshot reads and the release before reads after a rollback, judge lint by run 110
// alone. Fails when the writer keeps run 100 among the runs that decide the window's checks.
func TestTheWindowStillJudgesLintByTheRunThatReplacedARunWithNoApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	recordReadinessLintRun(t, pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure"}, 1)
	recordReadinessLintRun(t, pool, cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}, 2)
	var stored cirecord.Summary
	if err := pool.QueryRow(ctx, `select settlement from pull_request_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	failed, passed, _, _ := windowCheckResults(stored)
	runs := legacyWindowCheckRuns(stored)
	if len(failed) != 0 || !slices.Equal(passed, []string{"lint"}) || !slices.Equal(runs, []mergewindow.CheckRun{{Name: "lint", Conclusion: "success", App: 22}}) {
		t.Fatalf("the window judges lint failed %v and passed %v by the runs %+v, want it passed by run 110 of App 22 alone", failed, passed, runs)
	}
}

// TestGitHubReadinessHoldsChecksBehindARunOnlyDispatchCIRecordHolds: Dispatch's own CI record
// serves (ci-lane serve), so Dispatch's reads write it and no longer the listener's record, and it
// holds a run of lint that GitHub's rollup does not show yet: running run 110, where the rollup shows
// passing run 100; or failing run 100 with no App id beside passing run 110 of App 15368, where the
// rollup shows run 110 alone. The read of #7 stays incomplete, with its head checks unread, until
// the rollup shows that run. Fails when the read compares GitHub's rollup with the listener's record
// alone.
func TestGitHubReadinessHoldsChecksBehindARunOnlyDispatchCIRecordHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		record           cievents.Head
		behind, caughtUp []cirecord.CheckRunRef
	}{
		{"a running run", windowRecord(2, windowRecordRun{"lint", 110, ""}),
			[]cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "success", AppID: 15368}},
			[]cirecord.CheckRunRef{{Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}}},
		{"a run with no App beside a newer run", cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{
			{ID: 100, Name: "lint", CheckSuiteID: 2, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionFailure, StartedAt: windowRunStart},
			{ID: 110, Name: "lint", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: windowRunStart}}},
			[]cirecord.CheckRunRef{{Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}},
			[]cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "failure", AppID: 11}, {Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessRollupOf(row.behind...)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessLintRule()}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			recordWindowView(t, ctx, r.pool, 7, "head-7", row.record)
			err := r.sweepGitHubReadiness(ctx)
			if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil || !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read kept #7's head checks %v from a rollup behind Dispatch's CI record (sweep %v)", got, err)
			}
			p["statusCheckRollup"] = readinessRollupOf(row.caughtUp...)
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
				t.Fatalf("the read after the rollup caught up with Dispatch's CI record did not read #7's head checks: %v", err)
			}
		})
	}
}

// TestReadinessChecksEventHoldsChecksBehindARunOnlyDispatchCIRecordHolds: Dispatch's own CI record
// serves, and the read of #7 reads its head checks from GitHub's rollup of lint's run 110, which
// that record holds too. The record then holds re-run 120 of lint, and the listener's settlement of
// run 110 arrives after it. The checks event leaves #7's head checks unread, because the rollup does
// not show run 120. Fails when the checks event compares the rollup with the listener's settlement
// alone.
func TestReadinessChecksEventHoldsChecksBehindARunOnlyDispatchCIRecordHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	passed := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}
	p := readinessTestPull("MERGEABLE", "base")
	p["statusCheckRollup"] = readinessRollupOf(passed)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessLintRule()}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	recordWindowView(t, ctx, r.pool, 7, "head-7", windowRecord(2, windowRecordRun{"lint", 110, "success"}))
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("the read beside run 110 did not read #7's head checks: %v", err)
	}
	recordWindowView(t, ctx, r.pool, 7, "head-7", windowRecord(3, windowRecordRun{"lint", 120, ""}))
	recordReadinessLintRun(t, r.pool, passed, 3)
	if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil {
		t.Fatalf("the listener's settlement of run 110 kept #7's head checks %v beside run 120 of Dispatch's CI record", got)
	}
}

// Pushes of main delivered out of order do not pin the observation to an older base: the sweep reads
// the pull request at the base GitHub names, base-2. GitHub's MERGEABLE counts as given there only
// where its test merge is built on base-2; a test merge on an older base leaves the observation's
// conflict UNKNOWN, and the pull request covered, since GitHub's conflict result decides nothing.
func TestReadinessFenceDoesNotPinBaseToOutOfOrderPush(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	fake.pulls = []map[string]any{p}
	primeReadiness(t, r)
	fake.base = "base-2"
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, move := range [][2]string{{"base-1", "base-2"}, {"base", "base-1"}} {
		e := windowBodyEnvelope(t, "push-"+move[1], "push.branch.main", "push", windowPushBody(move[0], move[1], "file.txt"))
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	merge := p["potentialMergeCommit"].(map[string]any)
	merge["oid"] = "test-merge-2"
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("a test merge on an older base kept the pull request uncovered: %v", err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["base"] != "base-2" {
		t.Fatalf("a test merge on an older base counted GitHub's MERGEABLE, or the read stayed on an older base: %v", got)
	}
	merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base-2"}, map[string]any{"oid": "head-7"}}}
	err := r.sweepGitHubReadiness(ctx)
	got := readGitHubReadinessTest(t, r)
	if err != nil || got["conflict"] != "MERGEABLE" || got["base"] != "base-2" {
		t.Fatalf("reverse pushes pinned conflict away from GitHub's verified base: %v (sweep %v)", got, err)
	}
}

type readinessWebhookSink struct {
	in       *Intake
	sequence uint64
}

func (sink *readinessWebhookSink) PublishEachWithin(ctx context.Context, e contracts.Envelope, published func(string, bool, bool)) error {
	if _, failures := sink.in.route(ctx, nil, &e); failures != nil {
		return joined(failures)
	}
	if published != nil {
		published(e.Topic, false, false)
	}
	return nil
}

func (sink *readinessWebhookSink) PublishStoredEachWithin(_ context.Context, e contracts.Envelope, stream, _ string, published func(string, bool, bool, int)) (uint64, error) {
	if stream != cievidence.CopiesStream && stream != cievidence.ReceiptsStream {
		return 0, fmt.Errorf("unexpected stored GitHub topic %q", e.Topic)
	}
	sink.sequence++
	if published != nil {
		published(e.Topic, false, false, len(e.Payload))
	}
	return sink.sequence, nil
}

func (readinessWebhookSink) MaxPayload(context.Context) (int64, bool) { return 1 << 20, true }
func (readinessWebhookSink) Record(context.Context, contracts.CIObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, nil
}
func (readinessWebhookSink) RecordSuite(context.Context, contracts.CIObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, nil
}
func (readinessWebhookSink) RecordHeld(context.Context, contracts.CIObservation) ([]cirecord.HeldRecord, error) {
	return nil, nil
}

func (readinessWebhookSink) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cirecord.Decision, error) {
	return "", errors.New("unexpected suite event in a check-run delivery")
}

func (readinessWebhookSink) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cirecord.HeldRecord, error) {
	return nil, errors.New("unexpected held suite event in a check-run delivery")
}

func (readinessWebhookSink) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cirecord.HeldRecord, error) {
	return nil, errors.New("unexpected status in a check-run delivery")
}

func TestReadinessFenceUsesCheckRunIngressBeforeSettlement(t *testing.T) {
	t.Parallel()
	headSHA := strings.Repeat("7", 40)
	mergeSHA := strings.Repeat("8", 40)
	for _, tc := range []struct {
		name, sha, field, context string
		app                       int64
		mask                      bool
		alreadyObserved           bool
	}{
		{"head", headSHA, "head_checks", "pr-title", 15368, true, false},
		// Required checks count at the head alone: a new run at GitHub's test merge masks nothing.
		{"test_merge", mergeSHA, "head_checks", "pr-title", 15368, false, false},
		{"other_app", headSHA, "head_checks", "pr-title", 12345, false, false},
		{"optional", headSHA, "head_checks", "not-required", 15368, false, false},
		{"already_observed", headSHA, "head_checks", "pr-title", 15368, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["headRefOid"] = headSHA
			p["statusCheckRollup"] = readinessCheckRollup(headSHA, "pr-title", "COMPLETED", "SUCCESS", 100)
			merge := p["potentialMergeCommit"].(map[string]any)
			merge["oid"] = mergeSHA
			merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": headSHA}}}
			if tc.alreadyObserved {
				p["statusCheckRollup"] = readinessCheckRollup(headSHA, "pr-title", "QUEUED", "", 123)
			}
			fake.pulls = []map[string]any{p}
			fake.rest[7] = windowRESTPullAt(7, "the work", "main", headSHA)
			fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan struct{})
			var joinOnce sync.Once
			join := func() {
				joinOnce.Do(func() {
					close(release)
					testwait.Receive(t, "the census to finish", done)
				})
			}
			defer join()
			var held atomic.Bool
			fake.beforeList = func() {
				if held.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			go func() { defer close(done); _ = r.Pass(ctx) }()
			testwait.Receive(t, "the held census", entered)
			const secret = "fixture-only"
			body, err := json.Marshal(map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/widgets"},
				"check_run": map[string]any{"id": 123, "head_sha": tc.sha, "name": tc.context, "app": map[string]any{"id": tc.app},
					"status": "queued", "pull_requests": []any{map[string]any{"number": 7}}}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write(body)
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			req.Header.Set("X-GitHub-Event", "check_run")
			req.Header.Set("X-GitHub-Delivery", "rerun-123")
			req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "99")
			sink := &readinessWebhookSink{in: in}
			response := httptest.NewRecorder()
			webhooktest.GitHubHandler(secret, "", "", sink, sink, webhooktest.WithCICopies(true, func() int64 { return 1 }, func(context.Context) (int64, error) { return 1, nil }), webhooktest.WithStatusApp("99"))(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("signed check-run delivery failed: %d %s", response.Code, response.Body.String())
			}
			if sink.sequence != 2 {
				t.Fatalf("stored %d envelopes, want the raw check run and its receipt", sink.sequence)
			}
			if got := readGitHubReadinessTest(t, r)[tc.field]; (got == nil) != tc.mask {
				t.Fatalf("before any settlement and with the census held, %s = %v, want masked=%t", tc.field, got, tc.mask)
			}
			var invalidated *time.Time
			if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at from pull_request_window_facts
				where repo='acme/widgets' and number=7`).Scan(&invalidated); err != nil || (invalidated != nil) != tc.mask {
				t.Fatalf("invalidation = %v, %v; want one=%t", invalidated, err, tc.mask)
			}
			if tc.alreadyObserved {
				join()
				p["statusCheckRollup"] = readinessCheckRollup(headSHA, "pr-title", "COMPLETED", "SUCCESS", 100)
				if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)[tc.field] != nil {
					t.Fatalf("a late delivery of the observed run did not prevent a stale read from restoring success: %v", err)
				}
				return
			}
			if !tc.mask {
				return
			}
			if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)[tc.field] != nil {
				t.Fatalf("GitHub's old successful run restored readiness after the new run started: %v", err)
			}
			join()
			p["statusCheckRollup"] = readinessCheckRollup(tc.sha, "pr-title", "QUEUED", "", 123)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("GitHub answered the pending new run but the sweep did not cover it: %v", err)
			}
			got, _ := readGitHubReadinessTest(t, r)[tc.field].(map[string]any)
			runs, _ := got["contexts"].([]any)
			if len(runs) != 1 || runs[0].(map[string]any)["run"] != float64(123) || runs[0].(map[string]any)["state"] != "QUEUED" {
				t.Fatalf("the new pending run was not recorded: %v", got)
			}
		})
	}
}

func TestReadinessFenceSkipsCheckTrafficOnNonCandidates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["reviewDecision"] = "REVIEW_REQUIRED"
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for i := range 50 {
		name := "pr-title"
		if i%2 == 0 {
			name = fmt.Sprintf("optional-%d", i)
		}
		if _, err := in.route(ctx, nil, readinessQueuedRun(t, i+1, name, 15368)); err != nil {
			t.Fatal(err)
		}
	}
	var repairReads int
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") {
			repairReads++
		}
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	var invalidated *time.Time
	var watermarks int
	if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at,
		coalesce(jsonb_array_length(github_readiness_fence->'statuses'), 0) from pull_request_window_facts
		where repo='acme/widgets' and number=7`).Scan(&invalidated, &watermarks); err != nil {
		t.Fatal(err)
	}
	if invalidated != nil || watermarks != 0 || repairReads != 0 {
		t.Fatalf("non-candidate check traffic left invalidation=%v, watermarks=%d, repair reads=%d; want none", invalidated, watermarks, repairReads)
	}
}

func TestReadinessFenceKeepsUnreadCandidateChecksWithoutSchedulingRepair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{rules}', 'null')
		where repo='acme/widgets' and number=7`); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, e := range []*contracts.Envelope{
		readinessQueuedRun(t, 31, "optional", 15368),
		readinessQueuedRun(t, 32, "pr-title", 12345),
		readinessQueuedRun(t, 33, "pr-title", 15368),
	} {
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	var invalidated *time.Time
	var statuses []windowReadinessStatus
	if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at, github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&invalidated, &statuses); err != nil {
		t.Fatal(err)
	}
	if invalidated != nil || len(statuses) != 3 {
		t.Fatalf("unread candidate rules gave invalidation=%v, statuses=%+v; want every delivery kept without invalidation", invalidated, statuses)
	}
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") {
			t.Error("checks under unread rules scheduled a repair")
		}
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	fake.readinessQueryTime = nil
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the verified rules did not mask the check result pending run 33: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `select github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&statuses); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Run != 33 {
		t.Fatalf("verified candidate rules retained %+v; want only the required run from the pinned App", statuses)
	}
}

func TestReadinessFenceUsesRepositoryRulesBeforeFirstObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	// The pass records no rules on the repository's row: the window's decision pass records the
	// rules it reads there (mergewindow's recordBranchRules), where the intake reads them before a
	// pull request's first observation.
	rules, err := r.branchRules().ReadBranchRules(ctx, "acme/widgets", "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set required_checks = $2, required_check_apps = $3::jsonb,
		merge_queue = $4, reviews_read = true where repo = $1`, "acme/widgets", rules.Required, rules.Checks.CheckApps, rules.Checks.MergeQueue); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, e := range []*contracts.Envelope{
		readinessQueuedRun(t, 31, "optional", 15368),
		readinessQueuedRun(t, 32, "pr-title", 12345),
		readinessQueuedRun(t, 33, "pr-title", 15368),
	} {
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	var observed bool
	var statuses []windowReadinessStatus
	if err := r.pool.QueryRow(ctx, `select github_readiness is not null, github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&observed, &statuses); err != nil {
		t.Fatal(err)
	}
	if observed || len(statuses) != 1 || statuses[0].Run != 33 {
		t.Fatalf("bootstrap evidence: observed=%t statuses=%+v; want only the pinned required run before the first observation", observed, statuses)
	}
}

func TestIntakeAcceptsReadinessOnItsOwnRepositoryLane(t *testing.T) {
	t.Parallel()
	e := readinessQueuedRun(t, 31, "pr-title", 15368)
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.github.acme.widgets.readiness"
	msg := &natsgo.Msg{Subject: topic, Data: raw}
	key, _, wanted := intakeKey(msg, []string{"acme/widgets"}, nil)
	if !wanted || key != "readiness acme/widgets" || e.Topic != topic {
		t.Fatalf("readiness publication=%q, intake key=%q, wanted=%t; want the dedicated repository readiness lane", e.Topic, key, wanted)
	}
	if _, _, wanted := intakeKey(msg, []string{"acme/other"}, nil); wanted {
		t.Fatal("the readiness intake accepted a delivery for a repository it does not read")
	}
}

func readinessQueuedRun(t *testing.T, id int, name string, app int) *contracts.Envelope {
	t.Helper()
	body := map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/widgets"},
		"check_run": map[string]any{"id": id, "name": name, "status": "queued", "head_sha": "head-7", "app": map[string]any{"id": app}}}
	e, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "check_run", Delivery: fmt.Sprintf("check-%d", id), Body: body})
	if !ok {
		t.Fatal("the check run had no readiness envelope")
	}
	return &e
}
