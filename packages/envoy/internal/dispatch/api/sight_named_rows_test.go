package api

// sight_named_rows_test.go holds each read and write that names rows beyond the one its path names
// to what its caller sees: a conversation's file, a far-end check, the references reads, the Legion
// read, the spec form, the issue walk the coverage read and the spec form share, the coverage read,
// the key checks of a rank neighbour and an exclude_issue, a status cascade and a result's check.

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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// TestTheConversationFileIsReadByWhoSeesItsSession: while HIDDEN is private, the file of HIDDEN's
// session's conversation answers sightOutsider with the 404 of a document nobody holds; once no
// project is private, it answers both sightOutsider and sightControl with itself, so the 404 is the
// file's sight and not a route that serves no conversation file. (While a project is private an
// open viewer reads a session's content only where the access package's content rule admits it,
// SessionContentClause, which this fixture's session, tied to no person, does not meet.)
func TestTheConversationFileIsReadByWhoSeesItsSession(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	path := "/api/v2/artifacts/" + f.hiddenFile
	hidden := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, sightOutsider)
	missing := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/artifacts/"+uuid.NewString(), nil, sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("GET %s as %s: %d %s, and a document nobody holds %d %s; want one 404", path, sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	f.hiddenNoLonger(t)
	for _, login := range []string{sightOutsider, sightControl} {
		if read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), f.hiddenFile) {
			t.Fatalf("GET %s as %s once no project is private: %d %s, want the file", path, login, read.Code, read.Body.String())
		}
	}
}

// TestAHiddenCheckAWriteNamesAnswersAsAMissingOne: the check k1 of HIDDEN's verification document,
// named as a risk's or a pointer's far end on SEEN's issue (pointerEnd, which both routes read
// their check through), answers a viewer that sees SEEN alone with the 404 of an address nobody
// holds, before the store's rule of projects could name it; named in a pre-mortem conversion's map
// (premortemChecks), it is absent for that viewer, as an address nobody holds is, with no owed
// index named; a viewer that sees HIDDEN, and a request that carries no viewer, read the check.
func TestAHiddenCheckAWriteNamesAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	verification := f.lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.hidden.issue)
	// The check k1's block, by the node id the routes read a block by: `<ref_key>#<block id>`.
	block := f.lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
	hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
	who := model.Actor{Kind: "user", ID: sightOutsider}
	resolve := func(viewer *model.Viewer, address string) error {
		ctx := context.Background()
		if viewer != nil {
			ctx = withHeldViewer(ctx, *viewer)
		}
		_, _, err := pointerEnd(ctx, f.rig.database.Pool, who, f.seen.issue, graphstore.TuplePreventedBy, address)
		return err
	}
	outsider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}
	hidden, missing := resolve(outsider, hiddenCheck), resolve(outsider, missingCheck)
	if hidden == nil || missing == nil || hidden.Error() != nodeNotFound(f.seen.issue, hiddenCheck).Error() ||
		missing.Error() != nodeNotFound(f.seen.issue, missingCheck).Error() {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees SEEN alone: %v; an address nobody holds: %v; want each the 404 of an address nobody holds", hidden, missing)
	}
	insider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}
	if err := resolve(insider, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees HIDDEN: %v, want the check", err)
	}
	if err := resolve(nil, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a request that carries no viewer: %v, want the check", err)
	}
	convert := func(viewer *model.Viewer) (map[string]premortemCheck, map[string]error) {
		ctx := withHeldViewer(context.Background(), *viewer)
		checks, owed, err := premortemChecks(ctx, f.rig.database.Pool, who, []PremortemEntry{{Checks: []string{hiddenCheck, missingCheck}}})
		if err != nil {
			t.Fatalf("read a pre-mortem map's checks: %v", err)
		}
		return checks, owed
	}
	if checks, owed := convert(outsider); len(checks) != 0 || len(owed) != 0 {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees SEEN alone: checks %v, owed %v; want both absent", checks, owed)
	}
	if checks, _ := convert(insider); checks[hiddenCheck].node.ID == "" {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees HIDDEN: checks %v, want the check", checks)
	}
}

// TestAReferencesReadOfASeenRowNamesNoHiddenRow: SEEN's issue holds comments citing HIDDEN's issue,
// HIDDEN's document and the file of HIDDEN's session's conversation, and SEEN's document a version
// citing HIDDEN's document and that file; the references reads of SEEN's issue and of SEEN's
// document, both versions, answer sightOutsider and sightRestricted nothing of HIDDEN's issue,
// document or file but the citing text itself, while sightControl, who sees HIDDEN, is answered
// HIDDEN's issue or document.
func TestAReferencesReadOfASeenRowNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	hiddenDocument := "dispatch://" + sightHidden + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, f.hidden.document)
	hiddenFile := "dispatch://agent/" + f.hiddenSession + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, f.hiddenFile)
	createReferenceAPIComment(t, handler, f.seen.issue, "dispatch://"+f.hidden.issue)
	createReferenceAPIComment(t, handler, f.seen.issue, hiddenDocument)
	createReferenceAPIComment(t, handler, f.seen.issue, hiddenFile)
	createProjectDocument(t, handler, sightSeen, "notes.md", "# Notes\n\nSEEN's notes cite "+hiddenDocument+" and "+hiddenFile+".\n")
	title := f.lookup(`select title from issues where key = $1`, f.hidden.issue)
	reads := []string{
		"/api/v1/issues/" + f.seen.issue + "/references", "/api/v2/issues/" + f.seen.issue + "/references",
		"/api/v1/artifacts/" + f.seen.document + "/references", "/api/v2/artifacts/" + f.seen.document + "/references?direction=out",
	}
	seenByControl := false
	for _, path := range reads {
		for _, login := range []string{sightOutsider, sightRestricted} {
			read := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
			body := strings.ReplaceAll(read.Body.String(), hiddenFile, "")
			if read.Code != http.StatusOK || strings.Contains(body, f.hidden.document) || strings.Contains(body, title) ||
				strings.Contains(body, f.hiddenFile) || strings.Contains(body, "HIDDEN.png") {
				t.Errorf("GET %s as %s: %d %.800s; want the references without HIDDEN's document %s, its issue %q or its session's file %s",
					path, login, read.Code, read.Body.String(), f.hidden.document, title, f.hiddenFile)
			}
		}
		control := dispatchRequest(t, handler, http.MethodGet, path, nil, sightControl)
		if strings.Contains(path, "/issues/") && (control.Code != http.StatusOK ||
			!strings.Contains(control.Body.String(), f.hidden.document) ||
			strings.Contains(control.Body.String(), f.hiddenFile)) {
			t.Errorf("GET %s as %s: %d %.800s; want HIDDEN's project document %s but not its conversation file %s",
				path, sightControl, control.Code, control.Body.String(), f.hidden.document, f.hiddenFile)
		}
		seenByControl = seenByControl || strings.Contains(control.Body.String(), f.hidden.document) || strings.Contains(control.Body.String(), title)
	}
	if !seenByControl {
		t.Fatal("no references read named HIDDEN's document or issue to a member who sees HIDDEN, so the reads above could not have shown a leak")
	}
}

