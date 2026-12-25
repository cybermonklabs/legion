package githubfake_test

import (
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func requestsAfter(t *testing.T, base string, after int64) githubfake.RequestsAnswer {
	t.Helper()
	response, body := call(t, http.MethodGet, base+githubfake.RequestsPath+"?after="+strconv.FormatInt(after, 10), "", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s?after=%d answered %d %s", githubfake.RequestsPath, after, response.StatusCode, body)
	}
	return decode[githubfake.RequestsAnswer](t, body)
}

func requestLog(t *testing.T, base string, after int64) []githubfake.RequestRecord {
	t.Helper()
	return requestsAfter(t, base, after).Requests
}

func movedClass(t *testing.T, before, after githubfake.Counts) string {
	t.Helper()
	var moved []string
	for class, byToken := range after.Requests {
		if sum(byToken) != sum(before.Requests[class]) {
			moved = append(moved, class)
		}
	}
	if len(moved) != 1 {
		t.Fatalf("the counts moved under the classes %v; want one", moved)
	}
	return moved[0]
}

// The fake logs each request it counts, in the order it counts them, from the seq after the
// counts' last_request: when it received it, its class and its dependency as the counts moved for
// it, its path and query as sent, and the repository, commits and pull request numbers it names,
// a comparison's two sides and a GraphQL query's variables among them; a rule's refusal is logged.
// A request the fake has no route or no answer for, and a request to its own paths, is neither
// logged nor moves last_request. A GET after a seq answers only the later ones: from the oldest
// after 0, the newest alone after the seq below it, and none after a seq above every one the log
// holds, the highest a reader can ask for included. An after that is no count, or another method,
// is refused.
func TestTheRequestLogListsEachCountedRequest(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	token := mint(t, base, "acme/widgets")
	s1, s2 := strings.Repeat("a1", 20), strings.Repeat("b2", 20)
	const refused = 9
	rule := githubfake.Rule{ID: "refuse", Class: "GET /repos/{owner}/{repo}/pulls/{number}", Repository: "acme/widgets",
		Names: []string{strconv.Itoa(refused)}, Status: http.StatusBadGateway, Times: 1}
	if response, body := call(t, http.MethodPost, base+githubfake.RulesPath, "", rule, nil); response.StatusCode != http.StatusNoContent {
		t.Fatalf("POST %s answered %d %s", githubfake.RulesPath, response.StatusCode, body)
	}
	graphQL := map[string]any{
		"query":     `query($owner: String!, $sha: GitObjectID!, $n: Int!) { repository(owner: $owner, name: "widgets") { pullRequest(number: $n) { mergeable } object(oid: $sha) { ... on Commit { oid } } } }`,
		"variables": map[string]any{"owner": "acme", "sha": s1, "n": 12},
	}
	type sent struct {
		method, path, query string
		body                any
		status              int
		repository          string
		commits             []string
		pulls               []int
	}
	rows := []sent{
		{http.MethodGet, "/repos/acme/widgets/compare/" + s2 + "..." + s1, "per_page=1&page=2", nil, http.StatusOK, "acme/widgets", []string{s1, s2}, nil},
		{http.MethodGet, "/repos/acme/widgets/pulls/7", "", nil, http.StatusOK, "acme/widgets", nil, []int{7}},
		{http.MethodGet, "/repos/acme/gadgets/commits/" + s2 + "/pulls", "per_page=100", nil, http.StatusOK, "acme/gadgets", []string{s2}, nil},
		{http.MethodGet, "/repos/acme/widgets/pulls/" + strconv.Itoa(refused), "", nil, http.StatusBadGateway, "acme/widgets", nil, []int{refused}},
		{http.MethodPost, "/graphql", "", graphQL, http.StatusOK, "acme/widgets", []string{s1}, []int{12}},
		{http.MethodGet, "/rate_limit", "", nil, http.StatusOK, "", nil, nil},
	}
	start := countsOf(t, base)
	type expected struct {
		row         sent
		class, dep  string
		from, until time.Time
	}
	var want []expected
	for _, row := range rows {
		before := countsOf(t, base)
		target := base + row.path
		if row.query != "" {
			target += "?" + row.query
		}
		from := time.Now().UTC()
		response, body := call(t, row.method, target, token, row.body, nil)
		until := time.Now().UTC()
		if response.StatusCode != row.status {
			t.Fatalf("%s %s answered %d %s; want %d", row.method, target, response.StatusCode, body, row.status)
		}
		after := countsOf(t, base)
		delta := dependenciesSince(before, after)
		if len(delta) != 1 {
			t.Fatalf("%s %s moved the dependencies %v; want one", row.method, target, delta)
		}
		dependency := slices.Collect(maps.Keys(delta))[0]
		want = append(want, expected{row: row, class: movedClass(t, before, after), dep: dependency, from: from, until: until})
	}
	beforeOthers := countsOf(t, base)
	for _, other := range []struct{ method, path string }{
		{http.MethodGet, "/repos/acme/widgets/no-such-route"},
		{http.MethodGet, githubfake.MovesPath},
		{http.MethodGet, githubfake.CIMadePath},
		{http.MethodGet, githubfake.CountsPath},
		{http.MethodGet, githubfake.RequestsPath},
	} {
		call(t, other.method, base+other.path, token, nil, nil)
	}
	if response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]string{"query": `{ viewer { login } }`}, nil); response.StatusCode != http.StatusNotImplemented {
		t.Fatalf("a GraphQL query of a field the fake does not hold answered %d %s; want 501", response.StatusCode, body)
	}
	end := countsOf(t, base)
	if end.LastRequest != beforeOthers.LastRequest || end.Unhandled != beforeOthers.Unhandled+2 {
		t.Errorf("the unhandled requests and the fake's own paths moved last_request from %d to %d and unhandled by %d; want no move and 2",
			beforeOthers.LastRequest, end.LastRequest, end.Unhandled-beforeOthers.Unhandled)
	}

	answered := requestsAfter(t, base, start.LastRequest)
	logged := answered.Requests
	if len(logged) != len(want) || end.LastRequest != start.LastRequest+int64(len(want)) || answered.Dropped != 0 {
		t.Fatalf("the log after %d answered %d requests and %d dropped, last_request %d; want the %d sent and none dropped, %+v",
			start.LastRequest, len(logged), answered.Dropped, end.LastRequest, len(want), logged)
	}
	for i, got := range logged {
		w := want[i]
		if got.Seq != start.LastRequest+int64(i)+1 || got.Class != w.class || got.Dependency != w.dep || got.Path != w.row.path || got.Query != w.row.query ||
			got.Repository != w.row.repository || !slices.Equal(got.Commits, sortedCopy(w.row.commits)) || !slices.Equal(got.Pulls, w.row.pulls) ||
			got.At.Before(w.from) || got.At.After(w.until) {
			t.Errorf("logged %+v; want seq %d, %s under %s, %s?%s naming %q, commits %v, pulls %v, at a time between %s and %s",
				got, start.LastRequest+int64(i)+1, w.class, w.dep, w.row.path, w.row.query, w.row.repository, sortedCopy(w.row.commits), w.row.pulls,
				w.from.Format(time.RFC3339Nano), w.until.Format(time.RFC3339Nano))
		}
	}
	if later := requestLog(t, base, start.LastRequest+2); len(later) != len(want)-2 || later[0].Seq != start.LastRequest+3 {
		t.Errorf("the log after %d answered %+v; want the last %d requests", start.LastRequest+2, later, len(want)-2)
	}
	if none := requestLog(t, base, end.LastRequest); len(none) != 0 {
		t.Errorf("the log after last_request %d answered %+v; want none", end.LastRequest, none)
	}
	oldest := requestLog(t, base, 0)
	if len(oldest) == 0 || oldest[0].Seq != 1 {
		t.Errorf("the log after 0 answered %+v; want it from the first request the fake counted", oldest)
	}
	if newest := requestLog(t, base, end.LastRequest-1); len(newest) != 1 || newest[0].Seq != end.LastRequest {
		t.Errorf("the log after %d answered %+v; want the newest request alone, %d", end.LastRequest-1, newest, end.LastRequest)
	}
	highest := requestsAfter(t, base, math.MaxInt64)
	if len(highest.Requests) != 0 || highest.Dropped != answered.Dropped {
		t.Errorf("the log after the highest seq a reader can ask for answered %d requests and %d dropped; want none and the %d dropped it answers for every other seq",
			len(highest.Requests), highest.Dropped, answered.Dropped)
	}
	for _, asked := range []string{"-1", "x"} {
		if response, body := call(t, http.MethodGet, base+githubfake.RequestsPath+"?after="+asked, "", nil, nil); response.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s?after=%s answered %d %s; want 400", githubfake.RequestsPath, asked, response.StatusCode, body)
		}
	}
	if response, body := call(t, http.MethodPost, base+githubfake.RequestsPath, "", nil, nil); response.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST %s answered %d %s; want 405", githubfake.RequestsPath, response.StatusCode, body)
	}
}

