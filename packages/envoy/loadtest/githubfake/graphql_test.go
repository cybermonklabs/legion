package githubfake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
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
	"cmd/dispatch.appMergeStates.MergeStates":                                   "the merge states",
	"cmd/dispatch.ciCompareRun.query":                                           "a head's checks for a comparison",
	"internal/dispatch/cireconcile.Reconciler.queryRollups":                     "the CI rollups",
	"internal/dispatch/delivery.WindowReconcile.nextWindowReviewPage":           "the GitHub readiness sweep",
	"internal/dispatch/delivery.WindowReconcile.confirmReadinessMembership":     "the GitHub readiness sweep",
	"internal/dispatch/delivery.WindowReconcile.readDirectWithRepairs":          "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readOpen":                       "the merge window",
	"internal/dispatch/delivery.WindowReconcile.readReadinessFacts":             "the GitHub readiness sweep",
	"internal/dispatch/delivery.WindowReconcile.readVerifiedReadinessReviews":   "the GitHub readiness sweep",
	"internal/dispatch/delivery.WindowReconcile.readWindowQueue":                "the merge window",
	"internal/dispatch/delivery.WindowReconcile.sweepGitHubReadinessRepository": "the GitHub readiness sweep",
	"internal/dispatch/delivery.WindowReconcile.windowReadinessChecks":          "the GitHub readiness sweep",
	"internal/dispatch/delivery.windowQueueEventAt":                             "a merge-queue event's time",
	"internal/dispatch/githubapp.Client.FileAtRefs":                             "a file at refs",
	"internal/dispatch/githubapp.Client.RepositoryAuthority":                    "a repository's authority",
	"internal/dispatch/githubapp.Client.StatusContextJSON":                      "a status context",
	"internal/dispatch/githubapp.Client.StatusContextsJSON":                     "a status context",
	"internal/dispatch/mergebot/mergebotgithub.Reads.OpenPullRequests":          "the merge bot's open pull requests",
	"internal/dispatch/mergebot/mergebotgithub.Reads.RemovalEvent":              "a merge-queue removal",
}

