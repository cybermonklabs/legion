package delivery_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const cutRepo = mergewindowtest.Repo

var cutStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func cutAt(minutes int) time.Time { return cutStart.Add(time.Duration(minutes) * time.Minute) }

var cutProse = strings.Repeat("The change keeps each reader of the window in step with its last read. ", 40)

type cutPull struct {
	title, body, head string
	base              string
	commits           []string
	edited            int
	forkDeleted       bool
	commitsRefused    bool
}

type cutEvent struct {
	kind, action string
	at           int
	noInputs     bool
	refuses      bool
}

type cutWindow struct {
	h     *mergewindowtest.Harness
	bot   bool
	heads map[string]string
	peer  string
	// base is the protected base commit that a GitHub pull_request event names as base.sha.
	base string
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
	w := &cutWindow{h: h, bot: bot, base: base, heads: map[string]string{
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
		pull.BaseRef, pull.HeadRepoDeleted = baseOf(p), p.forkDeleted
		pull.CommitsStatus = 0
		if p.commitsRefused {
			pull.CommitsStatus = http.StatusForbidden
		}
		pull.UpdatedAt, pull.LastEditedAt = cutStart, time.Time{}
		if p.edited > 0 {
			pull.UpdatedAt, pull.LastEditedAt = cutAt(p.edited), cutAt(p.edited)
		}
	})
}

func baseOf(p cutPull) string {
	if p.base == "" {
		return "main"
	}
	return p.base
}

func (w *cutWindow) refuseCommits(refused bool) {
	status := 0
	if refused {
		status = http.StatusForbidden
	}
	w.h.GitHub.Edit(20, func(pull *mergewindowtest.Pull) { pull.CommitsStatus = status })
}

func (w *cutWindow) touch(minutes int) {
	w.h.GitHub.Edit(20, func(pull *mergewindowtest.Pull) { pull.UpdatedAt = cutAt(minutes) })
}

// envelope is the payload the intake takes for e: for a `pull_request` event, the listener's own
// (contracts.GithubEnvelope) over the webhook body GitHub sends for p, which cuts a long body and
// carries the inputs of the whole one, and GitHub's ids of the pull request and its base
// repository, the ones the harness's fake answers (mergewindowtest.PullRequestID, RepositoryID);
// with noInputs, without the inputs, as a listener of an earlier release sends it.
func (w *cutWindow) envelope(t *testing.T, id string, e cutEvent, p cutPull) map[string]string {
	t.Helper()
	head := w.heads[p.head]
	switch e.kind {
	case "review":
		return map[string]string{"kind": "review", "action": e.action, "repo": cutRepo, "number": "20", "title": p.title,
			"parent_kind": "pr", "author": "bob", "state": "commented", "review_id": "9001",
			"submitted_at": cutAt(e.at).Format(time.RFC3339), "commit_id": head, "head_sha": head}
	case "comment":
		return map[string]string{"kind": "comment", "action": e.action, "repo": cutRepo, "number": "20", "title": p.title,
			"parent_kind": "pr", "author": "bob", "body": "Looks right."}
	}
	var headRepo any = map[string]any{"full_name": cutRepo}
	if p.forkDeleted {
		headRepo = nil
	}
	body := map[string]any{
		"action": e.action, "number": 20,
		"repository": map[string]any{"full_name": cutRepo},
		"sender":     map[string]any{"login": "alice"},
		"pull_request": map[string]any{
			"id": mergewindowtest.PullRequestID(20), "number": 20, "title": p.title, "body": p.body, "html_url": "https://github.com/" + cutRepo + "/pull/20",
			"user": map[string]any{"login": "alice"},
			"head": map[string]any{"sha": head, "ref": "branch-20", "repo": headRepo},
			// GitHub's pull_request event always carries base.sha; the listener passes it on as
			// base_sha (contracts/normalize.go), and the head row keeps it as its base observation.
			// An event write without it leaves the row owed a read (ListStalePullRequestHeads).
			"base":  map[string]any{"ref": baseOf(p), "sha": w.base, "repo": map[string]any{"id": mergewindowtest.RepositoryID, "full_name": cutRepo}},
			"state": "open", "draft": false, "merged": false, "updated_at": cutAt(e.at).Format(time.RFC3339),
		},
	}
	envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, TraceID: id, Body: body})
	payload := map[string]string{}
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("decode the listener's payload for #20's %s: %v", e.action, err)
	}
	if e.noInputs {
		delete(payload, "body_inputs")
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
	switch {
	case claim == nil:
	case *claim == "":
		got.claim = noClaim
	default:
		got.claim = *claim
	}
	return got
}

func (w *cutWindow) clear(t *testing.T, columns string) {
	t.Helper()
	if columns == "" {
		return
	}
	w.h.Exec(`update pull_request_heads set `+columns+` where repo = $1 and number = 20`, cutRepo)
}

const noClaim = "(no claim)"

