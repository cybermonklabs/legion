package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sightRefsNobody is an issue key no project holds: the address of a node nobody holds, which the
// tests below read beside each of HIDDEN's.
const sightRefsNobody = "NOBODY-1"

// seedHiddenRefsReads writes into HIDDEN, before HIDDEN turns private, what the reads of the
// reference graph read at HIDDEN's values beyond what seedHiddenReads writes: a lens alice invokes
// on HIDDEN's issue, its verdict and its finding naming HIDDEN, which the lens reads list and
// alice's page lists. The references reads list the edge of seedHiddenReads' comment on HIDDEN's
// issue, which names HIDDEN's document.
func seedHiddenRefsReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	invokeSightLens(t, tour.handler, f.hidden.issue, "HIDDEN's trade-off holds.", "")
}

// invokeSightLens is alice's lens on issue, its verdict and its one finding words, triggered by the
// lens at trigger where trigger is not empty.
func invokeSightLens(t *testing.T, handler http.Handler, issue, words, trigger string) lensInvoked {
	t.Helper()
	body := map[string]any{"on": "dispatch://" + issue, "kind": "trade-off", "verdict": words, "findings": []string{words}}
	if trigger != "" {
		body["triggered_by"] = trigger
	}
	invoked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", body, brokerTestPerson)
	if invoked.Code != http.StatusCreated {
		t.Fatalf("invoke a lens on %s: %d %s", issue, invoked.Code, invoked.Body.String())
	}
	return decodeBody[lensInvoked](t, invoked)
}

// refsDocumentRef is the dispatch:// address of of's project document.
func (f *sightFixture) refsDocumentRef(of projectFixture) string {
	return "dispatch://" + of.key + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, of.document)
}

// refsNamingComment is the first comment on of's issue whose text starts with a dispatch://
// address, which seedHiddenReads writes on HIDDEN's, and x where there is none.
func (f *sightFixture) refsNamingComment(of projectFixture) string {
	return f.lookup(`select id::text from comments where issue_key = $1 and body like 'dispatch://%' order by created_at limit 1`, of.issue)
}

// refsShortID is id written short, its first eight characters, as a reference writes an item's id
// short; an id shorter than that is answered as it is.
func refsShortID(id string) string {
	if len(id) < 8 {
		return id
	}
	return id[:8]
}

// refsQueries are the calls the mounted walk sends each read of the reference graph at of's values
// beside the keys sightQueryValue fills: the backlinks and the links of the issue, the backlinks
// of the project document and the links of the comment naming it, the question map of the document
// and of each item on the issue, the targets of all of them in one read with a short id among
// them, the lenses on the issue and on the document, and alice's nodes, who wrote HIDDEN's rows.
// Every other row has none.
func (f *sightFixture) refsQueries(route apiRoute, of projectFixture) []url.Values {
	if route.Method != http.MethodGet {
		return nil
	}
	issue, document := "dispatch://"+of.issue, f.refsDocumentRef(of)
	switch route.Pattern {
	case "/api/v1/references", "/api/v2/references":
		return []url.Values{{"to": {issue}}, {"from": {issue}}, {"to": {document}}, {"from": {issue + "/comment/" + f.refsNamingComment(of)}}}
	case "/api/v1/references/questions":
		return []url.Values{
			{"kind": {"artifact"}, "id": {of.document}}, {"kind": {"ask"}, "id": {of.ask}},
			{"kind": {"comment"}, "id": {of.comment}}, {"kind": {"message"}, "id": {of.message}},
		}
	case "/api/v1/reference-targets", "/api/v2/reference-targets":
		return []url.Values{{"ref": {
			issue, document, issue + "/ask/" + of.ask, issue + "/comment/" + of.comment, issue + "/comment/" + refsShortID(of.comment),
		}}}
	case "/api/v1/lenses", "/api/v2/lenses":
		return []url.Values{{"on": {issue}}, {"on": {document}}}
	case "/api/v2/nodes":
		return []url.Values{{"person": {brokerTestPerson}}}
	}
	return nil
}

// refsEchoes are the values the answers to route's refsQueries repeat in another form than the one
// sent: a references read answers a node nobody holds 404 naming it by the id its address reads
// as, the issue's key, the document's ref_key or the comment's uuid, so a walk that holds an
// answer to what it sent takes these out of it too (heldMarkers).
func (f *sightFixture) refsEchoes(route apiRoute, of projectFixture) []string {
	switch route.Pattern {
	case "/api/v1/references", "/api/v2/references":
		return []string{of.issue, f.lookup(`select ref_key from artifacts where id::text = $1`, of.document), f.refsNamingComment(of)}
	}
	return nil
}

// refsPathValue is the login the page of a person's nodes is read at: alice's, who wrote HIDDEN's
// rows (seedProject, seedHiddenReads, seedHiddenRefsReads), so sightControl's page reads them and
// every other viewer's reads none of them.
func (f *sightFixture) refsPathValue(route apiRoute, wildcard string, _ projectFixture) (string, bool) {
	if route.Pattern == "/api/v1/people/{login}/nodes" && wildcard == "login" {
		return brokerTestPerson, true
	}
	return "", false
}

// requireReadAlike fails unless hidden, a read naming HIDDEN's rows, answers what nobodys, the same
// read naming rows nobody holds, answers, once each value nobody holds is read as the HIDDEN value
// written before it in written (pairs of a HIDDEN value and the value nobody holds, the longer
// first): the same status and the same body.
func requireReadAlike(t *testing.T, name string, hidden, nobodys *httptest.ResponseRecorder, written ...string) {
	t.Helper()
	want := nobodys.Body.String()
	for at := 0; at+1 < len(written); at += 2 {
		want = strings.ReplaceAll(want, written[at+1], written[at])
	}
	if hidden.Code != nobodys.Code || hidden.Body.String() != want {
		t.Errorf("%s: %d %s, want what the same read of rows nobody holds answers: %d %s", name, hidden.Code, hidden.Body.String(), nobodys.Code, want)
	}
}