// TestTheLegionReadOfASeenIssueNamesNoHiddenIssue: SEEN's daemon reports SEEN's issue blocked by
// HIDDEN's issue, by an issue of HIDDEN that no row holds, and by a key of no project at all, and
// waiting in a line it shares with HIDDEN's issue; the Legion read of SEEN's issue, v1 and the v2
// member, names sightOutsider and sightRestricted neither HIDDEN key and no place in the line, and
// keeps the key of no project, while sightControl, who sees HIDDEN, is named all three and its
// place.
func TestTheLegionReadOfASeenIssueNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	unheld, foreign := sightHidden+"-404", "NOPROJECT-7"
	daemon := newFakeLegionDaemon(t, handler, sightSeen)
	daemon.read(t, f.rig.database, fmt.Sprintf(`{"daemon":{"project":%[1]q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"admission":{"cap":1,"active":[],"waiting":[%[3]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[3]q,%[4]q,%[5]q]}]},
		"issues":{%[2]q:{"key":%[2]q,"phase":"implementing"}}}`,
		sightSeen, f.seen.issue, f.hidden.issue, unheld, foreign))
	for _, path := range []string{"/api/v1/issues/" + f.seen.issue + "/legion", "/api/v2/issues/" + f.seen.issue + "?include=legion"} {
		named := func(login string) []string {
			read := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
			if read.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: %d %s", path, login, read.Code, read.Body.String())
			}
			var blockers []string
			for _, key := range []string{f.hidden.issue, unheld, foreign} {
				if strings.Contains(read.Body.String(), key) {
					blockers = append(blockers, key)
				}
			}
			return blockers
		}
		if control := named(sightControl); !slices.Equal(control, []string{f.hidden.issue, unheld, foreign}) {
			t.Fatalf("GET %s as %s, who sees HIDDEN, names %v, want all three blockers", path, sightControl, control)
		}
		for _, login := range []string{sightOutsider, sightRestricted} {
			if blockers := named(login); !slices.Equal(blockers, []string{foreign}) {
				t.Errorf("GET %s as %s names %v, want only %s, the key of no project", path, login, blockers, foreign)
			}
		}
	}
	// The daemon's line holds HIDDEN's issue before SEEN's, so SEEN's issue is second in the whole
	// line and first in the line a viewer that does not see HIDDEN may read. Each viewer is given
	// its own place and its own length, and no caller loses the field.
	for _, held := range []struct {
		what          string
		viewer        *model.Viewer
		place, length int
	}{
		{"a viewer that sees every row", &model.Viewer{Open: true}, 2, 2},
		{"a viewer that sees HIDDEN", &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}, 2, 2},
		{"a viewer that sees SEEN alone", &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, 1, 1},
	} {
		state := &legionIssueState{WaitingLine: &legionIssueWaitingLine{Place: 2, Length: 2}}
		ctx := withHeldViewer(context.Background(), *held.viewer)
		if err := holdLegionIssueToSight(ctx, f.rig.database.Pool, f.seen.issue, []string{f.hidden.issue, f.seen.issue}, state); err != nil {
			t.Fatalf("hold the Legion state for %s: %v", held.what, err)
		}
		if state.WaitingLine == nil || state.WaitingLine.Place != held.place || state.WaitingLine.Length != held.length {
			t.Errorf("the Legion state of %s holds the waiting line %+v, want place %d of %d", held.what, state.WaitingLine, held.place, held.length)
		}
	}
	// The wait: an ask of HIDDEN's issue is a wait only for a viewer that sees HIDDEN, and an ask
	// id no ask holds is a wait for none of them, since a daemon names an ask Dispatch may have
	// dropped and a reader is told no more than it may read.
	hiddenAsk := f.lookup(`select id::text from asks where issue_key = $1 order by created_at limit 1`, f.hidden.issue)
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
		{"HIDDEN's ask for a viewer that sees HIDDEN", hiddenAsk, &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}, true},
		{"HIDDEN's ask for a viewer that sees SEEN alone", hiddenAsk, &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, false},
		{"an ask id no ask holds, for a viewer that sees SEEN alone", uuid.NewString(), &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, false},
	} {
		state := &legionIssueState{WaitingOn: &legionIssueWaitingOn{Ask: wait.ask}}
		ctx := withHeldViewer(context.Background(), *wait.viewer)
		if err := holdLegionIssueToSight(ctx, f.rig.database.Pool, f.seen.issue, nil, state); err != nil {
			t.Fatalf("hold the Legion state for %s: %v", wait.what, err)
		}
		if (state.WaitingOn != nil) != wait.kept {
			t.Errorf("the Legion state of %s holds a wait %t, want %t", wait.what, state.WaitingOn != nil, wait.kept)
		}
	}
}

// TestTheSpecFormNamesNoRootItsReaderMayNotRead: HIDDEN's issue is a spec root, and a SEEN issue
// stands under it with a spec of its own. The spec form of that SEEN document names the root to
// sightControl, who sees HIDDEN, and names no root to sightOutsider or sightRestricted, who do
// not, while each still reads the document's own texts: the judgment is every reader's and the
// answer is each reader's.
func TestTheSpecFormNamesNoRootItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: sightHidden + "-1"}), nil)
	handler := f.rig.handler
	if f.hidden.issue != sightHidden+"-1" {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s-1", f.hidden.issue, sightHidden)
	}
	under := createdIssue(t, "file SEEN's issue under HIDDEN's root", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Under a hidden root", "parent": f.hidden.issue, "force": true,
			"spec": "# Spec\n\n## Requirements\n\n- r1: the work is done.\n"}, "alice")).Key
	document := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
	if document == "x" {
		t.Fatalf("%s holds no spec document", under)
	}
	rootOf := func(login string) string {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/spec-form", nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("GET the spec form of %s as %s: %d %s", document, login, read.Code, read.Body.String())
		}
		if root := decodeBody[specFormRead](t, read).Root; root != nil {
			return *root
		}
		return ""
	}
	if control := rootOf(sightControl); control != f.hidden.issue {
		t.Fatalf("the spec form of %s as %s, who sees HIDDEN, names the root %q, want %s", document, sightControl, control, f.hidden.issue)
	}
	for _, login := range []string{sightOutsider, sightRestricted} {
		if root := rootOf(login); root != "" {
			t.Errorf("the spec form of %s as %s names the root %q, which stands in a project that member may not read", document, login, root)
		}
	}
}

