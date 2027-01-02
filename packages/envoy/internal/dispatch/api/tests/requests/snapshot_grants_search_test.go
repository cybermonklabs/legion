//go:build testhooks

package requests_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	snapshotSearchWord   = "Snapshotwort"
	snapshotSearchSecret = "Quillfeather"
)

type stagesReaders struct {
	*apitest.BetweenTheStagesReads
	mu   sync.Mutex
	kept []model.Viewer
}

func (s *stagesReaders) arm() {
	s.mu.Lock()
	s.kept = nil
	s.mu.Unlock()
	s.Armed.Store(true)
}

func (s *stagesReaders) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	if kept := access.KeptReaders(ctx); len(kept) > len(s.kept) {
		s.kept = kept
	}
	s.mu.Unlock()
	return s.BetweenTheStagesReads.TraceQueryStart(ctx, conn, data)
}

func (s *stagesReaders) see(project string) (sees []bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, reader := range s.kept {
		sees = append(sees, slices.Contains(reader.Sees, project))
	}
	return sees
}

func newSnapshotSearchRig(t *testing.T, hook *apitest.AfterTheViewerRead, meaning bool) (rig *testserver.PrivateProjectRig, seen, taken string) {
	t.Helper()
	options := testserver.TestServerOptions{Tracer: hook}
	if meaning {
		options.Embedder = &apitest.FakeEmbedder{}
	}
	rig = testserver.NewPrivateProjectRig(t, options)
	apitest.SeedSnapshotReader(t, rig.Database)
	seen = rig.Issue(t, apitest.BrokerTestProject, snapshotSearchWord+" orrery the reader keeps", nil)
	taken = rig.Issue(t, apitest.PrivateTestProject, snapshotSearchWord+" orrery "+snapshotSearchSecret, nil)
	hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
	testserver.AwaitQuietDatabase(t, rig.Database, false)
	return rig, seen, taken
}

// A search holds the rows it reads to the grants of the transaction it reads them in
// (snapshotViewerOf in runKeywordSearch and runMeaningSearch): the reader loses PRIV between the
// sight gate's read of what it sees and the search's transaction, and PRIV's issue, filed and
// indexed while PRIV was public, is not in the answer, while BRK's, which the reader still sees,
// is, so the search ran its statements. The owner's same search answers PRIV's issue, the control
// that it is a row the search would show, and reads what its caller sees twice: the gate's read
// and its transaction's. Each version's search runs by keywords on a server with no embedder and by
// meaning on one with an embedder, so both transactions beginSearchScan opens for a search are read.
func TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	query := "?" + url.Values{"q": {snapshotSearchWord}}.Encode()
	for _, search := range []struct {
		name    string
		path    string
		meaning bool
	}{
		{"v1 search by keywords", "/api/v1/search", false},
		{"v1 search results by meaning", "/api/v1/search/results", true},
		{"v2 search results by keywords", "/api/v2/search-results", false},
		{"v2 search results by meaning", "/api/v2/search-results", true},
		{"the one search by keywords", "/api/v2/search", false},
		{"the one search by meaning", "/api/v2/search", true},
	} {
		t.Run(search.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig, seen, taken := newSnapshotSearchRig(t, hook, search.meaning)
			path := search.path + query
			hook.Armed.Store(true)
			response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			if !hook.Ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, apitest.SnapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), seen) {
				t.Fatalf("%s as %s: %d %s, want 200 with %s, the issue of %s the reader still sees",
					path, apitest.SnapshotReader, response.Code, response.Body.String(), seen, apitest.BrokerTestProject)
			}
			for _, secret := range []string{taken, snapshotSearchSecret, apitest.PrivateTestProject} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the search's transaction, names %q: %s",
						path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Body.String())
				}
			}
			owner := rig.AsPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s in the answer",
					path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body.String(), taken)
			}
			testserver.AwaitQuietDatabase(t, rig.Database, false)
			requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
				return rig.AsPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}

