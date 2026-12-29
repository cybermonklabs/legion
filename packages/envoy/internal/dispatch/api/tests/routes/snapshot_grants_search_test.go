//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	snapshotSearchWord   = "Snapshotwort"
	snapshotSearchSecret = "Quillfeather"
)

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

// A related check holds the rows it offers to the grants of the transaction each of its stages
// reads them in (snapshotViewerOf in relatedKeywordSearch and relatedMeaningSearch): the reader
// loses PRIV between the sight gate's read of what it sees and the check's transactions, and the
// check of PRIV, which the gate and the route admitted on that earlier read, is made and offers
// nothing of PRIV, not the issue filed there while it was public. The owner's same check offers
// that issue, the control that it is one the check would offer. The /api/v1 check runs by keywords
// on a server with no embedder, where its keyword stage alone answers, and reads what its caller
// sees twice, the gate's read and that stage's transaction's; the /api/v2 check runs on a server
// with an embedder, where its meaning stage, in a transaction beginSearchScan opens, answers
// beside its keyword stage, and both are held.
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
		{"v1 related by keywords", http.MethodGet,
			"/api/v1" + related + "/related?" + url.Values{"title": {title}, "text": {text}}.Encode(), nil, false},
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
			if made := apitest.DecodeBody[displaymodel.Suggestions](t, response); made.Outcome != core.RelatedNoneForTest {
				t.Errorf("%s as %s answered outcome %q, want %q, a check made that offers nothing: %s",
					check.path, apitest.SnapshotReader, made.Outcome, core.RelatedNoneForTest, response.Body.String())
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
