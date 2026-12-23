package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// graphCommit is one commit of a graphHistory: its parents and its committer's date.
type graphCommit struct {
	sha     string
	parents []string
	at      time.Time
	message string
}

// graphHistory is one pull request whose history a fake GitHub serves as GitHub serves a history
// past its 10,000-commit cap (cybermonklabs/legion#12291, measured on 2026-12-22): the pull request
// and its comparison both count at most 10,000 commits, the comparison's ahead_by counts them all,
// its pages hold the newest 10,000 by committer date, oldest first, and the commit list holds the
// newest 250. It serves the comparison of its merge base with any commit of its graph, and the
// GraphQL query of commit dates.
type graphHistory struct {
	repo   string
	number int
	// base is the pull request's base, and mergeBase the commit each comparison names as its
	// merge base; heldByBase is what the head's comparison leaves out, the ancestors of base,
	// which a criss-cross row makes more than mergeBase's.
	base, mergeBase string
	heldByBase      map[string]bool
	head            string
	commits         map[string]*graphCommit
	// drop, where set, is a commit every comparison of an edge leaves out; duplicate makes the
	// head's comparison list its second commit twice in place of its first.
	drop      string
	duplicate bool
	// hold, where set, sees each comparison of an edge before it is answered, and answers it
	// itself where it says so.
	hold func(w http.ResponseWriter, r *http.Request) bool
	// noAhead makes the comparisons name no ahead_by.
	noAhead bool
	// headPage, where set, is told each page of the head's comparison asked for.
	headPage func(page int)
	// headFromMergeBase lists the head's comparison from the merge base rather than the base, as a
	// comparison of a criss-cross history does, and counts its ahead_by from the base.
	headFromMergeBase bool

	// once fixes, at the first request served, the head's history from the base (history), the
	// head's comparison (headList) and what the merge base holds (mergeHeld).
	once              sync.Once
	history, headList []*graphCommit
	mergeHeld         map[string]bool

	compares, queries atomic.Int32
}

// ancestors is sha and every commit it reaches, as a set.
func (g *graphHistory) ancestors(sha string) map[string]bool {
	seen := map[string]bool{}
	stack := []string{sha}
	for len(stack) > 0 {
		at := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[at] || g.commits[at] == nil {
			continue
		}
		seen[at] = true
		stack = append(stack, g.commits[at].parents...)
	}
	return seen
}

// newestHeldBy is the newest commit tip reaches that held holds, by committer date: the merge base
// GitHub names for a comparison of held's tip with tip, where the two have one.
func (g *graphHistory) newestHeldBy(tip string, held map[string]bool) string {
	var newest *graphCommit
	for sha := range g.ancestors(tip) {
		if c := g.commits[sha]; held[sha] && (newest == nil || c.at.After(newest.at)) {
			newest = c
		}
	}
	if newest == nil {
		return ""
	}
	return newest.sha
}

// past is the commits tip reaches that held does not, by committer date, oldest first.
func (g *graphHistory) past(tip string, held map[string]bool) []*graphCommit {
	var commits []*graphCommit
	for sha := range g.ancestors(tip) {
		if !held[sha] {
			commits = append(commits, g.commits[sha])
		}
	}
	slices.SortFunc(commits, func(a, b *graphCommit) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return strings.Compare(a.sha, b.sha)
	})
	return commits
}

func graphCommitsJSON(commits []*graphCommit) []any {
	answer := make([]any, len(commits))
	for i, commit := range commits {
		parents := make([]any, len(commit.parents))
		for j, parent := range commit.parents {
			parents[j] = map[string]any{"sha": parent}
		}
		answer[i] = map[string]any{"sha": commit.sha, "parents": parents, "commit": map[string]any{
			"message": commit.message, "committer": map[string]any{"date": commit.at.Format(time.RFC3339)},
		}}
	}
	return answer
}

// fixed is g's history, the head's comparison and what the merge base holds, computed once.
func (g *graphHistory) fixed() ([]*graphCommit, []*graphCommit, map[string]bool) {
	g.once.Do(func() {
		g.mergeHeld = g.ancestors(g.mergeBase)
		g.history = g.past(g.head, g.heldByBase)
		g.headList = g.history
		if g.headFromMergeBase {
			g.headList = g.past(g.head, g.mergeHeld)
		}
	})
	return g.history, g.headList, g.mergeHeld
}

func (g *graphHistory) pullJSON() map[string]any {
	history, _, _ := g.fixed()
	return map[string]any{
		"number": g.number, "title": "feat: the work", "body": "", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", g.repo, g.number),
		"user": map[string]any{"login": "octocat"}, "labels": []any{}, "state": "open", "merged": false,
		"created_at": "2026-11-27T12:57:00Z", "updated_at": "2026-11-28T12:57:00Z",
		"commits": min(len(history), githubCommitCap),
		"head":    map[string]any{"ref": "topic", "sha": g.head, "repo": map[string]any{"full_name": g.repo}},
		"base":    map[string]any{"ref": "main", "sha": g.base, "repo": map[string]any{"full_name": g.repo}},
	}
}

