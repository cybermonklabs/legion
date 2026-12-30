//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

func TestTheConversationFileIsReadByWhoSeesItsSession(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	path := "/api/v2/artifacts/" + f.HiddenFile
	hidden := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
	missing := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/artifacts/"+uuid.NewString(), nil, apitest.SightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("GET %s as %s: %d %s, and a document nobody holds %d %s; want one 404", path, apitest.SightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	f.HiddenNoLonger(t)
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		if read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), f.HiddenFile) {
			t.Fatalf("GET %s as %s once no project is private: %d %s, want the file", path, login, read.Code, read.Body.String())
		}
	}
}

// TestAHiddenDocumentsTextAnswersAsAMissingOne holds the by-id text read to one refusal: a caller
// who cannot see a document, or who names an id nobody holds while some project is private, meets
// the answer the route itself gives a missing document, which tells a page that its saved edits
// are kept.
func TestAHiddenDocumentsTextAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	read := func(id, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/artifacts/"+id+"/text", nil, login)
	}
	hidden, missing := read(f.Hidden.Document, apitest.SightOutsider), read(uuid.NewString(), apitest.SightOutsider)
	if entitled := read(f.Hidden.Document, apitest.SightControl); entitled.Code != http.StatusOK {
		t.Fatalf("the text of a document in %s's private project: %d %s, want 200", apitest.SightControl, entitled.Code, entitled.Body.String())
	}
	f.HiddenNoLonger(t)
	want := read(uuid.NewString(), apitest.SightOutsider)
	for what, got := range map[string]*httptest.ResponseRecorder{"a hidden document": hidden, "an id nobody holds": missing} {
		if got.Code != http.StatusNotFound || got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("the text of %s, while a project is private: %d %s, want the route's own %d %s",
				what, got.Code, got.Body.String(), want.Code, want.Body.String())
		}
	}
}

func TestAHiddenCheckAWriteNamesAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	verification := f.Lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.Hidden.Issue)
	block := f.Lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
	hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
	who := model.Actor{Kind: "user", ID: apitest.SightOutsider}
	resolve := func(viewer *model.Viewer, address string) error {
		ctx, reader := core.WithHeldViewerForTest(context.Background(), *viewer), who
		reader.Viewer = viewer
		_, _, err := api.PointerEndForTest(ctx, f.Rig.Database.Pool, reader, f.Seen.Issue, graphstore.TuplePreventedBy, address)
		return err
	}
	outsider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}
	hidden, missing := resolve(outsider, hiddenCheck), resolve(outsider, missingCheck)
	if hidden == nil || missing == nil || hidden.Error() != core.NodeNotFoundForTest(f.Seen.Issue, hiddenCheck).Error() ||
		missing.Error() != core.NodeNotFoundForTest(f.Seen.Issue, missingCheck).Error() {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees SEEN alone: %v; an address nobody holds: %v; want each the 404 of an address nobody holds", hidden, missing)
	}
	insider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen, apitest.SightHidden}}
	if err := resolve(insider, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees HIDDEN: %v, want the check", err)
	}
	if err := resolve(model.ServerViewer, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for the server's own read: %v, want the check", err)
	}
	convert := func(viewer *model.Viewer) (map[string]api.PremortemCheckForTest, map[string]error) {
		ctx, reader := core.WithHeldViewerForTest(context.Background(), *viewer), who
		reader.Viewer = viewer
		checks, owed, err := api.PremortemChecksForTest(ctx, f.Rig.Database.Pool, reader, []api.PremortemEntry{{Checks: []string{hiddenCheck, missingCheck}}})
		if err != nil {
			t.Fatalf("read a pre-mortem map's checks: %v", err)
		}
		return checks, owed
	}
	if checks, owed := convert(outsider); len(checks) != 0 || len(owed) != 0 {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees SEEN alone: checks %v, owed %v; want both absent", checks, owed)
	}
	if checks, _ := convert(insider); api.PremortemCheckNodeOfForTest(checks[hiddenCheck]).ID == "" {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees HIDDEN: checks %v, want the check", checks)
	}
}

func TestAReferencesReadOfASeenRowNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler := f.Rig.Handler
	hiddenDocument := "dispatch://" + apitest.SightHidden + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, f.Hidden.Document)
	hiddenFile := "dispatch://agent/" + f.HiddenSession + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, f.HiddenFile)
	apitest.CreateReferenceAPIComment(t, handler, f.Seen.Issue, "dispatch://"+f.Hidden.Issue)
	apitest.CreateReferenceAPIComment(t, handler, f.Seen.Issue, hiddenDocument)
	apitest.CreateReferenceAPIComment(t, handler, f.Seen.Issue, hiddenFile)
	testserver.CreateProjectDocument(t, handler, apitest.SightSeen, "notes.md", "# Notes\n\nSEEN's notes cite "+hiddenDocument+" and "+hiddenFile+".\n")
	title := f.Lookup(`select title from issues where key = $1`, f.Hidden.Issue)
	reads := []string{
		"/api/v1/issues/" + f.Seen.Issue + "/references", "/api/v2/issues/" + f.Seen.Issue + "/references",
		"/api/v1/artifacts/" + f.Seen.Document + "/references", "/api/v2/artifacts/" + f.Seen.Document + "/references?direction=out",
	}
	seenByControl := false
	for _, path := range reads {
		for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
			read := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
			body := strings.ReplaceAll(read.Body.String(), hiddenFile, "")
			if read.Code != http.StatusOK || strings.Contains(body, f.Hidden.Document) || strings.Contains(body, title) ||
				strings.Contains(body, f.HiddenFile) || strings.Contains(body, "HIDDEN.png") {
				t.Errorf("GET %s as %s: %d %.800s; want the references without HIDDEN's document %s, its issue %q or its session's file %s",
					path, login, read.Code, read.Body.String(), f.Hidden.Document, title, f.HiddenFile)
			}
		}
		control := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, apitest.SightControl)
		seenByControl = seenByControl || strings.Contains(control.Body.String(), f.Hidden.Document) || strings.Contains(control.Body.String(), title)
	}
	if !seenByControl {
		t.Fatal("no references read named HIDDEN's document or issue to a member who sees HIDDEN, so the reads above could not have shown a leak")
	}
}

func TestTheLegionReadOfASeenIssueNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler := f.Rig.Handler
	unheld, foreign := apitest.SightHidden+"-404", "NOPROJECT-7"
	daemon := apitest.NewFakeLegionDaemon(t, handler, apitest.SightSeen)
	daemon.Read(t, f.Rig.Database, fmt.Sprintf(`{"daemon":{"project":%[1]q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"admission":{"cap":1,"active":[],"waiting":[%[3]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[3]q,%[4]q,%[5]q]}]},
		"issues":{%[2]q:{"key":%[2]q,"phase":"implementing"}}}`,
		apitest.SightSeen, f.Seen.Issue, f.Hidden.Issue, unheld, foreign))
	for _, path := range []string{"/api/v1/issues/" + f.Seen.Issue + "/legion", "/api/v2/issues/" + f.Seen.Issue + "?include=legion"} {
		named := func(login string) []string {
			read := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
			if read.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: %d %s", path, login, read.Code, read.Body.String())
			}
			var blockers []string
			for _, key := range []string{f.Hidden.Issue, unheld, foreign} {
				if strings.Contains(read.Body.String(), key) {
					blockers = append(blockers, key)
				}
			}
			return blockers
		}
		if control := named(apitest.SightControl); !slices.Equal(control, []string{f.Hidden.Issue, unheld, foreign}) {
			t.Fatalf("GET %s as %s, who sees HIDDEN, names %v, want all three blockers", path, apitest.SightControl, control)
		}
		for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
			if blockers := named(login); !slices.Equal(blockers, []string{foreign}) {
				t.Errorf("GET %s as %s names %v, want only %s, the key of no project", path, login, blockers, foreign)
			}
		}
	}
	for _, held := range []struct {
		what          string
		viewer        *model.Viewer
		place, length int
	}{
		{"a viewer that sees every row", &model.Viewer{Open: true}, 2, 2},
		{"a viewer that sees HIDDEN", &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen, apitest.SightHidden}}, 2, 2},
		{"a viewer that sees SEEN alone", &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}, 1, 1},
	} {
		state := &core.LegionIssueStateForTest{WaitingLine: &core.LegionIssueWaitingLineForTest{Place: 2, Length: 2}}
		ctx := core.WithHeldViewerForTest(context.Background(), *held.viewer)
		if err := core.HoldLegionIssueToSightForTest(ctx, f.Rig.Database.Pool, f.Seen.Issue, []string{f.Hidden.Issue, f.Seen.Issue}, state); err != nil {
			t.Fatalf("hold the Legion state for %s: %v", held.what, err)
		}
		if state.WaitingLine == nil || state.WaitingLine.Place != held.place || state.WaitingLine.Length != held.length {
			t.Errorf("the Legion state of %s holds the waiting line %+v, want place %d of %d", held.what, state.WaitingLine, held.place, held.length)
		}
	}
	hiddenAsk := f.Lookup(`select id::text from asks where issue_key = $1 order by created_at limit 1`, f.Hidden.Issue)
	if hiddenAsk == "x" {
		t.Fatal("HIDDEN's issue holds no ask, so the wait below would be judged against nothing")
	}
	for _, wait := range []struct {
		what   string
		ask    string
		viewer *model.Viewer
		kept   bool
	}{
		{"HIDDEN's ask for a viewer that sees every row", hiddenAsk, &model.Viewer{Open: true}, true},
		{"HIDDEN's ask for a viewer that sees HIDDEN", hiddenAsk, &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen, apitest.SightHidden}}, true},
		{"HIDDEN's ask for a viewer that sees SEEN alone", hiddenAsk, &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}, false},
		{"an ask id no ask holds, for a viewer that sees SEEN alone", uuid.NewString(), &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}, false},
	} {
		state := &core.LegionIssueStateForTest{WaitingOn: &core.LegionIssueWaitingOnForTest{Ask: wait.ask}}
		ctx := core.WithHeldViewerForTest(context.Background(), *wait.viewer)
		if err := core.HoldLegionIssueToSightForTest(ctx, f.Rig.Database.Pool, f.Seen.Issue, nil, state); err != nil {
			t.Fatalf("hold the Legion state for %s: %v", wait.what, err)
		}
		if (state.WaitingOn != nil) != wait.kept {
			t.Errorf("the Legion state of %s holds a wait %t, want %t", wait.what, state.WaitingOn != nil, wait.kept)
		}
	}
}

func TestTheSpecFormNamesNoRootItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: apitest.SightHidden + "-1"}), nil)
	handler := f.Rig.Handler
	if f.Hidden.Issue != apitest.SightHidden+"-1" {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s-1", f.Hidden.Issue, apitest.SightHidden)
	}
	under := apitest.CreatedIssue(t, "file SEEN's issue under HIDDEN's root", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Under a hidden root", "parent": f.Hidden.Issue, "force": true,
			"spec": "# Spec\n\n## Requirements\n\n- r1: the work is done.\n"}, "alice")).Key
	document := f.Lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
	if document == "x" {
		t.Fatalf("%s holds no spec document", under)
	}
	rootOf := func(login string) string {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/spec-form", nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("GET the spec form of %s as %s: %d %s", document, login, read.Code, read.Body.String())
		}
		if root := apitest.DecodeBody[api.SpecFormReadForTest](t, read).Root; root != nil {
			return *root
		}
		return ""
	}
	if control := rootOf(apitest.SightControl); control != f.Hidden.Issue {
		t.Fatalf("the spec form of %s as %s, who sees HIDDEN, names the root %q, want %s", document, apitest.SightControl, control, f.Hidden.Issue)
	}
	for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
		if root := rootOf(login); root != "" {
			t.Errorf("the spec form of %s as %s names the root %q, which stands in a project that member may not read", document, login, root)
		}
	}
}

const (
	openProject    = "OPEN"
	openSpecRoot   = openProject + "-1"
	hiddenSpecRoot = apitest.SightHidden + "-1"
)

type specRootsFixture struct {
	*testserver.SightFixture
	Open  apitest.ProjectFixture
	terms map[string]model.Artifact
}

func newSpecRootsFixture(t *testing.T, seeds ...func(*testserver.BrokerTokenRig)) specRootsFixture {
	t.Helper()
	f := specRootsFixture{terms: map[string]model.Artifact{}}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: hiddenSpecRoot + "," + openSpecRoot})
	f.SightFixture = testserver.SightFixtureOn(t, rig, func(seeded *testserver.SightFixture) {
		f.Open = testserver.SeedProject(t, rig, openProject, "Open")
		for root, issue := range map[string]string{hiddenSpecRoot: seeded.Hidden.Issue, openSpecRoot: f.Open.Issue} {
			if issue != root {
				t.Fatalf("a project's first issue is %s, and the server's spec root is %s", issue, root)
			}
			f.terms[root] = testserver.UploadFormDocument(t, rig.Handler, root, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		}
		for _, seed := range seeds {
			seed(rig)
		}
	})
	return f
}

func (f specRootsFixture) approveTerms(t *testing.T) {
	t.Helper()
	for _, terms := range f.terms {
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
	}
}

func (f specRootsFixture) file(t *testing.T, project, root, title, spec string) model.Issue {
	t.Helper()
	issue := apitest.CreatedIssue(t, "file "+project+"'s issue under "+root+": "+title, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "parent": root, "force": true, "spec": spec}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, issue.PrimaryArtifactID)
	return issue
}

