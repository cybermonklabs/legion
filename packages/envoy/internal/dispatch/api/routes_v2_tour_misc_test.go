package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// goingRequest asks a question as alice and answers its run's id once the run has stored its
// ending: the tour's server configures no model, so the run stores its error frame at once, and a
// stream of it reads that frame and closes.
func (tour *routeTour) goingRequest(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/going/requests",
		map[string]any{"words": "Where does the tour end?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask a question: %d %s", created.Code, created.Body.String())
	}
	awaitBackgroundWrites(t, tour.served)
	return decodeBody[goingRequest](t, created).ID
}

// The tour wraps its header identity. Use its actual personal token for the run grant.
func (tour *routeTour) goingRun(t *testing.T) string {
	t.Helper()
	created := tour.send(t, tour.requireMounted(t, http.MethodPost, "/going-runs"), tourRequest{
		Body: map[string]string{"words": "Where does the tour end?"},
		As:   tourBearer(tour.personToken),
	}, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("create tour run: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[struct{ ID string }](t, created).ID
}

// sessionGroup makes a Delivery session group of one session of its own, answering its id.
func (tour *routeTour) sessionGroup(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "tour group " + uuid.NewString(), "sessions": []string{"session-tour-" + uuid.NewString()},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a session group: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[delivery.SessionGroup](t, created).ID
}

// searchRecord is alice's search of a toured issue through GET /api/v2/search-results once its
// record is stored: the record's id, which the answer carried as search_id, and the first hit the
// search answered, the hit at rank 1.
func (tour *routeTour) searchRecord(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	tour.issue(t)
	response := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/search-results?q=toured+issue", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search the toured issues: %d %s", response.Code, response.Body.String())
	}
	answer := decodeBody[searchResultsV2](t, response)
	if answer.SearchID == "" || len(answer.Items) == 0 {
		t.Fatalf("the search of the toured issues answered search_id %q and %d hits, want an id and a hit", answer.SearchID, len(answer.Items))
	}
	awaitBackgroundWrites(t, tour.served)
	return answer.SearchID, answer.Items[0]
}

// tourDeployRun is the deploy-repository run deployRun records.
const tourDeployRun = 7

// tourDeployCommit is the build every deploy of the tour names.
const tourDeployCommit = "0123456789abcdef0123456789abcdef01234567"

// deployRun configures the deployment's delivery settings and records one run of its deploy
// repository with a job, answering the run's id.
func (tour *routeTour) deployRun(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, tour.database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "tour"}); err != nil {
		t.Fatalf("configure delivery: %v", err)
	}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertRun(ctx, tour.database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: tourDeployRun, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "abc",
		HeadCommitAt: start, StartedAt: start, URL: "https://github.com/acme/widgets/actions/runs/7",
		HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("record a deploy run: %v", err)
	}
	if err := delivery.UpsertRunJobs(ctx, tour.database.Pool, "acme/widgets", tourDeployRun, nil, []delivery.DeliveryRunJob{{
		Repo: "acme/widgets", RunID: tourDeployRun, Name: "release", StartedAt: new(start),
		CompletedAt: new(start.Add(time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess),
	}}, true); err != nil {
		t.Fatalf("record the run's job: %v", err)
	}
	return "7"
}

// searchedIssues is the keys of the issues a search answered, sorted.
func searchedIssues(results []displaymodel.SearchResult) []string {
	var keys []string
	for _, result := range results {
		if result.Kind == "issue" {
			keys = append(keys, result.ID)
		}
	}
	slices.Sort(keys)
	return keys
}

// GET /api/v2/search-results narrows every leg to each project project= names, repeated, and to
// the items written within [from, to): a search of two projects of three answers the issues of
// those two, echoing both; one of a window that ends before the issues were written answers none;
// and one project alone answers that project's issue, as /api/v1's one-project search does.
func TestTheV2SearchNarrowsToTheProjectsAndTheWindowItNames(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	var keys []string
	for _, project := range []string{"SEVA", "SEVB", "SEVC"} {
		keys = append(keys, createInteractionIssue(t, handler, project, "Zebraquill "+project, "Body text.").Key)
	}
	search := func(query url.Values) searchResultsV2 {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("search %v: %d %s", query, response.Code, response.Body.String())
		}
		return decodeBody[searchResultsV2](t, response)
	}
	two := search(url.Values{"q": {"zebraquill"}, "project": {"SEVA", "SEVB"}})
	if got := searchedIssues(two.Items); !slices.Equal(got, keys[:2]) || !slices.Equal(two.Filters.Project, []string{"SEVA", "SEVB"}) {
		t.Fatalf("a search of SEVA and SEVB answered %v, filters %+v; want %v", got, two.Filters, keys[:2])
	}
	earlier := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	before := search(url.Values{"q": {"zebraquill"}, "to": {earlier}})
	if before.Total != 0 || len(before.Items) != 0 || before.Filters.To == "" {
		t.Fatalf("a search of a window ending an hour ago answered %d of %d, filters %+v; want none", len(before.Items), before.Total, before.Filters)
	}
	within := search(url.Values{"q": {"zebraquill"}, "from": {earlier}, "to": {time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}})
	if got := searchedIssues(within.Items); !slices.Equal(got, keys) {
		t.Fatalf("a search of the window the issues were written in answered %v, want %v", got, keys)
	}
	one := search(url.Values{"q": {"zebraquill"}, "project": {"SEVC"}})
	if got := searchedIssues(one.Items); !slices.Equal(got, keys[2:]) || !slices.Equal(one.Filters.Project, []string{"SEVC"}) {
		t.Fatalf("a search of SEVC answered %v, filters %+v; want %v", got, one.Filters, keys[2:])
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?q=zebraquill&from="+url.QueryEscape(earlier)+
		"&to="+url.QueryEscape(earlier), nil, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Fatalf("a from not before to answered %d %s, want 400 INVALID_QUERY", response.Code, response.Body.String())
	}
}

