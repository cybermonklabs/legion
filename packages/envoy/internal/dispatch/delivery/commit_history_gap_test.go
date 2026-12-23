package delivery

import (
	"container/heap"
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

	"github.com/sjawhar/envoy/githubrate"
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
// past its 10,000-commit cap (cybermonklabs/legion#12291, measured on 2026-12-22, and #12374 on
// 2026-12-23): the pull request and its comparison both count at most 10,000 commits, the
// comparison's ahead_by counts them all, its pages hold the first 10,000 of git's walk from its tip,
// oldest first (past), and the commit list holds the newest 250. It serves the comparison of its merge base with any commit of its graph, and the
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
	// head's comparison list its second commit twice in place of its first; headLastSwapped makes
	// it list its last two commits the other way round, so it does not end at the head; and
	// inPlaceOf, where set, is a commit it lists another commit in place of, of the same parents
	// and date.
	drop            string
	duplicate       bool
	headLastSwapped bool
	inPlaceOf       string
	// hold, where set, sees each comparison of an edge before it is answered, and answers it
	// itself where it says so; queryHold sees each GraphQL query of dates the same way.
	hold, queryHold func(w http.ResponseWriter, r *http.Request) bool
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
	// answered counts each page of a comparison and each commit's date GitHub answered, by
	// "compare <basehead> page <n>" and "date <sha>".
	answeredMu sync.Mutex
	answered   map[string]int
}

// noteAnswered counts one answer of key (answered).
func (g *graphHistory) noteAnswered(key string) {
	g.answeredMu.Lock()
	defer g.answeredMu.Unlock()
	if g.answered == nil {
		g.answered = map[string]int{}
	}
	g.answered[key]++
}

// answers is how many answers g gave in all, and the keys it answered more than once.
func (g *graphHistory) answers() (int, []string) {
	g.answeredMu.Lock()
	defer g.answeredMu.Unlock()
	total, twice := 0, []string{}
	for key, times := range g.answered {
		total += times
		if times > 1 {
			twice = append(twice, key)
		}
	}
	return total, twice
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

// past is the commits tip reaches that held does not, in the order of git's walk from tip
// reversed, so oldest first: the walk takes the newest commit by committer date among those whose
// child it took, tip first, and of equal dates the one it met first. Where every commit is newer
// than its parents that is committer-date order; a commit dated older than its parents, as a
// merge-group commit dated 2000-01-01 is, comes before them in the walk, with whatever it alone
// reaches, so a comparison whose tip it is lists it last.
func (g *graphHistory) past(tip string, held map[string]bool) []*graphCommit {
	queue := &graphWalk{}
	seen := map[string]bool{}
	meet := func(sha string) {
		if c := g.commits[sha]; c != nil && !held[sha] && !seen[sha] {
			seen[sha] = true
			heap.Push(queue, walkEntry{commit: c, met: len(seen)})
		}
	}
	meet(tip)
	var walked []*graphCommit
	for queue.Len() > 0 {
		c := heap.Pop(queue).(walkEntry).commit
		walked = append(walked, c)
		for _, parent := range c.parents {
			meet(parent)
		}
	}
	slices.Reverse(walked)
	return walked
}

// walkEntry is a commit git's walk has met and not yet taken, with the order it met it in.
type walkEntry struct {
	commit *graphCommit
	met    int
}

// graphWalk is the commits a walk has met and not taken, newest by committer date first, and of
// equal dates the first met (container/heap).
type graphWalk []walkEntry

func (w graphWalk) Len() int { return len(w) }
func (w graphWalk) Less(i, j int) bool {
	if c := w[i].commit.at.Compare(w[j].commit.at); c != 0 {
		return c > 0
	}
	return w[i].met < w[j].met
}
func (w graphWalk) Swap(i, j int) { w[i], w[j] = w[j], w[i] }
func (w *graphWalk) Push(x any)   { *w = append(*w, x.(walkEntry)) }
func (w *graphWalk) Pop() any {
	old := *w
	last := old[len(old)-1]
	*w = old[:len(old)-1]
	return last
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
		if tip == g.head && (g.headLastSwapped || g.inPlaceOf != "") {
			window = slices.Clone(window)
			if g.headLastSwapped {
				window[len(window)-1], window[len(window)-2] = window[len(window)-2], window[len(window)-1]
			}
			for i, c := range window {
				if c.sha == g.inPlaceOf {
					stranger := *c
					stranger.sha = fmt.Sprintf("%040x", 0x57a)
					window[i] = &stranger
				}
			}
		}
		answer["total_commits"] = len(window)
		page := requestedPage(r)
		lo := min((page-1)*comparePageSize, len(window))
		hi := min(lo+comparePageSize, len(window))
		answer["commits"] = graphCommitsJSON(window[lo:hi])
		mustEncode(t, w, answer)
		g.noteAnswered(fmt.Sprintf("compare %s page %d", r.PathValue("basehead"), page))
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/commits/{sha}/pulls", g.repo), func(w http.ResponseWriter, r *http.Request) {
		pull := g.pullJSON()
		delete(pull, "commits")
		mustEncode(t, w, []any{pull})
	})
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		g.queries.Add(1)
		if g.queryHold != nil && g.queryHold(w, r) {
			return
		}
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the GraphQL query: %v", err)
		}
		repository := map[string]any{}
		var dated []string
		for name, value := range body.Variables {
			sha, asked := value.(string)
			if !asked || !strings.HasPrefix(name, "s") {
				continue
			}
			alias := "c" + strings.TrimPrefix(name, "s")
			if commit := g.commits[sha]; commit != nil {
				repository[alias] = map[string]any{"oid": commit.sha, "committedDate": commit.at.Format(time.RFC3339)}
				dated = append(dated, sha)
			} else {
				repository[alias] = nil
			}
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": repository}})
		for _, sha := range dated {
			g.noteAnswered("date " + sha)
		}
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

// readGraph reads g's history whole as a writer's results read through
// fetchCommitMessagesWithToken, on ctx carrying a history deadline and the test's loads
// (onAHistoryDeadline).
func readGraph(ctx context.Context, t *testing.T, fake *fakeGitHub, g *graphHistory, memo *CommitHistories) ([]string, int, error) {
	t.Helper()
	return readGraphAs(onAHistoryDeadline(t, ctx), fake, g, memo, true)
}

// readGraphAs reads g's history through fetchCommitMessagesWithToken on ctx, as a writer's read
// where fills is set (historyOptions.fills) and as a read-only caller's otherwise.
func readGraphAs(ctx context.Context, fake *fakeGitHub, g *graphHistory, memo *CommitHistories, fills bool) ([]string, int, error) {
	return readGraphWaiting(ctx, noPageWaits{}, fake, g, memo, fills)
}

// readGraphWaiting is readGraphAs whose pages wait between their tries on waits.
func readGraphWaiting(ctx context.Context, waits pageClock, fake *fakeGitHub, g *graphHistory, memo *CommitHistories, fills bool) ([]string, int, error) {
	client := fake.newTestClient()
	owner, repo, _ := strings.Cut(g.repo, "/")
	token := func() (string, error) { return client.RepositoryToken(context.Background(), owner, repo) }
	return fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, g.number,
		historyOptions{head: g.head, base: g.base, memo: memo, fills: fills})
}

