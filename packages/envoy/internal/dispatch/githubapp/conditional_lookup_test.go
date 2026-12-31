package githubapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

type revalidatedRequest struct {
	line        string
	conditional bool
	status      int
}

func revalidatedSince(fake *cancelGitHub, n int) []revalidatedRequest {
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

func startRevalidatingGitHub(t *testing.T) *cancelGitHub {
	t.Helper()
	fake := startCancelGitHub(t)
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
		fake.change(func(f *cancelGitHub) {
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

func primaryAppClient(t *testing.T, fake *cancelGitHub) *Client {
	t.Helper()
	fake.change(func(f *cancelGitHub) {
		f.installations[primaryTestClientID] = primaryTestInstallation
		f.grants[primaryTestClientID] = map[string]string{"actions": "read", "contents": "read", "metadata": "read"}
	})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: primaryTestClientID, PEM: pemText}, fake.server.URL)
	if err != nil {
		t.Fatalf("new primary client: %v", err)
	}
	return client
}

func TestACancelReadAfterARefusalRevalidatesItsTokensLookups(t *testing.T) {
	t.Parallel()
	const (
		run    = "/repos/acme/web/actions/runs/5"
		runs   = "/repos/acme/web/actions/workflows/ci.yaml/runs"
		lookup = "GET /repos/acme/web/installation jwt " + cancelTestClientID
		mint   = "POST /app/installations/88/access_tokens jwt " + cancelTestClientID
		proof  = "GET /installation/repositories?per_page=2 "
	)
	for _, row := range []struct {
		name, route, target string
		read                func(context.Context, *CancelClient) error
	}{
		{name: "Read", route: "GET " + run, target: "GET " + run + " ", read: func(ctx context.Context, cancel *CancelClient) error {
			body, status, _, err := cancel.Read(ctx, "acme", "web", run, "")
			if err != nil {
				return err
			}
			return checkStatus(status, body)
		}},
		{name: "ReadListPages", route: "GET " + runs, target: "GET " + runs + "?event=merge_group&page=1&per_page=100 ", read: func(ctx context.Context, cancel *CancelClient) error {
			return cancel.ReadListPages(ctx, "acme", "web", runs+"?event=merge_group", 100, nil, func([]byte, int) (bool, error) { return false, nil })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startRevalidatingGitHub(t)
			fake.change(func(f *cancelGitHub) {
				f.mintAnswer = func(answer map[string]any) { delete(answer, "repositories") }
			})
			cancel := fake.cancelClient(t)
			refuse := func() {
				t.Helper()
				fake.change(func(f *cancelGitHub) {
					f.answer[row.route] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
				})
				var refused *StatusError
				if err := row.read(t.Context(), cancel); !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
					t.Fatalf("the refused read: %v; want GitHub's 401", err)
				}
				fake.change(func(f *cancelGitHub) { delete(f.answer, row.route) })
			}
			if err := row.read(t.Context(), cancel); err != nil {
				t.Fatalf("the first read: %v", err)
			}

			refuse()
			sent := len(fake.sent())
			if err := row.read(t.Context(), cancel); err != nil {
				t.Fatalf("the read after a refused token: %v", err)
			}
			want := []revalidatedRequest{
				{line: lookup, conditional: true, status: http.StatusNotModified},
				{line: mint, status: http.StatusCreated},
				{line: proof + "ghs_88_read_2", conditional: true, status: http.StatusNotModified},
				{line: row.target + "ghs_88_read_2", status: http.StatusOK},
			}
			if got := revalidatedSince(fake, sent); !slices.Equal(got, want) {
				t.Fatalf("the read after a refused token sent %+v, want %+v: both lookups revalidated and the read itself unconditional", got, want)
			}

			refuse()
			fake.change(func(f *cancelGitHub) {
				f.grants[cancelTestClientID] = map[string]string{"actions": "read", "metadata": "read"}
			})
			sent = len(fake.sent())
			if err := row.read(t.Context(), cancel); !errors.Is(err, ErrNoContentsRead) {
				t.Fatalf("the read after the grant lost Contents: %v; want ErrNoContentsRead", err)
			}
			want = []revalidatedRequest{
				{line: lookup, conditional: true, status: http.StatusOK},
			}
			if got := revalidatedSince(fake, sent); !slices.Equal(got, want) {
				t.Fatalf("the read after the grant lost Contents sent %+v, want %+v: the changed grant read, and nothing minted", got, want)
			}
		})
	}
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
		forget    func(*testing.T, *cancelGitHub, *Client)
		unchanged []revalidatedRequest
		changed   []revalidatedRequest
	}{
		{
			name:   "the repository's installation, past its cache's life",
			forget: func(*testing.T, *cancelGitHub, *Client) {},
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
			forget: func(t *testing.T, fake *cancelGitHub, client *Client) {
				t.Helper()
				if _, err := client.RepositoryInstallation(t.Context(), "acme", "web"); err != nil {
					t.Fatalf("resolve the repository's installation: %v", err)
				}
				fake.change(func(f *cancelGitHub) {
					f.answer[mintRoute] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnprocessableEntity) }
				})
				if _, err := client.Token(t.Context(), primaryTestInstallation); err == nil {
					t.Fatal("a mint GitHub refused gave a token")
				}
				fake.change(func(f *cancelGitHub) {
					delete(f.answer, mintRoute)
					f.answer[grantRoute] = func(w http.ResponseWriter, _ *http.Request) {
						f.change(func(f *cancelGitHub) { delete(f.answer, grantRoute) })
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
			fake.change(func(f *cancelGitHub) { f.now = clock.Now })
			client := primaryAppClient(t, fake)
			client.now = clock.Now
			list := func() {
				t.Helper()
				ctx := WithInstallationReadRetry(Unconditional(t.Context()), row.retry)
				if _, err := client.ListWorkflowRuns(ctx, "acme", "web", "deploy.yml", "", since, since.Add(time.Hour), WorkflowRunsPageSize, -1, nil, nil,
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

			fake.change(func(f *cancelGitHub) {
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
	const wantRefusal = "GitHub did not confirm that the token covers only the configured repository"
	for _, row := range []struct {
		name         string
		installation int64
		start        func(*testing.T, *cancelGitHub) (*Client, func(context.Context, string) error)
		refused      string
		sent         []revalidatedRequest
	}{
		{
			name:         "a cancel read's token",
			installation: cancelTestInstallation,
			start: func(t *testing.T, fake *cancelGitHub) (*Client, func(context.Context, string) error) {
				t.Helper()
				cancel := fake.cancelClient(t)
				return cancel.client, func(ctx context.Context, repo string) error {
					_, _, _, err := cancel.Read(ctx, "acme", repo, "/repos/acme/"+repo+"/actions/runs/5", "")
					return err
				}
			},
			refused: "ghs_88_read_2",
			sent: []revalidatedRequest{
				{line: "GET /repos/acme/other/installation jwt " + cancelTestClientID, status: http.StatusOK},
				{line: "POST /app/installations/88/access_tokens jwt " + cancelTestClientID, status: http.StatusCreated},
				{line: "GET /installation/repositories?per_page=2 ghs_88_read_2", conditional: true, status: http.StatusNotModified},
			},
		},
		{
			name:         "a repository contents token",
			installation: primaryTestInstallation,
			start: func(t *testing.T, fake *cancelGitHub) (*Client, func(context.Context, string) error) {
				t.Helper()
				client := primaryAppClient(t, fake)
				return client, func(ctx context.Context, repo string) error {
					_, _, err := client.RepositoryContentsToken(ctx, "acme", repo)
					return err
				}
			},
			refused: "ghs_77_read_3",
			sent: []revalidatedRequest{
				{line: "GET /repos/acme/other/installation jwt " + primaryTestClientID, status: http.StatusOK},
				{line: "GET /repos/acme/other ghs_77_read_1", status: http.StatusOK},
				{line: "POST /app/installations/77/access_tokens jwt " + primaryTestClientID, status: http.StatusCreated},
				{line: "GET /installation/repositories?per_page=2 ghs_77_read_3", conditional: true, status: http.StatusNotModified},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startRevalidatingGitHub(t)
			fake.change(func(f *cancelGitHub) {
				f.mintAnswer = func(answer map[string]any) { delete(answer, "repositories") }
				for path, body := range map[string]string{
					"/repos/acme/web":                  `{"id":11,"full_name":"acme/web"}`,
					"/repos/acme/other":                `{"id":22,"full_name":"acme/other"}`,
					"/repos/acme/other/installation":   fmt.Sprintf(`{"id":%d,"permissions":{"actions":"read","contents":"read","metadata":"read"}}`, row.installation),
					"/repos/acme/other/actions/runs/5": `{"id":5}`,
				} {
					f.answer["GET "+path] = func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }
				}
			})
			client, use := row.start(t, fake)
			if err := use(t.Context(), "web"); err != nil {
				t.Fatalf("the first repository's token: %v", err)
			}
			sent := len(fake.sent())
			if err := use(t.Context(), "other"); err == nil || err.Error() != wantRefusal {
				t.Fatalf("the second repository's token error = %v, want %q", err, wantRefusal)
			}
			if got := revalidatedSince(fake, sent); !slices.Equal(got, row.sent) {
				t.Fatalf("the second repository's token sent %+v, want %+v: its proof answered 304, and no use of the token after it", got, row.sent)
			}
			if scope := client.TokenScope(row.refused); scope != "" {
				t.Errorf("the refused token %s is registered under %s", row.refused, scope)
			}
			fake.change(func(f *cancelGitHub) {
				f.listAnswer = `{"total_count":1,"repositories":[{"id":22,"full_name":"acme/other"}]}`
			})
			if err := use(t.Context(), "other"); err != nil {
				t.Fatalf("the second repository's token once GitHub lists that repository: %v", err)
			}
		})
	}
}
