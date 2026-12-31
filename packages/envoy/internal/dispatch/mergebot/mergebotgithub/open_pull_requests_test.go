package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func listClient(t *testing.T, app int64, handle http.HandlerFunc) *githubapp.Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"checks":"write","contents":"write","pull_requests":"write","metadata":"read"}}`)
		case "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "read-token", "expires_at": time.Now().Add(time.Hour),
				"repositories": []map[string]any{{"id": 11, "full_name": "acme/widgets"}}})
		default:
			handle(w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.open-pull-requests", ID: app, PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type listQuery struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func TestOpenPullRequestsListsEveryPage(t *testing.T) {
	pages := []string{
		`{"data":{"repository":{"pullRequests":{"nodes":[{"number":3,"headRefOid":"head-3"},{"number":5,"headRefOid":"head-5"}],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}}`,
		`{"data":{"repository":{"pullRequests":{"nodes":[{"number":8,"headRefOid":"head-8"}],"pageInfo":{"hasNextPage":false,"endCursor":"c2"}}}}}`,
	}
	serve := func(t *testing.T, answer func(cursor string) string) mergebotgithub.Reads {
		return mergebotgithub.New(listClient(t, 42, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/graphql" {
				t.Errorf("unexpected %s %s", r.Method, r.URL)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body listQuery
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(body.Query, "pullRequests(states:OPEN") ||
				body.Variables["owner"] != "acme" || body.Variables["name"] != "widgets" {
				t.Errorf("query = %+v, %v", body, err)
			}
			cursor, _ := body.Variables["cursor"].(string)
			_, _ = fmt.Fprint(w, answer(cursor))
		}))
	}
	paged := func(cursor string) string {
		if cursor == "c1" {
			return pages[1]
		}
		return pages[0]
	}
	got, err := serve(t, paged).OpenPullRequests(t.Context(), repo)
	want := []mergebot.HeadCheck{{Number: 3, Head: "head-3"}, {Number: 5, Head: "head-5"}, {Number: 8, Head: "head-8"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("open pull requests = %v, %v; want %v", got, err, want)
	}
	for name, answer := range map[string]func(string) string{
		"an error on the second page": func(cursor string) string {
			if cursor == "c1" {
				return `{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query."}]}`
			}
			return pages[0]
		},
		"a cursor that does not advance": func(string) string { return pages[0] },
	} {
		if got, err := serve(t, answer).OpenPullRequests(t.Context(), repo); err == nil {
			t.Errorf("with %s the list = %v, want an error", name, got)
		}
	}
	if got, err := mergebotgithub.New(listClient(t, 0, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a client with no App id asked %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	})).OpenPullRequests(t.Context(), repo); err == nil {
		t.Errorf("a client with no App id listed %v", got)
	}
}

