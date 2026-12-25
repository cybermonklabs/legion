package githubfake_test

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

var historyStart = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

type historyBuilder struct {
	commits []githubfake.Commit
	shas    map[string]string
}

func newHistoryBuilder() *historyBuilder { return &historyBuilder{shas: map[string]string{}} }

func (b *historyBuilder) add(name string, parents ...string) string {
	sum := sha1.Sum([]byte("history " + name))
	sha := hex.EncodeToString(sum[:])
	told := githubfake.Commit{SHA: sha, Message: "WID-1: " + name, At: historyStart.Add(time.Duration(len(b.commits)) * time.Minute)}
	for _, parent := range parents {
		told.Parents = append(told.Parents, b.shas[parent])
	}
	b.commits = append(b.commits, told)
	b.shas[name] = sha
	return sha
}

func (b *historyBuilder) commit(sha string) githubfake.Commit {
	at := slices.IndexFunc(b.commits, func(c githubfake.Commit) bool { return c.SHA == sha })
	return b.commits[at]
}

func (b *historyBuilder) reachable(sha string) map[string]bool {
	seen := map[string]bool{}
	var visit func(string)
	visit = func(at string) {
		if seen[at] {
			return
		}
		seen[at] = true
		for _, parent := range b.commit(at).Parents {
			visit(parent)
		}
	}
	visit(sha)
	return seen
}

type expectedComparison struct {
	status         string
	ahead, behind  map[string]bool
	bestCommonOnes []string
}

func (b *historyBuilder) expect(base, head string) expectedComparison {
	from, to := b.reachable(base), b.reachable(head)
	want := expectedComparison{ahead: map[string]bool{}, behind: map[string]bool{}}
	for sha := range to {
		if !from[sha] {
			want.ahead[sha] = true
		}
	}
	for sha := range from {
		if !to[sha] {
			want.behind[sha] = true
		}
	}
	for sha := range from {
		if !to[sha] {
			continue
		}
		best := true
		for other := range from {
			if other != sha && to[other] && b.reachable(other)[sha] {
				best = false
			}
		}
		if best {
			want.bestCommonOnes = append(want.bestCommonOnes, sha)
		}
	}
	switch {
	case len(want.ahead) == 0 && len(want.behind) == 0:
		want.status = "identical"
	case len(want.behind) == 0:
		want.status = "ahead"
	case len(want.ahead) == 0:
		want.status = "behind"
	default:
		want.status = "diverged"
	}
	return want
}

type comparisonAnswer struct {
	Status       string `json:"status"`
	AheadBy      int    `json:"ahead_by"`
	BehindBy     int    `json:"behind_by"`
	TotalCommits int    `json:"total_commits"`
	BaseCommit   struct {
		SHA string `json:"sha"`
	} `json:"base_commit"`
	MergeBase struct {
		SHA string `json:"sha"`
	} `json:"merge_base_commit"`
	Commits []restCommit `json:"commits"`
}

type restCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Date time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

func (c restCommit) parents() []string {
	var shas []string
	for _, parent := range c.Parents {
		shas = append(shas, parent.SHA)
	}
	return shas
}

func tellHistory(t *testing.T, base string, histories ...githubfake.RepositoryHistory) {
	t.Helper()
	response, body := call(t, http.MethodPost, base+githubfake.HistoryPath, "", githubfake.History{Repositories: histories}, nil)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("POST %s answered %d %s; want 204", githubfake.HistoryPath, response.StatusCode, body)
	}
}

func tellMove(t *testing.T, base string, move githubfake.Move) {
	t.Helper()
	response, body := call(t, http.MethodPost, base+githubfake.MovesPath, "", move, nil)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("POST %s %+v answered %d %s; want 204", githubfake.MovesPath, move, response.StatusCode, body)
	}
}

func compareOf(t *testing.T, base, token, repository, from, to, query string) (comparisonAnswer, http.Header) {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/"+repository+"/compare/"+url.PathEscape(from)+"..."+url.PathEscape(to)+query, token, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("compare %s...%s%s answered %d %s", from, to, query, response.StatusCode, body)
	}
	return decode[comparisonAnswer](t, body), response.Header
}

func (b *historyBuilder) checkComparison(t *testing.T, got comparisonAnswer, from, to string) {
	t.Helper()
	want := b.expect(from, to)
	if got.Status != want.status || got.AheadBy != len(want.ahead) || got.BehindBy != len(want.behind) || got.TotalCommits != len(want.ahead) {
		t.Errorf("compare %s...%s answered %s ahead %d behind %d total %d; want %s ahead %d behind %d", from[:7], to[:7],
			got.Status, got.AheadBy, got.BehindBy, got.TotalCommits, want.status, len(want.ahead), len(want.behind))
	}
	if len(want.bestCommonOnes) != 1 || got.MergeBase.SHA != want.bestCommonOnes[0] || got.BaseCommit.SHA != from {
		t.Errorf("compare %s...%s answered the merge base %s and the base %s; want %v and %s", from[:7], to[:7], got.MergeBase.SHA, got.BaseCommit.SHA, want.bestCommonOnes, from)
	}
	listed := map[string]bool{}
	for _, commit := range got.Commits {
		told := b.commit(commit.SHA)
		for _, parent := range told.Parents {
			if want.ahead[parent] && !listed[parent] {
				t.Errorf("compare %s...%s lists %s before its parent %s; want oldest first", from[:7], to[:7], commit.SHA[:7], parent[:7])
			}
		}
		if !want.ahead[commit.SHA] || commit.Commit.Message != told.Message || !slices.Equal(commit.parents(), told.Parents) || !commit.Commit.Author.Date.Equal(told.At) {
			t.Errorf("compare %s...%s lists %s %q with parents %v at %s; want a commit head holds and base does not, %q with parents %v at %s",
				from[:7], to[:7], commit.SHA[:7], commit.Commit.Message, commit.parents(), commit.Commit.Author.Date, told.Message, told.Parents, told.At)
		}
		listed[commit.SHA] = true
	}
	if len(listed) != len(want.ahead) {
		t.Errorf("compare %s...%s lists %d commits; want the %d head holds and base does not", from[:7], to[:7], len(listed), len(want.ahead))
	}
}