// TestTheSpecFormTellsNoReaderATermOrFindingOfAHiddenIssue: HIDDEN's issue is a spec root whose
// approved terms.md defines gale, and a SEEN issue under it defines gale again in its spec. The
// spec form of that SEEN spec answers sightControl, who sees HIDDEN, the root's term of HIDDEN's
// issue and the finding that names it; it answers sightOutsider and sightRestricted no term, key
// or word of HIDDEN, and the same finding with words that say a document they may not read is the
// cause (specform.Finding.WithheldFrom), so the refusal they are told still has its finding. The
// approval request of that spec answers its 409 the same way (writeHandlerError), and the
// approval request of a SEEN spec that breaks no rule names the root and counts its term only for
// sightControl (requestApproval's summaryFor). The judgment's finding carries the issue of the
// definition it names (specform.Finding.Issue), and a finding is held by that issue, not by its
// words: of two findings whose words name no key, the one of HIDDEN's issue is withheld from a
// viewer that sees SEEN alone and its twin of SEEN's issue is not.
func TestTheSpecFormTellsNoReaderATermOrFindingOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	root := sightHidden + "-1"
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: root}), func(f *sightFixture) {
		// Before HIDDEN turns private, while every agent may write it.
		terms := uploadFormDocument(t, f.rig.handler, f.hidden.issue, "terms.md", termsMd(termLine("gale", "A strong wind.")))
		approveFormDocument(t, f.rig.handler, terms.ID)
	})
	if f.hidden.issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.hidden.issue, root)
	}
	handler := f.rig.handler
	under := createdIssue(t, "file SEEN's issue that defines gale again", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Defines gale again", "parent": root, "force": true,
			"spec": specWithTerms(termLine("gale", "A light wind."))}, "alice")).Key
	document := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
	if document == "x" {
		t.Fatalf("%s holds no spec document", under)
	}
	awaitSettled(t, f.rig.database, document)
	read := func(login string) (specFormRead, string) {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/spec-form", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET the spec form of %s as %s: %d %s", document, login, response.Code, response.Body.String())
		}
		return decodeBody[specFormRead](t, response), response.Body.String()
	}
	control, _ := read(sightControl)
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
			document, sightControl, terms, findings, root, control)
	}
	// The finding naming the root, as a reader who may not read HIDDEN is told it.
	var withheld specform.Finding
	for _, finding := range control.Findings {
		if strings.Contains(finding.Where+finding.Detail, root) {
			withheld = finding.Finding
			withheld.Issue = root
			withheld = withheld.WithheldFrom("you")
		}
	}
	for _, login := range []string{sightOutsider, sightRestricted} {
		told, body := read(login)
		if strings.Contains(body, sightHidden) {
			t.Errorf("the spec form of %s as %s names HIDDEN: %s", document, login, body)
		}
		if !told.RefusesApproval || told.FindingsTotal != control.FindingsTotal ||
			!slices.ContainsFunc(told.Findings, func(finding specFormFinding) bool { return finding.Finding == withheld }) {
			t.Errorf("the spec form of %s as %s: refuses %t, %d findings %+v; want the refusal and %d findings, one of them %+v",
				document, login, told.RefusesApproval, told.FindingsTotal, told.Findings, control.FindingsTotal, withheld)
		}
	}
	// The same text's approval request: its 409 names the root to a member who sees HIDDEN, and
	// to one who does not says that a document it may not read is the cause (writeHandlerError).
	for _, asked := range []struct {
		login string
		sees  bool
	}{{sightControl, true}, {sightOutsider, false}} {
		refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{}, asked.login)
		body := refused.Body.String()
		if refused.Code != http.StatusConflict || strings.Contains(body, sightHidden) != asked.sees || asked.sees == strings.Contains(body, withheld.Detail) {
			t.Errorf("the approval request of %s as %s: %d %s; want 409 SPEC_FORM naming %s %t, and the withheld detail otherwise",
				document, asked.login, refused.Code, body, root, asked.sees)
		}
	}
	// A SEEN spec under the root that breaks no rule is requested: the answer's spec_form names the
	// root and counts its term for a member who sees HIDDEN, and names no root and counts no term
	// for one who does not (requestApproval's summaryFor).
	for _, asked := range []struct {
		login string
		sees  bool
	}{{sightControl, true}, {sightOutsider, false}} {
		plain := createdIssue(t, "file a SEEN issue whose spec breaks no rule", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "Breaks no rule", "parent": root, "force": true,
				"spec": "# The Spec\n\nThe design of the written account.\n"}, "alice"))
		awaitSettled(t, f.rig.database, plain.PrimaryArtifactID)
		opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plain.PrimaryArtifactID+"/approval-requests", map[string]any{}, asked.login)
		read := requireFormRequestOpened(t, opened)
		if read.SpecForm == nil || (read.SpecForm.Root == root) != asked.sees || (read.SpecForm.Terms == 1) != asked.sees ||
			strings.Contains(opened.Body.String(), sightHidden) != asked.sees {
			t.Errorf("the approval request of %s as %s answers spec_form %+v: %s; want the root %s and its one term %t",
				plain.PrimaryArtifactID, asked.login, read.SpecForm, opened.Body.String(), root, asked.sees)
		}
	}
	form, err := f.rig.served.deps.SpecForm.specFormOf(context.Background(), f.rig.database.Pool,
		[]model.AskApprovalDocument{{ArtifactID: document, Name: "spec.md", Version: 1}}, specform.ActRequest)
	if err != nil {
		t.Fatalf("judge %s: %v", document, err)
	}
	refusal := form.refusal(specform.ActRequest)
	if refusal == nil {
		t.Fatalf("the judgment of %s refuses nothing, want its second definition of gale refused", document)
	}
	if !slices.ContainsFunc(refusal.findings, func(finding specFormFinding) bool { return finding.Issue == root }) {
		t.Fatalf("no finding of the judgment of %s carries the issue %s of the definition it names: %+v", document, root, refusal.findings)
	}
	quiet := func(issue string) specFormFinding {
		return specFormFinding{Document: "spec.md", ArtifactID: document, Version: 1, Finding: specform.Finding{
			Node: "gale", Kind: specform.KindDefinition, Where: "spec.md version 1",
			Detail: "another approved document already defines this term", Issue: issue,
		}}
	}
	for _, held := range []struct {
		what   string
		viewer model.Viewer
		sees   bool
	}{
		{"a viewer that sees HIDDEN", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}, true},
		{"a viewer that sees SEEN alone", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, false},
	} {
		ctx := withHeldViewer(context.Background(), held.viewer)
		summary, err := form.summaryFor(ctx, f.rig.database.Pool, document)
		if err != nil || summary == nil {
			t.Fatalf("the summary of %s for %s: %+v, %v", document, held.what, summary, err)
		}
		told, err := refusal.heldTo(ctx, f.rig.database.Pool)
		if err != nil {
			t.Fatalf("hold the refusal of %s for %s: %v", document, held.what, err)
		}
		naming := 0
		for _, finding := range told.findings {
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
		if len(told.findings) != len(refusal.findings) || held.sees == strings.Contains(told.Error(), withheld.Detail) {
			t.Errorf("for %s, the refusal holds %d of %d findings: %q; want each, the withheld words %t", held.what,
				len(told.findings), len(refusal.findings), told.Error(), !held.sees)
		}
		_, kept, _, err := specFormAnswerFor(ctx, f.rig.database.Pool, document, nil, []specFormFinding{quiet(root), quiet(under)}, specFormList{})
		if err != nil {
			t.Fatalf("hold two findings of %s for %s: %v", document, held.what, err)
		}
		want := []specFormFinding{quiet(root), quiet(under)}
		if !held.sees {
			want[0].Finding = want[0].WithheldFrom("you")
		}
		if !slices.Equal(kept, want) {
			t.Errorf("for %s, the findings whose words name no key are held as %+v, want %+v", held.what, kept, want)
		}
	}
}

