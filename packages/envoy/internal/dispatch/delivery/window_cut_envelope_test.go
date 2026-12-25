package delivery_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	cutRepo     = mergewindowtest.Repo
	cutListener = 2048
)

var cutStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func cutAt(minutes int) time.Time { return cutStart.Add(time.Duration(minutes) * time.Minute) }

var cutProse = strings.Repeat("The change keeps each reader of the window in step with its last read. ", 40)

type cutPull struct {
	title, body, head string
	commits           []string
	edited            int
}

type cutEvent struct {
	kind, action string
	at           int
	cut          bool
	inputs       string
	changes      string
	noHeadRepo   bool
}

type cutWindow struct {
	h     *mergewindowtest.Harness
	bot   bool
	heads map[string]string
	peer  string
}

func newCutWindow(t *testing.T, bot bool, before cutPull) (*cutWindow, delivery.TestIntake) {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t), mergewindowtest.CountGitHub(), mergewindowtest.ReadsHeads(bot))
	h.GitHub.ServePullReads()
	for key, rank := range map[string]string{"LINK-1": "C", "LINK-2": "B", "LINK-3": "A"} {
		h.Issue(key, "LINK", -1, rank)
	}
	base := h.Origin.SHA("main")
	twenty := h.Commit(base, "the work of #20", map[string]string{"s.txt": "twenty\n"})
	w := &cutWindow{h: h, bot: bot, heads: map[string]string{
		"x":  twenty,
		"xb": h.Commit(twenty, "more of the work of #20", map[string]string{"s.txt": "twenty, more\n"}),
	}}
	w.peer = h.Commit(base, "the work of #30", map[string]string{"s.txt": "thirty\n"})
	h.Open(20, "", w.heads[before.head], "branch-20", "main")
	h.Open(30, "", w.peer, "branch-30", "main")
	w.show(before)
	h.GitHub.Edit(30, func(p *mergewindowtest.Pull) {
		p.Title, p.Body, p.UpdatedAt = "feat: the other work", "Dispatch: LINK-2", cutStart
	})
	client := h.GitHubClient()
	for _, n := range []int{20, 30} {
		if err := h.Attributor.RefreshPullRequestHead(t.Context(), h.Store.Pool, client, nil, nil, cutRepo, n, time.Now()); err != nil {
			t.Fatalf("the read of #%d: %v", n, err)
		}
	}
	h.Approve(20, w.heads["x"])
	h.ApproveAs(20, "carol", w.heads["xb"])
	h.Approve(30, w.peer)
	h.Settle(20, w.heads[before.head])
	h.Settle(30, w.peer)
	h.Reconcile()
	return w, delivery.NewTestIntake(t, h.Store.Pool, client, h.Attributor, []string{cutRepo})
}

func (w *cutWindow) show(p cutPull) {
	w.h.GitHub.Edit(20, func(pull *mergewindowtest.Pull) {
		pull.Title, pull.Body, pull.Commits, pull.Head = p.title, p.body, p.commits, w.heads[p.head]
		pull.UpdatedAt, pull.LastEditedAt = cutStart, time.Time{}
		if p.edited > 0 {
			pull.UpdatedAt, pull.LastEditedAt = cutAt(p.edited), cutAt(p.edited)
		}
	})
}

func (w *cutWindow) touch(minutes int) {
	w.h.GitHub.Edit(20, func(pull *mergewindowtest.Pull) { pull.UpdatedAt = cutAt(minutes) })
}

