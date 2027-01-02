//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

func TestTheConversationFileIsReadByWhoSeesItsSession(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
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
	f := routedrives.NewSightFixture(t)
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
	f := routedrives.NewSightFixture(t)
	verification := f.Lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.Hidden.Issue)
	block := f.Lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
	hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
	who := model.Actor{Kind: "user", ID: apitest.SightOutsider}
	resolve := func(viewer *model.Viewer, address string) error {
		ctx, reader := context.Background(), who
		reader.Viewer = model.ServerViewer
		if viewer != nil {
			ctx = core.WithHeldViewerForTest(ctx, *viewer)
			reader.Viewer = viewer
		}
		_, _, err := nodes.PointerEndForTest(ctx, f.Rig.Database.Pool, reader, f.Seen.Issue, graphstore.TuplePreventedBy, address)
		return err
	}
	outsider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}
	hidden, missing := resolve(outsider, hiddenCheck), resolve(outsider, missingCheck)
	if hidden == nil || missing == nil || hidden.Error() != graphkit.NodeNotFoundForTest(f.Seen.Issue, hiddenCheck).Error() ||
		missing.Error() != graphkit.NodeNotFoundForTest(f.Seen.Issue, missingCheck).Error() {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees SEEN alone: %v; an address nobody holds: %v; want each the 404 of an address nobody holds", hidden, missing)
	}
	insider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen, apitest.SightHidden}}
	if err := resolve(insider, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees HIDDEN: %v, want the check", err)
	}
	if err := resolve(nil, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a request that carries no viewer: %v, want the check", err)
	}
	convert := func(viewer *model.Viewer) (map[string]documents.PremortemCheckForTest, map[string]error) {
		ctx, reader := core.WithHeldViewerForTest(context.Background(), *viewer), who
		reader.Viewer = viewer
		checks, owed, err := documents.PremortemChecksForTest(ctx, f.Rig.Database.Pool, reader, []documents.PremortemEntry{{Checks: []string{hiddenCheck, missingCheck}}}, nil)
		if err != nil {
			t.Fatalf("read a pre-mortem map's checks: %v", err)
		}
		return checks, owed
	}
	if checks, owed := convert(outsider); len(checks) != 0 || len(owed) != 0 {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees SEEN alone: checks %v, owed %v; want both absent", checks, owed)
	}
	if checks, _ := convert(insider); documents.PremortemCheckNodeOfForTest(checks[hiddenCheck]).ID == "" {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees HIDDEN: checks %v, want the check", checks)
	}
}

func TestAReferencesReadOfASeenRowNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	handler := f.Rig.Handler
	hiddenDocument := "dispatch://" + apitest.SightHidden + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, f.Hidden.Document)
	hiddenFile := "dispatch://agent/" + f.HiddenSession + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, f.HiddenFile)
	apitest.CreateReferenceAPIComment(t, handler, f.Seen.Issue, "dispatch://"+f.Hidden.Issue)
	apitest.CreateReferenceAPIComment(t, handler, f.Seen.Issue, hiddenDocument)
	apitest.CreateReferenceAPIComment(t, handler, f.Seen.Issue, hiddenFile)
	apitest.UploadDocument(t, handler, "/api/v1/projects/"+apitest.SightSeen, "notes.md", "# Notes\n\nSEEN's notes cite "+hiddenDocument+" and "+hiddenFile+".\n")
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