// TestARestoredRequestsReasonNamesNoHiddenIssue: a SEEN spec under HIDDEN's root defines gale, and
// its approval request opens while HIDDEN's terms.md, which defines gale too, waits for approval.
// Once that terms.md is approved, the SEEN issue's close and reopen leave the request resolved, and
// its stored reason, which every reader of the SEEN issue reads, names no HIDDEN issue: it says
// that a document some readers of the request may not read is the cause (heldToAskReaders,
// askReaders), and never "you", since a full member who reads that document reads the reason too.
func TestARestoredRequestsReasonNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	root := sightHidden + "-1"
	var terms model.Artifact
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: root}), func(f *sightFixture) {
		// Before HIDDEN turns private, while every agent may write it; approved only below.
		terms = uploadFormDocument(t, f.rig.handler, f.hidden.issue, "terms.md", termsMd(termLine("gale", "A strong wind.")))
	})
	if f.hidden.issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.hidden.issue, root)
	}
	handler := f.rig.handler
	under := createdIssue(t, "file SEEN's issue that defines gale", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Defines gale", "parent": root, "force": true,
			"spec": specWithTerms(termLine("gale", "A light wind."))}, "alice"))
	awaitSettled(t, f.rig.database, under.PrimaryArtifactID)
	ask := requireFormRequestOpened(t, requestFormApproval(t, handler, under.PrimaryArtifactID, nil)).Ask.ID
	approveFormDocument(t, handler, terms.ID)
	closeIssue(t, handler, under.Key)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+under.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", under.Key, reopened.Code, reopened.Body.String())
	}
	got := readBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen = %s %#v, want resolved by the form, so its reason below could have shown a leak", ask, got.State, got.Resolution)
	}
	if reason := got.Resolution.Reason; strings.Contains(reason, sightHidden) || strings.Contains(reason, "you may not read") ||
		!strings.Contains(reason, "that "+askReaders+" may not read already defines this term") {
		t.Errorf("request %s's stored reason names HIDDEN, tells its reader \"you may not read\", or does not say that a document some of its readers may not read is the cause:\n%s", ask, reason)
	}
}

// TestAScopedReopenStoresAReasonNamingNothingOfItsTokensProject: a SEEN spec under HIDDEN's root
// defines gale, and its approval request opens while HIDDEN's terms.md, which defines gale too,
// waits for approval. Once that terms.md is approved and the SEEN issue closed, sightOutsider's
// token naming HIDDEN reopens the SEEN issue by its list (R-35), which leaves the request resolved
// by the form. The token's own holds see HIDDEN, the project it names (holdListedProject), but the
// stored reason, which every reader of the SEEN issue reads, is judged for the request's readers
// (heldToAskReaders), a reader of its own who sees SEEN alone: it names nothing of HIDDEN.
func TestAScopedReopenStoresAReasonNamingNothingOfItsTokensProject(t *testing.T) {
	t.Parallel()
	root := sightHidden + "-1"
	var terms model.Artifact
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: root}), func(f *sightFixture) {
		// Before HIDDEN turns private, while every agent may write it; approved only below.
		terms = uploadFormDocument(t, f.rig.handler, f.hidden.issue, "terms.md", termsMd(termLine("gale", "A strong wind.")))
	})
	if f.hidden.issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.hidden.issue, root)
	}
	handler := f.rig.handler
	under := createdIssue(t, "file SEEN's issue that defines gale", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Defines gale", "parent": root, "force": true,
			"spec": specWithTerms(termLine("gale", "A light wind."))}, "alice"))
	awaitSettled(t, f.rig.database, under.PrimaryArtifactID)
	ask := requireFormRequestOpened(t, requestFormApproval(t, handler, under.PrimaryArtifactID, nil)).Ask.ID
	approveFormDocument(t, handler, terms.ID)
	closeIssue(t, handler, under.Key)
	caller := newBrokerCaller(t)
	const token = "sightOutsider's token naming HIDDEN"
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Projects = sightOutsider, []string{sightHidden}
	f.rig.broker.Says(token, answer)
	request := caller.presenting(t, http.MethodPatch, "/api/v1/issues/"+under.Key, token, map[string]string{"status": "todo"})
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	reopened := httptest.NewRecorder()
	handler.ServeHTTP(reopened, request)
	if reopened.Code != http.StatusOK {
		t.Fatalf("%s reopens %s: status=%d body=%s", token, under.Key, reopened.Code, reopened.Body.String())
	}
	got := readBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen = %s %#v, want resolved by the form, so its reason below could have shown a leak", ask, got.State, got.Resolution)
	}
	if reason := got.Resolution.Reason; strings.Contains(reason, sightHidden) || strings.Contains(reason, "you may not read") ||
		!strings.Contains(reason, "that "+askReaders+" may not read already defines this term") {
		t.Errorf("request %s's stored reason, after %s's reopen, names HIDDEN, tells its reader \"you may not read\", or does not say that a document some of its readers may not read is the cause:\n%s", ask, token, reason)
	}
}

