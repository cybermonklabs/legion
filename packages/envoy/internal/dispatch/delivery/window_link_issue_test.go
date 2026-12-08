package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A pull request whose attribution a read decided names no issue is ranked by the issue whose
// external link is its own URL: an issue whose work spans two repositories links its pull request
// in the second, and the attribution, which holds an issue to the repository it resolves to
// (attributionHeld), never gives that pull request to it. Q (#20) and P (#30, LINK-2 at board rank
// 0020) are ready, and their changes conflict. GDGT-1, at board rank 0010 in acme/gadgets, links Q,
// so the window ranks Q above P: Q is free and P is held by Q. So it is where the link spells Q's
// URL in another case, or under the name acme/widgets had before a rename the process holds, and
// where links of two issues name Q under two spellings, the first key in byte order ranks it.
// The link stands in only where the attribution names no issue: Q credited to LINK-3 (0030) stays
// there, held by P, though GDGT-1 links it too. Q that no issue links has no issue and is held by P,
// and Q whose attribution no read has decided is not read, so neither head gets a new success. A link added
// and then removed moves Q's rank only once the read each change owes answers it: until then Q is
// not read and nothing succeeds, though a head write has stamped Q's row read meanwhile.
//
// Negative controls: a window that ranks Q by its attribution alone ranks Q with no issue, held by
// P, in each row GDGT-1's link should free it in; one that takes the link over the attribution
// ranks Q by GDGT-1 in the row LINK-3 credits it.
func TestWindowIssueFromExternalLink(t *testing.T) {
	t.Parallel()
	const (
		q, p    = "head-20", "head-30"
		qURL    = "https://github.com/acme/widgets/pull/20"
		pending = "failure Not judged: the Dispatch issue of #20"
	)
	qFirst := map[string]string{q: windowFree(20), p: "failure Held by #20"}
	pFirst := map[string]string{q: "failure Held by #30", p: windowFree(30)}
	notJudged := map[string]string{q: pending, p: pending}
	// renamed is the Attributor of a process whose boot read the pair oldco/widgets to acme/widgets.
	renamed := NewAttributor(refs.NewRenames([]store.RepoRename{{From: "oldco/widgets", To: "acme/widgets"}})).
		WithMergeWindow([]string{"acme/widgets"})
	type link struct{ issue, url string }
	for _, row := range []struct {
		name       string
		attributed string // Q's issue as its attribution's read left it, "" for none
		links      []link // in the order they are stored
		unread     bool   // no read has decided Q's attribution
		renamed    bool   // the window loads through renamed
		unrenamed  string // with renamed, Q's rank through a process that holds no pair
		rank       string
		want       map[string]string
	}{
		{name: "an issue of another repository links it", links: []link{{"GDGT-1", qURL}}, rank: "GDGT-1", want: qFirst},
		{name: "the link spells the URL in another case", links: []link{{"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}}, rank: "GDGT-1", want: qFirst},
		{name: "the link names the repository's old name", links: []link{{"GDGT-1", "https://github.com/oldco/widgets/pull/20"}},
			renamed: true, unrenamed: "no issue", rank: "GDGT-1", want: qFirst},
		{name: "two issues link it under two spellings", links: []link{{"GDGT-2", qURL}, {"GDGT-1", "https://github.com/OldCo/Widgets/pull/20"}},
			renamed: true, unrenamed: "GDGT-2", rank: "GDGT-1", want: qFirst},
		{name: "its attribution names another issue that links it", attributed: "LINK-3",
			links: []link{{"LINK-3", qURL}, {"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}}, rank: "LINK-3", want: pFirst},
		{name: "no issue links it", rank: "no issue", want: pFirst},
		{name: "no read has decided its attribution", links: []link{{"GDGT-1", qURL}}, unread: true, rank: "not read", want: notJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedIssueLinkWindow(t, ctx, pool, row.attributed)
			for _, l := range row.links {
				if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, l.issue, l.url); err != nil {
					t.Fatalf("link %s from %s: %v", l.url, l.issue, err)
				}
			}
			if row.unread {
				if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 20`); err != nil {
					t.Fatal(err)
				}
			}
			a := windowAttributor()
			if row.renamed {
				if got := windowRankBy(t, ctx, pool, a, 20); got != row.unrenamed {
					t.Fatalf("setup: through a process that holds no rename pair #20 ranks by %s, want %s", got, row.unrenamed)
				}
				a = renamed
			}
			if got := windowRankBy(t, ctx, pool, a, 20); got != row.rank {
				t.Fatalf("#20 ranks by %s, want %s", got, row.rank)
			}
			requireVerdicts(t, row.name, windowVerdictsBy(t, ctx, pool, a), row.want)
		})
	}

	t.Run("a link added and then removed", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx, pool := t.Context(), r.pool
		seedIssueLinkWindow(t, ctx, pool, "")
		fake.mu.Lock()
		fake.rest[20] = linkTestPull(20, "the work")
		fake.mu.Unlock()
		a := windowAttributor()
		require := func(step, rank string, want map[string]string) {
			t.Helper()
			if got := windowRankBy(t, ctx, pool, a, 20); got != rank {
				t.Fatalf("%s: #20 ranks by %s, want %s", step, got, rank)
			}
			requireVerdicts(t, step, windowVerdictsBy(t, ctx, pool, a), want)
		}
		// refresh runs the window's refresh, whose read of #20 answers the link change it owes: no
		// issue of acme/widgets links #20, so its attribution names none.
		refresh := func(step string) {
			t.Helper()
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			got, owed := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), linkReadOwed(t, ctx, pool, "acme/widgets", 20)
			if got != "no issue, read" || owed {
				t.Fatalf("%s: #20 is %s with its link's read owed %v, want no issue, read, and no read owed", step, got, owed)
			}
		}
		require("before the link", "no issue", pFirst)

		linkPull(t, ctx, pool, "GDGT-1", qURL)
		// A head write that stamps the row read leaves the read the link owes owed
		// (TestAHeadWriteBetweenALinkAndItsReadLeavesTheReadOwed).
		seedReadHead(t, ctx, pool, "acme/widgets", 20, "open", "")
		if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "no issue, read" || !linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
			t.Fatalf("setup: #20 after the link and a head write = %s, want no issue, read, with its link's read owed", got)
		}
		require("while the read GDGT-1's link owes is pending", "not read", notJudged)

		refresh("the read GDGT-1's link owes")
		require("once a read answers GDGT-1's link", "GDGT-1", qFirst)

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = 'GDGT-1' and url = $1`, qURL); err != nil {
			t.Fatal(err)
		}
		commitLinkChange(t, ctx, pool, tx, a, []string{qURL})
		require("while the read the link's removal owes is pending", "not read", notJudged)

		refresh("the read the link's removal owes")
		require("once a read answers the link's removal", "no issue", pFirst)
	})
}

// seedIssueLinkWindow writes the window of TestWindowIssueFromExternalLink: acme/widgets read just
// now; LINK-1 to LINK-3 of acme/widgets at board ranks 0010 to 0030, and GDGT-1 at 0010 and GDGT-2
// at 0030 of acme/gadgets; #30, crediting LINK-2, and #20, crediting attributed ("" for nobody),
// both ready, as a read left their head rows.
func seedIssueLinkWindow(t *testing.T, ctx context.Context, pool *store.Pool, attributed string) {
	t.Helper()
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 3)
	seedGadgetsIssue(t, ctx, pool, 1)
	seedGadgetsIssue(t, ctx, pool, 2)
	for key, rank := range map[string]string{"LINK-1": "0010", "LINK-2": "0020", "LINK-3": "0030", "GDGT-1": "0010", "GDGT-2": "0030"} {
		setIssueRank(t, ctx, pool, key, rank)
	}
	seedReadyPull(t, ctx, pool, 20, attributed)
	seedReadyPull(t, ctx, pool, 30, "LINK-2")
}

// windowRankBy is how the snapshot a loads ranks pull request number of acme/widgets: by the issue
// it names, "no issue", or "not read".
func windowRankBy(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor, number int) string {
	t.Helper()
	s, err := a.LoadWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	for _, pr := range s.PullRequests {
		switch {
		case pr.Number != number:
			continue
		case !pr.Rank.Known:
			return "not read"
		case !pr.Rank.HasIssue:
			return "no issue"
		}
		return pr.Rank.IssueKey
	}
	t.Fatalf("#%d is not in the window's snapshot", number)
	return ""
}