func (w *cutWindow) envelope(e cutEvent, p cutPull) map[string]string {
	head := w.heads[p.head]
	payload := map[string]string{"kind": e.kind, "action": e.action, "repo": cutRepo, "number": "20", "title": p.title}
	switch e.kind {
	case "review":
		maps.Copy(payload, map[string]string{"parent_kind": "pr", "author": "bob", "state": "commented", "review_id": "9001",
			"submitted_at": cutAt(e.at).Format(time.RFC3339), "commit_id": head, "head_sha": head})
	case "comment":
		maps.Copy(payload, map[string]string{"parent_kind": "pr", "author": "bob", "body": "Looks right."})
	case "pr":
		maps.Copy(payload, map[string]string{"author": "alice", "url": "https://github.com/" + cutRepo + "/pull/20", "head_sha": head,
			"sender": "alice", "head_ref": "branch-20", "head_repo": cutRepo, "base_ref": "main", "state": "open", "draft": "false",
			"stack_read": "true", "merged": "false", "updated_at": cutAt(e.at).Format(time.RFC3339), "body": p.body})
		if e.cut {
			payload["body"], payload["body_truncated"] = string([]rune(p.body)[:cutListener]), "true"
		}
		if e.inputs != "" {
			payload["body_inputs"] = e.inputs
		}
		if e.changes != "" {
			payload["changes"] = e.changes
		}
		if e.noHeadRepo {
			delete(payload, "head_repo")
		}
	}
	return payload
}

func (w *cutWindow) requests() []githubtest.Request {
	return w.h.Counter.Requests()
}

func requestLines(requests []githubtest.Request) []string {
	lines := []string{}
	for _, r := range requests {
		lines = append(lines, r.Method+" "+r.Path)
	}
	return lines
}

func (w *cutWindow) pullReads() int {
	reads := 0
	for _, read := range w.h.GitHub.PullReads() {
		if strings.HasPrefix(read.Path, "/repos/"+cutRepo+"/pulls/20") {
			reads++
		}
	}
	return reads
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

type cutHead struct {
	issue, claim, head string
	read, complete     bool
}

func (w *cutWindow) head(t *testing.T) cutHead {
	t.Helper()
	var issue, claim *string
	var got cutHead
	if err := w.h.Store.Pool.QueryRow(t.Context(), `
		select h.issue_key, h.checked_at is not null, h.attribution_complete, h.head_sha,
			(select c.body_issue_key from merge_bot_pull_request_claims c
				where c.repo = h.repo and c.number = h.number and c.head_sha = h.head_sha and c.updated_at is not distinct from h.event_at)
		from pull_request_heads h where lower(h.repo) = lower($1) and h.number = 20`, cutRepo).Scan(&issue, &got.read, &got.complete, &got.head, &claim); err != nil {
		t.Fatalf("read the head row of #20: %v", err)
	}
	got.issue, got.claim = "none", "none"
	if issue != nil {
		got.issue = *issue
	}
	if claim != nil {
		got.claim = *claim
	}
	return got
}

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
	cutFree = cutVerdict{kind: mergewindow.Free}
	cutHeld = cutVerdict{kind: mergewindow.Held, holder: 20}
)