// newTestLoads is what a test's server gives the loads of histories at GitHub's cap
// (HistoryLoads): the test's lifetime, a GitHub deadline from each load's turn that deadline arms
// (a minute where it is nil), the real clock, and 32 calls at a time of a pool of 64. It answers
// the loads and a wait for every load they ran to end, which the test's end waits for too.
func newTestLoads(t *testing.T, deadline func(context.Context) (context.Context, context.CancelFunc)) (*HistoryLoads, func()) {
	t.Helper()
	var work sync.WaitGroup
	t.Cleanup(work.Wait)
	if deadline == nil {
		deadline = func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, time.Minute)
		}
	}
	return &HistoryLoads{
		Lifetime: t.Context(),
		Go:       work.Go,
		Deadline: deadline,
		Calls:    make(chan struct{}, 64),
		Width:    32,
	}, work.Wait
}

// onAHistoryDeadline is ctx carrying a results read's history deadline five minutes away with the
// test's loads (WithHistoryDeadline, newTestLoads): the deadline a read joins or starts a load of a
// history at GitHub's cap on.
func onAHistoryDeadline(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	t.Cleanup(cancel)
	loads, _ := newTestLoads(t, nil)
	return WithHistoryDeadline(ctx, stop, loads, nil)
}

// errTestLoadDeadline is the cause loadDeadlines ends a load's GitHub deadline with.
var errTestLoadDeadline = errors.New("the load's GitHub deadline passed")

// loadDeadlines arms each load's GitHub deadline (HistoryLoads.Deadline) so that it ends only once
// end is called.
type loadDeadlines struct {
	mu   sync.Mutex
	ends []context.CancelCauseFunc
}

func (d *loadDeadlines) arm(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ends = append(d.ends, cancel)
	return bounded, func() { cancel(context.Canceled) }
}

// end ends the deadline of every load armed so far.
func (d *loadDeadlines) end() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, end := range d.ends {
		end(errTestLoadDeadline)
	}
}

// TestAHistoryPastGitHubsCapIsReadWholeThroughItsGap: a pull request 10,844 commits past its base,
// which GitHub counts as 10,000 and of which it lists the first 10,000 of its walk, is read whole:
// the 844 commits the comparison left out come from comparisons of the merge base with each edge of
// what was read, dated through GraphQL, each naming an older merge base. A history of exactly
// 10,000 is read through its gap too, whose dates show nothing left out. The history is laid out
// oldest first, as an uncut comparison orders it, so the trailer of its 11th commit is there,
// first. Its control is a read that stops at the window.
func TestAHistoryPastGitHubsCapIsReadWholeThroughItsGap(t *testing.T) {
	t.Parallel()
	for _, n := range []int{10_844, githubCommitCap} {
		t.Run(fmt.Sprintf("%d commits", n), func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			g := cappedGraph("acme/widgets", 41, n, 10, "ACME-1")
			serveGraphHistory(t, fake, g)
			messages, _, err := readGraph(t.Context(), t, fake, g, nil)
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
			answered, _ := g.answers()
			t.Logf("the load had %d answers of GitHub's, %d of them gap comparisons' first pages and %d date queries", answered, g.compares.Load(), g.queries.Load())
		})
	}
}

// chain is one chain of merge-group commits chainedGraph adds, as cybermonklabs/legion#12391's
// history holds them: depth commits of one parent each, all dated 2000-01-01, whose tip is a second
// parent of the branch's commit at child and whose last commit's parent is the branch's commit at
// below, beside main's commit at mainBelow where that is not -1.
type chain struct {
	child, below, depth, mainBelow int
}

// chainedGraph is cappedGraph's history of 10,844 commits with chains added. GitHub's walk from the
// head takes a chain last, so the head's comparison leaves it out, and from the chain's tip first,
// so a comparison of the tip lists the chain on its last page. It answers each chain's commits, its
// tip last.
func chainedGraph(repo string, number int, chains []chain) (*graphHistory, [][]string) {
	g := cappedGraph(repo, number, 10_844, 10, "ACME-1")
	sha := func(kind, i int) string { return fmt.Sprintf("%02x%06x%032x", kind, number, i) }
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	made := make([][]string, len(chains))
	for c, ch := range chains {
		parents := []string{sha(2, ch.below)}
		if ch.mainBelow >= 0 {
			parents = append([]string{sha(1, ch.mainBelow)}, parents...)
		}
		for j := range ch.depth {
			commit := &graphCommit{sha: sha(3+c, j), parents: parents, at: epoch, message: fmt.Sprintf("merge group: #%d at %s", 9000+100*c+j, parents[len(parents)-1])}
			g.commits[commit.sha] = commit
			made[c] = append(made[c], commit.sha)
			parents = []string{commit.sha}
		}
		child := g.commits[sha(2, ch.child)]
		child.parents = append(child.parents, parents[0])
	}
	return g, made
}

