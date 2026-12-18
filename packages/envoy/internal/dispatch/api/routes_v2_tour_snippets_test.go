//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
)

func init() { addTourSteps("snippets", snippetsTourSteps) }

// snippetsTourSteps are the route tour's steps of the GitHub snippet route: a repository no project
// names, answered with no lines and no GitHub read, and a project's default repository at a commit,
// answered with its lines. Neither names a missing object: the first step is the route's answer to
// a repository no project names, 200 with no snippet and no 404 of Dispatch's, which tells no
// reader which repositories projects name (github_snippet.go, namesAStoredObject).
func snippetsTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a repository no project names",
			Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{
					Path:  map[string]string{"owner": "tour", "repo": "named-by-no-project"},
					Query: url.Values{"blob": {"main/main.go"}, "from": {"1"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a project's default repository",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				owner, repo := tour.snippetRepository(t, "package main\n\nfunc main() {}\n")
				return tourRequest{
					Path:  map[string]string{"owner": owner, "repo": repo},
					Query: url.Values{"blob": {shaOne + "/main.go"}, "from": {"1"}, "to": {"3"}},
					As:    alice,
				}
			},
		},
	}
}

// snippetRepository makes a project of the tour's own whose default repository is a repository of
// its own, which the tour's GitHub answers as one the App reads, holding main.go with content at
// the commit a snippet's one GraphQL read names (c0, shaOne), and answers the repository's owner
// and name.
func (tour *routeTour) snippetRepository(t *testing.T, content string) (owner, repo string) {
	t.Helper()
	owner, repo = "tour", "snippet-"+uuid.NewString()[:8]
	full := owner + "/" + repo
	seedExec(t, tour.database, "the project's default repository", `update projects set default_repo = $2 where key = $1`,
		tour.project(t), full)
	answerJSON := func(status int, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("encode GitHub's answer: %v", err)
			}
		}
	}
	tour.github.answer(http.MethodGet, "/repos/"+full+"/installation", answerJSON(http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		answerJSON(http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.github.answer(http.MethodPost, "/graphql", answerJSON(http.StatusOK, map[string]any{
		"data": map[string]any{"repository": map[string]any{"databaseId": int64(3130), "visibility": "PUBLIC", "c0": map[string]any{
			"oid": shaOne,
			"file": map[string]any{"object": map[string]any{
				"byteSize": len(content), "isBinary": false, "isTruncated": false, "text": content,
			}},
		}}},
	}))
	return owner, repo
}
