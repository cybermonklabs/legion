package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storedAttribution is what a delivery row holds that the attribution reads: its six inputs, its
// session trailers and its issue. A column that holds null reads as a nil slice, and an empty
// array as an empty one.
type storedAttribution struct {
	titleKeys, citedIssues, branchKeys, commitKeys, bodyTrailerKeys, commitTrailerKeys, sessions []string
	issue                                                                                        *string
}

func readStoredAttribution(t *testing.T, ctx context.Context, pool *store.Pool, number int) storedAttribution {
	t.Helper()
	var row storedAttribution
	if err := pool.QueryRow(ctx, `
		select attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, sessions, issue_key
		from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`, number).Scan(
		&row.titleKeys, &row.citedIssues, &row.branchKeys, &row.commitKeys,
		&row.bodyTrailerKeys, &row.commitTrailerKeys, &row.sessions, &row.issue); err != nil {
		t.Fatalf("read #%d's attribution: %v", number, err)
	}
	return row
}

// sameStoredAttribution reports whether a and b hold the same arrays, null apart from empty, and
// the same issue.
func sameStoredAttribution(a, b storedAttribution) bool {
	for _, pair := range [][2][]string{
		{a.titleKeys, b.titleKeys}, {a.citedIssues, b.citedIssues}, {a.branchKeys, b.branchKeys},
		{a.commitKeys, b.commitKeys}, {a.bodyTrailerKeys, b.bodyTrailerKeys},
		{a.commitTrailerKeys, b.commitTrailerKeys}, {a.sessions, b.sessions},
	} {
		if (pair[0] == nil) != (pair[1] == nil) || !slices.Equal(pair[0], pair[1]) {
			return false
		}
	}
	return creditedTo(a.issue) == creditedTo(b.issue)
}

func (row storedAttribution) String() string {
	return fmt.Sprintf("title %v, cited %v, branch %v, commits %v, body trailer %v, commit trailer %v, sessions %v, issue %q",
		row.titleKeys, row.citedIssues, row.branchKeys, row.commitKeys, row.bodyTrailerKeys, row.commitTrailerKeys,
		row.sessions, creditedTo(row.issue))
}

// TestAPullRequestGoneFromGitHubKeepsTheInputsItHas: the backfill reads again a delivery row whose
// inputs are stored but unread — its trailer keys were never read (pull request 503), so no whole
// read stored them (attribution_whole_read_at null), or an edit after the merge asked for a fresh
// read (pull request 504). When GitHub answers that the pull request is gone, neither row is marked
// unfetchable: each is complete, the timeline's metrics read it, and nothing clears that mark. Nor
// does either lose the inputs it has. Neither is stored back (StoreGoneAttributionInputs): the
// inputs of 503 are of no whole read, so storing them back would have the walk judge them as read,
// and those of 504 are the text from before the edit. So each keeps its inputs, its sessions and
// its issue exactly, 503 its null trailer columns and 504 its stale mark, and the walk judges
// nothing of either until a read of GitHub answers; the gone answer backs each off
// (attributionGoneBackOff), so the backfill does not list either again before its retry time.
//
// The pull request names something in every input, so an input written over with an empty array,
// or with another read's, differs from the one stored, and the check before the read fails the
// test where the fixture would not show that.
func TestAPullRequestGoneFromGitHubKeepsTheInputsItHas(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	fake := newFakeGitHub(t)
	pull := firstSourcePull{
		title: "feat: the work", body: "Closes #12.\n\nDispatch: " + issues.own, branch: "agent/" + issues.own,
		commits: []string{"Do the work\n\nDispatch: " + issues.own + "\nOmp-Session: session-gone"},
		merged:  true,
	}
	for _, number := range []int{503, 504} {
		fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
		storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.own)
	}
	stored := readStoredAttribution(t, ctx, pool, 504)
	for name, column := range map[string][]string{
		"title keys": stored.titleKeys, "cited issues": stored.citedIssues, "branch keys": stored.branchKeys,
		"commit keys": stored.commitKeys, "body trailer keys": stored.bodyTrailerKeys,
		"commit trailer keys": stored.commitTrailerKeys, "sessions": stored.sessions,
	} {
		if len(column) == 0 {
			t.Fatalf("the fixture stores no %s (%s): an overwrite with an empty array would look like a kept input", name, stored)
		}
	}
	eraseFirstSourceTrailerKeys(t, ctx, pool, 503)
	erased := readStoredAttribution(t, ctx, pool, 503)
	if err := ForgetAttributionInputs(ctx, pool, "acme/gadgets", 504); err != nil {
		t.Fatalf("forget #504's inputs, as an edit after the merge does: %v", err)
	}

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	for number, want := range map[int]storedAttribution{503: erased, 504: stored} {
		var unfetchable bool
		if err := pool.QueryRow(ctx, `select unfetchable_at is not null from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
			number).Scan(&unfetchable); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if unfetchable {
			t.Errorf("after GitHub answered #%d gone it is marked unfetchable, want it complete and in the timeline's metrics", number)
		}
		if got := readStoredAttribution(t, ctx, pool, number); !sameStoredAttribution(got, want) {
			t.Errorf("after GitHub answered #%d gone it holds\n  %s\nwant\n  %s", number, got, want)
		}
	}
	listed, err := ListUnreadAttributionPullRequests(ctx, pool, attributionBackfillRows)
	if err != nil {
		t.Fatalf("list the unread rows: %v", err)
	}
	if len(listed) != 0 {
		t.Errorf("the backfill still lists %d rows after GitHub answered both gone, want none: each is backed off", len(listed))
	}
	for number, wantStale := range map[int]bool{503: false, 504: true} {
		var stale, backedOff bool
		if err := pool.QueryRow(ctx, `
			select attribution_inputs_stale, attribution_retry_after > now() from delivery_pull_requests where repo = 'acme/gadgets' and number = $1
		`, number).Scan(&stale, &backedOff); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if stale != wantStale || !backedOff {
			t.Errorf("after GitHub answered #%d gone it holds stale %v and a retry time ahead %v, want stale %v and a retry time ahead", number, stale, backedOff, wantStale)
		}
	}
}