// TestAHistoryWhoseChainsGitHubDatesBeforeItsBranchIsReadFromItsComparisonsEnds: a history past
// GitHub's cap that holds chains of merge-group commits dated 2000-01-01, which the head's
// comparison leaves out, is read whole. A gap comparison of a chain's tip lists almost the whole
// branch again, counting more commits than are unread, and one past 10,000 is at the cap, so the
// read takes only its first and last pages, the last of them by the comparison's own count
// (total_commits) and not by its ahead_by; the last page holds the chain. A chain longer than a page
// is read over a further round, and an edge M's history holds, as a chain's main parent is, lists
// nothing. Its controls are the read that takes every comparison whole, which passes
// maxHistoryListed, the read that takes only a comparison at the cap by its ends, which does too,
// and a last page from ahead_by, which ends short of the tip.
func TestAHistoryWhoseChainsGitHubDatesBeforeItsBranchIsReadFromItsComparisonsEnds(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	g, chains := chainedGraph("acme/widgets", 52, []chain{
		{child: 10_000, below: 9_584, depth: 13, mainBelow: -1},
		{child: 10_200, below: 9_583, depth: 12, mainBelow: -1},
		{child: 10_400, below: 9_582, depth: 12, mainBelow: -1},
		{child: 10_600, below: 9_581, depth: 13, mainBelow: -1},
		{child: 10_700, below: 9_999, depth: 3, mainBelow: 5},
		{child: 10_800, below: 9_000, depth: 260, mainBelow: -1},
	})
	serveGraphHistory(t, fake, g)
	messages, _, err := readGraph(t.Context(), t, fake, g, nil)
	if err != nil {
		t.Fatalf("the read answered %v, want the whole history", err)
	}
	history, _, _ := g.fixed()
	want := make([]string, len(history))
	for i, commit := range history {
		want[i] = commit.message
	}
	if !slices.Equal(slices.Sorted(slices.Values(messages)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("the read answered %d messages, want the %d of the whole history", len(messages), len(want))
	}
	asked := func(tip string) (pages []int) {
		for page := 1; page <= 41; page++ {
			if g.answered[fmt.Sprintf("compare %s...%s page %d", g.mergeBase, tip, page)] > 0 {
				pages = append(pages, page)
			}
		}
		return pages
	}
	if pages := asked(chains[4][len(chains[4])-1]); !slices.Equal(pages, []int{1, 40}) {
		t.Errorf("the read asked pages %v of the comparison of the chain at the cap, want 1 and 40", pages)
	}
	for c := range 4 {
		if pages := asked(chains[c][len(chains[c])-1]); !slices.Equal(pages, []int{1, 39}) {
			t.Errorf("the read asked pages %v of the comparison of chain %d, want 1 and 39", pages, c)
		}
	}
	if pages := asked(fmt.Sprintf("%02x%06x%032x", 1, 52, 5)); !slices.Equal(pages, []int{1}) {
		t.Errorf("the read asked pages %v of the comparison of main's commit a chain merges, want 1", pages)
	}
	if got := g.queries.Load(); got > maxGapDateQueries {
		t.Errorf("the read asked %d GraphQL queries of dates, want at most %d", got, maxGapDateQueries)
	}
	answered, _ := g.answers()
	t.Logf("the load had %d answers of GitHub's, %d of them gap comparisons' first pages and %d date queries", answered, g.compares.Load(), g.queries.Load())
}

// TestAHistoryPastGitHubsCapThatCannotBeShownWholeIsRefused: a history past the cap stays refused,
// for good, wherever its load cannot show by count that it read every commit GitHub counts: on its
// comparison's page 1, a comparison at the cap that names no ahead_by and a count past
// maxHistoryCommits; and in its read of the gap, whose counts the same head's comparisons give
// again: a comparison that lists a commit twice, which would otherwise read whole with one message
// twice; a gap comparison that leaves a commit out, so the count falls short; a criss-cross
// history, whose base holds commits its merge base does not, so a gap comparison lists them and
// the count is reached with commits still unread (the row a read that stops once it reaches the
// count would prove); and a criss-cross history of exactly the cap, whose comparison lists commits
// the base holds in place of its oldest, so that total_commits and ahead_by agree on a cut list
// (the row a read that takes such a comparison whole would prove). A head's comparison at the cap
// whose last commit is not the head, or that lists another commit in place of one the pull
// request's commit list holds, is refused as incomplete although its gap adds up to its count, as
// it is below the cap.
func TestAHistoryPastGitHubsCapThatCannotBeShownWholeIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		n     int
		shape func(g *graphHistory)
		gap   bool
		// incomplete is a history this read refuses as incomplete, and not for good, since the
		// pull request is open.
		incomplete bool
	}{
		{name: "a comparison at the cap that names no ahead_by", n: 10_844, shape: func(g *graphHistory) { g.noAhead = true }},
		{name: "a comparison at the cap whose last commit is not the head", n: 10_844, shape: func(g *graphHistory) { g.headLastSwapped = true }, incomplete: true},
		{name: "a comparison at the cap that lacks a listed commit", n: 10_844, shape: func(g *graphHistory) {
			past := g.past(g.head, g.heldByBase)
			g.inPlaceOf = past[len(past)-2].sha
		}, incomplete: true},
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
			if row.incomplete {
				if !errors.Is(err, errCommitListIncomplete) {
					t.Fatalf("the read answered %v, want an incomplete history", err)
				}
				return
			}
			if !historyRefusedForGood(err) {
				t.Fatalf("the read answered %v, want it refused for good", err)
			}
			if row.gap && !errors.Is(err, errCommitListIncomplete) {
				t.Fatalf("the read answered %v, want an incomplete history", err)
			}
		})
	}
}

