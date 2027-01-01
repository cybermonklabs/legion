//go:build testhooks

package delivery_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func (w *cutWindow) peerVerdict(t *testing.T) mergewindow.PullRequestVerdict {
	t.Helper()
	var now time.Time
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	load := w.h.Attributor.LoadWindowSnapshot
	if w.bot {
		load = w.h.Attributor.LoadEveryWindowSnapshot
	}
	s, err := load(t.Context(), w.h.Store.Pool, cutRepo, now)
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
	}
	for _, head := range mergewindow.Evaluate(s, answers).Heads {
		for _, pr := range head.PullRequests {
			if pr.Number == 30 {
				return pr
			}
		}
	}
	t.Fatal("the window judges no #30")
	return mergewindow.PullRequestVerdict{}
}

// TestAPeersEventOwesTheReadOfItsIssueOnlyWhereItCanChangeIt: #20 and #30 change one line of one
// file each, so each conflicts with the other, and an event of #20 reaches the intake as the
// listener publishes it (contracts.GithubEnvelope), its body cut where it is longer than the
// listener keeps, with the inputs of the whole body. #30's issue ranks above #20's LINK-1 and below
// LINK-3. An event that cannot change #20's issue leaves it decided and reads nothing of GitHub,
// whether or not a write stored #20's commit keys; an event that changes it lands the new issue at
// once, reading GitHub only for commits that can decide it; a pull request whose fork was deleted
// credits nobody and reads nothing; so the evaluator writes #30's check run once across the
// event's pass and the next. Only an envelope that carries neither the whole body nor its inputs
// leaves #20's issue owed for the next pass, as an older listener's does. The want values are what
// GitHub, the head row and #30's check run show: the requests the intake sends, every request
// naming #20 after the event (the delivery reconcile and both passes), and each create and update
// of #30's check run.
func TestAPeersEventOwesTheReadOfItsIssueOnlyWhereItCanChangeIt(t *testing.T) {
	t.Parallel()
	trailed := cutPull{title: "feat: the work", body: cutProse + "\n\nDispatch: LINK-1", head: "x"}
	trailedShort := cutPull{title: "feat: the work", body: "The work.\n\nDispatch: LINK-1", head: "x"}
	committed := cutPull{title: "feat: the work", body: cutProse, head: "x", commits: []string{"feat: the work\n\nDispatch: LINK-1"}}
	committedShort := with(committed, func(p *cutPull) { p.body = "The work." })
	mentioned := cutPull{title: "feat: the work", body: cutProse, head: "x", commits: []string{"feat: the work for LINK-1"}}
	missing := cutPull{title: "feat: the work", body: cutProse + "\n\nDispatch: MISSING-1", head: "x", commits: []string{"feat: the work\n\nDispatch: LINK-1"}}
	const (
		pulls   = "GET /repos/" + cutRepo + "/pulls/20"
		commits = "GET /repos/" + cutRepo + "/pulls/20/commits"
	)
	for _, row := range []struct {
		name          string
		bot           bool
		before, after cutPull
		clear         string
		refresh       bool
		prior         *cutEvent
		event         *cutEvent
		intake        []string
		head          cutHead
		first         cutVerdict
		final         *cutVerdict
		writes        [2]int
		reads         []string
		again         bool
	}{
		{name: "a cut edit that changes nothing", bot: true, before: trailed, after: trailed,
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut edit of the body's prose under the same Dispatch line", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = "A clearer opening. "+p.body, 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "an uncut edit of the body's prose under the same Dispatch line", bot: true, before: trailedShort,
			after: with(trailedShort, func(p *cutPull) { p.body, p.edited = "The work, said better.\n\nDispatch: LINK-1", 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut edit of the body's Dispatch line", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = cutProse+"\n\nDispatch: LINK-3", 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "LINK-3", claim: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a cut edit of the title's issue key", before: trailed,
			after: with(trailed, func(p *cutPull) { p.title = "LINK-3: the work" }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "an uncut auto-merge of a pull request its commits credit", before: committedShort, after: committedShort,
			event: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1},
			head:  cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut auto-merge of a pull request its commits credit", before: committed, after: committed,
			event: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1},
			head:  cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}, again: true},
		{name: "a cut auto-merge of a pull request its commits credit, whose row stores no commit keys", before: committed, after: committed,
			clear: clearKeys, event: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1},
			head: cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut auto-merge of a pull request its commits credit, whose row stores neither commit keys nor read inputs", before: committed, after: committed,
			clear: clearKeysAndInputs, event: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1},
			head: cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0},
			reads: []string{pulls, commits}, again: true},
		{name: "a cut auto-merge of a pull request whose last refresh GitHub refused the commit list of", before: committed,
			after: with(committed, func(p *cutPull) { p.commitsRefused = true }), clear: clearKeys, refresh: true,
			event:  &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-1", read: false, complete: false}, first: cutFree, writes: [2]int{1, 0},
			reads: []string{pulls, commits}},
		{name: "a cut auto-merge at a head whose push GitHub refused the commit list of", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}
			}),
			prior:  &cutEvent{kind: "pr", action: "synchronize", at: 1, refuses: true},
			event:  &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 2},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a cut ready for review of a pull request its commits credit", before: committed, after: committed,
			event: &cutEvent{kind: "pr", action: "ready_for_review", at: 1},
			head:  cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut reopen of a pull request its commits credit", before: committed, after: committed,
			event: &cutEvent{kind: "pr", action: "reopened", at: 1},
			head:  cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut open of a pull request its commits credit", before: committed, after: committed,
			event: &cutEvent{kind: "pr", action: "opened", at: 1},
			head:  cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut edit of the base of a pull request its commits credit", before: committed,
			after:  with(committed, func(p *cutPull) { p.base = "release" }),
			event:  &cutEvent{kind: "pr", action: "edited", at: 1},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut push whose commits name another issue", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}
			}),
			event:  &cutEvent{kind: "pr", action: "synchronize", at: 1},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a cut push whose commit list GitHub refuses", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits, p.commitsRefused = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}, true
			}),
			event:  &cutEvent{kind: "pr", action: "synchronize", at: 1},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-1", read: false, complete: false}, first: cutFree, writes: [2]int{1, 0},
			reads: []string{pulls, commits}},
		{name: "a cut edit that adds a body mention to a pull request a commit mention credits, whose row stores no commit keys", before: mentioned,
			after: with(mentioned, func(p *cutPull) { p.body, p.edited = p.body+" It builds on LINK-3.", 1 }),
			clear: clearKeys, event: &cutEvent{kind: "pr", action: "edited", at: 1},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a body edit whose event never reached Dispatch, then a label, on a row that stores no commit keys", before: mentioned,
			after: with(mentioned, func(p *cutPull) { p.body, p.edited = p.body+" It builds on LINK-3.", 1 }),
			clear: clearKeys, event: &cutEvent{kind: "pr", action: "labeled", at: 2},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a body edit whose event never reached Dispatch, then a label, on a row that stores neither commit keys nor read inputs", before: mentioned,
			after: with(mentioned, func(p *cutPull) { p.body, p.edited = p.body+" It builds on LINK-3.", 1 }),
			clear: clearKeysAndInputs, event: &cutEvent{kind: "pr", action: "labeled", at: 2},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "an edit whose event never reached Dispatch drops a Dispatch line naming no issue, then a label, on a row that stores neither commit keys nor read inputs", before: missing,
			after: with(missing, func(p *cutPull) { p.body, p.edited = cutProse, 1 }),
			clear: clearKeysAndInputs, event: &cutEvent{kind: "pr", action: "labeled", at: 2},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "an uncut edit older than the event the row holds", before: trailedShort,
			after: with(trailedShort, func(p *cutPull) { p.body = "A clearer opening. " + p.body }),
			prior: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 2},
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a review", bot: true, before: trailed, after: trailed,
			event: &cutEvent{kind: "review", action: "submitted", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a comment", bot: true, before: trailed, after: trailed,
			event: &cutEvent{kind: "comment", action: "created", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a body edit whose event never reached Dispatch", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = cutProse+"\n\nDispatch: LINK-3", 1 }),
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, final: &cutHeld,
			writes: [2]int{1, 1}, reads: []string{pulls}},
		{name: "a cut edit from a listener that sends no body inputs", before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = "A clearer opening. "+p.body, 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, noInputs: true},
			head:  cutHead{issue: "LINK-1", read: false, complete: false}, first: cutFree,
			writes: [2]int{1, 0}, reads: []string{pulls}},
		{name: "a cut edit from a listener that sends no body inputs, in a repository whose merge bot is on", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = "A clearer opening. "+p.body, 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, noInputs: true},
			head:  cutHead{issue: "LINK-1", read: false, complete: false}, first: cutNotJudged, final: &cutFree,
			writes: [2]int{0, 1}, reads: []string{pulls}},
		{name: "a cut edit of a pull request whose fork was deleted", before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited, p.forkDeleted = "A clearer opening. "+p.body, 1, true }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "none", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "an uncut edit of a pull request whose fork was deleted", before: trailedShort,
			after: with(trailedShort, func(p *cutPull) { p.body, p.edited, p.forkDeleted = "A clearer opening. "+p.body, 1, true }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "none", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut edit of a pull request whose fork was deleted, in a repository whose merge bot is on", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited, p.forkDeleted = "A clearer opening. "+p.body, 1, true }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "none", claim: noClaim, read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "an uncut edit of a pull request whose fork was deleted, in a repository whose merge bot is on", bot: true, before: trailedShort,
			after: with(trailedShort, func(p *cutPull) { p.body, p.edited, p.forkDeleted = "A clearer opening. "+p.body, 1, true }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1},
			head:  cutHead{issue: "none", claim: noClaim, read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, intake := newCutWindow(t, row.bot, row.before)
			if got := verdictOf(w.peerVerdict(t)); got != cutFree {
				t.Fatalf("setup: #30 before #20's event is %s, want free", got)
			}
			w.clear(t, row.clear)
			w.show(row.after)
			if row.refresh {
				if err := w.h.Attributor.RefreshPullRequestHead(t.Context(), w.h.Store.Pool, w.h.GitHubClient(), nil, nil, cutRepo, 20, time.Now()); err != nil {
					t.Fatalf("the refresh of #20 before its event: %v", err)
				}
			}
			latest := row.after.edited
			for _, e := range []*cutEvent{row.prior, row.event} {
				if e != nil {
					latest = max(latest, e.at)
				}
			}
			if latest > 0 {
				w.touch(latest)
			}
			if row.prior != nil {
				w.refuseCommits(row.prior.refuses || row.after.commitsRefused)
				intake.Route(t, "delivery-prior", w.envelope(t, "delivery-prior", *row.prior, row.after))
			}
			sent := len(w.requests())
			if row.event != nil {
				w.refuseCommits(row.event.refuses || row.after.commitsRefused)
				intake.Route(t, "delivery-event", w.envelope(t, "delivery-event", *row.event, row.after))
			}
			w.refuseCommits(row.after.commitsRefused)
			if got := requestLines(w.requests()[sent:]); !slices.Equal(got, linesOr(row.intake)) {
				t.Errorf("the intake sent GitHub %q for #20's event, want %q", got, linesOr(row.intake))
			}
			want := row.head
			want.head = w.heads[row.after.head]
			if row.event == nil {
				want.head = w.heads[row.before.head]
			}
			if !row.bot || want.claim == "" {
				want.claim = "none"
			}
			if got := w.head(t); got != want {
				t.Errorf("#20's head row right after its event = %+v, want %+v", got, want)
			}
			after := len(w.requests())
			if row.after.head != row.before.head {
				w.h.Settle(20, w.heads[row.after.head])
				w.h.Refresh()
			}

			w.h.Pass()
			if got := verdictOf(w.peerVerdict(t)); got != row.first {
				t.Errorf("#30 after the event's pass is %s, want %s", got, row.first)
			}
			posts, patches := w.peerWrites()
			if patches != 0 || posts != row.writes[0] {
				t.Errorf("the event's pass wrote #30's check run in %d creates and %d updates, want %d creates and no update", posts, patches, row.writes[0])
			}

			delivery.ReconcilePullRequestHeads(t, w.h.Store.Pool, w.h.GitHubClient(), w.h.Attributor)
			w.h.Reconcile()
			w.h.Pass()
			final := row.first
			if row.final != nil {
				final = *row.final
			}
			if got := verdictOf(w.peerVerdict(t)); got != final {
				t.Errorf("#30 after the next pass is %s, want %s", got, final)
			}
			morePosts, morePatches := w.peerWrites()
			if got := morePosts + morePatches - posts - patches; got != row.writes[1] {
				t.Errorf("the next pass wrote #30's check run %d times (%d creates, %d updates), want %d", got, morePosts-posts, morePatches-patches, row.writes[1])
			}
			if row.writes[1] == 0 && morePatches > 0 {
				t.Errorf("#30's check run was updated %d times, want none", morePatches)
			}
			if got := readsOfTwenty(w.requests()[after:]); !slices.Equal(got, linesOr(row.reads)) {
				t.Errorf("after its event #20 was read %q, want %q", got, linesOr(row.reads))
			}
			if row.again {
				again := cutEvent{kind: row.event.kind, action: row.event.action, at: latest + 1, noInputs: row.event.noInputs}
				w.touch(again.at)
				sent := len(w.requests())
				intake.Route(t, "delivery-again", w.envelope(t, "delivery-again", again, row.after))
				delivery.ReconcilePullRequestHeads(t, w.h.Store.Pool, w.h.GitHubClient(), w.h.Attributor)
				w.h.Reconcile()
				w.h.Pass()
				if got := readsOfTwenty(w.requests()[sent:]); len(got) != 0 {
					t.Errorf("the same event again, and the reconcile and pass after it, read #20 %q, want nothing: the row holds the read's inputs and its keys", got)
				}
			}
		})
	}
}