func serveGraphHistory(t *testing.T, fake *fakeGitHub, g *graphHistory) {
	t.Helper()
	pull := fmt.Sprintf("/repos/%s/pulls/%d", g.repo, g.number)
	fake.handle("GET "+pull, func(w http.ResponseWriter, r *http.Request) { mustEncode(t, w, g.pullJSON()) })
	fake.handle("GET "+pull+"/commits", func(w http.ResponseWriter, r *http.Request) {
		history, _, _ := g.fixed()
		listed := history[max(0, len(history)-250):]
		page := requestedPage(r)
		from := min((page-1)*100, len(listed))
		to := min(from+100, len(listed))
		if to < len(listed) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, graphCommitsJSON(listed[from:to]))
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/compare/{basehead}", g.repo), func(w http.ResponseWriter, r *http.Request) {
		from, tip, _ := strings.Cut(r.PathValue("basehead"), "...")
		history, headList, held := g.fixed()
		mergeBase := g.mergeBase
		var compared []*graphCommit
		if tip == g.head {
			if from != g.base {
				t.Errorf("the head's comparison asked %s...%s, want %s...%s", from, tip, g.base, g.head)
			}
			compared = headList
			if g.headPage != nil {
				g.headPage(requestedPage(r))
			}
		} else {
			g.compares.Add(1)
			if from != g.mergeBase {
				t.Errorf("a gap comparison asked %s...%s, want it from the merge base %s", from, tip, g.mergeBase)
			}
			if g.hold != nil && g.hold(w, r) {
				return
			}
			mergeBase = g.newestHeldBy(tip, held)
			compared = g.past(tip, held)
		}
		if tip != g.head && g.drop != "" {
			compared = slices.DeleteFunc(compared, func(c *graphCommit) bool { return c.sha == g.drop })
		}
		answer := map[string]any{"status": "ahead", "merge_base_commit": map[string]any{"sha": mergeBase}}
		if mergeBase != g.mergeBase {
			answer["status"] = "diverged"
		}
		if len(compared) == 0 {
			answer["status"], answer["merge_base_commit"] = "behind", map[string]any{"sha": tip}
		}
		if !g.noAhead {
			answer["ahead_by"] = len(compared)
			if tip == g.head {
				answer["ahead_by"] = len(history)
			}
		}
		window := compared[max(0, len(compared)-githubCommitCap):]
		if tip == g.head && g.duplicate {
			window = append([]*graphCommit{window[1]}, window[1:]...)
		}
		answer["total_commits"] = len(window)
		page := requestedPage(r)
		lo := min((page-1)*comparePageSize, len(window))
		hi := min(lo+comparePageSize, len(window))
		answer["commits"] = graphCommitsJSON(window[lo:hi])
		mustEncode(t, w, answer)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/commits/{sha}/pulls", g.repo), func(w http.ResponseWriter, r *http.Request) {
		pull := g.pullJSON()
		delete(pull, "commits")
		mustEncode(t, w, []any{pull})
	})
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		g.queries.Add(1)
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the GraphQL query: %v", err)
		}
		repository := map[string]any{}
		for name, value := range body.Variables {
			sha, asked := value.(string)
			if !asked || !strings.HasPrefix(name, "s") {
				continue
			}
			alias := "c" + strings.TrimPrefix(name, "s")
			if commit := g.commits[sha]; commit != nil {
				repository[alias] = map[string]any{"oid": commit.sha, "committedDate": commit.at.Format(time.RFC3339)}
			} else {
				repository[alias] = nil
			}
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": repository}})
	})
}

// cappedGraph is a pull request of n commits past its base, a chain whose every 100th commit
// merges main's commit of that time, and whose commit at trailerAt carries message's trailer: main
// holds 60 commits, the last of which is the base and the merge base. The branch's commits are a
// minute apart, oldest first, and each main commit dates from just before the merge that takes it.
func cappedGraph(repo string, number, n, trailerAt int, trailer string) *graphHistory {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	g := &graphHistory{repo: repo, number: number, commits: map[string]*graphCommit{}}
	sha := func(kind, i int) string { return fmt.Sprintf("%02x%06x%032x", kind, number, i) }
	var main []string
	for k := range 60 {
		at := start.Add(time.Duration(100*k+50) * time.Minute).Add(-30 * time.Second)
		c := &graphCommit{sha: sha(1, k), at: at, message: fmt.Sprintf("main %d", k)}
		if k > 0 {
			c.parents = []string{main[k-1]}
		}
		g.commits[c.sha] = c
		main = append(main, c.sha)
	}
	previous := main[0]
	for i := range n {
		c := &graphCommit{sha: sha(2, i), parents: []string{previous}, at: start.Add(time.Duration(i) * time.Minute), message: fmt.Sprintf("step %d", i)}
		if k := i / 100; i%100 == 50 && k < len(main) {
			c.parents = append(c.parents, main[k])
		}
		if i == trailerAt {
			c.message = "an older step\n\nDispatch: " + trailer
		}
		g.commits[c.sha] = c
		previous = c.sha
	}
	g.head, g.base, g.mergeBase = previous, main[len(main)-1], main[len(main)-1]
	g.heldByBase = g.ancestors(g.base)
	return g
}