// holdGapUntil makes g hold each comparison of an edge until free closes, when it answers it, or
// until its request ends, and answers a channel closed once the first is asked.
func holdGapUntil(g *graphHistory, free <-chan struct{}) <-chan struct{} {
	var once sync.Once
	gapAsked := make(chan struct{})
	g.hold = func(_ http.ResponseWriter, r *http.Request) bool {
		once.Do(func() { close(gapAsked) })
		select {
		case <-free:
			return false
		case <-r.Context().Done():
			return true
		}
	}
	return gapAsked
}

// loadsOf is how many loads memo runs or holds waiting for their turn.
func loadsOf(memo *CommitHistories) int {
	memo.mu.Lock()
	defer memo.mu.Unlock()
	return len(memo.loads)
}

// TestTheProcessLoadsOneHistoryAtGitHubsCapAtATime: a process runs one load of a history at the
// cap at a time across histories, first in first out (CommitHistories.takeTurn). While a load of
// one history reads its gap, a load of another, which a second writer's read started, asks GitHub
// nothing of its comparison; once the first ends, it reads its own history, and both readers get
// their histories whole. A load that waits for its turn while a push replaces its head, a load of
// the new head starting, is skipped at its turn: it asks GitHub nothing, its reader is answered
// that the history was not read, and the new head's load reads that history. Its controls are no
// shared turn and no replacing.
func TestTheProcessLoadsOneHistoryAtGitHubsCapAtATime(t *testing.T) {
	t.Parallel()
	type answer struct {
		messages []string
		err      error
	}
	read := func(t *testing.T, fake *fakeGitHub, g *graphHistory, memo *CommitHistories) <-chan answer {
		t.Helper()
		done := make(chan answer, 1)
		reading := onAHistoryDeadline(t, t.Context())
		go func() {
			messages, _, err := readGraphAs(reading, fake, g, memo, true)
			done <- answer{messages, err}
		}()
		return done
	}
	// headAsked makes g tell asked of each page of its head's comparison asked for.
	headAsked := func(g *graphHistory) <-chan int {
		asked := make(chan int, 64)
		g.headPage = func(page int) {
			select {
			case asked <- page:
			default:
			}
		}
		return asked
	}
	t.Run("two histories at once", func(t *testing.T) {
		t.Parallel()
		fake, other := newFakeGitHub(t), newFakeGitHub(t)
		first := cappedGraph("acme/widgets", 43, 10_844, 10, "ACME-1")
		second := cappedGraph("acme/widgets", 44, 10_844, 10, "ACME-2")
		free := make(chan struct{})
		gapAsked := holdGapUntil(first, free)
		serveGraphHistory(t, fake, first)
		serveGraphHistory(t, other, second)
		memo := newCommitHistories(1<<30, 1<<30)
		firstRead := read(t, fake, first, memo)
		testwait.Receive(t, "the first load to ask for its gap", gapAsked)
		secondAsked := headAsked(second)
		secondRead := read(t, other, second, memo)
		testwait.Eventually(t, "the second read to start its load", func() bool { return loadsOf(memo) == 2 })
		testwait.Quiet(t, "the second load's comparison while the first reads its gap", secondAsked, 300*time.Millisecond,
			"no state shows a load waiting for its turn, and one that does not wait asks its page 1 at once")
		close(free)
		for _, got := range []answer{testwait.Receive(t, "the first read to end", firstRead), testwait.Receive(t, "the second read to end", secondRead)} {
			if got.err != nil || len(got.messages) != 10_844 {
				t.Fatalf("a read answered %d messages and %v, want its history whole", len(got.messages), got.err)
			}
		}
	})
	t.Run("a load a push replaced", func(t *testing.T) {
		t.Parallel()
		holding, old, pushed := newFakeGitHub(t), newFakeGitHub(t), newFakeGitHub(t)
		first := cappedGraph("acme/widgets", 45, 10_844, 10, "ACME-1")
		before := cappedGraph("acme/widgets", 46, 10_844, 10, "ACME-2")
		after := cappedGraph("acme/widgets", 46, 10_845, 10, "ACME-2")
		free := make(chan struct{})
		gapAsked := holdGapUntil(first, free)
		serveGraphHistory(t, holding, first)
		serveGraphHistory(t, old, before)
		serveGraphHistory(t, pushed, after)
		memo := newCommitHistories(1<<30, 1<<30)
		firstRead := read(t, holding, first, memo)
		testwait.Receive(t, "the first load to ask for its gap", gapAsked)
		beforeAsked := headAsked(before)
		beforeRead := read(t, old, before, memo)
		testwait.Eventually(t, "the old head's read to start its load", func() bool { return loadsOf(memo) == 2 })
		testwait.Quiet(t, "the old head's load while the first reads its gap", beforeAsked, 300*time.Millisecond,
			"no state shows a load waiting for its turn, and one that does not wait asks its page 1 at once")
		afterRead := read(t, pushed, after, memo)
		testwait.Eventually(t, "the new head's read to start its load", func() bool { return loadsOf(memo) == 3 })
		close(free)
		if got := testwait.Receive(t, "the first read to end", firstRead); got.err != nil {
			t.Fatalf("the first read answered %v, want its history whole", got.err)
		}
		got := testwait.Receive(t, "the old head's read to end", beforeRead)
		var load *historyLoadError
		if !errors.As(got.err, &load) || load.reason != loadReplaced || !HistoryNotReadYet(got.err) {
			t.Fatalf("the old head's read answered %v, want its load skipped as replaced", got.err)
		}
		if answered, _ := before.answers(); answered != 0 {
			t.Fatalf("the old head's load had %d answers of GitHub's, want none", answered)
		}
		if got := testwait.Receive(t, "the new head's read to end", afterRead); got.err != nil || len(got.messages) != 10_845 {
			t.Fatalf("the new head's read answered %d messages and %v, want its history whole", len(got.messages), got.err)
		}
	})
}