func (f specRootsFixture) readForm(t *testing.T, document, login string) (api.SpecFormReadForTest, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/artifacts/"+document+"/spec-form", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET the spec form of %s as %s: %d %s", document, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[api.SpecFormReadForTest](t, response), response.Body.String()
}

func (f specRootsFixture) requestApproval(t *testing.T, document, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{}, login)
}

func (f specRootsFixture) requireReadWithoutHidden(t *testing.T, document string) {
	t.Helper()
	_, want := f.readForm(t, document, apitest.SightOutsider)
	for login, root := range map[string]string{apitest.SightOutsider: "", apitest.SightRestricted: "", apitest.SightControl: hiddenSpecRoot} {
		read, body := f.readForm(t, document, login)
		if got := core.Deref(read.Root); got != root {
			t.Errorf("the spec form of %s as %s names the root %q, want %q", document, login, got, root)
		}
		body = strings.Replace(body, `"root":"`+hiddenSpecRoot+`"`, `"root":null`, 1)
		if body != want || strings.Contains(body, apitest.SightHidden) || !read.InScope || read.RefusesApproval ||
			read.FindingsTotal != 0 || len(read.Findings) != 0 || len(read.Terms) != 0 || len(read.Unread) != 0 {
			t.Errorf("the spec form of %s as %s, its root aside:\n%s\nwant no finding, no term, no unread version and nothing of HIDDEN, as for %s:\n%s",
				document, login, body, apitest.SightOutsider, want)
		}
	}
}

func requireOpenedWithoutHidden(t *testing.T, who, root string, opened *httptest.ResponseRecorder) {
	t.Helper()
	read := testserver.RequireFormRequestOpened(t, opened)
	body := strings.Replace(opened.Body.String(), `"root":"`+hiddenSpecRoot+`"`, `"root":""`, 1)
	body = strings.ReplaceAll(body, `"owner":"`+apitest.SightControl+`","project":"`+apitest.SightHidden+`"`, `"owner":"`+apitest.SightControl+`"`)
	if read.SpecForm == nil || read.SpecForm.Root != root || read.SpecForm.Terms != 0 || len(read.SpecForm.Unread) != 0 || strings.Contains(body, apitest.SightHidden) {
		t.Errorf("the approval request by %s answers spec_form %+v: %s; want the root %q, no term, no unread version and nothing else of HIDDEN",
			who, read.SpecForm, opened.Body.String(), root)
	}
}

func (f specRootsFixture) reopen(t *testing.T, issue model.Issue, ask string, send func(path string, body any) *httptest.ResponseRecorder) model.Ask {
	t.Helper()
	apitest.CloseIssue(t, f.Rig.Handler, issue.Key)
	if reopened := send("/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}); reopened.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", issue.Key, reopened.Code, reopened.Body.String())
	}
	return testserver.ReadBlockAsk(t, f.Rig.Handler, ask)
}

func (f specRootsFixture) reopenAs(t *testing.T, login string) func(path string, body any) *httptest.ResponseRecorder {
	return func(path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, path, body, login)
	}
}

func (f specRootsFixture) requireOpenAgain(t *testing.T, by string, got model.Ask) {
	t.Helper()
	if got.State != "open" || got.Resolution != nil {
		t.Errorf("request %s after the reopen by %s = %s %+v, want it open again: only a private project's document stands against it", got.ID, by, got.State, got.Resolution)
	}
	for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
		read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/asks/"+got.ID, nil, login)
		if read.Code != http.StatusOK || strings.Contains(read.Body.String(), apitest.SightHidden) {
			t.Errorf("request %s after the reopen by %s, as %s: %d %s, want it without a word of HIDDEN", got.ID, by, login, read.Code, read.Body.String())
		}
	}
}

func refusedReason(t *testing.T, by string, got model.Ask) string {
	t.Helper()
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen by %s = %s %+v, want it resolved by the form", got.ID, by, got.State, got.Resolution)
	}
	return got.Resolution.Reason
}

func requireReasonWithoutOpen(t *testing.T, by, cause string, got model.Ask, names ...string) {
	t.Helper()
	reason := refusedReason(t, by, got)
	for _, name := range append(names, openProject, "you may not read") {
		if strings.Contains(reason, name) {
			t.Errorf("request %s's stored reason, after the reopen by %s, holds %q, which not every reader of the request may be told:\n%s", got.ID, by, name, reason)
		}
	}
	if want := "that " + core.AskReadersForTest + " may not read" + cause; !strings.Contains(reason, want) {
		t.Errorf("request %s's stored reason, after the reopen by %s, does not say %q:\n%s", got.ID, by, want, reason)
	}
}

