package githubapp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestCreateIssueComment(t *testing.T) {
	t.Parallel()
	// gh api repos/cybermonklabs/legion/issues/comments/3962233679, captured 2026-12-02T05:19:35Z.
	fixture := readCloseFixture(t, "issue-comment.json")
	const path = "/repos/acme/web/issues/59/comments"
	const comment = "Closing this pull request.\n<!-- dispatch-close: 42 -->"
	client := closeEndpointClient(t, closeTestWriteToken, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != path {
			githubtest.Unexpected(t, w, r)
			return
		}
		checkCloseWriteBody(t, r, "body", comment)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(fixture)
	})
	got, err := client.CreateIssueComment(t.Context(), closeTestWriteToken, "acme", "web", 59, comment)
	want := IssueComment{
		ID: 3962233679, Body: "what do you recommend?\r\n", CreatedAt: time.Date(2026, 2, 25, 21, 34, 26, 0, time.UTC),
		HTMLURL:   "https://github.com/cybermonklabs/legion/pull/59#issuecomment-3962233679",
		UserLogin: "revmischa",
	}
	if err != nil || got != want {
		t.Fatalf("CreateIssueComment = %+v, %v; want %+v", got, err, want)
	}
	checkCloseEndpointErrors(t, http.MethodPost, path, closeTestWriteToken, func(ctx context.Context, client *Client) error {
		_, err := client.CreateIssueComment(ctx, closeTestWriteToken, "acme", "web", 59, comment)
		return err
	})
}

func TestIssueCommentNamesItsAuthor(t *testing.T) {
	t.Parallel()
	// Captured with gh api repos/<owner>/<repo>/issues/comments/<id> on 2026-12-02T17:20:52Z.
	for _, tt := range []struct {
		fixture string
		login   string
		appID   int64
	}{
		{"app-comment.json", "legion-implementer[bot]", 5341240},
		{"issue-comment.json", "revmischa", 0},
	} {
		t.Run(tt.fixture, func(t *testing.T) {
			var comment IssueComment
			if err := json.Unmarshal(readCloseFixture(t, tt.fixture), &comment); err != nil {
				t.Fatal(err)
			}
			if comment.UserLogin != tt.login || comment.AppID != tt.appID {
				t.Errorf("comment author = %q (App %d), want %q (App %d)", comment.UserLogin, comment.AppID, tt.login, tt.appID)
			}
		})
	}
}

