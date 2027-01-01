package githubapp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const suitesField = `{... on Commit{checkSuites(%s){nodes{databaseId status conclusion updatedAt app{databaseId}}pageInfo{hasNextPage endCursor}}}}`

// Four commits of two repositories go out in one request, each repository named once, and one of them
// asks for the page after a cursor. The answer has one commit with two suites and a further page, one
// that GitHub does not hold, one with an error of its own, and one with no suite. A reader that decided
// by the data alone would call the third commit one that GitHub does not hold.
func TestTheSuitesOfSeveralCommitsComeInOneRequest(t *testing.T) {
	sha := func(n int) string { return fmt.Sprintf("%040x", n) }
	asked := []SuitesAsked{{Owner: "acme", Repo: "web", SHA: sha(1)}, {Owner: "octo", Repo: "app", SHA: sha(2)},
		{Owner: "acme", Repo: "web", SHA: sha(3), After: "page-2"}, {Owner: "octo", Repo: "app", SHA: sha(4)}}
	answer := `{"data":{"r0":{"h0":{"checkSuites":{"nodes":[
			{"databaseId":52000000001,"status":"COMPLETED","conclusion":"FAILURE","updatedAt":"2026-12-18T10:00:00Z","app":{"databaseId":15368}},
			{"databaseId":52000000002,"status":"QUEUED","conclusion":null,"updatedAt":"2026-12-18T10:00:01Z","app":null}],
			"pageInfo":{"hasNextPage":true,"endCursor":"page-2"}}},"h2":null},
		"r1":{"h1":null,"h3":{"checkSuites":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}},"rateLimit":{"cost":1}},
		"errors":[{"type":"SERVICE_UNAVAILABLE","path":["r0","h2","checkSuites"],"message":"try again"}]}`
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, answer) })
	got, status, err := client.SuitesOfCommits(t.Context(), "installation-token", asked)
	if err != nil || status != http.StatusOK || len(got) != len(asked) {
		t.Fatalf("SuitesOfCommits = %+v, %d, %v; want an answer for each commit", got, status, err)
	}
	if failed := got[2].Err; failed == nil || !strings.Contains(failed.Error(), "SERVICE_UNAVAILABLE") || got[2].Known {
		t.Errorf("the commit with an error of its own reads %+v, want that error", got[2])
	}
	got[2] = CommitSuites{}
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	want := []CommitSuites{{Known: true, Next: "page-2", Suites: []SuiteState{
		{ID: 52000000001, AppID: 15368, Status: "COMPLETED", Conclusion: "FAILURE", UpdatedAt: at},
		{ID: 52000000002, Status: "QUEUED", UpdatedAt: at.Add(time.Second)}}}, {}, {}, {Known: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SuitesOfCommits = %+v, want %+v", got, want)
	}
	if fake.sent() != 1 {
		t.Errorf("GitHub got %d requests, want one", fake.sent())
	}
	var sent struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(fake.last(t).body), &sent); err != nil {
		t.Fatal(err)
	}
	wantQuery := `query($h0:GitObjectID!,$h1:GitObjectID!,$a2:String!,$h2:GitObjectID!,$h3:GitObjectID!,$o0:String!,$n0:String!,$o1:String!,$n1:String!){` +
		`r0:repository(owner:$o0,name:$n0){h0:object(oid:$h0)` + fmt.Sprintf(suitesField, "first:100") +
		`h2:object(oid:$h2)` + fmt.Sprintf(suitesField, "first:100,after:$a2") + `}` +
		`r1:repository(owner:$o1,name:$n1){h1:object(oid:$h1)` + fmt.Sprintf(suitesField, "first:100") +
		`h3:object(oid:$h3)` + fmt.Sprintf(suitesField, "first:100") + `}rateLimit{cost}}`
	if sent.Query != wantQuery {
		t.Errorf("the query is\n%s\nwant\n%s", sent.Query, wantQuery)
	}
	wantVariables := map[string]string{"h0": sha(1), "h1": sha(2), "a2": "page-2", "h2": sha(3), "h3": sha(4), "o0": "acme", "n0": "web", "o1": "octo", "n1": "app"}
	if !reflect.DeepEqual(sent.Variables, wantVariables) {
		t.Errorf("the variables are %v, want %v", sent.Variables, wantVariables)
	}
}

// An answer that says nothing of a commit is no proof that GitHub does not hold it: the whole query
// fails, or the commit has an error. A repository that GitHub does not show gives each of its commits
// that error, and the query that spends the limit's last point is answered with its data.
func TestAnAnswerThatNamesNoSuitesIsAnError(t *testing.T) {
	asked := []SuitesAsked{{Owner: "acme", Repo: "web", SHA: checkRunCommit}, {Owner: "octo", Repo: "app", SHA: checkRunCommit}}
	const suites = `{"checkSuites":{"nodes":[],"pageInfo":{"hasNextPage":false}}}`
	for _, row := range []struct {
		name, body  string
		status      int
		spent       bool
		whole       bool
		wantStatus  int
		first, next bool
	}{
		{name: "a server error", body: `{"message":"Bad Gateway"}`, status: http.StatusBadGateway, wantStatus: http.StatusBadGateway},
		{name: "no data and no error", body: `{"data":null}`, status: http.StatusOK, whole: true},
		{name: "an error of the whole query", body: `{"data":null,"errors":[{"message":"Something went wrong while executing your query."}]}`,
			status: http.StatusOK, whole: true},
		{name: "a repository that GitHub does not show", status: http.StatusOK, wantStatus: http.StatusOK, next: true,
			body: `{"data":{"r0":{"h0":` + suites + `},"r1":null},"errors":[{"type":"NOT_FOUND","path":["r1"],"message":"Could not resolve to a Repository"}]}`},
		{name: "a commit that the answer leaves out", body: `{"data":{"r0":{},"r1":{"h1":` + suites + `}}}`, status: http.StatusOK,
			wantStatus: http.StatusOK, first: true},
		{name: "a commit without its list", body: `{"data":{"r0":{"h0":{"checkSuites":null}},"r1":{"h1":` + suites + `}}}`, status: http.StatusOK,
			wantStatus: http.StatusOK, first: true},
		{name: "the limit's last point", body: `{"data":{"r0":{"h0":` + suites + `},"r1":{"h1":` + suites + `}}}`, status: http.StatusOK, spent: true,
			wantStatus: http.StatusOK},
		{name: "a query that the spent limit refuses", body: `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`,
			status: http.StatusOK, spent: true, whole: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				if row.spent {
					w.Header().Set("X-RateLimit-Resource", "graphql")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}})
			_, pemText := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.suites", PEM: pemText}, base, WithLimits(&holdingLimits{}))
			if err != nil {
				t.Fatal(err)
			}
			ctx, _ := githubreads.Begin(t.Context(), githubreads.Read("ci_repair_question"))
			got, status, err := client.SuitesOfCommits(ctx, "installation-token", asked)
			if row.whole {
				if err == nil {
					t.Fatalf("SuitesOfCommits = %+v, %d; want an error of the whole query", got, status)
				}
				return
			}
			if err != nil || status != row.wantStatus {
				t.Fatalf("SuitesOfCommits = %+v, %d, %v; want %d", got, status, err, row.wantStatus)
			}
			if status != http.StatusOK {
				return
			}
			if (got[0].Err != nil) != row.first || (got[1].Err != nil) != row.next || got[0].Known == row.first || got[1].Known == row.next {
				t.Errorf("the commits read %+v, want an error for the first %v and for the second %v", got, row.first, row.next)
			}
		})
	}
}
