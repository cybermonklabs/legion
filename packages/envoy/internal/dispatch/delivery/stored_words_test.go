package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type storedGitHub struct {
	client *githubapp.Client
	mu     sync.Mutex
	pulls  map[int]firstSourcePull
	asked  map[int]int
	posts  int
	gets   []string
}

func serveStoredPulls(t *testing.T, repo string, pulls map[int]firstSourcePull) *storedGitHub {
	t.Helper()
	s := &storedGitHub{pulls: pulls, asked: map[int]int{}}
	fake := newFakeGitHub(t)
	fake.answerInstallation("parent/gadgets", http.StatusNotFound)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.posts++
		var body struct{ Variables map[string]any }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the query: %v", err)
			return
		}
		repository, refused := map[string]any{"nameWithOwner": repo}, []any{}
		for name, value := range body.Variables {
			number, ok := value.(float64)
			if !ok {
				continue
			}
			alias := "p" + strings.TrimPrefix(name, "n")
			s.asked[int(number)]++
			if pull, found := s.pulls[int(number)]; found {
				repository[alias] = storedPullNode(int(number), pull)
			} else {
				repository[alias] = nil
				refused = append(refused, map[string]any{"type": "NOT_FOUND", "message": "no such pull request", "path": []any{"repository", alias}})
			}
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": repository, "rateLimit": map[string]any{"cost": 1}}, "errors": refused})
	})
	get := func(pattern string, answer func(number int, pull firstSourcePull) any) {
		fake.handle("GET /repos/"+repo+pattern, func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.gets = append(s.gets, r.URL.Path)
			for number, pull := range s.pulls {
				if r.PathValue("number") == strconv.Itoa(number) || strings.HasSuffix(r.URL.Path, "..."+firstSourceHead(number)) {
					mustEncode(t, w, answer(number, pull))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
	}
	get("/pulls/{number}", func(number int, pull firstSourcePull) any { return firstSourcePullJSON(number, pull) })
	get("/pulls/{number}/commits", func(number int, pull firstSourcePull) any { return firstSourceCommitsJSON(number, pull) })
	get("/compare/{basehead}", func(number int, pull firstSourcePull) any {
		return map[string]any{"commits": firstSourceCommitsJSON(number, pull)}
	})
	s.client = fake.newTestClient()
	return s
}

func storedPullNode(number int, pull firstSourcePull) map[string]any {
	nodes := []any{}
	for i, message := range pull.commits {
		oid := fmt.Sprintf("%040x", i+1)
		if i == len(pull.commits)-1 {
			oid = firstSourceHead(number)
		}
		nodes = append(nodes, map[string]any{"commit": map[string]any{"oid": oid, "message": message}})
	}
	node := map[string]any{
		"number": number, "title": pull.title, "body": pull.body, "url": firstSourceURL(number), "state": "OPEN", "merged": pull.merged,
		"mergedAt": nil, "updatedAt": firstSourceUpdated, "headRefName": pull.branch, "headRefOid": firstSourceHead(number),
		"headRepository": map[string]any{"nameWithOwner": gadgetsRepo}, "baseRefName": "main",
		"commits": map[string]any{"totalCount": len(nodes), "nodes": nodes[max(0, len(nodes)-100):]},
	}
	if pull.merged {
		node["state"], node["mergedAt"] = "MERGED", firstSourceUpdated
	}
	return node
}

func (s *storedGitHub) words(rig *itemProtectionRig, windows ...githubrate.QuotaWindow) *unreadWords {
	return NewReconcile(rig.pool, s.client, nil, NewAttributor()).
		unreadWords(func() githubrate.QuotaSnapshot { return githubrate.QuotaSnapshot{Windows: windows} })
}

func (s *storedGitHub) requireRequests(t *testing.T, when string, posts int, gets ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.posts != posts || !slices.Equal(s.gets, gets) {
		t.Errorf("%s GitHub got %d GraphQL requests and %v, want %d and %v", when, s.posts, s.gets, posts, gets)
	}
}

func storeHeadsWithoutItems(t *testing.T, rig *itemProtectionRig, repo string, readVia *string, pulls map[int]firstSourcePull) {
	t.Helper()
	for number, pull := range pulls {
		claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source,
			attribution_complete, title, url, event_at, read_via) values ($1, $2, $3, $4, 'main', $5, 'none', true, $6, $7, $8::timestamptz, $9)`,
			repo, number, firstSourceHead(number), pull.branch, map[bool]string{true: "merged", false: "open"}[pull.merged], pull.title,
			firstSourceURL(number), firstSourceUpdated, readVia)
	}
	for _, table := range []string{"pull_request_item_claim_marks", "pull_request_item_heads", "pull_request_items"} {
		claimMarkExec(t, rig.pool, `delete from `+table)
	}
}

func requireHiddenPulls(t *testing.T, rig *itemProtectionRig, when, repo string, numbers, hidden []int) {
	t.Helper()
	pulls := make([]PullRequestKey, len(numbers))
	for i, number := range numbers {
		pulls[i] = PullRequestKey{Repo: repo, Number: number}
	}
	uses, err := ReadPullRequestItemUses(rig.ctx, rig.pool, pulls, []string{deliveryProject, "GDGT"}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	got := []int{}
	for i, use := range uses {
		if use.Hidden || use.UnobservedKind {
			got = append(got, numbers[i])
		}
	}
	if !slices.Equal(got, hidden) {
		t.Errorf("%s the outsider doesn't see %v, want %v", when, got, hidden)
	}
}

func unreadPullRequestMetrics(t *testing.T, pool *store.Pool) map[string]int64 {
	t.Helper()
	registry := metrics.New()
	RegisterUnreadPullRequestMetrics(registry, pool)
	answer := httptest.NewRecorder()
	registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	values := map[string]int64{}
	for line := range strings.Lines(answer.Body.String()) {
		name, value, found := strings.Cut(strings.TrimSpace(line), " ")
		if number, err := strconv.ParseInt(value, 10, 64); found && err == nil && strings.HasPrefix(name, "envoy_dispatch_unread_") {
			values[strings.TrimPrefix(name, "envoy_dispatch_unread_pull_requests")] = number
		}
	}
	return values
}

func requireUnreadPulls(t *testing.T, rig *itemProtectionRig, when string, unread, refused int64) {
	t.Helper()
	if got := unreadPullRequestMetrics(t, rig.pool); got[""] != unread || got["_refused"] != refused || len(got) != 3 {
		t.Errorf("%s the metrics are %v, want %d unread, %d of them refused", when, got, unread, refused)
	}
}

func TestStoredPullRequestsHaveTheirWordsReadOnce(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const inBody, inOldCommit, plain, count = 3000, 3001, 3002, 105
	pulls, numbers := map[int]firstSourcePull{}, make([]int, count)
	for i := range numbers {
		numbers[i] = inBody + i
		pulls[numbers[i]] = firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}, merged: i%2 == 1}
	}
	pulls[inBody] = firstSourcePull{title: "Work", branch: "work", body: "Dispatch: " + hiddenIssue, commits: []string{"feat: work"}}
	long := slices.Repeat([]string{"feat: work"}, pullRequestCommitsLimit+1)
	long[0] += "\n\nDispatch: " + hiddenIssue
	pulls[inOldCommit] = firstSourcePull{title: "Work", branch: "work", commits: long, merged: true}
	storeHeadsWithoutItems(t, rig, gadgetsRepo, nil, pulls)
	github := serveStoredPulls(t, gadgetsRepo, pulls)
	requireUnreadPulls(t, rig, "before the read", count, 0)
	requireHiddenPulls(t, rig, "before the read", gadgetsRepo, numbers, numbers)

	now := time.Now()
	if next := github.words(rig).pass(rig.ctx, now); next.After(now) {
		t.Errorf("with pull requests left, the next pass is due %s later, want none", next.Sub(now))
	}
	requireUnreadPulls(t, rig, "before the restart", count-storedWordsReads*storedWordsPulls, 0)
	restarted := github.words(rig)
	restarted.pass(rig.ctx, now)
	requireUnreadPulls(t, rig, "after the restart, with the long one put off", 1, 0)
	if next := restarted.pass(rig.ctx, now); !next.Equal(now.Add(unreadWordsScan)) {
		t.Errorf("with nothing left, the next pass is due %s later, want %s", next.Sub(now), unreadWordsScan)
	}
	requireUnreadPulls(t, rig, "once the long one had its turn", 0, 0)
	github.requireRequests(t, "for every stored pull request", 6,
		fmt.Sprintf("/repos/%s/pulls/%d", gadgetsRepo, inOldCommit), fmt.Sprintf("/repos/%s/compare/main...%s", gadgetsRepo, firstSourceHead(inOldCommit)))
	for _, number := range numbers {
		if github.asked[number] != 1 {
			t.Errorf("GitHub was asked %d times for #%d, want once", github.asked[number], number)
		}
	}
	requireHiddenPulls(t, rig, "after the read", gadgetsRepo, numbers, []int{inBody, inOldCommit})
	var moved int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where repo = $1 and (issue_key is not null or attribution_source <> 'none' or checked_at is not null)`,
		gadgetsRepo).Scan(&moved); err != nil || moved != 0 {
		t.Errorf("the read changed %d stored heads (%v), want none", moved, err)
	}
	requireAnswerItemUse(t, readAnswerItemUse(t, rig, plain, HeadAnswers{}, []string{deliveryProject, "GDGT"}, false), PullRequestItemUse{})
}

func TestAnAnswerThatIsTooLargeIsAskedForInHalves(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	pulls := map[int]firstSourcePull{}
	for number := 3200; number < 3200+storedWordsPulls; number++ {
		pulls[number] = firstSourcePull{title: "Work", branch: "work", body: strings.Repeat("x", 60<<10), commits: []string{"feat: work"}}
	}
	storeHeadsWithoutItems(t, rig, gadgetsRepo, nil, pulls)
	github := serveStoredPulls(t, gadgetsRepo, pulls)
	github.words(rig).pass(rig.ctx, time.Now())
	requireUnreadPulls(t, rig, "after the read", 0, 0)
	github.requireRequests(t, "for 20 long bodies", 3)
}

func TestAPullRequestThatOnlyALinkOrABatchNamesIsRead(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const ofHidden, ofVisible, inBatch, below = 3301, 3302, 3303, 3304
	numbers := []int{ofHidden, ofVisible, inBatch, below}
	pulls := map[int]firstSourcePull{}
	for _, number := range numbers {
		pulls[number] = firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	}
	github := serveStoredPulls(t, gadgetsRepo, pulls)
	requireUnreadPulls(t, rig, "before anything names them", 0, 0)
	rig.link(t, hiddenIssue, firstSourceURL(ofHidden)+"/files")
	rig.link(t, rig.own, firstSourceURL(ofVisible))
	rig.link(t, rig.own, "https://github.com/acme/gadgets/issues/3305")
	claimMarkExec(t, rig.pool, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, ended_at)
		values ('Acme/Gadgets', $1, $1, 'base', $2::jsonb, '[]', now())`, uuid.New(), fmt.Sprintf(`[{"number":%d,"head":"x","lower":%d}]`, inBatch, below))
	rig.settle(t)
	requireUnreadPulls(t, rig, "once they are named", 4, 0)
	requireHiddenPulls(t, rig, "before the read", gadgetsRepo, numbers, numbers)

	words := github.words(rig)
	words.pass(rig.ctx, time.Now())
	words.pass(rig.ctx, time.Now())
	github.requireRequests(t, "for four pull requests", 1)
	requireUnreadPulls(t, rig, "after the read", 0, 0)
	requireHiddenPulls(t, rig, "after the read", gadgetsRepo, numbers, []int{ofHidden})
	for number, hidden := range map[int]bool{ofHidden: true, ofVisible: false, inBatch: false} {
		use, err := ReadGitHubItemUse(rig.ctx, rig.pool, gadgetsRepo, "commit", firstSourceHead(number), []string{deliveryProject, "GDGT"}, false, true)
		if err != nil || use.Hidden != hidden {
			t.Errorf("the head commit of #%d is hidden from the outsider: %t, %v; want %t", number, use.Hidden, err, hidden)
		}
	}
	var heads int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads`).Scan(&heads); err != nil || heads != 0 {
		t.Errorf("the read stored %d heads (%v), which lists would show; want none", heads, err)
	}
}

