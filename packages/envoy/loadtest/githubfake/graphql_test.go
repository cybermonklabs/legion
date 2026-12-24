package githubfake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

var drivenQueries = map[string]string{
	"cmd/dispatch.appMergeStates.MergeStates":                          "the merge states",
	"internal/dispatch/cireconcile.Reconciler.queryRollups":            "the CI rollups",
	"internal/dispatch/delivery.WindowReconcile.nextWindowReviewPage":  "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readCodeOwnersFile":    "a CODEOWNERS file",
	"internal/dispatch/delivery.WindowReconcile.readDirect":            "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readMergeableTargets":  "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readOpen":              "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readQueue":             "the merge window",
	"internal/dispatch/delivery.windowQueueEventAt":                    "a merge-queue event's time",
	"internal/dispatch/githubapp.Client.FileAtRefs":                    "a file at refs",
	"internal/dispatch/githubapp.Client.RepositoryAuthority":           "a repository's authority",
	"internal/dispatch/githubapp.Client.StatusContextJSON":             "a status context",
	"internal/dispatch/mergebot/mergebotgithub.Reads.OpenPullRequests": "the merge bot's open pull requests",
	"internal/dispatch/mergebot/mergebotgithub.Reads.RemovalEvent":     "a merge-queue removal",
}

