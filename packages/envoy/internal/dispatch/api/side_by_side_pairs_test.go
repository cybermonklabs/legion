package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

// callerVisibilityPair is a route's visibility pair. Where the route's rule on who may see a row
// reads state other than the project, the world holds two callers of one kind who both see the
// project: one may see the row and the other may not. The side-by-side recorder sends the pair's
// request as each after the route's other callers (sideBySideRecording.pair).
type callerVisibilityPair struct {
	// kind is the kind of caller both are, as capturedCallers names it.
	kind string
	// seed writes through the store what the pair reads, once for its world, and answers the
	// caller who may see the row, the one who may not, and the request.
	seed func(t *testing.T, w *callerWorld) (sees, hidden callerPairCaller, send callerSend)
}

// callerPairCaller is one caller of a visibility pair: its name in the record, and how it presents
// a request.
type callerPairCaller struct {
	name    string
	present func(t *testing.T, w *callerWorld, send callerSend) *http.Request
}

// callerVisibilityPairs are the routes' visibility pairs, by mount. A GitHub snippet's rule reads
// what GitHub answers the reader's own token for the repository.
var callerVisibilityPairs = map[string]callerVisibilityPair{
	"GET /api/v1/repositories/{owner}/{repo}/snippet": {kind: "cookie", seed: callerSnippetPair("/api/v1")},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {kind: "cookie", seed: callerSnippetPair("/api/v2")},
}

// The private repository of the snippet pair, which callerOtherProject names, and the two members
// whose linked GitHub accounts read it: GitHub grants the one and refuses the other. Each account's
// access token has expired, so a read refreshes it with the account's own refresh token, and the
// reads world's GitHub answers each token as its refresh token's owner (callerReadsGitHub).
const (
	callerPrivateRepo   = "acme/sealed-widgets"
	callerPrivateRepoID = 3131
	callerPrivateCommit = "5eed5eed5eed5eed5eed5eed5eed5eed5eed5eed"
	callerPrivatePath   = "sealed.go"
	callerPrivateText   = "package sealed\n\nfunc Sealed() {}\n"

	callerGitHubGranted = "github-granted@example.com"
	callerGitHubRefused = "github-refused@example.com"

	callerGrantedRefreshToken = "replaced-refresh-token-granted-not-a-secret"
	callerRefusedRefreshToken = "replaced-refresh-token-refused-not-a-secret"
)

// callerGitHubReaders are the snippet pair's members, each with the verified principal its browser
// sign-in carries (callerIdentity.Principal), its GitHub account and its refresh token.
var callerGitHubReaders = map[string]struct {
	principal    auth.Principal
	user         githuboauth.User
	refreshToken string
}{
	callerGitHubGranted: {auth.Principal{Issuer: callerPrincipal.Issuer, Subject: "callers-subject-github-granted"},
		githuboauth.User{ID: 7101, Login: "granted-on-github"}, callerGrantedRefreshToken},
	callerGitHubRefused: {auth.Principal{Issuer: callerPrincipal.Issuer, Subject: "callers-subject-github-refused"},
		githuboauth.User{ID: 7102, Login: "refused-on-github"}, callerRefusedRefreshToken},
}

// callerAccessTokenFor is the access token the reads world's GitHub answers a refresh with: one of
// the refresh token's owner's own.
func callerAccessTokenFor(refreshToken string) string {
	return strings.Replace(refreshToken, "refresh-token", "access-token", 1)
}

func callerSnippetPair(prefix string) func(t *testing.T, w *callerWorld) (callerPairCaller, callerPairCaller, callerSend) {
	return func(t *testing.T, w *callerWorld) (callerPairCaller, callerPairCaller, callerSend) {
		t.Helper()
		w.linkGitHubReaders(t)
		reader := func(login string) callerPairCaller {
			return callerPairCaller{name: "the sign-in cookie of " + login, present: func(t *testing.T, w *callerWorld, send callerSend) *http.Request {
				return callerCookie(login)(t, w, send, callerTarget{})
			}}
		}
		return reader(callerGitHubGranted), reader(callerGitHubRefused), callerSend{method: http.MethodGet,
			target: prefix + "/repositories/" + callerPrivateRepo + "/snippet?blob=" + callerPrivateCommit + "/" + callerPrivatePath + "&from=1&to=2"}
	}
}