func TestTheFormsOfTheDecisionsAndChecksReadsAreHeldToWhoSeesTheIssue(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	caller := testserver.NewBrokerCaller(t)
	f.Rig.Broker.Says("reader", apitest.ReadOnlyToken(caller.Jkt))
	const missing = apitest.SightHidden + "-404"
	for _, form := range []struct{ path, holds string }{
		{"/api/v1/issues/%s/decisions?view=spec-marks", `"entries":[]`},
		{"/api/v2/issues/%s/decisions?view=spec-marks&include=entries", `"entries":[]`},
		{"/api/v2/issues/%s/decisions?include=entries", f.Hidden.Ask},
		{"/api/v1/issues/%s/results?results=standing&comparisons=none", f.Hidden.Result},
		{"/api/v2/issues/%s/checks?results=standing&comparisons=none", f.Hidden.Result},
		{"/api/v1/issues/%s/results?check=k1", f.Hidden.Result},
		{"/api/v2/issues/%s/checks?check=k1", f.Hidden.Result},
	} {
		read := func(key, login string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, fmt.Sprintf(form.path, key), nil, login)
		}
		hidden, absent := read(f.Hidden.Issue, apitest.SightOutsider), read(missing, apitest.SightOutsider)
		if hidden.Code != http.StatusNotFound || strings.ReplaceAll(hidden.Body.String(), f.Hidden.Issue, missing) != absent.Body.String() {
			t.Errorf("GET %s of %s as %s: %d %s, want the 404 of an issue nobody holds, %s",
				form.path, f.Hidden.Issue, apitest.SightOutsider, hidden.Code, hidden.Body.String(), absent.Body.String())
		}
		if entitled := read(f.Hidden.Issue, apitest.SightControl); entitled.Code != http.StatusOK || !strings.Contains(entitled.Body.String(), form.holds) {
			t.Errorf("GET %s of %s as %s, who sees HIDDEN: %d %s, want %s in the answer",
				form.path, f.Hidden.Issue, apitest.SightControl, entitled.Code, entitled.Body.String(), form.holds)
		}
		if reader := f.Rig.Serve(caller.Presenting(t, http.MethodGet, fmt.Sprintf(form.path, f.Seen.Issue), "reader", nil)); reader.Code != http.StatusOK {
			t.Errorf("GET %s of %s with a read-only token: %d %s, want 200", form.path, f.Seen.Issue, reader.Code, reader.Body.String())
		}
		if anonymous := read(f.Seen.Issue, ""); anonymous.Code != http.StatusUnauthorized {
			t.Errorf("GET %s of %s with no credential: %d %s, want 401", form.path, f.Seen.Issue, anonymous.Code, anonymous.Body.String())
		}
	}
}

func TestTheLegionReadOfASeenIssueNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	handler := f.Rig.Handler
	unheld, foreign := apitest.SightHidden+"-404", "NOPROJECT-7"
	daemon := apitest.NewFakeLegionDaemon(t, handler, apitest.SightSeen)
	daemon.Read(t, f.Rig.Database, fmt.Sprintf(`{"daemon":{"project":%[1]q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"admission":{"cap":1,"active":[],"waiting":[%[3]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[3]q,%[4]q,%[5]q]}]},
		"issues":{%[2]q:{"key":%[2]q,"phase":"implementing"}}}`,
		apitest.SightSeen, f.Seen.Issue, f.Hidden.Issue, unheld, foreign))
	path := "/api/v2/issues/" + f.Seen.Issue + "?include=legion"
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

