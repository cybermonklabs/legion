package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	closeTestInstallationID = 7
	closeTestRepository     = 11
	closeTestReadToken      = "test-read-token"
	closeTestWriteToken     = "test-close-token"
)

type closeMintBody struct {
	RepositoryIDs []int64           `json:"repository_ids"`
	Permissions   map[string]string `json:"permissions"`
}

func closeMintClient(t *testing.T, granted map[string]string, response map[string]any, options ...Option) (*Client, func() []closeMintBody) {
	t.Helper()
	var mu sync.Mutex
	var mints []closeMintBody
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/web/installation", "GET /app/installations/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": closeTestInstallationID, "permissions": granted})
		case "GET /repos/acme/web":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("repository identity read did not use the read token")
			}
			fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
		case "GET /installation/repositories":
			if r.Header.Get("Authorization") == "Bearer "+closeTestWriteToken {
				_, _ = fmt.Fprint(w, `{"total_count":2,"repositories":[{"id":11,"full_name":"acme/web"},{"id":22,"full_name":"acme/other"}]}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("installation repository list did not use the read token")
			}
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"id":11,"full_name":"acme/web"}]}`)
		case "GET /repos/acme/web/actions/workflows/ci.yaml/runs", "GET /repos/acme/web/actions/runs/5/jobs",
			"GET /repos/acme/web/actions/runs/5/attempts/1/jobs", "GET /repos/acme/web/actions/runs/5/artifacts",
			"GET /repos/acme/web/actions/artifacts":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("an Actions listing did not use the read token")
			}
			_, _ = fmt.Fprint(w, `{"total_count":0}`)
		case "GET /rate_limit":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("the rate_limit read did not use the read token")
			}
			reset := time.Now().Add(time.Hour).Unix()
			fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},"graphql":{"limit":12500,"used":0,"remaining":12500,"reset":%d}}}`, reset, reset)
		case "GET /repos/acme/web/pulls/1/files", "GET /repos/acme/web/commits/c0ffee/pulls":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("a pull request listing did not use the read token")
			}
			_, _ = fmt.Fprint(w, `[]`)
		case "GET /repos/acme/web/pulls/1":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("the review pull read did not use the installation read token")
			}
			fmt.Fprint(w, `{"id":101,"number":1,"base":{"sha":"base","repo":{"id":11,"full_name":"acme/web"}},"head":{"sha":"head","repo":{"id":11,"full_name":"acme/web"}}}`)
		case "POST /app/installations/7/access_tokens":
			var mint closeMintBody
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&mint); err != nil {
				t.Errorf("decode mint body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			mints = append(mints, mint)
			mu.Unlock()
			answer := map[string]any{"token": closeTestReadToken, "expires_at": time.Now().UTC().Add(time.Hour), "permissions": mint.Permissions}
			if len(mint.RepositoryIDs) != 0 {
				maps.Copy(answer, response)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(answer)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.testclient", PEM: pem}, server.URL, append(options, WithHTTPClient(server.Client()))...)
	if err != nil {
		t.Fatal(err)
	}
	return client, func() []closeMintBody {
		mu.Lock()
		defer mu.Unlock()
		return append([]closeMintBody(nil), mints...)
	}
}

func closeMintAnswer() map[string]any {
	return map[string]any{
		"token": closeTestWriteToken, "permissions": map[string]string{"pull_requests": "write", "metadata": "read"},
		"repository_selection": "selected", "repositories": []map[string]any{{"id": closeTestRepository, "full_name": "acme/web"}},
	}
}

func TestTheCloseTokenAsksForPullRequestsWriteAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		overrides map[string]any
		noGrant   bool
		warmRead  bool
	}{
		{name: "the body names one repository and pull_requests write"},
		{name: "an answer with contents write is refused", overrides: map[string]any{
			"permissions": map[string]string{"pull_requests": "write", "metadata": "read", "contents": "write"},
		}},
		{name: "an answer for all repositories is refused", overrides: map[string]any{"repository_selection": "all"}},
		{name: "an answer for another repository is refused", overrides: map[string]any{
			"repositories": []map[string]any{{"id": 22, "full_name": "acme/other"}},
		}},
		{name: "an answer for a second repository too is refused", overrides: map[string]any{
			"repositories": []map[string]any{{"id": closeTestRepository, "full_name": "acme/web"}, {"id": 22, "full_name": "acme/other"}},
		}},
		{name: "an omitted list that the token reads as two repositories is refused", overrides: map[string]any{"repositories": nil}},
		{name: "an answer with metadata write is refused", overrides: map[string]any{
			"permissions": map[string]string{"pull_requests": "write", "metadata": "write"},
		}},
		{name: "an expired token is refused", overrides: map[string]any{"expires_at": time.Now().UTC().Add(-time.Minute)}},
		{name: "a grant without pull_requests write mints nothing", noGrant: true},
		{name: "the read token's cache is unchanged", warmRead: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := map[string]string{"contents": "write", "metadata": "read", "pull_requests": "write"}
			if row.noGrant {
				grant["pull_requests"] = "read"
			}
			answer := closeMintAnswer()
			maps.Copy(answer, row.overrides)
			client, mints := closeMintClient(t, grant, answer)
			ctx := t.Context()
			if row.warmRead {
				if got, err := client.Token(ctx, closeTestInstallationID); err != nil || got != closeTestReadToken {
					t.Fatalf("warm the read cache: token = %q, err = %v", got, err)
				}
			}
			token, expires, err := client.RepositoryPullRequestsToken(ctx, "acme", "web")
			if row.noGrant || row.overrides != nil {
				if err == nil || token != "" || !expires.IsZero() || client.TokenScope(closeTestWriteToken) != "" {
					t.Fatalf("refused token was returned or registered: token = %q, expires = %v, err = %v", token, expires, err)
				}
			} else if err != nil || token != closeTestWriteToken || !expires.After(time.Now()) || client.TokenScope(token) != InstallationScope(closeTestInstallationID) {
				t.Fatalf("close token = %q, expires = %v, err = %v, scope = %q", token, expires, err, client.TokenScope(token))
			}
			if row.warmRead {
				if got, err := client.Token(ctx, closeTestInstallationID); err != nil || got != closeTestReadToken {
					t.Fatalf("read token after close mint = %q, err = %v", got, err)
				}
			}
			if row.noGrant {
				if got := mints(); !errors.Is(err, ErrNoPullRequestsWrite) || len(got) != 0 {
					t.Fatalf("missing grant: err = %v, mints = %+v, want ErrNoPullRequestsWrite and no mint", err, got)
				}
				return
			}
			want := []closeMintBody{
				{Permissions: map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}},
				{RepositoryIDs: []int64{closeTestRepository}, Permissions: map[string]string{"pull_requests": "write"}},
			}
			if got := mints(); !reflect.DeepEqual(got, want) {
				t.Errorf("mint bodies = %+v, want %+v", got, want)
			}
		})
	}
}

func TestAScopedMintShowsTheCounterItsInstallation(t *testing.T) {
	t.Parallel()
	counter := githubrate.NewCounter()
	var seen []string
	counter.OnInstallation(func(app, installation, account string) { seen = append(seen, app+"/"+installation+"/"+account) })
	grant := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "write"}
	client, _ := closeMintClient(t, grant, closeMintAnswer(), WithRateCounter(counter))
	if _, _, err := client.RepositoryPullRequestsToken(t.Context(), "acme", "web"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"4242/7/acme"}; !slices.Equal(seen, want) {
		t.Fatalf("the counter was told of %q, want the scoped token's installation %q", seen, want)
	}
}

func TestDispatchMintsOnlyItsTokenSet(t *testing.T) {
	t.Parallel()
	noActionsItems := func([]byte) (int, int, error) { return 0, 0, nil }
	minting := []struct {
		name               string
		permission, access string
		call               func(context.Context, *Client) error
	}{
		{"Token", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.Token(ctx, closeTestInstallationID)
			return err
		}},
		{"RepositoryToken", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.RepositoryToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryTokenWithStatuses", "", "", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryTokenWithStatuses(ctx, "acme", "web")
			return err
		}},
		{"RepositoryTokenGrants", "", "", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryTokenGrants(ctx, "acme", "web")
			return err
		}},
		{"RepositoryPullRequestsToken", "pull_requests", "write", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryPullRequestsToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryChecksToken", "checks", "write", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryChecksToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryContentsToken", "contents", "read", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryContentsToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryContentsAccess", "contents", "read", func(ctx context.Context, c *Client) error {
			_, id, err := c.RepositoryContentsAccess(ctx, "acme", "web")
			if err == nil && id != closeTestRepository {
				err = fmt.Errorf("scoped review access proved repository %d, want %d", id, closeTestRepository)
			}
			return err
		}},
		{"ReadReviewPullBase", "", "", func(ctx context.Context, c *Client) error {
			base, err := c.ReadReviewPullBase(ctx, "acme", "web", closeTestRepository, 101, 1, "head")
			if err == nil && base != "base" {
				err = fmt.Errorf("review pull base = %q, want base", base)
			}
			return err
		}},
		{"CheckSource", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.CheckSource(ctx, "acme", "web")
			return err
		}},
		{"ListInstallationRepositoriesByID", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.ListInstallationRepositoriesByID(ctx, closeTestInstallationID)
			return err
		}},
		{"ReadInstallationRepositoriesByID", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.ReadInstallationRepositoriesByID(ctx, closeTestInstallationID)
			return err
		}},
		{"ListWorkflowRuns", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.ListWorkflowRuns(ctx, "acme", "web", "ci.yaml", "", time.Time{}, time.Time{}, 0, -1, nil, noActionsItems)
			return err
		}},
		{"ListWorkflowRunsAtHead", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunsAtHead(ctx, "acme", "web", "ci.yaml", "merge_group", "c0ffee", nil, noActionsItems)
		}},
		{"ListWorkflowRunJobs", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunJobs(ctx, "acme", "web", 5, 100, nil, noActionsItems)
		}},
		{"ListWorkflowRunAttemptJobs", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunAttemptJobs(ctx, "acme", "web", 5, 1, 100, nil, noActionsItems)
		}},
		{"ListWorkflowRunArtifacts", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunArtifacts(ctx, "acme", "web", 5, "", 100, nil, noActionsItems)
		}},
		{"ListPullRequestFiles", "", "", func(ctx context.Context, c *Client) error {
			return c.ListPullRequestFiles(ctx, "acme", "web", 1, 100, 1, nil, func([]byte) error { return nil })
		}},
		{"ListCommitPullRequests", "", "", func(ctx context.Context, c *Client) error {
			return c.ListCommitPullRequests(ctx, "acme", "web", "c0ffee", 1, nil, func([]byte) error { return nil })
		}},
		{"ReadRateLimit", "", "", func(ctx context.Context, c *Client) error {
			_, _, err := c.ReadRateLimit(ctx, closeTestInstallationID)
			return err
		}},
	}
	grant := map[string]string{"actions": "write", "administration": "write", "checks": "write", "contents": "write", "metadata": "read", "pull_requests": "write", "statuses": "write"}
	read := closeMintBody{Permissions: make(map[string]string)}
	for name := range readPermissions {
		if grant[name] == "read" || grant[name] == "write" {
			read.Permissions[name] = "read"
		}
	}
	for _, row := range minting {
		t.Run(row.name, func(t *testing.T) {
			answer := closeMintAnswer()
			if row.permission != "" {
				answer["permissions"] = map[string]string{row.permission: row.access, "metadata": "read"}
			}
			client, mints := closeMintClient(t, grant, answer)
			if err := row.call(t.Context(), client); err != nil {
				t.Fatal(err)
			}
			want := []closeMintBody{read}
			if row.permission != "" {
				want = append(want, closeMintBody{RepositoryIDs: []int64{closeTestRepository}, Permissions: map[string]string{row.permission: row.access}})
			}
			if got := mints(); !reflect.DeepEqual(got, want) {
				t.Errorf("mint bodies = %+v, want %+v", got, want)
			}
		})
	}
}