func TestOpenPullRequestsSendsEachPagesExactBody(t *testing.T) {
	t.Parallel()
	var bodies []string
	reads := mergebotgithub.New(listClient(t, 42, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequests":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequests":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`)
	}))
	if got, err := reads.OpenPullRequests(t.Context(), repo); err != nil || len(got) != 0 {
		t.Fatalf("open pull requests = %v, %v; want none", got, err)
	}
	const query = `{"query":"query MergeBotOpenPullRequests($owner:String!,$name:String!,$cursor:String,$app:Int!,$check:String!){\n repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:100,after:$cursor){\n  nodes{number headRefOid commits(last:1){nodes{commit{oid checkSuites(first:2,filterBy:{appId:$app}){pageInfo{hasNextPage}\n   nodes{app{databaseId} commit{oid} checkRuns(first:10,filterBy:{checkName:$check,checkType:ALL}){pageInfo{hasNextPage} nodes{databaseId name conclusion}}}}}}}}\n  pageInfo{hasNextPage endCursor}\n }}\n}","variables":`
	want := []string{
		query + `{"app":42,"check":"merge-bot","cursor":null,"name":"widgets","owner":"acme"}}`,
		query + `{"app":42,"check":"merge-bot","cursor":"c1","name":"widgets","owner":"acme"}}`,
	}
	if !slices.Equal(bodies, want) {
		t.Errorf("the list sent %q, want exactly %q", bodies, want)
	}
}

func checkRunNode(id int64, name, conclusion string) map[string]any {
	return map[string]any{"databaseId": id, "name": name, "conclusion": conclusion}
}

func checkSuiteNode(app int64, oid string, more bool, runs ...map[string]any) map[string]any {
	return map[string]any{"app": map[string]any{"databaseId": app}, "commit": map[string]any{"oid": oid},
		"checkRuns": map[string]any{"pageInfo": map[string]any{"hasNextPage": more}, "nodes": runs}}
}

func TestOpenPullRequestsReadsEachHeadsMergeBotCheckOnItsPage(t *testing.T) {
	const app, open = 42, 250
	nodes := make([]map[string]any, open)
	for i := range nodes {
		n := i + 1
		head := "head-" + strconv.Itoa(n)
		last, more := head, false
		suites := []map[string]any{checkSuiteNode(app, head, false)}
		switch n {
		case 5:
			suites = []map[string]any{checkSuiteNode(app, head, false, checkRunNode(7, "merge-bot", "FAILURE"), checkRunNode(9, "merge-bot", "SUCCESS"))}
		case 6:
			suites = []map[string]any{checkSuiteNode(99, head, false, checkRunNode(11, "merge-bot", "SUCCESS")), checkSuiteNode(app, "another-commit", false, checkRunNode(12, "merge-bot", "SUCCESS")),
				checkSuiteNode(app, head, false, checkRunNode(13, "ci-ok", "SUCCESS"))}
		case 7:
			suites = []map[string]any{checkSuiteNode(app, head, true, checkRunNode(14, "merge-bot", "FAILURE"))}
		case 8:
			more = true
		case 9:
			last = "an-earlier-commit"
		case 100, 101, 250:
			suites = []map[string]any{checkSuiteNode(app, head, false, checkRunNode(int64(1000+n), "merge-bot", "SUCCESS"))}
		}
		commits := map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": last,
			"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": more}, "nodes": suites}}}}}
		nodes[i] = map[string]any{"number": n, "headRefOid": head, "commits": commits}
		if n == 10 {
			nodes[i]["commits"] = nil
		}
	}
	var mu sync.Mutex
	var queries, others []string
	reads := mergebotgithub.New(listClient(t, app, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
			others = append(others, r.Method+" "+r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body listQuery
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Variables["app"] != float64(app) || body.Variables["check"] != "merge-bot" {
			t.Errorf("query = %+v, %v; want the check runs of App %d named merge-bot", body, err, app)
		}
		cursor, _ := body.Variables["cursor"].(string)
		queries = append(queries, cursor)
		from := 0
		if cursor != "" {
			from, _ = strconv.Atoi(strings.TrimPrefix(cursor, "after-"))
		}
		to := min(from+100, open)
		answer, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
			"nodes": nodes[from:to], "pageInfo": map[string]any{"hasNextPage": to < open, "endCursor": "after-" + strconv.Itoa(to)}}}}})
		_, _ = w.Write(answer)
	}))
	got, err := reads.OpenPullRequests(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]mergebot.HeadCheck, open)
	for i := range want {
		n := i + 1
		want[i] = mergebot.HeadCheck{Number: n, Head: "head-" + strconv.Itoa(n), Read: true}
		switch n {
		case 5, 100, 101, 250:
			want[i].Check = "success"
		case 7, 8, 9, 10:
			want[i].Read = false
		}
	}
	var wrong []string
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			wrong = append(wrong, fmt.Sprintf("none where %+v", want[i]))
		case i >= len(want):
			wrong = append(wrong, fmt.Sprintf("%+v past the open pull requests", got[i]))
		case got[i] != want[i]:
			wrong = append(wrong, fmt.Sprintf("%+v where %+v", got[i], want[i]))
		}
	}
	if len(wrong) != 0 {
		t.Errorf("the list of %d differs from the %d open pull requests in %d places, the first: %v", len(got), open, len(wrong), wrong[:min(len(wrong), 8)])
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(queries, []string{"", "after-100", "after-200"}) || len(others) != 0 {
		t.Errorf("the list sent the queries after %q and the other reads %v; want 3 queries, one a page, and nothing else", queries, others)
	}
}

func TestOpenPullRequestsReadsTheWriterAppsRuns(t *testing.T) {
	const writer = 5341240
	for _, row := range []struct {
		name  string
		reads int64
	}{
		{"beside the reads' own App", 42},
		{"beside a client with no App id", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var asked []any
			reads := mergebotgithub.New(listClient(t, row.reads, func(w http.ResponseWriter, r *http.Request) {
				var body listQuery
				if r.URL.Path != "/graphql" || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				mu.Lock()
				asked = append(asked, body.Variables["app"])
				mu.Unlock()
				suites := []map[string]any{
					checkSuiteNode(42, "head-3", false, checkRunNode(21, "merge-bot", "FAILURE")),
					checkSuiteNode(writer, "head-3", false, checkRunNode(20, "merge-bot", "SUCCESS")),
				}
				commits := map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": "head-3",
					"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": suites}}}}}
				answer, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
					"nodes": []any{map[string]any{"number": 3, "headRefOid": "head-3", "commits": commits}}, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": "c1"}}}}})
				_, _ = w.Write(answer)
			})).WithWriterApp(writer, "legion-implementer")
			got, err := reads.OpenPullRequests(t.Context(), repo)
			mu.Lock()
			defer mu.Unlock()
			want := []mergebot.HeadCheck{{Number: 3, Head: "head-3", Check: "success", Read: true}}
			if err != nil || !slices.Equal(got, want) || !slices.Equal(asked, []any{float64(writer)}) {
				t.Fatalf("the list read by App %d with writer App %d = %v, %v, asking for the suites of Apps %v; want %v, asking for App %d's", row.reads, writer, got, err, asked, want, writer)
			}
		})
	}
}

func TestOpenPullRequestsListsUpToThirtyThousand(t *testing.T) {
	for _, row := range []struct {
		open, queries int
		whole         bool
	}{
		{17070, 171, true},
		{30000, 300, true},
		{30001, 300, false},
	} {
		t.Run(strconv.Itoa(row.open), func(t *testing.T) {
			var queries atomic.Int64
			reads := mergebotgithub.New(listClient(t, 42, func(w http.ResponseWriter, r *http.Request) {
				var body listQuery
				if r.URL.Path != "/graphql" || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				queries.Add(1)
				cursor, _ := body.Variables["cursor"].(string)
				from, _ := strconv.Atoi(cursor)
				to := min(from+100, row.open)
				nodes := make([]map[string]any, 0, to-from)
				for n := from + 1; n <= to; n++ {
					nodes = append(nodes, map[string]any{"number": n, "headRefOid": "head-" + strconv.Itoa(n)})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
					"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": to < row.open, "endCursor": strconv.Itoa(to)}}}}})
			}))
			got, err := reads.OpenPullRequests(t.Context(), repo)
			if row.whole && (err != nil || len(got) != row.open) || !row.whole && err == nil || queries.Load() != int64(row.queries) {
				t.Fatalf("a list of %d open pull requests = %d of them in %d queries, %v; want %d queries and a whole list %t",
					row.open, len(got), queries.Load(), err, row.queries, row.whole)
			}
		})
	}
}