// A search that names only projects its reader may not see answers as one of a project that does not
// exist, on the read of what the reader sees at the request's start, and runs no step. Where the
// project is given to the reader after that read, the answer still holds nothing, and the next one
// holds all: the issue that its words find and the one that only its meaning finds. Where it is taken
// after that read, the search runs, and its own snapshot holds both back.
func TestASearchOfAProjectItsReaderMayNotSeeRunsNoStep(t *testing.T) {
	t.Parallel()
	const byMeaning, missing, inTitle = "A lantern for the harbour", "MISSING", "orrery"
	for _, search := range []struct {
		name, path string
		beside     []string
		past       bool
	}{
		{"v1 search", "/api/v1/search", nil, false},
		{"v1 search results", "/api/v1/search/results", nil, false},
		{"v2 search results", "/api/v2/search-results", nil, false},
		{"v2 search results, beside a project of no name it knows", "/api/v2/search-results", []string{"NONESUCH"}, false},
		{"v1 search at a past time", "/api/v1/search", nil, true},
		{"the one search", "/api/v2/search", nil, false},
		{"the one search, beside a project of no name it knows", "/api/v2/search", []string{"NONESUCH"}, false},
		{"the one search at a past time", "/api/v2/search", nil, true},
	} {
		t.Run(search.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
				snapshotSearchWord: apitest.QueryVector(), byMeaning: apitest.AngledVector(0.9, 2),
			}}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
				Tracer: hook, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
			})
			apitest.SeedSnapshotReader(t, rig.Database)
			wordsFind := rig.Issue(t, apitest.PrivateTestProject, snapshotSearchWord+" "+inTitle, nil)
			meaningFinds := rig.Issue(t, apitest.PrivateTestProject, byMeaning, nil)
			rig.MakePrivate(t)
			apitest.ProcessAllPending(t, rig.Database, embedder)
			testserver.AwaitQuietDatabase(t, rig.Database, false)
			at := func(path string) string { return path }
			if search.past {
				cut := apitest.DatabaseCut(t, rig.Database)
				apitest.FillTextVersionsPast(t, rig.Database, cut)
				at = func(path string) string { return testserver.WithAsOf(t, path, cut) }
			}
			ask := func(words, project string, kinds ...string) (answer string, steps []string) {
				t.Helper()
				path := at(search.path + "?" + url.Values{"q": {words}, "project": append([]string{project}, search.beside...), "kind": kinds}.Encode())
				response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", path, apitest.SnapshotReader, response.Code, response.Body.String())
				}
				fields := apitest.DecodeBody[map[string]any](t, response)
				for _, own := range []string{"took_ms", "search_id", "filters"} {
					delete(fields, own)
				}
				rest, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				testserver.AwaitBackgroundWrites(t, rig.Served)
				records := testserver.SearchRecordsWhere(t, rig.Database, "words = $1", words)
				for _, step := range records[len(records)-1].Steps {
					steps = append(steps, step.Name)
				}
				return string(rest), steps
			}
			during := func(act func()) (answer string, steps []string) {
				t.Helper()
				hook.Act = act
				hook.Ran.Store(false)
				hook.Armed.Store(true)
				answer, steps = ask(snapshotSearchWord, apitest.PrivateTestProject)
				if !hook.Ran.Load() {
					t.Fatal("the search read nothing of what its reader sees, so nothing changed after that read")
				}
				return answer, steps
			}

			none, steps := ask(snapshotSearchWord, missing)
			if len(steps) != 0 {
				t.Errorf("a search of a project that does not exist runs %q, want no step", steps)
			}
			if answer, steps := ask(snapshotSearchWord, apitest.PrivateTestProject); answer != none || len(steps) != 0 {
				t.Errorf("a search of a project its reader may not see runs %q and answers\n%s\nwant no step and the answer for a project that does not exist\n%s", steps, answer, none)
			}
			if answer, steps := ask(wordsFind, apitest.PrivateTestProject, "issue"); strings.Contains(answer, inTitle) || len(steps) != 0 {
				t.Errorf("a search of a project its reader may not see for the key of its issue runs %q and answers\n%s\nwant no step and nothing found", steps, answer)
			}
			answer, steps := during(func() {
				apitest.AccessWrite(t, rig.Database, "give the project to every member", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
						model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
					return err
				})
			})
			if answer != none || len(steps) != 0 {
				t.Errorf("a search whose reader is given the project after its first read runs %q and answers\n%s\nwant no step and\n%s", steps, answer, none)
			}
			if answer, steps = ask(snapshotSearchWord, apitest.PrivateTestProject); !strings.Contains(answer, wordsFind) || !strings.Contains(answer, meaningFinds) ||
				strings.Contains(answer, `"degraded"`) || !slices.Contains(steps, searchkit.SearchStepEmbedForTest) {
				t.Errorf("the next search runs %q and answers %s, want %s, which its words find, and %s, which its meaning finds, and no mark", steps, answer, wordsFind, meaningFinds)
			}
			if answer, steps := ask(wordsFind, apitest.PrivateTestProject, "issue"); !strings.Contains(answer, inTitle) || len(steps) == 0 {
				t.Errorf("the search for the key of that issue runs %q and answers %s once the project is open, want %s found", steps, answer, wordsFind)
			}
			answer, steps = during(func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) })
			if strings.Contains(answer, wordsFind) || strings.Contains(answer, meaningFinds) || !slices.Contains(steps, searchkit.SearchStepStatementForTest) {
				t.Errorf("a search whose reader loses the project after its first read runs %q and answers %s, want it to run and to hold neither %s nor %s", steps, answer, wordsFind, meaningFinds)
			}
		})
	}
}