func TestListIssueCommentsSince(t *testing.T) {
	t.Parallel()
	// gh api 'repos/cybermonklabs/legion/issues/59/comments?since=2026-02-25T00:00:00Z&per_page=2', captured 2026-12-02T05:19:35Z.
	fixture := readCloseFixture(t, "comments-page.json")
	var comments []json.RawMessage
	if err := json.Unmarshal(fixture, &comments); err != nil || len(comments) != 2 {
		t.Fatalf("comment page fixture: %d comments, err = %v", len(comments), err)
	}
	const path = "/repos/acme/web/issues/59/comments"
	since := time.Date(2026, 2, 25, 0, 0, 0, 0, time.UTC)
	client := closeEndpointClient(t, closeTestReadToken, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			githubtest.Unexpected(t, w, r)
			return
		}
		query := r.URL.Query()
		if query.Get("since") != "2026-02-25T00:00:00Z" || query.Get("per_page") != "100" {
			t.Errorf("listing query = %v, want RFC3339 since and per_page=100", query)
		}
		// Send one distinct captured comment per page. Only Link says there are more.
		switch query.Get("page") {
		case "":
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s&page=2>; rel="next"`, r.Host, r.URL.RequestURI()))
			fmt.Fprintf(w, "[%s]", comments[0])
		case "2":
			fmt.Fprintf(w, "[%s]", comments[1])
		default:
			githubtest.Unexpected(t, w, r)
		}
	})
	got, err := client.ListIssueCommentsSince(t.Context(), closeTestReadToken, "acme", "web", 59, since)
	want := []IssueComment{
		{ID: 3962232600, Body: "cool", CreatedAt: time.Date(2026, 2, 25, 21, 34, 11, 0, time.UTC), HTMLURL: "https://github.com/cybermonklabs/legion/pull/59#issuecomment-3962232600", UserLogin: "revmischa"},
		{ID: 3962233679, Body: "what do you recommend?\r\n", CreatedAt: time.Date(2026, 2, 25, 21, 34, 26, 0, time.UTC), HTMLURL: "https://github.com/cybermonklabs/legion/pull/59#issuecomment-3962233679", UserLogin: "revmischa"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListIssueCommentsSince = %+v, %v; want %+v", got, err, want)
	}
	checkCloseEndpointErrors(t, http.MethodGet, path, closeTestReadToken, func(ctx context.Context, client *Client) error {
		_, err := client.ListIssueCommentsSince(ctx, closeTestReadToken, "acme", "web", 59, since)
		return err
	})
}

func TestClosePullRequest(t *testing.T) {
	t.Parallel()
	// gh api repos/cybermonklabs/legion/pulls/6758, captured 2026-12-02T05:19:35Z.
	fixture := readCloseFixture(t, "closed-pull-request.json")
	var pull struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	if err := json.Unmarshal(fixture, &pull); err != nil || pull.Number != 6758 || pull.State != "closed" {
		t.Fatalf("closed pull request fixture: %+v, err = %v", pull, err)
	}
	const path = "/repos/acme/web/pulls/6758"
	client := closeEndpointClient(t, closeTestWriteToken, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.RequestURI() != path {
			githubtest.Unexpected(t, w, r)
			return
		}
		checkCloseWriteBody(t, r, "state", "closed")
		_, _ = w.Write(fixture)
	})
	if err := client.ClosePullRequest(t.Context(), closeTestWriteToken, "acme", "web", 6758); err != nil {
		t.Fatal(err)
	}
	checkCloseEndpointErrors(t, http.MethodPatch, path, closeTestWriteToken, func(ctx context.Context, client *Client) error {
		return client.ClosePullRequest(ctx, closeTestWriteToken, "acme", "web", 6758)
	})
}

func readCloseFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func closeEndpointClient(t *testing.T, token string, handler http.HandlerFunc, options ...Option) *Client {
	t.Helper()
	server := githubtest.Serve(t, githubtest.Spec{Token: token, Handle: handler})
	_, pem := testKeyPEM(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pem}, server.URL, append(options, WithHTTPClient(server.Client()))...)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func checkCloseWriteBody(t *testing.T, r *http.Request, field, want string) {
	t.Helper()
	if got := r.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q; want application/json", got)
	}
	var body map[string]string
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body[field] != want {
		t.Errorf("request body = %v, decode error = %v; want %s = %q alone", body, err, field, want)
	}
}

func checkCloseEndpointErrors(t *testing.T, method, path, token string, call func(context.Context, *Client) error) {
	t.Helper()
	// gh api -i rate_limit, captured 2026-12-02T05:17:36Z; retained only the HTTP headers.
	fixture := readCloseFixture(t, "rate-limit.headers")
	limitHeaders, err := textproto.NewReader(bufio.NewReader(strings.NewReader(string(fixture)))).ReadMIMEHeader()
	if err != nil {
		t.Fatal(err)
	}
	reset, err := strconv.ParseInt(limitHeaders.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	const wait = 90 * time.Second
	clock := clocktest.New(time.Unix(reset, 0).Add(-wait))
	const refusal = `{"message":"Request refused"}`
	for _, row := range []struct {
		name    string
		status  int
		limited bool
	}{
		{"429 is a limit", http.StatusTooManyRequests, true},
		{"403 with exhausted limit headers is a limit", http.StatusForbidden, true},
		{"403 without a limit is a status error", http.StatusForbidden, false},
		{"404 is a status error", http.StatusNotFound, false},
		{"500 is a status error", http.StatusInternalServerError, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := closeEndpointClient(t, token, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != method || r.URL.Path != path {
					githubtest.Unexpected(t, w, r)
					return
				}
				if row.limited {
					for name, values := range limitHeaders {
						for _, value := range values {
							w.Header().Add(name, value)
						}
					}
					// The capture is from an unspent bucket. Exhaust it to exercise a limit 403
					// whose message alone would be an ordinary refusal.
					w.Header().Set("X-RateLimit-Remaining", "0")
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, refusal)
			}, WithRateLimitClock(clock))
			err := call(t.Context(), client)
			if row.limited {
				var limit *RateLimitError
				if !errors.As(err, &limit) || limit.Status != row.status || limit.Wait != wait || limit.Held {
					t.Fatalf("error = %v; want GitHub's %d as *RateLimitError with a %s wait", err, row.status, wait)
				}
				return
			}
			var status *StatusError
			if !errors.As(err, &status) || status.Status != row.status || status.Body != refusal {
				t.Fatalf("error = %v; want *StatusError with status %d and body %s", err, row.status, refusal)
			}
		})
	}
}
