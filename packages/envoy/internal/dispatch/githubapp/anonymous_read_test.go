package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// anonymousReader is a reader whose every token lookup finds no installation, and the
// Authorization values GitHub saw on each request, in order.
func anonymousReader(t *testing.T) (*Client, func() [][]string) {
	t.Helper()
	var mu sync.Mutex
	var seen [][]string
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, slices.Clone(r.Header.Values("Authorization")))
		mu.Unlock()
		if values := r.Header.Values("Authorization"); len(values) != 0 && strings.TrimSpace(strings.TrimPrefix(values[0], "Bearer")) == "" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/graphql" {
			_, _ = w.Write([]byte(`{"data":{"viewer":null}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":7,"full_name":"example/public","private":false,"default_branch":"main"}`))
	}})
	client, err := NewRepositoryReader(base, func(context.Context, string, string) (string, int64, time.Time, error) {
		return "", 0, time.Time{}, ErrNoInstallation
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func TestAReadWithNoTokenIsNotAnonymous(t *testing.T) {
	t.Parallel()
	client, seen := anonymousReader(t)
	if _, err := client.Repository(t.Context(), "", "example", "public"); err == nil {
		t.Fatal("a REST read with no token succeeded as an anonymous read")
	}
	if _, status, _, err := client.GraphQL(t.Context(), "", "query { viewer { login } }", nil); err == nil && status == http.StatusOK {
		t.Fatal("a GraphQL read with no token succeeded as an anonymous read")
	}
	for i, values := range seen() {
		if len(values) == 0 {
			t.Fatalf("request %d carried no Authorization: an anonymous read", i)
		}
	}
}

func TestAReadWithATokenStillSendsItsBearer(t *testing.T) {
	t.Parallel()
	const token = "ghs_reader"
	client, seen := anonymousReader(t)
	if _, err := client.Repository(t.Context(), token, "example", "public"); err != nil {
		t.Fatalf("REST read: %v", err)
	}
	if _, _, _, err := client.GraphQL(t.Context(), token, "query { viewer { login } }", nil); err != nil {
		t.Fatalf("GraphQL read: %v", err)
	}
	for i, values := range seen() {
		if !slices.Equal(values, []string{"Bearer " + token}) {
			t.Fatalf("request %d carried %q, want the one bearer of the token it was given", i, values)
		}
	}
}

func TestAMintThatAnswersNoTokenGivesNoToken(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	var mu sync.Mutex
	var reads []string
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/example/private/installation":
			_, _ = w.Write([]byte(`{"id":7,"permissions":{"contents":"read","metadata":"read"}}`))
		case "GET /app/installations/7":
			_, _ = w.Write([]byte(`{"id":7,"permissions":{"contents":"read","metadata":"read"}}`))
		case "POST /app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			mu.Lock()
			reads = append(reads, r.Method+" "+r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":8,"full_name":"example/private","private":true,"default_branch":"main"}`))
		}
	}})
	client, err := New(&auth.AppConfig{ClientID: "Iv1.example", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	if token, err := client.RepositoryToken(t.Context(), "example", "private"); token != "" || !errors.Is(err, ErrNoLiveToken) {
		t.Fatalf("RepositoryToken after an empty mint = %q, %v; want no token and ErrNoLiveToken", token, err)
	}
	if token, _, err := client.RepositoryContentsAccess(t.Context(), "example", "private"); token != "" || !errors.Is(err, ErrNoLiveToken) {
		t.Fatalf("RepositoryContentsAccess after an empty mint = %q, %v; want no token and ErrNoLiveToken", token, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reads) != 0 {
		t.Fatalf("GitHub saw %q with no installation token, want no repository read", reads)
	}
}

func TestARepositoryTokenSourceThatAnswersNoTokenGivesNoToken(t *testing.T) {
	t.Parallel()
	client, err := NewRepositoryReader("https://api.github.com", func(context.Context, string, string) (string, int64, time.Time, error) {
		return "", 7, time.Now().Add(time.Hour), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if token, err := client.RepositoryToken(t.Context(), "example", "private"); token != "" || !errors.Is(err, ErrNoLiveToken) {
		t.Fatalf("RepositoryToken from a source that answered no token = %q, %v; want no token and ErrNoLiveToken", token, err)
	}
}
