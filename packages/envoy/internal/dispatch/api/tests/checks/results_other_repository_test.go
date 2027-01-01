//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const (
	otherRepositoryJ = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a"
	otherRepositoryK = "9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b"
	otherRepositoryU = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c"
	otherRepositoryW = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	otherRepositoryH = "7070707070707070707070707070707070707070"
)

const otherRepositoryVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
	"The server builds at the head.\n" +
	":::\n"

type otherRepositoryGitHub struct {
	mu          sync.Mutex
	held        map[string]bool
	down        map[string]bool
	commitReads map[string]int
	counter     *githubtest.Counter
	record      *apitest.CiRecordRig
}

func otherRepositoryKey(repo, sha string) string { return repo + "@" + sha }

func (g *otherRepositoryGitHub) Hold(repo, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held[otherRepositoryKey(repo, sha)] = true
}

func (g *otherRepositoryGitHub) setDown(repo string, down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down[repo] = down
}

func (g *otherRepositoryGitHub) Reads(repo, sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.commitReads[otherRepositoryKey(repo, sha)]
}

func (g *otherRepositoryGitHub) Serve(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	readable := map[string]bool{"acme/app": true, "acme/infra": true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if !readable[r.PathValue("owner")+"/"+r.PathValue("repo")] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo, sha := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")
		g.mu.Lock()
		g.commitReads[otherRepositoryKey(repo, sha)]++
		down, held := g.down[repo], g.held[otherRepositoryKey(repo, sha)]
		g.mu.Unlock()
		switch {
		case down:
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"message":"Service Unavailable"}`)
		case held:
			fmt.Fprintf(w, `{"sha":%q}`, sha)
		default:
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	g.record = apitest.NewCIRecordRig(t)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: g.counter.URL(),
		CiRecord:      g.record,
	})
	return handler, database
}

type otherRepositoryBasis struct {
	Kind        string `json:"kind"`
	Commit      string `json:"commit"`
	PullRequest *int   `json:"pull_request"`
	Repo        string `json:"repo"`
}

func (b otherRepositoryBasis) String() string {
	number := "no pull request"
	if b.PullRequest != nil {
		number = "#" + strconv.Itoa(*b.PullRequest)
	}
	return fmt.Sprintf("%s %s at %s, repo %q", b.Kind, number, b.Commit, b.Repo)
}

type otherRepositoryCheck struct {
	BlockID      string                 `json:"block_id"`
	ComparedWith []otherRepositoryBasis `json:"compared_with"`
	PassStands   struct {
		Subjects []struct {
			Basis  otherRepositoryBasis `json:"basis"`
			Answer string               `json:"answer"`
			Reason string               `json:"reason"`
		} `json:"subjects"`
	} `json:"pass_stands"`
}

func otherRepositoryRead(t *testing.T, handler http.Handler, issue, blockID string) otherRepositoryCheck {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []otherRepositoryCheck `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the read of %s holds no check %s: %s", issue, blockID, response.Body.String())
	return otherRepositoryCheck{}
}

func otherRepositoryRecord(t *testing.T, handler http.Handler, issue, commit string) (int, string) {
	t.Helper()
	response := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", commit, nil))
	return response.Code, response.Body.String()
}

func TestAResultAtTheHeadOfAPullRequestInAnotherRepository(t *testing.T) {
	t.Parallel()
	github := &otherRepositoryGitHub{held: map[string]bool{}, down: map[string]bool{}, commitReads: map[string]int{}}
	github.Hold("acme/infra", otherRepositoryJ)
	github.Hold("acme/infra", otherRepositoryK)
	github.Hold("acme/app", otherRepositoryH)
	handler, database := github.Serve(t)
	issue := testserver.IssueInRepository(t, handler, "ACME", "acme/app", "A pull request in another repository")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", otherRepositoryVerification)
	apitest.WriteHead(t, database, "acme/infra", 9, otherRepositoryJ, "open", issue.Key)

	t.Run("a result at J is taken", func(t *testing.T) {
		if status, body := otherRepositoryRecord(t, handler, issue.Key, otherRepositoryJ); status != http.StatusCreated {
			t.Fatalf("a result at J, the head of acme/infra#9: status=%d body=%s; want 201", status, body)
		}
		if app := github.Reads("acme/app", otherRepositoryJ); app != 0 {
			t.Fatalf("GitHub was asked %d times whether acme/app holds J, want never: J is the head of a pull request of %s", app, issue.Key)
		}
	})

	t.Run("a result at a commit acme/infra holds is taken", func(t *testing.T) {
		if status, body := otherRepositoryRecord(t, handler, issue.Key, otherRepositoryK); status != http.StatusCreated {
			t.Fatalf("a result at K, which acme/infra holds and no head names: status=%d body=%s; want 201", status, body)
		}
	})

	t.Run("a commit neither repository holds is refused", func(t *testing.T) {
		response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", otherRepositoryU, nil))
		code, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
			t.Fatalf("a result at U, which neither repository holds: status=%d body=%s; want 400 RESULT_COMMIT_UNKNOWN",
				response.Code, response.Body.String())
		}
		for _, named := range []string{"acme/app", "acme/infra", otherRepositoryU} {
			if !strings.Contains(text, named) {
				t.Fatalf("the refusal reads %q, want %s named", text, named)
			}
		}
	})

	t.Run("a 503 of acme/infra stores the result", func(t *testing.T) {
		github.setDown("acme/infra", true)
		defer github.setDown("acme/infra", false)
		if status, body := otherRepositoryRecord(t, handler, issue.Key, otherRepositoryW); status != http.StatusCreated {
			t.Fatalf("a result at W while acme/infra answers 503: status=%d body=%s; want 201, since a 503 proves nothing", status, body)
		}
	})

	t.Run("a check that CI proves reads the run in acme/infra", func(t *testing.T) {
		apitest.DeliverCIRuns(t, github.record, "acme/infra", otherRepositoryJ, []map[string]any{apitest.CompletedRun(91, "go-checks", "success")})
		check := otherRepositoryRead(t, handler, issue.Key, "c1")
		var answered string
		for _, subject := range check.PassStands.Subjects {
			if subject.Basis.Commit == otherRepositoryJ {
				answered = subject.Answer
			}
		}
		if answered != "yes" {
			t.Fatalf("c1's subject at J reads %q, want yes from the run in acme/infra: %+v", answered, check.PassStands.Subjects)
		}
		apitest.RequireNoCIReadOfGitHub(t, github.counter, "the results read of c1 at J")
	})

	t.Run("the basis of #9 names acme/infra", func(t *testing.T) {
		apitest.WriteHead(t, database, "acme/app", 70, otherRepositoryH, "open", issue.Key)
		bases := map[string]otherRepositoryBasis{}
		for _, basis := range otherRepositoryRead(t, handler, issue.Key, "k1").ComparedWith {
			bases[basis.Commit] = basis
		}
		if got := bases[otherRepositoryJ]; got.PullRequest == nil || *got.PullRequest != 9 || got.Repo != "acme/infra" {
			t.Fatalf("k1's basis at J = %v, want #9 of acme/infra", got)
		}
		if got := bases[otherRepositoryH]; got.PullRequest == nil || *got.PullRequest != 70 || got.Repo != "" {
			t.Fatalf("k1's basis at H = %v, want #70 with no repository: acme/app is the issue's own", got)
		}
	})
}