// TestTheSpecFormTellsNoReaderATermOrFindingOfAHiddenIssue: the terms of HIDDEN's root count for HIDDEN's documents
// alone. So SEEN's second definition of one gets the same answer for a reader who sees HIDDEN and for one who does not.
// The terms of OPEN's root count for SEEN's document as well, and whoever may not see OPEN gets each finding without its
// source.
func TestTheSpecFormTellsNoReaderATermOrFindingOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSpecRootsFixture(t)
	f.approveTerms(t)
	again := apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))
	for login, root := range map[string]string{apitest.SightControl: hiddenSpecRoot, apitest.SightOutsider: ""} {
		seen := f.file(t, apitest.SightSeen, hiddenSpecRoot, "Defines gale beside HIDDEN, for "+login, again).PrimaryArtifactID
		f.requireReadWithoutHidden(t, seen)
		requireOpenedWithoutHidden(t, login, root, f.requestApproval(t, seen, login))
	}
	inside := f.file(t, apitest.SightHidden, hiddenSpecRoot, "Defines gale inside HIDDEN", again).PrimaryArtifactID
	read, body := f.readForm(t, inside, apitest.SightControl)
	if !read.RefusesApproval || len(read.Terms) != 1 || read.Terms[0].Issue != hiddenSpecRoot || len(read.Findings) != 1 || !strings.Contains(read.Findings[0].Detail, hiddenSpecRoot) {
		t.Errorf("the spec form of HIDDEN's own second definition: %s, want the term of %s and one finding that names it", body, hiddenSpecRoot)
	}
	if refused := f.requestApproval(t, inside, apitest.SightControl); refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), hiddenSpecRoot) {
		t.Errorf("the approval request of HIDDEN's own second definition: %d %s, want a 409 that names %s", refused.Code, refused.Body.String(), hiddenSpecRoot)
	}

	document := f.file(t, apitest.SightSeen, openSpecRoot, "Defines gale beside OPEN", again)
	control, body := f.readForm(t, document.PrimaryArtifactID, apitest.SightControl)
	if len(control.Terms) != 1 || control.Terms[0].Issue != openSpecRoot || control.FindingsTotal != 1 || len(control.Findings) != 1 || !strings.Contains(control.Findings[0].Detail, openSpecRoot) {
		t.Fatalf("the spec form of %s as %s, who sees OPEN: %s, want the term of %s and one finding that names it, so that the reads below could show a leak",
			document.PrimaryArtifactID, apitest.SightControl, body, openSpecRoot)
	}
	withheld := control.Findings[0].Finding
	withheld.Issue = openSpecRoot
	withheld = withheld.WithheldFrom("you")
	told, body := f.readForm(t, document.PrimaryArtifactID, apitest.SightRestricted)
	if strings.Contains(body, openProject) || !told.RefusesApproval || len(told.Terms) != 0 || told.FindingsTotal != 1 || len(told.Findings) != 1 || told.Findings[0].Finding != withheld {
		t.Errorf("the spec form of %s as %s, who may not see OPEN: %s; want the refusal with the finding %+v, no term and nothing of OPEN",
			document.PrimaryArtifactID, apitest.SightRestricted, body, withheld)
	}
	for login, sees := range map[string]bool{apitest.SightOutsider: true, apitest.SightRestricted: false} {
		refused := f.requestApproval(t, document.PrimaryArtifactID, login)
		body := refused.Body.String()
		if refused.Code != http.StatusConflict || strings.Contains(body, openProject) != sees || strings.Contains(body, withheld.Detail) == sees {
			t.Errorf("the approval request of %s as %s: %d %s; want 409 SPEC_FORM naming %s %t, and the withheld detail otherwise",
				document.PrimaryArtifactID, login, refused.Code, body, openSpecRoot, sees)
		}
		plain := f.file(t, apitest.SightSeen, openSpecRoot, "Breaks no rule, for "+login, "# The Spec\n\nThe design of the written account.\n").PrimaryArtifactID
		opened := f.requestApproval(t, plain, login)
		answer := testserver.RequireFormRequestOpened(t, opened)
		if answer.SpecForm == nil || (answer.SpecForm.Root == openSpecRoot) != sees || (answer.SpecForm.Terms == 1) != sees || strings.Contains(opened.Body.String(), openProject) != sees {
			t.Errorf("the approval request of %s as %s answers spec_form %+v: %s; want the root %s and its one term %t",
				plain, login, answer.SpecForm, opened.Body.String(), openSpecRoot, sees)
		}
	}

	form, err := core.SpecFormSpecFormOfForTest(api.ServerDepsForTest(f.Rig.Served).SpecForm, core.AsServerForTest(context.Background()), f.Rig.Database.Pool,
		[]model.AskApprovalDocument{{ArtifactID: document.PrimaryArtifactID, Name: "spec.md", Version: 1}}, specform.ActRequest)
	if err != nil {
		t.Fatalf("judge %s: %v", document.PrimaryArtifactID, err)
	}
	refusal := core.SpecFormResultRefusalForTest(form, specform.ActRequest)
	if refusal == nil {
		t.Fatalf("the judgment of %s refuses nothing, want its second definition of gale refused", document.PrimaryArtifactID)
	}
	if !slices.ContainsFunc(core.SpecFormRefusalFindingsForTest(refusal), func(finding core.SpecFormFindingForTest) bool { return finding.Issue == openSpecRoot }) {
		t.Fatalf("no finding of the judgment of %s carries the issue %s of the definition it names: %+v", document.PrimaryArtifactID, openSpecRoot, core.SpecFormRefusalFindingsForTest(refusal))
	}
	quiet := func(issue string) core.SpecFormFindingForTest {
		return core.SpecFormFindingForTest{Document: "spec.md", ArtifactID: document.PrimaryArtifactID, Version: 1, Finding: specform.Finding{
			Node: "gale", Kind: specform.KindDefinition, Where: "spec.md version 1",
			Detail: "another approved document already defines this term", Issue: issue,
		}}
	}
	for _, held := range []struct {
		what   string
		viewer model.Viewer
		sees   bool
	}{
		{"a viewer that sees OPEN", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{openProject, apitest.SightSeen}}, true},
		{"a limited viewer that sees SEEN alone", model.Viewer{Restricted: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}, false},
	} {
		ctx := core.WithHeldViewerForTest(context.Background(), held.viewer)
		summary, err := core.SpecFormResultSummaryForForTest(form, ctx, f.Rig.Database.Pool, document.PrimaryArtifactID)
		if err != nil || summary == nil {
			t.Fatalf("the summary of %s for %s: %+v, %v", document.PrimaryArtifactID, held.what, summary, err)
		}
		told, err := core.SpecFormRefusalHeldToForTest(refusal, ctx, f.Rig.Database.Pool)
		if err != nil {
			t.Fatalf("hold the refusal of %s for %s: %v", document.PrimaryArtifactID, held.what, err)
		}
		naming := 0
		for _, finding := range core.SpecFormRefusalFindingsForTest(told) {
			if strings.Contains(finding.Where+finding.Detail, openSpecRoot) {
				naming++
			}
		}
		named := []bool{summary.Root == openSpecRoot, summary.Terms == 1, naming == 1, strings.Contains(told.Error(), openSpecRoot)}
		for index, says := range named {
			if says != held.sees {
				t.Errorf("for %s, the summary (root %q, %d terms) and the refusal (%d findings naming %s, %q): name %d of the root, its term and its finding is %t, want %t",
					held.what, summary.Root, summary.Terms, naming, openSpecRoot, told.Error(), index, says, held.sees)
			}
		}
		if len(core.SpecFormRefusalFindingsForTest(told)) != len(core.SpecFormRefusalFindingsForTest(refusal)) || held.sees == strings.Contains(told.Error(), withheld.Detail) {
			t.Errorf("for %s, the refusal holds %d of %d findings: %q; want each, the withheld words %t", held.what,
				len(core.SpecFormRefusalFindingsForTest(told)), len(core.SpecFormRefusalFindingsForTest(refusal)), told.Error(), !held.sees)
		}
		want := []core.SpecFormFindingForTest{quiet(openSpecRoot), quiet(document.Key)}
		_, kept, _, err := core.SpecFormAnswerForForTest(ctx, f.Rig.Database.Pool, document.PrimaryArtifactID, nil, slices.Clone(want), core.SpecFormListForTest{})
		if err != nil {
			t.Fatalf("hold two findings of %s for %s: %v", document.PrimaryArtifactID, held.what, err)
		}
		if !held.sees {
			want[0].Finding = want[0].WithheldFrom("you")
		}
		if !slices.Equal(kept, want) {
			t.Errorf("for %s, the findings whose words name no key are held as %+v, want %+v", held.what, kept, want)
		}
	}
}