// TestAHiddenUnreadVersionIsNamedNowhere: HIDDEN's issue is a spec root whose approved terms
// document, named hidden-hearth-ledger.md, Dispatch cannot read (storeUnreadableVersion), and two
// SEEN specs under it each define a term, so the judgment of each refuses its definition with a
// finding of that document (rule unreadable, specform.UnreadListFinding), whose node is that
// document's name. A member on HIDDEN's list is told the name and HIDDEN-1 in the spec form read
// and the 409, which shows each answer below could show a leak; a full member who does not see
// HIDDEN is told neither, in the spec form read, in the 409 of an approval request, or in the
// stored reason of a request a reopen leaves resolved (specform.Finding.WithheldFrom), and each
// answer still says that a document its reader may not read is the cause.
func TestAHiddenUnreadVersionIsNamedNowhere(t *testing.T) {
	t.Parallel()
	root := sightHidden + "-1"
	const name = "hidden-hearth-ledger.md"
	var terms model.Artifact
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: root}), func(f *sightFixture) {
		// Before HIDDEN turns private, while every agent may write it.
		terms = uploadFormDocument(t, f.rig.handler, f.hidden.issue, "terms.md", termsMd(termLine("gale", "A strong wind.")))
		approveFormDocument(t, f.rig.handler, terms.ID)
	})
	if f.hidden.issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.hidden.issue, root)
	}
	// The root's terms document is found by its slug, so a name of its own changes nothing but what
	// a finding of it names.
	seedExec(t, f.rig.database, "name the root's terms document", `update artifacts set name = $2 where id = $1`, terms.ID, name)
	handler := f.rig.handler
	file := func(title, term string) model.Issue {
		issue := createdIssue(t, "file SEEN's issue that defines "+term, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": title, "parent": root, "force": true,
				"spec": specWithTerms(termLine(term, "A word of SEEN's own."))}, "alice"))
		awaitSettled(t, f.rig.database, issue.PrimaryArtifactID)
		return issue
	}
	// The first spec's request opens while the terms document reads, so its reopen is judged below.
	restored := file("Defines breeze", "breeze")
	ask := requireFormRequestOpened(t, requestFormApproval(t, handler, restored.PrimaryArtifactID, nil)).Ask.ID
	storeUnreadableVersion(t, f.rig.database, terms.ID, 1)
	requested := file("Defines squall", "squall")
	for _, asked := range []struct {
		login string
		sees  bool
	}{{sightControl, true}, {sightOutsider, false}} {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+requested.PrimaryArtifactID+"/spec-form", nil, asked.login)
		refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+requested.PrimaryArtifactID+"/approval-requests", map[string]any{}, asked.login)
		for _, answer := range []struct {
			what     string
			code     int
			response *httptest.ResponseRecorder
		}{{"the spec form read", http.StatusOK, read}, {"the approval request", http.StatusConflict, refused}} {
			body := answer.response.Body.String()
			names := strings.Contains(body, name) && strings.Contains(body, sightHidden)
			if answer.response.Code != answer.code || names != asked.sees ||
				(!asked.sees && (strings.Contains(body, name) || strings.Contains(body, sightHidden) || !strings.Contains(body, "that you may not read"))) {
				t.Errorf("%s of %s as %s: %d %s; want %d naming %s and %s %t, and otherwise a document that you may not read",
					answer.what, requested.PrimaryArtifactID, asked.login, answer.response.Code, body, answer.code, name, sightHidden, asked.sees)
			}
		}
	}
	closeIssue(t, handler, restored.Key)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+restored.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", restored.Key, reopened.Code, reopened.Body.String())
	}
	got := readBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "Dispatch did not open this approval request again") {
		t.Fatalf("request %s after the reopen = %s %#v, want resolved by the form, so its reason below could have shown a leak", ask, got.State, got.Resolution)
	}
	if reason := got.Resolution.Reason; strings.Contains(reason, name) || strings.Contains(reason, sightHidden) ||
		strings.Contains(reason, "you may not read") || !strings.Contains(reason, "that "+askReaders+" may not read") {
		t.Errorf("request %s's stored reason names %s or HIDDEN, tells its reader \"you may not read\", or does not say that a document some of its readers may not read is the cause:\n%s", ask, name, reason)
	}
}

// TestAHiddenTermLineDefinitionIsNamedNowhere: HIDDEN's root terms.md defines gale, and a SEEN
// spec under it names gale in a line of the term-line form under another heading, which is no
// definition but reads as a second one (specform's lineBreaks), so its finding names the place of
// HIDDEN's definition. A member on HIDDEN's list is told HIDDEN-1 in the spec form read and the 409;
// a full member who does not see HIDDEN is told neither HIDDEN-1 nor HIDDEN, and is told the line's
// own cause, that it has the form of a definition outside a heading Terms, with words that say a
// document it may not read defines the term (specform.Finding.WithheldFrom).
func TestAHiddenTermLineDefinitionIsNamedNowhere(t *testing.T) {
	t.Parallel()
	root := sightHidden + "-1"
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: root}), func(f *sightFixture) {
		// Before HIDDEN turns private, while every agent may write it.
		terms := uploadFormDocument(t, f.rig.handler, f.hidden.issue, "terms.md", termsMd(termLine("gale", "A strong wind.")))
		approveFormDocument(t, f.rig.handler, terms.ID)
	})
	if f.hidden.issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.hidden.issue, root)
	}
	handler := f.rig.handler
	glossary := createdIssue(t, "file SEEN's issue that names gale under Glossary", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Names gale under Glossary", "parent": root, "force": true,
			"spec": "# Spec\n\n## Glossary\n\n- " + termLine("gale", "A light wind.") + "\n"}, "alice"))
	awaitSettled(t, f.rig.database, glossary.PrimaryArtifactID)
	const lineCause = "This line has the form of a definition, but it is not under a heading Terms"
	for _, asked := range []struct {
		login string
		sees  bool
	}{{sightControl, true}, {sightOutsider, false}} {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+glossary.PrimaryArtifactID+"/spec-form", nil, asked.login)
		refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+glossary.PrimaryArtifactID+"/approval-requests", map[string]any{}, asked.login)
		for _, answer := range []struct {
			what     string
			code     int
			response *httptest.ResponseRecorder
		}{{"the spec form read", http.StatusOK, read}, {"the approval request", http.StatusConflict, refused}} {
			body := answer.response.Body.String()
			if answer.response.Code != answer.code || strings.Contains(body, root) != asked.sees || !strings.Contains(body, lineCause) ||
				(!asked.sees && (strings.Contains(body, sightHidden) || !strings.Contains(body, "that you may not read defines this term"))) {
				t.Errorf("%s of %s as %s: %d %s; want %d naming %s %t, the line's own cause, and otherwise a document that you may not read",
					answer.what, glossary.PrimaryArtifactID, asked.login, answer.response.Code, body, answer.code, root, asked.sees)
			}
		}
	}
}