// sightEdgeIDs is the id of the far end of each edge a references read answered 200, from its
// edges (GET /api/v1/references) or its items (GET /api/v2/references).
func sightEdgeIDs(t *testing.T, name string, response *httptest.ResponseRecorder) []string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s, want 200", name, response.Code, response.Body.String())
	}
	type edge struct {
		Node struct {
			ID string `json:"id"`
		} `json:"node"`
	}
	var read struct {
		Edges []edge `json:"edges"`
		Items []edge `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("%s: decode %s: %v", name, response.Body.String(), err)
	}
	var ids []string
	for _, edge := range slices.Concat(read.Edges, read.Items) {
		ids = append(ids, edge.Node.ID)
	}
	return ids
}

// TestAReferenceReadAnswersAHiddenNodeAsOneNobodyHolds drives the reads of the reference graph at
// HIDDEN's rows: both references reads of HIDDEN's issue, its document and a comment of it, the
// question map of its items and its document, and both reference-targets reads of them, a short id
// among them. sightRestricted and sightOutsider are answered each read as the same read of a row
// nobody holds is answered, and sightControl reads each row. Then the nodes of SEEN that link to
// HIDDEN's, and that HIDDEN's link to: a comment on SEEN's issue naming HIDDEN's issue, and SEEN's
// issue, which HIDDEN's child issue names its parent. Their edges to HIDDEN reach sightControl alone.
func TestAReferenceReadAnswersAHiddenNodeAsOneNobodyHolds(t *testing.T) {
	t.Parallel()
	var naming, linking string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		naming = createReferenceAPIComment(t, f.rig.handler, f.hidden.issue, f.refsDocumentRef(f.hidden)).ID
		linking = createReferenceAPIComment(t, f.rig.handler, f.seen.issue, "Waits on dispatch://"+f.hidden.issue+".").ID
	})
	get := func(path string, query url.Values, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodGet, path+"?"+query.Encode(), nil, login)
	}
	slug := f.lookup(`select slug from artifacts where id::text = $1`, f.hidden.document)
	const nobodysSlug = "nobodys-notes-md"
	nobodysComment, nobodysDocument := uuid.NewString(), uuid.NewString()
	issue, nobodysIssue := "dispatch://"+f.hidden.issue, "dispatch://"+sightRefsNobody
	document, nobodysDocumentRef := f.refsDocumentRef(f.hidden), "dispatch://"+sightHidden+"/artifact/"+nobodysSlug
	seen := "dispatch://" + f.seen.issue
	targets := url.Values{"ref": {seen, issue, document, issue + "/comment/" + f.hidden.comment, issue + "/comment/" + refsShortID(f.hidden.comment)}}
	nobodysTargets := url.Values{"ref": {seen, nobodysIssue, nobodysDocumentRef, nobodysIssue + "/comment/" + nobodysComment,
		nobodysIssue + "/comment/" + refsShortID(nobodysComment)}}
	question := func(kind, id string) url.Values { return url.Values{"kind": {kind}, "id": {id}} }
	for _, login := range []string{sightRestricted, sightOutsider} {
		for _, path := range []string{"/api/v1/references", "/api/v2/references"} {
			for _, direction := range []string{"to", "from"} {
				requireNobodysAnswer(t, login+": "+path+" "+direction+" HIDDEN's issue",
					get(path, url.Values{direction: {issue}}, login), get(path, url.Values{direction: {nobodysIssue}}, login),
					f.hidden.issue, sightRefsNobody)
			}
			requireNobodysAnswer(t, login+": "+path+" to HIDDEN's document",
				get(path, url.Values{"to": {document}}, login), get(path, url.Values{"to": {nobodysDocumentRef}}, login), slug, nobodysSlug)
			requireNobodysAnswer(t, login+": "+path+" from HIDDEN's comment naming its document",
				get(path, url.Values{"from": {issue + "/comment/" + naming}}, login),
				get(path, url.Values{"from": {issue + "/comment/" + nobodysComment}}, login), naming, nobodysComment)
			for name, read := range map[string]url.Values{
				"from SEEN's comment naming HIDDEN's issue":   {"from": {seen + "/comment/" + linking}},
				"to SEEN's issue, which HIDDEN's child names": {"to": {seen}},
			} {
				if ids := sightEdgeIDs(t, login+": "+path+" "+name, get(path, read, login)); slices.Contains(ids, f.hidden.issue) || slices.Contains(ids, f.hiddenChild) {
					t.Errorf("%s: %s %s lists an edge to HIDDEN's issue: %v", login, path, name, ids)
				}
			}
		}
		for _, item := range []struct{ kind, id string }{{"comment", f.hidden.comment}, {"ask", f.hidden.ask}} {
			requireNobodysAnswer(t, login+": the question map of HIDDEN's "+item.kind,
				get("/api/v1/references/questions", question(item.kind, item.id), login),
				get("/api/v1/references/questions", question(item.kind, nobodysComment), login), item.id, nobodysComment)
		}
		requireReadAlike(t, login+": the question map of HIDDEN's document",
			get("/api/v1/references/questions", question("artifact", f.hidden.document), login),
			get("/api/v1/references/questions", question("artifact", nobodysDocument), login), f.hidden.document, nobodysDocument)
		for _, path := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
			requireReadAlike(t, login+": "+path+" of HIDDEN's rows beside SEEN's issue",
				get(path, targets, login), get(path, nobodysTargets, login),
				f.hidden.comment, nobodysComment, refsShortID(f.hidden.comment), refsShortID(nobodysComment),
				f.hidden.issue, sightRefsNobody, slug, nobodysSlug)
		}
	}

	for _, path := range []string{"/api/v1/references", "/api/v2/references"} {
		if ids := sightEdgeIDs(t, sightControl+": "+path+" from SEEN's comment", get(path, url.Values{"from": {seen + "/comment/" + linking}}, sightControl)); !slices.Contains(ids, f.hidden.issue) {
			t.Errorf("%s: %s from SEEN's comment naming HIDDEN's issue lists %v, want HIDDEN's issue", sightControl, path, ids)
		}
		if ids := sightEdgeIDs(t, sightControl+": "+path+" to SEEN's issue", get(path, url.Values{"to": {seen}}, sightControl)); !slices.Contains(ids, f.hiddenChild) {
			t.Errorf("%s: %s to SEEN's issue lists %v, want HIDDEN's child %s", sightControl, path, ids, f.hiddenChild)
		}
		// The comment cites the document from its first block, so the edge's far end is that block
		// (comment/<id>#<block id>), not the comment itself.
		ids := sightEdgeIDs(t, sightControl+": "+path+" to HIDDEN's document", get(path, url.Values{"to": {document}}, sightControl))
		if !slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(id, "comment/"+naming+"#") }) {
			t.Errorf("%s: %s to HIDDEN's document lists %v, want a block of the comment naming it, %s", sightControl, path, ids, naming)
		}
	}
	if read := get("/api/v1/references/questions", question("comment", f.hidden.comment), sightControl); read.Code != http.StatusOK {
		t.Errorf("%s: the question map of HIDDEN's comment: %d %s, want 200", sightControl, read.Code, read.Body.String())
	}
	for _, path := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		if read := get(path, targets, sightControl); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "A remark on "+sightHidden) {
			t.Errorf("%s: %s of HIDDEN's rows: %d %s, want HIDDEN's comment named", sightControl, path, read.Code, read.Body.String())
		}
	}
}

// TestTheLensReadHoldsAHiddenViewerToWhatItSees drives both lens reads: sightRestricted and
// sightOutsider are answered the lenses on HIDDEN's issue, and the whole chain of HIDDEN's lens, as
// the same read of a node nobody holds is answered, and sightControl reads them. On SEEN's issue
// stand two lenses, the second triggered by the first, and the second is moved into HIDDEN, a lens
// of another project in a chain of SEEN's, a shape no route writes: the lenses on SEEN's issue
// answer sightRestricted and sightOutsider the first alone, with no trigger naming the second, and
// sightControl both.
func TestTheLensReadHoldsAHiddenViewerToWhatItSees(t *testing.T) {
	t.Parallel()
	var hidden, first, second lensInvoked
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		hidden = invokeSightLens(t, f.rig.handler, f.hidden.issue, "HIDDEN's trade-off holds.", "")
		first = invokeSightLens(t, f.rig.handler, f.seen.issue, "SEEN's first trade-off holds.", "")
		second = invokeSightLens(t, f.rig.handler, f.seen.issue, "SEEN's second trade-off holds.", first.Address)
	})
	seedExec(t, f.rig.database, "move the second lens on SEEN's issue into HIDDEN",
		`update graph_nodes set project_key = $1 where kind = 'lens' and id = $2`, sightHidden, second.ID)
	get := func(path string, query url.Values, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodGet, path+"?"+query.Encode(), nil, login)
	}
	nobodysLens := uuid.NewString()
	issue, seen := "dispatch://"+f.hidden.issue, "dispatch://"+f.seen.issue
	for _, login := range []string{sightRestricted, sightOutsider} {
		for _, path := range []string{"/api/v1/lenses", "/api/v2/lenses"} {
			requireNobodysAnswer(t, login+": "+path+" on HIDDEN's issue",
				get(path, url.Values{"on": {issue}}, login), get(path, url.Values{"on": {"dispatch://" + sightRefsNobody}}, login),
				f.hidden.issue, sightRefsNobody)
			read := get(path, url.Values{"on": {seen}}, login)
			if body := read.Body.String(); read.Code != http.StatusOK || !strings.Contains(body, first.Address) || strings.Contains(body, second.Address) {
				t.Errorf("%s: %s on SEEN's issue: %d %s, want %s and nothing of %s", login, path, read.Code, body, first.Address, second.Address)
			}
		}
		requireNobodysAnswer(t, login+": the chain of HIDDEN's lens",
			get("/api/v2/lenses", url.Values{"chain": {hidden.Address}}, login),
			get("/api/v2/lenses", url.Values{"chain": {"dispatch://lens/" + nobodysLens}}, login), hidden.ID, nobodysLens)
	}
	for _, path := range []string{"/api/v1/lenses", "/api/v2/lenses"} {
		if read := get(path, url.Values{"on": {issue}}, sightControl); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), hidden.Address) {
			t.Errorf("%s: %s on HIDDEN's issue: %d %s, want %s", sightControl, path, read.Code, read.Body.String(), hidden.Address)
		}
		read := get(path, url.Values{"on": {seen}}, sightControl)
		if body := read.Body.String(); read.Code != http.StatusOK || !strings.Contains(body, first.Address) || !strings.Contains(body, second.Address) {
			t.Errorf("%s: %s on SEEN's issue: %d %s, want %s and %s", sightControl, path, read.Code, body, first.Address, second.Address)
		}
	}
}

// TestThePersonPageHoldsAHiddenViewerToWhatItSees drives both reads of a person's nodes: alice's
// comment on HIDDEN's issue is on her page for sightControl alone. A person who wrote on SEEN's
// issue and is now a restricted member listed on HIDDEN alone is a person of no project
// sightRestricted sees: her page answers sightRestricted what a login nobody holds answers, though
// sightRestricted sees the comment, and answers sightOutsider and sightControl, who see every person,
// that comment.
func TestThePersonPageHoldsAHiddenViewerToWhatItSees(t *testing.T) {
	t.Parallel()
	const former, nobody = "former@example.com", "nobody-at-all@example.com"
	var hiddenComment, formerComment string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		hiddenComment = createReferenceAPIComment(t, f.rig.handler, f.hidden.issue, "Alice's remark on HIDDEN.").ID
		seedMember(t, f.rig.database, f.rig.deps, former, "full", "")
		written := dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments",
			map[string]string{"body": "A remark on SEEN by a member since narrowed."}, former)
		if written.Code != http.StatusCreated {
			t.Fatalf("comment on SEEN's issue as %s: %d %s", former, written.Code, written.Body.String())
		}
		formerComment = decodeBody[model.Comment](t, written).ID
	})
	seedMember(t, f.rig.database, f.rig.deps, former, "restricted", sightHidden)
	get := func(target, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
	}
	page := func(person string) string { return "/api/v1/people/" + url.PathEscape(person) + "/nodes" }
	nodes := func(person string) string { return "/api/v2/nodes?" + url.Values{"person": {person}}.Encode() }
	for _, login := range []string{sightRestricted, sightOutsider} {
		for _, target := range []string{page(brokerTestPerson), nodes(brokerTestPerson)} {
			if read := get(target, login); strings.Contains(read.Body.String(), hiddenComment) || strings.Contains(read.Body.String(), sightHidden) {
				t.Errorf("%s: %s: %d %s, want nothing of HIDDEN", login, target, read.Code, read.Body.String())
			}
		}
	}
	for _, target := range []string{page(brokerTestPerson), nodes(brokerTestPerson)} {
		if read := get(target, sightControl); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), hiddenComment) {
			t.Errorf("%s: %s: %d %s, want alice's comment on HIDDEN, %s", sightControl, target, read.Code, read.Body.String(), hiddenComment)
		}
	}
	for _, read := range []struct{ narrowed, nobodys string }{{page(former), page(nobody)}, {nodes(former), nodes(nobody)}} {
		requireReadAlike(t, sightRestricted+": "+read.narrowed, get(read.narrowed, sightRestricted), get(read.nobodys, sightRestricted))
	}
	for _, login := range []string{sightOutsider, sightControl} {
		if read := get(page(former), login); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), formerComment) {
			t.Errorf("%s: %s: %d %s, want the comment on SEEN, %s", login, page(former), read.Code, read.Body.String(), formerComment)
		}
	}
}

// TestABacklinkCountCountsNoEdgeFromANodeTheViewerDoesNotSee drives the counts the issue read and
// the ask read carry. A comment on HIDDEN's issue names an issue of SEEN filed for the test and the
// open ask on it. Rows of SEEN that every viewer sees may name the issue too, so each count is read
// against sightControl's:
// while HIDDEN is private, sightRestricted and sightOutsider are answered one fewer than
// sightControl for each count - the issue's in both versions of the issue read, its open ask's in
// that read, and the ask's in the ask read - the comment's edge being the one. Once HIDDEN is public
// (hiddenNoLonger) the outsider is answered the control's counts.
func TestABacklinkCountCountsNoEdgeFromANodeTheViewerDoesNotSee(t *testing.T) {
	t.Parallel()
	var cited, citedAsk string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		cited = createdIssue(t, "file SEEN's issue a HIDDEN comment names", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "Named from another project", "force": true})).Key
		citedAsk = seededID(t, f.rig, "ask", "/api/v1/issues/"+cited+"/asks", map[string]any{"question": "Which way for the named issue?"})
		createReferenceAPIComment(t, f.rig.handler, f.hidden.issue, "Waits on dispatch://"+cited+" and dispatch://"+cited+"/ask/"+citedAsk+".")
	})
	names := []string{"the v1 issue read's count", "the v2 issue read's count", "the v1 issue read's open ask's count", "the ask read's count"}
	counts := func(login string) []int {
		t.Helper()
		read := func(path string) *httptest.ResponseRecorder {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s: %d %s, want 200", login, path, response.Code, response.Body.String())
			}
			return response
		}
		given := func(count *int) int {
			if count == nil {
				return -1
			}
			return *count
		}
		v1 := decodeBody[struct {
			Count    *int `json:"referenced_by_count"`
			OpenAsks []struct {
				ID    string `json:"id"`
				Count *int   `json:"referenced_by_count"`
			} `json:"open_asks"`
		}](t, read("/api/v1/issues/"+cited))
		openAsk := -1
		for _, ask := range v1.OpenAsks {
			if ask.ID == citedAsk {
				openAsk = given(ask.Count)
			}
		}
		v2 := decodeBody[struct {
			Count *int `json:"referenced_by_count"`
		}](t, read("/api/v2/issues/"+cited+"?include=referenced_by_count"))
		ask := decodeBody[struct {
			Ask struct {
				Count *int `json:"referenced_by_count"`
			} `json:"ask"`
		}](t, read("/api/v1/asks/"+citedAsk))
		return []int{given(v1.Count), given(v2.Count), openAsk, given(ask.Ask.Count)}
	}
	control := counts(sightControl)
	for index, count := range control {
		if count < 1 {
			t.Fatalf("%s: %s is %d, want the edge of the comment on HIDDEN's issue", sightControl, names[index], count)
		}
	}
	for _, login := range []string{sightRestricted, sightOutsider} {
		for index, count := range counts(login) {
			if count != control[index]-1 {
				t.Errorf("%s: %s is %d while HIDDEN is private, want %d: the control's %d less the comment on HIDDEN's issue",
					login, names[index], count, control[index]-1, control[index])
			}
		}
	}
	f.hiddenNoLonger(t)
	if got := counts(sightOutsider); !slices.Equal(got, control) {
		t.Errorf("with HIDDEN public %s is counted %v, want the control's %v", sightOutsider, got, control)
	}
}

// TestAWriterOfASeenNodeThatIsAHiddenSessionAnswersBlank drives the writers the reads of the
// reference graph answer. HIDDEN's session writes a comment on SEEN's issue and invokes a lens on
// that issue, each a node of SEEN every viewer reads. sightRestricted and sightOutsider, who do not
// see that session, read the comment through both references reads and both reference-targets
// reads, and the lens through both lens reads, and no answer names the session: the comment's
// made_by and changed_by, the target's author and the lens's author answer blank, and each row
// stays. sightControl reads the session as each writer.
func TestAWriterOfASeenNodeThatIsAHiddenSessionAnswersBlank(t *testing.T) {
	t.Parallel()
	var comment, lens string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		session := map[string]any{"kind": "session", "id": f.hiddenSession}
		written := bearerRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments",
			map[string]any{"body": "A remark on SEEN by another project's session.", "actor": session})
		if written.Code != http.StatusCreated {
			t.Fatalf("comment on SEEN's issue as HIDDEN's session: %d %s", written.Code, written.Body.String())
		}
		comment = decodeBody[model.Comment](t, written).ID
		invoked := bearerRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/lenses", map[string]any{
			"on": "dispatch://" + f.seen.issue, "kind": "trade-off", "verdict": "SEEN's trade-off holds.",
			"findings": []string{"SEEN's trade-off holds."}, "actor": session,
		})
		if invoked.Code != http.StatusCreated {
			t.Fatalf("invoke a lens on SEEN's issue as HIDDEN's session: %d %s", invoked.Code, invoked.Body.String())
		}
		lens = decodeBody[lensInvoked](t, invoked).Address
	})
	ref, on := "dispatch://"+f.seen.issue+"/comment/"+comment, "dispatch://"+f.seen.issue
	reads := []struct{ path, row string }{
		{"/api/v1/references?" + url.Values{"from": {ref}}.Encode(), comment},
		{"/api/v2/references?" + url.Values{"from": {ref}}.Encode(), comment},
		{"/api/v1/reference-targets?" + url.Values{"ref": {ref}}.Encode(), comment},
		{"/api/v2/reference-targets?" + url.Values{"ref": {ref}}.Encode(), comment},
		{"/api/v1/lenses?" + url.Values{"on": {on}}.Encode(), lens},
		{"/api/v2/lenses?" + url.Values{"on": {on}}.Encode(), lens},
	}
	for _, login := range []string{sightControl, sightRestricted, sightOutsider} {
		for _, read := range reads {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, read.path, nil, login)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, read.row) {
				t.Errorf("%s: GET %s: %d %s, want 200 holding %s", login, read.path, response.Code, body, read.row)
				continue
			}
			if names, want := strings.Contains(body, f.hiddenSession), login == sightControl; names != want {
				t.Errorf("%s: GET %s names HIDDEN's session as a writer: %t, want %t: %s", login, read.path, names, want, body)
			}
		}
	}
}

// TestThePersonPageAnswersADeleterThatIsAHiddenSessionBlank drives the deleted_by of the rows of a
// person's page. Alice writes two comments on SEEN's issue and deletes both, and each mark is then
// stored as a delete through HIDDEN's session stores it: the first by the session itself, the
// second by alice acting through the session (an act naming it), a shape a route writes for an
// agent's credential acting as its person. sightOutsider reads both deleted rows on alice's page,
// in both versions: the first's deleter a session with no id, and the second's alice with an act
// that names no session. sightControl reads the session in each.
func TestThePersonPageAnswersADeleterThatIsAHiddenSessionBlank(t *testing.T) {
	t.Parallel()
	var bySession, byAct string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		for _, id := range []*string{&bySession, &byAct} {
			*id = createReferenceAPIComment(t, f.rig.handler, f.seen.issue, "A remark alice takes back.").ID
			if deleted := dispatchRequest(t, f.rig.handler, http.MethodDelete, "/api/v1/comments/"+*id, nil, brokerTestPerson); deleted.Code != http.StatusOK {
				t.Fatalf("delete alice's comment %s: %d %s", *id, deleted.Code, deleted.Body.String())
			}
		}
	})
	seedExec(t, f.rig.database, "mark the first delete as HIDDEN's session's",
		`update comments set deleted_by = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, bySession, f.hiddenSession)
	seedExec(t, f.rig.database, "mark the second delete as alice's through HIDDEN's session",
		`update comments set deleted_by = jsonb_build_object('kind', 'user', 'id', $2::text, 'act', jsonb_build_object('session', $3::text))
		where id = $1::uuid`, byAct, brokerTestPerson, f.hiddenSession)
	type row struct {
		ID        string       `json:"id"`
		DeletedAt *string      `json:"deleted_at"`
		DeletedBy *model.Actor `json:"deleted_by"`
	}
	deleted := func(path, login string) map[string]row {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: %d %s, want 200", login, path, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			Rows  []row `json:"rows"`
			Items []row `json:"items"`
		}](t, response)
		found := map[string]row{}
		for _, listed := range slices.Concat(read.Rows, read.Items) {
			found[listed.ID] = listed
		}
		return found
	}
	paths := []string{"/api/v1/people/" + brokerTestPerson + "/nodes", "/api/v2/nodes?" + url.Values{"person": {brokerTestPerson}}.Encode()}
	for _, login := range []string{sightControl, sightOutsider} {
		sees := login == sightControl
		for _, path := range paths {
			found := deleted(path, login)
			session, act := found[bySession], found[byAct]
			if session.DeletedAt == nil || session.DeletedBy == nil || act.DeletedAt == nil || act.DeletedBy == nil {
				t.Errorf("%s: GET %s lists the deleted comments %s and %s as %+v and %+v, want both rows deleted, each with its deleter",
					login, path, bySession, byAct, session, act)
				continue
			}
			want := ""
			if sees {
				want = f.hiddenSession
			}
			if by := *session.DeletedBy; by.Kind != "session" || by.ID != want {
				t.Errorf("%s: GET %s answers the session's delete deleted by %+v, want the session %q", login, path, by, want)
			}
			if by := *act.DeletedBy; by.Kind != "user" || by.ID != brokerTestPerson || by.Act == nil || by.Act.Session != want {
				t.Errorf("%s: GET %s answers alice's delete deleted by %+v with the act %+v, want alice acting through the session %q",
					login, path, by, by.Act, want)
			}
		}
	}
}

