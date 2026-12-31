package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const checkRunCommit = "0123456789abcdef0123456789abcdef01234567"

func TestCheckRunReadsTheNameAndCommitOfOneRun(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":97,"name":"go-checks (linux, 1.27)","head_sha":%q,"status":"in_progress","app":{"id":15368}}`, checkRunCommit)
	})

	run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97)
	if err != nil {
		t.Fatalf("CheckRun: %v", err)
	}
	if sent := fake.last(t); sent.method != http.MethodGet || sent.path != "/repos/acme/web/check-runs/97" || sent.query != "" {
		t.Fatalf("CheckRun asked for %s %s?%s, want GET /repos/acme/web/check-runs/97", sent.method, sent.path, sent.query)
	}
	if want := (CheckRun{ID: 97, Name: "go-checks (linux, 1.27)", HeadSHA: checkRunCommit, AppID: 15368}); run != want {
		t.Fatalf("CheckRun = %+v, want %+v", run, want)
	}
}

func TestCheckRunWithoutAnAppAnswersZeroAppID(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":97,"name":"go-checks","head_sha":%q,"app":null}`, checkRunCommit)
	})
	run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97)
	if err != nil {
		t.Fatal(err)
	}
	if run.AppID != 0 {
		t.Fatalf("AppID = %d, want 0", run.AppID)
	}
}

func TestCheckRunGitHubCannotShowIsUnreadable(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})

	if _, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); !errors.Is(err, ErrRepositoryUnreadable) {
		t.Fatalf("CheckRun of a run GitHub answers 404 for: %v, want ErrRepositoryUnreadable", err)
	}
}

func TestCheckRunRefusesAnAnswerThatIsNotTheRun(t *testing.T) {
	for name, body := range map[string]string{
		"another id":     fmt.Sprintf(`{"id":98,"name":"go-checks","head_sha":%q}`, checkRunCommit),
		"no name":        fmt.Sprintf(`{"id":97,"name":"","head_sha":%q}`, checkRunCommit),
		"a short commit": `{"id":97,"name":"go-checks","head_sha":"0123456"}`,
		"no commit":      `{"id":97,"name":"go-checks"}`,
		"not JSON":       `<html>`,
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
			if run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); err == nil {
				t.Fatalf("CheckRun of %s = %+v, want an error", body, run)
			}
		})
	}
}

func TestCheckRunWithNoAppKey(t *testing.T) {
	var client *Client
	if _, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CheckRun on a nil client: %v, want ErrNoAppKey", err)
	}
}

func TestCheckRunWritesSendTheRunAndItsOutput(t *testing.T) {
	var body map[string]any
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the write: %v", err)
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		fmt.Fprint(w, `{"id":4242}`)
	})
	id, err := client.CreateCheckRun(context.Background(), "installation-token", "acme", "web", CheckRunPost{
		Name: "merge-window", HeadSHA: checkRunCommit, Conclusion: "failure", Title: "Held by #7", Summary: "#9 waits for #7.", ExternalID: checkRunCommit,
	})
	if err != nil || id != 4242 {
		t.Fatalf("CreateCheckRun = %d, %v; want 4242", id, err)
	}
	if sent := fake.last(t); sent.method != http.MethodPost || sent.path != "/repos/acme/web/check-runs" {
		t.Fatalf("CreateCheckRun sent %s %s, want POST /repos/acme/web/check-runs", sent.method, sent.path)
	}
	completed, _ := body["completed_at"].(string)
	delete(body, "completed_at")
	want := map[string]any{"name": "merge-window", "head_sha": checkRunCommit, "status": "completed", "conclusion": "failure", "external_id": checkRunCommit,
		"output": map[string]any{"title": "Held by #7", "summary": "#9 waits for #7."}}
	if !reflect.DeepEqual(body, want) || completed == "" {
		t.Fatalf("CreateCheckRun posted %v at %q, want %v and a completed_at", body, completed, want)
	}
	if err := client.UpdateCheckRunOutput(context.Background(), "installation-token", "acme", "web", 4242, "Held by #8", "#9 waits for #8."); err != nil {
		t.Fatalf("UpdateCheckRunOutput: %v", err)
	}
	if sent := fake.last(t); sent.method != http.MethodPatch || sent.path != "/repos/acme/web/check-runs/4242" {
		t.Fatalf("UpdateCheckRunOutput sent %s %s, want PATCH /repos/acme/web/check-runs/4242", sent.method, sent.path)
	}
	if want := map[string]any{"output": map[string]any{"title": "Held by #8", "summary": "#9 waits for #8."}}; !reflect.DeepEqual(body, want) {
		t.Fatalf("UpdateCheckRunOutput patched %v, want %v", body, want)
	}
}