// A related check holds the rows it offers to the grants of the transaction each of its stages
// reads them in (snapshotViewerOf in relatedKeywordSearch and relatedMeaningSearch): the reader
// loses PRIV between the sight gate's read of what it sees and the check's transactions, and the
// check of PRIV, which the gate and the route admitted on that earlier read, is made and offers
// nothing of PRIV, not the issue filed there while it was public. The owner's same check offers
// that issue, the control that it is one the check would offer. The /api/v1 check runs by keywords
// on a server with no embedder, where its keyword stage alone answers, and reads what its caller
// sees twice, the gate's read and that stage's transaction's; the /api/v2 check runs on a server
// with an embedder, where its meaning stage, in a transaction beginSearchScan opens, answers
// beside its keyword stage, and both are held. The keyword stage picks the text's words under its
// own read too (pickRelatedTerms), so PRIV's issue lends the reader's check no word, where the
// owner's check searches for the words that issue holds.
func TestARelatedCheckHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const title, text = snapshotSearchWord + " orrery", snapshotSearchWord + " orrery drift"
	related := "/projects/" + apitest.PrivateTestProject
	for _, check := range []struct {
		name    string
		method  string
		path    string
		body    any
		meaning bool
	}{
		{"v1 related by keywords", http.MethodPost,
			"/api/v1" + related + "/related", map[string]any{"title": title, "text": text}, false},
		{"v2 related searches by meaning", http.MethodPost,
			"/api/v2" + related + "/related-searches", map[string]any{"title": title, "text": text}, true},
	} {
		t.Run(check.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig, _, taken := newSnapshotSearchRig(t, hook, check.meaning)
			hook.Armed.Store(true)
			response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, check.method, check.path, check.body, "", ""), apitest.SnapshotReader))
			if !hook.Ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					check.path, apitest.SnapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s, want 200", check.path, apitest.SnapshotReader, response.Code, response.Body.String())
			}
			made := apitest.DecodeBody[displaymodel.Suggestions](t, response)
			if made.Outcome != searchkit.RelatedNone {
				t.Errorf("%s as %s answered outcome %q, want %q, a check made that offers nothing: %s",
					check.path, apitest.SnapshotReader, made.Outcome, searchkit.RelatedNone, response.Body.String())
			}
			if made.SearchQuery != "" {
				t.Errorf("%s as %s searched for %q, want no word: the words are counted over the rows of %s, which the reader lost before the check's transactions",
					check.path, apitest.SnapshotReader, made.SearchQuery, apitest.PrivateTestProject)
			}
			for _, secret := range []string{taken, snapshotSearchSecret} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the check's transactions, names %q: %s",
						check.path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Body.String())
				}
			}
			owner := rig.AsPerson(t, check.method, check.path, check.body)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s offered",
					check.path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body.String(), taken)
			}
			if picked := apitest.DecodeBody[displaymodel.Suggestions](t, owner).SearchQuery; !strings.Contains(picked, snapshotSearchWord) {
				t.Fatalf("control: %s as %s searched for %q, want %s, a word the issue of %s lends the pick",
					check.path, apitest.BrokerTestPerson, picked, snapshotSearchWord, apitest.PrivateTestProject)
			}
			if check.meaning {
				return
			}
			testserver.AwaitQuietDatabase(t, rig.Database, false)
			requireTwoViewerReads(t, rig.Served, hook, check.path+" as "+apitest.BrokerTestPerson, func() int {
				return rig.AsPerson(t, check.method, check.path, check.body).Code
			})
		})
	}
}