func sortedCopy(list []string) []string {
	return slices.Sorted(slices.Values(list))
}

// A GET of RequestsPath answers a page at a time: asked again after the last seq it answered until
// it answers none, it lists every request the fake counted once, in order, over more than one page
// when the fake counted more than one page's worth.
func TestTheRequestLogAnswersAPageAtATime(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	sent := githubfake.RequestsPage + 1
	for range sent {
		if response, body := call(t, http.MethodGet, base+"/rate_limit", "", nil, nil); response.StatusCode != http.StatusOK {
			t.Fatalf("GET /rate_limit answered %d %s", response.StatusCode, body)
		}
	}
	var seqs []int64
	pages := 0
	for after := int64(0); ; {
		page := requestLog(t, base, after)
		if len(page) == 0 {
			break
		}
		pages++
		for _, record := range page {
			seqs = append(seqs, record.Seq)
		}
		after = page[len(page)-1].Seq
		if pages > sent {
			t.Fatalf("the log answered more pages than the %d requests sent", sent)
		}
	}
	want := make([]int64, sent)
	for i := range want {
		want[i] = int64(i) + 1
	}
	if !slices.Equal(seqs, want) || pages < 2 {
		t.Errorf("the log's pages listed %d seqs over %d pages; want 1 to %d once each in order over more than one page", len(seqs), pages, sent)
	}
}

