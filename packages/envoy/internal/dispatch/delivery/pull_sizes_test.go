package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const sizeHistoryRepoID = 11

var sizeHistoryCreated = time.Now().UTC().Truncate(time.Second).Add(-7 * 24 * time.Hour)
var sizeHistoryHead = strings.Repeat("a", 40)

func sizeHistoryMerged(number int) time.Time {
	return sizeHistoryCreated.Add(24*time.Hour + time.Duration(number)*time.Minute)
}

func seedUnreadPullSizes(t *testing.T, pool *store.Pool, last, firstCounted int) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into pull_request_heads
		(repo, number, state, head_sha, base_ref, pull_repository_id, pull_request_id, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref)
		select 'acme/widgets', n, 'merged', $4, 'main', $5, n, $3::timestamptz,
			$3::timestamptz + interval '1 day' + n * interval '1 minute',
			case when n >= $2 then '{2,1,4}'::bigint[] end, $4, 'main'
		from generate_series(1,$1::integer) n`, last, firstCounted, sizeHistoryCreated, sizeHistoryHead, sizeHistoryRepoID); err != nil {
		t.Fatal(err)
	}
}

func sizeHistoryAnswer(number, files int) map[string]any {
	return map[string]any{
		"number": number, "state": "MERGED", "fullDatabaseId": number,
		"headRefOid": sizeHistoryHead, "baseRefName": "main",
		"createdAt": sizeHistoryCreated, "mergedAt": sizeHistoryMerged(number),
		"additions": 2, "deletions": 1, "changedFiles": files,
	}
}

func TestPullSizeHistoryBoundsAndContinues(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedUnreadPullSizes(t, pool, 205, 206)
	fake := newFakeGitHub(t)
	var requests atomic.Int32
	pullAlias := regexp.MustCompile(`p([0-9]+):\s*pullRequest\(number:\s*([0-9]+)\)`)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		aliases := pullAlias.FindAllStringSubmatch(body.Query, -1)
		if len(aliases) != 50 {
			t.Errorf("GraphQL request has %d pull requests, want 50", len(aliases))
		}
		if requests.Add(1) == 1 {
			mustEncode(t, w, map[string]any{"data": nil, "errors": []map[string]any{
				{"type": "INTERNAL", "path": []string{"repository"}, "message": "temporary GitHub failure"},
			}})
			return
		}
		answer := map[string]any{"fullDatabaseId": "11"}
		for _, alias := range aliases {
			n, err := strconv.Atoi(alias[2])
			if err != nil || n < 6 || n > 205 {
				t.Errorf("unexpected pull request %s", alias[2])
			}
			answer["p"+alias[1]] = sizeHistoryAnswer(n, 4)
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": answer}})
	})
	r := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	count := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where file_counts[3] = 4`).Scan(&got); err != nil || got != want {
			t.Errorf("filled %d pull requests, want %d: %v", got, want, err)
		}
	}
	if err := r.reconcilePullSizes(ctx); err == nil {
		t.Error("the failed batch did not report an error")
	}
	if got := requests.Load(); got != 4 {
		t.Errorf("first pass used %d GitHub requests, want 4", got)
	}
	count(150)
	if err := r.reconcilePullSizes(ctx); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 5 {
		t.Errorf("two passes used %d GitHub requests, want 5", got)
	}
	count(200)
}

