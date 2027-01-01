package delivery

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

func expectReviewSeen(t *testing.T, r *WindowReconcile, stage string, seen bool, first string) {
	t.Helper()
	var gotSeen bool
	var gotFirst *time.Time
	if err := r.pool.QueryRow(t.Context(), `select review_seen, first_review_at from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&gotSeen, &gotFirst); err != nil {
		t.Fatalf("%s: read #7's facts: %v", stage, err)
	}
	got := ""
	if gotFirst != nil {
		got = gotFirst.UTC().Format(time.RFC3339)
	}
	if gotSeen != seen || got != first {
		t.Errorf("%s: review_seen = %t, first_review_at = %q; want %t and %q", stage, gotSeen, got, seen, first)
	}
}

func recordReviewOf7(t *testing.T, r *WindowReconcile, head string, id int, at string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "7",
		"head_sha": head, "author": "bob", "review_id": strconv.Itoa(id), "state": "approved", "commit_id": head, "submitted_at": at})
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload)); err != nil || !wrote {
		t.Fatalf("record review %d: wrote %t, %v", id, wrote, err)
	}
}

func setPull7(fake *windowTestGitHub, pull map[string]any, head, decision string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	pull["headRefOid"], pull["reviewDecision"] = head, decision
}

func TestAReviewOnlyTheReconcileSawKeepsTheFirstReviewUnknown(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(7, "main")
	fake.mu.Lock()
	fake.direct[7] = pull
	fake.mu.Unlock()
	read := func(stage string) {
		t.Helper()
		if err := r.readDirect(t.Context(), repo, []int{7}, &windowPassCost{}); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	setPull7(fake, pull, "head-7", "REVIEW_REQUIRED")
	read("a read that shows no review")
	expectReviewSeen(t, r, "a read that shows no review", false, "")
	setPull7(fake, pull, "head-7", "APPROVED")
	read("the reconcile reads an approval no webhook reported")
	expectReviewSeen(t, r, "the reconcile reads an approval no webhook reported", true, "")
	setPull7(fake, pull, "head-7b", "REVIEW_REQUIRED")
	read("a push sets the decision back")
	expectReviewSeen(t, r, "a push sets the decision back", true, "")
	recordReviewOf7(t, r, "head-7b", 72, "2026-09-03T12:30:00Z")
	expectReviewSeen(t, r, "a webhook reports a later review", true, "")
}

func TestAWebhookBeforeTheReconcileKeepsItsFirstReviewTime(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	const first = "2026-09-03T12:02:00Z"
	recordReviewOf7(t, r, "head-7", 71, first)
	expectReviewSeen(t, r, "the webhook of the first review", true, first)
	fake.mu.Lock()
	fake.direct[7] = windowTestPull(7, "main")
	fake.mu.Unlock()
	if err := r.readDirect(t.Context(), repo, []int{7}, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	expectReviewSeen(t, r, "the reconcile after the webhook", true, first)
}

func TestTheListMarksAReviewOfAPullItPassesOver(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(7, "main")
	fake.mu.Lock()
	fake.direct[7] = pull
	fake.pulls = []map[string]any{pull}
	fake.mu.Unlock()
	setPull7(fake, pull, "head-7", "REVIEW_REQUIRED")
	if err := r.readDirect(t.Context(), repo, []int{7}, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	expectReviewSeen(t, r, "a direct read that shows no review", false, "")
	unknown := windowTestPull(8, "main")
	unknown["reviewDecision"] = "CHANGES_REQUESTED"
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, unknown)
	fake.mu.Unlock()
	setPull7(fake, pull, "head-7c", "CHANGES_REQUESTED")
	if _, err := r.readOpen(t.Context(), repo, &windowPassCost{}, &windowRepairBatch{}); err != nil {
		t.Fatal(err)
	}
	var head string
	if err := r.pool.QueryRow(t.Context(), `select head_sha from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&head); err != nil || head != "head-7" {
		t.Errorf("the list wrote #7's head %q, %v; want it passed over at head-7", head, err)
	}
	expectReviewSeen(t, r, "the list passes over a pull request with changes requested", true, "")
	var rows int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts where number = 8`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the list left %d facts rows of #8, which it passed over with no record, %v; want none", rows, err)
	}
}

func TestTheReadinessReadMarksASingleOpinionUnderAReviewRequiredDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, _ := newPrimedReadinessIntake(t)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	store := func(stage string, reviews []any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set review_seen = false where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Fatal(err)
		}
		shape := readinessTestPull("MERGEABLE", "base")
		shape["reviewDecision"] = "REVIEW_REQUIRED"
		shape["latestOpinionatedReviews"] = map[string]any{"nodes": reviews}
		raw, err := json.Marshal(shape)
		if err != nil {
			t.Fatal(err)
		}
		var p windowGitHubPull
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		started, err := r.windowClock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.storeReadinessSubjects(ctx, scope, []windowReadinessSubject{{pull: p, started: started}}, &windowPassCost{}); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	store("no single opinion", []any{})
	expectReviewSeen(t, r, "a review-required read with no single opinion", false, "")
	store("one approval", []any{map[string]any{"databaseId": 71, "state": "APPROVED", "submittedAt": "2026-09-03T12:02:00Z",
		"author": map[string]any{"login": "bob", "id": "U_bob"}, "commit": map[string]any{"oid": "head-7"}}})
	expectReviewSeen(t, r, "a review-required read with one approval", true, "")
}
