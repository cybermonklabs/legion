package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	snapshotSearchWord   = "Snapshotwort"
	snapshotSearchSecret = "Quillfeather"
)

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

func TestASearchWhoseGrantsNeverSettleLeavesOneRecord(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig, _, _ := newSnapshotSearchRig(t, hook, false)
	hook.act = func() {
		seedExec(t, rig.database, "turn the project's visibility", `update projects set visibility = case visibility when 'private' then 'public' else 'private' end where key = $1`, privateTestProject)
		hook.armed.Store(true)
	}
	hook.armed.Store(true)
	path := "/api/v2/search-results?" + url.Values{"q": {snapshotSearchWord}}.Encode()
	response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
	hook.armed.Store(false)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("a search whose caller's grants change in every attempt: %d %s, want 500", response.Code, response.Body)
	}
	awaitQuietDatabase(t, rig.database, false)
	rows, _ := rig.database.Pool.Query(t.Context(), `select http_status from search_records`)
	statuses, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(statuses, []int{http.StatusInternalServerError}) {
		t.Errorf("the search left records of the answers %v, want one of its one answer, 500", statuses)
	}
}

// A search holds the rows it reads to the grants of the transaction it reads them in, since a
// request starts again where those differ from what its gate read (readAgainWhereGrantsChanged):
// the reader loses PRIV between the sight gate's read of what it sees and the search's
// transaction, and PRIV's issue, filed and indexed while PRIV was public, is not in the answer,
// while BRK's, which the reader still sees, is, so the search ran its statements. The owner's same search answers PRIV's issue, the control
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
			records := func() (count int) {
				t.Helper()
				awaitQuietDatabase(t, rig.database, false)
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from search_records`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			recorded := records()
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if added := records() - recorded; added != 1 {
				t.Errorf("%s as %s left %d search records, want one for its one answer", path, snapshotReader, added)
			}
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
// loses PRIV between the sight gate's read of what it sees and the check's transactions. The
// /api/v1 check, a GET, then starts again and is refused as for a project that no row has. The
// /api/v2 check, a POST that the gate admitted on that earlier read, is made and offers nothing of
// PRIV, not the issue filed there while it was public. The owner's same check offers that issue,
// the control that it is one the check would offer. The /api/v1 check runs by keywords on a server
// with no embedder, where its keyword stage alone answers; the /api/v2 check runs on a server with
// an embedder, where its meaning stage, in a transaction beginSearchScan opens, answers beside its
// keyword stage, and both are held.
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
		status  int
	}{
		{"v1 related by keywords", http.MethodGet,
			"/api/v1" + related + "/related?" + url.Values{"title": {title}, "text": {text}}.Encode(), nil, false, http.StatusNotFound},
		{"v2 related searches by meaning", http.MethodPost,
			"/api/v2" + related + "/related-searches", map[string]any{"title": title, "text": text}, true, http.StatusOK},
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
			if response.Code != check.status {
				t.Fatalf("%s as %s: %d %s, want %d", check.path, snapshotReader, response.Code, response.Body.String(), check.status)
			}
			if check.status != http.StatusOK {
				if code, _ := refusalOf(t, response); code != "PROJECT_NOT_FOUND" {
					t.Errorf("%s as %s is refused with %s, want PROJECT_NOT_FOUND", check.path, snapshotReader, code)
				}
			} else if made := decodeBody[displaymodel.Suggestions](t, response); made.Outcome != relatedNone {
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