// TestTheIssueWalkStopsBelowAHiddenIssue holds seenDescendants, the walk the coverage read holds
// its descendants with, to what the caller sees: under SEEN's issue stand a SEEN child,
// a HIDDEN child and a SEEN grandchild of that HIDDEN child. A viewer that sees both projects is
// answered all three; one that sees SEEN alone is answered the SEEN child alone, since the walk
// does not pass below the hidden one; and a request that carries no viewer is answered the walk's
// own answer, unheld.
func TestTheIssueWalkStopsBelowAHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	file := func(project, title, parent string) string {
		return createdIssue(t, "file "+title, dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": title, "parent": parent, "force": true}, "alice")).Key
	}
	seenChild := file(sightSeen, "A seen child", f.seen.issue)
	hiddenChild := file(sightHidden, "A hidden child", f.seen.issue)
	seenGrandchild := file(sightSeen, "A seen child of the hidden one", hiddenChild)
	whole := []string{f.hiddenChild, hiddenChild, seenChild, seenGrandchild}
	slices.Sort(whole)
	walk := func(viewer *model.Viewer) []string {
		ctx := context.Background()
		if viewer != nil {
			ctx = withHeldViewer(ctx, *viewer)
		}
		under, err := refs.IssueDescendants(ctx, f.rig.database.Pool, model.Actor{Kind: "user", ID: "alice"}, f.seen.issue)
		if err != nil {
			t.Fatalf("read the issues under %s: %v", f.seen.issue, err)
		}
		held, err := seenDescendants(ctx, f.rig.database.Pool, f.seen.issue, under)
		if err != nil {
			t.Fatalf("hold the issues under %s to the viewer: %v", f.seen.issue, err)
		}
		return held
	}
	if every := walk(nil); !slices.Equal(every, whole) {
		t.Fatalf("the walk for a request that carries no viewer = %v, want %v", every, whole)
	}
	both := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}
	if sees := walk(both); !slices.Equal(sees, whole) {
		t.Fatalf("the walk for a viewer that sees both projects = %v, want %v", sees, whole)
	}
	seenOnly := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}
	if sees := walk(seenOnly); !slices.Equal(sees, []string{seenChild}) {
		t.Fatalf("the walk for a viewer that sees SEEN alone = %v, want only %s: %s stands below %s",
			sees, seenChild, seenGrandchild, hiddenChild)
	}
}

// TestCoverageCountsNoCheckOfAHiddenChild: a check in HIDDEN's issue, a child of SEEN's, serves a
// requirement of SEEN's spec; the coverage of SEEN's issue counts it for sightControl, who sees
// HIDDEN, and for neither sightOutsider nor sightRestricted, who are told the requirement has no
// check.
func TestCoverageCountsNoCheckOfAHiddenChild(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	root := createdIssue(t, "file SEEN's covered issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Covered", "spec": twoRequirements}, "alice"))
	child := createdIssue(t, "file HIDDEN's child of SEEN's covered issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightHidden, "title": "A hidden child", "parent": root.Key, "force": true}, "alice")).Key
	uploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md",
		checkServing("k1", "dispatch://"+root.Key+"/spec#b-r1"))
	checksOf := func(login string) int {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+root.Key+"/coverage", nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("GET the coverage of %s as %s: %d %s", root.Key, login, read.Code, read.Body.String())
		}
		coverage := decodeBody[displaymodel.IssueCoverage](t, read)
		for _, requirement := range coverage.Requirements {
			if strings.HasSuffix(requirement.Ref, "#b-r1") {
				return requirement.Checks
			}
		}
		t.Fatalf("the coverage of %s as %s names no r1: %s", root.Key, login, read.Body.String())
		return 0
	}
	if control := checksOf(sightControl); control != 1 {
		t.Fatalf("the coverage of %s as %s, who sees HIDDEN, counts %d checks of r1, want the hidden child's one", root.Key, sightControl, control)
	}
	for _, login := range []string{sightOutsider, sightRestricted} {
		if checks := checksOf(login); checks != 0 {
			t.Errorf("the coverage of %s as %s counts %d checks of r1, want none: the only check is of a hidden child", root.Key, login, checks)
		}
	}
}