// readGraph reads g's history whole through fetchCommitMessagesWithToken, on ctx.
func readGraph(ctx context.Context, t *testing.T, fake *fakeGitHub, g *graphHistory, memo *CommitHistories) ([]string, int, error) {
	t.Helper()
	client := fake.newTestClient()
	token := func() (string, error) {
		return client.RepositoryToken(context.Background(), "acme", strings.TrimPrefix(g.repo, "acme/"))
	}
	owner, repo, _ := strings.Cut(g.repo, "/")
	return fetchCommitMessagesWithToken(onAHistoryDeadline(t, ctx), noPageWaits{}, client, token, owner, repo, g.number,
		historyOptions{head: g.head, base: g.base, memo: memo, fills: memo != nil})
}

// onAHistoryDeadline is ctx carrying a results read's history deadline five minutes away
// (WithHistoryDeadline), the deadline a read past GitHub's cap needs.
func onAHistoryDeadline(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	t.Cleanup(cancel)
	return WithHistoryDeadline(ctx, stop, time.Now(), nil)
}

// TestAHistoryPastGitHubsCapIsReadWholeThroughItsGap: a pull request 10,844 commits past its base,
// which GitHub counts as 10,000 and lists the newest 10,000 of, is read whole: the 844 commits the
// comparison left out come from comparisons of the merge base with each edge of what was read,
// dated through GraphQL, each naming an older merge base. A history of exactly 10,000 is read
// through its gap too, whose dates show nothing left out. The history is laid out oldest first, as an uncut comparison orders it, so
// the trailer of its 11th commit is there, first. Its control is a read that stops at the window.
func TestAHistoryPastGitHubsCapIsReadWholeThroughItsGap(t *testing.T) {
	t.Parallel()
	for _, n := range []int{10_844, githubCommitCap} {
		t.Run(fmt.Sprintf("%d commits", n), func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			g := cappedGraph("acme/widgets", 41, n, 10, "ACME-1")
			serveGraphHistory(t, fake, g)
			messages, calls, err := readGraph(t.Context(), t, fake, g, nil)
			if err != nil {
				t.Fatalf("the read answered %v, want the whole history", err)
			}
			want := make([]string, 0, n)
			for _, commit := range g.past(g.head, g.heldByBase) {
				want = append(want, commit.message)
			}
			if !slices.Equal(messages, want) {
				t.Fatalf("the read answered %d messages, the first %q; want the %d of the whole history oldest first, the first %q", len(messages), messages[:min(3, len(messages))], len(want), want[:3])
			}
			if !strings.Contains(messages[10], "Dispatch: ACME-1") {
				t.Fatalf("the 11th message is %q, want the trailer", messages[10])
			}
			if got := g.queries.Load(); got == 0 || got > 3 {
				t.Fatalf("the read asked %d GraphQL queries of dates, want 1 to 3", got)
			}
			t.Logf("the read took %d calls, %d of them gap comparisons' first pages and %d date queries", calls, g.compares.Load(), g.queries.Load())
		})
	}
}

