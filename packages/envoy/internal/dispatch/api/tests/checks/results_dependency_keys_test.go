//go:build testhooks

package checks_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type dependencyRow struct {
	name, route string
	applies     func(r *http.Request) bool
	key         func(r *http.Request) string
}

const (
	holdsRow        = "a merge a commit holds"
	installationRow = "the installation lookup"
	grantRow        = "the installation's grant"
	tokenRow        = "the installation's token"
)

const pageAttempts = 3

var dependencyKeys = []dependencyRow{
	{
		name: holdsRow, route: parityCompare,
		applies: func(r *http.Request) bool {
			base, head := compareSides(r)
			return commitid.Valid(base) && commitid.Valid(head) && r.URL.Query().Get("per_page") == "1" && r.URL.Query().Get("page") == "2"
		},
		key: func(r *http.Request) string {
			commit, merge := compareSides(r)
			return holdsKey(standInRepo(r), commit, merge)
		},
	},
	{
		name: installationRow, route: parityInstallation,
		key: func(r *http.Request) string { return installationKey(standInRepo(r)) },
	},
	{
		name: grantRow, route: "GET /app/installations/{id}",
		key: func(r *http.Request) string { return grantKey(r.PathValue("id")) },
	},
	{
		name: tokenRow, route: parityToken,
		key: func(r *http.Request) string { return tokenKey(r.PathValue("id")) },
	},
}

func holdsKey(repo, commit, merge string) string {
	return fmt.Sprintf("whether %s's %s holds %s", repo, commit, merge)
}

func installationKey(repo string) string {
	return "the installation of " + repo
}

func grantKey(installation string) string {
	return "the grant of installation " + installation
}

func tokenKey(installation string) string {
	return "a token of installation " + installation
}

func standInRepo(r *http.Request) string {
	return r.PathValue("owner") + "/" + r.PathValue("repo")
}

func compareSides(r *http.Request) (string, string) {
	base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
	return base, head
}

func rowOf(route string, r *http.Request) (string, string) {
	for _, row := range dependencyKeys {
		if row.route == route && (row.applies == nil || row.applies(r)) {
			return row.name, row.key(r)
		}
	}
	return "", route + " " + r.URL.Path
}

// TestEveryGitHubRouteOfTheResultsReadHasAKeyRow counts the fixed-commit comparisons and
// their authorization requests. Even when the tokens lapse, the grant serves both mints.
func TestEveryGitHubRouteOfTheResultsReadHasAKeyRow(t *testing.T) {
	t.Parallel()
	fixture := newKeyedFixture(t, true)
	fixture.leaveComparisonsMissing(t, true)
	fixture.coldGrant(t)
	read, requests := fixture.origin.Read(t, fixture, discoveryWriter, "a read missing two fixed comparisons")
	wantKeyedSends(t, requests,
		standInRequest{row: grantRow, route: "GET /app/installations/{id}", key: grantKey("77"), status: http.StatusOK},
		keyedTokenSend(),
		keyedTokenSend(),
		keyedCompareSend(keyedOnMain, http.StatusOK),
		keyedCompareSend(keyedOffMain, http.StatusOK),
	)
	fixture.origin.wantComparisonCharges(t, 5, 5)
	wantKeyedCommitStands(t, read, "d1", keyedOnMain, model.CommitAtBasis, "")
	wantKeyedCommitStands(t, read, "m1", keyedOnMain, model.CommitAtBasis, "")
	wantKeyedCommitStands(t, read, "d1", keyedOffMain, model.CommitOtherCommit, "")
	wantKeyedStoredHold(t, fixture.origin.rig.Database, keyedOnMain, delivery.Holds, true)
	wantKeyedStoredHold(t, fixture.origin.rig.Database, keyedOffMain, delivery.DoesNotHold, true)
	apitest.RequireNoCIReadOfGitHub(t, fixture.github.counter, "the read missing two fixed comparisons")
}

