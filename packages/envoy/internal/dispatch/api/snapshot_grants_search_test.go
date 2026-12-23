package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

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