func TestAParentsPullRequestIsReadThroughItsFork(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number, repo = 3400, "parent/gadgets"
	pulls := map[int]firstSourcePull{number: {title: "Work", branch: "work", commits: []string{"feat: work\n\nDispatch: " + hiddenIssue}}}
	fork := gadgetsRepo
	storeHeadsWithoutItems(t, rig, repo, &fork, pulls)
	github := serveStoredPulls(t, repo, pulls)
	words := github.words(rig)
	for range 2 {
		words.pass(rig.ctx, time.Now())
	}
	github.requireRequests(t, "for a parent's pull request", 0, "/repos/parent/gadgets/pulls/3400", "/repos/parent/gadgets/pulls/3400/commits")
	requireUnreadPulls(t, rig, "after the read", 0, 0)
	requireHiddenPulls(t, rig, "after the read", repo, []int{number}, []int{number})
}

func TestTheReadOfStoredWordsLeavesAnAccountItsGraphQLRequests(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	pulls := map[int]firstSourcePull{3500: {title: "Work", branch: "work", commits: []string{"feat: work"}}}
	storeHeadsWithoutItems(t, rig, gadgetsRepo, nil, pulls)
	github := serveStoredPulls(t, gadgetsRepo, pulls)
	now := time.Now()
	reset := now.Add(2 * time.Minute)
	low := githubrate.QuotaWindow{QuotaSource: githubrate.QuotaSource{Installation: "1", Resource: githubrate.GraphQL}, Remaining: 24, Limit: 100, Reset: reset}
	words := github.words(rig, low)
	if next := words.pass(rig.ctx, now); !next.Equal(reset) {
		t.Errorf("the next pass is due at %s, want the reset at %s", next, reset)
	}
	github.requireRequests(t, "with less than a quarter left", 0)
	requireUnreadPulls(t, rig, "with less than a quarter left", 1, 0)
	words.pass(rig.ctx, reset)
	github.requireRequests(t, "after the reset", 1)
	requireUnreadPulls(t, rig, "after the reset", 0, 0)
}