// TestOneResultsReadAsksGitHubEachKeyOnce reads non-comparison facts from the store.
// The next read can retry a failed fixed comparison. Once stored, the answer needs no request.
func TestOneResultsReadAsksGitHubEachKeyOnce(t *testing.T) {
	t.Parallel()
	for _, caller := range discoveryCallers {
		t.Run("one read by "+caller.who, func(t *testing.T) {
			t.Parallel()
			fixture := newKeyedFixture(t, false)
			database := fixture.origin.rig.Database
			process := fixture.Process(t, database)
			_, requests := process.Read(t, fixture, caller, "the read without a fixed comparison to ask")
			wantKeyedSends(t, requests)
			process.wantComparisonCharges(t, 0, 0)

			fixture.leaveComparisonsMissing(t, false)
			fixture.github.mu.Lock()
			fixture.github.faults[holdsKey(parityRepo, keyedOnMain, keyedMerge)] = []int{http.StatusBadGateway}
			fixture.github.mu.Unlock()
			failed, requests := process.Read(t, fixture, caller, "the read whose fixed comparison gets a 502")
			wantKeyedSends(t, requests, keyedInstallationSend(), keyedTokenSend(), keyedCompareSend(keyedOnMain, http.StatusBadGateway))
			process.wantComparisonCharges(t, 3, 3)
			for _, block := range []string{"d1", "m1"} {
				wantKeyedCommitStands(t, failed, block, keyedOnMain, model.CommitUnknown, model.ReasonReadFailed)
			}
			wantKeyedStoredHold(t, database, keyedOnMain, delivery.HoldUnknown, false)

			retried, requests := process.Read(t, fixture, caller, "the next read retries the fixed comparison")
			wantKeyedSends(t, requests, keyedCompareSend(keyedOnMain, http.StatusOK))
			process.wantComparisonCharges(t, 4, 4)
			for _, block := range []string{"d1", "m1"} {
				wantKeyedCommitStands(t, retried, block, keyedOnMain, model.CommitAtBasis, "")
			}
			wantKeyedStoredHold(t, database, keyedOnMain, delivery.Holds, true)
			apitest.RequireNoCIReadOfGitHub(t, fixture.github.counter, "the reads by "+caller.who)
		})
	}
	t.Run("a key a stored fact answers", func(t *testing.T) {
		t.Parallel()
		fixture := newKeyedFixture(t, false)
		database := fixture.origin.rig.Database
		fixture.leaveComparisonsMissing(t, false)
		writer := fixture.Process(t, database)
		read, requests := writer.Read(t, fixture, discoveryWriter, "the writer's read of a missing fixed comparison")
		wantKeyedSends(t, requests, keyedInstallationSend(), keyedTokenSend(), keyedCompareSend(keyedOnMain, http.StatusOK))
		writer.wantComparisonCharges(t, 3, 3)
		wantKeyedCommitStands(t, read, "m1", keyedOnMain, model.CommitAtBasis, "")
		wantKeyedStoredHold(t, database, keyedOnMain, delivery.Holds, true)

		reader := fixture.Process(t, database)
		read, requests = reader.Read(t, fixture, discoveryReadOnly, "a read-only read in a fresh process after the comparison was stored")
		wantKeyedSends(t, requests)
		reader.wantComparisonCharges(t, 0, 3)
		for _, block := range []string{"d1", "m1"} {
			wantKeyedCommitStands(t, read, block, keyedOnMain, model.CommitAtBasis, "")
		}
	})
}

func wantKeyedSends(t *testing.T, got []standInRequest, want ...standInRequest) {
	t.Helper()
	count := func(requests []standInRequest) map[standInRequest]int {
		counts := make(map[standInRequest]int, len(requests))
		for _, request := range requests {
			counts[request]++
		}
		return counts
	}
	if !maps.Equal(count(got), count(want)) {
		t.Errorf("the results read sent GitHub %+v, want exactly %+v", got, want)
	}
}

func keyedInstallationSend() standInRequest {
	return standInRequest{row: installationRow, route: parityInstallation, key: installationKey(parityRepo), status: http.StatusOK}
}

