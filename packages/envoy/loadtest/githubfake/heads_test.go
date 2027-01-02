package githubfake_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

var (
	openHead   = githubfake.Head{Repository: "acme/widgets", Number: 3, SHA: "3333333333333333333333333333333333333333", State: "open"}
	mergedHead = githubfake.Head{Repository: "acme/widgets", Number: 4, SHA: "4444444444444444444444444444444444444444", State: "merged"}
	closedHead = githubfake.Head{Repository: "acme/widgets", Number: 8, SHA: "8888888888888888888888888888888888888888", State: "closed"}
	bareHead   = githubfake.Head{Repository: "acme/widgets", Number: 6, State: "open"}
)

type repositoryAnswer struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

type pullAnswer struct {
	ID             int64      `json:"id"`
	Title          string     `json:"title"`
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
		SHA  string           `json:"sha"`
		Repo repositoryAnswer `json:"repo"`
	} `json:"head"`
	Base struct {
		SHA  string           `json:"sha"`
		Repo repositoryAnswer `json:"repo"`
	} `json:"base"`
}

func pullOf(t *testing.T, base, token string, number int) pullAnswer {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/pulls/"+strconv.Itoa(number), token, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET pulls/%d answered %d %s", number, response.StatusCode, body)
	}
	return decode[pullAnswer](t, body)
}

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

// GitHub's ids of a pull request and of its repository are the ones a listed head holds, the same
// in each answer that names them, so a Dispatch that reads the pull request keeps its row's. The
// repository's id is one for all its pull requests, and a mint that names it selects it. A pull
// request is based on the default branch's commit, and asks for a review only where it has none.
func TestTheFakeAnswersAPullRequestWithTheIDsItsHeadHolds(t *testing.T) {
	t.Parallel()
	const repositoryID, pullID = 5_000_000_001, 5_000_000_003
	held, other := openHead, githubfake.Head{Repository: "acme/widgets", Number: 7, State: "open"}
	held.IssueKey, held.RepositoryID, held.PullRequestID = "WORK-3", repositoryID, pullID
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Heads: []githubfake.Head{held, other}})
	token := mint(t, base, "acme/widgets")
	repository := repositoryAnswer{ID: repositoryID, FullName: "acme/widgets"}
	_, body := call(t, http.MethodGet, base+"/repos/acme/widgets", token, nil, nil)
	if got := decode[repositoryAnswer](t, body); got != repository {
		t.Errorf("the repository answers %+v; want %+v", got, repository)
	}
	installation := strconv.FormatInt(installationOf(t, base, "acme/widgets"), 10)
	_, body = call(t, http.MethodPost, base+"/app/installations/"+installation+"/access_tokens", appJWT, map[string]any{"repository_ids": []int64{repositoryID}}, nil)
	if minted := decode[struct {
		Repositories []repositoryAnswer `json:"repositories"`
	}](t, body); !slices.Equal(minted.Repositories, []repositoryAnswer{repository}) {
		t.Errorf("a mint for the repository %d answers %s; want a token of it alone", repositoryID, body)
	}
	tip := branchSHA(t, base, token, "acme/widgets", "main")
	answered := pullOf(t, base, token, held.Number)
	if id, pull, title := held.Identity(); answered.Base.Repo.ID != id || answered.ID != pull || answered.Title != title ||
		title != "WORK-3: Pull request 3" || tip != githubfake.BranchSHA("acme/widgets", "main") {
		t.Errorf("GET pulls/%d answers %+v on main at %s; want the ids %d and %d and the title %q that a delivery of it sends, on main at %s",
			held.Number, answered, tip, id, pull, title, githubfake.BranchSHA("acme/widgets", "main"))
	}
	for _, want := range []struct {
		number   int
		id       int64
		requests int
	}{{held.Number, pullID, 0}, {other.Number, githubfake.PullRequestID("acme/widgets", other.Number), 1}} {
		if got := pullOf(t, base, token, want.number); got.ID != want.id || got.Head.Repo != repository || got.Base.Repo != repository || got.Base.SHA != tip {
			t.Errorf("GET pulls/%d answers %+v; want the id %d, of %+v, based on %s", want.number, got, want.id, repository, tip)
		}
		type identity struct {
			ID         string `json:"fullDatabaseId"`
			BaseRefOid string `json:"baseRefOid"`
			Repository struct {
				ID         string `json:"fullDatabaseId"`
				DatabaseID int64  `json:"databaseId"`
			} `json:"repository"`
			ReviewRequests struct {
				TotalCount int `json:"totalCount"`
			} `json:"reviewRequests"`
		}
		got := graphQLData[struct {
			Repository struct {
				PullRequest identity `json:"pullRequest"`
			} `json:"repository"`
		}](t, base, token, fmt.Sprintf(`{ repository(owner: "acme", name: "widgets") { pullRequest(number: %d) {
			fullDatabaseId baseRefOid repository { fullDatabaseId databaseId } reviewRequests { totalCount } } } }`, want.number)).Repository.PullRequest
		wanted := identity{ID: strconv.FormatInt(want.id, 10), BaseRefOid: tip}
		wanted.Repository.ID, wanted.Repository.DatabaseID, wanted.ReviewRequests.TotalCount = strconv.FormatInt(repositoryID, 10), repositoryID, want.requests
		if got != wanted {
			t.Errorf("GraphQL's pull request %d is %+v; want %+v", want.number, got, wanted)
		}
	}
	_, body = call(t, http.MethodGet, base+"/repos/acme/widgets/pulls?head=acme:head-3&state=open", token, nil, nil)
	if listed := decode[[]pullAnswer](t, body); len(listed) != 1 || listed[0].ID != pullID {
		t.Errorf("the open pull requests of the branch head-3 are %s; want pull request 3 alone", body)
	}
}