func TestRetainedWaitReasonsRespectTheIssueReadersSight(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	project := apitest.BrokerTestProject
	issue := rig.Issue(t, project, "Visible work", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private work", nil)
	rig.MakePrivate(t)
	reason := "Waiting on dispatch://" + hidden
	const publicReason = "Waiting on a build result"
	const privateWaitID = "retained-private-reason"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legion/v1/issues/"+issue+"/record" || r.URL.Query().Get("view") != report.RetainedWaitsView ||
			r.Header.Get("Authorization") != "Bearer test-only-reader" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set(report.StateViewHeader, report.RetainedWaitsView)
		fmt.Fprintf(w, `{"key":%q,"waits":[
			{"id":%q,"task":"default","kind":"step","position":1,"attempt":2,"claim":"first-test-claim","waitingOn":%q,"declaredAt":"2027-01-01T22:00:00Z","wakeAt":"2027-01-01T23:00:00Z"},
			{"id":"retained-public-reason","task":"default","kind":"step","position":2,"attempt":3,"claim":"second-test-claim","waitingOn":%q,"declaredAt":"2027-01-01T22:00:00Z","wakeAt":"2027-01-01T23:00:00Z"}
		]}`, issue, privateWaitID, reason, publicReason)
	}))
	defer daemon.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte("test-only-reader"), 0o600); err != nil {
		t.Fatal(err)
	}
	api.ServerDepsForTest(rig.Served).LegionStateReaders = legion.StateReaders{TokenDir: dir, URLs: map[string]string{project: daemon.URL}}
	apitest.NameLegionDaemon(t, rig.Handler, project, daemon.URL)

	path := "/api/v2/issues/" + issue + "?include=legion"
	waitOf := func(what string, response *httptest.ResponseRecorder) legion.RetainedWait {
		t.Helper()
		apitest.RequireTaken(t, what, response, http.StatusOK)
		var live struct {
			Waits []legion.RetainedWait `json:"retained_waits"`
		}
		if err := json.Unmarshal(apitest.LegionOfIssue(t, what, response.Body.Bytes()), &live); err != nil {
			t.Fatal(err)
		}
		if len(live.Waits) != 2 || live.Waits[0].ID != privateWaitID || live.Waits[0].Attempt != 2 || live.Waits[1].WaitingOn != publicReason {
			t.Fatalf("%s: waits = %+v; want both attempts and the unchanged public reason", what, live.Waits)
		}
		return live.Waits[0]
	}
	owner := waitOf("authorized reader", rig.AsPerson(t, http.MethodGet, path, nil))
	if owner.WaitingOn != reason {
		t.Fatalf("authorized reason = %q, want %q", owner.WaitingOn, reason)
	}
	restricted := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	got := waitOf("restricted reader", restricted)
	if strings.Contains(restricted.Body.String(), hidden) || got.WaitingOn == "" {
		t.Fatalf("restricted read exposes the hidden address or gives the retained wait no explanation: %s", restricted.Body)
	}
}

func TestTheSpecFormNamesNoRootItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: apitest.SightHidden + "-1"}), nil)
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
		if root := apitest.DecodeBody[documents.SpecFormReadForTest](t, read).Root; root != nil {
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

func TestTheSpecFormTellsNoReaderATermOrFindingOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms := testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
	handler := f.Rig.Handler
	under := apitest.CreatedIssue(t, "file SEEN's issue that defines gale again", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Defines gale again", "parent": root, "force": true,
			"spec": apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))}, "alice")).Key
	document := f.Lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
	if document == "x" {
		t.Fatalf("%s holds no spec document", under)
	}
	testserver.AwaitSettled(t, f.Rig.Database, document)
	read := func(login string) (documents.SpecFormReadForTest, string) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/spec-form", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET the spec form of %s as %s: %d %s", document, login, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[documents.SpecFormReadForTest](t, response), response.Body.String()
	}
	control, _ := read(apitest.SightControl)
	terms, findings := 0, 0
	for _, term := range control.Terms {
		if term.Issue == root {
			terms++
		}
	}
	for _, finding := range control.Findings {
		if strings.Contains(finding.Where+finding.Detail, root) {
			findings++
		}
	}
	if terms != 1 || findings != 1 {
		t.Fatalf("the spec form of %s as %s, who sees HIDDEN, names %d terms and %d findings of %s, want one of each, so the reads below could not have shown a leak: %+v",
			document, apitest.SightControl, terms, findings, root, control)
	}
	var withheld specform.Finding
	for _, finding := range control.Findings {
		if strings.Contains(finding.Where+finding.Detail, root) {
			withheld = finding.Finding
			withheld.Issue = root
			withheld = withheld.WithheldFrom("you")
		}
	}
	for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
		told, body := read(login)
		if strings.Contains(body, apitest.SightHidden) {
			t.Errorf("the spec form of %s as %s names HIDDEN: %s", document, login, body)
		}
		if !told.RefusesApproval || told.FindingsTotal != control.FindingsTotal ||
			!slices.ContainsFunc(told.Findings, func(finding core.SpecFormFindingForTest) bool { return finding.Finding == withheld }) {
			t.Errorf("the spec form of %s as %s: refuses %t, %d findings %+v; want the refusal and %d findings, one of them %+v",
				document, login, told.RefusesApproval, told.FindingsTotal, told.Findings, control.FindingsTotal, withheld)
		}
	}
	for _, asked := range []struct {
		login string
		sees  bool
	}{{apitest.SightControl, true}, {apitest.SightOutsider, false}} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{}, asked.login)
		body := refused.Body.String()
		if refused.Code != http.StatusConflict || strings.Contains(body, apitest.SightHidden) != asked.sees || asked.sees == strings.Contains(body, withheld.Detail) {
			t.Errorf("the approval request of %s as %s: %d %s; want 409 SPEC_FORM naming %s %t, and the withheld detail otherwise",
				document, asked.login, refused.Code, body, root, asked.sees)
		}
	}
	for _, asked := range []struct {
		login string
		sees  bool
	}{{apitest.SightControl, true}, {apitest.SightOutsider, false}} {
		plain := apitest.CreatedIssue(t, "file a SEEN issue whose spec breaks no rule", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "title": "Breaks no rule", "parent": root, "force": true,
				"spec": "# The Spec\n\nThe design of the written account.\n"}, "alice"))
		testserver.AwaitSettled(t, f.Rig.Database, plain.PrimaryArtifactID)
		opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plain.PrimaryArtifactID+"/approval-requests", map[string]any{}, asked.login)
		read := testserver.RequireFormRequestOpened(t, opened)
		if read.SpecForm == nil || (read.SpecForm.Root == root) != asked.sees || (read.SpecForm.Terms == 1) != asked.sees ||
			strings.Contains(opened.Body.String(), apitest.SightHidden) != asked.sees {
			t.Errorf("the approval request of %s as %s answers spec_form %+v: %s; want the root %s and its one term %t",
				plain.PrimaryArtifactID, asked.login, read.SpecForm, opened.Body.String(), root, asked.sees)
		}
	}
	form, err := core.SpecFormSpecFormOfForTest(api.ServerDepsForTest(f.Rig.Served).SpecForm, context.Background(), f.Rig.Database.Pool, conversationkit.TermsUnheld(),
		[]model.AskApprovalDocument{{ArtifactID: document, Name: "spec.md", Version: 1}}, specform.ActRequest)
	if err != nil {
		t.Fatalf("judge %s: %v", document, err)
	}
	refusal := core.SpecFormResultRefusalForTest(form, specform.ActRequest)
	if refusal == nil {
		t.Fatalf("the judgment of %s refuses nothing, want its second definition of gale refused", document)
	}
	if !slices.ContainsFunc(core.SpecFormRefusalFindingsForTest(refusal), func(finding core.SpecFormFindingForTest) bool { return finding.Issue == root }) {
		t.Fatalf("no finding of the judgment of %s carries the issue %s of the definition it names: %+v", document, root, core.SpecFormRefusalFindingsForTest(refusal))
	}
	quiet := func(issue string) core.SpecFormFindingForTest {
		return core.SpecFormFindingForTest{Document: "spec.md", ArtifactID: document, Version: 1, Finding: specform.Finding{
			Node: "gale", Kind: specform.KindDefinition, Where: "spec.md version 1",
			Detail: "another approved document already defines this term", Issue: issue,
		}}
	}
	for _, held := range []struct {
		what   string
		viewer model.Viewer
		sees   bool
	}{
		{"a viewer that sees HIDDEN", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen, apitest.SightHidden}}, true},
		{"a viewer that sees SEEN alone", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}, false},
	} {
		ctx := core.WithHeldViewerForTest(context.Background(), held.viewer)
		summary, err := core.SpecFormResultSummaryForForTest(form, ctx, f.Rig.Database.Pool, document)
		if err != nil || summary == nil {
			t.Fatalf("the summary of %s for %s: %+v, %v", document, held.what, summary, err)
		}
		told, err := core.SpecFormRefusalHeldToForTest(refusal, ctx, f.Rig.Database.Pool)
		if err != nil {
			t.Fatalf("hold the refusal of %s for %s: %v", document, held.what, err)
		}
		naming := 0
		for _, finding := range core.SpecFormRefusalFindingsForTest(told) {
			if strings.Contains(finding.Where+finding.Detail, root) {
				naming++
			}
		}
		named := []bool{summary.Root == root, summary.Terms == 1, naming == 1, strings.Contains(told.Error(), root)}
		for index, says := range named {
			if says != held.sees {
				t.Errorf("for %s, the summary (root %q, %d terms) and the refusal (%d findings naming %s, %q): name %d of the root, its term and its finding is %t, want %t",
					held.what, summary.Root, summary.Terms, naming, root, told.Error(), index, says, held.sees)
			}
		}
		if len(core.SpecFormRefusalFindingsForTest(told)) != len(core.SpecFormRefusalFindingsForTest(refusal)) || held.sees == strings.Contains(told.Error(), withheld.Detail) {
			t.Errorf("for %s, the refusal holds %d of %d findings: %q; want each, the withheld words %t", held.what,
				len(core.SpecFormRefusalFindingsForTest(told)), len(core.SpecFormRefusalFindingsForTest(refusal)), told.Error(), !held.sees)
		}
		_, kept, _, err := core.SpecFormAnswerForForTest(ctx, f.Rig.Database.Pool, document, nil, []core.SpecFormFindingForTest{quiet(root), quiet(under)}, core.SpecFormListForTest{})
		if err != nil {
			t.Fatalf("hold two findings of %s for %s: %v", document, held.what, err)
		}
		want := []core.SpecFormFindingForTest{quiet(root), quiet(under)}
		if !held.sees {
			want[0].Finding = want[0].WithheldFrom("you")
		}
		if !slices.Equal(kept, want) {
			t.Errorf("for %s, the findings whose words name no key are held as %+v, want %+v", held.what, kept, want)
		}
	}
}