// A related check whose meaning stage answers holds what it offers to the grants that stage reads
// in its own transaction (relatedMeaningSearch), though the stage ranks the rows the keyword
// stage matched under the keyword stage's grants, and offers the answered questions the
// cross-project leg read under grants of its own: the reader loses PRIV between the keyword
// stage's read of what it sees and the meaning stage's (betweenTheStagesReads), and the check,
// searched by meaning and keywords, names nothing of PRIV. Each case runs on a held clock
// (clocktest.Held), so no bound of the check ends and the meaning stage's answer is the check's.
// The owner's same check offers what the reader's left out, the control that it is one the check
// would offer.
//
// In the first case PRIV is the check's own project, and the reader loses it once the keyword
// stage's match has found PRIV's issue: the meaning stage keeps none of the match. In the second
// the check is of BRK, which the reader keeps, PRIV is a project only the cross-project leg
// reaches, and the reader loses it once the leg has read its grants: the check offers none of the
// answered questions the leg read of PRIV.
func TestARelatedChecksMeaningStageHoldsWhatItOffersToItsOwnGrants(t *testing.T) {
	t.Parallel()
	t.Run("the check's own project", func(t *testing.T) {
		t.Parallel()
		hook := &stagesReaders{BetweenTheStagesReads: &apitest.BetweenTheStagesReads{Acted: make(chan struct{})}}
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Embedder: &apitest.FakeEmbedder{}, Clock: clocktest.Held()})
		apitest.SeedSnapshotReader(t, rig.Database)
		taken := rig.Issue(t, apitest.PrivateTestProject, snapshotSearchWord+" orrery "+snapshotSearchSecret, nil)
		var takeErr error
		hook.Act = func() { takeErr = apitest.TakeProject(rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
		testserver.AwaitQuietDatabase(t, rig.Database, false)
		path := "/api/v2/projects/" + apitest.PrivateTestProject + "/related-searches"
		body := map[string]any{"title": snapshotSearchWord + " orrery", "text": snapshotSearchWord + " orrery drift"}

		hook.arm()
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), apitest.SnapshotReader))
		hook.RequireActed(t, path+" as "+apitest.SnapshotReader, &takeErr)
		if sees := hook.see(apitest.PrivateTestProject); !slices.Equal(sees, []bool{true, false}) {
			t.Errorf("%s as %s kept readers of whom %v see %s, want the keyword stage's and then the meaning stage's", path, apitest.SnapshotReader, sees, apitest.PrivateTestProject)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s, want 200", path, apitest.SnapshotReader, response.Code, response.Body.String())
		}
		if made := apitest.DecodeBody[displaymodel.Suggestions](t, response); made.Search != searchkit.RelatedMeaningAndKeywords || made.Outcome != searchkit.RelatedNone {
			t.Errorf("%s as %s answered search %q, outcome %q, want %q and %q, the meaning stage's answer offering nothing: %s",
				path, apitest.SnapshotReader, made.Search, made.Outcome, searchkit.RelatedMeaningAndKeywords, searchkit.RelatedNone, response.Body.String())
		}
		for _, secret := range []string{taken, snapshotSearchSecret} {
			if strings.Contains(response.Body.String(), secret) {
				t.Errorf("%s as %s, who lost %s after the keyword stage's match, names %q: %s",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Body.String())
			}
		}

		owner := rig.AsPerson(t, http.MethodPost, path, body)
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
			t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s offered",
				path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body.String(), taken)
		}
	})
	t.Run("a project only the cross-project leg reaches", func(t *testing.T) {
		t.Parallel()
		embedder := apitest.NewCrossProjectEmbedder()
		for _, text := range apitest.CrossProjectQueryTexts() {
			embedder.Vectors[text] = apitest.QueryVector()
		}
		hook := &apitest.BetweenTheStagesReads{Leg: true, Acted: make(chan struct{})}
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Embedder: embedder, Clock: clocktest.Held()})
		apitest.SeedSnapshotReader(t, rig.Database)
		rig.Issue(t, apitest.BrokerTestProject, "Backlog shedding drill", nil)
		owner := apitest.CreateSearchIssue(t, rig.Handler, apitest.PrivateTestProject, "Backlog runbook", "What to do when the backlog grows.")
		offered := testserver.SeedAnsweredQuestion(t, rig.Handler, rig.Database, embedder, owner,
			"When the backlog grows, which store do we empty first?",
			"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
		apitest.ProcessAllPending(t, rig.Database, embedder)
		var takeErr error
		hook.Act = func() { takeErr = apitest.TakeProject(rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
		testserver.AwaitQuietDatabase(t, rig.Database, false)
		path := "/api/v1/projects/" + apitest.BrokerTestProject + "/related"
		body := map[string]any{"title": apitest.CrossProjectQuestion}

		hook.Armed.Store(true)
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), apitest.SnapshotReader))
		hook.RequireActed(t, path+" as "+apitest.SnapshotReader, &takeErr)
		got := apitest.CrossRouteSuggestions(t, path+" as "+apitest.SnapshotReader, response)
		if got.Search != searchkit.RelatedMeaningAndKeywords {
			t.Fatalf("%s as %s answered search %q, want %q: only the meaning stage's answer offers other projects' questions",
				path, apitest.SnapshotReader, got.Search, searchkit.RelatedMeaningAndKeywords)
		}
		if len(got.OtherProjects) != 0 {
			t.Errorf("%s as %s, who lost %s after the cross-project leg read its grants, was offered %+v, want nothing",
				path, apitest.SnapshotReader, apitest.PrivateTestProject, got.OtherProjects)
		}
		for _, secret := range []string{offered, owner} {
			if strings.Contains(response.Body.String(), secret) {
				t.Errorf("%s as %s, who lost %s after the cross-project leg read its grants, names %q: %s",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Body.String())
			}
		}

		control := apitest.CrossRouteSuggestions(t, "control: "+path+" as "+apitest.BrokerTestPerson, rig.AsPerson(t, http.MethodPost, path, body))
		if ids := apitest.CrossProjectItemIDs(control.OtherProjects); len(ids) != 1 || ids[0] != offered {
			t.Fatalf("control: %s as %s, who reads %s, was offered %v, want the answered question %s",
				path, apitest.BrokerTestPerson, apitest.PrivateTestProject, ids, offered)
		}
	})
}