// TestAResultsReadCreditsAHistoryPastGitHubsCapFromItsOldestCommits: the planted row. A writer's
// results read of a commit's pull requests, on its history deadline, credits a pull request 10,844
// commits past its base from its one Dispatch trailer, which sits among the 844 commits GitHub's
// comparison leaves out, through the process's load of its history. Its control is the read that
// refuses a history at the cap, which credits nobody. An intake's head write of the same pull
// request, on no results read's deadline, starts no load and leaves the history for a results read:
// the row is incomplete and credits nobody.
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
		pulls, err := NewAttributor().ReadCommitPulls(onAHistoryDeadline(t, withCallSlots(ctx, 8)), pool, fake.newTestClient(), &CommitMessageReads{Writer: true}, HeadAnswers{}, g.repo, listed[len(listed)-150].sha, time.Now())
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
	fake := newFakeGitHub(t)
	serveGraphHistory(t, fake, g)
	tuning := tuningFor(t)
	tuning.clock = fakeIntakeClock()
	intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": g.repo}, "pull_request": g.pullJSON()})
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
		t.Fatalf("handle the envelope: %v", err)
	}
	var asked atomic.Int32
	reconcileClient := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		fake.mux.ServeHTTP(w, r)
	}})
	reconcile := NewReconcile(pool, reconcileClient, events.NewBroker(), NewAttributor())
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
	first := asked.Load()
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the second reconcile pass: %v", err)
	}
	if second := asked.Load() - first; second != 0 || g.compares.Load() != 0 {
		t.Fatalf("the second pass asked GitHub %d requests, after %d gap comparisons in all; want none", second, g.compares.Load())
	}
}