func galeUnderHiddensRoot(t *testing.T) (f *routedrives.SightFixture, root string) {
	t.Helper()
	root = apitest.SightHidden + "-1"
	f = routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms := testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
	return f, root
}

func seenSpecUnder(t *testing.T, f *routedrives.SightFixture, root, title, spec string) string {
	t.Helper()
	issue := apitest.CreatedIssue(t, "file a SEEN issue under HIDDEN's root", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": title, "parent": root, "force": true, "spec": spec}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, issue.PrimaryArtifactID)
	return issue.PrimaryArtifactID
}

func approvalRequester(t *testing.T, f *routedrives.SightFixture) func(path, key, project string) *httptest.ResponseRecorder {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	return func(path, key, project string) *httptest.ResponseRecorder {
		token := "sightControl's token naming " + project
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Person, answer.Projects = apitest.SightControl, []string{project}
		f.Rig.Broker.Says(token, answer)
		request := caller.Presenting(t, http.MethodPost, path, token, map[string]any{})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
}

func TestAKeyedRepeatOfAnApprovalRequestTellsItsFormToAReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	f, root := galeUnderHiddensRoot(t)
	send := approvalRequester(t, f)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/artifacts/" + seenSpecUnder(t, f, root, "Asked for on "+version, "# The Spec\n\nThe design of the written account.\n") + "/approval-requests"
			key := uuid.NewString()
			first := send(path, key, apitest.SightHidden)
			opened := testserver.RequireFormRequestOpened(t, first)
			if apitest.Replayed(first) || opened.SpecForm == nil || opened.SpecForm.Root != root || opened.SpecForm.Terms != 1 {
				t.Fatalf("the first request (replayed %t) answers spec_form %+v, want the root %s and its one term", apitest.Replayed(first), opened.SpecForm, root)
			}
			if again := send(path, key, apitest.SightHidden); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("the repeat by the token naming HIDDEN (replayed %t) answers\n  %s\nwant the first answer\n  %s",
					apitest.Replayed(again), again.Body.String(), first.Body.String())
			}
			repeat := send(path, key, apitest.SightSeen)
			held := testserver.RequireFormRequestOpened(t, repeat)
			if !apitest.Replayed(repeat) || held.Ask.ID != opened.Ask.ID {
				t.Fatalf("the repeat by the token naming SEEN (replayed %t) answers the ask %s, want a replay of %s", apitest.Replayed(repeat), held.Ask.ID, opened.Ask.ID)
			}
			if held.SpecForm != nil || strings.Contains(repeat.Body.String(), root) {
				t.Errorf("the repeat by the token naming SEEN answers spec_form %+v, want none and nothing of the root %s: %s", held.SpecForm, root, repeat.Body.String())
			}
		})
	}
}

func TestARestoredRequestsReasonNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	var terms model.Artifact
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms = testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
	handler := f.Rig.Handler
	under := apitest.CreatedIssue(t, "file SEEN's issue that defines gale", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Defines gale", "parent": root, "force": true,
			"spec": apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, under.PrimaryArtifactID)
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, handler, under.PrimaryArtifactID, nil)).Ask.ID
	apitest.ApproveFormDocument(t, handler, terms.ID)
	apitest.CloseIssue(t, handler, under.Key)
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+under.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", under.Key, reopened.Code, reopened.Body.String())
	}
	got := testserver.ReadBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen = %s %#v, want resolved by the form, so its reason below could have shown a leak", ask, got.State, got.Resolution)
	}
	if reason := got.Resolution.Reason; strings.Contains(reason, apitest.SightHidden) || strings.Contains(reason, "you may not read") ||
		!strings.Contains(reason, "that "+core.AskReadersForTest+" may not read already defines this term") {
		t.Errorf("request %s's stored reason names HIDDEN, tells its reader \"you may not read\", or does not say that a document some of its readers may not read is the cause:\n%s", ask, reason)
	}
}

func TestAScopedReopenStoresAReasonNamingNothingOfItsTokensProject(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	var terms model.Artifact
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms = testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
	handler := f.Rig.Handler
	under := apitest.CreatedIssue(t, "file SEEN's issue that defines gale", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Defines gale", "parent": root, "force": true,
			"spec": apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, under.PrimaryArtifactID)
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, handler, under.PrimaryArtifactID, nil)).Ask.ID
	apitest.ApproveFormDocument(t, handler, terms.ID)
	apitest.CloseIssue(t, handler, under.Key)
	caller := testserver.NewBrokerCaller(t)
	const token = "sightOutsider's token naming HIDDEN"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = apitest.SightOutsider, []string{apitest.SightHidden}
	f.Rig.Broker.Says(token, answer)
	request := caller.Presenting(t, http.MethodPatch, "/api/v1/issues/"+under.Key, token, map[string]string{"status": "todo"})
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	reopened := httptest.NewRecorder()
	handler.ServeHTTP(reopened, request)
	if reopened.Code != http.StatusOK {
		t.Fatalf("%s reopens %s: status=%d body=%s", token, under.Key, reopened.Code, reopened.Body.String())
	}
	got := testserver.ReadBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen = %s %#v, want resolved by the form, so its reason below could have shown a leak", ask, got.State, got.Resolution)
	}
	if reason := got.Resolution.Reason; strings.Contains(reason, apitest.SightHidden) || strings.Contains(reason, "you may not read") ||
		!strings.Contains(reason, "that "+core.AskReadersForTest+" may not read already defines this term") {
		t.Errorf("request %s's stored reason, after %s's reopen, names HIDDEN, tells its reader \"you may not read\", or does not say that a document some of its readers may not read is the cause:\n%s", ask, token, reason)
	}
}

