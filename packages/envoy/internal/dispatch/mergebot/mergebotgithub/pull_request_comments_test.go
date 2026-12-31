package mergebotgithub_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func commentsClient(t *testing.T, answer http.HandlerFunc) *githubapp.Client {
	t.Helper()
	encode := func(w http.ResponseWriter, status int, value any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	installation := map[string]any{"id": 7, "app_slug": "merge-bot-tests", "account": map[string]any{"login": "acme"},
		"permissions": map[string]string{"metadata": "read", "pull_requests": "write"}}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/widgets/installation", "GET /app/installations/7":
			encode(w, http.StatusOK, installation)
		case "GET /repos/acme/widgets":
			encode(w, http.StatusOK, map[string]any{"id": 11, "full_name": "acme/widgets"})
		case "POST /app/installations/7/access_tokens":
			var asked struct {
				RepositoryIDs []int64 `json:"repository_ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&asked)
			expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			if len(asked.RepositoryIDs) == 0 {
				encode(w, http.StatusCreated, map[string]any{"token": "ghs_reader", "expires_at": expires})
				return
			}
			encode(w, http.StatusCreated, map[string]any{"token": "ghs_writer", "expires_at": expires, "repository_selection": "selected",
				"permissions":  map[string]string{"pull_requests": "write", "metadata": "read"},
				"repositories": []any{map[string]any{"id": 11, "full_name": "acme/widgets"}}})
		case "POST /repos/acme/widgets/issues/5/comments":
			answer(w, r)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	_, pem := githubtest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.tell", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestPullRequestCommentsAnswersASecondaryLimitAsALimitAndARefusalAsItsStatus checks the errors
// the merge bot's teller sorts: GitHub's 403 for a secondary rate limit comes back as a rate
// limit, which the teller tries again, and a 403 that refuses the comment as that status.
func TestPullRequestCommentsAnswersASecondaryLimitAsALimitAndARefusalAsItsStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  http.HandlerFunc
		limited bool
		status  int
	}{
		{"secondary_limit", func(w http.ResponseWriter, _ *http.Request) { githubtest.WriteSecondaryLimit(w, "30") }, true, 0},
		{"refused", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		}, false, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := mergebotgithub.NewPullRequestComments(commentsClient(t, tc.answer)).Comment(t.Context(), "acme/widgets", 5, "the departure")
			_, limited := githubapp.AsRateLimit(err)
			status := 0
			var refused *githubapp.StatusError
			if errors.As(err, &refused) {
				status = refused.Status
			}
			if limited != tc.limited || status != tc.status {
				t.Fatalf("Comment = %v; want a rate limit %t and a status %d", err, tc.limited, tc.status)
			}
		})
	}
}