// TestALoadAtGitHubsCapIsHeldForTheSettleHourOnlyForAFailureOtherThanItsEnd: a writer's results
// read of a history past GitHub's cap starts the process's load of it, and the process holds the
// load's failure for CommitPullSettledFor unless the load ended for want of time or with its
// server. A load its own GitHub deadline ends while it reads the gap, on its own repository's row
// and on a parent's (read_via), and a load its server stops, hold nothing: the write stamps the row
// with the read and its cause but no moment, so the results path never reads it as a refusal
// (headRefused), and the next results read loads the history again. So does a read on no history
// deadline, as the reconcile's pass over stale heads reads, which starts no load. Any other failure
// is held: a gap comparison GitHub fails, gap comparisons that leave a commit out, even the one
// whose edge it is, so that comparison's ends do not end at its edge, and, on a parent's row, a gap
// comparison that does not decode. A results read of the same history within the hour asks GitHub
// nothing for it and answers the held failure, whose write stamps a refusal where the write is
// read, a lasting failure's or any on a parent's row; one past the hour reads it again. Its
// controls are a moment on a stamp of a history not read, a load's end taken as held, no hold, and
// a held lasting failure written as unanswered.
func TestALoadAtGitHubsCapIsHeldForTheSettleHourOnlyForAFailureOtherThanItsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		number        int
		parent        bool
		write         string
		held, lasting bool
		cause         string
	}{
		{name: "a load its deadline ends while it reads the gap", number: 6168, write: "ran out", cause: loadRanOut},
		{name: "a load of a parent's row its deadline ends while it reads the gap", number: 6172, parent: true, write: "ran out", cause: loadRanOut},
		{name: "a load its server stops while it reads the gap", number: 6171, write: "server stops", cause: loadStopped},
		{name: "a read on no history deadline", number: 6165, write: "no deadline", cause: errPastCapNeedsResultsRead.Error()},
		{name: "a load whose gap comparison GitHub fails", number: 6170, write: "github fails", held: true, cause: "500"},
		{name: "a load whose gap comparisons leave a commit out", number: 6169, write: "short gap", held: true, lasting: true,
			cause: githubapp.ErrEndsNotAtHead.Error()},
		{name: "a load of a parent's row whose gap comparison does not decode", number: 6167, parent: true, write: "undecodable", held: true, lasting: true,
			cause: githubapp.ErrCommitPageUndecodable.Error()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			g := cappedGraph("acme/gadgets", row.number, 10_844, 10, issues.own)
			var pages atomic.Int32
			g.headPage = func(int) { pages.Add(1) }
			fake := newFakeGitHub(t)
			serveGraphHistory(t, fake, g)
			client, broker := fake.newTestClient(), events.NewBroker()
			memo := newCommitHistories(1<<30, 1<<30)
			attributor := NewAttributor().WithCommitHistories(memo)
			var clockMu sync.Mutex
			now := time.Now()
			readAt := func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return now
			}
			deadlines := &loadDeadlines{}
			serving, stopServing := context.WithCancel(ctx)
			defer stopServing()
			loads, _ := newTestLoads(t, deadlines.arm)
			loads.Lifetime, loads.Now = serving, readAt
			anHour, endAnHour := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
			defer endAnHour()
			refresh := func(ctx context.Context) error {
				return attributor.RefreshPullRequestHead(ctx, pool, client, broker, &CommitMessageReads{Writer: true}, g.repo, row.number, time.Now())
			}
			resultsRead := func() error { return refresh(WithHistoryDeadline(ctx, anHour, loads, nil)) }
			if row.parent {
				if err := refresh(ctx); err != nil {
					t.Fatalf("the first read of #%d: %v", row.number, err)
				}
				if _, err := pool.Exec(ctx, `update pull_request_heads set read_via = $1 where repo = $1 and number = $2`, g.repo, row.number); err != nil {
					t.Fatalf("store #%d as read through %s: %v", row.number, g.repo, err)
				}
			}
			// endedRead runs a results read and ends its load through end once the load asks for its
			// gap.
			endedRead := func(end func()) {
				t.Helper()
				free := make(chan struct{})
				gapAsked := holdGapUntil(g, free)
				read := make(chan error, 1)
				go func() { read <- resultsRead() }()
				testwait.Receive(t, "the load to ask for its gap", gapAsked)
				end()
				if err := testwait.Receive(t, "the read to end once its load ended", read); err != nil {
					t.Fatalf("the read of #%d: %v", row.number, err)
				}
				g.hold = nil
			}
			switch row.write {
			case "ran out":
				endedRead(deadlines.end)
			case "server stops":
				endedRead(stopServing)
				loads, _ = newTestLoads(t, nil)
				loads.Now = readAt
			case "no deadline":
				if err := refresh(ctx); err != nil {
					t.Fatalf("the read of #%d: %v", row.number, err)
				}
			case "github fails":
				g.hold = func(w http.ResponseWriter, _ *http.Request) bool {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"Server Error"}`))
					return true
				}
				if err := resultsRead(); err != nil {
					t.Fatalf("the read of #%d: %v", row.number, err)
				}
			case "short gap":
				g.drop = g.past(g.head, g.heldByBase)[3].sha
				if err := resultsRead(); err != nil {
					t.Fatalf("the read of #%d: %v", row.number, err)
				}
			case "undecodable":
				g.hold = func(w http.ResponseWriter, _ *http.Request) bool {
					_, _ = w.Write([]byte("not a comparison"))
					return true
				}
				if err := resultsRead(); err != nil {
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
			// within reads the history again after the first read, as a writer's results read, and
			// answers how many answers of the comparison GitHub gave it: pages of the head's and of
			// the gap's comparisons, and queries of dates.
			within := func(after time.Duration) int32 {
				t.Helper()
				clockMu.Lock()
				now = now.Add(after)
				clockMu.Unlock()
				before := pages.Load() + g.compares.Load() + g.queries.Load()
				if err := resultsRead(); err != nil {
					t.Fatalf("the read of #%d %s later: %v", row.number, after, err)
				}
				return pages.Load() + g.compares.Load() + g.queries.Load() - before
			}
			const holding = "the process holds its load's failure"
			if asked := within(time.Minute); row.held != (asked == 0) {
				t.Fatalf("a read a minute later asked GitHub %d times of the history; want it held = %t", asked, row.held)
			}
			if !row.held {
				return
			}
			if refused, _, _, cause := state(); refused != wantRefused || !strings.Contains(cause, holding) {
				t.Fatalf("after the held read the head of #%d is refused = %t for %q; want refused = %t, for the held failure", row.number, refused, cause, wantRefused)
			}
			if asked := within(CommitPullSettledFor); asked == 0 {
				t.Fatalf("a read past the settle hour asked GitHub nothing of the history, want it to load it again")
			}
		})
	}
}

// TestALoadOfAParentsPullRequestAtGitHubsCapMintsForTheForkItIsReadThrough: a parent's pull
// request, which Dispatch reads through the fork its row names (read_via) since the App is
// installed on that fork and not on the parent, is loaded past GitHub's cap with tokens of that
// fork, as its reader's own reads are made. The load reads its history whole, and the row is
// written complete. Its control is a load that mints its tokens for the parent, which the App
// cannot read: the load's failure is held, and the row stays incomplete.
func TestALoadOfAParentsPullRequestAtGitHubsCapMintsForTheForkItIsReadThrough(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number, fork = 6173, "fork/gadgets"
	g := cappedGraph("acme/gadgets", number, 10_844, 10, issues.own)
	fake := newFakeGitHub(t)
	serveGraphHistory(t, fake, g)
	memo := newCommitHistories(1<<30, 1<<30)
	attributor := NewAttributor().WithCommitHistories(memo)
	broker := events.NewBroker()
	refresh := func(ctx context.Context, client *githubapp.Client) error {
		return attributor.RefreshPullRequestHead(ctx, pool, client, broker, &CommitMessageReads{Writer: true}, g.repo, number, time.Now())
	}
	if err := refresh(ctx, fake.newTestClient()); err != nil {
		t.Fatalf("the first read of #%d: %v", number, err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set read_via = $1 where repo = $2 and number = $3`, fork, g.repo, number); err != nil {
		t.Fatalf("store #%d as read through %s: %v", number, fork, err)
	}
	// A client of its own looks the parent's installation up again, which GitHub no longer answers.
	fake.answerInstallation(g.repo, http.StatusNotFound)
	loads, loaded := newTestLoads(t, nil)
	anHour, endAnHour := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
	defer endAnHour()
	if err := refresh(WithHistoryDeadline(ctx, anHour, loads, nil), fake.newTestClient()); err != nil {
		t.Fatalf("the results read of #%d: %v", number, err)
	}
	loaded()
	var complete bool
	var cause string
	if err := pool.QueryRow(ctx, `select attribution_complete, coalesce(attribution_incomplete_cause, '') from pull_request_heads where repo = $1 and number = $2`,
		g.repo, number).Scan(&complete, &cause); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	if !complete || cause != "" {
		t.Fatalf("the head of #%d is complete = %t, for %q; want it complete from the history the load read through %s", number, complete, cause, fork)
	}
	if messages, held := memo.at(g.repo, g.base, g.head); !held || len(messages) != 10_844 {
		t.Fatalf("the memo holds %d messages of #%d (held = %t), want its whole history of 10,844", len(messages), number, held)
	}
}

