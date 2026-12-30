package delivery

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	namedRepo = "acme/widgets"
	ownedPath = "skills/x/SKILL.md"
)

var ownedReview = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}

func newFileNamesReconcile(t *testing.T, g *codeOwnersGitHub, last int) *WindowReconcile {
	t.Helper()
	g.rules = []any{windowCodeOwnersRule}
	g.codeOwners = map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}
	if g.files == nil {
		g.files = map[int][]any{}
	}
	r := newCodeOwnersReconcile(t, g)
	for n := 9; n <= last; n++ {
		g.addPull(t, r, n)
	}
	for n := 7; n <= last; n++ {
		if g.files[n] == nil {
			g.files[n] = []any{file(ownedPath, "")}
		}
	}
	return r
}

func (g *codeOwnersGitHub) addPull(t *testing.T, r *WindowReconcile, number int) {
	t.Helper()
	seedWindowHead(t, t.Context(), r.pool, namedRepo, number, "main")
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = append(g.pulls, windowTestPull(number, "main"))
}

type namesCounts struct {
	names, graphQL, rest int
	bulk                 bool
}

func (g *codeOwnersGitHub) counts() namesCounts {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := namesCounts{names: len(g.nameQueries), graphQL: g.graphQLReads, bulk: slices.Contains(g.nameLanes, githubapp.GraphQLBulk)}
	for _, reads := range g.restReads {
		counts.rest += reads
	}
	return counts
}

func (g *codeOwnersGitHub) resetCounts() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nameQueries, g.nameLanes, g.graphQLReads = nil, nil, 0
	clear(g.restReads)
}

func fileListState(t *testing.T, r *WindowReconcile, number int) string {
	t.Helper()
	var state string
	if err := r.pool.QueryRow(t.Context(), `
		select coalesce((select format('%s on %s: %s names %s, counts %s/%s/%s, unread %L', head_sha, base_ref, cardinality(files), md5(files::text),
				changed_files, additions, deletions, unread)
			from merge_window_current_file_lists c join pull_request_window_files f using (repo, number, head_sha, base_ref, files, unread)
			where repo = $1 and number = $2), 'no list')
			|| case when exists (select from merge_window_file_failures where repo = $1 and number = $2) then ', failed' else '' end`,
		namedRepo, number).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func requireStoredNames(t *testing.T, r *WindowReconcile, want map[int]int) {
	t.Helper()
	for number, names := range want {
		if state := fileListState(t, r, number); !strings.Contains(state, fmt.Sprintf(": %d names ", names)) {
			t.Errorf("#%d is stored as %q, want %d names", number, state, names)
		}
	}
}

func logTo(r *WindowReconcile) *bytes.Buffer {
	var logs bytes.Buffer
	r.logger = slog.New(slog.NewTextHandler(&logs, nil))
	return &logs
}

var pointsLogged = regexp.MustCompile(` points=(\d+) `)

var filesByRESTLogged = regexp.MustCompile(`files_by_rest=("?)(map\[[^\]]*\])`)

func filesByREST(t *testing.T, logs *bytes.Buffer, line string) string {
	t.Helper()
	logged := filesByRESTLogged.FindStringSubmatch(windowLogLine(logs.String(), line))
	if logged == nil {
		t.Fatalf("the line %q counts no list that went by REST; logs:\n%s", line, logs)
	}
	return logged[2]
}

const (
	passLogged    = "dispatch: merge window reconcile pass"
	refreshLogged = "dispatch: merge window refresh"
)

func TestTheNamesOfAPullRequestsFilesComeByGraphQL(t *testing.T) {
	t.Parallel()
	for _, group := range []struct {
		name string
		test func(t *testing.T)
	}{
		{"20 pull requests in a query of a pass", aPassNamesTwentyPullRequestsInAQuery},
		{"every page of a long list", aPassNamesEveryFileOfALongList},
		{"the same stored lists as by REST", namesByGraphQLStoreWhatRESTWouldStore},
		{"a query that fails", listsAQueryDoesNotAnswerGoByREST},
		{"a slow query and a slow list", aSlowQueryAndASlowListLeaveTheNextListItsTime},
		{"first the lists that a verdict waits for", listsAVerdictWaitsForAreNamedFirst},
		{"whole lists before further pages", wholeListsAreStoredBeforeFurtherPagesAreAsked},
		{"lists owed after a base move", listsOwedAfterABaseMoveStayOnREST},
		{"lists of a force-pushed base", listsOfAForcePushedBaseGoByRESTForAnHour},
		{"an aged list", anAgedListIsRenewedUnlessSomethingNewerCame},
		{"an approval", anApprovalsRefreshNamesTheFilesInItsOwnQuery},
	} {
		t.Run(group.name, group.test)
	}
}

func aPassNamesTwentyPullRequestsInAQuery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ lists, queries int }{{8, 1}, {80, 4}} {
		t.Run(fmt.Sprintf("%d missing lists", row.lists), func(t *testing.T) {
			t.Parallel()
			g := &codeOwnersGitHub{}
			last := 6 + row.lists
			r := newFileNamesReconcile(t, g, last)
			logs := logTo(r)
			pulls := codeOwnersPass(t, r)
			if counts := g.counts(); counts.names != row.queries || counts.rest != 0 || counts.bulk {
				t.Fatalf("the pass read %d missing lists by %d queries, in the bulk slot %t, and %d REST requests; want %d queries in the targeted slot and no REST request",
					row.lists, counts.names, counts.bulk, counts.rest, row.queries)
			}
			for n := 7; n <= last; n++ {
				requireOwners(t, fmt.Sprintf("#%d", n), pulls[n], ownedReview, sjawharOwns(ownedPath), false)
			}
			if logged := filesByREST(t, logs, passLogged); logged != "map[]" {
				t.Fatalf("the pass logged %s lists by REST, want none", logged)
			}
			points := func() int {
				t.Helper()
				logged := pointsLogged.FindStringSubmatch(windowLogLine(logs.String(), passLogged))
				if logged == nil {
					t.Fatalf("the pass logged no points:\n%s", logs)
				}
				points, _ := strconv.Atoi(logged[1])
				return points
			}
			withNames := points()
			g.resetCounts()
			logs.Reset()
			codeOwnersPass(t, r)
			if counts := g.counts(); counts.names != 0 || counts.rest != 0 {
				t.Fatalf("a second pass at the same heads sent %d queries for names and %d REST requests, want none", counts.names, counts.rest)
			}
			if names := withNames - points(); names != row.queries {
				t.Fatalf("the names of %d lists cost %d points at GitHub's price of one for a query, want %d", row.lists, names, row.queries)
			}
		})
	}
}

