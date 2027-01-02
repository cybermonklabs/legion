package githubapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type revalidatedRequest struct {
	line        string
	conditional bool
	status      int
}

func revalidatedSince(fake *appGitHub, n int) []revalidatedRequest {
	recorded := fake.requestsSince(n)
	got := make([]revalidatedRequest, len(recorded))
	for i, request := range recorded {
		got[i] = revalidatedRequest{
			line:        request.line,
			conditional: request.ifNoneMatch != "",
			status:      request.status,
		}
	}
	return got
}

func startRevalidatingGitHub(t *testing.T) *appGitHub {
	t.Helper()
	fake := startAppGitHub(t)
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		maps.Copy(answer.Header(), w.Header())
		fake.serve(answer, r)
		status, validator := answer.Code, r.Header.Get("If-None-Match")
		if r.Method == http.MethodGet && status == http.StatusOK {
			digest := sha256.Sum256(answer.Body.Bytes())
			etag := `"` + hex.EncodeToString(digest[:8]) + `"`
			answer.Header().Set("ETag", etag)
			if validator == etag {
				status = http.StatusNotModified
			}
		}
		fake.change(func(f *appGitHub) {
			f.requests[len(f.requests)-1].status = status
		})
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(status)
		if status != http.StatusNotModified {
			_, _ = w.Write(answer.Body.Bytes())
		}
	}})
	return fake
}

func primaryAppClient(t *testing.T, fake *appGitHub) *Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: primaryTestClientID, PEM: pemText}, fake.server.URL)
	if err != nil {
		t.Fatalf("new primary client: %v", err)
	}
	return client
}

func TestAnUnconditionalRunListingRevalidatesItsTokensLookups(t *testing.T) {
	t.Parallel()
	const (
		repoLookup = "GET /repos/acme/web/installation jwt " + primaryTestClientID
		grantRoute = "GET /app/installations/77"
		grantLine  = grantRoute + " jwt " + primaryTestClientID
		mintRoute  = "POST /app/installations/77/access_tokens"
		mint       = mintRoute + " jwt " + primaryTestClientID
		listing    = "GET /repos/acme/web/actions/workflows/deploy.yml/runs?created=2026-12-01T00%3A00%3A00Z..2026-12-01T01%3A00%3A00Z&page=1&per_page=10 "
	)
	since := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name      string
		retry     PageRetry
		forget    func(*testing.T, *appGitHub, *Client)
		unchanged []revalidatedRequest
		changed   []revalidatedRequest
	}{
		{
			name:   "the repository's installation, past its cache's life",
			forget: func(*testing.T, *appGitHub, *Client) {},
			unchanged: []revalidatedRequest{
				{line: repoLookup, conditional: true, status: http.StatusNotModified},
				{line: mint, status: http.StatusCreated},
				{line: listing + "ghs_77_read_2", status: http.StatusOK},
			},
			changed: []revalidatedRequest{
				{line: repoLookup, conditional: true, status: http.StatusOK},
				{line: mint, status: http.StatusCreated},
				{line: listing + "ghs_77_read_3", status: http.StatusOK},
			},
		},
		{
			name: "the installation's grant, forgotten at a refused mint and read under a retry",
			retry: func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
				body, status, header, err := ask(ctx)
				if err == nil && status == http.StatusBadGateway {
					return ask(ctx)
				}
				return body, status, header, err
			},
			forget: func(t *testing.T, fake *appGitHub, client *Client) {
				t.Helper()
				if _, err := client.RepositoryInstallation(t.Context(), "acme", "web"); err != nil {
					t.Fatalf("resolve the repository's installation: %v", err)
				}
				fake.change(func(f *appGitHub) {
					f.answer[mintRoute] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnprocessableEntity) }
				})
				if _, err := client.Token(t.Context(), primaryTestInstallation); err == nil {
					t.Fatal("a mint GitHub refused gave a token")
				}
				fake.change(func(f *appGitHub) {
					delete(f.answer, mintRoute)
					f.answer[grantRoute] = func(w http.ResponseWriter, _ *http.Request) {
						f.change(func(f *appGitHub) { delete(f.answer, grantRoute) })
						w.WriteHeader(http.StatusBadGateway)
					}
				})
			},
			unchanged: []revalidatedRequest{
				{line: grantLine, conditional: true, status: http.StatusBadGateway},
				{line: grantLine, conditional: true, status: http.StatusNotModified},
				{line: mint, status: http.StatusCreated},
				{line: listing + "ghs_77_read_2", status: http.StatusOK},
			},
			changed: []revalidatedRequest{
				{line: grantLine, conditional: true, status: http.StatusBadGateway},
				{line: grantLine, conditional: true, status: http.StatusOK},
				{line: mint, status: http.StatusCreated},
				{line: listing + "ghs_77_read_3", status: http.StatusOK},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startRevalidatingGitHub(t)
			clock := &testClock{now: time.Now().UTC().Truncate(time.Second)}
			fake.change(func(f *appGitHub) { f.now = clock.Now })
			client := primaryAppClient(t, fake)
			client.now = clock.Now
			list := func() {
				t.Helper()
				ctx := WithInstallationReadRetry(Unconditional(t.Context()), row.retry)
				if _, err := client.ListWorkflowRuns(ctx, "acme", "web", "deploy.yml", "", since, since.Add(time.Hour), WorkflowRunsPageSize, -1, nil,
					func([]byte) (int, int, error) { return 0, 0, nil }); err != nil {
					t.Fatalf("list the workflow's runs: %v", err)
				}
			}
			if _, err := client.Token(t.Context(), primaryTestInstallation); err != nil {
				t.Fatalf("mint the installation's first token: %v", err)
			}
			list()

			clock.advance(time.Hour)
			row.forget(t, fake, client)
			sent := len(fake.sent())
			list()
			if got := revalidatedSince(fake, sent); !slices.Equal(got, row.unchanged) {
				t.Fatalf("the listing sent %+v, want %+v: the lookup revalidated and the listing itself unconditional", got, row.unchanged)
			}

			fake.change(func(f *appGitHub) {
				f.grants[primaryTestClientID] = map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read"}
			})
			clock.advance(time.Hour)
			row.forget(t, fake, client)
			sent = len(fake.sent())
			list()
			if got := revalidatedSince(fake, sent); !slices.Equal(got, row.changed) {
				t.Fatalf("the listing after the grant changed sent %+v, want %+v", got, row.changed)
			}
			bodies := fake.mintBodies()
			if got, want := bodies[len(bodies)-1], `{"permissions":{"actions":"read","checks":"read","contents":"read","metadata":"read"}}`; got != want {
				t.Fatalf("the listing after the grant changed minted %s, want %s", got, want)
			}
		})
	}
}

