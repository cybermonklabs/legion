package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	headReadX     = "1111111111111111111111111111111111111111"
	headReadXB    = "2222222222222222222222222222222222222222"
	headReadFirst = "3333333333333333333333333333333333333333"
	headReadMerge = "4444444444444444444444444444444444444444"
	headReadBase  = "5555555555555555555555555555555555555555"
	headReadMoved = "6666666666666666666666666666666666666666"
)

func headReadPullJSON(number int, merged bool) map[string]any {
	answer := map[string]any{
		"number": number, "title": "feat: the work", "body": "", "html_url": fmt.Sprintf("https://github.com/acme/gadgets/pull/%d", number),
		"user": map[string]any{"login": "octocat"}, "state": "open", "merged": merged, "updated_at": "2026-12-01T00:00:00Z",
		"head": map[string]any{"ref": "topic", "sha": headReadX, "repo": map[string]any{"full_name": "acme/gadgets"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/gadgets"}},
	}
	if merged {
		answer["state"], answer["merged_at"], answer["merge_commit_sha"] = "closed", "2026-12-01T00:00:00Z", headReadMerge
	}
	return answer
}

func headReadCommit(sha, message string) map[string]any {
	return map[string]any{"sha": sha, "commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-12-01T00:00:00Z"}}}
}

// headReadHistory is commits in the order a comparison gives them, each the parent of the next, the
// last of them head. The dates are a commit's distance in minutes from the first.
func headReadHistory(head, message string, minutes ...int) []map[string]any {
	commits := make([]map[string]any, len(minutes))
	for i, minute := range minutes {
		sha := head
		if i < len(minutes)-1 {
			sha = fmt.Sprintf("%s%04x", head[:36], i)
		}
		commits[i] = headReadCommit(sha, message)
		commits[i]["commit"].(map[string]any)["committer"] = map[string]any{
			"date": time.Date(2026, 11, 1, 0, minute, 0, 0, time.UTC).Format(time.RFC3339),
		}
		if i > 0 {
			commits[i]["parents"] = []any{map[string]any{"sha": commits[i-1]["sha"]}}
		}
	}
	return commits
}

func headReadTrailer(issue string) string { return "feat: the work\n\nDispatch: " + issue }

// comparisonAnswer is GitHub's answer for one comparison: a refusal's status, or the pages of its
// commits and how many commits it says it holds beyond them.
type comparisonAnswer struct {
	status  int
	pages   [][]map[string]any
	missing int
}

// headCommitAnswers is GitHub's answers about the commits of pull requests of acme/gadgets: the
// pages of a pull request's list, and of each comparison by its base...head. A comparison it does
// not hold is of a base or a head GitHub does not know. It records what it was asked.
type headCommitAnswers struct {
	mu       sync.Mutex
	listed   [][]map[string]any
	compared map[string]comparisonAnswer
	asked    []string
}