// A merge the fake is told of closes its pull request as merged, at its time, by its author and
// with its labels, as the server's own read of a pull request (delivery.FetchPullRequest) and its
// population rule (delivery.IsPopulationPR) read it; the pull request leaves the open list, and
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
	raw := delivery.RawPullRequest{Repo: "acme/widgets", Number: openHead.Number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: at}
	if member, err := delivery.IsPopulationPR(raw, settings); err != nil || !member {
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
		compared := decode[struct {
			Status    string `json:"status"`
			MergeBase struct {
				SHA string `json:"sha"`
			} `json:"merge_base_commit"`
		}](t, body)
		want := map[string]string{"identical": to, "behind": to, "ahead": from, "diverged": githubfake.BranchSHA("acme/widgets", "main")}[compared.Status]
		if compared.MergeBase.SHA != want {
			t.Errorf("compare %s...%s, %s, names the merge base %s; want %s", from, to, compared.Status, compared.MergeBase.SHA, want)
		}
		return compared.Status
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
// commit and a closed one closed. A head holds the id of the repository its row names: the pull
// request's own, but of a fork's row of its parent's pull request the head's.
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
	if _, err := database.Pool.Exec(t.Context(), `
		update pull_request_heads h set pull_request_id = 5000000000 + h.number, pull_repository_id = ids.pull,
			held_repository_id = ids.held, read_via = ids.via
		from (values (4321, 5000000001, null, null), (4322, 5000000009, 5000000001, null),
			(4323, 5000000001, 5000000009, 'acme/fork')) ids(number, pull, held, via)
		where h.number = ids.number`); err != nil {
		t.Fatalf("give three heads GitHub's ids: %v", err)
	}
	pg := filepath.Join(t.TempDir(), "pg")
	if err := os.WriteFile(pg, []byte(database.Pool.Config().ConnString()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command, err := githubfake.ParseCommand(t.Context(), []string{"-latency", "0", "-repos", "acme/widgets", "-pg-file", pg})
	if err != nil {
		t.Fatalf("ParseCommand -pg-file: %v", err)
	}
	states, ids := map[string]int{}, map[int][2]int64{}
	for _, head := range command.Options.Heads {
		states[head.State]++
		if head.RepositoryID != 0 || head.PullRequestID != 0 {
			ids[head.Number] = [2]int64{head.RepositoryID, head.PullRequestID}
		}
		if len(head.SHA) != 40 || head.Repository != "acme/widgets" {
			t.Fatalf("the command read the head %+v; want acme/widgets at a whole commit", head)
		}
	}
	if states["open"] != 5000 || states["merged"] != 1000 || states["closed"] != 500 || len(states) != 3 {
		t.Fatalf("the command read the heads %v; want 5000 open, 1000 merged and 500 closed", states)
	}
	if want := map[int][2]int64{4321: {5000000001, 5000004321}, 4322: {5000000001, 5000004322}, 4323: {5000000001, 5000004323}}; !maps.Equal(ids, want) {
		t.Errorf("the command read the repositories' and the pull requests' ids %v; want %v", ids, want)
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