// Each GraphQL query the server sends is one the fake answers: each query the server's code makes,
// the ones it makes at run time among them, is sent by the server's own function through the
// server's own client and read by the server's own reader, which finds in the answer what the fake
// holds: the copy's open heads as open pull requests at their seeded heads, with the reviews each
// head draws and the merge-bot check the REST read of each head finds, a head's rollup by its check
// runs, each head's merge state, a repository's main and id as its REST reads answer them, an empty
// file at each path, each pull request's newest move into and out of the merge queue, at its head
// and at the fake's clock, and no merge queue entry or commit status. A query that only package
// main sends (the merge states), whose function no test outside it calls, is sent as the server's
// builder makes it and read by the server's decoder. The readiness sweep, which production first
// runs five minutes after the merge window's reconcile starts, is called as its loop calls it, and
// finds the one open pull request with reviews ready: at its head and main's tip as the REST reads
// answer them, its test merge commit made of the two, a required check that only the second page of
// its head's rollup holds as the REST read of that check finds it, each of its approvals, the last
// of which only the second page of its reviews holds, and a change request's replacing approval
// verified by the review's node id. The swept repository has more open pull requests than one page
// of the list holds, which has the sweep confirm the list.
// Each subtest records the server functions that sent its queries, read from the stack of each
// request; a query the subtest sends itself is recorded as the package main function's whose text
// it holds, unless it is the whole text of a function the test can call. drivenQueries names the
// subtest that drives each function, and the test fails where that subtest did not drive it.
// The fake answers every branch's rules with none, so the test answers the swept repository's
// itself, with that required check. The subtests whose server code writes what it read to a
// Dispatch database skip without DISPATCH_TEST_DATABASE_URL.
func TestTheFakeAnswersEachGraphQLQueryTheServerSends(t *testing.T) {
	t.Parallel()
	const owner, name, repository, swept = "acme", "widgets", "acme/widgets", "globex/plant"
	const required = "check-101"
	sample := sampleOf(nil, 0, 3, 150)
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
	checked := 0
	for number := 10; checked == 0; number++ {
		if head := githubfake.HeadSHA(swept, number); githubfake.ReviewCount(head) > 20 && sample.CheckRunCount(head) > 100 {
			checked = number
		}
		if number > 10_000 {
			t.Fatal("UNKNOWN: no head of 10,000 draws more than 20 reviews and more than 100 check runs")
		}
	}
	heads := []githubfake.Head{
		{Repository: repository, Number: paged, State: "open"}, {Repository: repository, Number: reviewed, State: "open"},
		{Repository: repository, Number: 20001, State: "merged"}, {Repository: repository, Number: 20002, State: "merged"},
		{Repository: repository, Number: 9, State: "closed"}, {Repository: swept, Number: checked, State: "open"},
	}
	for number, unreviewed := 30_001, 0; unreviewed < 100; number++ {
		if githubfake.ReviewCount(githubfake.HeadSHA(swept, number)) == 0 {
			heads = append(heads, githubfake.Head{Repository: swept, Number: number, State: "open"})
			unreviewed++
		}
	}
	fake, err := githubfake.New(githubfake.Options{Repositories: repositories, Latency: githubfake.LatencyNone, Sample: sample, Heads: heads})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	github := http.NewServeMux()
	github.Handle("/", fake)
	github.HandleFunc("GET /repos/"+swept+"/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + required + `"}]}}]`))
	})
	server := httptest.NewServer(github)
	t.Cleanup(server.Close)
	base := server.URL
	sent := newSentQueries(readingOf(t))
	client := appClient(t, base, githubapp.WithHTTPClient(&http.Client{Transport: sent}))
	token, err := client.RepositoryToken(t.Context(), owner, name)
	if err != nil {
		t.Fatalf("mint a token of %s through the server's client: %v", repository, err)
	}
	mainSHA := branchSHA(t, base, token, repository, "main")
	_, body := call(t, http.MethodGet, base+"/repos/"+repository, token, nil, nil)
	repositoryID := decode[struct {
		ID int64 `json:"id"`
	}](t, body).ID
	drove, skipped := map[string][]string{}, map[string]bool{}
	run := func(subtest string, test func(t *testing.T)) {
		t.Run(subtest, func(t *testing.T) {
			before, from := countsOf(t, base), sent.count()
			defer func() {
				if t.Skipped() {
					skipped[subtest] = true
					return
				}
				drove[subtest] = sent.driversSince(from)
				after := countsOf(t, base)
				if after.Unhandled != before.Unhandled {
					t.Errorf("the fake counted %d requests unhandled; want none", after.Unhandled-before.Unhandled)
				}
				if sum(after.Requests["POST /graphql"]) == sum(before.Requests["POST /graphql"]) {
					t.Error("the fake answered no GraphQL query")
				}
			}()
			test(t)
		})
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

	run("a file at refs", func(t *testing.T) {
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

	run("a repository's authority", func(t *testing.T) {
		authority, err := client.RepositoryAuthority(t.Context(), githubapp.InstallationCredential(token), owner, name)
		if err != nil {
			t.Fatalf("RepositoryAuthority over the fake: %v", err)
		}
		if authority.ID != repositoryID || authority.Visibility != "PUBLIC" {
			t.Errorf("RepositoryAuthority read %+v; want the public repository %d", authority, repositoryID)
		}
	})

	run("a merge-queue removal", func(t *testing.T) {
		reads := mergebotgithub.New(client)
		head := githubfake.HeadSHA(repository, 7)
		before := time.Now().Truncate(time.Second)
		event, found, err := reads.RemovalEvent(t.Context(), repository, 7, head)
		if after := time.Now(); err != nil || !found || event.At.Before(before) || event.At.After(after) || event.Reason != "" {
			t.Errorf("RemovalEvent of #7 at its head %s over the fake read %+v, found %t, %v; want the whole timeline read, with #7's one removal at its head, at the fake's clock (%s to %s), with no reason",
				head, event, found, err, before.Format(time.RFC3339), after.Format(time.RFC3339))
		}
		if event, found, err := reads.RemovalEvent(t.Context(), repository, 7, mainSHA); err != nil || found {
			t.Errorf("RemovalEvent of #7 from a merge group at %s over the fake read %+v, found %t, %v; want the whole timeline read, with no removal of that group", mainSHA, event, found, err)
		}
	})

	run("the merge bot's open pull requests", func(t *testing.T) {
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

	run("a status context", func(t *testing.T) {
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
		contexts, status, err := client.StatusContextsJSON(t.Context(), token, []githubapp.StatusContext{{Owner: owner, Repo: name, SHA: head, Context: statusContext}})
		if err != nil || status != http.StatusOK || len(contexts) != 1 || contexts[0] != nil {
			t.Errorf("StatusContextsJSON over the fake read %s with HTTP %d, %v; want 200 and no status of %s", contexts, status, err, head)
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

	run("a merge-queue event's time", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := t.Context()
		head := githubfake.HeadSHA(repository, paged)
		for _, move := range []struct{ action, kind string }{{"enqueued", "added_to_merge_queue"}, {"dequeued", "removed_from_merge_queue"}} {
			before := time.Now().Truncate(time.Second)
			if err := delivery.RecordWindowEvents(ctx, database.Pool, client, []string{repository}, map[string]string{
				"kind": "pr", "action": move.action, "repo": repository, "number": strconv.Itoa(paged), "head_sha": head,
				"base_ref": "main", "updated_at": "2026-01-01T00:00:00Z",
			}, nil, ""); err != nil {
				t.Fatalf("journal #%d's %s event: %v", paged, move.action, err)
			}
			after := time.Now()
			var journalled int
			var at *time.Time
			if err := database.Pool.QueryRow(ctx, `select count(*), max(event_at) from merge_window_events
				where repo = $1 and number = $2 and kind = $3 and head = $4 and source = 'github'`, repository, paged, move.kind, head).Scan(&journalled, &at); err != nil {
				t.Fatalf("read the journal of #%d's %s event: %v", paged, move.action, err)
			}
			if journalled != 1 || at == nil || at.Before(before) || at.After(after) {
				t.Errorf("the merge window journalled %d %s events of #%d's %s event, the last at %v; want one, at the time windowQueueEventAt reads from the fake's merge-queue event (%s to %s)",
					journalled, move.kind, paged, move.action, at, before.Format(time.RFC3339), after.Format(time.RFC3339))
			}
		}
	})

	run("a head's checks for a comparison", func(t *testing.T) {
		const query = `query($first: Int!, $o0: String!, $n0: String!, $s0: GitObjectID!, $a0: String) { h0: repository(owner: $o0, name: $n0) { object(oid: $s0) { ... on Commit { oid checkSuites(first: 100) { nodes { databaseId status } }
			statusCheckRollup { contexts(first: $first, after: $a0) { totalCount pageInfo { hasNextPage endCursor } nodes { __typename
				... on CheckRun { id databaseId name status conclusion checkSuite { databaseId status } }
				... on StatusContext { id context state createdAt } } } } } } } }`
		drawn := 0
		for _, number := range []int{paged, reviewed, 20001, 20002} {
			head := githubfake.HeadSHA(repository, number)
			body, status, _, err := client.GraphQL(t.Context(), token, query, map[string]any{"first": 100, "o0": owner, "n0": name, "s0": head, "a0": nil})
			if err != nil || status != http.StatusOK {
				t.Fatalf("the comparison's query over the fake answered %d %s, %v; want 200", status, body, err)
			}
			type suite struct {
				ID     int64  `json:"databaseId"`
				Status string `json:"status"`
			}
			answer := decode[struct {
				Data struct {
					H0 struct {
						Object struct {
							OID    string `json:"oid"`
							Suites struct {
								Nodes []suite `json:"nodes"`
							} `json:"checkSuites"`
							Rollup *struct {
								Contexts struct {
									TotalCount int `json:"totalCount"`
									Nodes      []struct {
										Status string `json:"status"`
										Suite  suite  `json:"checkSuite"`
									} `json:"nodes"`
								} `json:"contexts"`
							} `json:"statusCheckRollup"`
						} `json:"object"`
					} `json:"h0"`
				} `json:"data"`
			}](t, body).Data.H0.Object
			want := sample.CheckRunCount(head)
			if answer.OID != head {
				t.Errorf("the comparison's query read the commit %q; want %s", answer.OID, head)
			}
			if want == 0 {
				if answer.Rollup != nil || len(answer.Suites.Nodes) != 0 {
					t.Errorf("the comparison's query read %s of %s, which draws no check run; want no suite and no rollup", body, head)
				}
				continue
			}
			drawn++
			if answer.Rollup == nil || answer.Rollup.Contexts.TotalCount != want || len(answer.Rollup.Contexts.Nodes) != min(want, 100) ||
				len(answer.Suites.Nodes) != 1 || answer.Suites.Nodes[0].ID <= 0 || answer.Suites.Nodes[0].Status != "COMPLETED" {
				t.Fatalf("the comparison's query read %s of %s; want its %d check runs and its one completed suite", body, head, want)
			}
			for _, run := range answer.Rollup.Contexts.Nodes {
				if run.Status != "COMPLETED" || run.Suite != answer.Suites.Nodes[0] {
					t.Fatalf("the comparison's query read a check run %+v of %s; want it completed, in the suite %+v", run, head, answer.Suites.Nodes[0])
				}
			}
		}
		if drawn == 0 {
			t.Fatal("UNKNOWN: none of the compared heads draws a check run")
		}
	})

	run("the merge states", func(t *testing.T) {
		want := map[string]string{strconv.Itoa(paged): "OPEN", strconv.Itoa(reviewed): "OPEN", "20001": "MERGED"}
		numbers := slices.Sorted(maps.Keys(want))
		pulls := make([]mergestate.PullRequest, len(numbers))
		for i, n := range numbers {
			pulls[i] = mergestate.PullRequest{Owner: owner, Repo: name, Number: n}
		}
		if err := mergestate.CheckPulls(pulls); err != nil {
			t.Fatal(err)
		}
		query, variables := mergestate.Query(pulls)
		body, status, _, err := client.GraphQL(t.Context(), token, query, variables)
		if err != nil || status != http.StatusOK {
			t.Fatalf("the merge-state query over the fake answered %d %s, %v; want 200", status, body, err)
		}
		answers, err := mergestate.ParseAnswer(pulls, body)
		if err != nil {
			t.Fatalf("the merge-state decoder read the fake's answer: %v", err)
		}
		for _, pull := range pulls {
			n, state := pull.Number, want[pull.Number]
			number, _ := strconv.Atoi(n)
			got, ok := answers[pull]
			if !ok || got.State != state || got.Head != githubfake.HeadSHA(repository, number) || got.Base != "main" || got.Mergeable != "MERGEABLE" {
				t.Errorf("pull request %s read as %+v (found %t); want %s at its seeded head on main, mergeable", n, got, ok, state)
			}
		}
	})

	run("the merge window", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := t.Context()
		const unread = 8
		unreadHead := githubfake.HeadSHA(repository, unread)
		eventAt := time.Now().Add(-time.Hour)
		if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, delivery.PullRequestHead{
			Repo: repository, Number: unread, HeadSHA: unreadHead, HeadRef: "head-8", BaseRef: "main", State: "open",
			AttributionSource: "none", AttributionComplete: true, Title: "Pull request 8", URL: "https://github.com/" + repository + "/pull/8",
			EventAt: &eventAt, CheckedAt: &eventAt,
		}); err != nil {
			t.Fatalf("store the head of #8: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			values ($1, $2, $3, '{"review":"APPROVED"}')`, repository, unread, mainSHA); err != nil {
			t.Fatalf("store #8's window facts: %v", err)
		}
		before := countsOf(t, base)
		reconcile := delivery.NewWindowReconcile(database.Pool, client, cievents.StoreReader{Queryer: database.Pool}, []string{repository}, slog.New(slog.DiscardHandler)).
			WithHeads(delivery.NewAttributor(), nil)
		if whole, err := reconcile.Sweep(ctx); err != nil || !whole {
			t.Fatalf("the merge window's pass over the fake read each pull request %t, %v; want each", whole, err)
		}
		if queries := sum(countsOf(t, base).Requests["POST /graphql"]) - sum(before.Requests["POST /graphql"]); queries < 3 {
			t.Errorf("the pass sent %d GraphQL queries; want the queue, the open list and the direct read", queries)
		}
		var branch, baseSHA string
		if err := database.Pool.QueryRow(ctx, `select default_branch, base_sha from merge_window_repositories where repo = $1`, repository).Scan(&branch, &baseSHA); err != nil {
			t.Fatalf("read the repository the queue's read recorded: %v", err)
		}
		if branch != "main" || baseSHA != mainSHA {
			t.Errorf("the queue's read recorded the default branch %q at %s; want main at %s, as the REST read of main answers", branch, baseSHA, mainSHA)
		}
		var directHead string
		var mergeableHead *string
		if err := database.Pool.QueryRow(ctx, `select head_sha, mergeable_head from pull_request_window_facts where repo = $1 and number = $2`, repository, unread).Scan(&directHead, &mergeableHead); err != nil {
			t.Fatalf("read #8's window facts: %v", err)
		}
		if directHead != unreadHead || mergeableHead == nil || *mergeableHead != unreadHead {
			t.Errorf("the direct read recorded #8 at %s, mergeable at %v; want its seeded head %s in both", directHead, mergeableHead, unreadHead)
		}
		for _, number := range []int{paged, reviewed} {
			head := githubfake.HeadSHA(repository, number)
			var recorded, decision string
			var reviewSeen bool
			if err := database.Pool.QueryRow(ctx, `select head_sha, coalesce(review_decision, ''), review_seen
				from pull_request_window_facts where repo = $1 and number = $2`, repository, number).Scan(&recorded, &decision, &reviewSeen); err != nil {
				t.Fatalf("read #%d's window facts: %v", number, err)
			}
			if recorded != head || decision != "APPROVED" || !reviewSeen {
				t.Errorf("the open list recorded #%d at %s, review %q, a review seen %t; want its seeded head %s, approved by the reviews its head draws", number, recorded, decision, reviewSeen, head)
			}
		}
	})

	run("the CI rollups", func(t *testing.T) {
		database := storetest.Open(t)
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

	run("the GitHub readiness sweep", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := t.Context()
		head := githubfake.HeadSHA(swept, checked)
		sweptToken, err := client.RepositoryToken(ctx, "globex", "plant")
		if err != nil {
			t.Fatalf("mint a token of %s through the server's client: %v", swept, err)
		}
		var logged lockedBuffer
		reconcile := delivery.NewWindowReconcile(database.Pool, client, cievents.StoreReader{Queryer: database.Pool}, []string{swept}, slog.New(slog.NewJSONHandler(&logged, nil))).
			WithHeads(delivery.NewAttributor(), nil).WithGitHubReadiness([]string{swept})
		if whole, err := reconcile.Sweep(ctx); err != nil || !whole {
			t.Fatalf("the merge window's pass of %s over the fake read each pull request %t, %v; want each", swept, whole, err)
		}
		approval := graphQLData[struct {
			Repository struct {
				PullRequest struct {
					Reviews struct {
						Nodes []struct {
							ID          string    `json:"id"`
							DatabaseID  int64     `json:"databaseId"`
							SubmittedAt time.Time `json:"submittedAt"`
						} `json:"nodes"`
					} `json:"latestOpinionatedReviews"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}](t, base, sweptToken, `{ repository(owner: "globex", name: "plant") { pullRequest(number: `+strconv.Itoa(checked)+`) { latestOpinionatedReviews(first: 1) { nodes { id databaseId submittedAt } } } } }`).Repository.PullRequest.Reviews.Nodes
		if len(approval) != 1 || approval[0].ID == "" {
			t.Fatalf("the fake answered #%d's first review as %+v; want one, with its node id", checked, approval)
		}
		fence := map[string]any{"head": head, "change_requests": []any{map[string]any{
			"node": "PRR_alice", "commit": head, "id": 1, "reviewer": "alice", "at": approval[0].SubmittedAt.Add(-time.Minute),
			"replacement": map[string]any{"node": approval[0].ID, "commit": head, "id": approval[0].DatabaseID, "at": approval[0].SubmittedAt},
		}}}
		if _, err := database.Pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness_fence) values ($1, $2, $3, $4)
			on conflict (repo, number) do update set github_readiness_fence = excluded.github_readiness_fence`, swept, checked, head, fence); err != nil {
			t.Fatalf("store #%d's change request: %v", checked, err)
		}
		if err := reconcile.SweepGitHubReadinessForTest(ctx); err != nil {
			t.Fatalf("the readiness sweep of %s over the fake: %v; it logged %s", swept, err, logged.String())
		}
		var readiness *mergewindow.GitHubReadiness
		var completed *time.Time
		if err := database.Pool.QueryRow(ctx, `select f.github_readiness, w.github_readiness_complete_at from pull_request_window_facts f
			join merge_window_repositories w on w.repo = f.repo where f.repo = $1 and f.number = $2`, swept, checked).Scan(&readiness, &completed); err != nil {
			t.Fatalf("read #%d's readiness: %v", checked, err)
		}
		if completed == nil {
			t.Errorf("the readiness sweep left %s's coverage unrecorded", swept)
		}
		if readiness == nil {
			t.Fatalf("the readiness sweep recorded no readiness of #%d", checked)
		}
		if sweptMain := branchSHA(t, base, sweptToken, swept, "main"); readiness.Head != head || readiness.BaseRef != "main" || readiness.Base != sweptMain || readiness.Review != "APPROVED" {
			t.Errorf("the readiness sweep recorded #%d at %s on %s at %s, review %q; want its seeded head %s on main at %s, as the REST read of main answers, approved once the change request's replacing approval is verified by its node id %s",
				checked, readiness.Head, readiness.BaseRef, readiness.Base, readiness.Review, head, sweptMain, approval[0].ID)
		}
		if readiness.Rules == nil || !slices.Equal(readiness.Rules.Required, []string{required}) || readiness.Rules.Ref != "main" || readiness.Rules.ReadAt.IsZero() {
			t.Errorf("the readiness sweep recorded #%d's rules as %+v; want main's required %s, with the time of their read", checked, readiness.Rules, required)
		}
		if want := githubfake.ReviewCount(head); readiness.HeadApprovals != want {
			t.Errorf("the readiness sweep recorded %d approvals of #%d at its head; want the %d its head draws, the last from the second page of its reviews (nextWindowReviewPage)", readiness.HeadApprovals, checked, want)
		}
		if !wholeSHA.MatchString(readiness.MergeCommit) || readiness.Conflict != "MERGEABLE" || readiness.MergeChecks == nil || readiness.MergeChecks.Commit != readiness.MergeCommit {
			t.Errorf("the readiness sweep recorded #%d's test merge commit %q, conflict %q, its checks %+v; want a commit whose parents are main's tip and the head, mergeable, with its checks read",
				checked, readiness.MergeCommit, readiness.Conflict, readiness.MergeChecks)
		}
		_, body := call(t, http.MethodGet, base+"/repos/"+swept+"/commits/"+head+"/check-runs?check_name="+required, sweptToken, nil, nil)
		runs := decode[struct {
			CheckRuns []struct {
				ID          int64     `json:"id"`
				CompletedAt time.Time `json:"completed_at"`
				App         struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}](t, body).CheckRuns
		if len(runs) != 1 {
			t.Fatalf("the REST read of %s's check run %s answered %s; want one", head, required, body)
		}
		want := runs[0]
		if checks := readiness.HeadChecks; checks == nil || checks.Commit != head || len(checks.Contexts) != 1 {
			t.Errorf("the readiness sweep recorded #%d's head checks as %+v; want %s's check run %s, from the second page of its rollup", checked, checks, head, required)
		} else if got := checks.Contexts[0]; got.Name != required || got.App != want.App.ID || got.Run != want.ID || got.State != "COMPLETED" || got.Conclusion != "SUCCESS" || !got.At.Equal(want.CompletedAt) {
			t.Errorf("the readiness sweep recorded #%d's check run %s as %+v; want run %d of App %d, completed with success at %s, as the REST read of it answers",
				checked, required, got, want.ID, want.App.ID, want.CompletedAt.Format(time.RFC3339))
		}
	})

	t.Run("each subtest drives the queries drivenQueries names for it", func(t *testing.T) {
		for _, fn := range slices.Sorted(maps.Keys(drivenQueries)) {
			subtest := drivenQueries[fn]
			switch drivers, ran := drove[subtest]; {
			case skipped[subtest]:
			case !ran:
				t.Errorf("drivenQueries names %q as the subtest that drives %s; this test runs no such subtest", subtest, fn)
			case !slices.Contains(drivers, fn):
				t.Errorf("drivenQueries names %q as the subtest that drives %s, but the server's functions that sent its GraphQL queries are %v: drive %s in that subtest, or name the subtest that does", subtest, fn, drivers, fn)
			}
		}
	})
}

func appClient(t *testing.T, base string, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.githubfake", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	return client
}

type sentQueries struct {
	module   string
	senders  map[string]bool
	callable map[string]bool
	mains    map[string][]*regexp.Regexp
	mu       sync.Mutex
	sent     [][]string
}

func newSentQueries(reading serverReading) *sentQueries {
	s := &sentQueries{module: reading.code.module, senders: map[string]bool{}, callable: map[string]bool{}, mains: map[string][]*regexp.Regexp{}}
	inMain := map[string]bool{}
	for _, fn := range reading.code.funcs {
		inMain[fn.key] = fn.pkg.name == "main"
	}
	for _, q := range reading.queries {
		if !inMain[q.fn] {
			s.senders[q.fn] = true
			for _, text := range q.texts {
				if !strings.Contains(text, hole) {
					s.callable[text] = true
				}
			}
			continue
		}
		for _, text := range q.texts {
			parts := strings.Split(text, hole)
			for i, part := range parts {
				parts[i] = regexp.QuoteMeta(part)
			}
			s.mains[q.fn] = append(s.mains[q.fn], regexp.MustCompile(`^(?s:`+strings.Join(parts, `.*`)+`)$`))
		}
	}
	return s
}

func (s *sentQueries) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		drivers := s.sender()
		if drivers == nil && r.GetBody != nil {
			drivers = s.mainSenders(r)
		}
		s.mu.Lock()
		s.sent = append(s.sent, drivers)
		s.mu.Unlock()
	}
	return testTransport.RoundTrip(r)
}

func (s *sentQueries) sender() []string {
	pcs := make([]uintptr, 64)
	for {
		n := runtime.Callers(3, pcs)
		if n < len(pcs) {
			pcs = pcs[:n]
			break
		}
		pcs = make([]uintptr, 2*len(pcs))
	}
	frames := runtime.CallersFrames(pcs)
	for {
		frame, more := frames.Next()
		if key := frameKey(s.module, frame.Function); s.senders[key] {
			return []string{key}
		}
		if !more {
			return nil
		}
	}
}

func (s *sentQueries) mainSenders(r *http.Request) []string {
	body, err := r.GetBody()
	if err != nil {
		return nil
	}
	defer func() { _ = body.Close() }()
	var request struct {
		Query string `json:"query"`
	}
	if json.NewDecoder(body).Decode(&request) != nil || s.callable[request.Query] {
		return nil
	}
	var drivers []string
	for fn, texts := range s.mains {
		if slices.ContainsFunc(texts, func(text *regexp.Regexp) bool { return text.MatchString(request.Query) }) {
			drivers = append(drivers, fn)
		}
	}
	return drivers
}

func (s *sentQueries) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func (s *sentQueries) driversSince(from int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var drivers []string
	for _, by := range s.sent[from:] {
		for _, fn := range by {
			if !slices.Contains(drivers, fn) {
				drivers = append(drivers, fn)
			}
		}
	}
	slices.Sort(drivers)
	return drivers
}

var closureName = regexp.MustCompile(`^(func|gowrap|deferwrap)?[0-9]+$`)

func frameKey(module, function string) string {
	rel, ok := strings.CutPrefix(function, module+"/")
	if !ok {
		return ""
	}
	at := strings.LastIndex(rel, "/") + 1
	dot := strings.IndexByte(rel[at:], '.')
	if dot < 0 {
		return ""
	}
	pkg, name := rel[:at+dot], strings.TrimSuffix(rel[at+dot+1:], "-fm")
	parts := strings.Split(strings.NewReplacer("(*", "", ")", "").Replace(name), ".")
	for len(parts) > 1 && closureName.MatchString(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	return pkg + "." + strings.Join(parts, ".")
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

func (noRecords) RecordWorkflowRuns(context.Context, contracts.CIHead, []contracts.SuiteEventObservation, []string) (bool, error) {
	return true, nil
}
func (noRecords) RecordHeadRuns(context.Context, contracts.CIHead, cistore.HeadListing) (bool, error) {
	return true, nil
}
func (noRecords) RecordHeadEvidence(context.Context, contracts.CIHead, []contracts.CIObservation, []contracts.StatusObservation) (bool, error) {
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
func (noRecords) VerifyRequest(contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error) {
	return contracts.CIVerifyRequest{}, time.Time{}, false, nil
}
func (noRecords) VerifyPlaces(context.Context, []contracts.CIVerifyRequest) ([]cistore.VerifyPlace, error) {
	return nil, nil
}
func (noRecords) MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, nil
}
func (noRecords) MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, nil
}
func (noRecords) DoneVerifying(context.Context, contracts.CIVerifyRequest) error { return nil }
func (noRecords) RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error) {
	return 0, 0, nil
}
func (noRecords) ClearVerifyStop(context.Context, contracts.CIHead, cistore.VerifyStop, int64) (bool, error) {
	return false, nil
}
func (noRecords) ReadRequests(context.Context) ([]contracts.CIReadRequest, error) { return nil, nil }
func (noRecords) DoneReading(context.Context, contracts.CIReadRequest) error      { return nil }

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

func TestGraphQLPricingMatchesExactQueriesAndNamedVariablesInFileOrder(t *testing.T) {
	t.Parallel()
	const query = "query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { nameWithOwner } rateLimit { cost } }"
	table := fmt.Sprintf(`[
  {"kind":"SYNTHETIC.first","query_sha256":%q,"variables":{"owner":"acme","selector":{"page":2,"active":true,"labels":["ready",null]}},"cost":7,"source":"SYNTHETIC test fixture, not a GitHub measurement"},
  {"kind":"SYNTHETIC.same-match","query_sha256":%q,"variables":{"owner":"acme","selector":{"page":2,"active":true,"labels":["ready",null]}},"cost":13,"source":"SYNTHETIC alternative fixture, not a GitHub measurement"},
  {"kind":"SYNTHETIC.later","query_sha256":%q,"variables":{"owner":"acme","name":"widgets","selector":{"page":2,"active":true,"labels":["ready",null]}},"cost":11,"source":"SYNTHETIC test fixture, not a GitHub measurement"},
  {"kind":"SYNTHETIC.other-owner","query_sha256":%q,"variables":{"owner":"globex"},"cost":3,"source":"SYNTHETIC test fixture, not a GitHub measurement"},
  {"kind":"SYNTHETIC.null-variable","query_sha256":%q,"variables":{"nullable":null},"cost":5,"source":"SYNTHETIC test fixture, not a GitHub measurement"}
]`, sha256Hex(query), sha256Hex(query), sha256Hex(query), sha256Hex(query), sha256Hex(query))
	base := serve(t, syntheticPricingCommand(t, table).Options)
	token := mint(t, base, "acme/widgets")
	for _, row := range []struct {
		name, document, variables, kind string
		cost                            int
	}{
		{"first overlapping subset wins", query, `{"owner":"acme","name":"widgets","selector":{"labels":["ready",null],"active":true,"page":2}}`, "SYNTHETIC.first", 7},
		{"unnamed values do not restrict matching", query, `{"owner":"acme","name":"gadgets","extra":"ignored","selector":{"page":2,"active":true,"labels":["ready",null]}}`, "SYNTHETIC.first", 7},
		{"another named value", query, `{"owner":"globex","name":"plant"}`, "SYNTHETIC.other-owner", 3},
		{"explicit null matches", query, `{"owner":"elsewhere","name":"widgets","nullable":null}`, "SYNTHETIC.null-variable", 5},
		{"absent is not null", query, `{"owner":"elsewhere","name":"widgets"}`, "", 1},
		{"wrong owner", query, `{"owner":"elsewhere","name":"widgets","selector":{"page":2,"active":true,"labels":["ready",null]}}`, "", 1},
		{"wrong nested value", query, `{"owner":"acme","name":"widgets","selector":{"page":3,"active":true,"labels":["ready",null]}}`, "", 1},
		{"wrong JSON type", query, `{"owner":"acme","name":"widgets","selector":{"page":"2","active":true,"labels":["ready",null]}}`, "", 1},
		{"missing named variable", query, `{"owner":"acme","name":"widgets"}`, "", 1},
		{"same operation different exact bytes", query + "\n", `{"owner":"acme","name":"widgets","selector":{"page":2,"active":true,"labels":["ready",null]}}`, "", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			variables := decode[map[string]any](t, []byte(row.variables))
			before, pricingBefore := countsOf(t, base), pricingOf(t, base)
			response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]any{"query": row.document, "variables": variables}, nil)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("query answered %d %s", response.StatusCode, body)
			}
			answered := decode[struct {
				Data struct {
					Repository struct {
						NameWithOwner string `json:"nameWithOwner"`
					} `json:"repository"`
					RateLimit struct{ Cost int } `json:"rateLimit"`
				} `json:"data"`
			}](t, body)
			if answered.Data.RateLimit.Cost != row.cost || answered.Data.Repository.NameWithOwner != variables["owner"].(string)+"/"+variables["name"].(string) {
				t.Errorf("query answered %s; want its repository and rateLimit.cost %d", body, row.cost)
			}
			after, pricingAfter := countsOf(t, base), pricingOf(t, base)
			if total(after)-total(before) != 1 || after.Requests["POST /graphql"][githubfake.TokenInstallation]-before.Requests["POST /graphql"][githubfake.TokenInstallation] != 1 {
				t.Errorf("request counts rose from %v to %v; want exactly one installation GraphQL request", before.Requests, after.Requests)
			}
			if after.Unhandled != before.Unhandled {
				t.Errorf("query changed Unhandled from %d to %d; want no unhandled request", before.Unhandled, after.Unhandled)
			}
			wantPriced, wantUnpriced := maps.Clone(pricingBefore.Priced), maps.Clone(pricingBefore.Unpriced)
			if wantPriced == nil {
				wantPriced = map[string]int{}
			}
			if wantUnpriced == nil {
				wantUnpriced = map[string]int{}
			}
			if row.kind != "" {
				wantPriced[row.kind]++
			} else {
				wantUnpriced[sha256Hex(row.document)]++
			}
			if pricingAfter.TableSHA256 != sha256Hex(table) || !maps.Equal(pricingAfter.Priced, wantPriced) || !maps.Equal(pricingAfter.Unpriced, wantUnpriced) {
				t.Errorf("pricing %+v; want raw-file hash %s, priced %v, unpriced %v", pricingAfter, sha256Hex(table), wantPriced, wantUnpriced)
			}
			budgetBefore, budgetAfter := before.Installations["inst-1"].GraphQL, after.Installations["inst-1"].GraphQL
			if budgetAfter.Charged-budgetBefore.Charged != row.cost || response.Header.Get("X-RateLimit-Used") != strconv.Itoa(budgetAfter.Charged) {
				t.Errorf("query charged %d points with headers %v; want %d points", budgetAfter.Charged-budgetBefore.Charged, response.Header, row.cost)
			}
		})
	}
	before, pricingBefore := countsOf(t, base), pricingOf(t, base)
	response, _ := call(t, http.MethodPost, base+"/graphql", token, map[string]string{"query": "{ unknownPricingField }"}, nil)
	after, pricingAfter := countsOf(t, base), pricingOf(t, base)
	if response.StatusCode != http.StatusNotImplemented || after.Unhandled-before.Unhandled != 1 || total(after)-total(before) != 1 ||
		after.Installations["inst-1"].GraphQL.Charged != before.Installations["inst-1"].GraphQL.Charged ||
		!maps.Equal(pricingAfter.Priced, pricingBefore.Priced) || !maps.Equal(pricingAfter.Unpriced, pricingBefore.Unpriced) {
		t.Errorf("unhandled query answered %d and changed counts from %+v to %+v, pricing from %+v to %+v; want one unhandled request without a charge or pricing count", response.StatusCode, before, after, pricingBefore, pricingAfter)
	}
}