func (a *headCommitAnswers) serve(t *testing.T, fake *fakeGitHub) {
	t.Helper()
	answer := func(w http.ResponseWriter, r *http.Request, what string, pages [][]map[string]any, body func([]map[string]any) any) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 || page > len(pages) {
			refuseRequest(t, w, "%s was asked for page %d of %d", what, page, len(pages))
			return
		}
		if page < len(pages) {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=100&page=%d>; rel="next"`, scheme, r.Host, r.URL.EscapedPath(), page+1))
		}
		mustEncode(t, w, body(pages[page-1]))
	}
	fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.asked = append(a.asked, "list")
		answer(w, r, "the list", a.listed, func(page []map[string]any) any { return page })
	})
	fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		basehead := r.PathValue("basehead")
		a.asked = append(a.asked, basehead)
		if base, _, _ := strings.Cut(basehead, "..."); base == headReadBase || base == headReadMoved {
			w.Header().Set("ETag", `"`+basehead+`"`)
			if r.Header.Get("If-None-Match") != "" {
				t.Errorf("the client keeps its own copy of the comparison %s, want none", basehead)
			}
		}
		compared, known := a.compared[basehead]
		switch {
		case !known:
			compared.status = http.StatusNotFound
		case compared.status == http.StatusTooManyRequests:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		}
		if compared.status != 0 {
			w.WriteHeader(compared.status)
			mustEncode(t, w, map[string]any{"message": http.StatusText(compared.status)})
			return
		}
		answer(w, r, basehead, compared.pages, func(page []map[string]any) any {
			return map[string]any{"total_commits": commitCount(compared.pages) + compared.missing, "commits": page}
		})
	})
}

func commitCount(pages [][]map[string]any) (total int) {
	for _, page := range pages {
		total += len(page)
	}
	return total
}

func (a *headCommitAnswers) set(listed [][]map[string]any, compared map[string]comparisonAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listed, a.compared = listed, compared
}

func (a *headCommitAnswers) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	asked := a.asked
	a.asked = nil
	return asked
}

func oneCommitPage(commits ...map[string]any) [][]map[string]any { return [][]map[string]any{commits} }

func compareOf(base, head string) string { return base + "..." + head }

// headEvents delivers the events of pull requests of acme/gadgets to an intake, each a minute
// after the one before.
type headEvents struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	intake  *Intake
	answers *headCommitAnswers
	minutes int
}

func newHeadEvents(t *testing.T) *headEvents {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	fake, answers := newFakeGitHub(t), &headCommitAnswers{}
	answers.serve(t, fake)
	client := fake.newTestClient(githubapp.WithConditionalReads(githubapp.NewConditionalReads()))
	return &headEvents{
		t: t, ctx: ctx, pool: pool, answers: answers,
		intake: newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor()),
	}
}

func (e *headEvents) deliver(action string, pull map[string]any) (credited string, asked []string) {
	e.t.Helper()
	e.minutes++
	return e.deliverAt(action, e.minutes, pull)
}

func (e *headEvents) deliverAt(action string, minute int, pull map[string]any) (credited string, asked []string) {
	e.t.Helper()
	pull["updated_at"] = time.Date(2026, 12, 1, 0, minute, 0, 0, time.UTC).Format(time.RFC3339)
	number := pull["number"].(int)
	payload := envelopePayload(e.t, map[string]any{
		"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull,
	})
	if payload["kind"] != "pr" {
		e.t.Fatalf("the listener made no pull request envelope of the %s event of #%d", action, number)
	}
	if _, err := e.intake.recordPullRequestHead(e.ctx, payload, number); err != nil {
		e.t.Fatalf("record the %s event of #%d: %v", action, number, err)
	}
	return creditedTo(readHead(e.t, e.ctx, e.pool, "acme/gadgets", number).IssueKey), e.answers.take()
}

func pullAt(number int, head, baseRef, baseSHA string) map[string]any {
	pull := headReadPullJSON(number, false)
	pull["head"].(map[string]any)["sha"] = head
	pull["base"].(map[string]any)["ref"], pull["base"].(map[string]any)["sha"] = baseRef, baseSHA
	return pull
}

func (e *headEvents) recordDefaultBranch(branch string) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, `insert into repository_default_branches (repo, default_branch, read_at)
		values ('acme/gadgets', $1, now())`, branch); err != nil {
		e.t.Fatalf("record the default branch: %v", err)
	}
}

func (e *headEvents) want(what, credited, wantCredited string, asked, wantAsked []string) {
	e.t.Helper()
	if credited != wantCredited {
		e.t.Errorf("%s: credited to %q, want %q", what, credited, wantCredited)
	}
	if !slices.Equal(asked, wantAsked) {
		e.t.Errorf("%s: GitHub was asked for %q, want %q", what, asked, wantAsked)
	}
}

// TestTheIntakeComparesEachHeadOnce: a pull request that names its issue only in a commit costs
// requests at the first event of each head alone, and holds the issue of its head after each event.
// Only a head of more than a page on a branch that is not the default one costs them at each event,
// because its issue follows that branch.
func TestTheIntakeComparesEachHeadOnce(t *testing.T) {
	t.Parallel()
	inOrder := func(commits int) []int {
		minutes := make([]int, commits)
		for i := range minutes {
			minutes[i] = i
		}
		return minutes
	}
	for _, kind := range []struct {
		name         string
		base         string
		minutes      []int
		first, later func(fromCommit, fromBranch string) []string
	}{
		{name: "a usual head", base: "main", minutes: inOrder(3),
			first: func(commit, _ string) []string { return []string{commit} }},
		{name: "a commit dated before its parent", base: "main", minutes: []int{0, 2, 1},
			first: func(commit, _ string) []string { return []string{commit, "list"} }},
		{name: "150 commits on the default branch", base: "main", minutes: inOrder(150),
			first: func(commit, _ string) []string { return slices.Repeat([]string{commit}, 2) }},
		{name: "600 commits on the default branch", base: "main", minutes: inOrder(600),
			first: func(commit, _ string) []string { return slices.Repeat([]string{commit}, 5) }},
		{name: "150 commits on another branch", base: "lower", minutes: inOrder(150),
			first: func(commit, branch string) []string { return []string{commit, branch, branch} },
			later: func(commit, branch string) []string { return []string{commit, branch, branch} }},
	} {
		for _, pulls := range []int{1, 10} {
			t.Run(fmt.Sprintf("%s, %d pull requests", kind.name, pulls), func(t *testing.T) {
				t.Parallel()
				e := newHeadEvents(t)
				e.recordDefaultBranch("main")
				own, moved := seedGadgetsIssue(t, e.ctx, e.pool, 1), seedGadgetsIssue(t, e.ctx, e.pool, 3)
				requests := 0
				for number := 1; number <= pulls; number++ {
					first, second := fmt.Sprintf("%038xa1", number), fmt.Sprintf("%038xb2", number)
					for _, event := range []struct {
						action, head, issue string
						asked               func(fromCommit, fromBranch string) []string
					}{
						{"opened", first, own, kind.first},
						{"edited", first, own, kind.later},
						{"labeled", first, own, kind.later},
						{"synchronize", second, moved, kind.first},
						{"edited", second, moved, kind.later},
						{"labeled", second, moved, kind.later},
					} {
						fromCommit, fromBranch := compareOf(headReadBase, event.head), compareOf(kind.base, event.head)
						pages := slices.Collect(slices.Chunk(headReadHistory(event.head, headReadTrailer(event.issue), kind.minutes...), 100))
						e.answers.set(pages, map[string]comparisonAnswer{fromCommit: {pages: pages}, fromBranch: {pages: pages}})
						var want []string
						if event.asked != nil {
							want = event.asked(fromCommit, fromBranch)
						}
						credited, asked := e.deliver(event.action, pullAt(number, event.head, kind.base, headReadBase))
						e.want(fmt.Sprintf("#%d %s", number, event.action), credited, event.issue, asked, want)
						requests += len(asked)
					}
				}
				t.Logf("%s: %d pull requests, two heads of three events each: %d requests for commits", kind.name, pulls, requests)
			})
		}
	}
}

// TestTheIntakeCreditsAHeadByTheCommitsItsListHolds: the comparison of a pull request's base commit
// and its head gives an event the issue GitHub's list gives it, also where a comparison from the
// base branch's name would not. A head of more than a page is credited by the comparison from that
// name, unless its base is the default branch. A read that names no base commit files nothing, so
// the next event asks again.
func TestTheIntakeCreditsAHeadByTheCommitsItsListHolds(t *testing.T) {
	t.Parallel()
	const own, other = "GDGT-1", "GDGT-3"
	fromCommit, fromBranch := compareOf(headReadBase, headReadX), compareOf("main", headReadX)
	atX := func(issue string) map[string]any { return headReadCommit(headReadX, headReadTrailer(issue)) }
	first := func(issue string) map[string]any { return headReadCommit(headReadFirst, headReadTrailer(issue)) }
	dated := func(commit map[string]any, minute int) map[string]any {
		commit["commit"].(map[string]any)["committer"] = map[string]any{"date": time.Date(2026, 11, 1, 0, minute, 0, 0, time.UTC).Format(time.RFC3339)}
		return commit
	}
	late := func(issue string) map[string]any { return dated(headReadCommit(headReadXB, headReadTrailer(issue)), 9) }
	after := func(commit map[string]any, parent string) map[string]any {
		commit["parents"] = []any{map[string]any{"sha": parent}}
		return dated(commit, 1)
	}
	for _, row := range []struct {
		name     string
		listed   [][]map[string]any
		compared map[string]comparisonAnswer
		trunk    string
		change   func(pull map[string]any)
		credited string
		asked    []string
		filed    []string
	}{
		{
			name: "a stacked pull request whose base branch took in a commit of it", listed: oneCommitPage(first(own), atX(other)),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage(first(own), atX(other))}, fromBranch: {pages: oneCommitPage(atX(other))}},
			credited: own, asked: []string{fromCommit}, filed: []string{own, other},
		},
		{
			name: "a base branch that is gone", listed: oneCommitPage(atX(own)),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage(atX(own))}},
			credited: own, asked: []string{fromCommit}, filed: []string{own},
		},
		{
			name: "a head that a force-push has replaced", listed: oneCommitPage(headReadCommit(headReadXB, headReadTrailer(other))),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage(atX(own))}},
			credited: own, asked: []string{fromCommit}, filed: []string{own},
		},
		{
			name: "a base changed since the event", listed: oneCommitPage(first(other), atX(own)),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage(atX(own))}},
			credited: own, asked: []string{fromCommit}, filed: []string{own},
		},
		{
			name: "a list that orders a commit before its parent", listed: oneCommitPage(first(other), late(own), atX(own)),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage(late(own), after(first(other), headReadXB), after(atX(own), headReadFirst))}},
			credited: other, asked: []string{fromCommit, "list"}, filed: []string{other, own},
		},
		{
			name: "such an order in a list of another base", listed: oneCommitPage(first(other), atX(own)),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage(late(own), after(first(other), headReadXB), after(atX(own), headReadFirst))}},
			credited: other, asked: []string{fromCommit, "list"},
		},
		{
			name: "more than a page of commits on the default branch", listed: [][]map[string]any{{first(other)}, {atX(other)}}, trunk: "main",
			compared: map[string]comparisonAnswer{fromCommit: {pages: [][]map[string]any{{first(own)}, {atX(other)}}}},
			credited: own, asked: []string{fromCommit, fromCommit}, filed: []string{own, other},
		},
		{
			name: "more pages on the default branch than a read takes", listed: [][]map[string]any{{first(other)}, {atX(other)}}, trunk: "main",
			compared: map[string]comparisonAnswer{fromCommit: {pages: append(slices.Repeat([][]map[string]any{{first(own)}}, 5), []map[string]any{atX(other)})}},
			credited: own, asked: slices.Repeat([]string{fromCommit}, 5), filed: []string{own},
		},
		{
			name: "pages on the default branch that give fewer commits than GitHub counts", listed: [][]map[string]any{{first(other)}, {atX(other)}}, trunk: "main",
			compared: map[string]comparisonAnswer{
				fromCommit: {pages: [][]map[string]any{{first(other)}, {atX(other)}}, missing: 1},
				fromBranch: {pages: oneCommitPage(atX(own))},
			},
			credited: own, asked: []string{fromCommit, fromCommit, fromBranch},
		},
		{
			name: "more than a page of commits on a branch that took in one of them", listed: [][]map[string]any{{first(other)}, {atX(own)}}, trunk: "trunk",
			compared: map[string]comparisonAnswer{
				fromCommit: {pages: [][]map[string]any{{first(other)}, {atX(own)}}},
				fromBranch: {pages: oneCommitPage(atX(own))},
			},
			credited: own, asked: []string{fromCommit, fromBranch},
		},
		{
			name: "more than a page of commits in a repository whose default branch is not known", listed: [][]map[string]any{{first(other)}, {atX(own)}},
			compared: map[string]comparisonAnswer{
				fromCommit: {pages: [][]map[string]any{{first(other)}, {atX(own)}}},
				fromBranch: {pages: oneCommitPage(atX(own))},
			},
			credited: own, asked: []string{fromCommit, fromBranch},
		},
		{
			name: "a comparison of no commits", listed: oneCommitPage(atX(own)),
			compared: map[string]comparisonAnswer{fromCommit: {pages: oneCommitPage()}},
			credited: own, asked: []string{fromCommit, "list"},
		},
		{
			name: "an event that names no base commit", listed: oneCommitPage(atX(own)),
			change:   func(pull map[string]any) { delete(pull["base"].(map[string]any), "sha") },
			credited: own, asked: []string{"list"},
		},
		{
			name: "an event whose base commit is no commit", listed: oneCommitPage(atX(own)),
			change:   func(pull map[string]any) { pull["base"].(map[string]any)["sha"] = "main" },
			credited: own, asked: []string{"list"},
		},
		{
			name: "a head in a fork",
			change: func(pull map[string]any) {
				pull["head"].(map[string]any)["repo"] = map[string]any{"full_name": "stranger/gadgets"}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := newHeadEvents(t)
			seedGadgetsIssue(t, e.ctx, e.pool, 1)
			seedGadgetsIssue(t, e.ctx, e.pool, 3)
			e.answers.set(row.listed, row.compared)
			if row.trunk != "" {
				e.recordDefaultBranch(row.trunk)
			}
			const number = 61
			pull := func() map[string]any {
				pull := pullAt(number, headReadX, "main", headReadBase)
				if row.change != nil {
					row.change(pull)
				}
				return pull
			}
			credited, asked := e.deliver("opened", pull())
			e.want("opened", credited, row.credited, asked, row.asked)
			if keys := storedCommitKeysAt(t, e.ctx, e.pool, number, headReadX); !slices.Equal(keys, row.filed) {
				t.Errorf("the intake filed the commit keys %v, want %v", keys, row.filed)
			}
			again := row.asked
			if row.filed != nil {
				again = nil
			}
			credited, asked = e.deliver("labeled", pull())
			e.want("labeled", credited, row.credited, asked, again)
		})
	}
}

// TestAHeadWithAnotherBaseCommitIsAskedAgain: GitHub counts a pull request's commits from the base
// commit it records, so a head that keeps its commit and gets another base commit can hold other
// commits. The keys of the first base commit answer no event of the second, also after an event
// that was attributed from them.
func TestAHeadWithAnotherBaseCommitIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, action, before, after string }{
		{"a reopened pull request", "reopened", "main", "main"},
		{"the lower pull request of a stack merged", "edited", "lower", "main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := newHeadEvents(t)
			own, lower := seedGadgetsIssue(t, e.ctx, e.pool, 1), seedGadgetsIssue(t, e.ctx, e.pool, 3)
			const number = 61
			atX := headReadCommit(headReadX, headReadTrailer(own))
			before, after := oneCommitPage(atX), oneCommitPage(headReadCommit(headReadFirst, headReadTrailer(lower)), atX)
			compared := map[string]comparisonAnswer{
				compareOf(headReadBase, headReadX):  {pages: before},
				compareOf(headReadMoved, headReadX): {pages: after},
			}
			e.answers.set(before, compared)
			credited, asked := e.deliver("opened", pullAt(number, headReadX, row.before, headReadBase))
			e.want("opened", credited, own, asked, []string{compareOf(headReadBase, headReadX)})
			credited, asked = e.deliver("labeled", pullAt(number, headReadX, row.before, headReadBase))
			e.want("labeled", credited, own, asked, nil)

			e.answers.set(after, compared)
			credited, asked = e.deliver(row.action, pullAt(number, headReadX, row.after, headReadMoved))
			e.want(row.action+" on another base commit", credited, lower, asked, []string{compareOf(headReadMoved, headReadX)})
			credited, asked = e.deliver("labeled", pullAt(number, headReadX, row.after, headReadMoved))
			e.want("labeled on it", credited, lower, asked, nil)
		})
	}
}

// TestALateEventStoresNoKeysOverANewerHead: an event of a head the pull request has left reaches
// the intake after an event of the newer head. The row keeps the newer head, its issue and its
// keys, and the newer head's next event asks nothing.
func TestALateEventStoresNoKeysOverANewerHead(t *testing.T) {
	t.Parallel()
	e := newHeadEvents(t)
	own, moved := seedGadgetsIssue(t, e.ctx, e.pool, 1), seedGadgetsIssue(t, e.ctx, e.pool, 3)
	const number = 61
	newer := oneCommitPage(headReadCommit(headReadXB, headReadTrailer(moved)))
	e.answers.set(newer, map[string]comparisonAnswer{
		compareOf(headReadBase, headReadX):  {pages: oneCommitPage(headReadCommit(headReadX, headReadTrailer(own)))},
		compareOf(headReadBase, headReadXB): {pages: newer},
	})
	credited, asked := e.deliverAt("synchronize", 10, pullAt(number, headReadXB, "main", headReadBase))
	e.want("synchronize", credited, moved, asked, []string{compareOf(headReadBase, headReadXB)})
	credited, asked = e.deliverAt("edited", 5, pullAt(number, headReadX, "main", headReadBase))
	e.want("the late event", credited, moved, asked, []string{compareOf(headReadBase, headReadX)})
	if keys := storedCommitKeysAt(t, e.ctx, e.pool, number, headReadXB); !slices.Equal(keys, []string{moved}) {
		t.Errorf("after the late event the row holds the commit keys %v for the newer head, want [%s]", keys, moved)
	}
	credited, asked = e.deliverAt("labeled", 11, pullAt(number, headReadXB, "main", headReadBase))
	e.want("the newer head's next event", credited, moved, asked, nil)
}

// TestAnEventOfTheSameSecondStoresNoKeysOverTheRowsBaseCommit: GitHub dates events to the second, so
// two events of one head can have one time and name two base commits, and nothing says which is the
// newer. The row keeps the base commit that it has, and the keys that belong to it.
func TestAnEventOfTheSameSecondStoresNoKeysOverTheRowsBaseCommit(t *testing.T) {
	t.Parallel()
	e := newHeadEvents(t)
	own, lower := seedGadgetsIssue(t, e.ctx, e.pool, 1), seedGadgetsIssue(t, e.ctx, e.pool, 3)
	const number = 61
	atX := headReadCommit(headReadX, headReadTrailer(own))
	e.answers.set(nil, map[string]comparisonAnswer{
		compareOf(headReadBase, headReadX):  {pages: oneCommitPage(atX)},
		compareOf(headReadMoved, headReadX): {pages: oneCommitPage(headReadCommit(headReadFirst, headReadTrailer(lower)), atX)},
	})
	credited, asked := e.deliverAt("opened", 1, pullAt(number, headReadX, "main", headReadBase))
	e.want("opened", credited, own, asked, []string{compareOf(headReadBase, headReadX)})
	if _, asked = e.deliverAt("reopened", 1, pullAt(number, headReadX, "main", headReadMoved)); !slices.Equal(asked, []string{compareOf(headReadMoved, headReadX)}) {
		t.Errorf("reopened in the same second: GitHub was asked for %q, want the comparison from its own base commit", asked)
	}
	if keys := storedCommitKeysAt(t, e.ctx, e.pool, number, headReadX); !slices.Equal(keys, []string{own}) {
		t.Errorf("the row holds the commit keys %v, want [%s], those of the base commit that it keeps", keys, own)
	}
	credited, asked = e.deliverAt("labeled", 2, pullAt(number, headReadX, "main", headReadBase))
	e.want("labeled at the row's base commit", credited, own, asked, nil)
}

// TestAMergedPullRequestKeepsItsCommitList: a base commit that holds the merge holds the pull
// request's commits too, so a comparison from it names none of them.
func TestAMergedPullRequestKeepsItsCommitList(t *testing.T) {
	t.Parallel()
	e := newHeadEvents(t)
	own := seedGadgetsIssue(t, e.ctx, e.pool, 1)
	e.answers.set(oneCommitPage(headReadCommit(headReadX, headReadTrailer(own))), map[string]comparisonAnswer{
		compareOf(headReadBase, headReadX): {pages: oneCommitPage()},
		compareOf("main", headReadX):       {pages: oneCommitPage()},
	})
	merged := headReadPullJSON(61, true)
	merged["base"].(map[string]any)["sha"] = headReadBase
	credited, asked := e.deliver("closed", merged)
	e.want("the merge", credited, own, asked, []string{"list"})
	if keys := storedCommitKeysAt(t, e.ctx, e.pool, 61, headReadX); keys != nil {
		t.Errorf("the merge's event filed the commit keys %v, want none: its list names no base", keys)
	}
}

func storedCommitKeysAt(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string) []string {
	t.Helper()
	var keys []string
	err := pool.QueryRow(ctx, `select coalesce(commit_keys, '{}') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1 and commit_keys_head = $2`, number, head).Scan(&keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the commit keys stored for #%d at %s: %v", number, head, err)
	}
	return keys
}

// TestCommitKeysAreFiledOnlyUnderTheHeadTheyWereReadAt: #N stands at x, whose one commit names
// GDGT-1 in its `Dispatch:` trailer, and no write has stored its commit keys. Each writer of the
// keys, the intake, the reconcile's refresh and the results read-through, learns head x and then
// reads the commit list. Where GitHub's list is of another head, xb after a force-push whose one
// commit names GDGT-3, or does not prove itself x's, the writer reads x's own commits through
// GitHub's compare of the base and x, so #N is credited to GDGT-1. A merged pull request's list
// is its final head's, so it is taken as read. Only a writer whose base is GitHub's answer of the
// same read, the refresh and the read-through, files the keys; an intake's base is its envelope's,
// which no list names, so it stores none (readCommitKeys).
func TestCommitKeysAreFiledOnlyUnderTheHeadTheyWereReadAt(t *testing.T) {
	t.Parallel()
	const (
		ownTrailer   = "feat: the work\n\nDispatch: GDGT-1"
		otherTrailer = "feat: other work\n\nDispatch: GDGT-3"
	)
	for _, row := range []struct {
		name     string
		writer   string
		listed   [][]map[string]any
		merged   bool
		compares int32
	}{
		{"the intake, its event read after a force-push", "intake",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the refresh, a force-push between its two reads", "refresh",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the read-through, a force-push between its two reads", "read-through",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the intake, its list of x on one page", "intake",
			[][]map[string]any{{headReadCommit(headReadX, ownTrailer)}}, false, 0},
		{"the intake, a one-page list of no commits", "intake",
			[][]map[string]any{{}}, false, 1},
		{"the refresh, a one-page list of no commits", "refresh",
			[][]map[string]any{{}}, false, 1},
		{"the intake, a list of two pages that ends at x", "intake",
			[][]map[string]any{{headReadCommit(headReadFirst, "feat: start")}, {headReadCommit(headReadX, ownTrailer)}}, false, 1},
		{"the intake, a merged pull request's list of two pages", "intake",
			[][]map[string]any{{headReadCommit(headReadFirst, "feat: start")}, {headReadCommit(headReadX, ownTrailer)}}, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			own, other := seedGadgetsIssue(t, ctx, pool, 1), seedGadgetsIssue(t, ctx, pool, 3)
			const number = 61
			fake := newFakeGitHub(t)
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, headReadPullJSON(number, row.merged))
			})
			fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{headReadPullJSON(number, row.merged)})
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
				page := 0
				if r.URL.Query().Get("page") == "2" {
					page = 1
				}
				if page+1 < len(row.listed) {
					scheme := "http"
					if r.TLS != nil {
						scheme = "https"
					}
					w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=100&page=2>; rel="next"`, scheme, r.Host, r.URL.Path))
				}
				mustEncode(t, w, row.listed[page])
			})
			var compares atomic.Int32
			fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
				compares.Add(1)
				if got := r.PathValue("basehead"); got != "main..."+headReadX {
					t.Errorf("compared %s, want main...%s", got, headReadX)
				}
				mustEncode(t, w, map[string]any{"total_commits": 1, "commits": []any{headReadCommit(headReadX, ownTrailer)}})
			})
			client := fake.newTestClient()
			switch row.writer {
			case "intake":
				intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
				action := "edited"
				if row.merged {
					action = "closed"
				}
				payload := envelopePayload(t, map[string]any{
					"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": headReadPullJSON(number, row.merged),
				})
				if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
					t.Fatalf("record #%d from its envelope: %v", number, err)
				}
			case "refresh":
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", number, err)
				}
			case "read-through":
				if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", headReadX, time.Now()); err != nil {
					t.Fatalf("read #%d through its head: %v", number, err)
				}
			}
			if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != own {
				t.Errorf("#%d at x is credited to %q, want %s, which x's own commit names (%s names only xb's)", number, creditedTo(got.IssueKey), own, other)
			}
			keys := storedCommitKeysAt(t, ctx, pool, number, headReadX)
			if row.writer == "intake" && keys != nil {
				t.Errorf("the intake filed the commit keys %v for x, want none: its event's base is no read's", keys)
			}
			if row.writer != "intake" && !slices.Equal(keys, []string{own}) {
				t.Errorf("the commit keys stored for x are %v, want [%s], x's own", keys, own)
			}
			if got := compares.Load(); got != row.compares {
				t.Errorf("GitHub was asked %d times to compare main with x, want %d", got, row.compares)
			}
		})
	}
	t.Run("the refresh, an unchanged cached hundred-commit page with an empty probe", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		own := seedGadgetsIssue(t, ctx, pool, 1)
		const (
			number = 61
			etag   = `"unchanged-hundred-commits"`
		)
		listed := make([]map[string]any, 100)
		for index := range listed {
			listed[index] = headReadCommit(fmt.Sprintf("%040x", index+1), "feat: start")
		}
		listed[99] = headReadCommit(headReadX, ownTrailer)
		fake := newFakeGitHub(t)
		fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, headReadPullJSON(number, false))
		})
		var full, notModified, probes, compares atomic.Int32
		fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("per_page"); got != "100" {
				refuseRequest(t, w, "commits requested %q per page, want 100", got)
				return
			}
			switch page := r.URL.Query().Get("page"); page {
			case "1":
				w.Header().Set("ETag", etag)
				if validator := r.Header.Get("If-None-Match"); validator != "" {
					if validator != etag {
						refuseRequest(t, w, "commit page sent If-None-Match %q, want %q", validator, etag)
						return
					}
					notModified.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				full.Add(1)
				mustEncode(t, w, listed)
			case "2":
				probes.Add(1)
				mustEncode(t, w, []map[string]any{})
			default:
				refuseRequest(t, w, "commits requested page %q, want 1 or 2", page)
			}
		})
		refusal := githubtest.ReadFixture(t, "compare-not-available.json")
		fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
			compares.Add(1)
			if got := r.PathValue("basehead"); got != "main..."+headReadX {
				t.Errorf("compared %s, want main...%s", got, headReadX)
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write(refusal)
		})
		client := fake.newTestClient()
		attributor := NewAttributor()
		messages, err := fetchCommitMessages(ctx, attributor.waits, client, "acme", "gadgets", number)
		if err != nil {
			t.Fatalf("prime #%d's conditional commit cache: %v", number, err)
		}
		if len(messages) != 100 || messages[99] != ownTrailer {
			t.Fatalf("the priming read returned %d commits, want 100 ending with x's own trailer", len(messages))
		}
		if full.Load() != 1 || notModified.Load() != 0 || probes.Load() != 0 {
			t.Fatalf("the priming read made %d full reads, %d conditional hits and %d empty probes, want 1, 0 and 0",
				full.Load(), notModified.Load(), probes.Load())
		}
		if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
			t.Fatalf("refresh #%d from its cached commits: %v", number, err)
		}
		got := readHead(t, ctx, pool, "acme/gadgets", number)
		if creditedTo(got.IssueKey) != own || got.AttributionSource != string(sourceCommitMessage) {
			t.Errorf("#%d is credited to %q from %q, want %s from its commit messages", number, creditedTo(got.IssueKey), got.AttributionSource, own)
		}
		if got.HeadSHA != headReadX || got.State != "open" || got.CheckedAt == nil {
			t.Errorf("#%d has head %q, state %q and checked_at %v, want x, open and read", number, got.HeadSHA, got.State, got.CheckedAt)
		}
		var complete bool
		if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads
			where repo = 'acme/gadgets' and number = $1`, number).Scan(&complete); err != nil {
			t.Fatalf("read #%d's attribution completeness: %v", number, err)
		}
		if !complete {
			t.Errorf("#%d's cached commit messages left its attribution incomplete", number)
		}
		if keys := storedCommitKeysAt(t, ctx, pool, number, headReadX); !slices.Equal(keys, []string{own}) {
			t.Errorf("the commit keys stored for x are %v, want [%s], x's own", keys, own)
		}
		if full.Load() != 1 || notModified.Load() != 1 || probes.Load() != 1 {
			t.Errorf("the two commit reads made %d full reads, %d conditional hits and %d empty probes, want 1 each",
				full.Load(), notModified.Load(), probes.Load())
		}
		if got := compares.Load(); got != 0 {
			t.Errorf("GitHub was asked %d times to compare main with x, want none: only the first page supplied commits", got)
		}
	})
}

// TestAnIntakeCommitReadThatOutlastsItsShareLeavesTheRowUnreadNotLost: GitHub holds #N's commit
// list until the request ends. The intake's read of it ends headWriteReserve before the
// message's own deadline, so the head is still written, incomplete and unread for the reconcile,
// and the envelope is not handed back.
func TestAnIntakeCommitReadThatOutlastsItsShareLeavesTheRowUnreadNotLost(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedGadgetsIssue(t, ctx, pool, 1)
	const number = 62
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	payload := envelopePayload(t, map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": headReadPullJSON(number, false),
	})
	bounded, cancel := context.WithTimeout(ctx, headWriteReserve+time.Second)
	defer cancel()
	started := time.Now()
	if _, err := intake.handlePullRequestEnvelope(bounded, nil, payload); err != nil {
		t.Fatalf("handle #%d's envelope after %v = %v, want nil: the write keeps its share of the deadline", number, time.Since(started), err)
	}
	var read, complete bool
	if err := pool.QueryRow(ctx, `select checked_at is not null, attribution_complete from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, number).Scan(&read, &complete); err != nil {
		t.Fatalf("read #%d's head row: %v", number, err)
	}
	if read || complete {
		t.Errorf("#%d's head row read %v, complete %v; want unread and incomplete: its commit list was not read", number, read, complete)
	}
}