// TestAHistoryPastGitHubsCapThatCannotBeShownWholeIsRefused: a history past the cap stays refused,
// for good, wherever its read cannot show by count that it read every commit GitHub counts: on its
// comparison's page 1, a comparison at the cap that names no ahead_by and a count past
// maxHistoryCommits; and in its read of the gap, whose counts the same head's comparisons give
// again, so they are also of the failures the process holds (heldAtGitHubsCap): a comparison that
// lists a commit twice, which would otherwise read whole with one message twice; a gap comparison
// that leaves a commit out, so the count falls short; a criss-cross history, whose base holds
// commits its merge base does not, so a gap comparison lists them and the count is reached with
// commits still unread (the row a read that stops once it reaches the count would prove); and a
// criss-cross history of exactly the cap, whose comparison lists commits the base holds in place
// of its oldest, so that total_commits and ahead_by agree on a cut list (the row a read that takes
// such a comparison whole would prove).
func TestAHistoryPastGitHubsCapThatCannotBeShownWholeIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		n     int
		shape func(g *graphHistory)
		gap   bool
	}{
		{name: "a comparison at the cap that names no ahead_by", n: 10_844, shape: func(g *graphHistory) { g.noAhead = true }},
		{name: "a count past maxHistoryCommits", n: maxHistoryCommits + 1},
		{name: "a comparison that lists a commit twice", n: 10_844, shape: func(g *graphHistory) { g.duplicate = true }, gap: true},
		{name: "a gap comparison that leaves a commit out", n: 10_844, shape: func(g *graphHistory) { g.drop = g.past(g.head, g.heldByBase)[3].sha }, gap: true},
		{gap: true, name: "a criss-cross history", n: 10_844, shape: func(g *graphHistory) {
			// A side branch of 844 commits, as many as the comparison leaves out, is merged by the
			// branch's 9,001st commit and by the base, past main's tip, which stays the merge base.
			// The base holds the side branch and the merge base does not, so the comparison of its
			// newest commit, the newest edge dated before the cut, lists 844 commits GitHub does not
			// count: the count is reached there while the branch's 844 oldest commits are unread.
			cut := g.past(g.head, g.heldByBase)[844].at
			side := g.commits[g.mergeBase].parents[0]
			for j := range 844 {
				c := &graphCommit{sha: fmt.Sprintf("%040x", 0x5000+j), parents: []string{side}, at: cut.Add(-time.Minute).Add(time.Duration(j) * 50 * time.Millisecond), message: fmt.Sprintf("side %d", j)}
				g.commits[c.sha] = c
				side = c.sha
			}
			merging := g.past(g.head, g.heldByBase)[9000]
			merging.parents = append(merging.parents, side)
			base := &graphCommit{sha: fmt.Sprintf("%040x", 0xba5e), parents: []string{g.base, side}, at: g.commits[g.base].at.Add(time.Second), message: "merge the side branch into main"}
			g.commits[base.sha] = base
			g.base = base.sha
			g.heldByBase = g.ancestors(g.base)
		}},
		{gap: true, name: "a criss-cross history of exactly the cap", n: githubCommitCap, shape: func(g *graphHistory) {
			// The head's comparison lists from the merge base, and so also lists an 844-commit side
			// branch the base holds, dated inside the window: its newest 10,000 leave the branch's
			// oldest commits out while total_commits and ahead_by both say 10,000.
			g.headFromMergeBase = true
			past := g.past(g.head, g.heldByBase)
			side := g.commits[g.mergeBase].parents[0]
			for j := range 844 {
				c := &graphCommit{sha: fmt.Sprintf("%040x", 0x7000+j), parents: []string{side}, at: past[8000].at.Add(time.Duration(j) * 50 * time.Millisecond), message: fmt.Sprintf("side %d", j)}
				g.commits[c.sha] = c
				side = c.sha
			}
			past[9000].parents = append(past[9000].parents, side)
			base := &graphCommit{sha: fmt.Sprintf("%040x", 0xba5e), parents: []string{g.base, side}, at: g.commits[g.base].at.Add(time.Second), message: "merge the side branch into main"}
			g.commits[base.sha] = base
			g.base = base.sha
			g.heldByBase = g.ancestors(g.base)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			g := cappedGraph("acme/widgets", 42, row.n, 10, "ACME-1")
			if row.shape != nil {
				row.shape(g)
			}
			serveGraphHistory(t, fake, g)
			messages, _, err := readGraph(t.Context(), t, fake, g, nil)
			if err == nil || messages != nil {
				t.Fatalf("the read answered %d messages and %v, want the history refused", len(messages), err)
			}
			if !historyRefusedForGood(err) || heldAtGitHubsCap(err) != row.gap {
				t.Fatalf("the read answered %v, refused for good %t and held at the cap %t; want refused for good, and held = %t",
					err, historyRefusedForGood(err), heldAtGitHubsCap(err), row.gap)
			}
			if row.gap && !errors.Is(err, errCommitListIncomplete) {
				t.Fatalf("the read answered %v, want an incomplete history", err)
			}
		})
	}
}

// TestTheProcessReadsOneHistoryPastGitHubsCapAtATime: a process reads one history past the cap at
// a time (CommitHistories.takePastCap). A results read that does not get it within its context, or
// has a second of its deadline left, fails for that read alone, refused neither for good nor as
// incomplete; a read with no history deadline is refused for good, for that reader. A read that holds it while its gap
// comparisons wait on GitHub, and whose caller then leaves, ends and lets a second read of another
// history, which waited for it, take it and read that history whole.
func TestTheProcessReadsOneHistoryPastGitHubsCapAtATime(t *testing.T) {
	t.Parallel()
	t.Run("a read that does not get it", func(t *testing.T) {
		t.Parallel()
		memo := newCommitHistories(1<<30, 1<<30)
		release, err := memo.takePastCap(onAHistoryDeadline(t, t.Context()))
		if err != nil {
			t.Fatalf("the first take answered %v, want the process's read", err)
		}
		defer release()
		cut, cancel := context.WithCancel(t.Context())
		cancel()
		soon, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		for _, take := range []struct {
			what string
			ctx  context.Context
		}{
			{"a take on a cut context", onAHistoryDeadline(t, cut)},
			{"a take with a second of its deadline left", WithHistoryDeadline(t.Context(), soon, time.Now(), nil)},
		} {
			_, err = memo.takePastCap(take.ctx)
			var busy *pastCapBusyError
			if !errors.As(err, &busy) || historyRefusedForGood(err) || errors.Is(err, errCommitListIncomplete) {
				t.Fatalf("%s answered %v, want it refused for that read alone", take.what, err)
			}
		}
		if _, err = memo.takePastCap(t.Context()); !errors.Is(err, errPastCapNeedsResultsRead) || !historyRefusedForGood(err) {
			t.Fatalf("a take with no history deadline answered %v, want it refused for good for that reader", err)
		}
	})
	t.Run("a read whose caller leaves", func(t *testing.T) {
		t.Parallel()
		fake, other := newFakeGitHub(t), newFakeGitHub(t)
		first := cappedGraph("acme/widgets", 43, 10_844, 10, "ACME-1")
		second := cappedGraph("acme/widgets", 44, 10_844, 10, "ACME-2")
		var once sync.Once
		holding := make(chan struct{})
		first.hold = func(_ http.ResponseWriter, r *http.Request) bool {
			once.Do(func() { close(holding) })
			<-r.Context().Done()
			return true
		}
		serveGraphHistory(t, fake, first)
		serveGraphHistory(t, other, second)
		memo := newCommitHistories(1<<30, 1<<30)
		reading, leave := context.WithCancel(t.Context())
		firstRead := make(chan error, 1)
		go func() {
			_, _, err := readGraph(reading, t, fake, first, memo)
			firstRead <- err
		}()
		testwait.Receive(t, "the first read to hold the process's read past the cap", holding)
		type answer struct {
			messages []string
			err      error
		}
		asked, later := make(chan struct{}, 1), make(chan int, 64)
		second.headPage = func(page int) {
			if page == 1 {
				asked <- struct{}{}
				return
			}
			select {
			case later <- page:
			default:
			}
		}
		secondRead := make(chan answer, 1)
		go func() {
			messages, _, err := readGraph(t.Context(), t, other, second, memo)
			secondRead <- answer{messages, err}
		}()
		testwait.Receive(t, "the second read to ask its comparison's page 1", asked)
		testwait.Quiet(t, "the second read's later pages while the first holds the process's read", later, 300*time.Millisecond,
			"no state shows a read waiting for the process's read, and a read that does not wait asks its next pages at once")
		leave()
		if err := testwait.Receive(t, "the first read to end once its caller left", firstRead); err == nil {
			t.Fatalf("the first read answered no error, want its caller's leaving")
		}
		got := testwait.Receive(t, "the second read to take the process's read and finish", secondRead)
		if got.err != nil || len(got.messages) != 10_844 {
			t.Fatalf("the second read answered %d messages and %v, want its history whole", len(got.messages), got.err)
		}
	})
}