func aPassNamesEveryFileOfALongList(t *testing.T) {
	t.Parallel()
	last := file(ownedPath, "")
	g := &codeOwnersGitHub{files: map[int][]any{7: append(manyFiles(249), last), 8: append(manyFiles(119), last), 9: append(manyFiles(4), last)}}
	r := newFileNamesReconcile(t, g, 9)
	pulls := codeOwnersPass(t, r)
	if counts := g.counts(); counts.names != 2 || counts.rest != 0 || counts.bulk {
		t.Fatalf("the pass read lists of 250, 120 and 5 files by %d queries, in the bulk slot %t, and %d REST requests; want one query for the first pages, one for the 3 further ones, in the targeted slot, and no REST request",
			counts.names, counts.bulk, counts.rest)
	}
	requireStoredNames(t, r, map[int]int{7: 250, 8: 120, 9: 5})
	for n := 7; n <= 9; n++ {
		requireOwners(t, fmt.Sprintf("#%d", n), pulls[n], ownedReview, sjawharOwns(ownedPath), false)
	}
}

func namesByGraphQLStoreWhatRESTWouldStore(t *testing.T) {
	t.Parallel()
	set := func(field string, value any) func(int, map[string]any) map[string]any {
		return func(_ int, answer map[string]any) map[string]any {
			answer[field] = value
			return answer
		}
	}
	page := func(at int, field string, value any) func(int, map[string]any) map[string]any {
		return func(offset int, answer map[string]any) map[string]any {
			if offset == at {
				answer[field] = value
			}
			return answer
		}
	}
	pageInfo := func(field string, value any) func(int, map[string]any) map[string]any {
		return func(offset int, answer map[string]any) map[string]any {
			if offset == 0 {
				answer["files"].(map[string]any)["pageInfo"].(map[string]any)[field] = value
			}
			return answer
		}
	}
	owned := file(ownedPath, "")
	long := append(manyFiles(119), owned)
	copied := map[string]any{"filename": "docs/copy.md", "status": "copied", "previous_filename": ownedPath}
	scenarios := []struct {
		name    string
		files   []any
		changed int
		answer  func(offset int, answer map[string]any) map[string]any
		moves   bool
		byREST  string
	}{
		{name: "one file", files: []any{owned}},
		{name: "no files", files: []any{}},
		{name: "3,000 files", files: append(manyFiles(2999), owned)},
		{name: "3,001 files", files: append(manyFiles(2999), owned), changed: 3001},
		{name: "3,001 files of which GitHub lists 2,999", files: append(manyFiles(2998), owned), changed: 3001, byREST: "counts"},
		{name: "a renamed file on the second page", files: append(manyFiles(100), file("docs/new.md", ownedPath)), byREST: "renamed"},
		{name: "a copied file", files: []any{copied}, byREST: "renamed"},
		{name: "one file listed twice", files: []any{owned, owned}, byREST: "counts"},
		{name: "a count that differs", files: []any{owned}, answer: set("changedFiles", 2), byREST: "counts"},
		{name: "a count that changes between the pages", files: long, answer: page(100, "additions", 5), byREST: "counts"},
		{name: "a state that changes between the pages", files: long, answer: page(100, "state", "CLOSED"), byREST: "counts"},
		{name: "another head", files: []any{owned}, answer: set("headRefOid", "another"), byREST: "moved"},
		{name: "another head on the second page", files: long, answer: page(100, "headRefOid", "another"), byREST: "moved"},
		{name: "a head that moves between the pages", files: long, moves: true, byREST: "moved"},
		{name: "another base", files: []any{owned}, answer: set("baseRefName", "release"), byREST: "moved"},
		{name: "another pull request", files: []any{owned}, answer: set("number", 7), byREST: "moved"},
		{name: "no pull request", files: []any{owned}, answer: func(int, map[string]any) map[string]any { return nil }, byREST: "refused"},
		{name: "no second page", files: long, answer: page(100, "files", nil), byREST: "refused"},
		{name: "a file with no name", files: []any{owned}, answer: func(_ int, answer map[string]any) map[string]any {
			answer["files"].(map[string]any)["nodes"] = []any{nil}
			return answer
		}, byREST: "refused"},
		{name: "a cursor of another form", files: long, answer: pageInfo("endCursor", "Y3Vyc29yOjEwMA"), byREST: "cursor"},
		{name: "a first page that names no second one", files: long, answer: pageInfo("hasNextPage", false), byREST: "cursor"},
	}
	const first = 10
	run := func(t *testing.T, refused bool) (states []string, rest map[int]int, logged string) {
		g := &codeOwnersGitHub{files: map[int][]any{}, changed: map[int]int{}, moved: map[int]string{}, namesRefused: refused}
		for i, s := range scenarios {
			if s.moves && refused {
				g.moved[first+i] = "moved"
			}
			g.files[first+i] = s.files
			if s.changed != 0 {
				g.changed[first+i] = s.changed
			}
		}
		g.nameAnswer = func(number, offset int, answer map[string]any) map[string]any {
			if number < first {
				return answer
			}
			if scenarios[number-first].moves {
				g.moved[number] = "moved"
			}
			if scenarios[number-first].answer == nil {
				return answer
			}
			return scenarios[number-first].answer(offset, answer)
		}
		r := newFileNamesReconcile(t, g, first+len(scenarios)-1)
		logs := logTo(r)
		pulls := codeOwnersPass(t, r)
		for i := range scenarios {
			p := pulls[first+i]
			states = append(states, fmt.Sprintf("%s; owners %+v, unread %q", fileListState(t, r, first+i), p.CodeOwners, p.Unread))
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		return states, maps.Clone(g.restReads), filesByREST(t, logs, passLogged)
	}
	var got, want []string
	var rest map[int]int
	var logged string
	t.Run("read", func(t *testing.T) {
		t.Run("by GraphQL", func(t *testing.T) {
			t.Parallel()
			got, rest, logged = run(t, false)
		})
		t.Run("by REST", func(t *testing.T) {
			t.Parallel()
			want, _, _ = run(t, true)
		})
	})
	if len(got) != len(scenarios) || len(want) != len(scenarios) {
		t.Fatalf("%d and %d answers for %d scenarios", len(got), len(want), len(scenarios))
	}
	reasons := map[string]int{}
	for i, s := range scenarios {
		if got[i] != want[i] {
			t.Errorf("%s: GraphQL's way leaves\n%s\nand REST's way\n%s", s.name, got[i], want[i])
		}
		if byREST := rest[first+i] > 0; byREST != (s.byREST != "") {
			t.Errorf("%s: read by REST %t, want %t", s.name, byREST, s.byREST != "")
		}
		if s.byREST != "" {
			reasons[s.byREST]++
		}
		if s.moves && !strings.HasPrefix(got[i], "no list, failed;") {
			t.Errorf("%s: the pass leaves %s, want no list", s.name, got[i])
		}
	}
	if logged != fmt.Sprint(reasons) {
		t.Errorf("the pass logged %s lists by REST, want %v", logged, reasons)
	}
	if capped := "unread 'GitHub lists 3000 of its 3001 files, the most it lists'"; !strings.Contains(got[3], capped) {
		t.Errorf("3,001 files are stored as %q, want %s", got[3], capped)
	}
}

func listsAQueryDoesNotAnswerGoByREST(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		reply        func(t *testing.T, w http.ResponseWriter)
		slow         time.Duration
	}{
		{name: "a gateway error", reason: "query_failed", reply: func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }},
		{name: "GitHub's GraphQL limit", reason: "limit", reply: func(t *testing.T, w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded for installation"}}})
		}},
		{name: "an answer that takes too long", reason: "query_failed", slow: windowFileNamesTimeout + time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var sent atomic.Int32
			g := &codeOwnersGitHub{}
			r := newFileNamesReconcile(t, g, 9)
			logs := logTo(r)
			g.slowQuery = func(_, query string) {
				if strings.Contains(query, "files(first:") {
					sent.Add(1)
					r.clock.(*clocktest.Fake).Advance(row.slow)
				}
			}
			if row.reply != nil {
				g.nameReply = func(w http.ResponseWriter, _ string) bool {
					row.reply(t, w)
					return true
				}
			}
			pulls := codeOwnersPass(t, r)
			for n := 7; n <= 9; n++ {
				requireOwners(t, fmt.Sprintf("#%d", n), pulls[n], ownedReview, sjawharOwns(ownedPath), false)
			}
			if counts := g.counts(); sent.Load() != 1 || counts.rest != 6 {
				t.Fatalf("the query was sent %d times and its 3 lists read by %d REST requests; want once and 6", sent.Load(), counts.rest)
			}
			if logged := filesByREST(t, logs, passLogged); logged != fmt.Sprintf("map[%s:3]", row.reason) {
				t.Fatalf("the pass logged %s lists by REST, want 3 for %s", logged, row.reason)
			}
		})
	}
}