// TestARunOfTheCommandBarAnswersNoItemItsAskerNoLongerSees drives the frames a run answers at its
// own address. sightControl asks a question of SEEN, and the run cites HIDDEN's issue and then
// SEEN's before it ends on two items. While sightControl is on HIDDEN's list, the run's address
// answers all four frames. Once sightControl is taken off the list, it answers the run as one that
// never cited HIDDEN's issue: the text, SEEN's item at the next sequence and the end at the one
// after, counting one item, with nothing of HIDDEN's issue in any frame.
func TestARunOfTheCommandBarAnswersNoItemItsAskerNoLongerSees(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{answerer: answerer, clock: clocktest.Held()}), nil)
	answerer.frames = []going.Event{
		going.Text("The work waits on two issues."),
		going.Item(going.Hit{Kind: "issue", ID: f.hidden.issue, Title: "Hidden work", Href: "/issues/" + f.hidden.issue}),
		going.Item(going.Hit{Kind: "issue", ID: f.seen.issue, Title: "Seen work", Href: "/issues/" + f.seen.issue}),
		going.End(6, 2),
	}
	rig := goingRoutesRig{handler: f.rig.handler, server: directServer(f.rig.deps), database: f.rig.database}
	asked := rig.ask(t, sightControl, map[string]any{"words": "what does the work wait on?", "project": sightSeen})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask as %s: %d %s", sightControl, asked.Code, asked.Body.String())
	}
	run := decodeBody[askedRun](t, asked)
	if stored := rig.awaitTerminal(t, run.ID); len(stored) != len(answerer.frames) {
		t.Fatalf("the run stored %v, want the %d frames it answered", stored, len(answerer.frames))
	}
	address := "dispatch://" + graphstore.KindInteraction + "/" + run.ID
	frames := func() ([]string, string) {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/references?"+url.Values{"from": {address}}.Encode(), nil, sightControl)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET the run's address: %d %s", sightControl, response.Code, response.Body.String())
		}
		read := decodeBody[model.GraphReferences](t, response).Node.Frames
		lines := make([]string, 0, len(read))
		for _, frame := range read {
			line := fmt.Sprintf("%d %s", frame.Sequence, frame.Name)
			switch frame.Name {
			case contracts.GoingEventItem:
				line += fmt.Sprint(" ", frame.Data["id"])
			case contracts.GoingEventEnd:
				line += fmt.Sprint(" ", frame.Data["items"])
			}
			lines = append(lines, line)
		}
		data, err := json.Marshal(read)
		if err != nil {
			t.Fatalf("encode the run's frames: %v", err)
		}
		return lines, string(data)
	}
	want := []string{"1 text", "2 item " + f.hidden.issue, "3 item " + f.seen.issue, "4 end 2"}
	if lines, data := frames(); !slices.Equal(lines, want) || !strings.Contains(data, f.hidden.issue) {
		t.Fatalf("while %s is on HIDDEN's list the run's address answers %v %s, want the frames %v", sightControl, lines, data, want)
	}

	accessWrite(t, f.rig.database, "take "+sightControl+" off HIDDEN's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, f.rig.deps.Events, sightHidden, access.PrincipalPerson, sightControl,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	want = []string{"1 text", "2 item " + f.seen.issue, "3 end 1"}
	if lines, data := frames(); !slices.Equal(lines, want) || strings.Contains(data, f.hidden.issue) {
		t.Errorf("off HIDDEN's list %s reads the run's frames %v %s, want %v and nothing of %s", sightControl, lines, data, want, f.hidden.issue)
	}
}