func keyedTokenSend() standInRequest {
	return standInRequest{row: tokenRow, route: parityToken, key: tokenKey("77"), status: http.StatusCreated}
}

func keyedCompareSend(commit string, status int) standInRequest {
	return standInRequest{row: holdsRow, route: parityCompare, key: holdsKey(parityRepo, commit, keyedMerge),
		query: "per_page=1&page=2", status: status}
}

func wantKeyedCommitStands(t *testing.T, read apitest.IssueResults, block, commit, answer, reason string) {
	t.Helper()
	for _, result := range apitest.CheckOf(t, read, block).Results {
		if result.CommitSHA == commit {
			if stands := result.CommitStands; stands == nil || stands.Answer != answer || stands.Reason != reason {
				t.Errorf("%s's result at %s stands %+v, want %s (reason %q)", block, commit, stands, answer, reason)
			}
			return
		}
	}
	t.Errorf("the read holds no result for %s at %s", block, commit)
}

func wantKeyedStoredHold(t *testing.T, database *store.Store, commit string, answer delivery.HoldAnswer, found bool) {
	t.Helper()
	got, held, err := delivery.StoredCommitHolds(t.Context(), database.Pool, parityRepo, commit, keyedMerge)
	if err != nil || got != answer || held != found {
		t.Fatalf("the stored comparison of %s with %s returned %v, found=%t, err=%v; want %v, found=%t",
			commit, keyedMerge, got, held, err, answer, found)
	}
}

func (p keyedProcess) wantComparisonCharges(t *testing.T, calls, spent int) {
	t.Helper()
	if got := p.calls.resultsOf("77"); got != calls {
		t.Errorf("the process counted %d calls for installation 77 or the App under results, want %d: %s", got, calls, p.calls.text())
	}
	var got int
	if err := p.rig.Database.Pool.QueryRow(t.Context(), `
		select coalesce((select cardinality(sends) from github_send_allowances where name = $1), 0)
	`, delivery.ResultsComparisonAllowance).Scan(&got); err != nil {
		t.Fatalf("read the comparison allowance: %v", err)
	}
	if got != spent {
		t.Errorf("the comparison allowance counted %d sends, want %d", got, spent)
	}
}

type keyedGitHub struct {
	counter  *githubtest.Counter
	mu       sync.Mutex
	faults   map[string][]int
	lapsing  bool
	refusals int
	served   []standInRequest
}

type standInRequest struct {
	row, route, key, query string
	status                 int
}

func newKeyedGitHub(t *testing.T, lapsing bool) *keyedGitHub {
	t.Helper()
	g := &keyedGitHub{faults: map[string][]int{}, lapsing: lapsing}
	mux := http.NewServeMux()
	g.Route(mux, parityInstallation, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	g.Route(mux, "GET /app/installations/{id}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	g.Route(mux, parityToken, func(w http.ResponseWriter, _ *http.Request) {
		g.mu.Lock()
		refused, expires := g.refusals > 0, time.Now().Add(apitest.PastTheRun)
		if refused {
			g.refusals--
		}
		if g.lapsing {
			expires = time.Now().Add(time.Minute)
		}
		g.mu.Unlock()
		if refused {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_keyed_77","expires_at":%q}`, expires.Format(time.RFC3339))
	})
	g.Route(mux, parityRepository, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(standInRepo(r)), standInRepo(r))
	})
	g.Route(mux, parityCommit, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	g.Route(mux, parityPulls, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	g.Route(mux, parityCompare, func(w http.ResponseWriter, r *http.Request) {
		base, head := compareSides(r)
		status := "diverged"
		if base == keyedOnMain && head == keyedMerge {
			status = "behind"
		}
		fmt.Fprintf(w, `{"status":%q}`, status)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		g.keep(standInRequest{route: route, key: route, query: r.URL.RawQuery, status: http.StatusNotFound})
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return g
}

func (g *keyedGitHub) Route(mux *http.ServeMux, pattern string, serve http.HandlerFunc) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		row, key := rowOf(pattern, r)
		answer := &statusKept{ResponseWriter: w}
		g.mu.Lock()
		faults := g.faults[key]
		if len(faults) > 0 {
			g.faults[key] = faults[1:]
		}
		g.mu.Unlock()
		if len(faults) > 0 {
			answer.WriteHeader(faults[0])
			fmt.Fprintf(answer, `{"message":%q}`, http.StatusText(faults[0]))
		} else {
			serve(answer, r)
		}
		g.keep(standInRequest{row: row, route: pattern, key: key, query: r.URL.RawQuery, status: answer.served()})
	})
}

