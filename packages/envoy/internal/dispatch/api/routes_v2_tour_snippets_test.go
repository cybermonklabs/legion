package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

func init() { addTourSteps("snippets", snippetsTourSteps) }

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
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: tourSealedStep + " grants it",
			Status: http.StatusOK, Setup: readSealed(tourGitHubGranted),
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: tourSealedStep + " refuses it",
			Status: http.StatusOK, Setup: readSealed(tourGitHubRefused),
		},
	}
}

// A private repository and two members who see its project. GitHub shows the repository to the
// App's installation and to the token of the one member's linked account, and not to the other's.
// tourSteps sorts by name, so the member who may see it reads first and the file is cached when the
// other reads.
const (
	tourSealedStep       = "a private repository, as the member GitHub"
	tourSealedRepository = "tour/sealed-widgets"
	tourSealedCommit     = "5eed5eed5eed5eed5eed5eed5eed5eed5eed5eed"
	tourSealedPath       = "sealed.go"
	tourSealedText       = "package sealed\n\nfunc Sealed() {}\n"

	tourGitHubGranted = "github-granted"
	tourGitHubRefused = "github-refused"
)

var tourGitHubReaders = map[string]struct {
	principal auth.Principal
	user      githuboauth.User
	token     string
}{
	tourGitHubGranted: {auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-github-granted"},
		githuboauth.User{ID: 7101, Login: "granted-on-github"}, "throwaway_granted"},
	tourGitHubRefused: {auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-github-refused"},
		githuboauth.User{ID: 7102, Login: "refused-on-github"}, "throwaway_refused"},
}

func readSealed(login string) func(*testing.T, *routeTour) tourRequest {
	return func(t *testing.T, tour *routeTour) tourRequest {
		tour.sealedRepository(t)
		tour.linkGitHubReader(t, login)
		owner, repo, _ := strings.Cut(tourSealedRepository, "/")
		return tourRequest{
			Path:  map[string]string{"owner": owner, "repo": repo},
			Query: url.Values{"blob": {tourSealedCommit + "/" + tourSealedPath}, "from": {"1"}, "to": {"2"}},
			As:    tourPerson(login),
		}
	}
}

func (tour *routeTour) sealedRepository(t *testing.T) {
	t.Helper()
	var named bool
	if err := tour.database.Pool.QueryRow(t.Context(), `select exists (select from projects where default_repo = $1)`, tourSealedRepository).Scan(&named); err != nil {
		t.Fatalf("read which project names %s: %v", tourSealedRepository, err)
	}
	if !named {
		seedExec(t, tour.database, "the private repository's project", `update projects set default_repo = $2 where key = $1`,
			tour.project(t), tourSealedRepository)
	}
	const installation = "ghs_sealed"
	tour.github.answer(http.MethodGet, "/repos/"+tourSealedRepository+"/installation", tourGitHubJSON(t, http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		tourGitHubJSON(t, http.StatusCreated, map[string]any{"token": installation, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.github.answer(http.MethodPost, "/graphql", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token != installation && token != tourGitHubReaders[tourGitHubGranted].token {
			tourGitHubJSON(t, http.StatusOK, map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{
				"type": "NOT_FOUND", "path": []string{"repository"}, "message": "Could not resolve to a Repository with the name '" + tourSealedRepository + "'.",
			}}})(w, r)
			return
		}
		tourGitHubJSON(t, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{
			"databaseId": int64(3131), "visibility": "PRIVATE", "c0": map[string]any{
				"oid": tourSealedCommit,
				"file": map[string]any{"object": map[string]any{
					"byteSize": len(tourSealedText), "isBinary": false, "isTruncated": false, "text": tourSealedText,
				}},
			},
		}}})(w, r)
	})
}