// TestARestoredRequestsReasonNamesNoHiddenIssue: a request that comes back with its issue is judged again. A term that
// HIDDEN's root took in the meantime stops HIDDEN's request alone, whoever reopens the issue. One that OPEN's root took
// stops SEEN's request, and its reason is stored for every reader of the request, so it names no document of OPEN.
func TestARestoredRequestsReasonNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSpecRootsFixture(t)
	spec := apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))
	type requested struct {
		issue model.Issue
		ask   string
	}
	request := func(project, root, title string) requested {
		issue := f.file(t, project, root, title, spec)
		return requested{issue, testserver.RequireFormRequestOpened(t, f.requestApproval(t, issue.PrimaryArtifactID, "alice")).Ask.ID}
	}
	readers := []string{apitest.SightControl, apitest.SightOutsider}
	beside := map[string]requested{}
	for _, login := range readers {
		beside[login] = request(apitest.SightSeen, hiddenSpecRoot, "Defines gale beside HIDDEN, for "+login)
	}
	inside := request(apitest.SightHidden, hiddenSpecRoot, "Defines gale inside HIDDEN")
	open := request(apitest.SightSeen, openSpecRoot, "Defines gale beside OPEN")
	f.approveTerms(t)

	for _, login := range readers {
		f.requireOpenAgain(t, login, f.reopen(t, beside[login].issue, beside[login].ask, f.reopenAs(t, login)))
	}
	if reason := refusedReason(t, "alice", f.reopen(t, inside.issue, inside.ask, f.reopenAs(t, "alice"))); !strings.Contains(reason, hiddenSpecRoot) {
		t.Errorf("the stored reason of HIDDEN's own request does not name %s, whose term stops it:\n%s", hiddenSpecRoot, reason)
	}
	requireReasonWithoutOpen(t, "alice", " already defines this term", f.reopen(t, open.issue, open.ask, f.reopenAs(t, "alice")))
}

// TestAScopedReopenStoresAReasonNamingNothingOfItsTokensProject: a token that names one project reopens an issue of
// another. HIDDEN's terms do not count for SEEN's request, also where the token names HIDDEN or its person sees it.
// OPEN's do, and the stored reason names nothing of OPEN, which the token names and not every reader of the request sees.
func TestAScopedReopenStoresAReasonNamingNothingOfItsTokensProject(t *testing.T) {
	t.Parallel()
	f := newSpecRootsFixture(t)
	spec := apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))
	caller := testserver.NewBrokerCaller(t)
	type reopening struct {
		person, names, project, root string
		issue                        model.Issue
		ask                          string
	}
	reopenings := []*reopening{
		{person: apitest.SightControl, names: apitest.SightHidden, project: apitest.SightSeen, root: hiddenSpecRoot},
		{person: apitest.SightOutsider, names: apitest.SightHidden, project: apitest.SightSeen, root: hiddenSpecRoot},
		{person: apitest.SightControl, names: apitest.SightHidden, project: apitest.SightHidden, root: hiddenSpecRoot},
		{person: apitest.SightOutsider, names: openProject, project: apitest.SightSeen, root: openSpecRoot},
	}
	for index, each := range reopenings {
		each.issue = f.file(t, each.project, each.root, fmt.Sprintf("Defines gale, case %d", index), spec)
		each.ask = testserver.RequireFormRequestOpened(t, f.requestApproval(t, each.issue.PrimaryArtifactID, "alice")).Ask.ID
	}
	f.approveTerms(t)
	for _, each := range reopenings {
		token := each.person + "'s token naming " + each.names
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Person, answer.Projects = each.person, []string{each.names}
		f.Rig.Broker.Says(token, answer)
		got := f.reopen(t, each.issue, each.ask, func(path string, body any) *httptest.ResponseRecorder {
			request := caller.Presenting(t, http.MethodPatch, path, token, body)
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			response := httptest.NewRecorder()
			f.Rig.Handler.ServeHTTP(response, request)
			return response
		})
		switch {
		case each.root == openSpecRoot:
			requireReasonWithoutOpen(t, token, " already defines this term", got)
		case each.project == apitest.SightHidden:
			if reason := refusedReason(t, token, got); !strings.Contains(reason, hiddenSpecRoot) {
				t.Errorf("the stored reason of HIDDEN's own request, after %s's reopen, does not name %s:\n%s", token, hiddenSpecRoot, reason)
			}
		default:
			f.requireOpenAgain(t, token, got)
		}
	}
}

// TestAHiddenUnreadVersionIsNamedNowhere: an approved version that Dispatch cannot read stops each document that its
// terms count for. HIDDEN's stops HIDDEN's document alone. OPEN's stops SEEN's, and whoever may not see OPEN learns that
// there is such a version and not whose.
func TestAHiddenUnreadVersionIsNamedNowhere(t *testing.T) {
	t.Parallel()
	const name = "private-hearth-ledger.md"
	f := newSpecRootsFixture(t)
	f.approveTerms(t)
	spec := func(term string) string { return apitest.SpecWithTerms(apitest.TermLine(term, "A word of its own.")) }
	type requested struct {
		issue model.Issue
		ask   string
	}
	restored := map[string]requested{}
	for _, root := range []string{hiddenSpecRoot, openSpecRoot} {
		issue := f.file(t, apitest.SightSeen, root, "Defines breeze", spec("breeze"))
		restored[root] = requested{issue, testserver.RequireFormRequestOpened(t, f.requestApproval(t, issue.PrimaryArtifactID, "alice")).Ask.ID}
	}
	for _, terms := range f.terms {
		apitest.SeedExec(t, f.Rig.Database, "name a root's terms document", `update artifacts set name = $2 where id = $1`, terms.ID, name)
		apitest.StoreUnreadableVersion(t, f.Rig.Database, terms.ID, 1)
	}

	for login, root := range map[string]string{apitest.SightControl: hiddenSpecRoot, apitest.SightOutsider: ""} {
		seen := f.file(t, apitest.SightSeen, hiddenSpecRoot, "Defines squall beside HIDDEN, for "+login, spec("squall")).PrimaryArtifactID
		f.requireReadWithoutHidden(t, seen)
		requireOpenedWithoutHidden(t, login, root, f.requestApproval(t, seen, login))
	}
	inside := f.file(t, apitest.SightHidden, hiddenSpecRoot, "Defines squall inside HIDDEN", spec("squall")).PrimaryArtifactID
	open := f.file(t, apitest.SightSeen, openSpecRoot, "Defines squall beside OPEN", spec("squall")).PrimaryArtifactID
	for _, asked := range []struct {
		document, login, project string
		sees                     bool
	}{
		{inside, apitest.SightControl, apitest.SightHidden, true},
		{open, apitest.SightOutsider, openProject, true},
		{open, apitest.SightRestricted, openProject, false},
	} {
		_, read := f.readForm(t, asked.document, asked.login)
		refused := f.requestApproval(t, asked.document, asked.login)
		if refused.Code != http.StatusConflict {
			t.Errorf("the approval request of %s as %s: %d %s, want 409", asked.document, asked.login, refused.Code, refused.Body.String())
		}
		for what, body := range map[string]string{"the spec form read": read, "the approval request": refused.Body.String()} {
			if strings.Contains(body, name) != asked.sees || strings.Contains(body, asked.project) != asked.sees || strings.Contains(body, "that you may not read") == asked.sees {
				t.Errorf("%s of %s as %s: %s; want %s and %s named %t, and otherwise a document that you may not read",
					what, asked.document, asked.login, body, name, asked.project, asked.sees)
			}
		}
	}

	beside, stopped := restored[hiddenSpecRoot], restored[openSpecRoot]
	f.requireOpenAgain(t, apitest.SightControl, f.reopen(t, beside.issue, beside.ask, f.reopenAs(t, apitest.SightControl)))
	requireReasonWithoutOpen(t, "alice", "", f.reopen(t, stopped.issue, stopped.ask, f.reopenAs(t, "alice")), name)
}