// The meaning statements of a search of several projects keep the items of those projects
// and no other: each meaning leg, on the candidate row's own column and on the owner each arm
// joins, answers the issues of the two projects named out of three whose vectors all stand near
// the query.
func TestTheSeveralProjectMeaningStatementsKeepTheProjectsNamed(t *testing.T) {
	t.Parallel()
	const spec = "Body text."
	titles := map[string]string{"MSVA": "Astrolabe calibration", "MSVB": "Sextant calibration", "MSVC": "Quadrant calibration"}
	vectors := map[string][]float32{}
	axis := 2
	for _, title := range titles {
		vectors[issueEmbeddingText(title, spec)] = angledVector(0.9, axis)
		axis++
	}
	embedder := &fakeEmbedder{vectors: vectors}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	keys := map[string]string{}
	for project, title := range titles {
		keys[project] = createInteractionIssue(t, handler, project, title, spec).Key
	}
	processAllPending(t, database, embedder)
	want := []string{keys["MSVA"], keys["MSVB"]}
	slices.Sort(want)
	parameters := searchParameters{text: "unmatched words", projects: []string{"MSVA", "MSVB"}, limit: searchDefaultLimit, viewer: everyProjectViewer}
	present := searchKinds(0).statements()
	for name, statement := range map[string]string{"column": present.meaningSeveral, "joined": present.meaningSeveralJoined} {
		rows, err := database.Pool.Query(context.Background(), statement,
			presentMeaningArguments(t, context.Background(), database, parameters, queryVector(), embedder.Identity())...)
		if err != nil {
			t.Fatalf("%s: run the statement: %v", name, err)
		}
		found, err := scanSearchRows(rows, parameters.text, parameters.limit, 0, false)
		rows.Close()
		if err != nil {
			t.Fatalf("%s: read the rows: %v", name, err)
		}
		if got := searchedIssues(found.Results); !slices.Equal(got, want) {
			t.Errorf("the %s statement over MSVA and MSVB answered %v, want %v", name, got, want)
		}
	}
}

// GET /api/v2/ci-reconcile-passes answers the passes that started within [from, to), and reads a
// pass with no end as running only while it is the newest pass of all, inside the window or not:
// an open pass a newer one has overtaken reads ended_without_completing in a window that ends
// before the newer began, though its process is live and the lease is held. With neither bound it
// reads the last 24 hours, as /api/v1 does. The server's live window is pastTheRun, as in
// TestCIReconcilePassesShowsARunningPass, so the newest pass still reads running however long a
// loaded machine takes between the heartbeat and the read.
func TestTheV2CIReconcilePassesReadTheirWindowAndTheTablesNewestPass(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{processLiveWindow: pastTheRun})
	instance := seedServerProcess(t, database, 0)
	overtaken := openCIPass(t, database, instance, 26*time.Hour)
	newest := openCIPass(t, database, instance, time.Minute)
	holdCIReconcileLease(t, database)
	read := func(target string) page[ciPassView] {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		return decodeBody[page[ciPassView]](t, response)
	}
	from := url.QueryEscape(time.Now().Add(-27 * time.Hour).UTC().Format(time.RFC3339))
	to := url.QueryEscape(time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339))
	earlier := read("/api/v2/ci-reconcile-passes?from=" + from + "&to=" + to)
	if earlier.Total != 1 || len(earlier.Items) != 1 || earlier.Items[0].ID != overtaken ||
		earlier.Items[0].State != string(cireconcile.PassStateAbandoned) {
		t.Fatalf("the window 27 to 25 hours ago answered %+v, want pass %d alone, %s", earlier, overtaken, cireconcile.PassStateAbandoned)
	}
	recent := read("/api/v2/ci-reconcile-passes")
	if recent.Total != 1 || len(recent.Items) != 1 || recent.Items[0].ID != newest ||
		recent.Items[0].State != string(cireconcile.PassStateRunning) {
		t.Fatalf("the last 24 hours answered %+v, want pass %d alone, %s", recent, newest, cireconcile.PassStateRunning)
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/ci-reconcile-passes?from="+to+"&to="+from, nil, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Fatalf("a from after to answered %d %s, want 400 INVALID_QUERY", response.Code, response.Body.String())
	}
}