func (g *keyedGitHub) keep(request standInRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.served = append(g.served, request)
}

func (g *keyedGitHub) Mark() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.served)
}

func (g *keyedGitHub) Since(mark int) []standInRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.served[mark:])
}

type statusKept struct {
	http.ResponseWriter
	status int
}

func (a *statusKept) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *statusKept) Write(body []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.ResponseWriter.Write(body)
}

func (a *statusKept) served() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

const (
	keyedHead       = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	keyedMergedHead = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	keyedMerge      = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	keyedLinkedHead = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	keyedUnheaded   = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	keyedBehind     = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	keyedOnMain     = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	keyedOffMain    = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
)

var keyedVerification = siblingChecks + "\n" + apitest.CiCheckBlock("c1", apitest.CiCheckKept) + "\n" +
	apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="go-vet"`) + "\n" +
	apitest.ParityDefaultBranchCheck + "\n" + parityAfterMergeCheck

type keyedFixture struct {
	identity *parityPair
	github   *keyedGitHub
	record   *apitest.CiRecordRig
	origin   keyedProcess
	issue    string
}

type keyedProcess struct {
	rig           *testserver.BrokerTokenRig
	calls         *coldRateCalls
	documentClock *clocktest.Fake
}

func newKeyedFixture(t *testing.T, lapsing bool) *keyedFixture {
	t.Helper()
	fixture := &keyedFixture{identity: newParityIdentity(t, apitest.FixtureAppPEM(t)), github: newKeyedGitHub(t, lapsing), record: apitest.NewCIRecordRig(t)}
	fixture.origin = fixture.Process(t, nil)
	handler, database := fixture.origin.rig.Handler, fixture.origin.rig.Database
	fixture.issue = testserver.IssueInRepository(t, handler, "KEYS", parityRepo, "Work whose results read GitHub").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+fixture.issue, "verification.md", keyedVerification)
	apitest.WriteHead(t, database, parityRepo, 41, keyedHead, "open", fixture.issue)
	apitest.WriteHeadOnBase(t, database, parityRepo, 51, keyedMergedHead, "merged", fixture.issue, "main")
	apitest.WriteHead(t, database, parityLinkedRepo, 7, keyedLinkedHead, "open", "")
	apitest.LinkPullRequests(t, handler, fixture.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
	apitest.WriteResultsDefaultBranch(t, database, parityRepo, "main")
	apitest.WriteResultsBranchMembership(t, database, parityRepo, "main", keyedMerge, nil, []string{keyedOnMain, keyedOffMain})
	for _, result := range []struct{ check, commit string }{
		{"k1", keyedBehind}, {"k1", keyedUnheaded}, {"k3", keyedUnheaded},
		{"d1", keyedOffMain}, {"d1", keyedOnMain}, {"m1", keyedOnMain}, {"k1", keyedHead},
	} {
		if response := testserver.RecordResult(t, handler, fixture.issue, apitest.ResultBody(result.check, "pass", result.commit, nil)); response.Code != http.StatusCreated {
			t.Fatalf("record %s's pass at %s: status=%d body=%s", result.check, result.commit, response.Code, response.Body.String())
		}
	}
	settleAndQuiesce(t, fixture.origin.rig, fixture.origin.documentClock)
	apitest.DeliverCIRuns(t, fixture.record, parityRepo, keyedHead, []map[string]any{apitest.CompletedRun(1, apitest.CiCheckRun, "success")})
	return fixture
}

func (f *keyedFixture) leaveComparisonsMissing(t *testing.T, two bool) {
	t.Helper()
	database := f.origin.rig.Database
	now := time.Now()
	merge := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	head := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: parityRepo, Number: 51, HeadSHA: keyedMergedHead, HeadRef: "legion/work", BaseRef: "main",
		State: "merged", IssueKey: &f.issue, AttributionSource: "title", AttributionComplete: true,
		Title: f.issue + ": the work", URL: "https://github.com/" + parityRepo + "/pull/51",
		EventAt: &now, CheckedAt: &now, MergeCommitSHA: keyedMerge, MergedAt: &merge,
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
		t.Fatalf("store the merge of pull request 51: %v", err)
	}
	apitest.WriteResultsDefaultBranch(t, database, parityRepo, "main")
	carried, absent := []string{keyedOnMain}, []string{keyedOffMain}
	if two {
		carried, absent = append(carried, keyedOffMain), nil
	}
	apitest.WriteResultsBranchMembership(t, database, parityRepo, "main", keyedOnMain, carried, absent)
	for _, commit := range carried {
		wantKeyedStoredHold(t, database, commit, delivery.HoldUnknown, false)
	}
}

func (f *keyedFixture) Process(t *testing.T, database *store.Store) keyedProcess {
	t.Helper()
	process := keyedProcess{documentClock: clocktest.New(time.Now()), calls: &coldRateCalls{}}
	rate := githubrate.NewCounter()
	rate.SetRecorder(process.calls.record)
	options := testserver.TestServerOptions{
		GithubTestOptions: apitest.GithubTestOptions{
			App: &auth.AppConfig{ClientID: "Iv1.test", PEM: f.identity.appKey}, GithubAPIBase: f.github.counter.URL(), GithubRate: rate,
		},
		DocumentClock: process.documentClock,
		Store:         database,
	}
	if database == nil {
		options.CiRecord = f.record
	}
	process.rig = testserver.NewBrokerTokenRigOn(t, options)
	(*api.ServerResultsClockForTest(process.rig.Served)) = f.identity.clock.Now
	process.rig.Broker.Says(parityWriterToken, f.identity.writing)
	process.rig.Broker.Says(parityReadOnlyToken, f.identity.narrowed)
	return process
}

func (f *keyedFixture) coldGrant(t *testing.T) {
	t.Helper()
	owner, repo, _ := strings.Cut(parityRepo, "/")
	if _, err := f.origin.rig.Deps.GitHub.RepositoryToken(t.Context(), owner, repo); err != nil {
		t.Fatalf("prime the installation lookup for %s: %v", parityRepo, err)
	}
	f.github.mu.Lock()
	f.github.refusals = 1
	f.github.mu.Unlock()
	if _, err := f.origin.rig.Deps.GitHub.RepositoryToken(t.Context(), "acme", "elsewhere"); err == nil {
		t.Fatal("GitHub minted the token for acme/elsewhere it was to refuse")
	}
}

func (p keyedProcess) Read(t *testing.T, f *keyedFixture, caller discoveryCaller, what string) (apitest.IssueResults, []standInRequest) {
	t.Helper()
	settleAndQuiesce(t, p.rig, p.documentClock)
	mark := f.github.Mark()
	received := len(f.github.counter.Requests())
	response := testwait.Receive(t, what, p.start(t, f, caller))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, p.rig.Served)
	requests := f.github.Since(mark)
	if sent := len(f.github.counter.Requests()) - received; sent != len(requests) {
		t.Fatalf("%s, by %s: the GitHub relay took %d requests, but the key recorder saw %d", what, caller.who, sent, len(requests))
	}
	for _, request := range requests {
		if request.row == "" {
			t.Errorf("%s, by %s: GitHub request has no dependency row: %+v", what, caller.who, request)
		}
		t.Logf("%s, by %s: %s", what, caller.who, request.key)
	}
	return apitest.DecodeBody[apitest.IssueResults](t, response), requests
}

func (p keyedProcess) start(t *testing.T, f *keyedFixture, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := f.identity.caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+f.issue+"/results", caller.token, nil)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response <- p.rig.Serve(request)
	}()
	return response
}