// TestAPeersEventOwesTheReadOfItsIssueOnlyWhereItCanChangeIt: #20 and #30 change one line of one
// file each, so each conflicts with the other, and an event of #20 reaches the intake, its body cut
// by the listener as most bodies are, or whole. #30's issue ranks above #20's LINK-1 and below
// LINK-3. An event that cannot change #20's issue leaves it decided and reads nothing of GitHub; an
// event that changes it lands the new issue at once, reading GitHub only for the commits of a new
// head; so the evaluator writes #30's check run once across the event's pass and the next. Only an
// envelope that carries neither the whole body nor its inputs leaves #20's issue owed for the next
// pass, as an older listener's does.
func TestAPeersEventOwesTheReadOfItsIssueOnlyWhereItCanChangeIt(t *testing.T) {
	t.Parallel()
	trailed := cutPull{title: "feat: the work", body: cutProse + "\n\nDispatch: LINK-1", head: "x"}
	committed := cutPull{title: "feat: the work", body: cutProse, head: "x", commits: []string{"feat: the work\n\nDispatch: LINK-1"}}
	const (
		linkOne   = `{"keys":["LINK-1"],"cites":[],"trailers":["Dispatch: LINK-1"]}`
		linkThree = `{"keys":["LINK-3"],"cites":[],"trailers":["Dispatch: LINK-3"]}`
		nothing   = `{"keys":[],"cites":[],"trailers":[]}`
		commits   = "GET /repos/" + cutRepo + "/pulls/20/commits"
	)
	for _, row := range []struct {
		name          string
		bot           bool
		before, after cutPull
		prior         *cutEvent
		event         *cutEvent
		intake        []string
		head          cutHead
		first         cutVerdict
		final         *cutVerdict
		writes        [2]int
		reads         int
	}{
		{name: "a cut edit that changes nothing", bot: true, before: trailed, after: trailed,
			event: &cutEvent{kind: "pr", action: "edited", at: 1, cut: true, inputs: linkOne},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut edit of the body's prose under the same Dispatch line", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = "A clearer opening. "+p.body, 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, cut: true, inputs: linkOne, changes: "body"},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "an uncut edit of the body's prose under the same Dispatch line", bot: true,
			before: cutPull{title: "feat: the work", body: "The work.\n\nDispatch: LINK-1", head: "x"},
			after:  cutPull{title: "feat: the work", body: "The work, said better.\n\nDispatch: LINK-1", head: "x", edited: 1},
			event:  &cutEvent{kind: "pr", action: "edited", at: 1, changes: "body"},
			head:   cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut edit of the body's Dispatch line", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = cutProse+"\n\nDispatch: LINK-3", 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, cut: true, inputs: linkThree, changes: "body"},
			head:  cutHead{issue: "LINK-3", claim: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a cut edit of the title's issue key", before: trailed,
			after: with(trailed, func(p *cutPull) { p.title = "LINK-3: the work" }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, cut: true, inputs: linkOne, changes: "title"},
			head:  cutHead{issue: "LINK-3", claim: "none", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "an uncut auto-merge of a pull request its commits credit", before: committed, after: committed,
			event: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "none", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut auto-merge of a pull request its commits credit", before: committed, after: committed,
			event: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 1, cut: true, inputs: nothing},
			head:  cutHead{issue: "LINK-1", claim: "none", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut push whose commits name another issue", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}
			}),
			event:  &cutEvent{kind: "pr", action: "synchronize", at: 1, cut: true, inputs: nothing},
			intake: []string{commits},
			head:   cutHead{issue: "LINK-3", claim: "none", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "an uncut edit older than the event the row holds", before: trailed,
			after: with(trailed, func(p *cutPull) { p.body = "A clearer opening. " + p.body }),
			prior: &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 2},
			event: &cutEvent{kind: "pr", action: "edited", at: 1, changes: "body"},
			head:  cutHead{issue: "LINK-1", claim: "none", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a review", bot: true, before: trailed, after: trailed,
			event: &cutEvent{kind: "review", action: "submitted", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a comment", bot: true, before: trailed, after: trailed,
			event: &cutEvent{kind: "comment", action: "created", at: 1},
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a body edit whose event never reached Dispatch", bot: true, before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = cutProse+"\n\nDispatch: LINK-3", 1 }),
			head:  cutHead{issue: "LINK-1", claim: "LINK-1", read: true, complete: true}, first: cutFree, final: &cutHeld,
			writes: [2]int{1, 1}, reads: 1},
		{name: "a cut edit from a listener that sends no body inputs", before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = "A clearer opening. "+p.body, 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, cut: true, changes: "body"},
			head:  cutHead{issue: "LINK-1", claim: "none", read: false, complete: false}, first: cutFree,
			writes: [2]int{1, 0}, reads: 1},
		{name: "a cut edit of a pull request whose fork was deleted", before: trailed,
			after: with(trailed, func(p *cutPull) { p.body, p.edited = "A clearer opening. "+p.body, 1 }),
			event: &cutEvent{kind: "pr", action: "edited", at: 1, cut: true, inputs: linkOne, changes: "body", noHeadRepo: true},
			head:  cutHead{issue: "none", claim: "none", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, intake := newCutWindow(t, row.bot, row.before)
			if got := verdictOf(w.peerVerdict(t)); got != cutFree {
				t.Fatalf("setup: #30 before #20's event is %s, want free", got)
			}
			w.show(row.after)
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
				intake.Route(t, "delivery-prior", w.envelope(*row.prior, row.after))
			}
			sent := len(w.requests())
			if row.event != nil {
				intake.Route(t, "delivery-event", w.envelope(*row.event, row.after))
			}
			if got := requestLines(w.requests()[sent:]); !slices.Equal(got, linesOr(row.intake)) {
				t.Errorf("the intake sent GitHub %q for #20's event, want %q", got, linesOr(row.intake))
			}
			want := row.head
			want.head = w.heads[row.after.head]
			if row.event == nil {
				want.head = w.heads[row.before.head]
			}
			if !row.bot {
				want.claim = "none"
			}
			if got := w.head(t); got != want {
				t.Errorf("#20's head row right after its event = %+v, want %+v", got, want)
			}
			readsBefore := w.pullReads()
			if row.after.head != row.before.head {
				w.h.Settle(20, w.heads[row.after.head])
				w.h.Refresh()
			}

			w.h.Pass()
			if got := verdictOf(w.peerVerdict(t)); got != row.first {
				t.Errorf("#30 after the event's pass is %s, want %s", got, row.first)
			}
			posts, patches := w.peerWrites()
			if got := posts + patches; posts != 1 || got != row.writes[0] {
				t.Errorf("the event's pass wrote #30's check run %d times (%d creates, %d updates), want %d, a create", got, posts, patches, row.writes[0])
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
			if got := w.pullReads() - readsBefore; got != row.reads {
				t.Errorf("#20 was read over REST %d times after its event, want %d", got, row.reads)
			}
		})
	}
}

func linesOr(lines []string) []string {
	if lines == nil {
		return []string{}
	}
	return lines
}

// TestACutEditMadeBeforeAPushKeepsTheReadOfItsOwnHead: #20's commits credit LINK-1 at its head x,
// and a push moves it to xb, whose commits name LINK-3. An edit made at x whose envelope Dispatch
// takes after the push, its body cut, reads nothing of GitHub and leaves #20 at x with LINK-1; the
// push's own envelope reads xb's commits once and lands LINK-3, so no head is credited with the
// commits of another.
func TestACutEditMadeBeforeAPushKeepsTheReadOfItsOwnHead(t *testing.T) {
	t.Parallel()
	committed := cutPull{title: "feat: the work", body: cutProse, head: "x", commits: []string{"feat: the work\n\nDispatch: LINK-1"}}
	pushed := cutPull{title: "feat: the work", body: cutProse + " ", head: "xb", commits: []string{"feat: more of the work\n\nDispatch: LINK-3"}}
	const inputs = `{"keys":[],"cites":[],"trailers":[]}`
	w, intake := newCutWindow(t, false, committed)
	w.show(pushed)
	w.touch(2)
	sent := len(w.requests())
	intake.Route(t, "delivery-edit", w.envelope(cutEvent{kind: "pr", action: "edited", at: 1, cut: true, inputs: inputs, changes: "body"},
		with(committed, func(p *cutPull) { p.body += " " })))
	if got := requestLines(w.requests()[sent:]); len(got) != 0 {
		t.Errorf("the intake sent GitHub %q for the edit made at x, want nothing", got)
	}
	if got, want := w.head(t), (cutHead{issue: "LINK-1", claim: "none", head: w.heads["x"], read: true, complete: true}); got != want {
		t.Errorf("#20 after the edit made at x = %+v, want %+v", got, want)
	}
	sent = len(w.requests())
	intake.Route(t, "delivery-push", w.envelope(cutEvent{kind: "pr", action: "synchronize", at: 2, cut: true, inputs: inputs}, pushed))
	if got, want := requestLines(w.requests()[sent:]), []string{"GET /repos/" + cutRepo + "/pulls/20/commits"}; !slices.Equal(got, want) {
		t.Errorf("the intake sent GitHub %q for the push to xb, want %q", got, want)
	}
	if got, want := w.head(t), (cutHead{issue: "LINK-3", claim: "none", head: w.heads["xb"], read: true, complete: true}); got != want {
		t.Errorf("#20 after the push to xb = %+v, want %+v", got, want)
	}
}

func with(p cutPull, change func(*cutPull)) cutPull {
	change(&p)
	return p
}
