package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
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
// with GitHub's status, a 404 and a 502 included, with no error: the repair publishes what GitHub
// answered, and only a read GitHub gave no answer to is an error.
func TestEachRawCIReaderAnswersGitHubsBodyAndStatus(t *testing.T) {
	for _, read := range rawCIReads {
		for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusBadGateway} {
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

const statusContextQueryText = `query($owner:String!,$name:String!,$oid:GitObjectID!,$context:String!){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{status{context(name:$context){context state description targetUrl createdAt}}}}}}`

// StatusContextJSON asks for one context of one commit in one GraphQL request, the plan's query
// with its four variables, and answers GitHub's whole JSON answer and status, a 502 included.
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
			if !strings.Contains(sent.Query, "context(name:") || sent.Query != statusContextQueryText {
				t.Fatalf("query = %q, want the plan's query %q", sent.Query, statusContextQueryText)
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