// A related ask carries the state that the snapshot which found it held (relatedSearch): once the
// check has found the ask, the ask is answered and the reader loses PRIV, and the check still says
// open. The owner's check after that says answered, the control that the answer was written.
func TestARelatedAskCarriesTheStateOfTheSnapshotThatFoundIt(t *testing.T) {
	t.Parallel()
	hook := &apitest.BetweenTheStagesReads{After: searchkit.RelatedKeywordQueryForTest, Acted: make(chan struct{})}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Clock: clocktest.Held()})
	apitest.SeedSnapshotReader(t, rig.Database)
	ask := apitest.CreateSearchAsk(t, rig.Handler, rig.Issue(t, apitest.PrivateTestProject, "Storage planning", nil),
		"Which zeppelin hangar holds the airships?", "North", "South")
	var actErr error
	hook.Act = func() {
		answered := rig.AsPerson(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
			map[string]any{"text": "The north one.", "expected_edited_at": nil})
		if answered.Code != http.StatusOK {
			actErr = fmt.Errorf("answer the ask: %d %s", answered.Code, answered.Body.String())
			return
		}
		actErr = apitest.TakeProject(rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	}
	testserver.AwaitQuietDatabase(t, rig.Database, false)
	path := "/api/v1/projects/" + apitest.PrivateTestProject + "/related"
	body := map[string]any{"title": "Zeppelin hangar", "keywords_only": true}
	stateOf := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		related := apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, what, response, http.StatusOK)).Related
		at := slices.IndexFunc(related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == ask })
		if at < 0 || related[at].Ask == nil {
			t.Fatalf("%s offers %+v, want the ask %s with its state", what, related, ask)
		}
		return related[at].Ask.State
	}

	hook.Armed.Store(true)
	response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), apitest.SnapshotReader))
	hook.RequireActed(t, path+" as "+apitest.SnapshotReader, &actErr)
	if state := stateOf(path+" as "+apitest.SnapshotReader, response); state != "open" {
		t.Errorf("the ask answered after the check found it carries the state %q, want open, the state of the snapshot that found it", state)
	}
	if state := stateOf("control: "+path+" as "+apitest.BrokerTestPerson, rig.AsPerson(t, http.MethodPost, path, body)); state != "answered" {
		t.Fatalf("control: the ask carries the state %q to %s, want answered", state, apitest.BrokerTestPerson)
	}
}