// TestAReadThatLeavesALoadLeavesItReading: a writer's results read that starts the process's load
// of a history past GitHub's cap and leaves before it ends, its caller leaving or its own history
// deadline passing, answers that the history is being read, naming the load and no moment, and
// tells its deadline's report it stopped waiting on that load. The load reads on to its own
// deadline and keeps the history: the next read is answered it whole and asks GitHub nothing.
// Its control is a load run on the context of the read that started it.
func TestAReadThatLeavesALoadLeavesItReading(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deadline bool
	}{
		{name: "a read whose caller leaves"},
		{name: "a read whose history deadline passes", deadline: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			g := cappedGraph("acme/widgets", 47, 10_844, 10, "ACME-1")
			free := make(chan struct{})
			gapAsked := holdGapUntil(g, free)
			serveGraphHistory(t, fake, g)
			memo := newCommitHistories(1<<30, 1<<30)
			loads, loaded := newTestLoads(t, nil)
			calling, leave := context.WithCancel(t.Context())
			defer leave()
			stop, pass := context.WithTimeout(context.WithoutCancel(t.Context()), time.Hour)
			defer pass()
			stops := make(chan HistoryStop, 1)
			first := make(chan error, 1)
			go func() {
				_, _, err := readGraphAs(WithHistoryDeadline(calling, stop, loads, func(stopped HistoryStop) { stops <- stopped }), fake, g, memo, true)
				first <- err
			}()
			testwait.Receive(t, "the load to ask for its gap", gapAsked)
			if row.deadline {
				pass()
			} else {
				leave()
			}
			err := testwait.Receive(t, "the read that left to end", first)
			var load *historyLoadError
			var earlier *EarlierReadError
			if !errors.As(err, &load) || load.reason != loadBeingRead || !errors.As(err, &earlier) || earlier.Read.By == "" || !earlier.Read.At.IsZero() {
				t.Fatalf("the read that left answered %v, want the history being read, naming the load and no moment", err)
			}
			if row.deadline {
				if stopped := testwait.Receive(t, "the read's stop to be reported", stops); stopped.Load != earlier.Read.By {
					t.Fatalf("the read's stop names load %q, want %q", stopped.Load, earlier.Read.By)
				}
			}
			close(free)
			loaded()
			before, _ := g.answers()
			messages, _, err := readGraph(t.Context(), t, fake, g, memo)
			if after, _ := g.answers(); err != nil || len(messages) != 10_844 || after != before {
				t.Fatalf("the next read answered %d messages and %v, after %d answers of GitHub's; want the history whole and none", len(messages), err, after-before)
			}
		})
	}
}

// sleepUntilEnd is a pageClock whose wait between a page's tries lasts until its context ends. It
// tells slept, without waiting, that a wait began.
type sleepUntilEnd struct{ slept chan struct{} }

func (s sleepUntilEnd) Sleep(ctx context.Context, _ time.Duration) error {
	select {
	case s.slept <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

// TestALoadThatEndsLeavesTheNextLoadOnlyWhatItDidNotRead: a load of a history past GitHub's cap
// whose own deadline ends while it reads the gap keeps every page and date GitHub answered it and
// holds nothing, whether the deadline ends a gap comparison's page under way or the wait before the
// retry of its first query of dates, which GitHub answered 502, which is the load's end and not
// GitHub's answer; so does one whose window's pages pass the memo's 16 MiB bound on one history,
// which its progress may hold twice of (progressBound). The next writer's read starts a load
// that asks GitHub only for the rest and reads the history whole, so GitHub answers each page and
// date of it once. Its controls are a load that keeps nothing, a load that holds a failure met
// after its deadline ended, and progress held to the bound on one history.
func TestALoadThatEndsLeavesTheNextLoadOnlyWhatItDidNotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		fails, big bool
	}{
		{name: "a gap comparison under way as the deadline ends"},
		{name: "a query of dates GitHub answers 502, whose retry wait the deadline ends", fails: true},
		{name: "a window whose pages pass 16 MiB", big: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			g := cappedGraph("acme/widgets", 48, 10_844, 10, "ACME-1")
			memo := newCommitHistories(1<<30, 1<<30)
			if row.big {
				for _, commit := range g.commits {
					commit.message += "\n\n" + strings.Repeat("A longer body. ", 140)
				}
				memo = newCommitHistories(1<<30, commitHistoryReadBytes)
			}
			// The first gap comparison's page 1 is the one request under way: its round has no other
			// edge, and none of its other pages is asked before it answers. It is held until the
			// load's deadline ends. Or GitHub answers the first query of dates, which comes before
			// any gap comparison, 502, and the wait before its retry lasts until then.
			var gaps, queries atomic.Int32
			reached := make(chan struct{}, 1)
			var waits pageClock = noPageWaits{}
			if row.fails {
				waits = sleepUntilEnd{slept: reached}
				g.queryHold = func(w http.ResponseWriter, _ *http.Request) bool {
					if queries.Add(1) != 1 {
						return false
					}
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`{"message":"Server Error"}`))
					return true
				}
			}
			g.hold = func(w http.ResponseWriter, r *http.Request) bool {
				if row.fails || requestedPage(r) != 1 || gaps.Add(1) != 1 {
					return false
				}
				reached <- struct{}{}
				<-r.Context().Done()
				return true
			}
			serveGraphHistory(t, fake, g)
			deadlines := &loadDeadlines{}
			loads, _ := newTestLoads(t, deadlines.arm)
			stop, pass := context.WithTimeout(context.WithoutCancel(t.Context()), time.Hour)
			defer pass()
			read := func() ([]string, error) {
				messages, _, err := readGraphWaiting(WithHistoryDeadline(t.Context(), stop, loads, nil), waits, fake, g, memo, true)
				return messages, err
			}
			first := make(chan error, 1)
			go func() {
				_, err := read()
				first <- err
			}()
			testwait.Receive(t, "the load to meet its first gap comparison's page 1 or its first query's retry", reached)
			deadlines.end()
			var load *historyLoadError
			if err := testwait.Receive(t, "the first read to end", first); !errors.As(err, &load) || load.reason != loadRanOut {
				t.Fatalf("the first read answered %v, want its load out of its deadline", err)
			}
			answered, _ := g.answers()
			messages, err := read()
			if err != nil || len(messages) != 10_844 {
				t.Fatalf("the next read answered %d messages and %v, want the history whole", len(messages), err)
			}
			total, twice := g.answers()
			if len(twice) > 0 || total == answered {
				t.Fatalf("GitHub answered %v more than once and the next load %d times; want each page and date answered once, and the next load to ask for the rest", twice, total-answered)
			}
			t.Logf("the first load had %d answers of GitHub's, the next %d", answered, total-answered)
		})
	}
}