func TestCheckRunWritesRefused(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
		names  string
	}{
		"a refusal":            {http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, "status 403"},
		"an answer with no id": {http.StatusCreated, `{}`, "no run id"},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(answer.status)
				fmt.Fprint(w, answer.body)
			})
			id, err := client.CreateCheckRun(context.Background(), "installation-token", "acme", "web", CheckRunPost{Name: "merge-window", HeadSHA: checkRunCommit, Conclusion: "success"})
			if err == nil || !strings.Contains(err.Error(), answer.names) {
				t.Fatalf("CreateCheckRun = %d, %v; want an error naming %q", id, err, answer.names)
			}
		})
	}
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	if err := client.UpdateCheckRunOutput(context.Background(), "installation-token", "acme", "web", 4242, "t", "s"); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("UpdateCheckRunOutput of a run GitHub cannot find: %v, want an error naming status 404", err)
	}
}

func TestCreateCheckRunPostsInProgressWithNoConclusion(t *testing.T) {
	var body map[string]any
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	id, err := client.CreateCheckRun(t.Context(), "token", "acme", "web", CheckRunPost{
		Name: "merge-bot", HeadSHA: checkRunCommit, Status: "in_progress", Conclusion: "failure", ExternalID: "intent",
	})
	if err != nil || id != 501 {
		t.Fatalf("create = %d, %v", id, err)
	}
	if body["status"] != "in_progress" {
		t.Fatalf("status = %v, want in_progress", body["status"])
	}
	for _, key := range []string{"conclusion", "completed_at"} {
		if _, present := body[key]; present {
			t.Fatalf("in_progress posted %s: %v", key, body)
		}
	}
}

func TestCompleteCheckRunPatchesStatusConclusionAndOutput(t *testing.T) {
	var body map[string]any
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	if err := client.CompleteCheckRun(t.Context(), "token", "acme", "web", 501, "failure", "CI failed", "see the run"); err != nil {
		t.Fatal(err)
	}
	sent := fake.last(t)
	if sent.method != http.MethodPatch || sent.path != "/repos/acme/web/check-runs/501" ||
		body["status"] != "completed" || body["conclusion"] != "failure" || body["completed_at"] == nil ||
		!reflect.DeepEqual(body["output"], map[string]any{"title": "CI failed", "summary": "see the run"}) {
		t.Fatalf("patch %v: %v", sent, body)
	}
}

func TestCheckRunWritesSendTheirExactBodies(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = fmt.Fprint(w, `{"id":4242}`)
	})
	client.now = func() time.Time {
		return time.Date(2026, time.December, 29, 12, 0, 0, 987654321, time.FixedZone("", 2*60*60))
	}
	check := func(name string, err error, want string) {
		t.Helper()
		if got := fake.last(t).body; err != nil || got != want {
			t.Errorf("%s sent %s, %v; want exactly %s", name, got, err, want)
		}
	}
	for _, row := range []struct {
		name string
		run  CheckRunPost
		want string
	}{
		{
			"a completed run",
			CheckRunPost{Name: "merge-window", HeadSHA: checkRunCommit, Conclusion: "failure", Title: "Held by #7", Summary: "a < b & c > d", ExternalID: "intent"},
			`{"completed_at":"2026-12-29T10:00:00Z","conclusion":"failure","external_id":"intent","head_sha":"0123456789abcdef0123456789abcdef01234567","name":"merge-window","output":{"title":"Held by #7","summary":"a \u003c b \u0026 c \u003e d"},"status":"completed"}`,
		},
		{
			"a completed run with every optional value empty",
			CheckRunPost{Name: "merge-window", HeadSHA: checkRunCommit},
			`{"completed_at":"2026-12-29T10:00:00Z","conclusion":"","external_id":"","head_sha":"0123456789abcdef0123456789abcdef01234567","name":"merge-window","output":{"title":"","summary":""},"status":"completed"}`,
		},
		{
			"an in-progress run given a conclusion",
			CheckRunPost{Name: "merge-bot", HeadSHA: checkRunCommit, Status: "in_progress", Conclusion: "failure", ExternalID: "intent"},
			`{"external_id":"intent","head_sha":"0123456789abcdef0123456789abcdef01234567","name":"merge-bot","output":{"title":"","summary":""},"status":"in_progress"}`,
		},
	} {
		_, err := client.CreateCheckRun(t.Context(), "installation-token", "acme", "web", row.run)
		check("CreateCheckRun of "+row.name, err, row.want)
	}
	err := client.UpdateCheckRunOutput(t.Context(), "installation-token", "acme", "web", 4242, "Held by #8", "#9 waits for #8.")
	check("UpdateCheckRunOutput", err, `{"output":{"title":"Held by #8","summary":"#9 waits for #8."}}`)
	err = client.UpdateCheckRunOutput(t.Context(), "installation-token", "acme", "web", 4242, "", "")
	check("UpdateCheckRunOutput with an empty output", err, `{"output":{"title":"","summary":""}}`)
	err = client.CompleteCheckRun(t.Context(), "installation-token", "acme", "web", 4242, "failure", "CI failed", "see the run")
	check("CompleteCheckRun", err, `{"completed_at":"2026-12-29T10:00:00Z","conclusion":"failure","output":{"title":"CI failed","summary":"see the run"},"status":"completed"}`)
	err = client.CompleteCheckRun(t.Context(), "installation-token", "acme", "web", 4242, "", "", "")
	check("CompleteCheckRun with every value empty", err, `{"completed_at":"2026-12-29T10:00:00Z","conclusion":"","output":{"title":"","summary":""},"status":"completed"}`)
}