// TestAResultsReadCreditsAHistoryPastGitHubsCapFromItsOldestCommits: the planted row. A results
// read's read of a commit's pull requests, on its history deadline, credits a pull request 10,844
// commits past its base from its one Dispatch trailer, which sits among the 844 commits GitHub's
// comparison leaves out. Its control is the read that refuses a history at the cap, which credits
// nobody. An intake's head write of the same pull request, on no results read's deadline, leaves
// the history for a results read: the row is incomplete and credits nobody.
func TestAResultsReadCreditsAHistoryPastGitHubsCapFromItsOldestCommits(t *testing.T) {
	t.Parallel()
	t.Run("a results read", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issues := seedFirstSourceIssues(t, ctx, pool)
		g := cappedGraph("acme/gadgets", 6160, 10_844, 10, issues.own)
		fake := newFakeGitHub(t)
		serveGraphHistory(t, fake, g)
		listed := g.past(g.head, g.heldByBase)
		pulls, err := NewAttributor().ReadCommitPulls(onAHistoryDeadline(t, withCallSlots(ctx, 8)), pool, fake.newTestClient(), &CommitMessageReads{}, HeadAnswers{}, g.repo, listed[len(listed)-150].sha, time.Now())
		if err != nil {
			t.Fatalf("read the commit's pull requests: %v", err)
		}
		if len(pulls.Heads) != 1 || creditedTo(pulls.Heads[0].IssueKey) != issues.own {
			t.Fatalf("the read answered %+v, want #6160 credited to %s from the trailer past the cap", pulls.Heads, issues.own)
		}
	})
	t.Run("an intake's head write", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issues := seedFirstSourceIssues(t, ctx, pool)
		const number = 6161
		g := cappedGraph("acme/gadgets", number, 10_844, 10, issues.own)
		fake := newFakeGitHub(t)
		serveGraphHistory(t, fake, g)
		tuning := tuningFor(t)
		tuning.clock = fakeIntakeClock()
		intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
		envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": g.repo}, "pull_request": g.pullJSON()})
		if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
			t.Fatalf("handle the envelope: %v", err)
		}
		var complete bool
		if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = $2`, g.repo, number).Scan(&complete); err != nil {
			t.Fatalf("read the head of #%d: %v", number, err)
		}
		if head := readHead(t, ctx, pool, g.repo, number); complete || head.IssueKey != nil || g.compares.Load() != 0 {
			t.Fatalf("the head of #%d is complete = %t, credited to %q, after %d gap comparisons; want it incomplete, crediting nobody, with none read",
				number, complete, creditedTo(head.IssueKey), g.compares.Load())
		}
	})
}

// TestAReconcilePassAsksNothingOfAHistoryPastGitHubsCapThatItCannotRead: after an intake's head
// write of a pull request past GitHub's cap, which only a results read reads, the reconcile's pass
// over stale heads, which carries no history deadline either, meets that as a lasting answer: it
// stamps the row read, and the next pass asks GitHub nothing of it. Its control is that answer
// taken as one for that read alone, which leaves the row unread for every pass to read again.
func TestAReconcilePassAsksNothingOfAHistoryPastGitHubsCapThatItCannotRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 6162
	g := cappedGraph("acme/gadgets", number, 10_844, 10, issues.own)
	var pageOnes atomic.Int32
	g.headPage = func(page int) {
		if page == 1 {
			pageOnes.Add(1)
		}
	}
	fake := newFakeGitHub(t)
	serveGraphHistory(t, fake, g)
	tuning := tuningFor(t)
	tuning.clock = fakeIntakeClock()
	intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": g.repo}, "pull_request": g.pullJSON()})
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
		t.Fatalf("handle the envelope: %v", err)
	}
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the first reconcile pass: %v", err)
	}
	var checked *time.Time
	if err := pool.QueryRow(ctx, `select checked_at from pull_request_heads where repo = $1 and number = $2`, g.repo, number).Scan(&checked); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	if checked == nil {
		t.Fatalf("the first pass left the head of #%d unread, want it read: no later pass takes the history", number)
	}
	first := pageOnes.Load()
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the second reconcile pass: %v", err)
	}
	if asked := pageOnes.Load() - first; asked != 0 || g.compares.Load() != 0 {
		t.Fatalf("the second pass asked the comparison's page 1 %d times and %d gap comparisons, want none", asked, g.compares.Load())
	}
}

// TestAFailedReadAtGitHubsCapIsHeldForTheSettleHourUnlessItWaitedForItsTurn: a read whose history
// read failed at GitHub's cap holds that history in the process for CommitPullSettledFor only where
// the failure says something of it. A wait for the process's turn says nothing, nor does a caller
// that left (TestAReadAtGitHubsCapWhoseCallerLeavesHoldsNothing), nor a stop of a read that took
// the turn short of the time a history takes: its write stamps the row with the read and its cause
// but no moment, so the results path never reads it as a refusal (headRefused), and the next
// results read reads the history whole. These are a results read with under 16 s of its deadline
// left, on its own repository's row and on a parent's (read_via); a results read of a parent's row
// that waits for the process's read, held by another, until its deadline stops it; the reconcile's
// pass over stale heads, which has no history deadline; and a results read its deadline stops
// while it reads the gap after it took the turn with 20 s left. Any other failure is held: a
// results read its deadline stops while it reads the gap after it took the turn with an hour left,
// on its own repository's row and on a parent's, gap comparisons that leave a commit out, and a gap
// comparison that does not decode. A results read of the same history within the hour then asks
// GitHub nothing for it and answers the held failure, whose write stamps a refusal where the write
// is read, a lasting failure's or any on a parent's row; and one past the hour reads it again. Its
// controls are a moment on a wait's stamp, a wait taken as held, a late turn's stop taken as held,
// no hold, and a held lasting failure written as unanswered.
func TestAFailedReadAtGitHubsCapIsHeldForTheSettleHourUnlessItWaitedForItsTurn(t *testing.T) {
	t.Parallel()
	short := (&pastCapBusyError{reason: fmt.Sprintf("less than %s of the read's GitHub deadline is left", pastCapLeastLeft)}).Error()
	const stopped = "stopped at its deadline"
	for _, row := range []struct {
		name    string
		number  int
		parent  bool
		write   string
		held    bool
		lasting bool
		cause   string
	}{
		{name: "a short results read of its own repository's row", number: 6163, write: "short", cause: short},
		{name: "a short results read of a parent's row", number: 6164, parent: true, write: "short", cause: short},
		{name: "a results read of a parent's row stopped while it waits for its turn", number: 6166, parent: true, write: "stopped waiting", cause: stopped},
		{name: "a reconcile pass after a short results read", number: 6165, write: "reconcile", cause: errPastCapNeedsResultsRead.Error()},
		{name: "a results read with 20 s left at its turn, stopped while it reads the gap", number: 6171, write: "stopped reading late", cause: stopped},
		{name: "a results read stopped while it reads the gap", number: 6168, write: "stopped reading", held: true, cause: stopped},
		{name: "a results read of a parent's row stopped while it reads the gap", number: 6172, parent: true, write: "stopped reading", held: true, cause: stopped},
		{name: "a results read whose gap comparisons leave a commit out", number: 6169, write: "short gap", held: true, lasting: true,
			cause: "the comparisons past GitHub's commit cap read"},
		{name: "a results read of a parent's row whose gap comparison does not decode", number: 6167, parent: true, write: "undecodable", held: true, lasting: true,
			cause: githubapp.ErrCommitPageUndecodable.Error()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			g := cappedGraph("acme/gadgets", row.number, 10_844, 10, issues.own)
			asked := make(chan struct{}, 1)
			var pages atomic.Int32
			g.headPage = func(page int) {
				pages.Add(1)
				if page == 1 {
					select {
					case asked <- struct{}{}:
					default:
					}
				}
			}
			fake := newFakeGitHub(t)
			serveGraphHistory(t, fake, g)
			client, broker := fake.newTestClient(), events.NewBroker()
			memo := newCommitHistories(1<<30, 1<<30)
			attributor := NewAttributor().WithCommitHistories(memo)
			at := time.Now()
			refresh := func(ctx context.Context) error {
				return attributor.RefreshPullRequestHead(ctx, pool, client, broker, &CommitMessageReads{Writer: true}, g.repo, row.number, time.Now())
			}
			// onTheDeadline is ctx on a history deadline stop, read at after the first read's
			// moment.
			onTheDeadline := func(ctx, stop context.Context, after time.Duration) context.Context {
				return WithHistoryDeadline(ctx, stop, at.Add(after), nil)
			}
			anHour, endAnHour := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
			defer endAnHour()
			if row.parent {
				if err := refresh(ctx); err != nil {
					t.Fatalf("the first read of #%d: %v", row.number, err)
				}
				if _, err := pool.Exec(ctx, `update pull_request_heads set read_via = $1 where repo = $1 and number = $2`, g.repo, row.number); err != nil {
					t.Fatalf("store #%d as read through %s: %v", row.number, g.repo, err)
				}
				<-asked
			}
			shortRead := func() {
				t.Helper()
				soon, end := context.WithTimeout(context.WithoutCancel(ctx), pastCapLeastLeft-time.Second)
				defer end()
				if err := refresh(onTheDeadline(ctx, soon, 0)); err != nil {
					t.Fatalf("the short read of #%d: %v", row.number, err)
				}
			}
			// stoppedRead runs a results read on a deadline of span and stops it through the
			// deadline's stop once reached has told and, where waits, once the read has not ended for
			// a while after it.
			stoppedRead := func(what string, reached <-chan struct{}, waits bool, span time.Duration) {
				t.Helper()
				stop, end := context.WithTimeout(context.WithoutCancel(ctx), span)
				defer end()
				read := make(chan error, 1)
				go func() { read <- refresh(onTheDeadline(ctx, stop, 0)) }()
				testwait.Receive(t, what, reached)
				if waits {
					testwait.Quiet(t, "the read while another holds the process's read", read, 300*time.Millisecond,
						"no state shows a read waiting for the process's read, and one that does not wait ends at once")
				}
				end()
				if err := testwait.Receive(t, "the read to end at its deadline's stop", read); err != nil {
					t.Fatalf("the stopped read of #%d: %v", row.number, err)
				}
			}
			switch row.write {
			case "short":
				shortRead()
			case "reconcile":
				shortRead()
				if err := NewReconcile(pool, client, broker, NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
					t.Fatalf("the reconcile pass: %v", err)
				}
			case "stopped waiting":
				release, err := memo.takePastCap(onTheDeadline(ctx, anHour, 0))
				if err != nil {
					t.Fatalf("hold the process's read: %v", err)
				}
				stoppedRead("the read to ask its comparison's page 1", asked, true, time.Hour)
				release()
			case "stopped reading":
				stoppedRead("the read to ask for its gap", holdTheGap(g), false, time.Hour)
				g.hold = nil
			case "stopped reading late":
				stoppedRead("the read to ask for its gap", holdTheGap(g), false, 20*time.Second)
				g.hold = nil
			case "short gap":
				g.drop = g.past(g.head, g.heldByBase)[3].sha
				if err := refresh(onTheDeadline(ctx, anHour, 0)); err != nil {
					t.Fatalf("the read of #%d: %v", row.number, err)
				}
			case "undecodable":
				g.hold = func(w http.ResponseWriter, _ *http.Request) bool {
					_, _ = w.Write([]byte("not a comparison"))
					return true
				}
				if err := refresh(onTheDeadline(ctx, anHour, 0)); err != nil {
					t.Fatalf("the read of #%d: %v", row.number, err)
				}
			default:
				t.Fatalf("no write is named %q", row.write)
			}
			state := func() (refused, complete bool, at *time.Time, cause string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select `+headRefused("h")+`, h.attribution_complete, h.attribution_incomplete_at, coalesce(h.attribution_incomplete_cause, '')
					from pull_request_heads h where h.repo = $1 and h.number = $2`, g.repo, row.number).Scan(&refused, &complete, &at, &cause); err != nil {
					t.Fatalf("read the head of #%d: %v", row.number, err)
				}
				return refused, complete, at, cause
			}
			wantRefused := row.held && (row.lasting || row.parent)
			if refused, complete, stamped, cause := state(); complete || refused != wantRefused || (stamped != nil) != row.held || !strings.Contains(cause, row.cause) {
				t.Fatalf("after the write the head of #%d is refused = %t, complete = %t, stamped at %v for %q; want refused = %t, incomplete, stamped at a moment = %t, for %q",
					row.number, refused, complete, stamped, cause, wantRefused, row.held, row.cause)
			}
			// within reads the history again after the first read's moment, on a deadline of an
			// hour, and answers how many pages of the head's comparison it asked.
			within := func(after time.Duration) int32 {
				t.Helper()
				before := pages.Load()
				if err := refresh(onTheDeadline(ctx, anHour, after)); err != nil {
					t.Fatalf("the read of #%d %s later: %v", row.number, after, err)
				}
				return pages.Load() - before
			}
			const holding = "the process holds an earlier read's failure"
			if asked1 := within(time.Minute); row.held != (asked1 == 0) {
				t.Fatalf("a read a minute later asked %d pages of the head's comparison; want it held = %t", asked1, row.held)
			}
			if !row.held {
				return
			}
			if refused, _, _, cause := state(); refused != wantRefused || !strings.Contains(cause, holding) {
				t.Fatalf("after the held read the head of #%d is refused = %t for %q; want refused = %t, for the held failure", row.number, refused, cause, wantRefused)
			}
			if asked2 := within(CommitPullSettledFor + time.Minute); asked2 == 0 {
				t.Fatalf("a read past the settle hour asked no page of the head's comparison, want it to read the history again")
			}
		})
	}
}