// TestAKeyCheckTellsNoHiddenIssueFromAMissingOne: on SEEN's issue and project, a rank neighbour and
// an exclude_issue naming HIDDEN's issue answer sightOutsider exactly as the same key of an issue
// nobody holds. sightControl, who sees HIDDEN, reaches that issue: the board order spans every
// project, so its move lands next to HIDDEN's issue (200), and the related read tells it the issue
// is of another project.
func TestAKeyCheckTellsNoHiddenIssueFromAMissingOne(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	missingKey := sightHidden + "-1999999999"
	rank := func(neighbour, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+f.seen.issue, map[string]any{"rank": map[string]any{"after": neighbour}}, login)
	}
	exclude := func(key, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/related?"+url.Values{
			"title": {"Seen work"}, "exclude_issue": {key},
		}.Encode(), nil, login)
	}
	for name, ask := range map[string]func(key, login string) *httptest.ResponseRecorder{"rank neighbour": rank, "exclude_issue": exclude} {
		hidden, missing := ask(f.hidden.issue, sightOutsider), ask(missingKey, sightOutsider)
		normalized := strings.ReplaceAll(hidden.Body.String(), f.hidden.issue, "<key>")
		if hidden.Code != http.StatusBadRequest || hidden.Code != missing.Code || normalized != strings.ReplaceAll(missing.Body.String(), missingKey, "<key>") {
			t.Errorf("a %s naming HIDDEN's issue as %s: %d %s, and an issue nobody holds %d %s; want one 400",
				name, sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
	}
	// Controls: a viewer that sees HIDDEN reaches its issue.
	if moved := rank(f.hidden.issue, sightControl); moved.Code != http.StatusOK {
		t.Errorf("a rank neighbour naming HIDDEN's issue as %s, who sees HIDDEN: %d %s, want the move taken (200)", sightControl, moved.Code, moved.Body.String())
	}
	if seen := exclude(f.hidden.issue, sightControl); !strings.Contains(seen.Body.String(), "project") || strings.Contains(seen.Body.String(), "not found") ||
		strings.Contains(seen.Body.String(), "does not exist") {
		t.Errorf("an exclude_issue naming HIDDEN's issue as %s, who sees HIDDEN: %d %s, want the other project's refusal", sightControl, seen.Code, seen.Body.String())
	}
}

// TestACascadeOfASeenIssueLeavesItsHiddenChildAlone: a dry run that moves SEEN's issue and its
// children names HIDDEN's child to sightControl, who sees HIDDEN, and not to sightOutsider; and
// sightOutsider's dry run and cascade are each taken (200), naming nothing of HIDDEN, and the
// cascade moves SEEN's issue to todo and leaves that child as it was.
func TestACascadeOfASeenIssueLeavesItsHiddenChildAlone(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler, path := fixture.rig.handler, "/api/v1/issues/"+fixture.seen.issue+"/status-change"
	status := func(key string) string { return fixture.lookup(`select status from issues where key = $1`, key) }
	dryRun := map[string]any{"status": "todo", "include_children": true, "dry_run": true}
	if seen := dispatchRequest(t, handler, http.MethodPost, path, dryRun, sightControl); !strings.Contains(seen.Body.String(), fixture.hiddenChild) {
		t.Fatalf("POST %s as %s, who sees HIDDEN: %d %s, want a plan naming %s", path, sightControl, seen.Code, seen.Body.String(), fixture.hiddenChild)
	}
	before := status(fixture.hiddenChild)
	if from := status(fixture.seen.issue); from == "todo" {
		t.Fatalf("%s is todo before the cascade, so no cascade could be seen to move it", fixture.seen.issue)
	}
	for _, body := range []map[string]any{dryRun, {"status": "todo", "include_children": true}} {
		answered := dispatchRequest(t, handler, http.MethodPost, path, body, sightOutsider)
		if answered.Code != http.StatusOK || strings.Contains(answered.Body.String(), sightHidden) {
			t.Errorf("POST %s %v as %s: %d %s, want 200 naming nothing of HIDDEN", path, body, sightOutsider, answered.Code, answered.Body.String())
		}
	}
	if moved := status(fixture.seen.issue); moved != "todo" {
		t.Errorf("%s's cascade left %s %s, want todo", sightOutsider, fixture.seen.issue, moved)
	}
	if after := status(fixture.hiddenChild); after != before {
		t.Fatalf("%s's cascade moved %s from %s to %s", sightOutsider, fixture.hiddenChild, before, after)
	}
}

// TestAResultOfASeenIssueResolvesNoHiddenAncestorsCheck: a result recorded on a SEEN issue whose
// parent is HIDDEN's issue, naming the check k1 of HIDDEN's Verification document, is refused to a
// credential that does not see HIDDEN with the answer of a check no row holds (400 UNKNOWN_CHECK),
// naming nothing of HIDDEN, and records nothing on HIDDEN's issue. Control: once no project is
// private, the same request records the result (201), so the refusal is HIDDEN's sight.
func TestAResultOfASeenIssueResolvesNoHiddenAncestorsCheck(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	child := createdIssue(t, "file SEEN's child of HIDDEN's issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Under a hidden parent", "parent": fixture.hidden.issue}, "alice")).Key
	results := func() string {
		return fixture.lookup(`select count(*)::text from check_results where issue_key = $1 or check_issue_key = $1`, fixture.hidden.issue)
	}
	before := results()
	recorded := recordResult(t, handler, child, resultBody("k1", "pass", headCommit, nil))
	if code, _ := refusalOf(t, recorded); recorded.Code != http.StatusBadRequest || code != apicode.UnknownCheck.Name() ||
		strings.Contains(recorded.Body.String(), sightHidden) {
		t.Errorf("a result on %s naming HIDDEN's check k1: %d %s, want 400 %s naming nothing of HIDDEN",
			child, recorded.Code, recorded.Body.String(), apicode.UnknownCheck.Name())
	}
	if after := results(); after != before {
		t.Fatalf("HIDDEN's issue holds %s results, %s before", after, before)
	}
	fixture.hiddenNoLonger(t)
	if taken := recordResult(t, handler, child, resultBody("k1", "pass", headCommit, nil)); taken.Code != http.StatusCreated {
		t.Errorf("the same result once no project is private: %d %s, want 201", taken.Code, taken.Body.String())
	}
}