func TestCheckRunsAtReadsEachRunsExternalID(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/commits/"+checkRunCommit+"/check-runs" || r.URL.Query().Get("check_name") != "merge-bot" {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":501,"name":"merge-bot","head_sha":%q,"external_id":"one"},{"id":502,"name":"merge-bot","head_sha":%q,"external_id":"two"}]}`, checkRunCommit, checkRunCommit)
	})
	runs, err := client.CheckRunsAt(t.Context(), "token", "acme", "web", checkRunCommit, "merge-bot")
	if err != nil || len(runs) != 2 || runs[0].ExternalID != "one" || runs[1].ExternalID != "two" {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
}

func TestCheckRunsAtReadsLargeCheckOutputs(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"total_count":9,"check_runs":[`)
		for i := range 9 {
			if i != 0 {
				_, _ = fmt.Fprint(w, ",")
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":"merge-bot","head_sha":%q,"external_id":"intent","output":{"summary":%q,"text":%q}}`, i+1, checkRunCommit, strings.Repeat("s", 65535), strings.Repeat("t", 65535))
		}
		_, _ = fmt.Fprint(w, `]}`)
	})
	runs, err := client.CheckRunsAt(t.Context(), "token", "acme", "web", checkRunCommit, "merge-bot")
	if err != nil || len(runs) != 9 {
		t.Fatalf("runs=%d err=%v, want all 9 runs", len(runs), err)
	}
}

func TestCheckRunsAtReadsStatusAndConclusionOnEveryPage(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			githubtest.LinkNextPage(w, r, 2)
			_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":501,"name":"merge-bot","head_sha":%q,"status":"in_progress","external_id":"intent"}]}`, checkRunCommit)
		case "2":
			_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":502,"name":"merge-bot","head_sha":%q,"status":"completed","conclusion":"success","external_id":"intent"}]}`, checkRunCommit)
		default:
			t.Errorf("unexpected page %s", r.URL)
			w.WriteHeader(400)
		}
	})
	runs, err := client.CheckRunsAt(t.Context(), "token", "acme", "web", checkRunCommit, "merge-bot")
	if err != nil || len(runs) != 2 || runs[0].Status != "in_progress" || runs[1].Status != "completed" || runs[1].Conclusion != "success" {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}

func (f *pollGitHub) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

type rawCIRead struct {
	name, method, path, query string
	read                      func(ctx context.Context, client *Client) ([]byte, int, error)
}

var rawCIReads = []rawCIRead{
	{"check run", http.MethodGet, "/repos/acme/web/check-runs/97", "", func(ctx context.Context, c *Client) ([]byte, int, error) {
		return c.CheckRunJSON(ctx, "installation-token", "acme", "web", 97)
	}},
	{"check suite", http.MethodGet, "/repos/acme/web/check-suites/9001", "", func(ctx context.Context, c *Client) ([]byte, int, error) {
		return c.CheckSuiteJSON(ctx, "installation-token", "acme", "web", 9001)
	}},
	{"workflow run", http.MethodGet, "/repos/acme/web/actions/runs/50405667600", "", func(ctx context.Context, c *Client) ([]byte, int, error) {
		return c.WorkflowRunJSON(ctx, "installation-token", "acme", "web", 50405667600)
	}},
	{"workflow run attempt", http.MethodGet, "/repos/acme/web/actions/runs/50405667600/attempts/2", "", func(ctx context.Context, c *Client) ([]byte, int, error) {
		return c.WorkflowRunAttemptJSON(ctx, "installation-token", "acme", "web", 50405667600, 2)
	}},
	{"workflow job", http.MethodGet, "/repos/acme/web/actions/jobs/901", "", func(ctx context.Context, c *Client) ([]byte, int, error) {
		return c.WorkflowJobJSON(ctx, "installation-token", "acme", "web", 901)
	}},
	{"suite runs page", http.MethodGet, "/repos/acme/web/check-suites/9001/check-runs", "filter=latest&page=1&per_page=100", firstSuiteRunsPage},
}