// Each GraphQL query the server sends is one the fake answers: each query the server's code makes,
// the ones it makes at run time among them, is sent through the server's own client and read by
// the server's own decoder, or, where no decoder is reachable from here, read for the fields its
// decoder reads, which finds in the answer what the fake holds: the copy's open heads as open pull
// requests at their seeded heads, with the reviews each head draws and the merge-bot check the REST
// read of each head finds, a head's rollup by its check runs, each head's merge state, a
// repository's main and id as its REST reads answer them, an empty file at each path, and no merge
// queue, queue event, removal or commit status.
// The merge window's and the CI reconcile's passes write what they decoded to a Dispatch
// database, so those two skip without DISPATCH_TEST_DATABASE_URL.
func TestTheFakeAnswersEachGraphQLQueryTheServerSends(t *testing.T) {
	t.Parallel()
	const owner, name, repository = "acme", "widgets", "acme/widgets"
	sample := sampleOf(nil, 0, 3)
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

	t.Run("each query the server's code makes", func(t *testing.T) {
		found := map[string]bool{}
		for _, q := range readingOf(t).queries {
			found[q.fn] = true
			if _, ok := drivenQueries[q.fn]; !ok {
				t.Errorf("%s (%s) makes the GraphQL query %q, which no subtest sends through the server's code and reads as its decoder does: send it in this test and name it in drivenQueries", q.fn, q.at, q.texts)
			}
		}
		for fn := range drivenQueries {
			if !found[fn] {
				t.Errorf("drivenQueries names %s, which makes no GraphQL query that the reading finds", fn)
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

	t.Run("the merge bot's open pull requests", func(t *testing.T) {
		defer answeredAll(t)()
		reads := mergebotgithub.New(client)
		open, err := reads.OpenPullRequests(t.Context(), repository)
		if err != nil {
			t.Fatalf("OpenPullRequests, the query MergeBotOpenPullRequests, over the fake: %v", err)
		}
		var numbers []int
		for _, head := range open {
			numbers = append(numbers, head.Number)
			check, err := reads.MergeBotCheck(t.Context(), repository, head.Head)
			if err != nil {
				t.Fatalf("MergeBotCheck of #%d over the fake: %v", head.Number, err)
			}
			if want := githubfake.HeadSHA(repository, head.Number); head.Head != want || !head.Read || head.Check != check {
				t.Errorf("MergeBotOpenPullRequests read #%d as %+v; want it at its seeded head %s, with its merge-bot check read as %q, as the REST read of that head finds", head.Number, head, want, check)
			}
		}
		if want := slices.Sorted(slices.Values([]int{paged, reviewed})); !slices.Equal(slices.Sorted(slices.Values(numbers)), want) {
			t.Errorf("MergeBotOpenPullRequests listed the pull requests %v; want the open heads %v", numbers, want)
		}
	})

	t.Run("a status context", func(t *testing.T) {
		defer answeredAll(t)()
		const fn, statusContext = "internal/dispatch/githubapp.Client.StatusContextJSON", "ci"
		head := githubfake.HeadSHA(repository, reviewed)
		body, status, err := client.StatusContextJSON(t.Context(), token, owner, name, head, statusContext)
		if err != nil || status != http.StatusOK {
			t.Fatalf("%s over the fake answered %d %s, %v; want 200", fn, status, body, err)
		}
		if data := decode[struct {
			Data *struct {
				Repository *struct {
					Object *struct {
						Status *struct{} `json:"status"`
					} `json:"object"`
				} `json:"repository"`
			} `json:"data"`
		}](t, body).Data; data == nil || data.Repository == nil || data.Repository.Object == nil || data.Repository.Object.Status != nil {
			t.Errorf("%s's query read %s; want the commit %s, with no status, as the fake holds none", fn, body, head)
		}
		answers, err := cievents.Readers()[contracts.GithubStatusKind](t.Context(), client, token,
			lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: repository, HeadSHA: head, Name: statusContext})
		if err != nil || len(answers) != 1 || answers[0].Status != http.StatusOK {
			t.Fatalf("the CI repair's status reader, over %s, answered %+v, %v; want one answer of 200", fn, answers, err)
		}
		if read, err := contracts.DecodeStatusListAnswer(answers[0].Body); err != nil || len(read.Statuses) != 0 {
			t.Errorf("the CI repair's status reader read %s as %+v, %v; want no status", answers[0].Body, read, err)
		}
	})

	t.Run("a merge-queue event's time", func(t *testing.T) {
		defer answeredAll(t)()
		const fn = "internal/dispatch/delivery.windowQueueEventAt"
		text := queryOf(t, fn)
		for _, item := range []string{"ADDED_TO_MERGE_QUEUE_EVENT", "REMOVED_FROM_MERGE_QUEUE_EVENT"} {
			body, status, _, err := client.GraphQL(t.Context(), token, text, map[string]any{"owner": owner, "repo": name, "number": paged, "type": item})
			if err != nil || status != http.StatusOK {
				t.Fatalf("%s's query over the fake answered %d %s, %v; want 200", fn, status, body, err)
			}
			data := decode[struct {
				Data *struct {
					Repository *struct {
						PullRequest *struct {
							Timeline *struct {
								Nodes []struct {
									Type      string    `json:"__typename"`
									CreatedAt time.Time `json:"createdAt"`
								} `json:"nodes"`
							} `json:"timelineItems"`
						} `json:"pullRequest"`
					} `json:"repository"`
				} `json:"data"`
			}](t, body).Data
			if data == nil || data.Repository == nil || data.Repository.PullRequest == nil || data.Repository.PullRequest.Timeline == nil ||
				data.Repository.PullRequest.Timeline.Nodes == nil || len(data.Repository.PullRequest.Timeline.Nodes) != 0 {
				t.Errorf("%s's query of #%d's last %s read %s; want #%d's timeline, which holds no merge-queue event", fn, paged, item, body, paged)
			}
		}
	})

	t.Run("a CODEOWNERS file", func(t *testing.T) {
		defer answeredAll(t)()
		const fn = "internal/dispatch/delivery.WindowReconcile.readCodeOwnersFile"
		paths := []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}
		variables := map[string]any{"owner": owner, "name": name, "root": mainSHA}
		for i, path := range paths {
			variables[string(rune('a'+i))] = mainSHA + ":" + path
		}
		body, status, _, err := client.GraphQL(t.Context(), token, queryOf(t, fn), variables)
		if err != nil || status != http.StatusOK {
			t.Fatalf("%s's query over the fake answered %d %s, %v; want 200", fn, status, body, err)
		}
		type blob struct {
			Typename    string  `json:"__typename"`
			Text        *string `json:"text"`
			IsTruncated bool    `json:"isTruncated"`
			IsBinary    bool    `json:"isBinary"`
		}
		data := decode[struct {
			Data *struct {
				Repository *struct {
					Root *struct {
						OID string `json:"oid"`
					} `json:"root"`
					A *blob `json:"a"`
					B *blob `json:"b"`
					C *blob `json:"c"`
				} `json:"repository"`
			} `json:"data"`
		}](t, body).Data
		if data == nil || data.Repository == nil || data.Repository.Root == nil || data.Repository.Root.OID != mainSHA {
			t.Fatalf("%s's query read %s; want the root commit %s, main as its REST read answers it", fn, body, mainSHA)
		}
		for i, file := range []*blob{data.Repository.A, data.Repository.B, data.Repository.C} {
			if file == nil || file.Typename != "Blob" || file.Text == nil || *file.Text != "" || file.IsTruncated || file.IsBinary {
				t.Errorf("%s's query read %s at %s as %+v; want the fake's empty file there", fn, paths[i], mainSHA, file)
			}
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

	t.Run("the merge window", func(t *testing.T) {
		database := storetest.Open(t)
		defer answeredAll(t)()
		ctx := t.Context()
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
		reconcile := delivery.NewWindowReconcile(database.Pool, client, cievents.StoreReader{Queryer: database.Pool}, []string{repository}, slog.New(slog.DiscardHandler)).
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
				t.Errorf("the open list and its next pages of reviews (nextWindowReviewPage) recorded #%d at %s with %d approvals; want its seeded head %s with the %d its head draws", number, recorded, reviews, head, want)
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

func appClient(t *testing.T, base string) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.githubfake", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	return client
}

func queryOf(t *testing.T, fn string) string {
	t.Helper()
	for _, q := range readingOf(t).queries {
		if q.fn == fn && len(q.texts) == 1 && !strings.Contains(q.texts[0], hole) {
			return q.texts[0]
		}
	}
	t.Fatalf("UNKNOWN: the reading finds no one whole query text of %s", fn)
	return ""
}

func branchSHA(t *testing.T, base, token, repository, branch string) string {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/"+repository+"/commits/"+url.PathEscape(branch), token, nil, http.Header{"Accept": {"application/vnd.github.sha"}})
	if response.StatusCode != http.StatusOK || !wholeSHA.Match(body) {
		t.Fatalf("the commit of %s answered %d %q", branch, response.StatusCode, body)
	}
	return string(body)
}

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