func TestPullSizeHistoryOnlyFillsMergesInModelWindow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	asOf := time.Now().UTC().Truncate(time.Second)
	oldest := asOf.Add(-90 * 24 * time.Hour)
	seedUnreadPullSizes(t, pool, 3, 4)
	if _, err := pool.Exec(ctx, `update pull_request_heads p
		set merged_at = sample.merged_at, pull_created_at = sample.merged_at - interval '1 hour'
		from (values (1, $1::timestamptz), (2, $2::timestamptz), (3, $3::timestamptz)) sample(number, merged_at)
		where p.repo = 'acme/widgets' and p.number = sample.number`,
		oldest.Add(-time.Second), oldest, asOf.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var requests atomic.Int32
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		var body struct{ Query string }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if strings.Count(body.Query, ":pullRequest(") != 1 || !strings.Contains(body.Query, "p2:pullRequest(number:2)") {
			t.Errorf("requested %s, want only pull request 2 at the 90-day boundary", body.Query)
		}
		pull := sizeHistoryAnswer(2, 4)
		pull["mergedAt"], pull["createdAt"] = oldest, oldest.Add(-time.Hour)
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{
			"fullDatabaseId": sizeHistoryRepoID, "p2": pull,
		}}})
	})
	r := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	r.clock = clocktest.New(asOf)
	if err := r.reconcilePullSizes(ctx); err != nil {
		t.Errorf("fill returned %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("fill made %d GitHub requests, want one", got)
	}
	var filled []int
	var deferred int
	if err := pool.QueryRow(ctx, `select array_agg(number order by number) filter (where file_counts is not null),
		count(*) filter (where size_read_tried_at is not null) from pull_request_heads`).
		Scan(&filled, &deferred); err != nil || !slices.Equal(filled, []int{2}) || deferred != 0 {
		t.Fatalf("fill saved %v and deferred %d, want [2] and no deferrals: %v", filled, deferred, err)
	}
}