func wholeRequestLog(t *testing.T, base string) []githubfake.RequestRecord {
	t.Helper()
	var rows []githubfake.RequestRecord
	for after := int64(0); ; {
		page := requestLog(t, base, after)
		if len(page) == 0 {
			return rows
		}
		rows = append(rows, page...)
		if last := page[len(page)-1].Seq; last > after {
			after = last
			continue
		}
		t.Fatalf("the log's page after %d ends at %d; want a later seq", after, page[len(page)-1].Seq)
	}
}

// The log is bounded, so an hour of a run cannot grow it past its pod's memory: past the cap it
// holds every comparison, whatever its age, and the newest requests of the other classes, each
// older one dropped and counted in the answer's dropped. The cap holds: more requests of the
// other classes leave as many held as before, raise dropped by as many, and drop no comparison.
// The log stays in seq order, and the requests it holds of the other classes are the last sent.
func TestTheRequestLogKeepsEveryComparisonAndTheNewestOthers(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: repositories, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	s1, s2 := strings.Repeat("a1", 20), strings.Repeat("b2", 20)
	comparePath := "/repos/acme/widgets/compare/" + s1 + "..." + s2
	var compares, others []int64
	seq := int64(0)
	send := func(path string, compared bool) {
		t.Helper()
		answered := httptest.NewRecorder()
		fake.ServeHTTP(answered, httptest.NewRequest(http.MethodGet, path, nil))
		if answered.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s", path, answered.Code, answered.Body.String())
		}
		seq++
		if compared {
			compares = append(compares, seq)
		} else {
			others = append(others, seq)
		}
	}
	const batch = 10_000
	send(comparePath, true)
	for rounds := 0; requestsAfter(t, server.URL, seq).Dropped == 0; rounds++ {
		if rounds == 20 {
			t.Fatalf("UNKNOWN: the log dropped none of the %d requests sent", seq)
		}
		for range batch {
			send("/rate_limit", false)
		}
		send(comparePath, true)
	}
	held := func(when string) (gotCompares, gotOthers []int64, dropped int64) {
		t.Helper()
		sent := map[int64]bool{}
		for _, at := range compares {
			sent[at] = true
		}
		rows := wholeRequestLog(t, server.URL)
		for i, row := range rows {
			if i > 0 && rows[i-1].Seq >= row.Seq {
				t.Fatalf("%s the log answered the seq %d after %d; want them in order", when, row.Seq, rows[i-1].Seq)
			}
			if sent[row.Seq] {
				gotCompares = append(gotCompares, row.Seq)
			} else {
				gotOthers = append(gotOthers, row.Seq)
			}
		}
		return gotCompares, gotOthers, requestsAfter(t, server.URL, seq).Dropped
	}

	gotCompares, gotOthers, dropped := held("past the cap")
	if !slices.Equal(gotCompares, compares) {
		t.Errorf("past the cap the log holds the comparisons %v; want every one of the %d sent", gotCompares, len(compares))
	}
	if dropped == 0 || dropped != int64(len(others)-len(gotOthers)) {
		t.Errorf("past the cap the log holds %d of the %d requests of the other classes sent and answers %d dropped; want the rest dropped, and some",
			len(gotOthers), len(others), dropped)
	}
	if newest := others[len(others)-len(gotOthers):]; !slices.Equal(gotOthers, newest) {
		t.Errorf("past the cap the log holds the requests %d to %d of the other classes; want the newest sent, %d to %d",
			gotOthers[0], gotOthers[len(gotOthers)-1], newest[0], newest[len(newest)-1])
	}
	if highest := requestsAfter(t, server.URL, math.MaxInt64); len(highest.Requests) != 0 || highest.Dropped != dropped {
		t.Errorf("past the cap the log after the highest seq a reader can ask for answered %d requests and %d dropped; want none and the %d dropped it holds",
			len(highest.Requests), highest.Dropped, dropped)
	}

	const more = 1_000
	for range more {
		send("/rate_limit", false)
	}
	send(comparePath, true)
	againCompares, againOthers, againDropped := held("after " + strconv.Itoa(more) + " more")
	if len(againOthers) != len(gotOthers) || againDropped != dropped+more {
		t.Errorf("after %d more requests of the other classes the log holds %d of them and answers %d dropped; want the %d it held and %d dropped",
			more, len(againOthers), againDropped, len(gotOthers), dropped+more)
	}
	if !slices.Equal(againCompares, compares) {
		t.Errorf("after %d more requests the log holds the comparisons %v; want every one of the %d sent", more, againCompares, len(compares))
	}
}

