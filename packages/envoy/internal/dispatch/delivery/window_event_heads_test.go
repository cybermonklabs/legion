package delivery

// The head a review event carries: GitHub's listing moves a review's commit to the pull request's
// current head, so the window keeps the commit of the authenticated event, and a writers-only read
// changes only whether the reviewer can write and whether the review was dismissed.

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// windowEventReview is one review event of acme/widgets as the listener's payload carries it.
type windowEventReview struct {
	author, authorType string
	number             int
	id                 int
	state, commit      string
	submitted          string
}

// recordWindowEventReview records review through the intake, as a submitted review event.
func recordWindowEventReview(t *testing.T, r *WindowReconcile, review windowEventReview) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"%d","head_sha":%q,"author":%q,"author_type":%q,"review_id":"%d","state":%q,"commit_id":%q,"submitted_at":%q}`,
		review.number, review.commit, review.author, review.authorType, review.id, review.state, review.commit, review.submitted)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
		t.Fatal(err)
	}
}

// reviewCommit is the commit the row of reviewer's opinion of acme/widgets#number holds.
func reviewCommit(t *testing.T, r *WindowReconcile, number int, reviewer string) string {
	t.Helper()
	var commit string
	if err := r.pool.QueryRow(t.Context(), `select commit_sha from pull_request_reviews where repo = 'acme/widgets' and number = $1 and reviewer = $2`,
		number, reviewer).Scan(&commit); err != nil {
		t.Fatalf("read the commit of %s's review of #%d: %v", reviewer, number, err)
	}
	return commit
}

// windowReadsReviewsUnread is whether the window reads acme/widgets#number's reviews as unread: in
// what ReadWindow answers of it, where it answers it, and in its facts row's stored mark. A pull
// request with no approval that counts, none unconfirmed and nothing else to hold is no subject,
// and ReadWindow answers it not at all.
func windowReadsReviewsUnread(t *testing.T, r *WindowReconcile, number int) bool {
	t.Helper()
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number == number && p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
			return true
		}
	}
	var stored bool
	if err := r.pool.QueryRow(t.Context(), `select coalesce(bool_or($2 = any(unread)), false) from pull_request_window_facts where repo = 'acme/widgets' and number = $1`,
		number, mergewindow.UnreadReviews).Scan(&stored); err != nil {
		t.Fatalf("read #%d's facts: %v", number, err)
	}
	return stored
}

// reviewRow is the row of reviewer's opinion of acme/widgets#number as one line of its columns.
func reviewRow(t *testing.T, r *WindowReconcile, number int, reviewer string) string {
	t.Helper()
	var row string
	if err := r.pool.QueryRow(t.Context(), `
		select format('%s commit=%s from_event=%s write_access=%s read=%s type=%s', state, commit_sha, head_from_event::text,
			write_access::text, write_access_read::text, coalesce(reviewer_type, ''))
		from pull_request_reviews where repo = 'acme/widgets' and number = $1 and reviewer = $2`, number, reviewer).Scan(&row); err != nil {
		t.Fatalf("read %s's review of #%d: %v", reviewer, number, err)
	}
	return row
}

// alicesEventApproval is alice's approval of #7 at head-7-a, review 7, which windowTestPull lists
// at the pull request's current head, head-7, with the same id and time: one review, whose listed
// commit GitHub moved to the head.
var alicesEventApproval = windowEventReview{author: "alice", authorType: "User", number: 7, id: 7, state: "approved",
	commit: "head-7-a", submitted: "2026-01-01T00:00:00Z"}

// alice approves head A of #7 (head-7-a) and the event carries A; a push then moves the pull request
// to B (head-7, the head row's), and GitHub's writers-only listing reports the same review at B.
// The pass keeps A, the head the authenticated event carried, confirms alice's write access, and
// keeps the event's provenance and alice's account type. Negative control: a reconcile that writes
// the listing's commit over the row, as one that deletes and rewrites the opinions does, holds B.
func TestTheReconcileKeepsTheEventHeadOfAnApproval(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, alicesEventApproval)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := reviewCommit(t, r, 7, "alice"); got != "head-7-a" {
		t.Fatalf("alice's approval after the listing reported it at head-7 holds %s, want head-7-a, the head her review event carried", got)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row = %q, want %q", got, want)
	}
}

// An event approval holds no write access until a writers-only read answers it; the read that lists
// alice confirms it and moves nothing else. Negative control: before the read, write_access is false.
func TestTheReconcileConfirmsTheWriteAccessOfAnEventApproval(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, alicesEventApproval)
	var before bool
	if err := r.pool.QueryRow(t.Context(), `select write_access from pull_request_reviews where repo = 'acme/widgets' and number = 7 and reviewer = 'alice'`).Scan(&before); err != nil || before {
		t.Fatalf("alice's event approval holds write_access %t (%v), want false before any writers-only read", before, err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := reviewCommit(t, r, 7, "alice"); got != "head-7-a" {
		t.Fatalf("alice's approval after the confirming read holds %s, want head-7-a", got)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after the confirming read = %q, want %q", got, want)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews = %q, want %q", got, want)
	}
}

// Once a writers-only read confirmed alice's event approval, a later one that no longer lists her
// (she lost write access) revokes it: the row stays, at its event head, with write_access false,
// and the window counts no approval of #7 and reads its reviews as read. Negative control: the
// first pass's read, which lists her, leaves write_access true.
func TestTheReconcileRevokesTheWriteAccessOfAnEventApproval(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, alicesEventApproval)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the confirming Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after the confirming read = %q, want %q", got, want)
	}
	fake.mu.Lock()
	fake.readers = map[string]bool{"alice": true}
	fake.direct[7] = windowTestPull(7, "main")
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the revoking Pass: %v", err)
	}
	if got := reviewCommit(t, r, 7, "alice"); got != "head-7-a" {
		t.Fatalf("alice's approval after the revoking read holds %s, want head-7-a", got)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=false read=true type=User"; got != want {
		t.Fatalf("alice's row after the revoking read = %q, want %q", got, want)
	}
	if got := windowReviewLines(t, r); len(got) != 0 {
		t.Fatalf("ReadWindow's reviews after the revoking read = %q, want none: alice can no longer write", got)
	}
	if windowReadsReviewsUnread(t, r, 7) {
		t.Fatalf("#7's reviews read as unread after a writers-only read answered every review, want them read")
	}
}

// A review event from an account that cannot write to the repository (a drive-by approval on a
// public repository) is kept with its event head after the writers-only read that leaves it out:
// write_access false, that read recorded, the pull request's reviews read, and no approval counted.
// A later pass and refresh read #7 from GitHub no more: an answered approval is no unconfirmed one
// (unconfirmedReview). Negative control: before the read, the window reads #7's reviews as unread,
// since no writers-only read has answered mallory's approval yet.
func TestANonWritersEventApprovalIsKeptAndCountsForNothing(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	mallory := windowEventReview{author: "mallory", authorType: "User", number: 7, id: 71, state: "approved",
		commit: "head-7", submitted: "2026-01-01T00:11:00Z"}
	recordWindowEventReview(t, r, mallory)
	if !windowReadsReviewsUnread(t, r, 7) {
		t.Fatalf("#7's reviews before any writers-only read read as read, want them unread")
	}
	answered := windowTestPull(7, "main")
	answered["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
		"nodes": []any{windowReviewNode("mallory", 7, 71)}}
	fake.mu.Lock()
	fake.pulls, fake.readers, fake.direct[7] = nil, map[string]bool{"mallory": true}, answered
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "mallory"), "APPROVED commit=head-7 from_event=true write_access=false read=true type=User"; got != want {
		t.Fatalf("mallory's row after the writers-only read = %q, want %q", got, want)
	}
	if got := windowReviewLines(t, r); len(got) != 0 {
		t.Fatalf("ReadWindow's reviews = %q, want none: mallory cannot write here", got)
	}
	if windowReadsReviewsUnread(t, r, 7) {
		t.Fatalf("#7's reviews read as unread after the writers-only read, want them read")
	}
	fake.mu.Lock()
	answering := fake.directReads
	fake.mu.Unlock()
	if answering != 1 {
		t.Fatalf("the pass read #7 directly %d times, want once: the writers-only read that answers mallory", answering)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.directReads != answering {
		t.Fatalf("a later refresh and pass read #7 directly %d more times, want none: mallory's approval was answered", fake.directReads-answering)
	}
}

// The listing can reach a review before its event does. The event then gives the row the head it
// carried, and keeps the write access the listing's writers-only read recorded, since it is the
// same review. Negative control: before the event, the row holds the listing's commit and no event
// provenance.
func TestAReviewEventGivesAListedReviewItsHead(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7 from_event=false write_access=true read=true type="; got != want {
		t.Fatalf("alice's listed row = %q, want %q", got, want)
	}
	recordWindowEventReview(t, r, alicesEventApproval)
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after her review's event = %q, want %q", got, want)
	}
}

// A later opinion of the same reviewer that only the listing shows replaces the event row: GitHub
// counts a reviewer's latest opinion, and the listing's commit gives that opinion no event head.
// Negative control: the event row before the pass holds its event head.
func TestALaterListedOpinionReplacesAnEventApproval(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, alicesEventApproval)
	if got := reviewCommit(t, r, 7, "alice"); got != "head-7-a" {
		t.Fatalf("alice's event row holds %s, want head-7-a", got)
	}
	later := windowTestPull(7, "main")
	later["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
		map[string]any{"databaseId": 8, "state": "CHANGES_REQUESTED", "submittedAt": "2026-01-01T00:05:00Z",
			"author": map[string]any{"login": "alice", "__typename": "User"}, "commit": map[string]any{"oid": "head-7"}},
	}}
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, later
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "CHANGES_REQUESTED commit=head-7 from_event=false write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after her later listed opinion = %q, want %q", got, want)
	}
}

// The listing names the event's own review, even with another time and at the pull request's
// current head: the same review id replaces nothing, so the row keeps its event head and its
// provenance, and the read changes only its write access. A later read that lists that review
// dismissed dismisses the row and leaves its head. Negative control: the event row before the
// reads holds no write access.
func TestTheSameListedReviewLeavesAnEventApprovalAtItsHead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, alicesEventApproval)
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=false read=false type=User"; got != want {
		t.Fatalf("alice's event row = %q, want %q", got, want)
	}
	listed := func(state string) map[string]any {
		pull := windowTestPull(7, "main")
		pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"databaseId": 7, "state": state, "submittedAt": "2026-01-01T00:09:00Z",
				"author": map[string]any{"login": "alice", "__typename": "User"}, "commit": map[string]any{"oid": "head-7"}},
		}}
		return pull
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{listed("APPROVED")}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after the listing named her review at another time = %q, want %q", got, want)
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, listed("DISMISSED")
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "DISMISSED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after the listing named her review dismissed = %q, want %q", got, want)
	}
}

// A listing that trails the event names an earlier review of the same reviewer, by time and by
// id: it replaces nothing, so the event's approval stands at its head, and the read changes only
// its write access. Negative control: the event row before the read holds no write access.
func TestAnEarlierListedReviewLeavesAnEventApprovalAtItsHead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, alicesEventApproval)
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=false read=false type=User"; got != want {
		t.Fatalf("alice's event row = %q, want %q", got, want)
	}
	earlier := windowTestPull(7, "main")
	earlier["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
		map[string]any{"databaseId": 5, "state": "CHANGES_REQUESTED", "submittedAt": "2025-12-31T23:50:00Z",
			"author": map[string]any{"login": "alice", "__typename": "User"}, "commit": map[string]any{"oid": "head-7"}},
	}}
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, earlier
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7-a from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("alice's row after a listing of her earlier review = %q, want %q", got, want)
	}
}

// The release before this one writes pull_request_reviews with no word of an event's provenance:
// its listing write moves a row's commit, and its write of a later listed opinion replaces a kept
// row's review, each leaving head_from_event as it was. Either would show a listing's head as an
// event's, so the table takes the provenance away from such a write (the migration's trigger):
//   - its write of the listing's head over alice's event approval of the same review;
//   - bob's event approval, dismissed (a write that moves neither commit nor review, which keeps its
//     provenance), then replaced by a later listed approval of another review.
//
// Negative control: this release's own event write of a later opinion keeps its provenance.
func TestAnOlderBuildsRewriteOfAnEventRowTakesItsProvenance(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	recordWindowEventReview(t, r, alicesEventApproval)
	if _, err := r.pool.Exec(ctx, `update pull_request_reviews set commit_sha = 'head-7' where repo = 'acme/widgets' and number = 7 and reviewer = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if got, want := reviewRow(t, r, 7, "alice"), "APPROVED commit=head-7 from_event=false write_access=false read=false type=User"; got != want {
		t.Fatalf("alice's row after an older build moved its commit = %q, want %q", got, want)
	}

	recordWindowEventReview(t, r, windowEventReview{author: "bob", authorType: "User", number: 7, id: 9, state: "approved",
		commit: "head-7-a", submitted: "2026-01-01T00:01:00Z"})
	if _, err := r.pool.Exec(ctx, `update pull_request_reviews set state = 'DISMISSED' where repo = 'acme/widgets' and number = 7 and reviewer = 'bob'`); err != nil {
		t.Fatal(err)
	}
	if got, want := reviewRow(t, r, 7, "bob"), "DISMISSED commit=head-7-a from_event=true write_access=false read=false type=User"; got != want {
		t.Fatalf("bob's row after its dismissal = %q, want %q", got, want)
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_reviews set review_id = 10, state = 'APPROVED', commit_sha = 'head-7', submitted_at = '2026-01-01T00:02:00Z', write_access = true
		where repo = 'acme/widgets' and number = 7 and reviewer = 'bob'`); err != nil {
		t.Fatal(err)
	}
	if got, want := reviewRow(t, r, 7, "bob"), "APPROVED commit=head-7 from_event=false write_access=true read=false type=User"; got != want {
		t.Fatalf("bob's row after an older build's write of a later listed approval = %q, want %q", got, want)
	}

	recordWindowEventReview(t, r, windowEventReview{author: "carol", authorType: "User", number: 7, id: 11, state: "approved",
		commit: "head-7-a", submitted: "2026-01-01T00:03:00Z"})
	recordWindowEventReview(t, r, windowEventReview{author: "carol", authorType: "User", number: 7, id: 12, state: "approved",
		commit: "head-7", submitted: "2026-01-01T00:04:00Z"})
	if got, want := reviewRow(t, r, 7, "carol"), "APPROVED commit=head-7 from_event=true write_access=false read=false type=User"; got != want {
		t.Fatalf("carol's row after this release's event of her later review = %q, want %q", got, want)
	}
}

// GraphQL spells an App's account `reviewer` as it spells a person `reviewer`, and the window keys
// both by that one login (windowReviewer). A writers-only read that lists the App reviewer[bot] as
// a writer says nothing of the person: their event approval stays without write access. Negative
// control: a read that lists the person, by their account type, confirms it.
func TestAWriterAppsListingConfirmsNoPersonsApprovalOfTheSameLogin(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowEventReview(t, r, windowEventReview{author: "reviewer", authorType: "User", number: 7, id: 21, state: "approved",
		commit: "head-7", submitted: "2026-01-01T00:21:00Z"})
	listed := func(id int, kind, submitted string) map[string]any {
		pull := windowTestPull(7, "main")
		pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"databaseId": id, "state": "APPROVED", "submittedAt": submitted,
				"author": map[string]any{"login": "reviewer", "__typename": kind}, "commit": map[string]any{"oid": "head-7"}},
		}}
		return pull
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, listed(20, "Bot", "2026-01-01T00:20:00Z")
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "reviewer"), "APPROVED commit=head-7 from_event=true write_access=false read=true type=User"; got != want {
		t.Fatalf("the person's row after a read that listed the App reviewer[bot] = %q, want %q", got, want)
	}
	// The person's approval now counts for nothing and keeps nothing retained, so GitHub's open list,
	// which lists a pull request a writer approved, brings #7 back.
	fake.mu.Lock()
	fake.pulls = []map[string]any{listed(21, "User", "2026-01-01T00:21:00Z")}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := reviewRow(t, r, 7, "reviewer"), "APPROVED commit=head-7 from_event=true write_access=true read=true type=User"; got != want {
		t.Fatalf("the person's row after a read that listed the person = %q, want %q", got, want)
	}
}