func aSlowQueryAndASlowListLeaveTheNextListItsTime(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{namedRepo}, 8, 1700*time.Millisecond, 7)
	fake := r.clock.(*clocktest.Fake)
	r.ci = windowPerHeadCI{clock: fake, per: 119 * time.Second}
	g.mu.Lock()
	g.slowQuery = func(_, query string) {
		if strings.Contains(query, "files(first:") {
			fake.Advance(windowFileNamesTimeout + time.Second)
		}
	}
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the pass whose repository read took 238 s", namedRepo, []int{8}, []int{7})
	if state := fileListState(t, r, 7); state != "no list, failed" {
		t.Fatalf("#7 is stored as %q; want its list cut by its own bound", state)
	}
}

func listsAVerdictWaitsForAreNamedFirst(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{filesRefused: map[int]bool{}}
	r := newFileNamesReconcile(t, g, 28)
	seed := cieventstest.New(t, r.pool)
	for n := 7; n <= 28; n++ {
		g.filesRefused[n] = true
		id := int64(n) * 10
		run := cieventstest.Run{Repo: namedRepo, SHA: fmt.Sprintf("head-%d", n), Name: "ci-ok", ID: id, SuiteID: id, Conclusion: "failure", StartedAt: windowRunStart}
		if n >= 27 {
			run.Conclusion = "success"
		}
		seed.Head(run)
	}
	cieventstest.ServeForTest(t, r.pool)
	r.ci = cievents.StoreReader{Queryer: r.pool}
	codeOwnersPass(t, r)
	if _, err := r.pool.Exec(t.Context(), `delete from merge_window_file_failures`); err != nil {
		t.Fatal(err)
	}
	fake := r.clock.(*clocktest.Fake)
	g.mu.Lock()
	g.filesRefused = nil
	g.slowQuery = func(_, query string) {
		if strings.Contains(query, "files(first:") {
			fake.Advance(8 * time.Second)
		}
	}
	g.mu.Unlock()
	ctx, cancel := fake.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var cost windowPassCost
	if errs := r.readPassFiles(ctx, fake.Now(), []string{namedRepo}, &cost); len(errs) != 0 {
		t.Fatal(errs)
	}
	if cost.filesRead != 2 || cost.filesLeft != 20 {
		t.Fatalf("file reads whose time ended in their second query read %d lists and left %d; want the 2 that a verdict waits for read and 20 left", cost.filesRead, cost.filesLeft)
	}
	requireStoredNames(t, r, map[int]int{27: 1, 28: 1})
}

