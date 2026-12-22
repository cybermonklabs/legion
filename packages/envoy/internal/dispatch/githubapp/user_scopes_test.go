package githubapp

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestGitHubAuthorityUserScopesAndSuccessorHistory(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"rest", "graphql"} {
		t.Run(transport, func(t *testing.T) {
			database := storetest.Open(t)
			limits := ratelimit.New(database.Pool, ratelimittest.Lanes(t, database.Pool))
			var mu sync.Mutex
			requests := 0
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests++
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if r.Header.Get("Authorization") == "Bearer throwaway-alice" {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
					if transport == "graphql" {
						w.Header().Set("X-RateLimit-Resource", "graphql")
						fmt.Fprint(w, `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`)
					} else {
						w.Header().Set("X-RateLimit-Resource", "core")
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
					}
					return
				}
				if transport == "graphql" {
					fmt.Fprint(w, `{"data":{"repository":{"databaseId":3130,"visibility":"PUBLIC"}}}`)
				} else {
					fmt.Fprint(w, `{"id":3130,"visibility":"public"}`)
				}
			}})
			_, pem := githubtest.Key(t)
			clients := make([]*Client, 2)
			for index := range clients {
				client, err := New(&auth.AppConfig{ClientID: "Iv1.quota", PEM: pem}, base, WithLimits(limits))
				if err != nil {
					t.Fatal(err)
				}
				client.mu.Lock()
				client.rememberTokenLocked("throwaway-installation", 77, time.Now().Add(time.Hour))
				client.mu.Unlock()
				clients[index] = client
			}
			read := func(c *Client, as Credential) error {
				if transport == "graphql" {
					_, err := c.RepositoryAuthority(t.Context(), as, "acme", "widgets")
					return err
				}
				_, err := c.RepositoryAuthorityREST(t.Context(), as, "acme", "widgets")
				return err
			}
			var limited *RateLimitError
			if err := read(clients[0], UserCredential("throwaway-alice", 10)); !errors.As(err, &limited) {
				t.Fatalf("Alice's spent quota = %v", err)
			}
			for _, as := range []Credential{UserCredential("throwaway-bob", 20), InstallationCredential("throwaway-installation")} {
				if err := read(clients[1], as); err != nil {
					t.Fatalf("another budget was held: %v", err)
				}
			}
			mu.Lock()
			before := requests
			mu.Unlock()
			if err := read(clients[1], UserCredential("throwaway-alice-successor", 10)); !errors.As(err, &limited) || !limited.Held {
				t.Fatalf("successor reset rate history: %v", err)
			}
			mu.Lock()
			after := requests
			mu.Unlock()
			if after != before {
				t.Fatal("successor token sent a request inside the learned user limit")
			}
			scope := UserScope(10)
			if transport == "graphql" {
				scope = GraphQLUserScope(10)
			}
			if _, found, err := limits.Get(t.Context(), scope); err != nil || !found {
				t.Fatalf("numeric user's rate record missing: %v %v", found, err)
			}
			for _, scope := range []string{AppScope, GraphQLScope, InstallationScope(77), GraphQLInstallationScope(77), UserScope(20), GraphQLUserScope(20)} {
				if _, found, err := limits.Get(t.Context(), scope); err != nil || found {
					t.Fatalf("unrelated scope %s was held: %v %v", scope, found, err)
				}
			}
			var leaked int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_rate_limits where scope like '%throwaway%'`).Scan(&leaked); err != nil {
				t.Fatal(err)
			}
			if leaked != 0 {
				t.Fatal("rate scope contains a bearer value")
			}
		})
	}
}

func TestGitHubAuthorityUserSecondaryLimitsStayWithTheirUser(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool, ratelimittest.Lanes(t, database.Pool))
	client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit."}`)
	})
	client.limits = limits
	_, err := client.RepositoryAuthority(t.Context(), UserCredential("throwaway-user", 10), "acme", "widgets")
	var limited *RateLimitError
	if !errors.As(err, &limited) || limited.Scope != UserScope(10) {
		t.Fatalf("secondary scope: %v", err)
	}
	if _, found, err := limits.Get(t.Context(), UserScope(10)); err != nil || !found {
		t.Fatalf("user's secondary hold missing: %v %v", found, err)
	}
	for _, scope := range []string{AppScope, GraphQLScope, UserScope(20), GraphQLUserScope(20)} {
		if _, found, err := limits.Get(t.Context(), scope); err != nil || found {
			t.Fatalf("user held %s: %v %v", scope, found, err)
		}
	}
	if strings.Contains(limited.Error(), "throwaway-user") {
		t.Fatal("rate error disclosed the token")
	}
}
