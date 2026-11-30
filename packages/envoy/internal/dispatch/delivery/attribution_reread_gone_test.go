package delivery

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storedTrailerKeys is what a texts row holds of the two trailer sources the reading answers
// (attribution_keys): the keys the body's `Dispatch:` lines name and the keys the commit
// messages' do.
func storedTrailerKeys(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (body, commits []string) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select body_trailer_keys, commit_trailer_keys from pull_request_texts
		where repo = $1 and number = $2`, repo, number).Scan(&body, &commits); err != nil {
		t.Fatalf("read the trailer keys of %s#%d: %v", repo, number, err)
	}
	return body, commits
}

// TestAPullRequestGoneFromGitHubKeepsTheTextsItHas: a pull request whose texts a read stored, and
// that GitHub then answers gone, keeps those texts and the issue the statement reads from them.
// The facts line's read is refused, so the row is stamped (attribution_absent_at where the proof
// of absence came, facts_refused_at else) and never written over with nothing: a row whose texts
// were dropped, or whose issue a refusal cleared, would leave every result at its head standing
// at no basis. Its timeline row is not marked unfetchable either, since a results row of the pull
// request is stored (MarkPullRequestUnfetchable): it is complete, and the timeline's metrics read
// it.
//
// #503's texts hold an issue in every source, so a read that wrote the row over with nothing, or
// with another pull request's answer, differs from what is stored here.
func TestAPullRequestGoneFromGitHubKeepsTheTextsItHas(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	seedDeliverySettings(t, ctx, pool)
	const number = 503
	pull := firstSourcePull{
		title: "feat: the work", body: "Closes #12.\n\nDispatch: " + issues.own, branch: "agent/" + issues.own,
		commits: []string{"Do the work\n\nDispatch: " + issues.own + "\nOmp-Session: session-gone"},
		merged:  true,
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, nil)
	if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}
	stored, found := storedTextsOf(t, ctx, pool, "acme/gadgets", number)
	if !found {
		t.Fatalf("#%d has no texts row after its read, so a read that dropped one would show nothing", number)
	}
	bodyTrailer, _ := storedTrailerKeys(t, ctx, pool, "acme/gadgets", number)
	if len(bodyTrailer) == 0 || len(stored.titleKeys) == 0 || len(stored.citedIssues) == 0 || len(stored.branchKeys) == 0 {
		t.Fatalf("#%d's texts hold body trailer keys %v, title keys %v, cited issues %v and branch keys %v; want each named, else a read over with nothing would look like a kept text",
			number, bodyTrailer, stored.titleKeys, stored.citedIssues, stored.branchKeys)
	}

	// GitHub answers the pull request gone, and proves its repository still holds no such pull
	// request, so the facts line stamps the row absent.
	gone := newFakeGitHub(t)
	gone.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	// A texts row that does not describe the stored head puts the pull request in the facts line
	// (factsLineJudged), which is the read GitHub refuses here.
	if _, err := pool.Exec(ctx, `update pull_request_texts set head_sha = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
		where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("store #%d's texts as the texts of another head: %v", number, err)
	}
	reconcile := NewReconcile(pool, gone.newTestClient(), events.NewBroker(), unrenamed())
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now(), newAbsenceBudget()); err != nil {
		t.Fatalf("read the facts line: %v", err)
	}

	after, found := storedTextsOf(t, ctx, pool, "acme/gadgets", number)
	if !found {
		t.Fatalf("after GitHub answered #%d gone its texts row is gone, want it kept: the refusal is no read of the pull request", number)
	}
	after.headSHA = stored.headSHA
	if !reflect.DeepEqual(after, stored) {
		t.Errorf("after GitHub answered #%d gone its texts read\n  %+v\nwant\n  %+v", number, after, stored)
	}
	var unfetchable bool
	if err := pool.QueryRow(ctx, `select unfetchable_at is not null from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&unfetchable); err != nil {
		t.Fatalf("read #%d's timeline row: %v", number, err)
	}
	if unfetchable {
		t.Errorf("after GitHub answered #%d gone its timeline row is marked unfetchable, want it complete and in the timeline's metrics: a results row of it is stored", number)
	}
	var stamped bool
	if err := pool.QueryRow(ctx, `select attribution_absent_at is not null or attribution_refused_at is not null
		from pull_request_heads where repo = 'acme/gadgets' and number = $1`, number).Scan(&stamped); err != nil {
		t.Fatalf("read #%d's results row: %v", number, err)
	}
	if !stamped {
		t.Errorf("after GitHub answered #%d gone its results row is stamped neither absent nor refused, so the facts line reads it first at every pass", number)
	}
}