// A comparison of two commits of a told history, or of a branch and a commit, answers as GitHub's
// does: the status, the counts of the commits each side holds that the other does not, the best
// common ancestor as the merge base, and the commits the head holds that the base does not, oldest
// first with their messages, parents and dates; the same pair read from many readers at once
// answers alike. A side that is a whole sha the history lacks answers as a fake told no history.
func TestAToldHistoryComparesAsGitHubDoes(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	r := b.add("root")
	a := b.add("a", "root")
	main := b.add("b", "a")
	x := b.add("x", "a")
	y := b.add("y", "x")
	m := b.add("m", "b", "y")
	z := b.add("z", "root")
	n := b.add("n", "m", "z")
	history := githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits,
		Branches: map[string]string{"main": main, "feature": y, "release": n},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	untold := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, history)
	token := mint(t, base, "acme/widgets")
	shas := []string{r, a, main, x, y, m, z, n}
	for _, from := range shas {
		for _, to := range shas {
			got, _ := compareOf(t, base, token, "acme/widgets", from, to, "")
			b.checkComparison(t, got, from, to)
		}
	}
	for _, row := range []struct{ from, to, fromSHA, toSHA string }{
		{"main", a, main, a}, {"feature", "main", y, main}, {x, "release", x, n},
	} {
		got, _ := compareOf(t, base, token, "acme/widgets", row.from, row.to, "?per_page=1&page=2")
		if want := b.expect(row.fromSHA, row.toSHA); got.Status != want.status || got.AheadBy != len(want.ahead) || got.BehindBy != len(want.behind) {
			t.Errorf("compare %s...%s answered %s ahead %d behind %d; want %s ahead %d behind %d, as its branches' tips compare",
				row.from, row.to, got.Status, got.AheadBy, got.BehindBy, want.status, len(want.ahead), len(want.behind))
		}
	}
	madeUp := strings.Repeat("ab", 20)
	for _, pair := range [][2]string{{"main", madeUp}, {madeUp, a}} {
		path := "/repos/acme/widgets/compare/" + pair[0] + "..." + pair[1]
		_, told := call(t, http.MethodGet, base+path, token, nil, nil)
		_, before := call(t, http.MethodGet, untold+path, mint(t, untold, "acme/widgets"), nil, nil)
		if !bytes.Equal(told, before) {
			t.Errorf("compare %s...%s, a whole sha the history lacks on one side, answered %s; want the answer of a fake told no history, %s", pair[0], pair[1], told, before)
		}
	}
	want := map[[2]string]string{}
	for _, from := range shas {
		for _, to := range shas {
			want[[2]string{from, to}] = b.expect(from, to).status
		}
	}
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for pair, status := range want {
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/repos/acme/widgets/compare/"+pair[0]+"..."+pair[1]+"?per_page=1&page=2", nil)
				if err != nil {
					t.Error(err)
					return
				}
				request.Header.Set("Authorization", "Bearer "+token)
				response, err := testClient.Do(request)
				if err != nil {
					t.Error(err)
					return
				}
				body, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if !bytes.Contains(body, []byte(`"status":"`+status+`"`)) {
					t.Errorf("a reader among many read compare %s...%s as %s; want %s", pair[0][:7], pair[1][:7], body, status)
				}
			}
		})
	}
	readers.Wait()
}

// A comparison lists its commits oldest first as GitHub's did when read on cybermonklabs/legion
// with 399 and 1,599 commits between the sides: a read naming neither per_page nor page answers the
// newest 250 with no Link header; a read naming either answers per_page a page (250 where it names
// none) with the Link header to the next and last pages, and a per_page above the commits lists
// them all. The commits of every page together are the commits the head holds and the base does
// not.
func TestAComparisonPagesItsCommitsAsGitHubDoes(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	names := []string{"c0"}
	b.add("c0")
	for i := 1; i < 300; i++ {
		names = append(names, "c"+strconv.Itoa(i))
		b.add(names[i], names[i-1])
	}
	first, last := b.shas[names[0]], b.shas[names[len(names)-1]]
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": last},
	})
	token := mint(t, base, "acme/widgets")
	ahead := make([]string, 0, len(names)-1)
	for _, name := range names[1:] {
		ahead = append(ahead, b.shas[name])
	}
	const unpaged = 250
	for _, row := range []struct {
		query      string
		want       []string
		bare, next bool
	}{
		{"", ahead[len(ahead)-unpaged:], true, false},
		{"?page=1", ahead[:unpaged], false, true},
		{"?page=2", ahead[unpaged:], false, false},
		{"?per_page=" + strconv.Itoa(2*len(ahead)), ahead, false, false},
		{"?per_page=100&page=3", ahead[200:], false, false},
		{"?per_page=7&page=2", ahead[7:14], false, true},
		{"?per_page=1&page=2", ahead[1:2], false, true},
	} {
		got, header := compareOf(t, base, token, "acme/widgets", first, last, row.query)
		var listed []string
		for _, commit := range got.Commits {
			listed = append(listed, commit.SHA)
		}
		link := header.Get("Link")
		if !slices.Equal(listed, row.want) || row.bare && link != "" || strings.Contains(link, `rel="next"`) != row.next || got.AheadBy != len(ahead) {
			t.Errorf("compare%s listed %d of %d commits with the Link %q; want %d, from the %dth, no Link %t, a next page %t",
				row.query, len(listed), got.AheadBy, link, len(row.want), slices.Index(ahead, row.want[0]), row.bare, row.next)
		}
	}
	var listed []string
	for page := 1; ; page++ {
		got, header := compareOf(t, base, token, "acme/widgets", first, last, "?per_page=100&page="+strconv.Itoa(page))
		for _, commit := range got.Commits {
			listed = append(listed, commit.SHA)
		}
		if !strings.Contains(header.Get("Link"), `rel="next"`) {
			break
		}
	}
	if !slices.Equal(listed, ahead) {
		t.Errorf("the pages of compare listed %d commits; want the %d after the base, oldest first", len(listed), len(ahead))
	}
}

// A move puts a branch at a commit of the history, as the server's own read of whether a branch
// holds a commit (CommitOnBranch) and the branch's ref read it; a move to a new branch makes it;
// a forced move drops the commit it moves past from the branch; a GET of MovesPath lists each
// move in the order the fake took it, and a move the history cannot hold is refused.
func TestAMoveChangesWhatItsBranchHolds(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	a := b.add("a", "root")
	f1 := b.add("f1", "a")
	f2 := b.add("f2", "f1")
	forced := b.add("f2-forced", "f1")
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": a},
		Pulls: []githubfake.Pull{{Number: 2, Commits: []string{f1}, State: "open"}},
	})
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	holds := func(branch, sha string) bool {
		t.Helper()
		held, err := client.CommitOnBranch(t.Context(), token, "acme", "widgets", branch, sha)
		if err != nil {
			t.Fatalf("CommitOnBranch(%s, %s): %v", branch, sha, err)
		}
		return held
	}
	check := func(when, branch, tip string) {
		t.Helper()
		for _, sha := range []string{a, f1, f2, forced} {
			if got, want := holds(branch, sha), b.reachable(tip)[sha]; got != want {
				t.Errorf("%s the server read %s holding %s %t; want %t", when, branch, sha[:7], got, want)
			}
		}
		_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/git/ref/heads/"+branch, token, nil, nil)
		if ref := decode[struct {
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}](t, body); ref.Object.SHA != tip || branchSHA(t, base, token, "acme/widgets", branch) != tip {
			t.Errorf("%s the ref of %s is at %s; want %s", when, branch, ref.Object.SHA, tip)
		}
	}
	check("before any move", "main", a)
	before := time.Now().UTC()
	tellMove(t, base, githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: f2})
	check("after main moved to f2", "main", f2)
	tellMove(t, base, githubfake.Move{Repository: "ACME/widgets", Branch: "release/v1", Tip: a})
	check("after release/v1 was made at a", "release/v1", a)
	tellMove(t, base, githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: forced})
	check("after main was forced to f2-forced", "main", forced)
	if got, _ := compareOf(t, base, token, "acme/widgets", "main", f2, ""); got.Status != "diverged" {
		t.Errorf("after the forced move main and the dropped f2 compare %s; want diverged", got.Status)
	}
	after := time.Now().UTC()
	for _, refused := range []githubfake.Move{
		{Repository: "acme/widgets", Branch: "main", Tip: strings.Repeat("cd", 20)},
		{Repository: "acme/gadgets", Branch: "main", Tip: a},
		{Repository: "acme/widgets", Branch: "", Tip: a},
		{Repository: "acme/widgets", Branch: "release/v1", Tip: f1, Merge: &githubfake.MoveMerge{Number: 2, Author: "alice", At: after}},
		{Repository: "acme/widgets", Branch: "main", Tip: f1, Merge: &githubfake.MoveMerge{Number: 9, Author: "alice", At: after}},
	} {
		if response, body := call(t, http.MethodPost, base+githubfake.MovesPath, "", refused, nil); response.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s %+v answered %d %s; want 400", githubfake.MovesPath, refused, response.StatusCode, body)
		}
	}
	check("after the refused moves", "main", forced)
	response, body := call(t, http.MethodGet, base+githubfake.MovesPath, "", nil, nil)
	moves := decode[[]githubfake.MoveRecord](t, body)
	want := []githubfake.MoveRecord{
		{Repository: "acme/widgets", Branch: "main", Tip: f2},
		{Repository: "acme/widgets", Branch: "release/v1", Tip: a},
		{Repository: "acme/widgets", Branch: "main", Tip: forced},
	}
	if response.StatusCode != http.StatusOK || len(moves) != len(want) {
		t.Fatalf("GET %s answered %d %s; want the 3 moves taken", githubfake.MovesPath, response.StatusCode, body)
	}
	for i, move := range moves {
		at := move.At
		move.At = time.Time{}
		if move != want[i] || at.Before(before) || at.After(after) {
			t.Errorf("move %d is %+v at %s; want %+v between %s and %s", i, move, at, want[i], before, after)
		}
	}
}