func TestPullSizeHistoryStopsAtRateLimit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedUnreadPullSizes(t, pool, 51, 52)
	fake := newFakeGitHub(t)
	var requests atomic.Int32
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
	})
	r := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	if err := r.reconcilePullSizes(ctx); err == nil {
		t.Fatal("history read did not return the rate limit")
	} else if _, limited := githubapp.AsRateLimit(err); !limited {
		t.Fatalf("history read returned %v, want a rate limit", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("rate-limited pass sent %d requests, want 1", got)
	}
	var tried int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where size_read_tried_at is not null`).Scan(&tried); err != nil || tried != 0 {
		t.Errorf("rate-limited pass deferred %d pull requests, want 0: %v", tried, err)
	}
}

func TestPullSizeHistoryKeepsCountsFromTheLastGraphQLPoint(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedUnreadPullSizes(t, pool, 51, 52)
	fake := newFakeGitHub(t)
	var requests atomic.Int32
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{
			"fullDatabaseId": sizeHistoryRepoID, "p51": sizeHistoryAnswer(51, 7),
		}}})
	})
	r := NewReconcile(pool, fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool))), nil, NewAttributor())
	if err := r.reconcilePullSizes(ctx); err == nil {
		t.Fatal("the pass did not report the exhausted rate limit")
	} else if _, limited := githubapp.AsRateLimit(err); !limited {
		t.Fatalf("the pass returned %v, want a rate limit", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("the pass sent %d queries after reaching the limit on the first", got)
	}
	var filled []int
	var deferred int
	if err := pool.QueryRow(ctx, `select array_agg(number) filter (where file_counts[3] = 7),
		count(*) filter (where size_read_tried_at is not null) from pull_request_heads`).
		Scan(&filled, &deferred); err != nil || !slices.Equal(filled, []int{51}) || deferred != 0 {
		t.Fatalf("the last point filled %v and deferred %d, want [51] and 0: %v", filled, deferred, err)
	}
}

func TestPullSizeHistoryRejectsAnAnswerForADifferentMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedUnreadPullSizes(t, pool, 5, 6)
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		answer := map[string]any{"fullDatabaseId": sizeHistoryRepoID}
		for n, wrong := range []struct {
			field string
			value any
		}{
			{"fullDatabaseId", 99},
			{"headRefOid", strings.Repeat("b", 40)},
			{"baseRefName", "stable"},
			{"mergedAt", sizeHistoryMerged(4).Add(time.Hour)},
		} {
			pull := sizeHistoryAnswer(n+1, 4)
			pull[wrong.field] = wrong.value
			answer[fmt.Sprintf("p%d", n+1)] = pull
		}
		answer["p5"] = sizeHistoryAnswer(5, 4)
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": answer}})
	})
	r := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	if err := r.reconcilePullSizes(ctx); err == nil {
		t.Fatal("mismatched merged answers were reported as written")
	}
	var filled, deferred []int
	err := pool.QueryRow(ctx, `select array_agg(number order by number) filter (where file_counts is not null),
		array_agg(number order by number) filter (where size_read_tried_at is not null) from pull_request_heads`).
		Scan(&filled, &deferred)
	if err != nil || !slices.Equal(filled, []int{5}) || !slices.Equal(deferred, []int{1, 2, 3, 4}) {
		t.Fatalf("fill accepted %v and deferred %v, want [5] and [1 2 3 4]: %v", filled, deferred, err)
	}
}

func TestPullSizeHistoryWindowKeepsCanonicalHeads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `insert into pull_request_heads
		(repo, number, state, head_sha, base_ref, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref)
		select repo, number, 'merged', $1, 'main', now() - interval '1 day',
			now() - interval '1 hour' + recency * interval '1 minute',
			case when files is not null then array[1,1,files]::bigint[] end, $1, 'main'
		from (values ('Acme/Widgets', 44, 3, 4), ('acme/widgets', 43, 3, null), ('acme/widgets', 42, 2, 7),
			('acme/widgets', 45, 4, 0), ('acme/other', 99, 5, 8)) as seed(repo, number, recency, files)`, sizeHistoryHead); err != nil {
		t.Fatal(err)
	}
	if inserted, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, state, head_sha)
		values ('ACME/WIDGETS', 44, 'merged', $1) on conflict (lower(repo), number) do nothing`, sizeHistoryHead); err != nil || inserted.RowsAffected() != 0 {
		t.Fatalf("duplicate spelling inserted: %s, %v", inserted, err)
	}
	type pullSize struct {
		repo   string
		number int
		files  int64
	}
	for _, tc := range []struct {
		name          string
		limit         int
		includeUnread bool
		visibilitySQL string
		want          []pullSize
	}{
		{name: "first pull", limit: 1, includeUnread: true, want: []pullSize{{"Acme/Widgets", 44, 4}}},
		{name: "with unread", limit: 2, includeUnread: true, want: []pullSize{{"Acme/Widgets", 44, 4}, {"acme/widgets", 43, -1}}},
		{name: "known only", limit: 2, want: []pullSize{{"Acme/Widgets", 44, 4}, {"acme/widgets", 42, 7}}},
		{name: "visible before limiting", limit: 1, visibilitySQL: "p.number < 44 or p.number = 99", want: []pullSize{{"acme/widgets", 42, 7}}},
	} {
		repositoryID := "0"
		if tc.includeUnread {
			repositoryID = ""
		}
		query := `select repo, number, coalesce(changed_files, -1) from (` + PullSizeWindowSQL("$1", repositoryID, "$2", tc.visibilitySQL) + `) history
			order by merged_at desc, number desc`
		rows, err := pool.Query(ctx, query, "acme/widgets", tc.limit)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pullSize, error) {
			var pull pullSize
			err := row.Scan(&pull.repo, &pull.number, &pull.files)
			return pull, err
		})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s history returned %v, want %v: %v", tc.name, got, tc.want, err)
		}
	}
}