const (
	clearKeys          = "commit_keys_head = null, commit_keys_base = null, commit_keys = null, commit_trailer_keys = null"
	clearKeysAndInputs = clearKeys + ", read_inputs_digest = null"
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
		pulls    = "GET /repos/" + cutRepo + "/pulls/20"
		commits  = "GET /repos/" + cutRepo + "/pulls/20/commits"
		compared = "GET /repos/" + cutRepo + "/compare/{base}...{head}"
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
			intake: []string{compared, commits},
			head:   cutHead{issue: "LINK-1", read: false, complete: false}, first: cutFree, writes: [2]int{1, 0},
			reads: []string{pulls, commits}},
		{name: "a cut auto-merge at a head whose push GitHub refused the commit list of", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}
			}),
			prior:  &cutEvent{kind: "pr", action: "synchronize", at: 1, refuses: true},
			event:  &cutEvent{kind: "pr", action: "auto_merge_enabled", at: 2},
			intake: []string{compared},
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
			intake: []string{compared},
			head:   cutHead{issue: "LINK-1", read: true, complete: true}, first: cutFree, writes: [2]int{1, 0}},
		{name: "a cut push whose commits name another issue", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}
			}),
			event:  &cutEvent{kind: "pr", action: "synchronize", at: 1},
			intake: []string{compared},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a cut push whose commit list GitHub refuses", before: committed,
			after: with(committed, func(p *cutPull) {
				p.head, p.commits, p.commitsRefused = "xb", []string{"feat: more of the work\n\nDispatch: LINK-3"}, true
			}),
			event:  &cutEvent{kind: "pr", action: "synchronize", at: 1},
			intake: []string{compared, commits},
			head:   cutHead{issue: "LINK-1", read: false, complete: false}, first: cutFree, writes: [2]int{1, 0},
			reads: []string{pulls, commits}},
		{name: "a cut edit that adds a body mention to a pull request a commit mention credits, whose row stores no commit keys", before: mentioned,
			after: with(mentioned, func(p *cutPull) { p.body, p.edited = p.body+" It builds on LINK-3.", 1 }),
			clear: clearKeys, event: &cutEvent{kind: "pr", action: "edited", at: 1},
			intake: []string{compared},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a body edit whose event never reached Dispatch, then a label, on a row that stores no commit keys", before: mentioned,
			after: with(mentioned, func(p *cutPull) { p.body, p.edited = p.body+" It builds on LINK-3.", 1 }),
			clear: clearKeys, event: &cutEvent{kind: "pr", action: "labeled", at: 2},
			intake: []string{compared},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "a body edit whose event never reached Dispatch, then a label, on a row that stores neither commit keys nor read inputs", before: mentioned,
			after: with(mentioned, func(p *cutPull) { p.body, p.edited = p.body+" It builds on LINK-3.", 1 }),
			clear: clearKeysAndInputs, event: &cutEvent{kind: "pr", action: "labeled", at: 2},
			intake: []string{compared},
			head:   cutHead{issue: "LINK-3", read: true, complete: true}, first: cutHeld, writes: [2]int{1, 0}},
		{name: "an edit whose event never reached Dispatch drops a Dispatch line naming no issue, then a label, on a row that stores neither commit keys nor read inputs", before: missing,
			after: with(missing, func(p *cutPull) { p.body, p.edited = cutProse, 1 }),
			clear: clearKeysAndInputs, event: &cutEvent{kind: "pr", action: "labeled", at: 2},
			intake: []string{compared},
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
			intakeReads := []string{}
			for _, line := range row.intake {
				intakeReads = append(intakeReads, strings.NewReplacer("{base}", w.base, "{head}", w.heads[row.after.head]).Replace(line))
			}
			if got := requestLines(w.requests()[sent:]); !slices.Equal(got, intakeReads) {
				t.Errorf("the intake sent GitHub %q for #20's event, want %q", got, intakeReads)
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

func linesOr(lines []string) []string {
	if lines == nil {
		return []string{}
	}
	return lines
}

// TestARefreshOfADeletedForkStoresNoClaim: GitHub answers #20's head repository as null, a fork
// deleted, and its body still carries `Dispatch: LINK-1`. A refresh in a repository whose merge bot
// is on stores #20's claim as no claim, of a head outside the repository: such a pull request
// credits nobody, whatever its body says.
func TestARefreshOfADeletedForkStoresNoClaim(t *testing.T) {
	t.Parallel()
	trailed := cutPull{title: "feat: the work", body: cutProse + "\n\nDispatch: LINK-1", head: "x"}
	w, _ := newCutWindow(t, true, trailed)
	w.show(with(trailed, func(p *cutPull) { p.forkDeleted = true }))
	w.touch(1)
	if err := w.h.Attributor.RefreshPullRequestHead(t.Context(), w.h.Store.Pool, w.h.GitHubClient(), nil, nil, cutRepo, 20, time.Now()); err != nil {
		t.Fatalf("the refresh of #20: %v", err)
	}
	var claim string
	var inRepo bool
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select body_issue_key, head_in_repo from merge_bot_pull_request_claims
		where lower(repo) = lower($1) and number = 20`, cutRepo).Scan(&claim, &inRepo); err != nil {
		t.Fatalf("read #20's claim: %v", err)
	}
	if claim != "" || inRepo {
		t.Errorf("#20's claim after a refresh of its deleted fork = %q, head in the repository %v; want no claim, outside the repository", claim, inRepo)
	}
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
	w, intake := newCutWindow(t, false, committed)
	w.show(pushed)
	w.touch(2)
	sent := len(w.requests())
	intake.Route(t, "delivery-edit", w.envelope(t, "delivery-edit", cutEvent{kind: "pr", action: "edited", at: 1},
		with(committed, func(p *cutPull) { p.body += " " })))
	if got := requestLines(w.requests()[sent:]); len(got) != 0 {
		t.Errorf("the intake sent GitHub %q for the edit made at x, want nothing", got)
	}
	if got, want := w.head(t), (cutHead{issue: "LINK-1", claim: "none", head: w.heads["x"], read: true, complete: true}); got != want {
		t.Errorf("#20 after the edit made at x = %+v, want %+v", got, want)
	}
	sent = len(w.requests())
	intake.Route(t, "delivery-push", w.envelope(t, "delivery-push", cutEvent{kind: "pr", action: "synchronize", at: 2}, pushed))
	if got, want := requestLines(w.requests()[sent:]), []string{"GET /repos/" + cutRepo + "/compare/" + w.base + "..." + w.heads["xb"]}; !slices.Equal(got, want) {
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