// TestAnAnswerEncodedAsItsOwnBytesNamesNoHiddenSession drives the reads that encode their answer
// themselves rather than through WriteJSON, each holding a writer that is HIDDEN's session on a row
// of SEEN every viewer reads: SEEN's issue's references (getIssueReferences), whose member is
// SEEN's document that session made, and the comment lists of SEEN's issue and SEEN's document in
// both versions, kept as bytes (listAnswers), with a comment of that session's on each.
// sightControl reads first, so its answers are kept first; then sightOutsider reads each twice, the
// second time from what the first read kept. sightControl reads the session in each, and
// sightOutsider each row with the session answered as a session with no id.
//
// The issue listing, whose own encoder writes the other byte answer (writeIssueSummariesJSON),
// is no read of this test: GET /api/v1/issues is sightUntilPrivate
// (route_api_v1_issues+get.go:17), so the gate refuses every caller, the control among them,
// while HIDDEN is private. The row is E2a's to move; this test reads it once it is sightFiltered.
func TestAnAnswerEncodedAsItsOwnBytesNamesNoHiddenSession(t *testing.T) {
	t.Parallel()
	var naming string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		naming = createReferenceAPIComment(t, f.rig.handler, f.seen.issue, "See "+f.refsDocumentRef(f.seen)+".").ID
	})
	for what, statement := range map[string]string{
		"make the comment naming SEEN's document the session's": `update comments set author = ` + hiddenWriter + ` where id = $2::uuid`,
		"make SEEN's document the session's":                    `update artifacts set created_by = ` + hiddenWriter + ` where id = $3::uuid`,
	} {
		seedExec(t, f.rig.database, what, `with seed as (select $1::text, $2::text, $3::text) `+statement,
			f.hiddenSession, naming, f.seen.document)
	}
	var documentComment string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `
		insert into comments (artifact_id, author, body)
		values ($1::uuid, jsonb_build_object('kind', 'session', 'id', $2::text), 'A remark on the document by another project''s session.')
		returning id::text`, f.seen.document, f.hiddenSession).Scan(&documentComment); err != nil {
		t.Fatalf("write the session's comment on SEEN's document: %v", err)
	}
	reads := []struct{ path, row string }{
		{"/api/v1/issues/" + f.seen.issue + "/references", f.seen.document},
		{"/api/v1/issues/" + f.seen.issue + "/comments", naming},
		{"/api/v2/issues/" + f.seen.issue + "/comments", naming},
		{"/api/v1/artifacts/" + f.seen.document + "/comments", documentComment},
		{"/api/v2/artifacts/" + f.seen.document + "/comments", documentComment},
	}
	blank := `{"kind":"session","id":""`
	for _, login := range []string{sightControl, sightOutsider, sightOutsider} {
		for _, read := range reads {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, read.path, nil, login)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, read.row) {
				t.Errorf("%s: GET %s: %d %s, want 200 holding %s", login, read.path, response.Code, body, read.row)
				continue
			}
			sees := login == sightControl
			if names := strings.Contains(body, f.hiddenSession); names != sees || !sees && !strings.Contains(body, blank) {
				t.Errorf("%s: GET %s names HIDDEN's session as a writer: %t, want %t, else a session with no id: %s", login, read.path, names, sees, body)
			}
		}
	}
}