func TestOpenPullSizeUsesHeadReadAndInvalidatesOnHeadOrBaseChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	headSHA, baseSHA := strings.Repeat("a", 40), strings.Repeat("b", 40)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"number": 42, "state": "open", "additions": 13, "deletions": 2, "changed_files": 7,
			"head": map[string]any{"sha": headSHA, "ref": "change"},
			"base": map[string]any{"sha": baseSHA, "ref": "main", "repo": map[string]any{"full_name": "acme/widgets"}}})
	})
	r := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	token, err := r.github.RepositoryToken(ctx, "acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, "acme", "widgets", 42)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	head := headRow("acme/widgets", "", payload, headAttributionResult{}, &now)
	write := func(h PullRequestHead) {
		t.Helper()
		if _, err := upsertPullRequestHead(ctx, pool, nil, h); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want []int64) {
		t.Helper()
		var got []int64
		var storedHead, storedBase *string
		err := pool.QueryRow(ctx, `select file_counts, file_counts_head_sha, file_counts_base_ref
			from pull_request_heads where repo = 'acme/widgets' and number = 42`).Scan(&got, &storedHead, &storedBase)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("open pull counts = %v, want %v: %v", got, want, err)
		}
		if want == nil && (storedHead != nil || storedBase != nil) ||
			want != nil && (storedHead == nil || storedBase == nil || *storedHead != headSHA || *storedBase != "main") {
			t.Errorf("open pull counts %v were recorded for head %v and base %v", got, storedHead, storedBase)
		}
	}
	write(head)
	check([]int64{13, 2, 7})
	write(PullRequestHead{Repo: head.Repo, Number: 42, HeadSHA: headSHA, BaseRef: "main", BaseSHA: strings.Repeat("d", 40),
		State: "open", EventAt: new(now.Add(time.Minute)), FromEvent: true})
	check([]int64{13, 2, 7})
	write(PullRequestHead{Repo: head.Repo, Number: 42, HeadSHA: headSHA, BaseRef: "stable", State: "open",
		EventAt: new(now.Add(time.Minute)), FromEvent: true})
	check([]int64{13, 2, 7})
	write(PullRequestHead{Repo: head.Repo, Number: 42, HeadSHA: headSHA, BaseRef: "stable", State: "open", EventAt: new(now.Add(2 * time.Minute)), FromEvent: true})
	check(nil)
	head.EventAt = new(now.Add(3 * time.Minute))
	write(head)
	check([]int64{13, 2, 7})
	write(PullRequestHead{Repo: head.Repo, Number: 42, HeadSHA: strings.Repeat("c", 40), BaseRef: "main", State: "open", EventAt: new(now.Add(4 * time.Minute)), FromEvent: true})
	check(nil)
}

func TestOpenPullSizeUsesTheWebhookForItsHeadAndBase(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: pool, Attributor: NewAttributor()})
	const repo, number = "acme/widgets", 42
	now := time.Now().UTC().Truncate(time.Second)
	for i, event := range []struct {
		action, revision, bodyBase string
		files                      int
		want                       []int64
		replay                     bool
		newerHead                  string
		newerCounts                []int
	}{
		{"opened", "a", "main", 3, []int64{13, 2, 3}, false, "", nil},
		{"synchronize", "b", "main", 7, []int64{13, 2, 7}, false, "", nil},
		{"synchronize", "c", "old-base", 99, nil, false, "", nil},
		{"synchronize", "d", "main", 11, []int64{13, 2, 11}, true, "", nil},
		{"synchronize", "e", "main", 17, []int64{13, 2, 17}, true, "e", nil},
		{"synchronize", "f", "main", 19, []int64{31, 9, 21}, true, "f", []int{31, 9, 21}},
		{"synchronize", "8", "main", 23, nil, true, "9", nil},
	} {
		head := strings.Repeat(event.revision, 40)
		at := now.Add(time.Duration(i) * time.Second)
		updated := at.Format(time.RFC3339)
		wantHead, wantEventAt := head, at
		body := windowPullRequestBody(event.action, number, head, updated, event.files, 13, 2)
		body["pull_request"].(map[string]any)["base"].(map[string]any)["ref"] = event.bodyBase
		envelope := windowBodyEnvelope(t, "size-"+event.revision, "pr.42", "pull_request", body)
		fields := withTestIDs(map[string]string{
			"kind": "pr", "action": event.action, "number": "42", "repo": repo, "state": "open",
			"head_sha": head, "base_ref": "main", "head_repo": repo, "updated_at": updated,
		}, repo, number)
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		envelope.Payload = string(payload)
		if event.replay {
			kept, err := in.keepPart(ctx, envelope.Topic, envelope, partFailure{partPullRequest, errors.New("retry the head write")})
			if err != nil || !kept {
				t.Fatalf("keep the webhook for replay: %t, %v", kept, err)
			}
			if event.newerHead != "" {
				wantHead, wantEventAt = strings.Repeat(event.newerHead, 40), at.Add(500*time.Millisecond)
				ids := envelopePullIdentity(fields)
				newer := PullRequestHead{Repo: repo, Number: number, State: "open", BaseRef: "main",
					HeadSHA: wantHead, EventAt: &wantEventAt, FromEvent: true,
					PullRepositoryID: ids.repositoryID, PullRequestID: ids.pullID,
					fileCounts: event.newerCounts, fileCountsReadAt: &wantEventAt}
				written, err := upsertPullRequestHead(ctx, pool, nil, newer)
				if err != nil || !written.applied {
					t.Fatalf("write the newer observation for %s: applied=%t, %v", event.revision, written.applied, err)
				}
			}
			r := NewReconcile(pool, nil, nil, NewAttributor())
			if _, err := r.replayOwedDeliveries(ctx, nil, []string{"pr"}, time.Now().Add(time.Minute), false, nil); err != nil {
				t.Fatalf("replay the kept webhook: %v", err)
			}
		} else if _, failures := in.route(ctx, nil, envelope); len(failures) != 0 {
			t.Fatalf("%s wrote with failures: %v", event.action, failures)
		}
		var storedHead string
		var counts []int64
		var storedEventAt time.Time
		err = pool.QueryRow(ctx, `select head_sha, event_at, file_counts from pull_request_heads where repo = $1 and number = $2`, repo, number).
			Scan(&storedHead, &storedEventAt, &counts)
		if err != nil || storedHead != wantHead || !storedEventAt.Equal(wantEventAt) || !slices.Equal(counts, event.want) {
			t.Fatalf("%s stored head %q at %v and counts %v, want %q at %v and %v: %v",
				envelope.SourceEventID, storedHead, storedEventAt, counts, wantHead, wantEventAt, event.want, err)
		}
	}
}

