package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// snapshotSearchWord is the word the title of every issue these tests search for holds, and
// snapshotSearchSecret the word only the taken project's issue holds beside it, which none of their
// requests sends: an answer names it only where it answers that issue.
const (
	snapshotSearchWord   = "Snapshotwort"
	snapshotSearchSecret = "Quillfeather"
)

// newSnapshotSearchRig is the private project rig on a server whose pool hook traces, with the
// snapshot reader recorded, and with two issues alice files while both projects are public: seen,
// of brokerTestProject, which the reader keeps, and taken, of privateTestProject, which hook.act
// takes from the reader. Both titles hold snapshotSearchWord, and a search reads every write
// committed before it (drainSearchItemsBeforeSearch), so both are indexed before any request the
// test makes. meaning gives the server an embedder, so a search runs its meaning statement and a
// related check its meaning stage beside its keyword stage. It waits for every read the creates
// left running (awaitQuietDatabase), so none of them is the read of what a caller sees that hook
// acts on once it is armed.
func newSnapshotSearchRig(t *testing.T, hook *afterTheViewerRead, meaning bool) (rig *privateProjectRig, seen, taken string) {
	t.Helper()
	options := testServerOptions{tracer: hook}
	if meaning {
		options.embedder = &fakeEmbedder{}
	}
	rig = newPrivateProjectRig(t, options)
	seedSnapshotReader(t, rig.database)
	seen = rig.issue(t, brokerTestProject, snapshotSearchWord+" orrery the reader keeps", nil)
	taken = rig.issue(t, privateTestProject, snapshotSearchWord+" orrery "+snapshotSearchSecret, nil)
	hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
	awaitQuietDatabase(t, rig.database, false)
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
			hook := &afterTheViewerRead{}
			rig, seen, taken := newSnapshotSearchRig(t, hook, search.meaning)
			path := search.path + query
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, snapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), seen) {
				t.Fatalf("%s as %s: %d %s, want 200 with %s, the issue of %s the reader still sees",
					path, snapshotReader, response.Code, response.Body.String(), seen, brokerTestProject)
			}
			for _, secret := range []string{taken, snapshotSearchSecret, privateTestProject} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the search's transaction, names %q: %s",
						path, snapshotReader, privateTestProject, secret, response.Body.String())
				}
			}
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s in the answer",
					path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), taken)
			}
			awaitQuietDatabase(t, rig.database, false)
			requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, http.MethodGet, path, nil).Code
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
	related := "/projects/" + privateTestProject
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
			hook := &afterTheViewerRead{}
			rig, _, taken := newSnapshotSearchRig(t, hook, check.meaning)
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, check.method, check.path, check.body, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					check.path, snapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s, want 200", check.path, snapshotReader, response.Code, response.Body.String())
			}
			// A check that was not made offers nothing either, so the reader's check must be one
			// that ran its statements and found nothing.
			if made := decodeBody[displaymodel.Suggestions](t, response); made.Outcome != relatedNone {
				t.Errorf("%s as %s answered outcome %q, want %q, a check made that offers nothing: %s",
					check.path, snapshotReader, made.Outcome, relatedNone, response.Body.String())
			}
			for _, secret := range []string{taken, snapshotSearchSecret} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the check's transactions, names %q: %s",
						check.path, snapshotReader, privateTestProject, secret, response.Body.String())
				}
			}
			owner := rig.asPerson(t, check.method, check.path, check.body)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s offered",
					check.path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), taken)
			}
			if check.meaning {
				return
			}
			awaitQuietDatabase(t, rig.database, false)
			requireTwoViewerReads(t, rig.served, hook, check.path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, check.method, check.path, check.body).Code
			})
		})
	}
}