// TestAHiddenTermLineDefinitionIsNamedNowhere: a line with the form of a definition, outside a list of terms, breaks the
// form only where the term is defined already. HIDDEN's definition counts for HIDDEN's line alone. OPEN's counts for
// SEEN's, and whoever may not see OPEN gets the line's own cause without the document that defines the term.
func TestAHiddenTermLineDefinitionIsNamedNowhere(t *testing.T) {
	t.Parallel()
	f := newSpecRootsFixture(t)
	f.approveTerms(t)
	glossary := "# Spec\n\n## Glossary\n\n- " + apitest.TermLine("gale", "A light wind.") + "\n"
	const lineCause = "This line has the form of a definition, but it is not under a heading Terms"
	for login, root := range map[string]string{apitest.SightControl: hiddenSpecRoot, apitest.SightOutsider: ""} {
		seen := f.file(t, apitest.SightSeen, hiddenSpecRoot, "Names gale beside HIDDEN, for "+login, glossary).PrimaryArtifactID
		f.requireReadWithoutHidden(t, seen)
		requireOpenedWithoutHidden(t, login, root, f.requestApproval(t, seen, login))
	}
	inside := f.file(t, apitest.SightHidden, hiddenSpecRoot, "Names gale inside HIDDEN", glossary).PrimaryArtifactID
	open := f.file(t, apitest.SightSeen, openSpecRoot, "Names gale beside OPEN", glossary).PrimaryArtifactID
	for _, asked := range []struct {
		document, login, project string
		sees                     bool
	}{
		{inside, apitest.SightControl, apitest.SightHidden, true},
		{open, apitest.SightOutsider, openProject, true},
		{open, apitest.SightRestricted, openProject, false},
	} {
		_, read := f.readForm(t, asked.document, asked.login)
		refused := f.requestApproval(t, asked.document, asked.login)
		if refused.Code != http.StatusConflict {
			t.Errorf("the approval request of %s as %s: %d %s, want 409", asked.document, asked.login, refused.Code, refused.Body.String())
		}
		for what, body := range map[string]string{"the spec form read": read, "the approval request": refused.Body.String()} {
			if strings.Contains(body, asked.project) != asked.sees || !strings.Contains(body, lineCause) ||
				strings.Contains(body, "that you may not read defines this term") == asked.sees {
				t.Errorf("%s of %s as %s: %s; want %s named %t, the line's own cause, and otherwise a document that you may not read",
					what, asked.document, asked.login, body, asked.project, asked.sees)
			}
		}
	}
}

func TestTheIssueWalkStopsBelowAHiddenIssue(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	file := func(project, title, parent string) string {
		return apitest.CreatedIssue(t, "file "+title, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": title, "parent": parent, "force": true}, "alice")).Key
	}
	seenChild := file(apitest.SightSeen, "A seen child", f.Seen.Issue)
	hiddenChild := file(apitest.SightHidden, "A hidden child", f.Seen.Issue)
	seenGrandchild := file(apitest.SightSeen, "A seen child of the hidden one", hiddenChild)
	whole := []string{f.HiddenChild, hiddenChild, seenChild, seenGrandchild}
	slices.Sort(whole)
	walk := func(viewer *model.Viewer) []string {
		ctx := core.WithHeldViewerForTest(context.Background(), *viewer)
		under, err := refs.IssueDescendants(ctx, f.Rig.Database.Pool, model.Actor{Kind: "user", ID: "alice"}, f.Seen.Issue)
		if err != nil {
			t.Fatalf("read the issues under %s: %v", f.Seen.Issue, err)
		}
		held, err := core.SeenDescendantsForTest(ctx, f.Rig.Database.Pool, f.Seen.Issue, under)
		if err != nil {
			t.Fatalf("hold the issues under %s to the viewer: %v", f.Seen.Issue, err)
		}
		return held
	}
	if every := walk(model.ServerViewer); !slices.Equal(every, whole) {
		t.Fatalf("the walk for the server = %v, want %v", every, whole)
	}
	both := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen, apitest.SightHidden}}
	if sees := walk(both); !slices.Equal(sees, whole) {
		t.Fatalf("the walk for a viewer that sees both projects = %v, want %v", sees, whole)
	}
	seenOnly := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}
	if sees := walk(seenOnly); !slices.Equal(sees, []string{seenChild}) {
		t.Fatalf("the walk for a viewer that sees SEEN alone = %v, want only %s: %s stands below %s",
			sees, seenChild, seenGrandchild, hiddenChild)
	}
}

func TestCoverageCountsNoCheckOfAHiddenChild(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler := f.Rig.Handler
	root := apitest.CreatedIssue(t, "file SEEN's covered issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Covered", "spec": apitest.TwoRequirements}, "alice"))
	child := apitest.CreatedIssue(t, "file HIDDEN's child of SEEN's covered issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightHidden, "title": "A hidden child", "parent": root.Key, "force": true}, "alice")).Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md",
		apitest.CheckServing("k1", "dispatch://"+root.Key+"/spec#b-r1"))
	checksOf := func(login string) int {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+root.Key+"/coverage", nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("GET the coverage of %s as %s: %d %s", root.Key, login, read.Code, read.Body.String())
		}
		coverage := apitest.DecodeBody[displaymodel.IssueCoverage](t, read)
		for _, requirement := range coverage.Requirements {
			if strings.HasSuffix(requirement.Ref, "#b-r1") {
				return requirement.Checks
			}
		}
		t.Fatalf("the coverage of %s as %s names no r1: %s", root.Key, login, read.Body.String())
		return 0
	}
	if control := checksOf(apitest.SightControl); control != 1 {
		t.Fatalf("the coverage of %s as %s, who sees HIDDEN, counts %d checks of r1, want the hidden child's one", root.Key, apitest.SightControl, control)
	}
	for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
		if checks := checksOf(login); checks != 0 {
			t.Errorf("the coverage of %s as %s counts %d checks of r1, want none: the only check is of a hidden child", root.Key, login, checks)
		}
	}
}