func TestSameSecondMergeDoesNotKeepAReplacedOpenHeadsSize(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	at := time.Now().UTC().Truncate(time.Second)
	created := at.Add(-time.Hour)
	head := PullRequestHead{Repo: "acme/widgets", Number: 42, State: "open", HeadSHA: b, Before: a, BaseRef: "main",
		EventAt: &at, FromEvent: true, PullRepositoryID: 11, PullRequestID: 42,
		fileCounts: []int{13, 2, 3}, fileCountsReadAt: &at, pullCreatedAt: &created}
	write := func() {
		t.Helper()
		result, err := upsertPullRequestHead(ctx, pool, nil, head)
		if err != nil || !result.applied {
			t.Fatalf("write %s head: applied=%t, %v", head.State, result.applied, err)
		}
	}
	write()
	head.State, head.HeadSHA, head.Before = "merged", a, ""
	head.MergeCommitSHA, head.MergedAt = strings.Repeat("f", 40), &at
	head.fileCounts, head.fileCountsReadAt = nil, nil
	write()
	var storedHead, state string
	var counts []int64
	err := pool.QueryRow(ctx, `select head_sha, state, file_counts from pull_request_heads
		where repo = $1 and number = $2`, head.Repo, head.Number).Scan(&storedHead, &state, &counts)
	if err != nil || storedHead != b || state != "merged" || counts != nil {
		t.Fatalf("wrote head %s in state %s with counts %v, want retained head %s (merged) without counts: %v",
			storedHead, state, counts, b, err)
	}
}