// TestAWriteNamesNoHiddenSessionInItsAudience drives a write's audience (write_recipients), which
// the write recipients layer encodes beside the answer itself, and which a repeat of the write's
// key reads again. The audience of every write on this server is HIDDEN's session. sightControl
// and sightOutsider each comment on SEEN's issue under a key of their own, then send the same
// request under that key again: sightControl reads the session in both answers, and sightOutsider
// reads a session with no id in both.
func TestAWriteNamesNoHiddenSessionInItsAudience(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), nil)
	f.rig.served.deps.ResolveWriteDestinations = func(context.Context, []int64) ([]model.WriteEventDestinations, error) {
		return []model.WriteEventDestinations{{Items: []model.WriteRecipient{{Kind: "session", ID: f.hiddenSession, State: "routed"}}}}, nil
	}
	for _, login := range []string{sightControl, sightOutsider} {
		key := uuid.NewString()
		for _, attempt := range []string{"the first answer", "the repeat"} {
			response := keyedRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments",
				map[string]any{"body": "A remark another project's session hears."}, login, key)
			if response.Code != http.StatusCreated {
				t.Fatalf("%s: %s of a comment on SEEN's issue: %d %s, want 201", login, attempt, response.Code, response.Body.String())
			}
			answer := decodeBody[struct {
				Recipients *model.WriteRecipients `json:"write_recipients"`
			}](t, response)
			var sessions []string
			if answer.Recipients != nil {
				for _, item := range answer.Recipients.Items {
					if item.Kind == "session" {
						sessions = append(sessions, item.ID)
					}
				}
			}
			want := ""
			if login == sightControl {
				want = f.hiddenSession
			}
			if !slices.Equal(sessions, []string{want}) || strings.Contains(response.Body.String(), f.hiddenSession) != (want != "") {
				t.Errorf("%s: %s names the session recipients %q, want the one session %q: %s", login, attempt, sessions, want, response.Body.String())
			}
		}
	}
}