// holdTheGap makes g hold each comparison of an edge until its request ends, and answers a channel
// closed once the first is asked.
func holdTheGap(g *graphHistory) <-chan struct{} {
	var once sync.Once
	gapAsked := make(chan struct{})
	g.hold = func(_ http.ResponseWriter, r *http.Request) bool {
		once.Do(func() { close(gapAsked) })
		<-r.Context().Done()
		return true
	}
	return gapAsked
}

// TestAReadAtGitHubsCapWhoseCallerLeavesHoldsNothing: a results read of a history past GitHub's cap
// whose caller leaves while it reads the gap fails, and its failure says nothing of the history,
// so the process holds none (CommitHistories.holdPastCap): the next results read reads the history
// whole. Its control is a caller's leaving taken as a failure the process holds.
func TestAReadAtGitHubsCapWhoseCallerLeavesHoldsNothing(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	g := cappedGraph("acme/widgets", 45, 10_844, 10, "ACME-1")
	gapAsked := holdTheGap(g)
	serveGraphHistory(t, fake, g)
	memo := newCommitHistories(1<<30, 1<<30)
	calling, leave := context.WithCancel(t.Context())
	defer leave()
	first := make(chan error, 1)
	go func() {
		_, _, err := readGraph(calling, t, fake, g, memo)
		first <- err
	}()
	testwait.Receive(t, "the read to ask for its gap", gapAsked)
	leave()
	if err := testwait.Receive(t, "the read whose caller left to end", first); !leftForResultsRead(err) {
		t.Fatalf("the read whose caller left answered %v, want a failure that says nothing of the history", err)
	}
	g.hold = nil
	messages, _, err := readGraph(t.Context(), t, fake, g, memo)
	if err != nil || len(messages) != 10_844 {
		t.Fatalf("the next read answered %d messages and %v, want the history whole", len(messages), err)
	}
}