func TestMergedPullSizeDoesNotReuseTheOpenMeasurement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: pool, Attributor: NewAttributor()})
	const repo, number = "acme/widgets", 42
	sha, mergeSHA := strings.Repeat("a", 40), strings.Repeat("f", 40)
	merged := time.Now().UTC().Truncate(time.Second)
	created := merged.Add(-24 * time.Hour)
	ids := envelopePullIdentity(withTestIDs(map[string]string{}, repo, number))
	head := PullRequestHead{Repo: repo, Number: number, State: "open", BaseRef: "main", HeadSHA: sha,
		EventAt: new(merged.Add(-time.Hour)), FromEvent: true, PullRequestID: ids.pullID, PullRepositoryID: ids.repositoryID,
		fileCounts: []int{13, 2, 3}, fileCountsReadAt: new(merged.Add(-time.Hour)), pullCreatedAt: &created}
	write := func() {
		t.Helper()
		result, err := upsertPullRequestHead(ctx, pool, nil, head)
		if err != nil || !result.applied {
			t.Fatalf("write %s head: applied=%t, %v", head.State, result.applied, err)
		}
	}
	check := func(want []int64) {
		t.Helper()
		var got []int64
		var original, eventAt time.Time
		err := pool.QueryRow(ctx, `select file_counts, pull_created_at, event_at from pull_request_heads
			where repo = $1 and number = $2`, repo, number).Scan(&got, &original, &eventAt)
		if err != nil || !slices.Equal(got, want) || !original.Equal(created) || !eventAt.Equal(*head.EventAt) {
			t.Fatalf("stored counts=%v created=%v event=%v, want %v, %v, %v: %v", got, original, eventAt, want, created, *head.EventAt, err)
		}
	}
	write()
	check([]int64{13, 2, 3})
	head.State, head.MergeCommitSHA, head.MergedAt = "merged", mergeSHA, &merged
	head.EventAt = new(merged.Add(time.Second))
	head.fileCounts, head.fileCountsReadAt, head.pullCreatedAt = nil, nil, nil
	write()
	check(nil)

	updated := merged.Format(time.RFC3339)
	body := windowPullRequestBody("closed", number, sha, updated, 7, 20, 4)
	pr := body["pull_request"].(map[string]any)
	pr["state"], pr["merged"], pr["merged_at"], pr["merge_commit_sha"], pr["created_at"] = "closed", true, updated, mergeSHA, created
	envelope := windowBodyEnvelope(t, "merged-with-size", "pr.42", "pull_request", body)
	fields := withTestIDs(map[string]string{
		"kind": "pr", "action": "closed", "number": "42", "repo": repo, "state": "closed",
		"head_sha": sha, "base_ref": "main", "head_repo": repo, "updated_at": updated,
		"merged": "true", "merged_at": updated, "merge_commit_sha": mergeSHA,
	}, repo, number)
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	envelope.Payload = string(payload)
	kept, err := in.keepPart(ctx, envelope.Topic, envelope, partFailure{partPullRequest, errors.New("retry the merged head write")})
	if err != nil || !kept {
		t.Fatalf("keep the merge for replay: %t, %v", kept, err)
	}
	r := NewReconcile(pool, nil, nil, NewAttributor())
	if _, err := r.replayOwedDeliveries(ctx, nil, []string{"pr"}, time.Now().Add(time.Minute), false, nil); err != nil {
		t.Fatalf("replay the kept merge: %v", err)
	}
	check([]int64{20, 4, 7})
	head.EventAt = new(merged.Add(2 * time.Second))
	write()
	check([]int64{20, 4, 7})

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"id": ids.pullID, "number": number, "state": "closed", "created_at": created, "merged_at": merged,
			"updated_at": merged.Add(3 * time.Second), "merge_commit_sha": mergeSHA,
			"additions": 22, "deletions": 4, "changed_files": 8,
			"head": map[string]any{"sha": sha, "ref": "work"},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": repo, "id": ids.repositoryID}},
		})
	})
	r = NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	token, err := r.github.RepositoryToken(ctx, "acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	read, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, "acme", "widgets", number)
	if err != nil {
		t.Fatal(err)
	}
	head = headRow(repo, "", read, headAttributionResult{}, new(time.Now()))
	write()
	check([]int64{22, 4, 8})
}