// TestARestrictedReaderReadsNoLoginOfAPersonOutsideItsProjects drives the person half of the
// answer hold. SEEN's issue is assigned to a restricted member listed on HIDDEN alone, whom
// sightRestricted, listed on SEEN alone, does not see (access.PersonClause). sightRestricted reads
// the issue in both versions with its assignee answered "" and nothing of that login, and
// sightControl, a full member, who sees every person, reads the login as the assignee.
func TestARestrictedReaderReadsNoLoginOfAPersonOutsideItsProjects(t *testing.T) {
	t.Parallel()
	const collaborator = "hidden-collaborator@example.com"
	f := newSightFixture(t)
	seedMember(t, f.rig.database, f.rig.deps, collaborator, "restricted", sightHidden)
	seedExec(t, f.rig.database, "assign SEEN's issue to HIDDEN's collaborator", `update issues set assignee = $2 where key = $1`,
		f.seen.issue, collaborator)
	for _, path := range []string{"/api/v1/issues/" + f.seen.issue, "/api/v2/issues/" + f.seen.issue} {
		for _, login := range []string{sightControl, sightRestricted} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s: %d %s, want 200", login, path, response.Code, response.Body.String())
			}
			want := ""
			if login == sightControl {
				want = collaborator
			}
			read := decodeBody[struct {
				Key      string  `json:"key"`
				Assignee *string `json:"assignee"`
			}](t, response)
			body := response.Body.String()
			if read.Key != f.seen.issue || read.Assignee == nil || *read.Assignee != want || strings.Contains(body, collaborator) != (want != "") {
				t.Errorf("%s: GET %s answers %s assigned to %v, want %s assigned to %q: %s", login, path, read.Key, read.Assignee, f.seen.issue, want, body)
			}
		}
	}
}

