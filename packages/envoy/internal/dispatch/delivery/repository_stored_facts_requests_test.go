package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// mainsRequest is one request the fake GitHub of TestTheStoredFactsSendMainsRequests was sent: its
// method and path, the class of the credential it carried, whether it carried If-None-Match, and
// the status the fake answered.
type mainsRequest struct {
	method, path, credential string
	validator                bool
	status                   int
}

func (r mainsRequest) String() string {
	validator := "no If-None-Match"
	if r.validator {
		validator = "If-None-Match"
	}
	return fmt.Sprintf("%s %s, %s, %s, answered %d", r.method, r.path, r.credential, validator, r.status)
}

// mainsRequestCredential is the class of the credential an Authorization header carries: the App's
// JWT (three base64url parts, the first a JSON header) or an installation token the fake minted
// (ghs_fake_..., github_prs_test.go's access_tokens handler).
func mainsRequestCredential(header string) string {
	token, bearer := strings.CutPrefix(header, "Bearer ")
	switch {
	case header == "":
		return "no credential"
	case bearer && strings.HasPrefix(token, "ghs_"):
		return "installation token"
	case bearer && strings.HasPrefix(token, "eyJ") && strings.Count(token, ".") == 2:
		return "app JWT"
	}
	return "another credential"
}

// mainsRequestWriter keeps the status a handler answers.
type mainsRequestWriter struct {
	http.ResponseWriter
	status int
}

func (w *mainsRequestWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *mainsRequestWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(body)
}