func TestOpenPullSizeWriterPrefersNewestRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	head := PullRequestHead{
		Repo: "acme/widgets", Number: 42, HeadSHA: strings.Repeat("a", 40), HeadRef: "change",
		BaseRef: "main", State: "open", EventAt: new(readAt.Add(-time.Hour)),
	}
	for _, tc := range []struct {
		name      string
		readAt    time.Time
		files     int
		wantFiles int64
	}{
		{name: "initial read", readAt: readAt, files: 7, wantFiles: 7},
		{name: "older read arrives later", readAt: readAt.Add(-time.Minute), files: 3, wantFiles: 7},
		{name: "incoming wins at the same read time", readAt: readAt, files: 9, wantFiles: 9},
	} {
		head.fileCounts = []int{13, 2, tc.files}
		head.fileCountsReadAt = &tc.readAt
		written, err := upsertPullRequestHead(ctx, pool, nil, head)
		if err != nil || !written.applied {
			t.Fatalf("%s: matching head write applied = %t: %v", tc.name, written.applied, err)
		}
		var got []int64
		var gotReadAt time.Time
		err = pool.QueryRow(ctx, `select file_counts, file_counts_read_at from pull_request_heads
			where repo = 'acme/widgets' and number = 42`).Scan(&got, &gotReadAt)
		want := []int64{13, 2, tc.wantFiles}
		if err != nil || !slices.Equal(got, want) || !gotReadAt.Equal(readAt) {
			t.Errorf("%s: saved %v at %v, want %v at %v: %v", tc.name, got, gotReadAt, want, readAt, err)
		}
	}
}

func TestPullSizeHistoryBacksOffUnavailablePulls(t *testing.T) {
	t.Parallel()
	for _, unavailable := range []string{"repository refused", "pull request missing"} {
		t.Run(unavailable, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedUnreadPullSizes(t, pool, 241, 43)
			fake := newFakeGitHub(t)
			var requests atomic.Int32
			fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				var body struct{ Query string }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if strings.Count(body.Query, ":pullRequest(") != 1 || !strings.Contains(body.Query, "p42:pullRequest(number:42)") {
					t.Errorf("requested %s, want only pull request 42", body.Query)
				}
				if unavailable == "repository refused" {
					http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
					return
				}
				mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"p42": nil}}})
			})
			r := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			if err := r.reconcilePullSizes(ctx); err == nil {
				t.Error("historical pull size refusal went unreported")
			}
			if err := r.reconcilePullSizes(ctx); err != nil || requests.Load() != 1 {
				t.Errorf("second pass requested an unavailable size: %d requests, %v", requests.Load(), err)
			}
			for _, age := range []int{1, 25} {
				mark, err := pool.Exec(ctx, `update pull_request_heads set size_read_tried_at = now() - $1::integer * interval '1 hour'
					where repo = 'acme/widgets' and number = 42 and size_read_tried_at is not null`, age)
				if err != nil || mark.RowsAffected() != 1 {
					t.Fatalf("age the unavailable pull request mark to %d hours: %s, %v", age, mark, err)
				}
				err = r.reconcilePullSizes(ctx)
				if age == 1 && (err != nil || requests.Load() != 1) {
					t.Errorf("pass after 1 hour sent %d total requests, want 1: %v", requests.Load(), err)
				}
				if age == 25 && (err == nil || requests.Load() != 2) {
					t.Errorf("pass after 25 hours sent %d total requests, want 2 and a refusal: %v", requests.Load(), err)
				}
			}
		})
	}
}

