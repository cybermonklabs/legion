package githubfake_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// The heads of acme/widgets the tests of this file serve: #3 open, #4 merged and #8 closed, each at
// a commit of its own that is no HeadSHA, as a clone's head of production is, and #6 open at no
// listed commit.
var (
	openHead   = githubfake.Head{Repository: "acme/widgets", Number: 3, SHA: "3333333333333333333333333333333333333333", State: "open"}
	mergedHead = githubfake.Head{Repository: "acme/widgets", Number: 4, SHA: "4444444444444444444444444444444444444444", State: "merged"}
	closedHead = githubfake.Head{Repository: "acme/widgets", Number: 8, SHA: "8888888888888888888888888888888888888888", State: "closed"}
	bareHead   = githubfake.Head{Repository: "acme/widgets", Number: 6, State: "open"}
)

// pullAnswer is what the server reads of GET /repos/{owner}/{repo}/pulls/{number}.
type pullAnswer struct {
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	User           struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// pullOf is the fake's REST answer for pull request number of acme/widgets.
func pullOf(t *testing.T, base, token string, number int) pullAnswer {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/pulls/"+strconv.Itoa(number), token, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET pulls/%d answered %d %s", number, response.StatusCode, body)
	}
	return decode[pullAnswer](t, body)
}

// graphQLData is the data of the fake's answer to query, which must be answered.
func graphQLData[T any](t *testing.T, base, token, query string) T {
	t.Helper()
	response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]string{"query": query}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the query %s answered %d %s", query, response.StatusCode, body)
	}
	return decode[struct {
		Data T `json:"data"`
	}](t, body).Data
}

