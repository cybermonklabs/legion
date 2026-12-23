package githubfake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// drivenQueries are the functions of the server that make a GraphQL query's text at run time,
// which the reading of its code (servercode_test.go) cannot read whole, each with the subtest of
// TestTheFakeAnswersEachGraphQLQueryTheServerSends that sends it through the server's own code.
var drivenQueries = map[string]string{
	"internal/dispatch/githubapp.Client.FileAtRefs":                   "a file at refs",
	"internal/dispatch/cireconcile.Reconciler.queryRollups":           "the CI rollups",
	"internal/dispatch/delivery.WindowReconcile.readOpen":             "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readDirect":           "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readMergeableTargets": "the merge window",
	"cmd/dispatch.appMergeStates.MergeStates":                         "the merge states",
}

// Each GraphQL query the server sends is one the fake answers: each query whose text the server's
// code holds whole is answered, and each query the server makes, the ones it makes at run time
// among them, is sent through the server's own client and read by the server's own decoder, which
// finds in the answer what the fake holds: the copy's open heads as open pull requests at their
// seeded heads, with the reviews each head draws, a head's rollup by its check runs, the copy's
// merged heads as the merged pull requests a search of the backfill's window finds, each head's
// merge state, a repository's main and id as its REST reads answer them, and no merge queue or
// removal.
// The merge window's and the CI reconcile's passes write what they decoded to a Dispatch
// database, so those two skip without DISPATCH_TEST_DATABASE_URL.
func TestTheFakeAnswersEachGraphQLQueryTheServerSends(t *testing.T) {
	t.Parallel()
	const owner, name, repository = "acme", "widgets", "acme/widgets"
	sample := sampleOf(nil, 0, 3)
	// paged is an open head whose reviews fill more than the merge window's page of 20, and
	// reviewed one with one or two; the copy's closed head is no open pull request, and its two
	// merged heads take numbers past the search for paged and reviewed, which the merge window's
	// and the CI reconcile's subtests leave alone.
	paged, reviewed := 0, 0
	for number := 10; paged == 0 || reviewed == 0; number++ {
		switch count := githubfake.ReviewCount(githubfake.HeadSHA(repository, number)); {
		case count > 20 && paged == 0:
			paged = number
		case count > 0 && count <= 20 && reviewed == 0:
			reviewed = number
		}
		if number > 10_000 {
			t.Fatal("UNKNOWN: no head of 10,000 draws more than 20 reviews")
		}
	}
	heads := []githubfake.Head{
		{Repository: repository, Number: paged, State: "open"}, {Repository: repository, Number: reviewed, State: "open"},
		{Repository: repository, Number: 20001, State: "merged"}, {Repository: repository, Number: 20002, State: "merged"},
		{Repository: repository, Number: 9, State: "closed"},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample, Heads: heads})
	client := appClient(t, base)
	token, err := client.RepositoryToken(t.Context(), owner, name)
	if err != nil {
		t.Fatalf("mint a token of %s through the server's client: %v", repository, err)
	}
	mainSHA := branchSHA(t, base, token, repository, "main")
	_, body := call(t, http.MethodGet, base+"/repos/"+repository, token, nil, nil)
	repositoryID := decode[struct {
		ID int64 `json:"id"`
	}](t, body).ID
	// answeredAll is called at the start of a subtest and deferred: it fails t where the fake
	// answered no GraphQL query in between, or counted a request unhandled.
	answeredAll := func(t *testing.T) func() {
		t.Helper()
		before := countsOf(t, base)
		return func() {
			after := countsOf(t, base)
			if after.Unhandled != before.Unhandled {
				t.Errorf("the fake counted %d requests unhandled; want none", after.Unhandled-before.Unhandled)
			}
			if sum(after.Requests["POST /graphql"]) == sum(before.Requests["POST /graphql"]) {
				t.Error("the fake answered no GraphQL query")
			}
		}
	}

	t.Run("each query whose text the server's code holds whole", func(t *testing.T) {
		defer answeredAll(t)()
		driven := map[string]bool{}
		for _, q := range readingOf(t).queries {
			if slices.ContainsFunc(q.texts, func(text string) bool { return strings.Contains(text, hole) }) {
				if _, ok := drivenQueries[q.fn]; !ok {
					t.Errorf("%s (%s) makes a GraphQL query at run time, %q, which no subtest sends through the server's code: send it in this test and name it in drivenQueries", q.fn, q.at, q.texts)
				}
				driven[q.fn] = true
				continue
			}
			for _, text := range q.texts {
				response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]any{"query": text, "variables": variablesOf(text)}, nil)
				data := decode[struct {
					Data map[string]json.RawMessage `json:"data"`
				}](t, body).Data
				if response.StatusCode != http.StatusOK || len(data) == 0 {
					t.Errorf("the query of %s (%s) answered %d %s; want its data", q.fn, q.at, response.StatusCode, body)
				}
			}
		}
		for fn := range drivenQueries {
			if !driven[fn] {
				t.Errorf("drivenQueries names %s, which makes no GraphQL query at run time that the reading finds", fn)
			}
		}
	})

	t.Run("a file at refs", func(t *testing.T) {
		defer answeredAll(t)()
		at, err := client.FileAtRefs(t.Context(), githubapp.InstallationCredential(token), owner, name,
			[]githubapp.RefFile{{Ref: "release/v1", Path: "docs/missing.md"}, {Ref: "main", Path: "docs/notes/a.md"}})
		if err != nil {
			t.Fatalf("FileAtRefs over the fake: %v", err)
		}
		if at.Candidate != 0 || at.Commit != branchSHA(t, base, token, repository, "release/v1") || at.Content != "" ||
			at.Repository.ID != repositoryID || at.Repository.Visibility != "PUBLIC" {
			t.Errorf("FileAtRefs read %+v; want the first candidate's empty file at the commit of release/v1, in the public repository %d", at, repositoryID)
		}
	})

	t.Run("a repository's authority", func(t *testing.T) {
		defer answeredAll(t)()
		authority, err := client.RepositoryAuthority(t.Context(), githubapp.InstallationCredential(token), owner, name)
		if err != nil {
			t.Fatalf("RepositoryAuthority over the fake: %v", err)
		}
		if authority.ID != repositoryID || authority.Visibility != "PUBLIC" {
			t.Errorf("RepositoryAuthority read %+v; want the public repository %d", authority, repositoryID)
		}
	})

	t.Run("a merge-queue removal", func(t *testing.T) {
		defer answeredAll(t)()
		event, found, err := mergebotgithub.New(client).RemovalEvent(t.Context(), repository, 7, githubfake.HeadSHA(repository, 7))
		if err != nil || found {
			t.Errorf("RemovalEvent over the fake read %+v, found %t, %v; want the whole timeline read, with no removal", event, found, err)
		}
	})

	t.Run("the merge states", func(t *testing.T) {
		defer answeredAll(t)()
		want := map[string]string{strconv.Itoa(paged): "OPEN", strconv.Itoa(reviewed): "OPEN", "20001": "MERGED"}
		numbers := slices.Sorted(maps.Keys(want))
		if err := mergestate.CheckNumbers(numbers); err != nil {
			t.Fatal(err)
		}
		body, status, _, err := client.GraphQL(t.Context(), token, mergestate.Query(numbers), map[string]any{"owner": owner, "name": name})
		if err != nil || status != http.StatusOK {
			t.Fatalf("the merge-state query over the fake answered %d %s, %v; want 200", status, body, err)
		}
		answers, err := mergestate.ParseAnswer(owner, name, numbers, body)
		if err != nil {
			t.Fatalf("the merge-state decoder read the fake's answer: %v", err)
		}
		for n, state := range want {
			number, _ := strconv.Atoi(n)
			got, ok := answers[n]
			if !ok || got.State != state || got.Head != githubfake.HeadSHA(repository, number) || got.Base != "main" || got.Mergeable != "MERGEABLE" {
				t.Errorf("pull request %s read as %+v (found %t); want %s at its seeded head on main, mergeable", n, got, ok, state)
			}
		}
	})

	t.Run("the merged pull requests' search", func(t *testing.T) {
		defer answeredAll(t)()
		until := time.Now().UTC().Truncate(time.Second).Add(time.Second)
		since := until.Add(-delivery.BackfillWindow)
		search := func(from, to time.Time) map[int]delivery.FetchedPullRequest {
			found, err := delivery.SearchMergedPullRequests(t.Context(), clock.Real(), client, owner, name, []string{"legion-bot"}, from, to)
			if err != nil {
				t.Fatalf("SearchMergedPullRequests over the fake, %s..%s: %v", from, to, err)
			}
			byNumber := map[int]delivery.FetchedPullRequest{}
			for _, pull := range found {
				if _, twice := byNumber[pull.Number]; twice {
					t.Errorf("the search of %s..%s found pull request %d twice", from, to, pull.Number)
				}
				byNumber[pull.Number] = pull
			}
			return byNumber
		}
		whole := search(since, until)
		if !slices.Equal(slices.Sorted(maps.Keys(whole)), []int{20001, 20002}) {
			t.Fatalf("the search of the backfill's window found pull requests %v; want the merged heads 20001 and 20002", slices.Sorted(maps.Keys(whole)))
		}
		for number, pull := range whole {
			if pull.MergedAt == nil || pull.MergedAt.Before(since) || !pull.MergedAt.Before(until) || pull.Author != "legion-bot" {
				t.Fatalf("merged head %d read as merged at %v by %q; want a merge time in %s..%s, by the author searched", number, pull.MergedAt, pull.Author, since, until)
			}
			fetched, err := delivery.FetchPullRequest(t.Context(), clock.Real(), client, owner, name, number)
			if err != nil || fetched.MergedAt == nil || !fetched.MergedAt.Equal(*pull.MergedAt) {
				t.Errorf("the read of merged head %d alone read merged at %v, %v; want the merge time the search found, %v", number, fetched.MergedAt, err, *pull.MergedAt)
			}
		}
		middle := since.Add(until.Sub(since) / 2)
		halves := search(since, middle)
		for number := range search(middle, until) {
			if _, twice := halves[number]; twice {
				t.Errorf("both halves of the backfill's window found pull request %d", number)
			}
			halves[number] = delivery.FetchedPullRequest{}
		}
		if len(halves) != len(whole) {
			t.Errorf("the halves of the backfill's window found %d pull requests; want the %d of the whole", len(halves), len(whole))
		}
		if before := search(since.Add(-24*time.Hour), since); len(before) != 0 {
			t.Errorf("the day before the backfill's window found %v; want none, as each merged head merged inside it", slices.Sorted(maps.Keys(before)))
		}
	})

	t.Run("the merge window", func(t *testing.T) {
		database := storetest.Open(t)
		defer answeredAll(t)()
		ctx := t.Context()
		// #7 holds an approval, so the pass reads it directly; #8 is open with its mergeability
		// unread, so the pass reads that; the open list and the queue are read whatever the rows.
		// The pass has an approval check, so the open list and the direct read select its
		// settlements (approvalCheck) too.
		const approved, unread = 7, 8
		unreadHead := githubfake.HeadSHA(repository, unread)
		eventAt := time.Now().Add(-time.Hour)
		if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, delivery.PullRequestHead{
			Repo: repository, Number: unread, HeadSHA: unreadHead, HeadRef: "head-8", BaseRef: "main", State: "open",
			AttributionSource: "none", AttributionComplete: true, Title: "Pull request 8", URL: "https://github.com/" + repository + "/pull/8",
			EventAt: &eventAt, CheckedAt: &eventAt,
		}); err != nil {
			t.Fatalf("store the head of #8: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)`, repository, unread, unreadHead); err != nil {
			t.Fatalf("store #8's window facts: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
			values ($1, $2, 'alice', 1, 'APPROVED', $3, now())`, repository, approved, githubfake.HeadSHA(repository, approved)); err != nil {
			t.Fatalf("store #7's approval: %v", err)
		}
		before := countsOf(t, base)
		reconcile := delivery.NewWindowReconcile(database.Pool, client, noCIRecords{}, []string{repository}, slog.New(slog.DiscardHandler)).
			WithHeads(delivery.NewAttributor(), nil).WithMergeableReadSince(time.Now(), time.Minute).
			WithApprovalCheck(mergewindow.ApprovalCheck{Name: "approval", AppID: 1})
		if err := reconcile.Pass(ctx); err != nil {
			t.Fatalf("the merge window's pass over the fake: %v", err)
		}
		if queries := sum(countsOf(t, base).Requests["POST /graphql"]) - sum(before.Requests["POST /graphql"]); queries < 5 {
			t.Errorf("the pass sent %d GraphQL queries; want the mergeability read, the queue, the open list, the review page and the direct read", queries)
		}
		var branch, baseSHA string
		if err := database.Pool.QueryRow(ctx, `select default_branch, base_sha from merge_window_repositories where repo = $1`, repository).Scan(&branch, &baseSHA); err != nil {
			t.Fatalf("read the repository the queue's read recorded: %v", err)
		}
		if branch != "main" || baseSHA != mainSHA {
			t.Errorf("the queue's read recorded the default branch %q at %s; want main at %s, as the REST read of main answers", branch, baseSHA, mainSHA)
		}
		var directHead string
		if err := database.Pool.QueryRow(ctx, `select head_sha from pull_request_window_facts where repo = $1 and number = $2`, repository, approved).Scan(&directHead); err != nil {
			t.Fatalf("read #7's window facts: %v", err)
		}
		if want := githubfake.HeadSHA(repository, approved); directHead != want {
			t.Errorf("the direct read recorded #7 at %s; want its seeded head %s", directHead, want)
		}
		var mergeableHead *string
		if err := database.Pool.QueryRow(ctx, `select mergeable_head from pull_request_window_facts where repo = $1 and number = $2`, repository, unread).Scan(&mergeableHead); err != nil {
			t.Fatalf("read #8's mergeability: %v", err)
		}
		if mergeableHead == nil || *mergeableHead != unreadHead {
			t.Errorf("the mergeability read recorded #8 mergeable at %v; want its seeded head %s", mergeableHead, unreadHead)
		}
		// The open list's pull requests, read whole: #paged's reviews over two pages, the second
		// the review page's query.
		for _, number := range []int{paged, reviewed} {
			head := githubfake.HeadSHA(repository, number)
			var recorded string
			var reviews int
			if err := database.Pool.QueryRow(ctx, `select f.head_sha, (select count(*) from pull_request_reviews r
				where r.repo = f.repo and r.number = f.number and r.state = 'APPROVED' and r.commit_sha = f.head_sha)
				from pull_request_window_facts f where f.repo = $1 and f.number = $2`, repository, number).Scan(&recorded, &reviews); err != nil {
				t.Fatalf("read #%d's window facts: %v", number, err)
			}
			if want := githubfake.ReviewCount(head); recorded != head || reviews != want {
				t.Errorf("the open list recorded #%d at %s with %d approvals; want its seeded head %s with the %d its head draws", number, recorded, reviews, head, want)
			}
		}
	})

	t.Run("the CI rollups", func(t *testing.T) {
		database := storetest.Open(t)
		defer answeredAll(t)()
		ctx := t.Context()
		eventAt := time.Now().Add(-time.Hour)
		concluded, none := 0, 0
		for number := 1; number <= 6; number++ {
			head := githubfake.HeadSHA(repository, number)
			if sample.CheckRunCount(head) > 0 {
				concluded++
			} else {
				none++
			}
			if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, delivery.PullRequestHead{
				Repo: repository, Number: number, HeadSHA: head, HeadRef: "head", BaseRef: "main", State: "open",
				AttributionSource: "none", AttributionComplete: true, Title: "Pull request", URL: "https://github.com/" + repository + "/pull/1",
				EventAt: &eventAt, CheckedAt: &eventAt,
			}); err != nil {
				t.Fatalf("store the head of #%d: %v", number, err)
			}
		}
		if concluded == 0 || none == 0 {
			t.Fatalf("UNKNOWN: the six heads drew %d with check runs and %d with none; the test needs both", concluded, none)
		}
		var logged lockedBuffer
		reconciler := &cireconcile.Reconciler{
			Pool: database.Pool, GitHub: client, Logger: slog.New(slog.NewJSONHandler(&logged, nil)),
			Open: func() (cireconcile.Writer, error) { return noRecords{}, nil },
		}
		reconciler.Pass(ctx)
		var read map[string]any
		for line := range strings.SplitSeq(logged.String(), "\n") {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "ci reconcile start: rollups read" {
				read = entry
			}
		}
		if read == nil {
			t.Fatalf("the pass logged no read of the CI rollups: %s", logged.String())
		}
		if read["heads"] != 6.0 || read["concluded"] != float64(concluded) || read["none"] != float64(none) || read["unread"] != 0.0 || read["error"] != nil {
			t.Errorf("the pass read the rollups %v; want the 6 heads, %d concluded and %d with none, as their check runs say, none unread and no error", read, concluded, none)
		}
	})
}

// appClient is the server's GitHub client of an App the fake serves, at base.
func appClient(t *testing.T, base string) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.githubfake", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	return client
}

// branchSHA is the commit the fake's REST read of branch answers, as the server reads a branch's
// commit.
func branchSHA(t *testing.T, base, token, repository, branch string) string {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/"+repository+"/commits/"+url.PathEscape(branch), token, nil, http.Header{"Accept": {"application/vnd.github.sha"}})
	if response.StatusCode != http.StatusOK || !wholeSHA.Match(body) {
		t.Fatalf("the commit of %s answered %d %q", branch, response.StatusCode, body)
	}
	return string(body)
}

// variableDefinition is one variable a query defines: its name and its type's name.
var variableDefinition = regexp.MustCompile(`\$(\w+)\s*:\s*\[?(\w+)`)

// variablesOf is a value of each variable text defines: the repository acme/widgets, pull request
// 7, a search of its merged pull requests, and of every other variable a value of its type.
func variablesOf(text string) map[string]any {
	header, _, _ := strings.Cut(text, "{")
	variables := map[string]any{}
	for _, match := range variableDefinition.FindAllStringSubmatch(header, -1) {
		switch name, kind := match[1], match[2]; {
		case name == "owner":
			variables[name] = "acme"
		case name == "name" || name == "repo":
			variables[name] = "widgets"
		case name == "q":
			variables[name] = "repo:acme/widgets is:pr is:merged"
		case kind == "Int":
			variables[name] = 7
		case kind == "GitObjectID":
			variables[name] = headSHA
		default:
			variables[name] = "cursor"
		}
	}
	return variables
}

// noCIRecords is a CI bucket that holds no record, which the merge window reads beside GitHub.
type noCIRecords struct{}

func (noCIRecords) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return cistore.State{}, false, nil
}

// noRecords is a CI record writer whose bucket holds no record and takes every write: the CI
// reconcile then reads each head's rollup from GitHub, which is what this test reads.
type noRecords struct{}

func (noRecords) RecordRuns(context.Context, []contracts.CIObservation) (bool, error) {
	return true, nil
}
func (noRecords) RecordSuite(context.Context, contracts.CIObservation) (bool, error) {
	return true, nil
}
func (noRecords) RecordStatus(context.Context, contracts.StatusObservation) (bool, error) {
	return true, nil
}
func (noRecords) CarriesHead(string, string, string, string) (cistore.Carriage, error) {
	return cistore.Carriage{}, nil
}
func (noRecords) ReadHead(string, string, string, string) (cistore.HeadRecord, error) {
	return cistore.HeadRecord{}, nil
}
func (noRecords) ReadHeadFromLeader(string, string, string, string) (cistore.HeadRecord, error) {
	return cistore.HeadRecord{}, nil
}
func (noRecords) HasRecord(context.Context, string, string, string, string) (bool, time.Time, error) {
	return false, time.Time{}, nil
}
func (noRecords) MaxAge() (time.Duration, error) { return time.Hour, nil }
func (noRecords) ReadMarks(context.Context, time.Time, time.Time, cistore.MarksCursor) (cistore.Marks, error) {
	return cistore.Marks{}, nil
}
func (noRecords) VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error) {
	return nil, nil
}
func (noRecords) MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, nil
}
func (noRecords) MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, nil
}
func (noRecords) DoneVerifying(context.Context, contracts.CIHead, uint64) error { return nil }
func (noRecords) RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error) {
	return 0, 0, nil
}
func (noRecords) ClearVerifyStop(context.Context, contracts.CIHead, cistore.VerifyStop, int64) (bool, error) {
	return false, nil
}
func (noRecords) ReadRequests(context.Context) ([]contracts.CIReadRequest, error) { return nil, nil }
func (noRecords) DoneReading(context.Context, contracts.CIHead, uint64) error     { return nil }

// lockedBuffer is a log the pass writes and the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