func firstSuiteRunsPage(ctx context.Context, c *Client) (body []byte, status int, err error) {
	listed := c.ListSuiteCheckRuns(ctx, "installation-token", "acme", "web", 9001, 30, func(pageBody []byte, pageStatus int, pageErr error) (bool, error) {
		body, status, err = pageBody, pageStatus, pageErr
		return true, nil
	})
	if listed != nil {
		return nil, 0, listed
	}
	return body, status, err
}

// Each raw CI reader sends exactly its object's request, and answers GitHub's body byte for byte
// with GitHub's status, a 403 that names no limit, a 404 and a 502 included, with no error: the
// repair publishes what GitHub answered, and only a read GitHub gave no answer to is an error.
func TestEachRawCIReaderAnswersGitHubsBodyAndStatus(t *testing.T) {
	for _, read := range rawCIReads {
		for _, status := range []int{http.StatusOK, http.StatusForbidden, http.StatusNotFound, http.StatusBadGateway} {
			t.Run(read.name+"/"+strconv.Itoa(status), func(t *testing.T) {
				answer := fmt.Sprintf(`{ "id" : 97,  "answered": %d }`, status)
				client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
					fmt.Fprint(w, answer)
				})
				body, got, err := read.read(t.Context(), client)
				if err != nil {
					t.Fatalf("read: %v, want GitHub's %d as an answer", err, status)
				}
				if got != status || string(body) != answer {
					t.Fatalf("read = %d %q, want %d %q", got, body, status, answer)
				}
				if n := fake.sent(); n != 1 {
					t.Fatalf("GitHub was sent %d requests, want 1", n)
				}
				if sent := fake.last(t); sent.method != read.method || sent.path != read.path || sent.query != read.query {
					t.Fatalf("read asked for %s %s?%s, want %s %s?%s", sent.method, sent.path, sent.query, read.method, read.path, read.query)
				}
			})
		}
	}
}

// A raw CI read GitHub refuses with a rate limit is that *RateLimitError and no answer: 403 with
// no requests remaining, 403 with GitHub's secondary-limit wording and a Retry-After, a 403 whose
// only evidence is that wording with a JSON escape in it, a 403 whose wording comes after a JSON
// syntax error, 429, and a 429 whose body is cut off
// before its declared length. The repair tells a refusal from an answer by it, and publishes no
// answer for a refusal. The controls: a reader that answered the refusal's status as GitHub's
// answer returns no error, and a client that returned the cut-off body's read error returns no
// limit.
func TestARawCIReadGitHubRefusesWithARateLimitIsTheLimit(t *testing.T) {
	refusals := []struct {
		name   string
		refuse http.HandlerFunc
	}{
		{"no requests remaining", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 7."}`)
		}},
		{"secondary limit", func(w http.ResponseWriter, _ *http.Request) { githubtest.WriteSecondaryLimit(w, "30") }},
		{"secondary limit, escaped", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"You have exceeded a secondary rate\u0020limit."}`)
		}},
		{"secondary limit after a JSON syntax error", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Forbidden" You have exceeded a secondary rate limit.}`)
		}},
		{"too many requests", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"message":"Too Many Requests"}`)
		}},
		{"too many requests, cut off", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"message":`)
		}},
	}
	for _, read := range rawCIReads {
		for _, refusal := range refusals {
			t.Run(read.name+"/"+refusal.name, func(t *testing.T) {
				client, fake := startPollGitHub(t, refusal.refuse)
				body, status, err := read.read(t.Context(), client)
				if limited, ok := AsRateLimit(err); !ok || limited.Held {
					t.Fatalf("read = %d %q, %v; want GitHub's rate limit", status, body, err)
				}
				if body != nil || status != 0 {
					t.Fatalf("the refused read answered %d %q, want no answer", status, body)
				}
				if n := fake.sent(); n != 1 {
					t.Fatalf("GitHub was sent %d requests, want 1", n)
				}
			})
		}
	}
}

const statusContextQueryText = `query($owner:String!,$name:String!,$oid:GitObjectID!,$context:String!){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{status{context(name:$context){context state description targetUrl createdAt}}}}}rateLimit{cost}}`