func TestWindowSnapshotCarriesPriorityAndRanksByTheBoardAlone(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 0, "0050")
	h.Issue("ACME-2", "ACME", 3, "0010")
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	for n, issue := range map[int]string{1: "ACME-1", 2: "ACME-2"} {
		heads[n] = h.Commit(base, issue+" edits s", map[string]string{"s.txt": issue + "\n"})
		h.Open(n, issue, heads[n], fmt.Sprintf("b%d", n), "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	ranks := map[int]mergewindow.DeliveryRank{}
	for _, p := range snapshot.PullRequests {
		ranks[p.Number] = p.Rank
	}
	for n, want := range map[int]struct {
		priority int
		board    string
	}{1: {0, "0050"}, 2: {3, "0010"}} {
		if r := ranks[n]; !r.Known || r.Priority == nil || *r.Priority != want.priority || r.BoardRank != want.board {
			t.Fatalf("#%d's rank = %+v; want it known, carrying P%d and board rank %s", n, r, want.priority, want.board)
		}
	}
	if got := mergewindow.CompareRank(ranks[2], ranks[1]); got != mergewindow.Above {
		t.Fatalf("CompareRank(#2, #1) = %v; want the P3 issue higher on the board above the P0 one", got)
	}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(snapshot) {
		answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
	}
	got := map[string]string{}
	for _, v := range mergewindow.Evaluate(snapshot, answers).Heads {
		got[v.Head] = v.Conclusion + " " + v.Title
	}
	want := map[string]string{
		heads[1]: "failure Held by #2",
		heads[2]: "success No ready pull request of higher delivery rank conflicts with #2",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("verdicts = %v; want %v", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheSnapshotHoldsAPullRequestWithAPendingQueueMove(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "0020")
	h.Issue("ACME-2", "ACME", 3, "0040")
	h.Issue("ACME-3", "ACME", 1, "0021")
	base := h.Origin.SHA("main")
	head1 := h.Commit(base, "head 1", map[string]string{"s.txt": "one\n"})
	head2 := h.Commit(base, "head 2", map[string]string{"s.txt": "two\n"})
	head3 := h.Commit(base, "head 3", map[string]string{"t.txt": "three\n"})
	h.Open(1, "ACME-1", head1, "b1", "main")
	h.Approve(1, head1)
	h.Settle(1, head1)
	h.Open(3, "ACME-3", head3, "b3", "main")
	h.Approve(3, head3)
	h.Settle(3, head3)
	h.Open(2, "ACME-2", head2, "b2", "main")
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Queued = true })
	h.Deliver(map[string]any{
		"kind": "pr", "action": "enqueued", "number": "2",
		"head_sha": head2, "head_ref": "b2", "base_ref": "main",
		"draft": "false", "issue_key": "ACME-2", "title": "feat: pull request 2",
		"head_repo": mergewindowtest.Repo,
	})
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	if at < 0 {
		t.Fatalf("#2 is not in the snapshot: %+v", snapshot.PullRequests)
	}
	if pr := snapshot.PullRequests[at]; pr.Queued || len(pr.Approvals) != 0 || !slices.Contains(pr.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("#2 = %+v; want Queued false, no approvals and Unread containing %q", pr, mergewindow.UnreadQueue)
	}
	needed := mergewindow.Needed(snapshot)
	conflicting := conflicts.Question{Head: head1, Protected: head2}
	for _, want := range []conflicts.Question{conflicting, {Head: head3, Protected: head2}} {
		if !slices.Contains(needed, want) {
			t.Fatalf("Needed = %+v; want it to ask %+v", needed, want)
		}
	}
	answers := mergewindow.Answers{}
	for _, q := range needed {
		answer := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		if q == conflicting {
			answer.Verdict, answer.Files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = answer
	}
	verdicts := mergewindow.Evaluate(snapshot, answers).Heads
	for _, want := range []mergewindow.HeadVerdict{
		{Head: head1, Conclusion: "action_required", Title: "Not judged: #1 waits for whether #2 holds it; the queue of #2"},
		{Head: head3, Conclusion: "success", Title: "No ready pull request of higher delivery rank conflicts with #3"},
	} {
		k := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == want.Head })
		if k < 0 || verdicts[k].Conclusion != want.Conclusion || verdicts[k].Title != want.Title {
			t.Fatalf("verdicts = %+v; want %s at %s titled %q", verdicts, want.Conclusion, want.Head, want.Title)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAReapprovalNoWritersOnlyReadReturnedLeavesItsHeadNotJudged(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 2, "C")
	h.Issue("ACME-3", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	head := h.Commit(base, "shared change", map[string]string{"s.txt": "shared\n"})
	lower := h.Commit(base, "lower change", map[string]string{"s.txt": "lower\n"})
	h.Open(1, "ACME-1", head, "one", "main")
	h.Open(2, "ACME-2", head, "two", "main")
	for _, n := range []int{1, 2} {
		h.Approve(n, head)
		h.Settle(n, head)
	}
	judge := func(when string) mergewindow.HeadVerdict {
		t.Helper()
		snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(snapshot) {
			answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
				Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
		}
		verdicts := mergewindow.Evaluate(snapshot, answers).Heads
		i := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == head })
		if i < 0 {
			t.Fatalf("%s: no verdict of the shared head in %+v", when, verdicts)
		}
		return verdicts[i]
	}
	kinds := func(v mergewindow.HeadVerdict) map[int]mergewindow.VerdictKind {
		kinds := map[int]mergewindow.VerdictKind{}
		for _, p := range v.PullRequests {
			kinds[p.Number] = p.Kind
		}
		return kinds
	}
	refresh := func(when string) {
		t.Helper()
		if err := delivery.NewWindowReconcile(h.Store.Pool, h.GitHubClient(), h.CI, []string{mergewindowtest.Repo}, nil).Refresh(t.Context()); err != nil {
			t.Fatalf("%s: the writers-only refresh: %v", when, err)
		}
	}
	posted := func(when, at, conclusion, title string) {
		t.Helper()
		h.Pass()
		run, ok := h.GitHub.LatestCheckRun(at)
		if !ok || run.Conclusion != conclusion || run.Title != title {
			t.Fatalf("%s: the window's run at %s = %+v (posted %t), want %s %q", when, at, run, ok, conclusion, title)
		}
	}
	if v := judge("approved"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head with both approvals read = %+v, want #1 and #2 Free", v)
	}

	nonWriterAt := time.Now().UTC()
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		review := mergewindowtest.Review{Reviewer: "mallory", Commit: head, ID: 98, SubmittedAt: nonWriterAt}
		p.Approvals = append(slices.Clone(p.Approvals), review)
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "1", "author": "mallory", "review_id": "98",
		"state": "approved", "commit_id": head, "head_sha": head, "submitted_at": nonWriterAt.Format(time.RFC3339Nano)})
	if v := judge("approved by a non-writer"); v.Conclusion != "action_required" || v.Title != "Not judged: #1 waits for its reviews" || kinds(v)[1] != mergewindow.NotJudged {
		t.Fatalf("the shared head with a non-writer's approval of #1 not read = %+v, want it and #1 Not judged on #1's reviews", v)
	}
	refresh("the non-writer's approval")
	if v := judge("the non-writer's approval left out"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head once the writers-only read left the non-writer's approval out = %+v, want #1 and #2 Free on alice's", v)
	}

	h.Open(3, "ACME-3", lower, "three", "main")
	h.Approve(3, lower)
	h.Settle(3, lower)
	posted("#3 beside a ready #1", lower, "failure", "Held by #1")

	at := time.Now().UTC().Add(time.Minute)
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		review := mergewindowtest.Review{Reviewer: "alice", Commit: head, WriteAccess: true, ID: 99, SubmittedAt: at}
		p.Approvals = []mergewindowtest.Review{review}
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "1", "author": "alice", "review_id": "99",
		"state": "approved", "commit_id": head, "head_sha": head, "submitted_at": at.Format(time.RFC3339Nano)})
	read, err := delivery.ReadWindow(t.Context(), h.Store.Pool, mergewindowtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(read.PullRequests, func(p delivery.WindowPullRequest) bool { return p.Head.Number == 1 })
	if i < 0 {
		t.Fatalf("ReadWindow after the re-approval answered no #1: %+v", read.PullRequests)
	}
	if f := read.PullRequests[i].Facts; f == nil || !slices.Contains(f.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#1's facts after the re-approval = %+v, want its reviews unread", f)
	}
	if v := judge("re-approved"); v.Conclusion == "success" || kinds(v)[1] != mergewindow.NotJudged {
		t.Fatalf("the shared head after the re-approval = %+v, want #1 Not judged and no success", v)
	}
	posted("#3 while #1's re-approval is not read", lower, "action_required", "Not judged: #3 waits for whether #1 holds it; the reviews of #1")

	refresh("the re-approval")
	if v := judge("read again"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head once the writers-only read returned the approval = %+v, want #1 and #2 Free", v)
	}
	posted("#3 once #1's re-approval is read", lower, "failure", "Held by #1")
}