func TestAHiddenUnreadVersionIsNamedNowhere(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	const name = "hidden-hearth-ledger.md"
	var terms model.Artifact
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms = testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
	apitest.SeedExec(t, f.Rig.Database, "name the root's terms document", `update artifacts set name = $2 where id = $1`, terms.ID, name)
	handler := f.Rig.Handler
	file := func(title, term string) model.Issue {
		issue := apitest.CreatedIssue(t, "file SEEN's issue that defines "+term, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "title": title, "parent": root, "force": true,
				"spec": apitest.SpecWithTerms(apitest.TermLine(term, "A word of SEEN's own."))}, "alice"))
		testserver.AwaitSettled(t, f.Rig.Database, issue.PrimaryArtifactID)
		return issue
	}
	restored := file("Defines breeze", "breeze")
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, handler, restored.PrimaryArtifactID, nil)).Ask.ID
	apitest.StoreUnreadableVersion(t, f.Rig.Database, terms.ID, 1)
	requested := file("Defines squall", "squall")
	for _, asked := range []struct {
		login string
		sees  bool
	}{{apitest.SightControl, true}, {apitest.SightOutsider, false}} {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+requested.PrimaryArtifactID+"/spec-form", nil, asked.login)
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+requested.PrimaryArtifactID+"/approval-requests", map[string]any{}, asked.login)
		for _, answer := range []struct {
			what     string
			code     int
			response *httptest.ResponseRecorder
		}{{"the spec form read", http.StatusOK, read}, {"the approval request", http.StatusConflict, refused}} {
			body := answer.response.Body.String()
			names := strings.Contains(body, name) && strings.Contains(body, apitest.SightHidden)
			if answer.response.Code != answer.code || names != asked.sees ||
				(!asked.sees && (strings.Contains(body, name) || strings.Contains(body, apitest.SightHidden) || !strings.Contains(body, "that you may not read"))) {
				t.Errorf("%s of %s as %s: %d %s; want %d naming %s and %s %t, and otherwise a document that you may not read",
					answer.what, requested.PrimaryArtifactID, asked.login, answer.response.Code, body, answer.code, name, apitest.SightHidden, asked.sees)
			}
		}
	}
	apitest.CloseIssue(t, handler, restored.Key)
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+restored.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", restored.Key, reopened.Code, reopened.Body.String())
	}
	got := testserver.ReadBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen = %s %#v, want resolved by the form, so its reason below could have shown a leak", ask, got.State, got.Resolution)
	}
	if reason := got.Resolution.Reason; strings.Contains(reason, name) || strings.Contains(reason, apitest.SightHidden) ||
		strings.Contains(reason, "you may not read") || !strings.Contains(reason, "that "+core.AskReadersForTest+" may not read") {
		t.Errorf("request %s's stored reason names %s or HIDDEN, tells its reader \"you may not read\", or does not say that a document some of its readers may not read is the cause:\n%s", ask, name, reason)
	}
}

func TestAHiddenTermLineDefinitionIsNamedNowhere(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms := testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
	handler := f.Rig.Handler
	glossary := apitest.CreatedIssue(t, "file SEEN's issue that names gale under Glossary", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Names gale under Glossary", "parent": root, "force": true,
			"spec": "# Spec\n\n## Glossary\n\n- " + apitest.TermLine("gale", "A light wind.") + "\n"}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, glossary.PrimaryArtifactID)
	const lineCause = "This line has the form of a definition, but it is not under a heading Terms"
	for _, asked := range []struct {
		login string
		sees  bool
	}{{apitest.SightControl, true}, {apitest.SightOutsider, false}} {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+glossary.PrimaryArtifactID+"/spec-form", nil, asked.login)
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+glossary.PrimaryArtifactID+"/approval-requests", map[string]any{}, asked.login)
		for _, answer := range []struct {
			what     string
			code     int
			response *httptest.ResponseRecorder
		}{{"the spec form read", http.StatusOK, read}, {"the approval request", http.StatusConflict, refused}} {
			body := answer.response.Body.String()
			if answer.response.Code != answer.code || strings.Contains(body, root) != asked.sees || !strings.Contains(body, lineCause) ||
				(!asked.sees && (strings.Contains(body, apitest.SightHidden) || !strings.Contains(body, "that you may not read defines this term"))) {
				t.Errorf("%s of %s as %s: %d %s; want %d naming %s %t, the line's own cause, and otherwise a document that you may not read",
					answer.what, glossary.PrimaryArtifactID, asked.login, answer.response.Code, body, answer.code, root, asked.sees)
			}
		}
	}
}