// StatusContextJSON asks for one context of one commit in one GraphQL request, a query that selects
// the context by name and the query's own rateLimit cost, with its four variables, and answers
// GitHub's whole JSON answer and status, a 502 included.
func TestStatusContextJSONAsksForOneContextInOneGraphQLRequest(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			answer := `{"data":{"repository":{"object":{"status":{"context":{"context":"ci/marked","state":"FAILURE","description":"1 failed","targetUrl":null,"createdAt":"2026-12-18T10:00:00Z"}}}}}}`
			if status != http.StatusOK {
				answer = `{"message":"Bad Gateway"}`
			}
			var sent struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					t.Errorf("decode the GraphQL request: %v", err)
				}
				w.WriteHeader(status)
				fmt.Fprint(w, answer)
			})
			body, got, err := client.StatusContextJSON(t.Context(), "installation-token", "acme", "web", checkRunCommit, "ci/marked")
			if err != nil {
				t.Fatalf("StatusContextJSON: %v, want GitHub's %d as an answer", err, status)
			}
			if got != status || string(body) != answer {
				t.Fatalf("StatusContextJSON = %d %q, want %d %q", got, body, status, answer)
			}
			if n := fake.sent(); n != 1 {
				t.Fatalf("GitHub was sent %d requests, want 1", n)
			}
			if request := fake.last(t); request.method != http.MethodPost || request.path != "/graphql" {
				t.Fatalf("StatusContextJSON sent %s %s, want POST /graphql", request.method, request.path)
			}
			var compact strings.Builder
			for _, line := range strings.Split(sent.Query, "\n") {
				selected, _, _ := strings.Cut(line, "#")
				compact.WriteString(strings.Join(strings.Fields(selected), ""))
			}
			if !strings.Contains(compact.String(), "context(name:$context)") || !strings.Contains(compact.String(), "rateLimit{cost}") {
				t.Fatalf("query = %q, want one status context by name and the query's rateLimit { cost }", sent.Query)
			}
			want := map[string]any{"owner": "acme", "name": "web", "oid": checkRunCommit, "context": "ci/marked"}
			if !reflect.DeepEqual(sent.Variables, want) {
				t.Fatalf("variables = %v, want %v", sent.Variables, want)
			}
			wantBody := `{"query":"` + statusContextQueryText + `","variables":{"context":"ci/marked","name":"web","oid":"0123456789abcdef0123456789abcdef01234567","owner":"acme"}}`
			if got := fake.last(t).body; got != wantBody {
				t.Fatalf("StatusContextJSON sent %s, want exactly %s", got, wantBody)
			}
		})
	}
}