// A GraphQL query counts under the first dependency of a results answer whose fields it selects
// anywhere, its fragments included: check runs, check suites, a rollup or a commit status, CI;
// mergeability, merge state; a commit's message, commit messages; a ref, on-branch; none of
// these, other. The request log names the same dependency, and so does DependencyOf from the
// query's body. A query the fake cannot answer is counted nowhere.
func TestAGraphQLQueryCountsUnderTheFactsItSelects(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 2)})
	token := mint(t, base, "acme/widgets")
	const repository = `repository(owner: "acme", name: "widgets") `
	s1 := strings.Repeat("a1", 20)
	for _, row := range []struct {
		query    string
		want     string
		answered bool
	}{
		{`{ ` + repository + `{ pullRequest(number: 3) { statusCheckRollup { state } } } }`, githubfake.DependencyCI, true},
		{`{ ` + repository + `{ object(oid: "` + s1 + `") { ... on Commit { checkSuites(first: 1) { nodes { checkRuns(first: 1) { nodes { name } } } } } } } }`, githubfake.DependencyCI, true},
		{`{ ` + repository + `{ object(oid: "` + s1 + `") { ... on Commit { status { context(name: "ci") { state } } } } } }`, githubfake.DependencyCI, true},
		{`{ ` + repository + `{ pullRequest(number: 3) { baseRef { name } statusCheckRollup { state } } } }`, githubfake.DependencyCI, true},
		{`{ ` + repository + `{ pullRequest(number: 3) { mergeable baseRef { name } } } }`, githubfake.DependencyMergeState, true},
		{`{ ` + repository + `{ defaultBranchRef { name } } }`, githubfake.DependencyOnBranch, true},
		{`{ ` + repository + `{ pullRequest(number: 3) { baseRef { target { oid } } } } }`, githubfake.DependencyOnBranch, true},
		{`{ ` + repository + `{ object(oid: "` + s1 + `") { ... on Commit { message } } } }`, githubfake.DependencyCommitMessages, false},
		{`{ ` + repository + `{ nameWithOwner pullRequest(number: 3) { headRefName baseRefName headRefOid } } }`, githubfake.DependencyOther, true},
		{`{ rateLimit { cost } }`, githubfake.DependencyOther, true},
	} {
		if got := githubfake.DependencyOf("POST /graphql", httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query": `+strconv.Quote(row.query)+`}`))); got != row.want {
			t.Errorf("DependencyOf the query %s = %s; want %s", row.query, got, row.want)
		}
		before := countsOf(t, base)
		response, body := call(t, http.MethodPost, base+"/graphql", token, map[string]string{"query": row.query}, nil)
		after := countsOf(t, base)
		delta := dependenciesSince(before, after)
		if !row.answered {
			if response.StatusCode != http.StatusNotImplemented || len(delta) != 0 || after.LastRequest != before.LastRequest {
				t.Errorf("the query %s, which the fake cannot answer, answered %d and counted %v; want 501 and nothing counted", row.query, response.StatusCode, delta)
			}
			continue
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("the query %s answered %d %s", row.query, response.StatusCode, body)
		}
		if len(delta) != 1 || delta[row.want] != 1 {
			t.Errorf("the query %s counted %v; want one send under %s", row.query, delta, row.want)
		}
		if logged := requestLog(t, base, before.LastRequest); len(logged) != 1 || logged[0].Dependency != row.want {
			t.Errorf("the log after the query %s holds %+v; want one request under %s", row.query, logged, row.want)
		}
	}
}