// TestAProjectScopedTokensWriteMeetsEveryHoldOfWhatItsPersonReads: a named broker token's write,
// which the sight gate leaves to the project check (holdToSight, R-35), is held to what its person
// reads as the gate held it. sightRestricted's token naming SEEN, one of the two projects its
// person is listed on (SEEN and the public TWO), renames SEEN's issue and is refused OPEN's, a
// public project it does not list, as one outside its scope (403 PROJECT_SCOPE,
// withinProjectScope), while sightOutsider's token naming
// SEEN, a full member's, renames OPEN's issue by its list. The same restricted token's question of
// OPEN to the answerer (POST /api/v2/going-requests) is answered as a question of a project nobody
// holds, one 404, where its question of SEEN and the full member's token's question of OPEN are
// each recorded. Its creates, in TWO and in SEEN alike, are each answered 403 RESTRICTED_MEMBER
// and write nothing: an issue create names no row in its path (sightOpenOnly). And
// sightOutsider's token, whose person does not see HIDDEN, is told no more of HIDDEN's rows by its
// write's own holds than of rows nobody holds (the gate's read of its viewer, holdToSight): a rank
// neighbour naming HIDDEN's issue answers as a key nobody holds; HIDDEN's check as a pointer's far
// end answers as an address nobody holds; and the 409 of an approval request for a SEEN spec under
// HIDDEN's root names neither the root nor HIDDEN.
// sightControl's token naming HIDDEN, which its person is listed on, writes SEEN's rows by its list
// and sees HIDDEN: its move lands next to HIDDEN's issue on the request's one read of what it sees
// (one resolve, viewerAt), it reaches the store's rule of projects and it is named the root, so
// each answer above could show a leak. (A token naming SEEN does not see HIDDEN, whoever its
// person: a broker token sees the public projects and the private ones it lists, access.Resolve.)
func TestAProjectScopedTokensWriteMeetsEveryHoldOfWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	root := sightHidden + "-1"
	var open, two projectFixture
	statements := &statementCounter{}
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: root, tracer: statements}), func(f *sightFixture) {
		// Before HIDDEN turns private, while every agent may write it.
		terms := uploadFormDocument(t, f.rig.handler, f.hidden.issue, "terms.md", termsMd(termLine("gale", "A strong wind.")))
		approveFormDocument(t, f.rig.handler, terms.ID)
		open = seedProject(t, f.rig, "OPEN", "Open")
		// TWO is public and its list names sightRestricted too, so its person sees TWO, and the
		// token, which lists SEEN alone, would reach TWO were it read by its person's projects.
		two = seedProject(t, f.rig, "TWO", "Two")
		seedMember(t, f.rig.database, f.rig.deps, sightRestricted, "restricted", two.key)
	})
	if f.hidden.issue != root {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s", f.hidden.issue, root)
	}
	handler := f.rig.handler
	caller := newBrokerCaller(t)
	tokenOf := func(person, project string) string {
		name := person + "'s token naming " + project
		answer := liveNamedToken(caller.jkt)
		answer.Person, answer.Projects = person, []string{project}
		f.rig.broker.Says(name, answer)
		return name
	}
	send := func(token, method, path string, body any) *httptest.ResponseRecorder {
		request := caller.presenting(t, method, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	restricted, outsider, control := tokenOf(sightRestricted, sightSeen), tokenOf(sightOutsider, sightSeen), tokenOf(sightControl, sightHidden)

	t.Run("a restricted member's token writes the projects it lists alone", func(t *testing.T) {
		rename := func(token, issue string) *httptest.ResponseRecorder {
			return send(token, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Renamed by " + token})
		}
		if own := rename(restricted, f.seen.issue); own.Code >= http.StatusMultipleChoices {
			t.Fatalf("%s renames SEEN's issue: %d %s, want it renamed", restricted, own.Code, own.Body.String())
		}
		if refused := rename(restricted, open.issue); refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "PROJECT_SCOPE") {
			t.Errorf("%s renames OPEN's issue, a public project it does not list: %d %s, want 403 PROJECT_SCOPE", restricted, refused.Code, refused.Body.String())
		}
		if full := rename(outsider, open.issue); full.Code >= http.StatusMultipleChoices {
			t.Errorf("%s renames OPEN's issue by its list (R-35): %d %s, want it renamed", outsider, full.Code, full.Body.String())
		}
	})

	t.Run("a restricted member's token asks of the projects it lists alone", func(t *testing.T) {
		ask := func(token, project string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "What is open?", "project": project})
		}
		public, missing := ask(restricted, open.key), ask(restricted, "NOBODY")
		if public.Code != http.StatusNotFound || public.Code != missing.Code ||
			strings.ReplaceAll(public.Body.String(), open.key, "<key>") != strings.ReplaceAll(missing.Body.String(), "NOBODY", "<key>") {
			t.Errorf("%s asks of OPEN, a public project it does not list: %d %s, and of a project nobody holds %d %s; want one 404",
				restricted, public.Code, public.Body.String(), missing.Code, missing.Body.String())
		}
		if own := ask(restricted, sightSeen); own.Code != http.StatusCreated {
			t.Errorf("%s asks of SEEN, the project it lists: %d %s, want it recorded", restricted, own.Code, own.Body.String())
		}
		if full := ask(outsider, open.key); full.Code != http.StatusCreated {
			t.Errorf("%s asks of OPEN by its list: %d %s, want it recorded", outsider, full.Code, full.Body.String())
		}
	})

	t.Run("a restricted member's token creates nothing", func(t *testing.T) {
		// An issue create names no row in its path (sightOpenOnly), so the gate refuses every
		// restricted member, whatever project the body names. Behind it, the handler holds that
		// project to the token's list (access.Credential.Restricted) and to what the token sees.
		const title = "Filed by SEEN's restricted token"
		for _, project := range []string{two.key, sightSeen} {
			created := send(restricted, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "force": true})
			if code, _ := refusalOf(t, created); created.Code != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
				t.Errorf("%s creates in %s: %d %s, want 403 %s", restricted, project, created.Code, created.Body.String(), apicode.RestrictedMember.Name())
			}
		}
		if made := f.lookup(`select count(*)::text from issues where title = $1`, title); made != "0" {
			t.Errorf("%s's refused creates left %s issues titled %q, want none", restricted, made, title)
		}
	})

	t.Run("a rank neighbour", func(t *testing.T) {
		missingKey := sightHidden + "-1999999999"
		rank := func(token, neighbour string) *httptest.ResponseRecorder {
			return send(token, http.MethodPatch, "/api/v1/issues/"+f.seen.issue, map[string]any{"rank": map[string]any{"after": neighbour}})
		}
		hidden, missing := rank(outsider, f.hidden.issue), rank(outsider, missingKey)
		if hidden.Code != http.StatusBadRequest || hidden.Code != missing.Code ||
			strings.ReplaceAll(hidden.Body.String(), f.hidden.issue, "<key>") != strings.ReplaceAll(missing.Body.String(), missingKey, "<key>") {
			t.Errorf("a rank neighbour naming HIDDEN's issue by %s: %d %s, and an issue nobody holds %d %s; want one 400",
				outsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		// Control: the board order spans every project, so a token whose person sees HIDDEN
		// moves SEEN's issue next to HIDDEN's (200), on the request's one read of what it sees:
		// the gate's, which the move takes (viewerAt), not a second resolve.
		awaitBackgroundWrites(t, f.rig.served)
		since := statements.mark()
		moved := rank(control, f.hidden.issue)
		awaitBackgroundWrites(t, f.rig.served)
		if moved.Code != http.StatusOK {
			t.Errorf("a rank neighbour naming HIDDEN's issue by %s, whose person sees HIDDEN: %d %s, want the move taken (200)", control, moved.Code, moved.Body.String())
		}
		if resolves := statements.countResolves(since); resolves != 1 {
			t.Errorf("the move of %s by %s resolved what its caller sees %d times, want once (viewerAt)", f.seen.issue, control, resolves)
		}
	})

	t.Run("a pointer's far end", func(t *testing.T) {
		issuePath := "/api/v1/issues/" + f.seen.issue
		premortem := decodeBody[lensInvoked](t, wantStatus(t, "invoke a pre-mortem on SEEN's issue", dispatchRequest(t, handler, http.MethodPost, issuePath+"/lenses",
			map[string]any{"on": "dispatch://" + f.seen.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
		risk := decodeBody[riskWritten](t, wantStatus(t, "write a risk under it", dispatchRequest(t, handler, http.MethodPost, issuePath+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
		}, "alice"), http.StatusCreated))
		verification := f.lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.hidden.issue)
		block := f.lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
		hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
		point := func(token, to string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, issuePath+nodePath(risk.Address, "pointers"),
				map[string]any{"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": to})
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
		under := createdIssue(t, "file SEEN's issue that defines gale again", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "Defines gale again", "parent": root, "force": true,
				"spec": specWithTerms(termLine("gale", "A light wind."))}, "alice")).Key
		document := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
		awaitSettled(t, f.rig.database, document)
		request := func(token string) *httptest.ResponseRecorder {
			return send(token, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{})
		}
		if refused := request(outsider); refused.Code != http.StatusConflict || strings.Contains(refused.Body.String(), sightHidden) {
			t.Errorf("the approval request of %s by %s: %d %s, want a 409 that names neither %s nor HIDDEN",
				document, outsider, refused.Code, refused.Body.String(), root)
		}
		if named := request(control); named.Code != http.StatusConflict || !strings.Contains(named.Body.String(), root) {
			t.Errorf("the approval request of %s by %s, whose person sees HIDDEN: %d %s, want a 409 that names %s",
				document, control, named.Code, named.Body.String(), root)
		}
	})
}
