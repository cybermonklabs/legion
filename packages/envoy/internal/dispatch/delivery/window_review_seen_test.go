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
	if _, err := r.readOpen(t.Context(), repo, &windowPassCost{}, &windowRepairBatch{}, &OpenPullInventory{}); err != nil {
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

// storeReadinessOf7 stores the readiness of #7 under a REVIEW_REQUIRED decision with reviews as its
// single opinions, after it sets review_seen back to false.
func storeReadinessOf7(t *testing.T, r *WindowReconcile, reviews []any) error {
	t.Helper()
	ctx := t.Context()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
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
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	_, err = r.storeReadinessSubjects(ctx, scope, []windowReadinessSubject{{pull: p, started: started}}, &windowPassCost{})
	return err
}

var approvalOf7 = []any{map[string]any{"databaseId": 71, "state": "APPROVED", "submittedAt": "2026-09-03T12:02:00Z",
	"author": map[string]any{"login": "bob", "id": "U_bob"}, "commit": map[string]any{"oid": "head-7"}}}

func TestTheReadinessReadMarksASingleOpinionUnderAReviewRequiredDecision(t *testing.T) {
	t.Parallel()
	r, _, _ := newPrimedReadinessIntake(t)
	if err := storeReadinessOf7(t, r, []any{}); err != nil {
		t.Fatalf("no single opinion: %v", err)
	}
	expectReviewSeen(t, r, "a review-required read with no single opinion", false, "")
	if err := storeReadinessOf7(t, r, approvalOf7); err != nil {
		t.Fatalf("one approval: %v", err)
	}
	expectReviewSeen(t, r, "a review-required read with one approval", true, "")
}

// refuseReviewMarks makes the database refuse every write that marks a review of a pull request seen.
func refuseReviewMarks(t *testing.T, r *WindowReconcile) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_review_mark() returns trigger language plpgsql as $$ begin raise exception 'the review mark is refused'; end $$`,
		`create trigger refuse_review_mark before update of review_seen on pull_request_window_facts
			for each row when (new.review_seen) execute function refuse_review_mark()`,
	} {
		if _, err := r.pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestARefusedReviewMarkFailsNoDirectRead(t *testing.T) {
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
	refuseReviewMarks(t, r)
	setPull7(fake, pull, "head-7", "APPROVED")
	if err := r.readDirect(t.Context(), repo, []int{7}, &windowPassCost{}); err != nil {
		t.Errorf("the direct read failed with its review mark: %v", err)
	}
	var head string
	if err := r.pool.QueryRow(t.Context(), `select head_sha from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&head); err != nil || head != "head-7" {
		t.Errorf("the direct read wrote #7's head %q, %v; want head-7", head, err)
	}
	expectReviewSeen(t, r, "the direct read, its mark refused", false, "")
}

func TestARefusedReviewMarkFailsNoListRead(t *testing.T) {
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
	refuseReviewMarks(t, r)
	setPull7(fake, pull, "head-7b", "CHANGES_REQUESTED")
	if _, err := r.readOpen(t.Context(), repo, &windowPassCost{}, &windowRepairBatch{}, &OpenPullInventory{}); err != nil {
		t.Errorf("the list read failed with its review mark: %v", err)
	}
	expectReviewSeen(t, r, "the list read, its mark refused", false, "")
}

func TestARefusedReviewMarkFailsNoReadinessRead(t *testing.T) {
	t.Parallel()
	r, _, _ := newPrimedReadinessIntake(t)
	refuseReviewMarks(t, r)
	if err := storeReadinessOf7(t, r, approvalOf7); err != nil {
		t.Errorf("the readiness read failed with its review mark: %v", err)
	}
	expectReviewSeen(t, r, "the readiness read, its mark refused", false, "")
}

func TestARefusedReviewMarkKeepsTheReportedReview(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	refuseReviewMarks(t, r)
	recordReviewOf7(t, r, "head-7", 71, "2026-09-03T12:02:00Z")
	var reviews int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews
		where repo = 'acme/widgets' and number = 7 and review_id = 71`).Scan(&reviews); err != nil || reviews != 1 {
		t.Errorf("the reported review left %d rows, %v; want its row", reviews, err)
	}
	expectReviewSeen(t, r, "the reported review, its mark refused", false, "")
}

func TestADismissalWithNoReviewerMarksAReviewSeen(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	payload, err := json.Marshal(map[string]string{"kind": "review", "action": "dismissed", "repo": "acme/widgets", "number": "7",
		"head_sha": "head-7", "review_id": "9101", "state": "dismissed"})
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload)); err != nil || !wrote {
		t.Fatalf("record the dismissal: wrote %t, %v", wrote, err)
	}
	expectReviewSeen(t, r, "a dismissal with no reviewer or submission time", true, "")
}
