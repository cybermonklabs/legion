//go:build testhooks

package checks_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	resultsRoute = "GET /api/v1/issues/{key}/results"
	checksRoute  = "GET /api/v2/issues/{key}/checks"
)

type requestPoolResults struct {
	*testserver.PrivateProjectRig
	github        *apitest.CommitPullsFake
	roles         atomic.Pointer[storetest.RequestRoles]
	issue, hidden string
}

func newRequestPoolResults(t *testing.T, open func(testing.TB, *store.Store) *store.Store) *requestPoolResults {
	t.Helper()
	standIn := testserver.NewReadThroughStandIn(t, parityRepo)
	rig := &requestPoolResults{github: standIn.Fake}
	rig.roles.Store(&storetest.RequestRoles{})
	rig.PrivateProjectRig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.Pem}, GithubAPIBase: standIn.Upstream,
		Register: testserver.BesideRequests(t, rig.roles.Load, open, api.RegisterForTest),
	})
	storetest.CloseTables(t, rig.Database, "branch_commits", "commit_holds", "commit_pull_reads", "merge_bot_pull_request_claims",
		"pull_request_former_heads", "pull_request_heads", "pull_request_link_reads")
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		testserver.SetDefaultRepository(t, rig.Handler, project, parityRepo)
	}
	rig.issue = rig.Issue(t, apitest.BrokerTestProject, "An issue with checks", nil)
	rig.hidden = rig.Issue(t, apitest.PrivateTestProject, "A hidden part of it", map[string]any{"parent": rig.issue})
	rig.github.Answers(func(_, sha string) string {
		if sha == apitest.StrayCommit {
			return parityOpenPull(62, sha, rig.hidden)
		}
		return parityOpenPull(61, apitest.HeadCommit, rig.issue)
	})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.issue, "verification.md", siblingChecks)
	for _, result := range []struct{ issue, check, commit string }{
		{rig.issue, "k1", behindHeadCommit}, {rig.hidden, "k1", apitest.StrayCommit}, {rig.issue, "k3", apitest.HeadCommit},
	} {
		body := apitest.ResultBody(result.check, "pass", result.commit, nil)
		delete(body, "role")
		apitest.RequireTaken(t, "record a result on "+result.issue, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+result.issue+"/results", body), http.StatusCreated)
	}
	rig.MakePrivate(t)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	return rig
}

func (rig *requestPoolResults) handlers(t *testing.T, onRequestPool bool, names ...string) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(names, name) {
			continue
		}
		route.OnRequestPool = onRequestPool
		handler := api.ServerRouteHandlerForTest(rig.Served, route)
		mux.HandleFunc(name, func(w http.ResponseWriter, r *http.Request) {
			handler(w, r.WithContext(rig.roles.Load().Watch(r.Context(), name)))
		})
	}
	return mux
}

type requestPoolResultsRead struct {
	Body   string
	Asked  []string
	Stored []string
}