func TestAnExactKeySearchUsesItsTransactionsCurrentGrants(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	rig, _, taken := newSnapshotSearchRig(t, hook, false)
	cut := apitest.DatabaseCut(t, rig.Database)
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	hook.Armed.Store(true)
	path := "/api/v1/search/results?" + url.Values{"q": {taken}, "kind": {"issue"}}.Encode()
	response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	apitest.RequireTaken(t, "search by key after losing the project", response, http.StatusOK)
	if !hook.Ran.Load() {
		t.Fatal("the project was not taken before the key transaction")
	}
	if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response); holdsIssue(answer, taken) || strings.Contains(response.Body.String(), snapshotSearchSecret) {
		t.Errorf("the key search disclosed the revoked issue: %s", response.Body)
	}
	owner := rig.AsPerson(t, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "search the key as its owner", owner, http.StatusOK)
	if !holdsIssue(apitest.DecodeBody[displaymodel.SearchResponse](t, owner), taken) {
		t.Errorf("the owner's control lost the issue %s: %s", taken, owner.Body)
	}
	past := testserver.WithAsOf(t, path, cut)
	response = rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, past, nil, "", ""), apitest.SnapshotReader))
	apitest.RequireTaken(t, "search the past key with current grants", response, http.StatusOK)
	if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response); holdsIssue(answer, taken) || strings.Contains(response.Body.String(), snapshotSearchSecret) {
		t.Errorf("the historical key search disclosed the revoked issue: %s", response.Body)
	}
	owner = rig.AsPerson(t, http.MethodGet, past, nil)
	apitest.RequireTaken(t, "search the past key as its owner", owner, http.StatusOK)
	if !holdsIssue(apitest.DecodeBody[displaymodel.SearchResponse](t, owner), taken) {
		t.Errorf("the owner's past control lost the issue %s: %s", taken, owner.Body)
	}
}

func holdsIssue(answer displaymodel.SearchResponse, key string) bool {
	return slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "issue" && hit.ID == key })
}