// A status query GitHub answered with the requested status while asking for a wait before the next
// one is the answer: the query that spends the installation's last GraphQL point is answered 200
// with its data and no requests remaining, and the client records the wait for the next query. A
// 200 whose errors entry says the budget is spent, a 200 with no data, and a 200 that names no
// status of the context, each with no requests remaining, stay the limit. The controls: a reader
// that returned every GraphQL limit as an error drops the answer GitHub gave, and one that kept
// any 200 with no limit wording keeps the empty ones.
func TestAStatusQueryAnsweredWithItsDataAndAWaitIsTheAnswer(t *testing.T) {
	data := `{"data":{"repository":{"object":{"status":{"context":{"context":"ci/marked","state":"SUCCESS","description":"ok","targetUrl":null,"createdAt":"2026-12-18T10:00:00Z"}}}}}}`
	for _, row := range []struct {
		name     string
		body     string
		answered bool
	}{
		{name: "the query that spent the last point", body: data, answered: true},
		{name: "a query refused for a spent budget", body: `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`},
		{name: "a 200 with no data", body: `{"data":null}`},
		{name: "a 200 that names no status of the context", body: `{"data":{"repository":{"object":{"status":{"context":null}}}}}`},
		{name: "a context with the wrong JSON type", body: `{"data":{"repository":{"object":{"status":{"context":true}}}}}`},
		{name: "a context object missing the status fields", body: `{"data":{"repository":{"object":{"status":{"context":{}}}}}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Resource", "graphql")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
				fmt.Fprint(w, row.body)
			}})
			_, pemText := githubtest.Key(t)
			limits := &holdingLimits{}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.status", PEM: pemText}, base, WithLimits(limits))
			if err != nil {
				t.Fatal(err)
			}
			ctx, attempt := githubreads.Begin(t.Context(), githubreads.Read("ci_repair"))
			body, status, err := client.StatusContextJSON(ctx, "installation-token", "acme", "web", checkRunCommit, "ci/marked")
			if row.answered {
				if err != nil || status != http.StatusOK || string(body) != data {
					t.Fatalf("StatusContextJSON = %d %q, %v; want GitHub's 200 and its data", status, body, err)
				}
			} else if _, ok := AsRateLimit(err); !ok || body != nil || status != 0 {
				t.Fatalf("StatusContextJSON = %d %q, %v; want the limit and no answer", status, body, err)
			}
			if sent, failed, cause := attempt.Outcome(); !sent || failed == row.answered {
				t.Errorf("status query recorded sent=%t, failed=%t, cause=%q; want sent=true, failed=%t", sent, failed, cause, !row.answered)
			}
			if len(limits.recordedScopes()) != 1 {
				t.Errorf("the client recorded the waits %v, want one for the next query", limits.recordedScopes())
			}
		})
	}
}

// A status query GitHub refuses with a rate limit is that *RateLimitError and no answer, recorded
// as a wait for the next query: 403 with no points remaining, a 403 whose only evidence is
// rate-limit wording with a JSON escape in it, 429, a 429 with a Retry-After whose
// body is cut off before its declared length, and a 200 whose errors entry says the budget is
// spent or names a secondary limit, whole, cut off after the entry, or cut off inside it once the
// entry's type or message has arrived whole, an entry whose type GitHub's JSON escapes counting as
// its decoded value. A 200 cut off inside its data, inside an entry that names no limit, or
// inside the name of the entry's type is no limit: the read failed, with no wait recorded. The
// controls: a client that returned a cut-off body's read error returns no limit and records no
// wait for the refusals, and one that read RATE_LIMITED anywhere in a cut-off 200 holds the
// answer whose data carries it.
func TestAStatusQueryGitHubRefusesWithARateLimitIsTheLimit(t *testing.T) {
	cutOff := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+100))
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	for _, row := range []struct {
		name    string
		refuse  http.HandlerFunc
		limited bool
	}{
		{"no points remaining", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 7."}`)
		}, true},
		{"a 403 whose only evidence is escaped rate-limit wording", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate\u0020limit exceeded for installation ID 7."}`)
		}, true},
		{"too many requests", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"message":"Too Many Requests"}`)
		}, true},
		{"a 200 refusal whose type is escaped", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"data":null,"errors":[{"type":"RATE\u005fLIMITED","message":"API rate limit exceeded for installation"}]}`)
		}, true},
		{"too many requests, cut off", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "30")
			cutOff(http.StatusTooManyRequests, `{"message":`)(w, r)
		}, true},
		{"a 200 refusal, cut off", cutOff(http.StatusOK, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`), true},
		{"a 200 refusal, cut off mid-envelope",
			cutOff(http.StatusOK, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]`), true},
		{"a 403 refusal whose errors are cut off",
			cutOff(http.StatusForbidden, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"was submitted too quickly"}]`), true},
		{"a 200 refusal, cut off inside its entry",
			cutOff(http.StatusOK, `{"data":null,"errors":[{"type":"RATE_LIMITED","mess`), true},
		{"a 200 cut off after an escaped RATE_LIMITED type",
			cutOff(http.StatusOK, `{"data":null,"errors":[{"type":"RATE\u005fLIMITED"`), true},
		{"a 200 cut off after its entry's secondary-limit message",
			cutOff(http.StatusOK, `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit."`), true},
		{"a 200 cut off inside an entry that names no limit",
			cutOff(http.StatusOK, `{"data":null,"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository."`), false},
		{"a 200 cut off inside the name of its entry's type",
			cutOff(http.StatusOK, `{"data":null,"errors":[{"type":"RATE_LIM`), false},
		{"a 200 whose cut-off data holds an errors array",
			cutOff(http.StatusOK, `{"data":{"repository":{"notes":"errors","errors":[{"type":"RATE_LIMITED"}]`), false},
		{"an answer, cut off", cutOff(http.StatusOK, `{"data":{"repository":`), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: row.refuse})
			_, pemText := githubtest.Key(t)
			limits := &holdingLimits{}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.status", PEM: pemText}, base, WithLimits(limits))
			if err != nil {
				t.Fatal(err)
			}
			body, status, err := client.StatusContextJSON(t.Context(), "installation-token", "acme", "web", checkRunCommit, "ci/marked")
			limited, ok := AsRateLimit(err)
			if ok != row.limited || err == nil || body != nil || ok && limited.Held {
				t.Fatalf("StatusContextJSON = %d %q, %v; want no answer and a rate limit %t", status, body, err, row.limited)
			}
			want := 0
			if row.limited {
				want = 1
			}
			if recorded := limits.recordedScopes(); len(recorded) != want {
				t.Errorf("the client recorded the waits %v, want %d", recorded, want)
			}
		})
	}
}