func TestAFailedReadOfThePullRequestHeadsRefusesTheRecord(t *testing.T) {
	t.Parallel()
	github := &otherRepositoryGitHub{held: map[string]bool{}, down: map[string]bool{}, commitReads: map[string]int{}}
	github.Hold("acme/infra", otherRepositoryJ)
	github.Hold("acme/app", otherRepositoryH)
	handler, database := github.Serve(t)
	issue := testserver.IssueInRepository(t, handler, "ACME", "acme/app", "Pull request heads Dispatch cannot read")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", otherRepositoryVerification)
	apitest.WriteHead(t, database, "acme/infra", 9, otherRepositoryJ, "open", issue.Key)
	if _, err := database.Pool.Exec(t.Context(),
		`alter table pull_request_heads rename to pull_request_heads_unreadable`); err != nil {
		t.Fatalf("make the pull request heads unreadable: %v", err)
	}
	eventsBefore := resultEventsOn(t, database, issue.Key)

	refused := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", otherRepositoryJ, nil))

	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusInternalServerError || code != "INTERNAL" {
		t.Fatalf("a result at J, the head of acme/infra#9, with the heads unreadable: status=%d body=%s; want 500 INTERNAL",
			refused.Code, refused.Body.String())
	}
	if stored := resultEventsOn(t, database, issue.Key) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	if rows := apitest.ResultRowsOn(t, database, issue.Key); rows != 0 {
		t.Errorf("the refused result left %d check_results rows, want none", rows)
	}
	if status, body := otherRepositoryRecord(t, handler, issue.Key, otherRepositoryH); status != http.StatusCreated {
		t.Fatalf("a result at H, which acme/app holds, with the heads unreadable: status=%d body=%s; want 201", status, body)
	}
}