// linkGitHubReader links login's GitHub account, once for its server, with a token that outlives
// the run.
func (tour *routeTour) linkGitHubReader(t *testing.T, login string) {
	t.Helper()
	reader := tourGitHubReaders[login]
	connections := github.NewConnections(tour.database.Pool, testSigningKey)
	if held, err := connections.Account(t.Context(), reader.principal); err != nil {
		t.Fatalf("read the GitHub account of %s: %v", login, err)
	} else if held.State != github.Unlinked {
		return
	}
	linkGitHub(t, connections, login, reader.principal, reader.user, githuboauth.Tokens{AccessToken: reader.token, AccessExpiresIn: pastTheRun})
}

func linkGitHub(t *testing.T, connections *github.Connections, login string, principal auth.Principal, user githuboauth.User, tokens githuboauth.Tokens) {
	t.Helper()
	nonce := uuid.NewString()
	if err := connections.StartLink(t.Context(), nonce, login, principal, time.Hour); err != nil {
		t.Fatalf("start the link of %s's GitHub account: %v", login, err)
	}
	claim, err := connections.ClaimLink(t.Context(), nonce, login, principal, time.Hour)
	if err != nil {
		t.Fatalf("claim the link of %s's GitHub account: %v", login, err)
	}
	if err := connections.CompleteLink(t.Context(), claim, user, tokens, nil); err != nil {
		t.Fatalf("complete the link of %s's GitHub account: %v", login, err)
	}
}

func tourGitHubJSON(t *testing.T, status int, body any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode GitHub's answer: %v", err)
		}
	}
}

func TestEachMemberOfTheSnippetPairReadsThePrivateRepositoryAsItsOwnGitHubTokenAllows(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var answers []wire.GitHubSnippetAnswer
	for _, step := range tourSteps() {
		if !strings.HasPrefix(step.Name, tourSealedStep) {
			continue
		}
		reading, request := step.setup(t, tour)
		response := reading.send(t, reading.stepRoute(t, step), request, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: answered %d %s, want 200", step.name(), response.Code, response.Body)
		}
		answers = append(answers, decodeBody[wire.GitHubSnippetAnswer](t, response))
	}
	if len(answers) != 2 || answers[0].Snippet == nil || !slices.Equal(answers[0].Snippet.Lines, []string{"package sealed", ""}) || answers[1].Snippet != nil {
		t.Fatalf("the granted member and then the refused one read %+v, want the private file's two lines and then no snippet", answers)
	}
	var stored string
	if err := tour.database.Pool.QueryRow(t.Context(), `select concat_ws(', ',
		(select visibility from github_repository_visibility where repository = $1),
		(select string_agg(subject || ' ' || granted, ', ' order by subject) from github_reader_proofs where repository = $1))`, tourSealedRepository).Scan(&stored); err != nil {
		t.Fatalf("read the stored authority: %v", err)
	}
	if want := "PRIVATE, tour-subject-github-granted true, tour-subject-github-refused false"; stored != want {
		t.Errorf("the stored visibility and proofs are %q, want %q", stored, want)
	}
}

func (tour *routeTour) snippetRepository(t *testing.T, content string) (owner, repo string) {
	t.Helper()
	owner, repo = "tour", "snippet-"+uuid.NewString()[:8]
	full := owner + "/" + repo
	seedExec(t, tour.database, "the project's default repository", `update projects set default_repo = $2 where key = $1`,
		tour.project(t), full)
	tour.github.answer(http.MethodGet, "/repos/"+full+"/installation", tourGitHubJSON(t, http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		tourGitHubJSON(t, http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.github.answer(http.MethodPost, "/graphql", tourGitHubJSON(t, http.StatusOK, map[string]any{
		"data": map[string]any{"repository": map[string]any{"databaseId": int64(3130), "visibility": "PUBLIC", "c0": map[string]any{
			"oid": shaOne,
			"file": map[string]any{"object": map[string]any{
				"byteSize": len(content), "isBinary": false, "isTruncated": false, "text": content,
			}},
		}}},
	}))
	return owner, repo
}