func wholeListsAreStoredBeforeFurtherPagesAreAsked(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{files: map[int][]any{7: manyFiles(250)}, filesRefused: map[int]bool{7: true, 8: true}}
	r := newFileNamesReconcile(t, g, 8)
	codeOwnersPass(t, r)
	fake := r.clock.(*clocktest.Fake)
	g.mu.Lock()
	g.filesRefused = nil
	g.slowQuery = func(_, query string) {
		if strings.Contains(query, "files(first:") {
			fake.Advance(8 * time.Second)
		}
	}
	g.mu.Unlock()
	ctx, cancel := fake.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var cost windowPassCost
	if errs := r.readPassFiles(ctx, fake.Now(), []string{namedRepo}, &cost); len(errs) != 0 || cost.filesRead != 1 || cost.filesLeft != 1 {
		t.Fatalf("file reads whose time ended at #7's further pages answered %v, read %d lists and left %d; want #8 read and #7 left", errs, cost.filesRead, cost.filesLeft)
	}
	requireStoredNames(t, r, map[int]int{8: 1})
}

func listsOwedAfterABaseMoveStayOnREST(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{}
	r := newFileNamesReconcile(t, g, 10)
	codeOwnersPass(t, r)
	migrateSavedWindowLists(t, r.pool)
	if _, err := r.pool.Exec(t.Context(), `
		with moved as (update merge_window_base_force_pushes set invalidated_at = invalidated_at - interval '2 hours', bootstrap_at = bootstrap_at - interval '2 hours')
		update pull_request_window_files set read_at = read_at - interval '3 hours'`); err != nil {
		t.Fatal(err)
	}
	owed := func(step string, read func() error, line string, lists int) {
		t.Helper()
		g.resetCounts()
		logs := logTo(r)
		if err := read(); err != nil {
			t.Fatalf("%s failed: %v", step, err)
		}
		if counts := g.counts(); counts.names != 0 || counts.rest != 2*lists {
			t.Fatalf("%s sent %d queries for names and %d REST requests; want none and %d for %d lists owed after a base move", step, counts.names, counts.rest, 2*lists, lists)
		}
		if logged, want := filesByREST(t, logs, line), fmt.Sprintf("map[base_moved:%d]", lists); logged != want {
			t.Fatalf("%s logged %s lists by REST, want %s", step, logged, want)
		}
	}
	recordWindowApproval(t, r, "bob", 7, 70)
	g.mu.Lock()
	reviews := g.pulls[0]["latestOpinionatedReviews"].(map[string]any)
	reviews["nodes"] = append(reviews["nodes"].([]any), windowReviewNode("bob", 7, 70))
	g.mu.Unlock()
	owed("the refresh after an approval", func() error { return r.Refresh(t.Context()) }, refreshLogged, 1)
	owed("the pass", func() error { return r.Pass(t.Context()) }, passLogged, 3)
	var used int
	if err := r.pool.QueryRow(t.Context(), `select used from merge_window_file_bootstrap_budget`).Scan(&used); err != nil || used != 8 {
		t.Fatalf("the allowance counted %d requests, %v; want 8", used, err)
	}
	requireStoredNames(t, r, map[int]int{7: 1, 8: 1, 9: 1, 10: 1})
}