func TestAKeptRepositoryListNeverProvesAnotherRepositorysToken(t *testing.T) {
	t.Parallel()
	const (
		wantRefusal = "GitHub did not confirm that the token covers only the configured repository"
		refused     = "ghs_77_read_3"
	)
	fake := startRevalidatingGitHub(t)
	fake.change(func(f *appGitHub) {
		f.mintAnswer = func(answer map[string]any) { delete(answer, "repositories") }
		for path, body := range map[string]string{
			"/repos/acme/web":                `{"id":11,"full_name":"acme/web"}`,
			"/repos/acme/other":              `{"id":22,"full_name":"acme/other"}`,
			"/repos/acme/other/installation": fmt.Sprintf(`{"id":%d,"permissions":{"actions":"read","contents":"read","metadata":"read"}}`, primaryTestInstallation),
		} {
			f.answer["GET "+path] = func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }
		}
	})
	client := primaryAppClient(t, fake)
	if _, _, err := client.RepositoryContentsToken(t.Context(), "acme", "web"); err != nil {
		t.Fatalf("the first repository's token: %v", err)
	}
	sent := len(fake.sent())
	if _, _, err := client.RepositoryContentsToken(t.Context(), "acme", "other"); err == nil || err.Error() != wantRefusal {
		t.Fatalf("the second repository's token error = %v, want %q", err, wantRefusal)
	}
	want := []revalidatedRequest{
		{line: "GET /repos/acme/other/installation jwt " + primaryTestClientID, status: http.StatusOK},
		{line: "GET /repos/acme/other ghs_77_read_1", status: http.StatusOK},
		{line: "POST /app/installations/77/access_tokens jwt " + primaryTestClientID, status: http.StatusCreated},
		{line: "GET /installation/repositories?per_page=2 " + refused, conditional: true, status: http.StatusNotModified},
	}
	if got := revalidatedSince(fake, sent); !slices.Equal(got, want) {
		t.Fatalf("the second repository's token sent %+v, want %+v: its proof answered 304, and no use of the token after it", got, want)
	}
	if scope := client.TokenScope(refused); scope != "" {
		t.Errorf("the refused token %s is registered under %s", refused, scope)
	}
	fake.change(func(f *appGitHub) {
		f.listAnswer = `{"total_count":1,"repositories":[{"id":22,"full_name":"acme/other"}]}`
	})
	if _, _, err := client.RepositoryContentsToken(t.Context(), "acme", "other"); err != nil {
		t.Fatalf("the second repository's token once GitHub lists that repository: %v", err)
	}
}