// Each listed head's pull request is answered at the commit the heads list for it, in its REST
// read, its commits' page and its GraphQL reads, the open list's included, and in the state they
// list it in, a closed head closed; a pull request the heads do not list is open at HeadSHA.
func TestTheFakeAnswersEachPullRequestAtTheHeadItsHeadsList(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Heads: []githubfake.Head{openHead, mergedHead, closedHead, bareHead}})
	token := mint(t, base, "acme/widgets")
	for _, want := range []struct {
		number            int
		head, rest, graph string
	}{
		{3, openHead.SHA, "open", "OPEN"}, {4, mergedHead.SHA, "closed", "MERGED"}, {8, closedHead.SHA, "closed", "CLOSED"},
		{6, githubfake.HeadSHA("acme/widgets", 6), "open", "OPEN"}, {9, githubfake.HeadSHA("acme/widgets", 9), "open", "OPEN"},
	} {
		if got := pullOf(t, base, token, want.number); got.Head.SHA != want.head || got.State != want.rest {
			t.Errorf("GET pulls/%d answers %s at the head %s; want %s at %s", want.number, got.State, got.Head.SHA, want.rest, want.head)
		}
		_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/pulls/"+strconv.Itoa(want.number)+"/commits?per_page=1", token, nil, nil)
		if commits := decode[[]struct {
			SHA string `json:"sha"`
		}](t, body); len(commits) != 1 || commits[0].SHA != want.head {
			t.Errorf("GET pulls/%d/commits answers %+v; want its head %s", want.number, commits, want.head)
		}
		pull := graphQLData[struct {
			Repository struct {
				PullRequest struct {
					HeadRefOid string `json:"headRefOid"`
					State      string `json:"state"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}](t, base, token, fmt.Sprintf(`{ repository(owner: "acme", name: "widgets") { pullRequest(number: %d) { headRefOid state } } }`, want.number))
		if got := pull.Repository.PullRequest; got.HeadRefOid != want.head || got.State != want.graph {
			t.Errorf("GraphQL's pull request %d is %s at %s; want %s at %s", want.number, got.State, got.HeadRefOid, want.graph, want.head)
		}
	}
	open := graphQLData[struct {
		Repository struct {
			PullRequests struct {
				Nodes []struct {
					Number int    `json:"number"`
					Head   string `json:"headRefOid"`
				} `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { pullRequests(states: OPEN, first: 100) { nodes { number headRefOid } } } }`)
	if nodes := open.Repository.PullRequests.Nodes; len(nodes) != 2 || nodes[0].Number != 3 || nodes[0].Head != openHead.SHA || nodes[1].Number != 6 {
		t.Errorf("acme/widgets lists the open pull requests %+v; want #3 at %s and #6", nodes, openHead.SHA)
	}
}

// A merge the fake is told of closes its pull request as merged, at its time, by its author and
// with its labels, as the server's own read of a pull request (delivery.FetchPullRequest) and its
// population rule (delivery.IsPopulationPR) read it; the pull request leaves the open list, a
// search of merged pull requests by its author finds it and one by another author does not, and
// the default branch moves to its merge commit. A merge with no author is refused.
func TestAMergeTheFakeIsToldOfIsMergedByItsAuthor(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Heads: []githubfake.Head{openHead, mergedHead}})
	client := appClient(t, base)
	before, err := delivery.FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", openHead.Number)
	if err != nil || before.MergedAt != nil {
		t.Fatalf("before the merge the server read #3 merged at %v, %v; want it open", before.MergedAt, err)
	}
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	told := githubfake.Merge{Repository: "acme/widgets", Number: openHead.Number, Author: "alice", Labels: []string{"non-task"}, MergedAt: at}
	if err := githubfake.TellMerge(t.Context(), testClient, base, told); err != nil {
		t.Fatalf("TellMerge: %v", err)
	}
	fetched, err := delivery.FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", openHead.Number)
	if err != nil {
		t.Fatalf("FetchPullRequest after the merge: %v", err)
	}
	if fetched.MergedAt == nil || !fetched.MergedAt.Equal(at) || fetched.Author != "alice" || !slices.Equal(fetched.Labels, []string{"non-task"}) ||
		fetched.MergeCommitSHA == nil || *fetched.MergeCommitSHA != githubfake.MergeCommitSHA("acme/widgets", openHead.Number) {
		t.Errorf("the server read the merged #3 as merged at %v by %q with labels %v at %v; want merged at %s by alice with non-task at %s",
			fetched.MergedAt, fetched.Author, fetched.Labels, fetched.MergeCommitSHA, at, githubfake.MergeCommitSHA("acme/widgets", openHead.Number))
	}
	settings := delivery.DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"alice"}}
	window := delivery.TimeWindow{Start: at.Add(-time.Hour), End: at.Add(time.Hour)}
	raw := delivery.RawPullRequest{Repo: "acme/widgets", Number: openHead.Number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: at}
	if member, err := delivery.IsPopulationPR(raw, settings, window); err != nil || !member {
		t.Errorf("the server's population rule read the merged #3 as a member %t, %v; want a member", member, err)
	}
	token := mint(t, base, "acme/widgets")
	open := graphQLData[struct {
		Repository struct {
			PullRequests struct {
				TotalCount int `json:"totalCount"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { pullRequests(states: OPEN, first: 100) { totalCount } } }`)
	if open.Repository.PullRequests.TotalCount != 0 {
		t.Errorf("acme/widgets lists %d open pull requests after #3 merged; want none", open.Repository.PullRequests.TotalCount)
	}
	for _, author := range []string{"alice", "bob"} {
		found, err := delivery.SearchMergedPullRequests(t.Context(), clock.Real(), client, "acme", "widgets", []string{author}, at.Add(-time.Minute), at.Add(time.Minute))
		if err != nil {
			t.Fatalf("SearchMergedPullRequests by %s: %v", author, err)
		}
		numbers := []int{}
		for _, pull := range found {
			numbers = append(numbers, pull.Number)
		}
		if want := map[string][]int{"alice": {openHead.Number}, "bob": {}}[author]; !slices.Equal(numbers, want) {
			t.Errorf("the search of merged pull requests by %s around the merge found %v; want %v", author, numbers, want)
		}
	}
	if tip := branchSHA(t, base, token, "acme/widgets", "main"); tip != githubfake.MergeCommitSHA("acme/widgets", openHead.Number) {
		t.Errorf("main is at %s after the merge; want its merge commit %s", tip, githubfake.MergeCommitSHA("acme/widgets", openHead.Number))
	}
	if err := githubfake.TellMerge(t.Context(), testClient, base, githubfake.Merge{Repository: "acme/widgets", Number: 7, MergedAt: at}); err == nil {
		t.Error("TellMerge of a merge with no author was taken; want the fake's refusal")
	}
}

// The fake's comparison answers from where the heads put each commit: the default branch holds a
// merged head, its merge commit and a commit the heads do not name, and no open head, as the
// server's CommitOnBranch reads it, and an open head holds main, which it branched from, so the
// merge-group cancel pass (compare/<head>...<base>, merged where ahead or identical) reads it
// unmerged; once the fake is told of a merge, main holds that head too and is ahead of it, and the
// later merge commit holds the earlier one (delivery's CommitHolds reads compare/<deploy
// commit>...<merge commit>), while two open heads diverge.
func TestTheFakeComparesCommitsByWhereItsHeadsPutThem(t *testing.T) {
	t.Parallel()
	other := githubfake.Head{Repository: "acme/widgets", Number: 5, SHA: "5555555555555555555555555555555555555555", State: "open"}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Heads: []githubfake.Head{openHead, mergedHead, other}})
	client := appClient(t, base)
	token := mint(t, base, "acme/widgets")
	onMain := func(sha string) bool {
		t.Helper()
		held, err := client.CommitOnBranch(t.Context(), token, "acme", "widgets", "main", sha)
		if err != nil {
			t.Fatalf("CommitOnBranch(main, %s): %v", sha, err)
		}
		return held
	}
	status := func(from, to string) string {
		t.Helper()
		_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/compare/"+url.PathEscape(from)+"..."+url.PathEscape(to)+"?per_page=1&page=2", token, nil, nil)
		return decode[struct {
			Status string `json:"status"`
		}](t, body).Status
	}
	merged4 := githubfake.MergeCommitSHA("acme/widgets", mergedHead.Number)
	for _, row := range []struct {
		sha  string
		want bool
	}{{mergedHead.SHA, true}, {merged4, true}, {headSHA, true}, {openHead.SHA, false}, {other.SHA, false}} {
		if got := onMain(row.sha); got != row.want {
			t.Errorf("before any merge the server read main holding %s %t; want %t", row.sha, got, row.want)
		}
	}
	if got := status(openHead.SHA, other.SHA); got != "diverged" {
		t.Errorf("two open heads compare %q; want diverged", got)
	}
	if got := status(openHead.SHA, branchSHA(t, base, token, "acme/widgets", "main")); got != "behind" {
		t.Errorf("an open head and main compare %q; want behind: main is behind the head that branched from it", got)
	}
	if err := githubfake.TellMerge(t.Context(), testClient, base, githubfake.Merge{Repository: "acme/widgets", Number: openHead.Number, Author: "alice", MergedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("TellMerge: %v", err)
	}
	merged3 := githubfake.MergeCommitSHA("acme/widgets", openHead.Number)
	if !onMain(openHead.SHA) || !onMain(merged3) || onMain(other.SHA) {
		t.Errorf("after #3 merged the server read main holding #3's head %t, its merge commit %t and the open #5 %t; want true, true and false",
			onMain(openHead.SHA), onMain(merged3), onMain(other.SHA))
	}
	for _, row := range []struct{ from, to, want string }{
		{merged3, merged4, "behind"},
		{merged4, merged3, "ahead"},
		{merged3, merged3, "identical"},
		{openHead.SHA, branchSHA(t, base, token, "acme/widgets", "main"), "ahead"},
	} {
		if got := status(row.from, row.to); got != row.want {
			t.Errorf("compare %s...%s answered %q; want %q", row.from, row.to, got, row.want)
		}
	}
}

// A fragment on a type its object is not is checked against that type: a field the type holds is
// answered, by dropping the fragment, and a field it does not hold, or a type the fake does not
// hold, is a query the fake cannot answer, which it answers 501 and counts unhandled. The merge
// queue's two event types, one of them never answered as a timeline's item, are both held. An
// object of a ref and a path (main:CODEOWNERS) is a file, a Blob, as GitHub answers it, and one of
// a ref alone its commit.
func TestAFragmentIsCheckedAgainstItsType(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	token := mint(t, base, "acme/widgets")
	for _, row := range []struct {
		query    string
		answered bool
	}{
		{`{ repository(owner: "acme", name: "widgets") { a: object(expression: "main:CODEOWNERS") { __typename ... on Blob { text isTruncated isBinary } } } }`, true},
		{`{ repository(owner: "acme", name: "widgets") { a: object(expression: "main:CODEOWNERS") { __typename ... on Blob { owners } } } }`, false},
		{`{ repository(owner: "acme", name: "widgets") { a: object(expression: "main:CODEOWNERS") { __typename ... on Tree { entries { name } } } } }`, false},
		{`{ repository(owner: "acme", name: "widgets") { pullRequest(number: 7) { timelineItems(last: 1) { nodes { __typename ... on AddedToMergeQueueEvent { createdAt } ... on RemovedFromMergeQueueEvent { createdAt } } } } } }`, true},
		{`{ repository(owner: "acme", name: "widgets") { pullRequest(number: 7) { timelineItems(last: 1) { nodes { __typename ... on AddedToMergeQueueEvent { enqueuer } } } } } }`, false},
	} {
		before := countsOf(t, base).Unhandled
		response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]string{"query": row.query}, nil)
		unhandled := countsOf(t, base).Unhandled - before
		if answered := response.StatusCode == http.StatusOK && unhandled == 0; answered != row.answered {
			t.Errorf("the query %s answered %d %s and counted %d unhandled; want answered %t", row.query, response.StatusCode, body, unhandled, row.answered)
		}
	}
	objects := graphQLData[struct {
		Repository struct {
			File struct {
				Typename string `json:"__typename"`
			} `json:"file"`
			Commit struct {
				Typename string `json:"__typename"`
			} `json:"commit"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { file: object(expression: "main:CODEOWNERS") { __typename } commit: object(expression: "main") { __typename } } }`)
	if got := objects.Repository; got.File.Typename != "Blob" || got.Commit.Typename != "Commit" {
		t.Errorf("object(expression:) answers main:CODEOWNERS as a %q and main as a %q; want a Blob and a Commit", got.File.Typename, got.Commit.Typename)
	}
}

// The command reads the copy's open, closed and merged heads from the copy's database (-pg-file),
// each at its commit, however many it holds: 6,500 rows here, past the 1 MB a ConfigMap of their
// list can hold (about 4,500 heads); the fake it serves lists the open ones, answers each at its
// commit and a closed one closed.
func TestTheCommandReadsTheCopysHeadsFromItsDatabase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, state)
		select 'acme/widgets', n, md5(n::text) || substr(md5('x' || n), 1, 8),
			case when n <= 5000 then 'open' when n <= 6000 then 'merged' else 'closed' end
		from generate_series(1, 6500) n`); err != nil {
		t.Fatalf("seed pull_request_heads: %v", err)
	}
	pg := filepath.Join(t.TempDir(), "pg")
	if err := os.WriteFile(pg, []byte(database.Pool.Config().ConnString()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command, err := githubfake.ParseCommand(t.Context(), []string{"-latency", "0", "-repos", "acme/widgets", "-pg-file", pg})
	if err != nil {
		t.Fatalf("ParseCommand -pg-file: %v", err)
	}
	states := map[string]int{}
	for _, head := range command.Options.Heads {
		states[head.State]++
		if len(head.SHA) != 40 || head.Repository != "acme/widgets" {
			t.Fatalf("the command read the head %+v; want acme/widgets at a whole commit", head)
		}
	}
	if states["open"] != 5000 || states["merged"] != 1000 || states["closed"] != 500 || len(states) != 3 {
		t.Fatalf("the command read the heads %v; want 5000 open, 1000 merged and 500 closed", states)
	}
	var sha string
	if err := database.Pool.QueryRow(t.Context(), `select head_sha from pull_request_heads where number = 4321`).Scan(&sha); err != nil {
		t.Fatal(err)
	}
	base := serve(t, command.Options)
	token := mint(t, base, "acme/widgets")
	open := graphQLData[struct {
		Repository struct {
			PullRequests struct {
				TotalCount int `json:"totalCount"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}](t, base, token, `{ repository(owner: "acme", name: "widgets") { pullRequests(states: OPEN, first: 1) { totalCount } } }`)
	if open.Repository.PullRequests.TotalCount != 5000 {
		t.Errorf("acme/widgets lists %d open pull requests; want the copy's 5000", open.Repository.PullRequests.TotalCount)
	}
	if got := pullOf(t, base, token, 4321).Head.SHA; got != sha {
		t.Errorf("pull request 4321 is answered at %s; want the copy's head %s", got, sha)
	}
	if merged := pullOf(t, base, token, 5500); !merged.Merged {
		t.Errorf("pull request 5500, merged in the copy, is answered %+v; want merged", merged)
	}
	if closed := pullOf(t, base, token, 6250); closed.State != "closed" || closed.Merged {
		t.Errorf("pull request 6250, closed in the copy, is answered %+v; want closed and not merged", closed)
	}
}