func TestTheMetricsCountEveryUnreadPullRequest(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const waiting, refused = 3600, 3601
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	storeHeadsWithoutItems(t, rig, gadgetsRepo, nil, map[int]firstSourcePull{waiting: pull, refused: pull})
	github := serveStoredPulls(t, gadgetsRepo, map[int]firstSourcePull{waiting: pull})
	words, now := github.words(rig), time.Now()
	if _, err := words.makeItems(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := words.read(rig.ctx, PullRequestKey{Repo: gadgetsRepo, Number: refused}, now, newCallBudget(unreadWordsCalls)); err != nil {
		t.Fatal(err)
	}
	requireUnreadPulls(t, rig, "with one waiting and one refused", 2, 1)
	since, err := time.Parse(time.RFC3339, firstSourceUpdated)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := unreadPullRequestMetrics(t, rig.pool)["_oldest_seconds"], int64(time.Since(since).Seconds()); got < want-60 || got > want+60 {
		t.Errorf("the oldest has waited %d s, want about %d s, since its event", got, want)
	}
	words.pass(rig.ctx, now)
	requireUnreadPulls(t, rig, "once the waiting one is read", 1, 1)
	if got := unreadPullRequestMetrics(t, rig.pool)["_oldest_seconds"]; got == 0 {
		t.Error("the refused one has no age")
	}

	claimMarkExec(t, rig.pool, `alter table pull_request_items rename to uncounted_items`)
	if got := unreadPullRequestMetrics(t, rig.pool); len(got) != 0 {
		t.Errorf("where the database gives no count the metrics are %v, want no value", got)
	}
}

func TestLongStoredPullRequestsAreReadOneAfterTheOther(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	pull := firstSourcePull{title: "Work", branch: "work", commits: slices.Repeat([]string{"feat: work"}, 600)}
	pulls := map[int]firstSourcePull{3700: pull, 3701: pull, 3702: pull}
	storeHeadsWithoutItems(t, rig, gadgetsRepo, nil, pulls)
	github := serveStoredPulls(t, gadgetsRepo, pulls)
	words, now := github.words(rig), time.Now().Truncate(time.Second)
	words.pass(rig.ctx, now)
	github.requireRequests(t, "while all three are put off", 1)
	between := 11 * time.Hour / storedWordsHourly
	for i := range 3 {
		words.pass(rig.ctx, now.Add(time.Duration(i)*between))
		requireUnreadPulls(t, rig, fmt.Sprintf("after %s", time.Duration(i)*between), int64(2-i), 0)
	}
	if github.posts != 1 || len(github.gets) != 6 {
		t.Errorf("GitHub got %d GraphQL requests and %v, want one and two for each pull request", github.posts, github.gets)
	}
}

func TestOnlyAHeadThatDiffersIsWrittenByTheReadOfItsWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stored string
		written      bool
	}{
		{"the stored head is GitHub's", "Work", false},
		{"the stored title is an older one", "Old work", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			const number = 3800
			pull := firstSourcePull{title: "Work", branch: "work", body: "Dispatch: " + rig.own, commits: []string{"feat: work"}}
			stored := pull
			stored.title = tc.stored
			storeHeadsWithoutItems(t, rig, gadgetsRepo, nil, map[int]firstSourcePull{number: stored})
			claimMarkExec(t, rig.pool, `update pull_request_heads set event_at = event_at - interval '1 hour'`)
			github := serveStoredPulls(t, gadgetsRepo, map[int]firstSourcePull{number: pull})
			words := github.words(rig)
			for range 2 {
				words.pass(rig.ctx, time.Now())
			}
			requireUnreadPulls(t, rig, "after the read", 0, 0)
			var title, issue string
			var checked bool
			if err := rig.pool.QueryRow(rig.ctx, `select title, coalesce(issue_key, ''), checked_at is not null from pull_request_heads where repo = $1 and number = $2`,
				gadgetsRepo, number).Scan(&title, &issue, &checked); err != nil {
				t.Fatal(err)
			}
			want := map[bool]string{true: rig.own}[tc.written]
			if title != pull.title || issue != want || checked != tc.written {
				t.Errorf("the head is %q of the issue %q, checked %t; want %q of %q, checked %t", title, issue, checked, pull.title, want, tc.written)
			}
			var claims []string
			if err := rig.pool.QueryRow(rig.ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&claims); err != nil || !slices.Equal(claims, []string{rig.own}) {
				t.Errorf("the item is claimed by %v, %v; want %s", claims, err, rig.own)
			}
		})
	}
}