func (w *cutWindow) refuseCommits(refused bool) {
	status := 0
	if refused {
		status = http.StatusForbidden
	}
	w.h.GitHub.Edit(20, func(pull *mergewindowtest.Pull) { pull.CommitsStatus = status })
}

func readsOfTwenty(requests []githubtest.Request) []string {
	lines := []string{}
	for _, r := range requests {
		if strings.HasPrefix(r.Path, "/repos/"+cutRepo+"/pulls/20") || strings.HasPrefix(r.Path, "/repos/"+cutRepo+"/compare/") {
			lines = append(lines, r.Method+" "+r.Path)
		}
	}
	return lines
}

func (w *cutWindow) peerWrites() (posts, patches int) {
	for _, run := range w.h.Posted() {
		if run.Head != w.peer || run.Name != checknames.MergeWindowCheck {
			continue
		}
		switch run.Method {
		case http.MethodPost:
			posts++
		case http.MethodPatch:
			patches++
		}
	}
	return posts, patches
}

func (w *cutWindow) clear(t *testing.T, columns string) {
	t.Helper()
	if columns == "" {
		return
	}
	w.h.Exec(`update pull_request_heads set `+columns+` where repo = $1 and number = 20`, cutRepo)
}

const (
	clearKeys          = "commit_keys_head = null, commit_keys_base = null, commit_keys = null, commit_trailer_keys = null"
	clearKeysAndInputs = clearKeys + ", read_inputs_digest = null"
)

type cutVerdict struct {
	kind   mergewindow.VerdictKind
	holder int
}

func (v cutVerdict) String() string {
	switch v.kind {
	case mergewindow.Free:
		return "free"
	case mergewindow.Held:
		return fmt.Sprintf("held by #%d", v.holder)
	case mergewindow.NotJudged:
		return "not judged"
	}
	return fmt.Sprintf("kind %d", v.kind)
}

func verdictOf(v mergewindow.PullRequestVerdict) cutVerdict {
	got := cutVerdict{kind: v.Kind}
	if v.Kind == mergewindow.Held && len(v.Holders) > 0 {
		got.holder = v.Holders[0].Number
	}
	return got
}

var (
	cutFree      = cutVerdict{kind: mergewindow.Free}
	cutHeld      = cutVerdict{kind: mergewindow.Held, holder: 20}
	cutNotJudged = cutVerdict{kind: mergewindow.NotJudged}
)

func linesOr(lines []string) []string {
	if lines == nil {
		return []string{}
	}
	return lines
}