// TestAQueryTheTableLacksIsChargedByGitHubsFormula: a query no entry prices is charged what GitHub's
// published formula gives its text. The first three are queries of the server's, each charged what
// GitHub itself answered for it on 26 December 2026; the last takes its page size from a variable.
func TestAQueryTheTableLacksIsChargedByGitHubsFormula(t *testing.T) {
	t.Parallel()
	base := serve(t, syntheticPricingCommand(t, "[]").Options)
	token := mint(t, base, "acme/widgets")
	for _, row := range []struct {
		name, document string
		variables      map[string]any
		cost           int
	}{
		{"100 pull requests, 100 labels and 20 reviews each", `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft mergeable reviewDecision stack{number baseRefName} labels(first:100){pageInfo{hasNextPage} nodes{name}} latestOpinionatedReviews(first:20,writersOnly:true){pageInfo{hasNextPage endCursor} nodes{databaseId state submittedAt author{login} commit{oid}}}}}}rateLimit{cost}}`, nil, 2},
		{"100 pull requests, 3 parents each", `query($owner:String!,$name:String!,$cursor:String){
		  repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){
		  totalCount pageInfo{hasNextPage endCursor} nodes{number state headRefOid baseRefName isDraft mergeable reviewDecision stack{number baseRefName} baseRef{target{oid}} potentialMergeCommit{oid parents(first:3){nodes{oid}}}}}}rateLimit{cost}}`, nil, 1},
		{"the merge queue's first page", `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner isPrivate defaultBranchRef{name target{oid}} mergeQueue{entries(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{headCommit{oid} position state pullRequest{number headRefOid}}}}}rateLimit{cost}}`, nil, 1},
		{"a page size by variable", `query($owner:String!,$name:String!,$page:Int!){repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:$page){nodes{labels(first:1){nodes{name}} commits(last:1){nodes{commit{oid}}} latestOpinionatedReviews(first:1){nodes{state}}}}} rateLimit{cost}}`,
			map[string]any{"page": 100}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			variables := map[string]any{"owner": "acme", "name": "widgets", "cursor": nil}
			maps.Copy(variables, row.variables)
			before := pricingOf(t, base)
			response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]any{"query": row.document, "variables": variables}, nil)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("query answered %d %s", response.StatusCode, body)
			}
			answered := decode[struct {
				Data struct {
					RateLimit struct{ Cost int } `json:"rateLimit"`
				} `json:"data"`
			}](t, body)
			if answered.Data.RateLimit.Cost != row.cost {
				t.Errorf("rateLimit.cost = %d, want %d", answered.Data.RateLimit.Cost, row.cost)
			}
			after := pricingOf(t, base)
			if after.Formula != githubfake.GraphQLFormula || after.Unpriced[sha256Hex(row.document)] != before.Unpriced[sha256Hex(row.document)]+1 {
				t.Errorf("pricing %+v, want the formula named and one more request of this fingerprint", after)
			}
		})
	}
}