// TestARoundsComparisonsChooseAlikeWhateverOrderGitHubAnswersThemIn: the comparisons of one round of
// the gap each choose between a whole read and their ends by the commits unread as the round
// began, so the round reads the same pages whichever of its comparisons GitHub answers first. Here
// the round compares the gap's edge, 844 commits, and a commit dated 2000-01-01 above the gap's 699
// oldest, 700 commits, with 845 unread: each is read whole, whether the first's page 1 is answered
// before the second's or after it. Its control is a read that counts the unread commits down as
// its comparisons answer their pages 1, which takes the later of the two by its ends.
func TestARoundsComparisonsChooseAlikeWhateverOrderGitHubAnswersThemIn(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"the gap's edge", "the commit dated 2000-01-01"} {
		t.Run(first+" first", func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			g, chains := chainedGraph("acme/widgets", 53, []chain{{child: 10_500, below: 698, depth: 1, mainBelow: -1}})
			edge, old := fmt.Sprintf("%02x%06x%032x", 2, 53, 843), chains[0][0]
			// later is held at its page 1 until sooner's page 2 is asked, which is after sooner's
			// page 1 chose its read.
			sooner, later := edge, old
			if first != "the gap's edge" {
				sooner, later = old, edge
			}
			soonerChose := make(chan struct{})
			var once sync.Once
			g.hold = func(_ http.ResponseWriter, r *http.Request) bool {
				_, tip, _ := strings.Cut(r.PathValue("basehead"), "...")
				switch {
				case tip == sooner && requestedPage(r) == 2:
					once.Do(func() { close(soonerChose) })
				case tip == later && requestedPage(r) == 1:
					select {
					case <-soonerChose:
					case <-r.Context().Done():
					}
				}
				return false
			}
			serveGraphHistory(t, fake, g)
			if _, _, err := readGraph(t.Context(), t, fake, g, nil); err != nil {
				t.Fatalf("the read answered %v, want the whole history", err)
			}
			for _, read := range []struct {
				tip   string
				pages int
			}{{edge, 4}, {old, 3}} {
				var asked []int
				for page := 1; page <= read.pages; page++ {
					if g.answered[fmt.Sprintf("compare %s...%s page %d", g.mergeBase, read.tip, page)] > 0 {
						asked = append(asked, page)
					}
				}
				if len(asked) != read.pages {
					t.Errorf("the read asked pages %v of the comparison of %s, want all %d", asked, read.tip, read.pages)
				}
			}
		})
	}
}

// TestALoadMintsItsTokensUnderTheHistoryCallerKind: a load of a history past GitHub's cap, which
// runs on its server's lifetime and no reader's context, counts the installation tokens it mints
// under the caller kind of a history read (historyCaller), as it counts its pages, so no call of
// the read counts under githubrate.Other. Its control is a load that mints on its lifetime alone.
func TestALoadMintsItsTokensUnderTheHistoryCallerKind(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	// A token that lives less than the client's slack before its expiry is minted again for each
	// page, so the load mints its own.
	fake.tokenLifetime = 4 * time.Minute
	g := cappedGraph("acme/widgets", 54, 10_844, 10, "ACME-1")
	serveGraphHistory(t, fake, g)
	counter := githubrate.NewCounter()
	var mu sync.Mutex
	kinds := map[string]int{}
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		kinds[call.Caller]++
	})
	client := fake.newTestClient(githubapp.WithRateCounter(counter))
	reader := githubrate.WithCaller(onAHistoryDeadline(t, t.Context()), "results")
	owner, repo, _ := strings.Cut(g.repo, "/")
	token := func() (string, error) { return client.RepositoryToken(reader, owner, repo) }
	if _, _, err := fetchCommitMessagesWithToken(reader, noPageWaits{}, client, token, owner, repo, g.number,
		historyOptions{head: g.head, base: g.base, memo: newCommitHistories(1<<30, 1<<30), fills: true}); err != nil {
		t.Fatalf("the read answered %v, want the whole history", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if kinds[githubrate.Other] > 0 || kinds[historyCaller] == 0 {
		t.Fatalf("the read's calls counted %v by caller kind, want none under %s and the load's under %s", kinds, githubrate.Other, historyCaller)
	}
}

// TestALoadReadsAtItsOwnWidth: a writer's read with no call slots of its own, as a recorded
// result's read-through runs, which would ask a comparison's pages one at a time, starts a load of
// a history past GitHub's cap that asks its comparison's pages after page 1 at the width its
// server gives loads (HistoryLoads.Width). Its control is a load at its starter's width.
func TestALoadReadsAtItsOwnWidth(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	g := cappedGraph("acme/widgets", 49, 10_844, 10, "ACME-1")
	const width = 4
	arrived, wide := make(chan int, 64), make(chan struct{})
	g.headPage = func(page int) {
		if page < 2 || page > 1+width {
			return
		}
		arrived <- page
		<-wide
	}
	serveGraphHistory(t, fake, g)
	loads, _ := newTestLoads(t, nil)
	loads.Width = width
	stop, pass := context.WithTimeout(context.WithoutCancel(t.Context()), time.Hour)
	defer pass()
	done := make(chan error, 1)
	go func() {
		_, _, err := readGraphAs(WithHistoryDeadline(t.Context(), stop, loads, nil), fake, g, newCommitHistories(1<<30, 1<<30), true)
		done <- err
	}()
	for range width {
		testwait.Receive(t, "a page of the load's first width after page 1", arrived)
	}
	close(wide)
	if err := testwait.Receive(t, "the read to end", done); err != nil {
		t.Fatalf("the read answered %v, want the history whole", err)
	}
}