func TestPullSizeHistoryReadsBounded(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repos = 20
	seedPullSizeHistory(t, pool, repos, true)
	asOf := time.Now()
	fill := explaintest.Statement{SQL: unreadPullSizes, Args: []any{"", PullSizeHistory, asOf.Add(-PullSizeHistoryAge), asOf}}
	var repo string
	var numbers []int
	if err := pool.QueryRow(ctx, fill.SQL, fill.Args...).Scan(&repo, &numbers); err != nil ||
		repo != "bench/repo-1" || !slices.Equal(numbers, []int{10000}) {
		t.Fatalf("fill returned %s %v, want bench/repo-1 [10000]: %v", repo, numbers, err)
	}
	fit := explaintest.Statement{SQL: PullSizeWindowSQL("$1", "1", "$2", ""), Args: []any{"bench/repo-1", PullSizeHistory}}
	var count, oldest int
	if err := pool.QueryRow(ctx, `select count(*), min(number) from (`+fit.SQL+`) history`, fit.Args...).Scan(&count, &oldest); err != nil ||
		count != 199 || oldest != 9801 {
		t.Fatalf("fit returned %d pulls down to #%d, want 199 down to #9801: %v", count, oldest, err)
	}
	for _, check := range []struct {
		name      string
		statement explaintest.Statement
		maxRows   float64
	}{
		{name: "fit", statement: fit, maxRows: 400},
		{name: "fill", statement: fill, maxRows: repos*400 + repos + 1},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, pool, check.statement, mode, "json")
			var rows, loops float64
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "pull_request_heads" {
					rows += scan.RowsRead
					loops += scan.Node.Loops
				}
			}
			if loops == 0 || rows > check.maxRows {
				t.Errorf("%s under %s read %.0f delivery pull rows in %.0f scans, want at least one scan and at most %.0f rows:\n%s",
					check.name, mode, rows, loops, check.maxRows, explaintest.Outline(t, plan))
			}
			t.Logf("%s under %s read %.0f delivery pull rows in %.0f scans", check.name, mode, rows, loops)
		}
	}
}

func seedPullSizeHistory(t testing.TB, pool *store.Pool, repos int, oldTail bool) {
	t.Helper()
	ctx := t.Context()
	seed, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	if _, err := seed.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	inserted, err := seed.Exec(ctx, `insert into pull_request_heads
		(repo, number, state, head_sha, base_ref, pull_repository_id, pull_request_id, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref)
		select 'bench/repo-' || r, n, 'merged', $3, 'main', r, n,
			sample.merged_at - interval '1 day', sample.merged_at,
			case when ($1::boolean and n <= 9800) or (r = 1 and n = 10000) then null else '{60,40,4}'::bigint[] end,
			$3, 'main'
		from generate_series(1,$2::integer) r cross join generate_series(1,10000) n
		cross join lateral (
			select now() - case when $1::boolean and n <= 9800 then interval '120 days' else interval '1 week' end
				+ n * interval '1 second' as merged_at
		) sample`, oldTail, repos, sizeHistoryHead)
	if want := int64(repos * 10000); err != nil || inserted.RowsAffected() != want {
		t.Fatalf("seeded %d pull rows, want %d: %v", inserted.RowsAffected(), want, err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `analyze pull_request_heads`); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkPullSizeHistoryRead(b *testing.B) {
	for _, tc := range []struct {
		name    string
		oldTail bool
	}{
		{name: "all_filled"},
		{name: "old_tail_unread", oldTail: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			pool, ctx := storetest.Open(b).Pool, b.Context()
			asOf := time.Now()
			statement := explaintest.Statement{SQL: unreadPullSizes, Args: []any{"", PullSizeHistory, asOf.Add(-PullSizeHistoryAge), asOf}}
			seedPullSizeHistory(b, pool, 20, tc.oldTail)
			var repo string
			var numbers []int
			err := pool.QueryRow(ctx, statement.SQL, statement.Args...).Scan(&repo, &numbers)
			if err != nil || repo != "bench/repo-1" || !slices.Equal(numbers, []int{10000}) {
				b.Fatalf("unread control returned %s %v, want bench/repo-1 [10000]: %v", repo, numbers, err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set file_counts = '{60,40,4}'
				where repo = 'bench/repo-1' and number = 10000`); err != nil {
				b.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `analyze pull_request_heads`); err != nil {
				b.Fatal(err)
			}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainBuffered(b, ctx, pool, statement, mode, "text")
				b.Logf("%s on 200000 merged pull requests in 20 repositories\n%s", mode, plan)
			}
			for b.Loop() {
				if err := pool.QueryRow(ctx, statement.SQL, statement.Args...).Scan(&repo, &numbers); !errors.Is(err, pgx.ErrNoRows) {
					b.Fatalf("history read returned %s %v, want no candidates: %v", repo, numbers, err)
				}
			}
		})
	}
}