type toldPull struct {
	Number         int        `json:"number"`
	State          string     `json:"state"`
	Title          string     `json:"title"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	MergedBy       *struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func commitPullsOf(t *testing.T, base, token, sha string) []toldPull {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/commits/"+sha+"/pulls", token, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET commits/%s/pulls answered %d %s", sha, response.StatusCode, body)
	}
	return decode[[]toldPull](t, body)
}

func numbersOf(pulls []toldPull) []int {
	numbers := []int{}
	for _, pull := range pulls {
		numbers = append(numbers, pull.Number)
	}
	return numbers
}

// A told pull request answers its title, author, head and base, state and merge as the server's
// own read of a pull request (delivery.FetchPullRequest) reads them; its commits page by page,
// with their messages, as the server's read of a pull request's commit messages reads them; and a
// commit's pull requests are those whose commits hold it and the merged one whose merge commit
// it is, while a planned merge commit of an open pull request names none until it merges.
func TestAToldPullRequestAnswersItsCommitsAndItsMerge(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	root := b.add("root")
	q1 := b.add("q1", "root")
	q2 := b.add("q2", "q1")
	mq := b.add("merge q", "root", "q2")
	a := b.add("a", "merge q")
	p1 := b.add("p1", "a")
	p2 := b.add("p2", "p1")
	p3 := b.add("p3", "p2")
	planned := b.add("planned merge p", "a", "p3")
	mergedAt := historyStart.Add(3 * time.Hour)
	merged := githubfake.Pull{
		Number: 5, Title: "WID-5: change", Author: "carol", HeadRef: "wid-5", BaseRef: "main",
		Commits: []string{q1, q2}, State: "merged", MergeCommit: mq, MergedAt: mergedAt,
	}
	open := githubfake.Pull{
		Number: 7, Title: "WID-7: change", Author: "bob", HeadRef: "wid-7", Commits: []string{p1, p2, p3}, State: "open", MergeCommit: planned,
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": a},
		Pulls: []githubfake.Pull{open, merged},
	})
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	fetched, err := delivery.FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", merged.Number)
	if err != nil {
		t.Fatalf("FetchPullRequest(#5): %v", err)
	}
	if fetched.Title != merged.Title || fetched.Author != merged.Author || fetched.HeadRef != merged.HeadRef || fetched.MergedAt == nil ||
		!fetched.MergedAt.Equal(mergedAt) || fetched.MergeCommitSHA == nil || *fetched.MergeCommitSHA != mq ||
		fetched.FirstCommitAt == nil || !fetched.FirstCommitAt.Equal(b.commit(q1).At) {
		t.Errorf("the server read #5 as %+v; want %+v merged at %s with %s, first committed at %s", fetched, merged, mergedAt, mq, b.commit(q1).At)
	}
	if got := pullOf(t, base, token, open.Number); got.State != "open" || got.Merged || got.MergedAt != nil || got.MergeCommitSHA != nil || got.Head.SHA != p3 {
		t.Errorf("#7 answered %+v; want open and unmerged at its last commit %s", got, p3)
	}
	_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/pulls/7", token, nil, nil)
	if got := decode[toldPull](t, body); got.Title != open.Title || got.User.Login != open.Author || got.Head.Ref != open.HeadRef || got.Base.Ref != "main" {
		t.Errorf("#7 answered %+v; want the title, author and head ref told and the default branch as its base", got)
	}
	var paged []string
	for page := 1; page <= 3; page++ {
		response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/pulls/7/commits?per_page=2&page="+strconv.Itoa(page), token, nil, nil)
		commits := decode[[]restCommit](t, body)
		for _, commit := range commits {
			if told := b.commit(commit.SHA); commit.Commit.Message != told.Message || !slices.Equal(commit.parents(), told.Parents) {
				t.Errorf("#7's commits list %s %q with parents %v; want %q with %v", commit.SHA[:7], commit.Commit.Message, commit.parents(), told.Message, told.Parents)
			}
			paged = append(paged, commit.SHA)
		}
		if next := strings.Contains(response.Header.Get("Link"), `rel="next"`); next != (page*2 < len(open.Commits)) {
			t.Errorf("page %d of #7's commits answered the Link %q", page, response.Header.Get("Link"))
		}
	}
	if !slices.Equal(paged, open.Commits) {
		t.Errorf("#7's commits page by page are %v; want %v", paged, open.Commits)
	}
	messages, _, err := client.PullRequestCommitMessages(t.Context(), "acme", "widgets", open.Number, 10, 1<<20,
		func() (string, error) { return token, nil }, nil)
	want := []string{b.commit(p1).Message, b.commit(p2).Message, b.commit(p3).Message}
	if err != nil || !slices.Equal(messages, want) {
		t.Errorf("the server read #7's commit messages %q, %v; want %q", messages, err, want)
	}
	for _, row := range []struct {
		sha  string
		want []int
	}{
		{q1, []int{5}}, {q2, []int{5}}, {mq, []int{5}}, {p2, []int{7}}, {p3, []int{7}}, {planned, []int{}}, {a, []int{}}, {root, []int{}},
		{strings.Repeat("ef", 20), []int{}},
	} {
		if got := numbersOf(commitPullsOf(t, base, token, row.sha)); !slices.Equal(got, row.want) {
			t.Errorf("GET commits/%s/pulls answered %v; want %v", row.sha[:7], got, row.want)
		}
	}
	if pulls := commitPullsOf(t, base, token, mq); len(pulls) != 1 || !pulls[0].Merged || pulls[0].MergeCommitSHA == nil || *pulls[0].MergeCommitSHA != mq {
		t.Errorf("GET commits/%s/pulls answered %+v; want #5 merged at that commit", mq[:7], pulls)
	}
	tellMove(t, base, githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: planned, Merge: &githubfake.MoveMerge{Number: 7, Author: "dave", At: mergedAt.Add(time.Hour)}})
	if got := commitPullsOf(t, base, token, planned); len(got) != 1 || got[0].Number != 7 || !got[0].Merged || got[0].MergedBy == nil || got[0].MergedBy.Login != "dave" ||
		got[0].MergedAt == nil || !got[0].MergedAt.Equal(mergedAt.Add(time.Hour)) || got[0].User.Login != open.Author {
		t.Errorf("after the move that merged #7, GET commits/%s/pulls answered %+v; want #7 merged by dave at %s, authored by %s", planned[:7], got, mergedAt.Add(time.Hour), open.Author)
	}
	if held, err := client.CommitOnBranch(t.Context(), token, "acme", "widgets", "main", p3); err != nil || !held {
		t.Errorf("after #7 merged the server read main holding its head %t, %v; want true", held, err)
	}
}

// A told history answers its default branch to the repository's read and GraphQL's, a branch
// name as its tip's commit, and a commit's message, parents and date as the server's read of a
// commit (GitCommit) reads them; a repository told no history answers as before.
func TestAToldHistoryAnswersItsDefaultBranchAndCommits(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	a := b.add("a", "root")
	side := b.add("side", "root")
	merge := b.add("merge", "a", "side")
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "trunk", Commits: b.commits, Branches: map[string]string{"trunk": merge, "side": side},
	})
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	for repository, want := range map[string]string{"acme/widgets": "trunk", "acme/gadgets": "main"} {
		_, body := call(t, http.MethodGet, base+"/repos/"+repository, token, nil, nil)
		if got := decode[struct {
			DefaultBranch string `json:"default_branch"`
		}](t, body).DefaultBranch; got != want {
			t.Errorf("GET /repos/%s answered the default branch %q; want %q", repository, got, want)
		}
	}
	graph := graphQLData[struct {
		Repository struct {
			DefaultBranchRef struct {
				Name   string `json:"name"`
				Target struct {
					OID string `json:"oid"`
				} `json:"target"`
			} `json:"defaultBranchRef"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { defaultBranchRef { name target { oid } } } }`)
	if got := graph.Repository.DefaultBranchRef; got.Name != "trunk" || got.Target.OID != merge {
		t.Errorf("GraphQL's default branch is %s at %s; want trunk at %s", got.Name, got.Target.OID, merge)
	}
	for _, sha := range []string{a, side, merge} {
		told := b.commit(sha)
		commit, err := client.GitCommit(t.Context(), token, "acme", "widgets", sha)
		if err != nil || commit.Message != told.Message || !slices.Equal(commit.Parents, told.Parents) || !commit.CommittedAt.Equal(told.At) {
			t.Errorf("the server read %s as %+v, %v; want %q with parents %v at %s", sha[:7], commit, err, told.Message, told.Parents, told.At)
		}
	}
	for ref, want := range map[string]string{"trunk": merge, "side": side, a: a} {
		_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/commits/"+ref, token, nil, nil)
		got := decode[restCommit](t, body)
		if told := b.commit(want); got.SHA != want || got.Commit.Message != told.Message || !slices.Equal(got.parents(), told.Parents) {
			t.Errorf("GET commits/%s answered %s %q with parents %v; want %s %q with %v", ref, got.SHA, got.Commit.Message, got.parents(), want, told.Message, told.Parents)
		}
	}
}

// A merge the fake is told of (TellMerge) in a told history merges the pull request at its planned
// merge commit where the history holds it, else at MergeCommitSHA, a commit it adds whose parents
// are the base's tip and the pull request's head, and moves the base there; each merge that moved
// a branch is a move GET MovesPath lists, a second telling of one moves nothing, and a pull
// request the history does not hold is refused.
func TestAMergeToldOfAToldHistoryAddsItsMergeCommit(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	b.add("a", "root")
	p1 := b.add("p1", "a")
	p2 := b.add("p2", "p1")
	tip := b.add("b", "a")
	q1 := b.add("q1", "a")
	planned := b.add("planned merge q", "b", "q1")
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": tip},
		Pulls: []githubfake.Pull{
			{Number: 3, Title: "WID-3: thing", HeadRef: "wid-3", Commits: []string{p1, p2}, State: "open"},
			{Number: 4, Title: "WID-4: other", HeadRef: "wid-4", BaseRef: "main", Commits: []string{q1}, State: "open", MergeCommit: planned},
		},
	})
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	before := time.Now().UTC()
	if err := githubfake.TellMerge(t.Context(), testClient, base, githubfake.Merge{Repository: "acme/widgets", Number: 4, Author: "alice", MergedAt: at}); err != nil {
		t.Fatalf("TellMerge #4: %v", err)
	}
	if got := branchSHA(t, base, token, "acme/widgets", "main"); got != planned {
		t.Errorf("after #4 merged main is at %s; want its planned merge commit %s", got, planned)
	}
	if commit, err := client.GitCommit(t.Context(), token, "acme", "widgets", planned); err != nil || !slices.Equal(commit.Parents, b.commit(planned).Parents) {
		t.Errorf("the planned merge commit's parents are %v, %v; want those told, %v", commit.Parents, err, b.commit(planned).Parents)
	}
	if err := githubfake.TellMerge(t.Context(), testClient, base, githubfake.Merge{Repository: "acme/widgets", Number: 3, Author: "alice", Labels: []string{"non-task"}, MergedAt: at}); err != nil {
		t.Fatalf("TellMerge #3: %v", err)
	}
	merge := githubfake.MergeCommitSHA("acme/widgets", 3)
	if got := branchSHA(t, base, token, "acme/widgets", "main"); got != merge {
		t.Errorf("after #3 merged main is at %s; want %s", got, merge)
	}
	commit, err := client.GitCommit(t.Context(), token, "acme", "widgets", merge)
	if err != nil || !slices.Equal(commit.Parents, []string{planned, p2}) || !strings.Contains(commit.Message, "#3") || !commit.CommittedAt.Equal(at) {
		t.Errorf("the merge commit of #3 is %+v, %v; want the parents [%s %s], the base's tip then and the head, a message naming #3, made at %s", commit, err, planned, p2, at)
	}
	fetched, err := delivery.FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", 3)
	if err != nil || fetched.MergedAt == nil || !fetched.MergedAt.Equal(at) || fetched.MergeCommitSHA == nil || *fetched.MergeCommitSHA != merge ||
		fetched.Author != "alice" || !slices.Equal(fetched.Labels, []string{"non-task"}) {
		t.Errorf("the server read #3 as %+v, %v; want merged at %s at %s by alice with non-task", fetched, err, at, merge)
	}
	if got := numbersOf(commitPullsOf(t, base, token, merge)); !slices.Equal(got, []int{3}) {
		t.Errorf("GET commits/<merge of #3>/pulls answered %v; want [3]", got)
	}
	got, _ := compareOf(t, base, token, "acme/widgets", tip, merge, "")
	var listed []string
	for _, commit := range got.Commits {
		listed = append(listed, commit.SHA)
	}
	if want := []string{q1, planned, p1, p2, merge}; got.Status != "ahead" || !sameSet(listed, want) || listed[len(listed)-1] != merge {
		t.Errorf("compare b...<merge of #3> answered %s listing %v; want ahead listing %v, the merge last", got.Status, listed, want)
	}
	for _, sha := range []string{p2, q1, merge} {
		if held, err := client.CommitOnBranch(t.Context(), token, "acme", "widgets", "main", sha); err != nil || !held {
			t.Errorf("after both merges the server read main holding %s %t, %v; want true", sha[:7], held, err)
		}
	}
	if err := githubfake.TellMerge(t.Context(), testClient, base, githubfake.Merge{Repository: "acme/widgets", Number: 3, Author: "alice", MergedAt: at}); err != nil {
		t.Errorf("a second TellMerge of #3: %v", err)
	}
	if err := githubfake.TellMerge(t.Context(), testClient, base, githubfake.Merge{Repository: "acme/widgets", Number: 99, Author: "alice", MergedAt: at}); err == nil {
		t.Error("TellMerge of #99, a pull request the history does not hold, was taken; want the fake's refusal")
	}
	after := time.Now().UTC()
	_, body := call(t, http.MethodGet, base+githubfake.MovesPath, "", nil, nil)
	moves := decode[[]githubfake.MoveRecord](t, body)
	want := []githubfake.MoveRecord{
		{Repository: "acme/widgets", Branch: "main", Tip: planned, Merge: 4},
		{Repository: "acme/widgets", Branch: "main", Tip: merge, Merge: 3},
	}
	if len(moves) != len(want) {
		t.Fatalf("GET %s answered %s; want the two merges' moves", githubfake.MovesPath, body)
	}
	for i, move := range moves {
		taken := move.At
		move.At = time.Time{}
		if move != want[i] || taken.Before(before) || taken.After(after) {
			t.Errorf("move %d is %+v at %s; want %+v between %s and %s", i, move, taken, want[i], before, after)
		}
	}
}

func sameSet(a, b []string) bool {
	return len(a) == len(b) && maps.Equal(setOf(a), setOf(b))
}

func setOf(list []string) map[string]bool {
	set := map[string]bool{}
	for _, item := range list {
		set[item] = true
	}
	return set
}

// An armed rule counts the requests of its class to its repository, named either way, whose path
// names every one of its names (or any, with match any), each name a whole segment or run of
// segments; while it has answered fewer than its Times, it answers its Status in place of the
// read, counted under the request's class and charged to no installation, and then answers
// as before. Arming a rule again under its ID starts its counts anew; a rule the fake cannot match,
// and a rule with a Status that it would answer no times, is refused.
func TestARuleRefusesOnceThenAnswersAndCountsWhatItMatched(t *testing.T) {
	t.Parallel()
	const compare = "GET /repos/{owner}/{repo}/compare/{basehead}"
	const pull = "GET /repos/{owner}/{repo}/pulls/{number}"
	s1, s2, s3 := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	token := mint(t, base, "acme/widgets")
	arm := func(rule githubfake.Rule) {
		t.Helper()
		if response, body := call(t, http.MethodPost, base+githubfake.RulesPath, "", rule, nil); response.StatusCode != http.StatusNoContent {
			t.Fatalf("POST %s %+v answered %d %s; want 204", githubfake.RulesPath, rule, response.StatusCode, body)
		}
	}
	arm(githubfake.Rule{ID: "refuse", Class: compare, Repository: "ACME/Widgets", Names: []string{s1, s2}, Status: http.StatusBadGateway, Times: 1})
	arm(githubfake.Rule{ID: "watch", Class: compare, Repository: "acme/widgets", Names: []string{s1, s3}, Match: githubfake.RuleMatchAny})
	arm(githubfake.Rule{ID: "pull", Class: pull, Repository: "acme/widgets", Names: []string{"1"}})
	before := countsOf(t, base)
	requests := []struct {
		path   string
		status int
	}{
		{"/repos/acme/widgets/compare/" + s1 + "..." + s2, http.StatusBadGateway},
		{"/repos/acme/widgets/compare/" + s1 + "..." + s2 + "?per_page=1&page=2", http.StatusOK},
		{"/repos/acme/widgets/compare/" + s3 + "...main", http.StatusOK},
		{"/repos/acme/widgets/compare/" + s2 + "...main", http.StatusOK},
		{"/repos/acme/gadgets/compare/" + s1 + "..." + s2, http.StatusOK},
		{"/repos/acme/widgets/pulls/1", http.StatusOK},
		{"/repos/acme/widgets/pulls/12", http.StatusOK},
	}
	for _, request := range requests {
		response, body := call(t, http.MethodGet, base+request.path, token, nil, nil)
		if response.StatusCode != request.status {
			t.Errorf("GET %s answered %d %s; want %d", request.path, response.StatusCode, body, request.status)
		}
		if request.status == http.StatusBadGateway && !strings.Contains(string(body), "refused by rule refuse") {
			t.Errorf("the refusal of GET %s answered %s; want a message naming the rule", request.path, body)
		}
	}
	after := countsOf(t, base)
	want := map[string]githubfake.RuleCounts{"refuse": {Matched: 2, Refused: 1}, "watch": {Matched: 3}, "pull": {Matched: 1}}
	if !maps.Equal(after.Rules, want) {
		t.Errorf("the rules counted %v; want %v", after.Rules, want)
	}
	if got := sum(after.Requests[compare]) - sum(before.Requests[compare]); got != 5 {
		t.Errorf("the fake counted %d comparisons; want the 5 sent, the refused one among them", got)
	}
	charged := 0
	for label, counters := range after.Installations {
		charged += counters.Core.Charged - before.Installations[label].Core.Charged
	}
	if charged != len(requests)-1 {
		t.Errorf("the installations were charged %d calls; want %d, each request but the refused one", charged, len(requests)-1)
	}
	arm(githubfake.Rule{ID: "refuse", Class: compare, Repository: "acme/widgets", Names: []string{s1, s2}, Status: http.StatusBadGateway, Times: 1})
	if got := countsOf(t, base).Rules["refuse"]; got != (githubfake.RuleCounts{}) {
		t.Errorf("the rule armed again under its ID counts %+v; want nothing yet", got)
	}
	if response, body := call(t, http.MethodGet, base+requests[0].path, token, nil, nil); response.StatusCode != http.StatusBadGateway {
		t.Errorf("the rule armed again answered %d %s; want 502", response.StatusCode, body)
	}
	for _, refused := range []githubfake.Rule{
		{ID: "", Class: compare, Repository: "acme/widgets", Names: []string{s1}},
		{ID: "class", Class: "GET /repos/{owner}/{repo}/no-such-route", Repository: "acme/widgets", Names: []string{s1}},
		{ID: "app", Class: "GET /app/installations", Repository: "acme/widgets"},
		{ID: "repository", Class: compare, Repository: "widgets", Names: []string{s1}},
		{ID: "any", Class: compare, Repository: "acme/widgets", Match: githubfake.RuleMatchAny},
		{ID: "status", Class: compare, Repository: "acme/widgets", Names: []string{s1}, Status: http.StatusOK, Times: 1},
		{ID: "never", Class: compare, Repository: "acme/widgets", Names: []string{s1}, Status: http.StatusBadGateway},
	} {
		if response, body := call(t, http.MethodPost, base+githubfake.RulesPath, "", refused, nil); response.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s %+v answered %d %s; want 400", githubfake.RulesPath, refused, response.StatusCode, body)
		}
	}
}

type dependencyDelta map[string]int

func dependenciesSince(before, after githubfake.Counts) dependencyDelta {
	delta := dependencyDelta{}
	for dependency, count := range after.Dependencies {
		if moved := count - before.Dependencies[dependency]; moved != 0 {
			delta[dependency] = moved
		}
	}
	return delta
}

// Each read the server's own GitHub client makes for a results answer is counted under the fact it
// reads: a head's CI, a commit's pull requests, the repository's default branch, a pull request's
// merge state and commit messages, a commit, whether a branch holds a commit (a comparison of a
// branch and a commit, and the branch's own ref), a comparison of two fixed commits (the merge
// hold), and the App's token path; the readiness sweep's read of a ruleset by its id, which no
// results read sends, counts as other. A read that mints its own token may add token-path sends
// and nothing else. Each dependency is in a new fake's counts at 0.
func TestEachServerReadCountsUnderTheFactItReads(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 2)})
	start := countsOf(t, base)
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	ctx := t.Context()
	s1, s2 := strings.Repeat("a1", 20), strings.Repeat("b2", 20)
	tokenOf := func() (string, error) { return token, nil }
	for _, row := range []struct {
		read string
		want []string
		send func() error
	}{
		{"CommitCheckRuns", []string{githubfake.DependencyCI}, func() error {
			_, err := client.CommitCheckRuns(ctx, token, "acme", "widgets", s1, 10, nil)
			return err
		}},
		{"CommitCheckSuites", []string{githubfake.DependencyCI}, func() error {
			_, err := client.CommitCheckSuites(ctx, token, "acme", "widgets", s1, 10, nil)
			return err
		}},
		{"CommitStatuses", []string{githubfake.DependencyCI}, func() error {
			_, err := client.CommitStatuses(ctx, token, "acme", "widgets", s1, 10, nil)
			return err
		}},
		{"ListCommitPullRequests", []string{githubfake.DependencyCommitPulls}, func() error {
			return client.ListCommitPullRequests(ctx, "acme", "widgets", s1, 10, nil, func([]byte) error { return nil })
		}},
		{"Repository", []string{githubfake.DependencyDefaultBranch}, func() error {
			_, err := client.Repository(ctx, token, "acme", "widgets")
			return err
		}},
		{"FetchPullRequest", []string{githubfake.DependencyMergeState, githubfake.DependencyCommitMessages}, func() error {
			_, err := delivery.FetchPullRequest(ctx, clock.Real(), client, "acme", "widgets", 3)
			return err
		}},
		{"PullRequestCommitMessages", []string{githubfake.DependencyCommitMessages}, func() error {
			_, _, err := client.PullRequestCommitMessages(ctx, "acme", "widgets", 3, 10, 1<<20, tokenOf, nil)
			return err
		}},
		{"GitCommit", []string{githubfake.DependencyCommitMessages}, func() error {
			_, err := client.GitCommit(ctx, token, "acme", "widgets", s1)
			return err
		}},
		{"HasCommit", []string{githubfake.DependencyCommitMessages}, func() error {
			_, err := client.HasCommit(ctx, token, "acme", "widgets", s1)
			return err
		}},
		{"CommitOnBranch of a branch", []string{githubfake.DependencyOnBranch}, func() error {
			_, err := client.CommitOnBranch(ctx, token, "acme", "widgets", "main", s1)
			return err
		}},
		{"Branch", []string{githubfake.DependencyOnBranch}, func() error {
			_, err := client.Branch(ctx, token, "acme", "widgets", "main")
			return err
		}},
		{"CommitOnBranch of two commits", []string{githubfake.DependencyFixedComparison}, func() error {
			_, err := client.CommitOnBranch(ctx, token, "acme", "widgets", s1, s2)
			return err
		}},
		{"RepositoryToken", []string{githubfake.DependencyToken}, func() error {
			_, err := appClient(t, base).RepositoryToken(ctx, "acme", "widgets")
			return err
		}},
		{"BranchRuleset", []string{githubfake.DependencyOther}, func() error {
			_, err := client.BranchRuleset(ctx, token, "acme", "widgets", 7)
			return err
		}},
	} {
		for _, dependency := range row.want {
			if count, present := start.Dependencies[dependency]; !present || count != 0 {
				t.Errorf("a new fake's counts hold %s %t at %d; want it present at 0", dependency, present, count)
			}
		}
		before := countsOf(t, base)
		if err := row.send(); err != nil {
			t.Fatalf("%s: %v", row.read, err)
		}
		delta := dependenciesSince(before, countsOf(t, base))
		for _, dependency := range row.want {
			if delta[dependency] < 1 {
				t.Errorf("%s counted %v; want a send under %s", row.read, delta, dependency)
			}
		}
		for dependency, count := range delta {
			if !slices.Contains(row.want, dependency) && dependency != githubfake.DependencyToken {
				t.Errorf("%s counted %d under %s; want only %v and the token path", row.read, count, dependency, row.want)
			}
		}
	}
}

// A comparison counts as a comparison of two fixed commits only in the one shape a results read
// may send, two whole shas asking per_page=1&page=2 and nothing else; two whole shas in any other
// shape of fewer than 100 a page count apart from it; a comparison of 100 or more a page, or of
// GitHub's 250 where it names no page, counts as commit messages; one of fewer a page with a branch
// on a side counts as whether the branch holds the commit. DependencyOf names the same for each.
// A GraphQL query of none of the facts of a results answer counts as other, and the fake's own
// paths count nothing.
func TestAComparisonCountsUnderTheShapeItAsks(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	token := mint(t, base, "acme/widgets")
	s1, s2 := strings.Repeat("a1", 20), strings.Repeat("b2", 20)
	pair := "/repos/acme/widgets/compare/" + s1 + "..." + s2
	for _, row := range []struct {
		method, path string
		want         string
	}{
		{"GET", pair + "?per_page=1&page=2", githubfake.DependencyFixedComparison},
		{"GET", pair + "?page=2&per_page=1", githubfake.DependencyFixedComparison},
		{"GET", pair + "?per_page=99&page=1", "comparison_other_page"},
		{"GET", pair + "?per_page=1", "comparison_other_page"},
		{"GET", pair + "?per_page=1&page=2&direction=asc", "comparison_other_page"},
		{"GET", pair + "?per_page=100", githubfake.DependencyCommitMessages},
		{"GET", pair, githubfake.DependencyCommitMessages},
		{"GET", "/repos/acme/widgets/compare/main..." + s1 + "?per_page=1&page=2", githubfake.DependencyOnBranch},
		{"GET", "/repos/acme/widgets/compare/" + s1 + "...main?per_page=99", githubfake.DependencyOnBranch},
		{"POST", "/graphql", githubfake.DependencyOther},
	} {
		before := countsOf(t, base)
		var body any
		const query = `{ repository(owner: "acme", name: "widgets") { nameWithOwner } }`
		if row.method == http.MethodPost {
			body = map[string]string{"query": query}
		}
		if response, answered := call(t, row.method, base+row.path, token, body, nil); response.StatusCode >= 300 {
			t.Fatalf("%s %s answered %d %s", row.method, row.path, response.StatusCode, answered)
		}
		after := countsOf(t, base)
		if delta := dependenciesSince(before, after); len(delta) != 1 || delta[row.want] != 1 {
			t.Errorf("%s %s counted %v; want one send under %s", row.method, row.path, delta, row.want)
		}
		for class, byToken := range after.Requests {
			if sum(byToken) == sum(before.Requests[class]) {
				continue
			}
			var sent io.Reader
			if body != nil {
				sent = strings.NewReader(`{"query": ` + strconv.Quote(query) + `}`)
			}
			if got := githubfake.DependencyOf(class, httptest.NewRequest(row.method, row.path, sent)); got != row.want {
				t.Errorf("DependencyOf(%q, %s %s) = %s; want %s", class, row.method, row.path, got, row.want)
			}
		}
	}
	before := countsOf(t, base)
	for _, path := range []string{githubfake.CIMadePath, githubfake.MovesPath, githubfake.CountsPath} {
		call(t, http.MethodGet, base+path, "", nil, nil)
	}
	if after := countsOf(t, base); len(dependenciesSince(before, after)) != 0 || after.Unhandled != before.Unhandled {
		t.Errorf("the fake's own paths counted %v and %d unhandled; want nothing", dependenciesSince(before, after), after.Unhandled-before.Unhandled)
	}
}

// A GET of CIMadePath answers the time every head's CI is made at, as a head's check suite names
// it, before and after a POST makes it anew.
func TestCIMadeAnswersWhenEveryHeadsCIWasMade(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 2)})
	token := mint(t, base, "acme/widgets")
	madeAt := func() time.Time {
		t.Helper()
		response, body := call(t, http.MethodGet, base+githubfake.CIMadePath, "", nil, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s answered %d %s", githubfake.CIMadePath, response.StatusCode, body)
		}
		return decode[struct {
			MadeAt time.Time `json:"made_at"`
		}](t, body).MadeAt
	}
	suiteMade := func() time.Time {
		t.Helper()
		ci := readHeadCI(t, base, token, "acme/widgets", headSHA)
		if len(ci.suites) != 1 {
			t.Fatalf("the head answered %d check suites; want 1", len(ci.suites))
		}
		return ci.suites[0].CreatedAt
	}
	if got, want := madeAt(), suiteMade(); !got.Equal(want) {
		t.Errorf("before any POST, GET %s answered %s; want %s, when the head's suite was made", githubfake.CIMadePath, got, want)
	}
	_, body := call(t, http.MethodPost, base+githubfake.CIMadePath, "", nil, nil)
	posted := decode[struct {
		MadeAt time.Time `json:"made_at"`
	}](t, body).MadeAt
	if got, want := madeAt(), suiteMade(); !got.Equal(posted) || !got.Equal(want) {
		t.Errorf("after the POST answered %s, GET %s answered %s and the head's suite was made at %s; want all three equal", posted, githubfake.CIMadePath, got, want)
	}
}

// A history that contradicts itself is refused whole and changes nothing: a commit before its
// parent, a branch or a pull request at a commit it does not hold, a merged pull request with no
// merge commit, a repository named twice.
func TestAHistoryThatContradictsItselfIsRefused(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	root := b.add("root")
	a := b.add("a", "root")
	good := githubfake.RepositoryHistory{Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": a}}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	token := mint(t, base, "acme/widgets")
	madeUp := strings.Repeat("9", 40)
	for name, change := range map[string]func(h *githubfake.RepositoryHistory){
		"a child before its parent": func(h *githubfake.RepositoryHistory) {
			h.Commits = []githubfake.Commit{h.Commits[1], h.Commits[0]}
		},
		"a branch at an unknown commit": func(h *githubfake.RepositoryHistory) { h.Branches = map[string]string{"main": madeUp} },
		"no default branch tip":         func(h *githubfake.RepositoryHistory) { h.Branches = map[string]string{"other": a} },
		"a pull request at an unknown commit": func(h *githubfake.RepositoryHistory) {
			h.Pulls = []githubfake.Pull{{Number: 1, Commits: []string{madeUp}, State: "open"}}
		},
		"a merged pull request with no merge commit": func(h *githubfake.RepositoryHistory) {
			h.Pulls = []githubfake.Pull{{Number: 1, Commits: []string{a}, State: "merged", MergedAt: historyStart}}
		},
		"a pull request of no state": func(h *githubfake.RepositoryHistory) {
			h.Pulls = []githubfake.Pull{{Number: 1, Commits: []string{a}, State: "draft"}}
		},
	} {
		bad := good
		bad.Commits, bad.Branches = slices.Clone(good.Commits), maps.Clone(good.Branches)
		change(&bad)
		if response, body := call(t, http.MethodPost, base+githubfake.HistoryPath, "", githubfake.History{Repositories: []githubfake.RepositoryHistory{bad}}, nil); response.StatusCode != http.StatusBadRequest {
			t.Errorf("a history with %s answered %d %s; want 400", name, response.StatusCode, body)
		}
	}
	if response, body := call(t, http.MethodPost, base+githubfake.HistoryPath, "", githubfake.History{Repositories: []githubfake.RepositoryHistory{good, good}}, nil); response.StatusCode != http.StatusBadRequest {
		t.Errorf("a history naming acme/widgets twice answered %d %s; want 400", response.StatusCode, body)
	}
	if response, _ := call(t, http.MethodGet, base+githubfake.HistoryPath, "", nil, nil); response.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET %s answered %d; want 405", githubfake.HistoryPath, response.StatusCode)
	}
	if got := branchSHA(t, base, token, "acme/widgets", "main"); got == a || got == root {
		t.Errorf("after only refused histories main is at %s, a commit of theirs; want the fake's own", got)
	}
}

// NewAncestry holds what the fake's comparison holds: a commit holds itself and each commit its
// parents hold, and no sha the history lacks; a parent the history does not hold before its
// child is left out of it.
func TestAnAncestryHoldsWhatTheComparisonHolds(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	b.add("a", "root")
	b.add("b", "a")
	b.add("x", "a")
	b.add("m", "b", "x")
	b.add("z", "root")
	b.add("n", "z", "m")
	history := githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": b.shas["n"]},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, history)
	token := mint(t, base, "acme/widgets")
	ancestry := githubfake.NewAncestry(history)
	madeUp := strings.Repeat("7", 40)
	for _, tip := range b.commits {
		for _, commit := range b.commits {
			got := ancestry.Contains(tip.SHA, commit.SHA)
			compared, _ := compareOf(t, base, token, "acme/widgets", tip.SHA, commit.SHA, "?per_page=1&page=2")
			held := compared.Status == "identical" || compared.Status == "behind"
			if want := b.reachable(tip.SHA)[commit.SHA]; got != want || held != want {
				t.Errorf("%s holding %s: Contains %t, the comparison %s; want %t", tip.Message, commit.Message, got, compared.Status, want)
			}
		}
		if ancestry.Contains(tip.SHA, madeUp) || ancestry.Contains(madeUp, tip.SHA) {
			t.Errorf("Contains answered true for %s and a sha the history lacks", tip.Message)
		}
	}
	orphan := githubfake.Commit{SHA: strings.Repeat("6", 40), Parents: []string{madeUp, b.shas["a"]}, Message: "orphan"}
	lenient := githubfake.NewAncestry(githubfake.RepositoryHistory{Commits: append(slices.Clone(b.commits), orphan)})
	if !lenient.Contains(orphan.SHA, b.shas["root"]) || lenient.Contains(orphan.SHA, madeUp) {
		t.Errorf("an ancestry of a commit naming an unknown parent holds root %t and that parent %t; want true and false",
			lenient.Contains(orphan.SHA, b.shas["root"]), lenient.Contains(orphan.SHA, madeUp))
	}
}

// In a told repository a name that is neither a whole sha nor a branch of the history is answered
// as GitHub answered such a name on cybermonklabs/legion: a comparison naming it and its ref 404
// "Not Found", a commit of it and its pull requests 422 "No commit found for SHA: <name>", which
// the server's own reads take for a branch that is not there; a whole sha the history lacks keeps
// the answer of a fake told no history, and so does a repository told no history.
func TestAToldRepositoryAnswersANameItLacksAsGitHubDoes(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	a := b.add("a", "root")
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	untold := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, githubfake.RepositoryHistory{Repository: "acme/widgets", DefaultBranch: "main", Commits: b.commits, Branches: map[string]string{"main": a}})
	token, untoldToken := mint(t, base, "acme/widgets"), mint(t, untold, "acme/widgets")
	client, untoldClient := appClient(t, base), appClient(t, untold)
	const lacking = "no-such-branch"
	outside := strings.Repeat("cd", 20)
	for _, row := range []struct {
		path    string
		status  int
		message string
	}{
		{"/compare/" + lacking + "...main", http.StatusNotFound, "Not Found"},
		{"/compare/" + a + "..." + lacking + "?per_page=1&page=2", http.StatusNotFound, "Not Found"},
		{"/compare/" + lacking + "..." + outside, http.StatusNotFound, "Not Found"},
		{"/git/ref/heads/" + lacking, http.StatusNotFound, "Not Found"},
		{"/commits/" + lacking, http.StatusUnprocessableEntity, "No commit found for SHA: " + lacking},
		{"/commits/" + lacking + "/pulls", http.StatusUnprocessableEntity, "No commit found for SHA: " + lacking},
	} {
		response, body := call(t, http.MethodGet, base+"/repos/acme/widgets"+row.path, token, nil, nil)
		if got := decode[struct {
			Message string `json:"message"`
		}](t, body).Message; response.StatusCode != row.status || got != row.message {
			t.Errorf("GET %s answered %d %s; want %d %q", row.path, response.StatusCode, body, row.status, row.message)
		}
	}
	if _, err := client.Branch(t.Context(), token, "acme", "widgets", lacking); !errors.Is(err, githubapp.ErrNoBranch) {
		t.Errorf("the server read the branch %s as %v; want ErrNoBranch", lacking, err)
	}
	if _, err := client.Ref(t.Context(), token, "acme", "widgets", lacking); !errors.Is(err, githubapp.ErrNoBranch) {
		t.Errorf("the server resolved %s as %v; want ErrNoBranch", lacking, err)
	}
	if held, err := client.CommitOnBranch(t.Context(), token, "acme", "widgets", lacking, a); !errors.Is(err, githubapp.ErrCompareNotFound) {
		t.Errorf("the server read %s holding a as %t, %v; want ErrCompareNotFound", lacking, held, err)
	}
	if tip, err := client.Ref(t.Context(), token, "acme", "widgets", "main"); err != nil || tip != a {
		t.Errorf("the server resolved main as %s, %v; want the history's tip %s", tip, err, a)
	}
	for _, path := range []string{"/commits/" + outside, "/commits/" + outside + "/pulls", "/git/commits/" + outside, "/compare/main..." + outside} {
		_, told := call(t, http.MethodGet, base+"/repos/acme/widgets"+path, token, nil, nil)
		_, before := call(t, http.MethodGet, untold+"/repos/acme/widgets"+path, untoldToken, nil, nil)
		if !bytes.Equal(told, before) {
			t.Errorf("GET %s, a whole sha the history lacks, answered %s; want the answer of a fake told no history, %s", path, told, before)
		}
	}
	held, err := client.HasCommit(t.Context(), token, "acme", "widgets", outside)
	heldBefore, errBefore := untoldClient.HasCommit(t.Context(), untoldToken, "acme", "widgets", outside)
	if held != heldBefore || (err == nil) != (errBefore == nil) {
		t.Errorf("the server read a whole sha the history lacks as held %t, %v; want the answer of a fake told no history, %t, %v", held, err, heldBefore, errBefore)
	}
	gadgetsToken := mint(t, base, "acme/gadgets")
	for _, path := range []string{"/commits/" + lacking, "/git/ref/heads/" + lacking, "/compare/" + lacking + "...main"} {
		_, told := call(t, http.MethodGet, base+"/repos/acme/gadgets"+path, gadgetsToken, nil, nil)
		_, before := call(t, http.MethodGet, untold+"/repos/acme/gadgets"+path, mint(t, untold, "acme/gadgets"), nil, nil)
		if !bytes.Equal(told, before) {
			t.Errorf("GET %s of acme/gadgets, told no history, answered %s; want the answer of a fake told none, %s", path, told, before)
		}
	}
}

// GraphQL answers a told pull request's title, author, head and base refs and head commit from the
// history, as REST does, the base of one that names none being the history's default branch, and
// lists the open ones it holds.
func TestAToldPullRequestAnswersGraphQLFromItsHistory(t *testing.T) {
	t.Parallel()
	b := newHistoryBuilder()
	b.add("root")
	b.add("a", "root")
	release := b.add("release", "root")
	p1 := b.add("p1", "release")
	q1 := b.add("q1", "a")
	mq := b.add("merge q", "a", "q1")
	open := githubfake.Pull{Number: 7, Title: "WID-7: change", Author: "bob", HeadRef: "wid-7", BaseRef: "release", Commits: []string{p1}, State: "open"}
	merged := githubfake.Pull{
		Number: 5, Title: "WID-5: change", Author: "carol", HeadRef: "wid-5", Commits: []string{q1}, State: "merged",
		MergeCommit: mq, MergedAt: historyStart.Add(time.Hour),
	}
	history := githubfake.RepositoryHistory{
		Repository: "acme/widgets", DefaultBranch: "trunk", Commits: b.commits,
		Branches: map[string]string{"trunk": mq, "release": release}, Pulls: []githubfake.Pull{open, merged},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	tellHistory(t, base, history)
	token := mint(t, base, "acme/widgets")
	type pullFields struct {
		Number      int    `json:"number"`
		Title       string `json:"title"`
		HeadRefName string `json:"headRefName"`
		BaseRefName string `json:"baseRefName"`
		HeadRefOid  string `json:"headRefOid"`
		Author      struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	const fields = "number title headRefName baseRefName headRefOid author { login }"
	got := graphQLData[struct {
		Repository struct {
			Open         pullFields `json:"open"`
			Merged       pullFields `json:"merged"`
			PullRequests struct {
				Nodes []pullFields `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { open: pullRequest(number: 7) { `+fields+` } merged: pullRequest(number: 5) { `+fields+
		` } pullRequests(states: OPEN, first: 100) { nodes { `+fields+` } } } }`)
	for _, row := range []struct {
		got  pullFields
		told githubfake.Pull
		base string
	}{{got.Repository.Open, open, open.BaseRef}, {got.Repository.Merged, merged, history.DefaultBranch}} {
		if row.got.Title != row.told.Title || row.got.HeadRefName != row.told.HeadRef || row.got.BaseRefName != row.base ||
			row.got.HeadRefOid != row.told.Commits[len(row.told.Commits)-1] || row.got.Author.Login != row.told.Author {
			t.Errorf("GraphQL answered #%d as %+v; want %q by %s from %s into %s at %s", row.told.Number, row.got, row.told.Title, row.told.Author,
				row.told.HeadRef, row.base, row.told.Commits[len(row.told.Commits)-1])
		}
	}
	if nodes := got.Repository.PullRequests.Nodes; len(nodes) != 1 || nodes[0].Number != open.Number || nodes[0].BaseRefName != open.BaseRef {
		t.Errorf("GraphQL lists the open pull requests %+v; want #%d into %s alone", nodes, open.Number, open.BaseRef)
	}
}