// TestAReadThatWaitsForTheTurnMeetsTheHoldOfTheReadBeforeIt: read A holds the process's read of a
// history past GitHub's cap while read B, of the same history, waits for it. A's deadline stops it
// while it reads the gap, a failure the process holds (heldAtGitHubsCap). B then takes the turn,
// answers A's held failure and asks GitHub for no comparison of the gap. Its control is a read that
// does not look at the hold once it takes the turn.
func TestAReadThatWaitsForTheTurnMeetsTheHoldOfTheReadBeforeIt(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	g := cappedGraph("acme/widgets", 46, 10_844, 10, "ACME-1")
	var once sync.Once
	var free atomic.Bool
	gapAsked := make(chan struct{})
	g.hold = func(_ http.ResponseWriter, r *http.Request) bool {
		if free.Load() {
			return false
		}
		once.Do(func() { close(gapAsked) })
		<-r.Context().Done()
		return true
	}
	asked := make(chan int, 64)
	g.headPage = func(page int) { asked <- page }
	serveGraphHistory(t, fake, g)
	client := fake.newTestClient()
	token := func() (string, error) { return client.RepositoryToken(context.Background(), "acme", "widgets") }
	memo := newCommitHistories(1<<30, 1<<30)
	read := func(stop context.Context) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, _, err := fetchCommitMessagesWithToken(WithHistoryDeadline(t.Context(), stop, time.Now(), nil), noPageWaits{}, client, token, "acme", "widgets", g.number,
				historyOptions{head: g.head, base: g.base, memo: memo, fills: true})
			done <- err
		}()
		return done
	}
	stopA, endA := context.WithTimeout(context.WithoutCancel(t.Context()), time.Hour)
	defer endA()
	stopB, endB := context.WithTimeout(context.WithoutCancel(t.Context()), time.Hour)
	defer endB()
	a := read(stopA)
	testwait.Receive(t, "read A to ask for its gap", gapAsked)
	for drained := false; !drained; {
		select {
		case <-asked:
		default:
			drained = true
		}
	}
	b := read(stopB)
	if page := testwait.Receive(t, "read B to ask its comparison's page 1", asked); page != 1 {
		t.Fatalf("read B first asked page %d of the head's comparison, want page 1", page)
	}
	testwait.Quiet(t, "read B while read A holds the process's read", b, 300*time.Millisecond,
		"no state shows a read waiting for the process's read, and one that does not wait ends at once")
	free.Store(true)
	gaps := g.compares.Load()
	endA()
	if err := testwait.Receive(t, "read A to end at its deadline's stop", a); !heldAtGitHubsCap(err) {
		t.Fatalf("read A answered %v, want a failure the process holds", err)
	}
	var held *pastCapHeldError
	if err := testwait.Receive(t, "read B to take the turn and end", b); !errors.As(err, &held) || g.compares.Load() != gaps {
		t.Fatalf("read B answered %v and asked %d gap comparisons after A ended, want A's held failure and none", err, g.compares.Load()-gaps)
	}
}