// linkGitHubReaders names the private repository on callerOtherProject and makes each of
// callerGitHubReaders a member that project's list names, signed in at a browser, whose GitHub
// account is linked with an access token that has expired. It does so once for its world.
func (w *callerWorld) linkGitHubReaders(t *testing.T) {
	t.Helper()
	if _, linked := w.cookies[callerGitHubGranted]; linked {
		return
	}
	ctx := context.Background()
	seedExec(t, w.database, "the private repository of "+callerOtherProject, `update projects set default_repo = $2 where key = $1`,
		callerOtherProject, callerPrivateRepo)
	sessions := peoplestore.NewPgSessionStore(w.database.Pool)
	connections := store.NewGitHubConnections(w.database.Pool, testSigningKey)
	for _, login := range slices.Sorted(maps.Keys(callerGitHubReaders)) {
		reader := callerGitHubReaders[login]
		seedMember(t, w.database, w.deps, login, "restricted", callerOtherProject)
		generation, err := sessions.EnsureSession(ctx, login)
		if err != nil {
			t.Fatalf("start %s's browser session: %v", login, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
		if err != nil {
			t.Fatalf("parse %s's session cookie: %v", login, err)
		}
		w.cookies[login] = cookie
		nonce := uuid.NewString()
		if err := connections.StartLink(ctx, nonce, login, reader.principal, time.Hour); err != nil {
			t.Fatalf("start the link of %s's GitHub account: %v", login, err)
		}
		claim, err := connections.ClaimLink(ctx, nonce, login, reader.principal, time.Hour)
		if err != nil {
			t.Fatalf("claim the link of %s's GitHub account: %v", login, err)
		}
		tokens := githuboauth.Tokens{AccessToken: callerAccessTokenFor(reader.refreshToken), RefreshToken: reader.refreshToken,
			AccessExpiresIn: time.Hour, RefreshExpiresIn: pastTheRun}
		if err := connections.CompleteLink(ctx, claim, reader.user, tokens, nil); err != nil {
			t.Fatalf("complete the link of %s's GitHub account: %v", login, err)
		}
		seedExec(t, w.database, "the expired access token of "+login, `update github_connections set access_expires_at = clock_timestamp() - interval '1 second'
			where issuer = $1 and subject = $2`, reader.principal.Issuer, reader.principal.Subject)
	}
}

// Each linked member of the snippet pair reads the private repository as GitHub answers its own
// token: the reads world's GitHub grants the one member's refreshed token and refuses the other's,
// so the one is answered the snippet's lines and the other none, and the server stores GitHub's
// private visibility and each member's proof. The capture's callers and the drives keep their
// GitHub: only the private repository and the pair's refresh tokens are answered otherwise.
func TestEachMemberOfTheSnippetPairReadsThePrivateRepositoryAsItsOwnGitHubTokenAllows(t *testing.T) {
	t.Parallel()
	world := newCallerReads(t, callerServer{}, newServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	for _, pattern := range []string{"GET /api/v1/repositories/{owner}/{repo}/snippet", "GET /api/v2/repositories/{owner}/{repo}/snippet"} {
		sees, hidden, send := callerVisibilityPairs[pattern].seed(t, world)
		answers := map[string]string{}
		for _, caller := range []callerPairCaller{sees, hidden} {
			response := httptest.NewRecorder()
			world.handler.ServeHTTP(response, caller.present(t, world, send))
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: status=%d body=%s, want 200", pattern, caller.name, response.Code, cutBody(response.Body.String()))
			}
			answers[caller.name] = response.Body.String()
		}
		var seen, unseen gitHubSnippetAnswer
		if err := json.Unmarshal([]byte(answers[sees.name]), &seen); err != nil || seen.Snippet == nil ||
			seen.Snippet.Commit != callerPrivateCommit || !slices.Equal(seen.Snippet.Lines, []string{"package sealed", ""}) {
			t.Fatalf("%s as %s answered %s (%v), want the private file's first two lines", pattern, sees.name, answers[sees.name], err)
		}
		if err := json.Unmarshal([]byte(answers[hidden.name]), &unseen); err != nil || unseen.Snippet != nil {
			t.Fatalf("%s as %s answered %s (%v), want no snippet", pattern, hidden.name, answers[hidden.name], err)
		}
	}
	if visibility := world.strings(t, `select visibility from github_repository_visibility where repository = $1`, callerPrivateRepo); !slices.Equal(visibility, []string{"PRIVATE"}) {
		t.Fatalf("the stored visibility of %s is %v, want PRIVATE", callerPrivateRepo, visibility)
	}
	proofs := world.strings(t, `select subject || ' ' || granted::text from github_reader_proofs where repository = $1 group by subject, granted order by subject`, callerPrivateRepo)
	want := []string{callerGitHubReaders[callerGitHubGranted].principal.Subject + " true", callerGitHubReaders[callerGitHubRefused].principal.Subject + " false"}
	if !slices.Equal(proofs, want) {
		t.Fatalf("the stored proofs of %s are %v, want %v", callerPrivateRepo, proofs, want)
	}
}