// TestAReferenceRowOfNoProjectIsJudgedByItsOwnKind drives the rows of no project the references
// reads answer, which no project rule judges: HIDDEN's session's conversation file (hiddenFile),
// which mentions SEEN's issue and SEEN's project document. The file belongs to no project, so its
// own kind's rule decides it (refs.SeenNode through seenNodes, the file's conversation by
// access.DocumentClause, which reads its session's parties): sightControl, whose own person
// proved that session, reads the file in SEEN's issue's linked_from and in the document's
// referenced_by, in both versions, and sightOutsider, who sees no project the session wrote in,
// reads neither. The count and the list judge that source alike: the file's edge raises SEEN's
// issue's referenced_by_count and its linked_from for the same reader, and neither for the other,
// and it raises the document's referenced_by, in both versions, as it does the issue's list.
// Each is read before the file mentions anything and again after it, because they count
// different things besides: the count holds the structural arms of an issue too, HIDDEN's child
// of SEEN's issue among them (sight_test.go's hiddenChild, counted by the child_of arm of
// refs/backlink_counts.go's backlinkArms), while the references read lists a mention and a typed
// block's pointer alone (refs/closure.go's blockRefLinked), so the two differ by more than this
// file and only their movement under it can be compared. The rows are counted, not searched for a
// name: the answer hold blanks a hidden session's address in any row it lets through, so a row the
// filter kept would still stand, its excerpt and kind with it, with no name a search could find.
//
// The seeds are the rows a write leaves. The two mentions are the indexer's, because no route
// writes a mention from a row of no project: a conversation file takes no comment and no ask (400
// ARTIFACT_AGENT_OWNED), and a direct message, the other conversation row, writes no mention at
// all (refs/item_blocks.go: "A direct message passes no located mentions and holds none"). The
// session's tie to its person is the row a write of that session records (session_owners), which
// the content rule reads: a session nobody proved, and whose listener lists no projects, is
// content for nobody but itself, whatever project it wrote in (access.SessionContentClause), so
// without the tie the control reads the file no more than the outsider does.
//
// Controls, each a scratch change that fails the test:
//   - in seenReferences, keep every link of no project (write `return false` in link's first
//     arm): the outsider reads the file, and the test fails at "the outsider reads
//     /api/v1/issues/SEEN-1/references naming HIDDEN's session's file";
//   - in seenReferencedBy, do the same: the answer hold blanks the row's ref_key, so no search
//     finds it, and the test fails at "the file's edge raises outsider@example.com's
//     referenced_by of SEEN's document by 1, want 0" (and its /api/v2 twin);
//   - in seenReferences, drop every link of no project (write `return true`): the control reads
//     none, failing at "the control reads /api/v1/issues/SEEN-1/references without HIDDEN's
//     session's file", and its list no longer moves with its count, failing at "the file's edge
//     raises control@example.com's linked_from of SEEN's issue by 0, want 1";
//   - in seenReferencedBy, address the nodes by ref_key (pass true to seenNodes, as the outgoing
//     edges are addressed): the file's uuid matches no row, so the control loses it from the two
//     document reads, failing at "the control reads /api/v1/artifacts/<SEEN's document>/references
//     without HIDDEN's session's file";
//   - take the session's tie out of the seed: the control reads the file nowhere, failing at the
//     four "the control reads … without HIDDEN's session's file" lines.
func TestAReferenceRowOfNoProjectIsJudgedByItsOwnKind(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		seedExec(t, f.rig.database, "tie HIDDEN's session to its person", `
			insert into session_owners (session_id, login) values ($1, $2)`, f.hiddenSession, sightControl)
	})
	// The file is a row of no project: it is its session's conversation, and no project holds it.
	if held := f.lookup(`select ref_key from artifacts where id::text = $1 and project_key is null and issue_key is null`, f.hiddenFile); held == "x" {
		t.Fatalf("HIDDEN's session's file %s is no row of a conversation alone", f.hiddenFile)
	}
	// Each read names the file in its own way - a reference by its dispatch:// address
	// (dispatch://agent/<session>/artifact/<slug>), a backlink by its ref_key
	// (agent/<session>/<slug>) - and both hold its conversation's address.
	file := "agent/" + f.hiddenSession
	counted := func(login string) int {
		t.Helper()
		count := decodeBody[struct {
			Count *int `json:"referenced_by_count"`
		}](t, dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/issues/"+f.seen.issue, nil, login)).Count
		if count == nil {
			t.Fatalf("SEEN's issue answers %s no referenced_by_count", login)
		}
		return *count
	}
	listed := func(login string) int {
		t.Helper()
		return len(decodeBody[struct {
			LinkedFrom []struct {
				Node struct {
					ID string `json:"id"`
				} `json:"node"`
			} `json:"linked_from"`
		}](t, dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/issues/"+f.seen.issue+"/references", nil, login)).LinkedFrom)
	}
	// documentListed is how many rows the document's referenced_by answers login, in /api/v1's
	// list and in /api/v2's total, its whole count whatever page it answers.
	documentListed := func(login string) (v1, v2 int) {
		t.Helper()
		v1 = len(decodeBody[model.ArtifactReferences](t, dispatchRequest(t, f.rig.handler, http.MethodGet,
			"/api/v1/artifacts/"+f.seen.document+"/references", nil, login)).ReferencedBy)
		v2 = decodeBody[struct {
			Total int `json:"total"`
		}](t, dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/artifacts/"+f.seen.document+"/references?direction=in", nil, login)).Total
		return v1, v2
	}
	readers := []string{sightControl, sightOutsider}
	countedBefore, listedBefore := map[string]int{}, map[string]int{}
	documentBefore := map[string][2]int{}
	for _, login := range readers {
		countedBefore[login], listedBefore[login] = counted(login), listed(login)
		v1, v2 := documentListed(login)
		documentBefore[login] = [2]int{v1, v2}
	}
	// The file's two mentions, written as the indexer writes them, after each reader's count and
	// list have been read: what each answers beside them is what the fixture holds, and what this
	// test measures is the move.
	for _, target := range [][2]string{
		{"issue", f.seen.issue},
		{"artifact", f.lookup(`select ref_key from artifacts where id::text = $1`, f.seen.document)},
	} {
		seedExec(t, f.rig.database, "the file's mention of "+target[1], `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			values ('artifact', $1, $2, $3, 'mentions')`, f.hiddenFile, target[0], target[1])
	}

	read := func(target, login string) string {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: %d %s, want 200", login, target, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	for _, target := range []string{
		"/api/v1/issues/" + f.seen.issue + "/references",
		"/api/v2/issues/" + f.seen.issue + "/references?relation=linked_from",
		"/api/v1/artifacts/" + f.seen.document + "/references",
		"/api/v2/artifacts/" + f.seen.document + "/references?direction=in",
	} {
		if body := read(target, sightControl); !strings.Contains(body, file) {
			t.Errorf("the control reads %s without HIDDEN's session's file %s: %s", target, file, body)
		}
		if body := read(target, sightOutsider); strings.Contains(body, file) {
			t.Errorf("the outsider reads %s naming HIDDEN's session's file %s: %s", target, file, body)
		}
	}

	// The count and the list judge the file's edge alike: it raises each by one for the reader
	// that reads the file, and neither for the reader that does not.
	for _, login := range readers {
		moved := 0
		if login == sightControl {
			moved = 1
		}
		if byCount := counted(login) - countedBefore[login]; byCount != moved {
			t.Errorf("the file's edge raises %s's referenced_by_count of SEEN's issue by %d, want %d", login, byCount, moved)
		}
		if byList := listed(login) - listedBefore[login]; byList != moved {
			t.Errorf("the file's edge raises %s's linked_from of SEEN's issue by %d, want %d", login, byList, moved)
		}
		v1, v2 := documentListed(login)
		if byV1 := v1 - documentBefore[login][0]; byV1 != moved {
			t.Errorf("the file's edge raises %s's referenced_by of SEEN's document by %d, want %d", login, byV1, moved)
		}
		if byV2 := v2 - documentBefore[login][1]; byV2 != moved {
			t.Errorf("the file's edge raises %s's /api/v2 referenced_by of SEEN's document by %d, want %d", login, byV2, moved)
		}
	}
}
