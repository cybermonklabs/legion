package delivery_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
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

const noClaim = "(no claim)"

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