const otherRepositoryS = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"

type otherRepositoryStanding struct {
	results  map[string]otherRepositoryCommitStands
	subjects map[string]string
}

type otherRepositoryCommitStands struct {
	Answer string                `json:"answer"`
	Basis  *otherRepositoryBasis `json:"basis"`
}

func otherRepositoryStandingOf(t *testing.T, handler http.Handler, issue string) otherRepositoryStanding {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			Results []struct {
				ID           string                      `json:"id"`
				CommitStands otherRepositoryCommitStands `json:"commit_stands"`
			} `json:"results"`
			PassStands struct {
				Subjects []struct {
					Basis  otherRepositoryBasis `json:"basis"`
					Answer string               `json:"answer"`
				} `json:"subjects"`
			} `json:"pass_stands"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	standing := otherRepositoryStanding{results: map[string]otherRepositoryCommitStands{}, subjects: map[string]string{}}
	for _, check := range read.Checks {
		if check.BlockID != "k1" {
			continue
		}
		for _, result := range check.Results {
			standing.results[result.ID] = result.CommitStands
		}
		for _, subject := range check.PassStands.Subjects {
			standing.subjects[subject.Basis.Commit] = subject.Answer
		}
	}
	return standing
}

func TestAResultStandsOnlyAtAHeadOfItsOwnRepository(t *testing.T) {
	t.Parallel()
	github := &otherRepositoryGitHub{held: map[string]bool{}, down: map[string]bool{}, commitReads: map[string]int{}}
	github.Hold("acme/app", otherRepositoryS)
	github.Hold("acme/infra", otherRepositoryS)
	handler, database := github.Serve(t)
	issue := testserver.IssueInRepository(t, handler, "ACME", "acme/app", "A commit two repositories hold")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", otherRepositoryVerification)
	own := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", otherRepositoryS, map[string]any{"role": "tester"}))
	if own.Code != http.StatusCreated {
		t.Fatalf("the tester's pass of k1 at S: status=%d body=%s", own.Code, own.Body.String())
	}
	ownID := apitest.DecodeBody[apitest.RecordedResult](t, own).Result.ID
	apitest.WriteHead(t, database, "acme/infra", 9, otherRepositoryS, "open", issue.Key)

	standing := otherRepositoryStandingOf(t, handler, issue.Key)
	if got := standing.results[ownID]; got.Answer != "other_commit" {
		t.Fatalf("the pass of acme/app at S stands %+v, want other_commit: S is the head of acme/infra#9, another repository's pull request", got)
	}
	if got := standing.subjects[otherRepositoryS]; got != "no" {
		t.Fatalf("#9's head reads %q, want no: the one pass at its commit is of acme/app", got)
	}

	linked := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", otherRepositoryS, map[string]any{"role": "tester"}))
	if linked.Code != http.StatusCreated {
		t.Fatalf("the tester's pass of k1 at #9's head: status=%d body=%s", linked.Code, linked.Body.String())
	}
	linkedID := apitest.DecodeBody[apitest.RecordedResult](t, linked).Result.ID
	standing = otherRepositoryStandingOf(t, handler, issue.Key)
	if got := standing.results[linkedID]; got.Answer != "at_basis" || got.Basis == nil || got.Basis.PullRequest == nil ||
		*got.Basis.PullRequest != 9 || got.Basis.Repo != "acme/infra" {
		t.Fatalf("the pass at #9's head stands %+v, want at_basis at acme/infra#9", got)
	}
	if got := standing.subjects[otherRepositoryS]; got != "yes" {
		t.Fatalf("#9's head reads %q after the pass at its head, want yes", got)
	}
}
