package api

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The refresh's runner makes the lines pass after the words refresh, under the same lease: a
// database migrated with search items, whose words refresh is open and whose lines pass has not
// begun, ends with both records done and the linked issue's row holding its pull request's lines,
// which no writer wrote while the words refresh ran; and a runner whose records both read done
// returns at once, arming no wait.
//
// Negative control: a runner that makes the words refresh alone leaves the lines pass not begun
// and the row without its lines.
func TestTheRefreshRunnerMakesTheLinesPassAfterTheWordsRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	searchItemsCommit(t, database, "an issue and its pull request", []searchItemsStatement{
		insertSearchIssue("SRCH-2", 2, "Keep the kite aloft"),
		searchItemsSQL(`
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, url)
			values ('example/kite', 99, repeat('9', 40), 'merged', 'SRCH-2', 'fix: the kite holds its string',
			        'https://github.com/example/kite/pull/99')`),
		searchItemsSQL(`update search_items_lines_refresh set kind = '', id = '', begun = false, done = false, completed_at = null`),
		searchItemsSQL(`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`),
	})
	drainSearchItems(t, ctx, database)
	text := func() string {
		t.Helper()
		var text string
		if err := database.Pool.QueryRow(ctx, `select text from search_items where kind = 'issue' and id = 'SRCH-2'`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	if before := text(); strings.Contains(before, "example/kite") {
		t.Fatalf("before the lines pass the issue's text = %q, want no line of its pull request", before)
	}

	fake := clocktest.New(fillClockStart)
	leases := sweepLeases(t, database)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsRefreshOn(ctx, fake, database, leases, nil)
	}()
	testwait.Receive(t, "the words refresh and the lines pass to finish", returned)
	if refreshed, err := database.SearchItemsRefreshDone(ctx); err != nil || !refreshed {
		t.Errorf("SearchItemsRefreshDone = %v, %v; want true", refreshed, err)
	}
	if lined, err := database.IssueLinesRefreshDone(ctx); err != nil || !lined {
		t.Errorf("IssueLinesRefreshDone = %v, %v; want true", lined, err)
	}
	if after, want := text(), "SRCH-2 Keep the kite aloft\nexample/kite\n#99 fix the kite holds its string\n"; !strings.HasPrefix(after, want) {
		t.Errorf("after the runner the issue's text = %q, want it to begin %q", after, want)
	}

	again := make(chan struct{})
	go func() {
		defer close(again)
		runSearchItemsRefreshOn(ctx, fake, database, leases, nil)
	}()
	testwait.Receive(t, "the finished passes to return without trying for the lease", again)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the finished passes armed %v, a wait for another try at the lease", armed)
	}
}