// A status query refusal GitHub cut off after its errors entries is held where the same refusal
// served whole is held. A 429 whose errors entry says the installation's points are spent holds
// that installation's GraphQL points, cut off or not, and not the App's queries and the
// installation's other calls, which a secondary limit holds. A cut-off refusal is marked
// incomplete, and its text leaves out the bytes that arrived, which are not GitHub's whole
// refusal. The controls: a 403 with no points remaining holds the installation's points, and a
// 429 whose errors entry names a secondary limit holds the App's queries and the installation,
// whole and cut off alike, and a whole refusal is not marked incomplete. A 429 whose top-level
// message names a secondary limit beside an entry that says the points are spent holds as the
// secondary limit, cut off after that whole message or not. A 429, and a 403, whose entry's
// secondary-limit message is cut off inside its string beside a spent type hold as the secondary
// limit too, also when the wording holds a JSON escape: a refusal at those statuses carries no
// data, so the decoded text of its body names the limit, and a cut inside an escape after the
// wording leaves the wording before it. A 502 whose entry's type says the points are spent holds
// the installation's points, and a 502 whose top-level message names a secondary limit holds the
// App's queries and the installation, whole or cut off after that type or message.
func TestACutOffStatusQueryRefusalIsHeldWhereTheWholeRefusalIsHeld(t *testing.T) {
	const spent = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]`
	const secondary = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit."}]`
	const worded = `{"message":"You have exceeded a secondary rate limit.","errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]`
	const insideMessage = `{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit.`
	const escaped = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate\u0020limit."}]`
	const insideEscaped = `{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate\u0020limit.`
	const afterWording = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit.\u0020Wait."}]`
	const insideEscape = `{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit.\u00`
	const topLevel = `{"message":"You have exceeded a secondary rate limit.","errors":[{"type":"OTHER"}]`
	reset := strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)
	for _, row := range []struct {
		name   string
		status int
		header map[string]string
		errors string
		want   []string
		cut    string
	}{
		{"a 429 whose errors say the points are spent", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, spent,
			[]string{GraphQLInstallationScope(7)}, ""},
		{"a 403 with no points remaining", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, spent,
			[]string{GraphQLInstallationScope(7)}, ""},
		{"a 429 whose errors name a secondary limit", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, secondary,
			[]string{GraphQLScope, InstallationScope(7)}, ""},
		{"a 429 whose message names a secondary limit beside spent points", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, worded,
			[]string{GraphQLScope, InstallationScope(7)}, ""},
		{"a 429 whose entry's secondary-limit message is cut inside its string", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, secondary,
			[]string{GraphQLScope, InstallationScope(7)}, insideMessage},
		{"a 403 whose entry's secondary-limit message is cut inside its string", http.StatusForbidden, map[string]string{"Retry-After": "30"}, secondary,
			[]string{GraphQLScope, InstallationScope(7)}, insideMessage},
		{"a 429 whose entry's escaped secondary-limit message is cut inside its string", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, escaped,
			[]string{GraphQLScope, InstallationScope(7)}, insideEscaped},
		{"a 403 whose entry's escaped secondary-limit message is cut inside its string", http.StatusForbidden, map[string]string{"Retry-After": "30"}, escaped,
			[]string{GraphQLScope, InstallationScope(7)}, insideEscaped},
		{"a 502 whose entry's type says the points are spent", http.StatusBadGateway, nil, spent,
			[]string{GraphQLInstallationScope(7)}, `{"data":null,"errors":[{"type":"RATE\u005fLIMITED"`},
		{"a 429 whose entry's secondary-limit message is cut inside an escape after its wording", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, afterWording,
			[]string{GraphQLScope, InstallationScope(7)}, insideEscape},
		{"a 502 whose top-level message names a secondary limit", http.StatusBadGateway, nil, topLevel,
			[]string{GraphQLScope, InstallationScope(7)}, `{"message":"You have exceeded a secondary rate limit.","errors":[`},
	} {
		for _, cut := range []bool{false, true} {
			name := row.name + ", whole"
			if cut {
				name = row.name + ", cut off"
			}
			t.Run(name, func(t *testing.T) {
				body := row.errors + "}"
				if cut {
					body = row.errors
					if row.cut != "" {
						body = row.cut
					}
				}
				base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
					for key, value := range row.header {
						w.Header().Set(key, value)
					}
					if cut {
						w.Header().Set("Content-Length", strconv.Itoa(len(body)+100))
					}
					w.WriteHeader(row.status)
					fmt.Fprint(w, body)
				}})
				_, pemText := githubtest.Key(t)
				limits := &holdingLimits{}
				client, err := New(&auth.AppConfig{ClientID: "Iv1.status", PEM: pemText}, base, WithLimits(limits))
				if err != nil {
					t.Fatal(err)
				}
				client.RegisterInstallationToken("installation-token", 7, time.Now().Add(time.Hour))
				answer, status, err := client.StatusContextJSON(t.Context(), "installation-token", "acme", "web", checkRunCommit, "ci/marked")
				limited, ok := AsRateLimit(err)
				if !ok || limited.Held || answer != nil {
					t.Fatalf("StatusContextJSON = %d %q, %v; want no answer and GitHub's rate limit", status, answer, err)
				}
				if limited.Incomplete != cut || cut && strings.Contains(limited.Error(), body) {
					t.Errorf("the limit reads %q, incomplete %t; want incomplete %t and no cut-off bytes in its text", limited.Error(), limited.Incomplete, cut)
				}
				if recorded := limits.recordedScopes(); !slices.Equal(recorded, row.want) {
					t.Errorf("the client held %v, want %v", recorded, row.want)
				}
			})
		}
	}
}