func TestAKeyCheckTellsNoHiddenIssueFromAMissingOne(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler := f.Rig.Handler
	missingKey := apitest.SightHidden + "-1999999999"
	rank := func(neighbour, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+f.Seen.Issue, map[string]any{"rank": map[string]any{"after": neighbour}}, login)
	}
	exclude := func(key, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+apitest.SightSeen+"/related?"+url.Values{
			"title": {"Seen work"}, "exclude_issue": {key},
		}.Encode(), nil, login)
	}
	for name, ask := range map[string]func(key, login string) *httptest.ResponseRecorder{"rank neighbour": rank, "exclude_issue": exclude} {
		hidden, missing := ask(f.Hidden.Issue, apitest.SightOutsider), ask(missingKey, apitest.SightOutsider)
		normalized := strings.ReplaceAll(hidden.Body.String(), f.Hidden.Issue, "<key>")
		if hidden.Code != http.StatusBadRequest || hidden.Code != missing.Code || normalized != strings.ReplaceAll(missing.Body.String(), missingKey, "<key>") {
			t.Errorf("a %s naming HIDDEN's issue as %s: %d %s, and an issue nobody holds %d %s; want one 400",
				name, apitest.SightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
	}
	if moved := rank(f.Hidden.Issue, apitest.SightControl); moved.Code != http.StatusOK {
		t.Errorf("a rank neighbour naming HIDDEN's issue as %s, who sees HIDDEN: %d %s, want the move taken (200)", apitest.SightControl, moved.Code, moved.Body.String())
	}
	if seen := exclude(f.Hidden.Issue, apitest.SightControl); !strings.Contains(seen.Body.String(), "project") || strings.Contains(seen.Body.String(), "not found") ||
		strings.Contains(seen.Body.String(), "does not exist") {
		t.Errorf("an exclude_issue naming HIDDEN's issue as %s, who sees HIDDEN: %d %s, want the other project's refusal", apitest.SightControl, seen.Code, seen.Body.String())
	}
}

func TestACascadeOfASeenIssueLeavesItsHiddenChildAlone(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	handler, path := fixture.Rig.Handler, "/api/v1/issues/"+fixture.Seen.Issue+"/status-change"
	status := func(key string) string { return fixture.Lookup(`select status from issues where key = $1`, key) }
	dryRun := map[string]any{"status": "todo", "include_children": true, "dry_run": true}
	if seen := apitest.DispatchRequest(t, handler, http.MethodPost, path, dryRun, apitest.SightControl); !strings.Contains(seen.Body.String(), fixture.HiddenChild) {
		t.Fatalf("POST %s as %s, who sees HIDDEN: %d %s, want a plan naming %s", path, apitest.SightControl, seen.Code, seen.Body.String(), fixture.HiddenChild)
	}
	before := status(fixture.HiddenChild)
	if from := status(fixture.Seen.Issue); from == "todo" {
		t.Fatalf("%s is todo before the cascade, so no cascade could be seen to move it", fixture.Seen.Issue)
	}
	for _, body := range []map[string]any{dryRun, {"status": "todo", "include_children": true}} {
		answered := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, apitest.SightOutsider)
		if answered.Code != http.StatusOK || strings.Contains(answered.Body.String(), apitest.SightHidden) {
			t.Errorf("POST %s %v as %s: %d %s, want 200 naming nothing of HIDDEN", path, body, apitest.SightOutsider, answered.Code, answered.Body.String())
		}
	}
	if moved := status(fixture.Seen.Issue); moved != "todo" {
		t.Errorf("%s's cascade left %s %s, want todo", apitest.SightOutsider, fixture.Seen.Issue, moved)
	}
	if after := status(fixture.HiddenChild); after != before {
		t.Fatalf("%s's cascade moved %s from %s to %s", apitest.SightOutsider, fixture.HiddenChild, before, after)
	}
}

func TestAResultOfASeenIssueResolvesNoHiddenAncestorsCheck(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	handler := fixture.Rig.Handler
	child := apitest.CreatedIssue(t, "file SEEN's child of HIDDEN's issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Under a hidden parent", "parent": fixture.Hidden.Issue}, "alice")).Key
	results := func() string {
		return fixture.Lookup(`select count(*)::text from check_results where issue_key = $1 or check_issue_key = $1`, fixture.Hidden.Issue)
	}
	before := results()
	recorded := testserver.RecordResult(t, handler, child, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if code, _ := testserver.RefusalOf(t, recorded); recorded.Code != http.StatusBadRequest || code != apicode.UnknownCheck.Name() ||
		strings.Contains(recorded.Body.String(), apitest.SightHidden) {
		t.Errorf("a result on %s naming HIDDEN's check k1: %d %s, want 400 %s naming nothing of HIDDEN",
			child, recorded.Code, recorded.Body.String(), apicode.UnknownCheck.Name())
	}
	if after := results(); after != before {
		t.Fatalf("HIDDEN's issue holds %s results, %s before", after, before)
	}
	fixture.HiddenNoLonger(t)
	if taken := testserver.RecordResult(t, handler, child, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); taken.Code != http.StatusCreated {
		t.Errorf("the same result once no project is private: %d %s, want 201", taken.Code, taken.Body.String())
	}
}