func listsOfAForcePushedBaseGoByRESTForAnHour(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{}
	r := newFileNamesReconcile(t, g, 8)
	codeOwnersPass(t, r)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{namedRepo},
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"rewritten","forced":"true"}`); err != nil {
		t.Fatal(err)
	}
	g.addPull(t, r, 9)
	g.mu.Lock()
	g.base, g.files[9] = "rewritten", []any{file(ownedPath, "")}
	g.mu.Unlock()
	g.resetCounts()
	logs := logTo(r)
	pulls := codeOwnersPass(t, r)
	if counts := g.counts(); counts.names != 0 || counts.rest != 6 {
		t.Fatalf("after a force push of the base, the pass read 2 dropped lists and a new one by %d queries and %d REST requests; want none and 6", counts.names, counts.rest)
	}
	for n := 7; n <= 9; n++ {
		requireOwners(t, fmt.Sprintf("#%d", n), pulls[n], ownedReview, sjawharOwns(ownedPath), false)
	}
	if logged := filesByREST(t, logs, passLogged); logged != "map[force_pushed:3]" {
		t.Fatalf("the pass logged %s lists by REST, want 3 for force_pushed", logged)
	}
	if _, err := r.pool.Exec(t.Context(), `update merge_window_base_force_pushes set invalidated_at = invalidated_at - interval '61 minutes'`); err != nil {
		t.Fatal(err)
	}
	g.addPull(t, r, 10)
	g.mu.Lock()
	g.files[10] = []any{file(ownedPath, "")}
	g.mu.Unlock()
	g.resetCounts()
	codeOwnersPass(t, r)
	if counts := g.counts(); counts.names != 1 || counts.rest != 0 {
		t.Fatalf("61 minutes after the force push, the pass read a new list by %d queries and %d REST requests; want 1 and none", counts.names, counts.rest)
	}
}

func anAgedListIsRenewedUnlessSomethingNewerCame(t *testing.T) {
	t.Parallel()
	const newPath = "skills/new/SKILL.md"
	for _, row := range []struct {
		name, event string
		state       string
		want        []mergewindow.CodeOwnerSet
		unread      bool
	}{
		{name: "nothing", want: sjawharOwns(newPath)},
		{name: "an event with other counts", event: `{"kind":"pr","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","changed_files":"5","additions":"1","deletions":"0"}`, unread: true},
		{name: "a force push of the base", event: `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"rewritten","forced":"true"}`, unread: true},
		{name: "a close", state: "CLOSED", want: sjawharOwns(ownedPath)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := &codeOwnersGitHub{}
			r := newFileNamesReconcile(t, g, 8)
			codeOwnersPass(t, r)
			before := fileListState(t, r, 7)
			if _, err := r.pool.Exec(t.Context(), `update pull_request_window_files set read_at = clock_timestamp() - interval '7 hours' where number = 7`); err != nil {
				t.Fatal(err)
			}
			var recorded error
			once := sync.OnceFunc(func() {
				if row.event != "" {
					_, recorded = RecordWindowEnvelope(t.Context(), r.pool, []string{namedRepo}, row.event)
				}
			})
			g.mu.Lock()
			g.files[7] = []any{file(newPath, "")}
			g.slowQuery = func(_, query string) {
				if strings.Contains(query, "files(first:") {
					once()
				}
			}
			g.nameAnswer = func(_, _ int, answer map[string]any) map[string]any {
				if row.state != "" {
					answer["state"] = row.state
				}
				return answer
			}
			g.mu.Unlock()
			g.resetCounts()
			after := codeOwnersPass(t, r)[7]
			if recorded != nil {
				t.Fatal(recorded)
			}
			if counts := g.counts(); counts.names != 1 || counts.rest != 0 || counts.bulk {
				t.Fatalf("the aged list was read by %d queries, in the bulk slot %t, and %d REST requests; want 1 query in the targeted slot and no REST request",
					counts.names, counts.bulk, counts.rest)
			}
			requireOwners(t, "#7", after, ownedReview, row.want, row.unread)
			if state := fileListState(t, r, 7); row.state != "" && state != before {
				t.Fatalf("the closed pull request's list is stored as %q; want %q as before, and no failure", state, before)
			}
		})
	}
}

func anApprovalsRefreshNamesTheFilesInItsOwnQuery(t *testing.T) {
	t.Parallel()
	owned := file(ownedPath, "")
	refusedWhole := func(t *testing.T, w http.ResponseWriter) {
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"nameWithOwner": namedRepo, "p0": nil}},
			"errors": []any{map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query.", "path": []any{"repository", "p0", "changedFiles"}}}})
	}
	for _, row := range []struct {
		name          string
		files         []any
		refused       bool
		reply         func(t *testing.T, w http.ResponseWriter)
		slow          time.Duration
		graphQL, rest int
		logged        string
	}{
		{name: "one file", files: []any{owned}, graphQL: 1, logged: "map[]"},
		{name: "150 files", files: append(manyFiles(149), owned), graphQL: 2, logged: "map[]"},
		{name: "a renamed file", files: []any{file("docs/new.md", ownedPath)}, graphQL: 1, rest: 2, logged: "map[renamed:1]"},
		{name: "the names refused", files: []any{owned}, refused: true, graphQL: 1, rest: 2, logged: "map[refused:1]"},
		{name: "the pull request refused with its names", files: []any{owned}, reply: refusedWhole, graphQL: 2, rest: 2, logged: "map[query_failed:1]"},
		{name: "the query failed", files: []any{owned}, reply: func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) },
			graphQL: 2, rest: 2, logged: "map[query_failed:1]"},
		{name: "the query too slow", files: []any{owned}, slow: windowFileNamesTimeout + time.Second, graphQL: 2, rest: 2, logged: "map[query_failed:1]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := &codeOwnersGitHub{}
			r := newFileNamesReconcile(t, g, 8)
			codeOwnersPass(t, r)
			g.addPull(t, r, 9)
			fake := r.clock.(*clocktest.Fake)
			g.mu.Lock()
			g.files[9], g.namesRefusedOf = row.files, map[int]bool{9: row.refused}
			g.slowQuery = func(_, query string) {
				if strings.Contains(query, "files(first:") {
					fake.Advance(row.slow)
				}
			}
			if row.reply != nil {
				g.nameReply = func(w http.ResponseWriter, _ string) bool {
					row.reply(t, w)
					return true
				}
			}
			g.mu.Unlock()
			g.resetCounts()
			recordWindowApproval(t, r, "alice", 9, 9)
			logs := logTo(r)
			if err := r.Refresh(t.Context()); err != nil {
				t.Fatalf("the refresh failed: %v", err)
			}
			var counted bool
			if err := r.pool.QueryRow(t.Context(), `
				select exists (select from pull_request_reviews where repo = $1 and number = 9 and state = 'APPROVED' and write_access)
					and not exists (select from pull_request_window_facts where repo = $1 and number = 9 and 'reviews' = any(unread))`, namedRepo).Scan(&counted); err != nil || !counted {
				t.Fatalf("after the refresh the approval of #9 counts %t, %v; want it counted", counted, err)
			}
			s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, namedRepo, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 9 })
			if at < 0 {
				t.Fatal("the window holds no #9")
			}
			requireOwners(t, "#9 after the refresh", s.PullRequests[at], ownedReview, sjawharOwns(ownedPath), false)
			if counts := g.counts(); counts.graphQL != row.graphQL || counts.rest != row.rest || counts.bulk {
				t.Fatalf("the refresh sent %d queries, one for names in the bulk slot %t, and %d REST requests; want %d in the targeted slot and %d",
					counts.graphQL, counts.bulk, counts.rest, row.graphQL, row.rest)
			}
			if logged := filesByREST(t, logs, refreshLogged); logged != row.logged {
				t.Fatalf("the refresh logged %s lists by REST, want %s", logged, row.logged)
			}
		})
	}
}