// Storing what GitHub named a repository changes no request: a pass with two repositories due, a
// writer's results read, a read-only results read, two forced reads of the repository's facts by a
// writer with GitHub's answer changed between them, and a second pass send the requests main's code
// sends for the same schedule, in the same order, each with the same credential, validator and
// answer. The fake answers a repository read with an ETag and answers 304 to a matching
// If-None-Match, so a read that drops its validator, or an extra lookup or mint, changes the log.
// This file uses only functions main has, so the same test runs on main's tree, where it shows the
// list is main's.
func TestTheStoredFactsSendMainsRequests(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const gadgets, widgets = "acme/gadgets", "acme/widgets"
	seedProjectRepository(t, ctx, pool, "GADGETS", "Gadgets", gadgets)
	seedProjectRepository(t, ctx, pool, "WIDGETS", "Widgets", widgets)
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	answers := map[string]string{
		gadgets: `{"id":11,"full_name":"acme/gadgets","default_branch":"trunk","fork":false}`,
		widgets: `{"id":12,"full_name":"acme/widgets","default_branch":"main","fork":false}`,
	}
	for _, repo := range []string{gadgets, widgets} {
		fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			body := answers[repo]
			mu.Unlock()
			digest := sha256.Sum256([]byte(body))
			etag := `"` + hex.EncodeToString(digest[:8]) + `"`
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			fmt.Fprint(w, body)
		})
	}
	var sent []mainsRequest
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		recorder := &mainsRequestWriter{ResponseWriter: w}
		fake.mux.ServeHTTP(recorder, r)
		_, validator := r.Header["If-None-Match"]
		mu.Lock()
		sent = append(sent, mainsRequest{method: r.Method, path: r.URL.Path, credential: mainsRequestCredential(r.Header.Get("Authorization")),
			validator: validator, status: recorder.status})
		mu.Unlock()
	}})
	broker := events.NewBroker()
	write := &BranchWrite{Pool: pool, Broker: broker}
	branches := &Branches{}
	type freshRead struct {
		branch string
		read   RepositoryRead
		facts  RepositoryFacts
	}
	var answered []string
	if err := refreshRepositoryBranches(ctx, pool, broker, client, ""); err != nil {
		t.Errorf("the pass: %v", err)
	}
	if branch, read := branches.DefaultBranchOf(ctx, client, write, widgets, time.Now()); branch != "main" || read != RepositoryReadable {
		answered = append(answered, fmt.Sprintf("the writer's results read answered %q, %v; want main, %v", branch, read, RepositoryReadable))
	}
	if branch, read := (&Branches{}).ReadDefaultBranchOf(ctx, client, &BranchCarry{}, widgets, time.Now()); branch != "main" || read != RepositoryReadable {
		answered = append(answered, fmt.Sprintf("the read-only results read answered %q, %v; want main, %v", branch, read, RepositoryReadable))
	}
	var first freshRead
	first.branch, first.read, first.facts = branches.FreshRepositoryFacts(ctx, client, write, nil, widgets, time.Now())
	if want := (freshRead{branch: "main", read: RepositoryReadable, facts: RepositoryFacts{FullName: widgets, ID: 12}}); first != want {
		answered = append(answered, fmt.Sprintf("the first forced read answered %+v; want %+v", first, want))
	}
	// Another repository takes the name: GitHub answers it with its own id and branch.
	mu.Lock()
	answers[widgets] = `{"id":13,"full_name":"acme/widgets","default_branch":"trunk","fork":false}`
	mu.Unlock()
	var second freshRead
	second.branch, second.read, second.facts = branches.FreshRepositoryFacts(ctx, client, write, nil, widgets, time.Now())
	if want := (freshRead{branch: "trunk", read: RepositoryReadable, facts: RepositoryFacts{FullName: widgets, ID: 13}}); second != want {
		answered = append(answered, fmt.Sprintf("the second forced read answered %+v; want %+v", second, want))
	}
	if err := refreshRepositoryBranches(ctx, pool, broker, client, ""); err != nil {
		t.Errorf("the second pass: %v", err)
	}
	// Main's code at a1cba3df sends, for this schedule (line numbers at a1cba3df):
	//  - The pass lists both repositories (repositoryBranchesQuery, delivery/repository_branches.go:32-52:
	//    no branch row, no wait, so by name) and reads each once (recordRepositoryFromGitHub,
	//    :123-144, readRepository at delivery/branch.go:483-489).
	//  - readRepository takes a token first (repositoryRead, branch.go:458-468, client.RepositoryToken,
	//    githubapp/installation_tokens.go:85-103, repositoryTokenGrants :146-161). It looks the
	//    repository's installation up once per name (installationID, githubapp/installations.go:150-158,
	//    cached 10 minutes, client.go:299; installation, installations.go:119-148: GET
	//    /repos/{owner}/{repo}/installation with the App's JWT, which also keeps the installation's
	//    grant, :146). It mints a token once per installation (token, installation_tokens.go:188-257: a
	//    cached token serves until 5 minutes before its expiry, :195, and the kept grant skips GET
	//    /app/installations/{id}, :207; mintToken, :267-339: POST
	//    /app/installations/{id}/access_tokens with the JWT, answered 201). The fake gives one
	//    installation (1) for every repository, with a token for an hour (github_prs_test.go:102-119,
	//    155-182).
	//  - Client.Repository (githubapp/commits.go:464-481, readRepositoryJSON :23-32, Client.Read and
	//    ReadWithin, client.go:400-411, under the token's installation scope) reads GET
	//    /repos/{owner}/{repo} with the installation token. Every client keeps conditional reads
	//    (client.go:337-339): an answer with an ETag is kept and the next read of the same URL under
	//    the same installation sends it as If-None-Match (githubapp/conditional.go:61-89, keep
	//    :173-198), and a 304 is read as the kept answer.
	//  - The writer's results read on a new Branches finds no answer in its cache (branchOf,
	//    branch.go:299-306) and reads once (readBranch, :321-351); the read-only results read on
	//    another new Branches, with a carry, reads once; each forced read (FreshRepositoryFacts,
	//    :313-318) reads once whatever the cache holds. The first three send the kept ETag and are
	//    answered 304; the last sends it and is answered 200 with the new answer.
	//  - The second pass lists nothing: both rows were read under an hour ago and both projects' ids
	//    are recorded (repositoryBranchesQuery's where clause, repository_branches.go:49).
	request := func(method, path, credential string, validator bool, status int) mainsRequest {
		return mainsRequest{method: method, path: path, credential: credential, validator: validator, status: status}
	}
	const jwt, token = "app JWT", "installation token"
	want := []mainsRequest{
		request(http.MethodGet, "/repos/acme/gadgets/installation", jwt, false, http.StatusOK),
		request(http.MethodPost, "/app/installations/1/access_tokens", jwt, false, http.StatusCreated),
		request(http.MethodGet, "/repos/acme/gadgets", token, false, http.StatusOK),
		request(http.MethodGet, "/repos/acme/widgets/installation", jwt, false, http.StatusOK),
		request(http.MethodGet, "/repos/acme/widgets", token, false, http.StatusOK),
		request(http.MethodGet, "/repos/acme/widgets", token, true, http.StatusNotModified),
		request(http.MethodGet, "/repos/acme/widgets", token, true, http.StatusNotModified),
		request(http.MethodGet, "/repos/acme/widgets", token, true, http.StatusNotModified),
		request(http.MethodGet, "/repos/acme/widgets", token, true, http.StatusOK),
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sent, want) {
		t.Errorf("GitHub was sent requests that differ from main's:\n got %d:\n\t%s\nwant %d:\n\t%s",
			len(sent), mainsRequestLines(sent), len(want), mainsRequestLines(want))
	}
	for _, line := range answered {
		t.Errorf("%s; GitHub was sent:\n\t%s", line, mainsRequestLines(sent))
	}
}

func mainsRequestLines(requests []mainsRequest) string {
	lines := make([]string, len(requests))
	for i, request := range requests {
		lines[i] = request.String()
	}
	return strings.Join(lines, "\n\t")
}