func TestTheIssueWalkStopsBelowAHiddenIssue(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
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
		ctx := context.Background()
		if viewer != nil {
			ctx = core.WithHeldViewerForTest(ctx, *viewer)
		}
		under, err := refs.IssueDescendants(ctx, f.Rig.Database.Pool, model.Actor{Kind: "user", ID: "alice"}, f.Seen.Issue)
		if err != nil {
			t.Fatalf("read the issues under %s: %v", f.Seen.Issue, err)
		}
		held, err := documentkit.SeenDescendantsForTest(ctx, f.Rig.Database.Pool, f.Seen.Issue, under)
		if err != nil {
			t.Fatalf("hold the issues under %s to the viewer: %v", f.Seen.Issue, err)
		}
		return held
	}
	if every := walk(nil); !slices.Equal(every, whole) {
		t.Fatalf("the walk for a request that carries no viewer = %v, want %v", every, whole)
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
	f := routedrives.NewSightFixture(t)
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
	f := routedrives.NewSightFixture(t)
	handler := f.Rig.Handler
	missingKey := apitest.SightHidden + "-1999999999"
	rank := func(neighbour, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+f.Seen.Issue, map[string]any{"rank": map[string]any{"after": neighbour}}, login)
	}
	exclude := func(key, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/"+apitest.SightSeen+"/related-searches", map[string]any{
			"title": "Seen work", "exclude_issue": key,
		}, login)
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
	fixture := routedrives.NewSightFixture(t)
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
	fixture := routedrives.NewSightFixture(t)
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
	root := apitest.SightHidden + "-1"
	var open, two apitest.ProjectFixture
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms := testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
		open = testserver.SeedProject(t, f.Rig, "OPEN", "Open")
		two = testserver.SeedProject(t, f.Rig, "TWO", "Two")
		testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightRestricted, "restricted", two.Key)
	})
	if f.Hidden.Issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.Hidden.Issue, root)
	}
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
		premortem := apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.WantStatus(t, "invoke a pre-mortem on SEEN's issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+f.Seen.Issue+"/lenses",
			map[string]any{"on": "dispatch://" + f.Seen.Issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
		risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, apitest.WantStatus(t, "write a risk under it", apitest.DispatchRequest(t, handler, http.MethodPost, issuePath+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
		}, "alice"), http.StatusCreated))
		verification := f.Lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.Hidden.Issue)
		block := f.Lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
		hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
		point := func(token, to string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, issuePath+apitest.NodePath(risk.Address, "pointers"),
				map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": to})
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
		under := apitest.CreatedIssue(t, "file SEEN's issue that defines gale again", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "title": "Defines gale again", "parent": root, "force": true,
				"spec": apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))}, "alice")).Key
		document := f.Lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
		testserver.AwaitSettled(t, f.Rig.Database, document)
		request := func(token string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{})
		}
		if refused := request(outsider); refused.Code != http.StatusConflict || strings.Contains(refused.Body.String(), apitest.SightHidden) {
			t.Errorf("the approval request of %s by %s: %d %s, want a 409 that names neither %s nor HIDDEN",
				document, outsider, refused.Code, refused.Body.String(), root)
		}
		if named := request(control); named.Code != http.StatusConflict || !strings.Contains(named.Body.String(), root) {
			t.Errorf("the approval request of %s by %s, whose person sees HIDDEN: %d %s, want a 409 that names %s",
				document, control, named.Code, named.Body.String(), root)
		}
	})
}