func TestAProjectScopedTokensWriteMeetsEveryHoldOfWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	var two apitest.ProjectFixture
	f := newSpecRootsFixture(t, func(rig *testserver.BrokerTokenRig) {
		two = testserver.SeedProject(t, rig, "TWO", "Two")
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", two.Key)
	})
	f.approveTerms(t)
	open := f.Open
	handler := f.Rig.Handler
	caller := testserver.NewBrokerCaller(t)
	tokenOf := func(person, project string) string {
		name := person + "'s token naming " + project
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Person, answer.Projects = person, []string{project}
		f.Rig.Broker.Says(name, answer)
		return name
	}
	send := func(token, method, path string, body any) *httptest.ResponseRecorder {
		request := caller.Presenting(t, method, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	restricted, outsider, control := tokenOf(apitest.SightRestricted, apitest.SightSeen), tokenOf(apitest.SightOutsider, apitest.SightSeen), tokenOf(apitest.SightControl, apitest.SightHidden)

	t.Run("a restricted member's token writes the projects it lists alone", func(t *testing.T) {
		rename := func(token, issue string) *httptest.ResponseRecorder {
			return send(token, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Renamed by " + token})
		}
		if own := rename(restricted, f.Seen.Issue); own.Code >= http.StatusMultipleChoices {
			t.Fatalf("%s renames SEEN's issue: %d %s, want it renamed", restricted, own.Code, own.Body.String())
		}
		if refused := rename(restricted, open.Issue); refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "PROJECT_SCOPE") {
			t.Errorf("%s renames OPEN's issue, a public project it does not list: %d %s, want 403 PROJECT_SCOPE", restricted, refused.Code, refused.Body.String())
		}
		if full := rename(outsider, open.Issue); full.Code >= http.StatusMultipleChoices {
			t.Errorf("%s renames OPEN's issue by its list (R-35): %d %s, want it renamed", outsider, full.Code, full.Body.String())
		}
	})

	t.Run("a restricted member's token asks of the projects it lists alone", func(t *testing.T) {
		ask := func(token, project string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "What is open?", "project": project})
		}
		public, missing := ask(restricted, open.Key), ask(restricted, "NOBODY")
		if public.Code != http.StatusNotFound || public.Code != missing.Code ||
			strings.ReplaceAll(public.Body.String(), open.Key, "<key>") != strings.ReplaceAll(missing.Body.String(), "NOBODY", "<key>") {
			t.Errorf("%s asks of OPEN, a public project it does not list: %d %s, and of a project nobody holds %d %s; want one 404",
				restricted, public.Code, public.Body.String(), missing.Code, missing.Body.String())
		}
		if own := ask(restricted, apitest.SightSeen); own.Code != http.StatusCreated {
			t.Errorf("%s asks of SEEN, the project it lists: %d %s, want it recorded", restricted, own.Code, own.Body.String())
		}
		if full := ask(outsider, open.Key); full.Code != http.StatusCreated {
			t.Errorf("%s asks of OPEN by its list: %d %s, want it recorded", outsider, full.Code, full.Body.String())
		}
	})

	t.Run("a restricted member's token creates nothing", func(t *testing.T) {
		const title = "Filed by SEEN's restricted token"
		for _, project := range []string{two.Key, apitest.SightSeen} {
			created := send(restricted, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "force": true})
			if code, _ := testserver.RefusalOf(t, created); created.Code != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
				t.Errorf("%s creates in %s: %d %s, want 403 %s", restricted, project, created.Code, created.Body.String(), apicode.RestrictedMember.Name())
			}
		}
		if made := f.Lookup(`select count(*)::text from issues where title = $1`, title); made != "0" {
			t.Errorf("%s's refused creates left %s issues titled %q, want none", restricted, made, title)
		}
	})

	t.Run("a rank neighbour", func(t *testing.T) {
		missingKey := apitest.SightHidden + "-1999999999"
		rank := func(token, neighbour string) *httptest.ResponseRecorder {
			return send(token, http.MethodPatch, "/api/v1/issues/"+f.Seen.Issue, map[string]any{"rank": map[string]any{"after": neighbour}})
		}
		hidden, missing := rank(outsider, f.Hidden.Issue), rank(outsider, missingKey)
		if hidden.Code != http.StatusBadRequest || hidden.Code != missing.Code ||
			strings.ReplaceAll(hidden.Body.String(), f.Hidden.Issue, "<key>") != strings.ReplaceAll(missing.Body.String(), missingKey, "<key>") {
			t.Errorf("a rank neighbour naming HIDDEN's issue by %s: %d %s, and an issue nobody holds %d %s; want one 400",
				outsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		if moved := rank(control, f.Hidden.Issue); moved.Code != http.StatusOK {
			t.Errorf("a rank neighbour naming HIDDEN's issue by %s, whose person sees HIDDEN: %d %s, want the move taken (200)", control, moved.Code, moved.Body.String())
		}
	})

	t.Run("a pointer's far end", func(t *testing.T) {
		issuePath := "/api/v1/issues/" + f.Seen.Issue
		premortem := apitest.DecodeBody[api.LensInvokedForTest](t, apitest.WantStatus(t, "invoke a pre-mortem on SEEN's issue", apitest.DispatchRequest(t, handler, http.MethodPost, issuePath+"/lenses",
			map[string]any{"on": "dispatch://" + f.Seen.Issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
		risk := apitest.DecodeBody[api.RiskWrittenForTest](t, apitest.WantStatus(t, "write a risk under it", apitest.DispatchRequest(t, handler, http.MethodPost, issuePath+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
		}, "alice"), http.StatusCreated))
		verification := f.Lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.Hidden.Issue)
		block := f.Lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
		hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
		point := func(token, to string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, issuePath+apitest.NodePath(risk.Address, "pointers"),
				map[string]any{"kind": graphstore.TuplePreventedBy, "action": core.PointerAppendForTest, "to": to})
		}
		hidden, missing := point(outsider, hiddenCheck), point(outsider, missingCheck)
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code ||
			strings.ReplaceAll(hidden.Body.String(), hiddenCheck, "<to>") != strings.ReplaceAll(missing.Body.String(), missingCheck, "<to>") {
			t.Errorf("HIDDEN's check as a far end by %s: %d %s, and an address nobody holds %d %s; want one 404",
				outsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		if seen := point(control, hiddenCheck); seen.Code == http.StatusNotFound {
			t.Errorf("HIDDEN's check as a far end by %s, whose person sees HIDDEN: %d %s, want it read past the 404 of an address nobody holds",
				control, seen.Code, seen.Body.String())
		}
	})

	t.Run("an approval request's 409", func(t *testing.T) {
		again := apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))
		request := func(token, document string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{})
		}
		for token, root := range map[string]string{control: hiddenSpecRoot, outsider: ""} {
			beside := f.file(t, apitest.SightSeen, hiddenSpecRoot, "Defines gale beside HIDDEN, for "+token, again).PrimaryArtifactID
			opened := request(token, beside)
			requireOpenedWithoutHidden(t, token, root, opened)
			ask := testserver.RequireFormRequestOpened(t, opened).Ask.ID
			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask, nil, apitest.SightOutsider)
			if read.Code != http.StatusOK || strings.Contains(read.Body.String(), apitest.SightHidden) {
				t.Errorf("the request by %s, as %s reads it: %d %s, want it without a word of HIDDEN", token, apitest.SightOutsider, read.Code, read.Body.String())
			}
		}
		inside := f.file(t, apitest.SightHidden, hiddenSpecRoot, "Defines gale inside HIDDEN", again).PrimaryArtifactID
		if named := request(control, inside); named.Code != http.StatusConflict || !strings.Contains(named.Body.String(), hiddenSpecRoot) {
			t.Errorf("the approval request of HIDDEN's own second definition by %s: %d %s, want a 409 that names %s",
				control, named.Code, named.Body.String(), hiddenSpecRoot)
		}
		document := f.file(t, apitest.SightSeen, openSpecRoot, "Defines gale beside OPEN", again).PrimaryArtifactID
		for token, sees := range map[string]bool{control: true, outsider: true, restricted: false} {
			if refused := request(token, document); refused.Code != http.StatusConflict || strings.Contains(refused.Body.String(), openProject) != sees {
				t.Errorf("the approval request of %s by %s: %d %s, want a 409 that names %s %t",
					document, token, refused.Code, refused.Body.String(), openSpecRoot, sees)
			}
		}
	})
}