// TestAnIntakeCommitReadStoresNothingItsBaseCannotName: GitHub retargets #N from main to release
// while an event of its old base is in flight, so the list the intake reads is of the new base
// while the event names the old one (commitHead.baseEvent). The read decides that event's own
// issue, as every read before this release did, and the write stores neither the commit keys nor
// a digest of its other inputs: the next event, whose title and body are the same, finds nothing
// to keep and reads the commit list itself.
func TestAnIntakeCommitReadStoresNothingItsBaseCannotName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 67
	var commitReads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: "+own)})
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	record := func(base, at string) {
		t.Helper()
		pull := headReadPullJSON(number, false)
		pull["base"].(map[string]any)["ref"] = base
		pull["updated_at"] = at
		payload := envelopePayload(t, map[string]any{
			"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull,
		})
		if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
			t.Fatalf("record #%d's event on %s: %v", number, base, err)
		}
	}

	record("main", "2026-12-01T00:00:00Z")
	if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != own {
		t.Fatalf("#%d after its first event is credited to %q, want %s, which the list it read names", number, creditedTo(got.IssueKey), own)
	}
	var keys []string
	var base, digest *string
	if err := pool.QueryRow(ctx, `select commit_keys, commit_keys_base, read_inputs_digest from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, number).Scan(&keys, &base, &digest); err != nil {
		t.Fatalf("read what #%d stores of its read: %v", number, err)
	}
	if keys != nil || base != nil {
		t.Errorf("the intake stored the keys %v under base %v, want none: its list names no base", keys, base)
	}
	if digest == nil || *digest != "" {
		t.Errorf("the intake stored the read inputs %v, want the mark that stands for none: a digest keeps the next event, and none reads as a row written before digests", digest)
	}
	record("main", "2026-12-01T01:00:00Z")
	if reads := commitReads.Load(); reads != 2 {
		t.Errorf("the second event, of the same base and the same inputs, read #%d's commits %d times in all, want 2: it may keep nothing of a read whose base is no read's", number, reads)
	}
}

// TestAFailedComparisonIsReadAgain: where GitHub does not give the comparison, the event is credited
// by the pull request's list. The list names no base, so the write files no keys and stores the mark
// that stands for no inputs, and the next event asks for the comparison again. A rate limit asks for
// nothing more and leaves the row unread, for the reconcile.
func TestAFailedComparisonIsReadAgain(t *testing.T) {
	t.Parallel()
	comparison := compareOf(headReadBase, headReadX)
	for _, row := range []struct {
		name    string
		failed  comparisonAnswer
		limited bool
	}{
		{name: "404", failed: comparisonAnswer{status: http.StatusNotFound}},
		{name: "422", failed: comparisonAnswer{status: http.StatusUnprocessableEntity}},
		{name: "500", failed: comparisonAnswer{status: http.StatusInternalServerError}},
		{name: "502", failed: comparisonAnswer{status: http.StatusBadGateway}},
		{name: "a page over the limit", failed: comparisonAnswer{pages: oneCommitPage(headReadCommit(headReadX, strings.Repeat("x", commitPageLimit)))}},
		{name: "a rate limit", failed: comparisonAnswer{status: http.StatusTooManyRequests}, limited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := newHeadEvents(t)
			own := seedGadgetsIssue(t, e.ctx, e.pool, 1)
			const number = 67
			commits := oneCommitPage(headReadCommit(headReadX, headReadTrailer(own)))
			e.answers.set(commits, map[string]comparisonAnswer{comparison: row.failed})
			if row.limited {
				credited, asked := e.deliver("opened", pullAt(number, headReadX, "main", headReadBase))
				e.want("the limited event", credited, "", asked, []string{comparison})
				if head := readHead(t, e.ctx, e.pool, "acme/gadgets", number); head.CheckedAt != nil {
					t.Errorf("the row was read at %v, want unread: GitHub answered a rate limit", head.CheckedAt)
				}
				return
			}
			for _, action := range []string{"opened", "labeled"} {
				credited, asked := e.deliver(action, pullAt(number, headReadX, "main", headReadBase))
				e.want(action, credited, own, asked, []string{comparison, "list"})
				var base, digest *string
				if err := e.pool.QueryRow(e.ctx, `select commit_keys_base, read_inputs_digest from pull_request_heads
					where repo = 'acme/gadgets' and number = $1`, number).Scan(&base, &digest); err != nil {
					t.Fatalf("read what #%d stores of its read: %v", number, err)
				}
				if base != nil || digest == nil || *digest != "" {
					t.Errorf("after the %s event the row stores keys of the base %v and the read inputs %v, want no keys and the mark that stands for no inputs", action, base, digest)
				}
			}
			e.answers.set(nil, map[string]comparisonAnswer{comparison: {pages: commits}})
			credited, asked := e.deliver("unlabeled", pullAt(number, headReadX, "main", headReadBase))
			e.want("after GitHub answers again", credited, own, asked, []string{comparison})
			credited, asked = e.deliver("labeled", pullAt(number, headReadX, "main", headReadBase))
			e.want("the event after it", credited, own, asked, nil)
		})
	}
}

// TestAComparisonThatHangsLeavesTheListItsTime: GitHub holds the comparison open past the client's
// bound for one request. It is asked once, and the list then decides within the message's deadline.
func TestAComparisonThatHangsLeavesTheListItsTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 68
	var compares atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(_ http.ResponseWriter, r *http.Request) {
		compares.Add(1)
		<-r.Context().Done()
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadCommit(headReadX, headReadTrailer(own))})
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(githubapp.WithRequestTimeout(time.Second)), events.NewBroker(), nil, NewAttributor())
	payload := envelopePayload(t, map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pullAt(number, headReadX, "main", headReadBase),
	})
	if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
		t.Fatalf("record #%d's event: %v", number, err)
	}
	if got := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey); got != own {
		t.Errorf("#%d is credited to %q, want %s, which its list names", number, got, own)
	}
	if got := compares.Load(); got != 1 {
		t.Errorf("GitHub was asked %d times for the comparison it holds, want 1", got)
	}
}

// TestAStampAfterAnUnreadHeadMoveDoesNotKeepThePreviousHeadsRead: #N's row is read and complete at
// x, whose commit credits GDGT-1, and that read stored the inputs it decided from. A push moves the
// head to xb and GitHub refuses the commit list, so the write stores the move incomplete and
// unread. The reconcile stamps the row it could not complete (MarkPullRequestHeadChecked).
// The auto-merge that follows at xb carries the title, body and branch x's read decided from, so
// its own inputs are x's: it reads xb's commits and credits what they name, rather than keeping the
// issue a read of another head decided.
func TestAStampAfterAnUnreadHeadMoveDoesNotKeepThePreviousHeadsRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first, moved := seedGadgetsIssue(t, ctx, pool, 1), seedGadgetsIssue(t, ctx, pool, 3)
	const number = 65
	var refused atomic.Bool
	var standsAt atomic.Value
	var commitReads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		if refused.Load() {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		head, _ := standsAt.Load().(string)
		message := "feat: the work\n\nDispatch: " + first
		if head == headReadXB {
			message = "feat: more of the work\n\nDispatch: " + moved
		}
		mustEncode(t, w, []any{headReadCommit(head, message)})
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	record := func(action, head string) {
		t.Helper()
		standsAt.Store(head)
		pull := headReadPullJSON(number, false)
		pull["head"].(map[string]any)["sha"] = head
		payload := envelopePayload(t, map[string]any{
			"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull,
		})
		if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
			t.Fatalf("record #%d's %s at %s: %v", number, action, head[:4], err)
		}
	}
	stored := func() (issue string, read, complete bool) {
		t.Helper()
		var key *string
		var checked *time.Time
		if err := pool.QueryRow(ctx, `select issue_key, checked_at, attribution_complete from pull_request_heads
			where repo = 'acme/gadgets' and number = $1`, number).Scan(&key, &checked, &complete); err != nil {
			t.Fatalf("read #%d's head row: %v", number, err)
		}
		return creditedTo(key), checked != nil, complete
	}

	record("opened", headReadX)
	if issue, read, complete := stored(); issue != first || !read || !complete {
		t.Fatalf("#%d at x is credited to %q, read %v, complete %v; want %s, read and complete", number, issue, read, complete, first)
	}
	refused.Store(true)
	record("synchronize", headReadXB)
	if issue, read, complete := stored(); read || complete || issue != first {
		t.Fatalf("#%d after the move GitHub refused is credited to %q, read %v, complete %v; want %s kept, unread and incomplete",
			number, issue, read, complete, first)
	}
	if err := MarkPullRequestHeadChecked(ctx, pool, "acme/gadgets", number, 0, time.Now()); err != nil {
		t.Fatalf("stamp #%d, which the reconcile read and could not complete: %v", number, err)
	}

	refused.Store(false)
	before := commitReads.Load()
	record("auto_merge_enabled", headReadXB)
	if reads := commitReads.Load() - before; reads != 1 {
		t.Errorf("the event at xb read #%d's commit list %d times, want once: the row's read is of another head", number, reads)
	}
	if issue, read, complete := stored(); issue != moved || !read || !complete {
		t.Errorf("#%d after the event at xb is credited to %q, read %v, complete %v; want %s, which xb's commit names, read and complete",
			number, issue, read, complete, moved)
	}
}

// TestTheReconcileFillsTheReadInputsOfARowWrittenBeforeThem: #N's row was written complete and
// read under the current rule by a build that stored no read inputs, as every row before them is.
// The reconcile offers it once, its refresh stores the inputs and the commit keys, and it is not
// offered again. #M's repository answers 404, so its refresh only stamps it, and it is offered once.
func TestTheReconcileFillsTheReadInputsOfARowWrittenBeforeThem(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const filled, unreadable = 63, 64
	for _, number := range []int{filled, unreadable} {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				event_at, checked_at, facts_at, attribution_rule, attribution_complete)
			values ('acme/gadgets', $1, $2, 'topic', 'main', 'open', $3, 'commit_message',
				'2026-12-01T00:00:00Z', now(), now(), $4, true)`, number, headReadX, own, AttributionRuleVersion); err != nil {
			t.Fatalf("store #%d as a row a build before the read inputs wrote: %v", number, err)
		}
	}
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", filled), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headReadPullJSON(filled, false))
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", filled), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: GDGT-1")})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadable), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	offered := func() []int {
		t.Helper()
		heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the rows the reconcile reads: %v", err)
		}
		var numbers []int
		for _, head := range heads {
			numbers = append(numbers, head.Number)
		}
		slices.Sort(numbers)
		return numbers
	}
	if got := offered(); !slices.Equal(got, []int{filled, unreadable}) {
		t.Fatalf("the reconcile offers %v, want [%d %d]: rows read under the current rule that hold no read inputs", got, filled, unreadable)
	}
	if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the reconcile's pass of the head rows: %v", err)
	}
	if got := offered(); len(got) != 0 {
		t.Errorf("after one pass the reconcile offers %v, want none", got)
	}
	var digest string
	if err := pool.QueryRow(ctx, `select coalesce(read_inputs_digest, '') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, filled).Scan(&digest); err != nil {
		t.Fatalf("read #%d's read inputs: %v", filled, err)
	}
	if digest == "" {
		t.Errorf("#%d's refresh stored no read inputs", filled)
	}
	if got := storedCommitKeysAt(t, ctx, pool, filled, headReadX); !slices.Equal(got, []string{own}) {
		t.Errorf("#%d's refresh stored commit keys %v for x, want [%s]", filled, got, own)
	}
}

// TestBodyInputsOfAnotherParserVersionReadAsNone: a cut envelope whose body inputs a listener of
// this build's parser read (version 1) is attributed from them; one whose inputs name another
// version is written as an envelope that carries none, unread for the reconcile, since Dispatch
// cannot tell what that parser read.
func TestBodyInputsOfAnotherParserVersionReadAsNone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	for _, row := range []struct {
		name    string
		number  int
		version int
		read    bool
	}{
		{"inputs of this build's parser", 66, 1, true},
		{"inputs of another parser", 67, 2, false},
	} {
		pull := headReadPullJSON(row.number, false)
		pull["body"] = strings.Repeat("The work, described at length. ", 100) + "\n\nDispatch: " + own
		payload := envelopePayload(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull})
		if payload["body_truncated"] != "true" {
			t.Fatalf("%s: the listener kept #%d's whole body, want it cut", row.name, row.number)
		}
		payload["body_inputs"] = fmt.Sprintf(`{"version":%d,"keys":[%q],"cites":[],"trailers":["Dispatch: %s"]}`, row.version, own, own)
		if _, err := intake.recordPullRequestHead(ctx, payload, row.number); err != nil {
			t.Fatalf("%s: record #%d: %v", row.name, row.number, err)
		}
		got := readHead(t, ctx, pool, "acme/gadgets", row.number)
		if read := got.CheckedAt != nil; read != row.read {
			t.Errorf("%s: #%d's row read = %v, want %v", row.name, row.number, read, row.read)
		}
		if row.read && creditedTo(got.IssueKey) != own {
			t.Errorf("%s: #%d is credited to %q, want %s", row.name, row.number, creditedTo(got.IssueKey), own)
		}
	}
}