// A status query answer that names no refusal holds nothing: a 502 whose plain-text body quotes
// GitHub's secondary-limit wording, which counts only at a 403 or 429, and a 200 with a wait whose
// JSON ends early, at a clean end of the transfer and cut off before its declared length alike.
// The control: a 502 whose JSON names no limit holds nothing.
func TestAStatusQueryAnswerThatNamesNoRefusalHoldsNothing(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
		cut    bool
	}{
		{"a 502 whose plain text names a secondary limit", http.StatusBadGateway, "You have exceeded a secondary rate limit.", false},
		{"a 200 with a wait whose JSON ends early at a clean end of the transfer", http.StatusOK, `{"data":{"viewer":`, false},
		{"a 200 with a wait whose JSON is cut off before its declared length", http.StatusOK, `{"data":{"viewer":`, true},
		{"a 502 whose JSON names no limit", http.StatusBadGateway, `{"message":"Bad Gateway"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				if row.status == http.StatusOK {
					w.Header().Set("Retry-After", "30")
				}
				if row.cut {
					w.Header().Set("Content-Length", strconv.Itoa(len(row.body)+100))
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}})
			_, pemText := githubtest.Key(t)
			limits := &holdingLimits{}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.status", PEM: pemText}, base, WithLimits(limits))
			if err != nil {
				t.Fatal(err)
			}
			client.RegisterInstallationToken("installation-token", 7, time.Now().Add(time.Hour))
			_, status, err := client.StatusContextJSON(t.Context(), "installation-token", "acme", "web", checkRunCommit, "ci/marked")
			if _, isLimit := AsRateLimit(err); isLimit {
				t.Errorf("StatusContextJSON = %d, %v; want no rate limit", status, err)
			}
			if recorded := limits.recordedScopes(); len(recorded) != 0 {
				t.Errorf("the client held %v, want no hold", recorded)
			}
		})
	}
}

// A body past the client's limit is a *ResponseTooLargeError for each raw CI reader, which the
// repair records as a 200 too large to keep: 1 MiB for one object, and PollResponseLimit for a
// page of a suite's runs.
func TestARawCIReadPastTheClientsLimitIsResponseTooLarge(t *testing.T) {
	reads := append([]rawCIRead{}, rawCIReads...)
	reads = append(reads, rawCIRead{"status context", http.MethodPost, "/graphql", "", func(ctx context.Context, c *Client) ([]byte, int, error) {
		return c.StatusContextJSON(ctx, "installation-token", "acme", "web", checkRunCommit, "ci/marked")
	}})
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			size := responseLimit + 1
			if read.name == "suite runs page" {
				size = PollResponseLimit + 1
			}
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"pad":%q}`, strings.Repeat("x", size))
			})
			_, _, err := read.read(t.Context(), client)
			if tooLarge := (*ResponseTooLargeError)(nil); !errors.As(err, &tooLarge) {
				t.Fatalf("read of a body past the limit: %v, want *ResponseTooLargeError", err)
			}
		})
	}
}

// A page of a suite's runs is read whole up to PollResponseLimit: a page of 100 runs, each with an
// output.summary and an output.text at GitHub's cap of 65,535 characters, is about 13 MB.
func TestASuiteRunsPageAtGitHubsOutputCapsIsAnsweredWhole(t *testing.T) {
	var page strings.Builder
	page.WriteString(`{"total_count":100,"check_runs":[`)
	for i := range 100 {
		if i > 0 {
			page.WriteString(",")
		}
		fmt.Fprintf(&page, `{"id":%d,"output":{"summary":%q,"text":%q}}`, i+1, strings.Repeat("s", 65535), strings.Repeat("t", 65535))
	}
	page.WriteString(`]}`)
	answer := page.String()
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, answer) })
	body, status, err := firstSuiteRunsPage(t.Context(), client)
	if err != nil || status != http.StatusOK || len(body) != len(answer) {
		t.Fatalf("the first page of ListSuiteCheckRuns = %d bytes, %d, %v, want all %d bytes and 200", len(body), status, err, len(answer))
	}
}

// A client with no App key answers ErrNoAppKey from each raw CI reader, as every read of this
// package does.
func TestEachRawCIReaderWithNoAppKey(t *testing.T) {
	var client *Client
	for _, read := range rawCIReads {
		if _, _, err := read.read(t.Context(), client); !errors.Is(err, ErrNoAppKey) {
			t.Fatalf("%s on a nil client: %v, want ErrNoAppKey", read.name, err)
		}
	}
	if _, _, err := client.StatusContextJSON(t.Context(), "installation-token", "acme", "web", checkRunCommit, "ci/marked"); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("StatusContextJSON on a nil client: %v, want ErrNoAppKey", err)
	}
}
