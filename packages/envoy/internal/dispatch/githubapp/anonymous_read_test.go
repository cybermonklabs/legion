package githubapp

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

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

func TestAReadWithNoTokenSendsNoAuthorization(t *testing.T) {
	t.Parallel()
	client, seen := anonymousReader(t)
	if _, err := client.Repository(t.Context(), "", "example", "public"); err != nil {
		t.Fatalf("anonymous REST read: %v", err)
	}
	if _, _, _, err := client.GraphQL(t.Context(), "", "query { viewer { login } }", nil); err != nil {
		t.Fatalf("anonymous GraphQL read: %v", err)
	}
	got := seen()
	if len(got) != 2 {
		t.Fatalf("GitHub saw %d requests, want the REST and the GraphQL read", len(got))
	}
	for i, values := range got {
		if len(values) != 0 {
			t.Fatalf("request %d carried %d Authorization headers, want none for a read with no token", i, len(values))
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