func (rig *requestPoolResults) read(t *testing.T, handler http.Handler, path, person string) requestPoolResultsRead {
	t.Helper()
	testserver.ForgetCommitPullReads(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "forget the stored pull requests", `delete from pull_request_heads`)
	sent := rig.github.Sent()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, person)
	apitest.RequireTaken(t, path+" as "+person, response, http.StatusOK)
	read := requestPoolResultsRead{Body: response.Body.String(), Asked: rig.github.SentSince(sent), Stored: slices.Sorted(maps.Keys(parityRows(t, rig.Database)))}
	slices.Sort(read.Asked)
	var answered int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from commit_pull_reads`).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	read.Stored = append(read.Stored, fmt.Sprintf("%d answered commits", answered))
	return read
}

// TestTheChecksOfAnIssueAreTheSameOnTheRequestPool reads the checks of an issue, whose results are at commits of its own pull
// request and of a hidden issue's, with nothing of GitHub's stored yet. Each caller gets the body that the same route gives on
// the system pool, after as many requests to GitHub, and the same rows are stored. The hidden issue and its commit are in the
// body of a caller alone who may see that issue.
func TestTheChecksOfAnIssueAreTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const outsider, limited = "erin@example.com", "dave@example.com"
	rig := newRequestPoolResults(t, storetest.RequestAsReleased)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	standingResultsClock(rig.Served)
	onSystem, onRequests := rig.handlers(t, false, resultsRoute, checksRoute), rig.handlers(t, true, resultsRoute, checksRoute)
	rig.read(t, onSystem, "/api/v1/issues/"+rig.issue+"/results", apitest.BrokerTestPerson)
	readers := []struct {
		name, person  string
		sees, limited bool
	}{
		{"a member", apitest.BrokerTestPerson, true, false},
		{"a full member who isn't on the list", outsider, false, false},
		{"a limited member", limited, false, true},
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &rig.roles, limit, func(state testserver.RowSecurityState) {
		for _, name := range []string{resultsRoute, checksRoute} {
			_, pattern, _ := strings.Cut(name, " ")
			path := strings.ReplaceAll(pattern, "{key}", rig.issue)
			for _, reader := range readers {
				if reader.limited && !state.Policies {
					continue
				}
				who := fmt.Sprintf("while %s, %s as %s", state.Name, path, reader.name)
				want := rig.read(t, onSystem, path, reader.person)
				var got requestPoolResultsRead
				state.RequireRole(t, name, func() { got = rig.read(t, onRequests, path, reader.person) })
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s, gives on the request pool\n%+v\nwant\n%+v", who, got, want)
				}
				if len(want.Asked) == 0 || !strings.Contains(strings.Join(want.Stored, "\n"), "issue "+rig.issue) {
					t.Errorf("%s, asked GitHub %v and stored %v, so the test proves nothing about the reads and writes of pull requests", who, want.Asked, want.Stored)
				}
				for _, secret := range []string{rig.hidden, apitest.StrayCommit} {
					if named := strings.Contains(got.Body, secret); named != reader.sees {
						t.Errorf("%s, names %s: %v, want %v, in %s", who, secret, named, reader.sees, got.Body)
					}
				}
			}
		}
	})
}

// TestAnotherRequestIsAnsweredWhileAResultsReadWaitsForGitHub gives the request pool one connection, and GitHub answers the
// results read only after another issue's checks were read on that connection.
func TestAnotherRequestIsAnsweredWhileAResultsReadWaitsForGitHub(t *testing.T) {
	t.Parallel()
	rig := newRequestPoolResults(t, func(t testing.TB, database *store.Store) *store.Store {
		storetest.AskAsStepTwo(t, database)
		storetest.TurnRowSecurityOn(t, database)
		pool, err := store.OpenRequestPool(t.Context(), database.Pool, 1)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, pool.Close)
		return database.RequestStore(pool)
	})
	other := rig.Issue(t, apitest.BrokerTestProject, "An issue beside it", nil)
	testserver.ForgetCommitPullReads(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "forget the stored pull requests", `delete from pull_request_heads`)
	held, arrived, free := heldFetches(t)
	rig.github.Answers(func(_, sha string) string {
		held()
		return parityOpenPull(61, apitest.HeadCommit, rig.issue)
	})
	onRequests := rig.handlers(t, true, resultsRoute)
	send := func(issue string) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, apitest.BrokerTestPerson)
		go func() {
			response := httptest.NewRecorder()
			onRequests.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	waiting := send(rig.issue)
	for range 3 {
		testwait.Receive(t, "the results read to ask GitHub for its three commits", arrived)
	}
	apitest.RequireTaken(t, "the other issue's results while GitHub has not answered", testwait.Receive(t, "the other issue's results while GitHub has not answered", send(other)), http.StatusOK)
	select {
	case early := <-waiting:
		t.Fatalf("the results read ended before GitHub answered: %d %s", early.Code, early.Body)
	default:
	}
	free()
	apitest.RequireTaken(t, "the results read after GitHub answered", testwait.Receive(t, "the results read after GitHub answered", waiting), http.StatusOK)
}

// TestTheFormerHeadsOfAPullRequestAreTheSameOnTheRequestPool reads the commits whose CI states an issue shows, for a caller who
// doesn't see every project. One of the issue's two pull requests is in a hidden project's repository.
func TestTheFormerHeadsOfAPullRequestAreTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const hiddenRepo = "acme/private-tools"
	rig := newRequestPoolResults(t, storetest.Request)
	apitest.SeedExec(t, rig.Database, "give a hidden project a repository", `insert into repo_projects (repo, project, is_default, created_by)
		values ($1, $2, false, '{"kind":"user","id":"alice"}')`, hiddenRepo, apitest.PrivateTestProject)
	var heads []delivery.AttributedHead
	for _, repo := range []string{parityRepo, hiddenRepo} {
		apitest.WriteHeadOf(t, rig.Database, repo, 71, rig.issue, apitest.PrEventOf("opened", behindHeadCommit, 0))
		apitest.WriteHeadOf(t, rig.Database, repo, 71, rig.issue, apitest.PushOf(behindHeadCommit, apitest.HeadCommit, 1))
		heads = append(heads, delivery.AttributedHead{Repo: repo, Number: 71, HeadSHA: apitest.HeadCommit, Open: true})
	}
	want, err := checkkit.CheckStateSubjects(t.Context(), rig.Database.Pool, heads)
	if err != nil || len(want) != 4 {
		t.Fatalf("the system pool answers %+v (%v), want two heads and a former head of each", want, err)
	}
	outsider := store.WithViewer(t.Context(), store.Viewer{Person: "erin@example.com", Sees: []string{apitest.BrokerTestProject}, Open: true})
	if got, err := checkkit.CheckStateSubjects(outsider, rig.Served.Deps.Requests.Pool, heads); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the request pool answers %+v (%v), want %+v", got, err, want)
	}
}
