package api

// sight_test.go holds the sight gate (sight.go) to its classes: register refuses a table whose
// classes the gate cannot hold, every row of the table answers a caller that does not see the row
// its path names as one nobody holds, the rows held until a project is private refuse a restricted
// member and admit every full member, a prefix of a hidden row matches nothing, and a kept list
// answer is keyed by what its caller sees. The fixture is sight_fixture_test.go's; the reads and
// writes that name rows beyond their path are sight_named_rows_test.go's.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// refusedByTheGate reports whether response is the gate's own answer to a caller route's class
// refuses: on a sightPath route the 404 of a row the caller does not see or nobody holds
// (sightNotFound), and on every other class 403 RESTRICTED_MEMBER.
func refusedByTheGate(route apiRoute, response *httptest.ResponseRecorder) bool {
	code, message := apicode.RestrictedMember, ""
	if route.Sight == sightPath {
		notFound, noun := sightNotFound(route)
		code, message = notFound, noun+" not found"
	}
	name, status, _ := codePair(route.Version, code)
	refusal := gateRefusalOf(response)
	return response.Code == status && refusal.Code == name && (message == "" || refusal.Error == message)
}

// sightWalkWant is what one viewer, at a browser, is to meet on one row whose caller rule admits a
// person at a browser: the gate's refusal, or the gate passing it on to what lies behind. A row
// whose path names HIDDEN's session is held to the content rule of a session's files
// (access.PartyClause), which the fixture's session, tied to no person, meets for no viewer while
// HIDDEN is private, and for no restricted member at all.
func sightWalkWant(route apiRoute, login string, hiddenPrivate bool) (refused bool) {
	switch route.Sight {
	case sightPath:
		if route.ProjectOf == projectPathSession {
			return hiddenPrivate || login == sightRestricted
		}
		return login != sightControl && (hiddenPrivate || login == sightRestricted)
	case sightUntilPrivate:
		// The gate admits every full member, whatever is private, and refuses a restricted member
		// alone, so a full member meets what lies behind it, which holds what its own reads hold.
		return login == sightRestricted
	case sightOpenOnly:
		return login == sightRestricted
	}
	return false
}

// refusesEveryBrowser is whether the early part of a caller rule refuses every person at a browser
// with the rule's own code (gateCallerRule, callerRule.refusalCode): a bearer's, a Legion
// daemon's, the project repositories' reader's and the covered repositories' service caller's.
// The caller gate stands in front of the sight gate, so on such a row no viewer at a browser
// reaches the sight gate, and a hidden row and a missing one get that refusal.
func refusesEveryBrowser(rule callerRule) bool {
	switch rule.Kind {
	case callerBearer, callerLegionDaemon, callerRoleHolderDaemon, callerProjectRepositoryReader, callerServiceAlone:
		return true
	}
	return false
}

// answersEveryBrowserItsRule is whether a person at a browser meets the route's caller rule's own
// refusal whatever row its path names: the early part refuses every browser
// (refusesEveryBrowser), or the rule refuses a browser in its late part on a sightPath row, whose
// gate passes a browser on to it (callerKindFacts.browserLate).
func answersEveryBrowserItsRule(route apiRoute) bool {
	return refusesEveryBrowser(route.Caller) || route.Sight == sightPath && route.Caller.Kind.facts().browserLate
}

// refusesEveryBrowserLate is whether the late part of a caller rule refuses every person at a
// browser the sight fixture signs in with the rule's own code once the sight gate has passed it
// (gateCallerRuleLate): the exclusion roster's reader's, the access answers' account's and the
// members' rules, since the fixture names no administrator. A viewer the sight gate refuses gets
// the gate's answer first.
func refusesEveryBrowserLate(rule callerRule) bool {
	switch rule.Kind {
	case callerExclusionRosterReader, callerAccessAccount, callerAdmin, callerAdminApprove:
		return true
	}
	return false
}

// TestEveryRowHoldsAHiddenViewerByItsClass builds every row's own chain as register does
// (routeHandler), test hooks in, with the row's handler replaced by a counter that notes the
// value of the path's row it was handed, and sends each, at HIDDEN's values, as sightRestricted,
// sightOutsider and sightControl, once while HIDDEN is private and once after it turned public,
// and again with the {id} the path's row is written as eight characters. A viewer a row's class
// refuses meets the gate's own answer and no handler: a sightPath row's 404 of a row nobody holds
// (sightNotFound), every other class's 403 RESTRICTED_MEMBER. Every other viewer meets no refusal
// of the gate, and a read's handler runs once, handed HIDDEN's value. A write behind the gate may
// be refused by its own decoder or keyed layer for the probe body, so a write it passes is held to
// meeting no refusal of the gate. A row where a person at a browser meets its caller rule's own
// refusal whatever row its path names answers each viewer that refusal, and no handler
// (answersEveryBrowserItsRule), or, where its late part refuses them, to each viewer the sight
// gate passes (refusesEveryBrowserLate). Each pass's count is held to the rows the server mounts.
func TestEveryRowHoldsAHiddenViewerByItsClass(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	table := fixture.rig.served.routes()
	mounted := len(fixture.rig.served.routeIndex) + len(fixture.rig.served.routeIndexV2)
	walk := func(t *testing.T, hiddenPrivate bool) {
		t.Helper()
		walked, ran := 0, 0
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			row, addressed := sightStatements[route.ProjectOf]
			spellings := []bool{false}
			if addressed && row.kind != "" && route.IDs != nil && route.IDs.Kind == row.kind {
				spellings = append(spellings, true)
			}
			for _, short := range spellings {
				path := fixture.path(route, fixture.hidden, short)
				hiddenValue := ""
				if addressed {
					hiddenValue = fixture.value(route, row.value, fixture.hidden)
				}
				for _, login := range []string{sightRestricted, sightOutsider, sightControl} {
					runs, handed, marked := 0, "", false
					probed := route
					probed.Handler = func(w http.ResponseWriter, r *http.Request) {
						runs++
						if addressed {
							handed = r.PathValue(row.value)
						}
						marked = hidesPathTarget(r)
						w.WriteHeader(http.StatusNoContent)
					}
					// On a mux of its own, so the path's values are set as the server sets them.
					mux := http.NewServeMux()
					mux.Handle(route.Method+" "+route.Pattern, fixture.rig.served.routeHandler(probed))
					response := httptest.NewRecorder()
					mux.ServeHTTP(response, sightRequest(route, path, login))
					if answersEveryBrowserItsRule(route) {
						if runs != 0 || !answersCode(gateRefusalOf(response).Code, route.Caller.refusalCode()) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want its caller rule's refusal, %s",
								name, route.Sight, path, login, runs, response.Code, response.Body.String(), route.Caller.refusalCode())
						}
						continue
					}
					refused := sightWalkWant(route, login, hiddenPrivate)
					if !refused && refusesEveryBrowserLate(route.Caller) {
						if runs != 0 || !answersCode(gateRefusalOf(response).Code, route.Caller.refusalCode()) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want its caller rule's late refusal, %s",
								name, route.Sight, path, login, runs, response.Code, response.Body.String(), route.Caller.refusalCode())
						}
						ran += runs
						continue
					}
					switch {
					case refused && short && route.Sight == sightPath:
						// A prefix of a row the caller does not see matches nothing in the prefix
						// layer, which answers the route's own 404 for an id nobody holds.
						if runs != 0 || response.Code != http.StatusNotFound {
							t.Errorf("%s at %s as %s: ran %d times, answered %d %s; want the 404 of an id nobody holds",
								name, path, login, runs, response.Code, response.Body.String())
						}
					case refused && route.Sight == sightPath && fixture.rig.served.heldByTheHiddenTargetCheck(route):
						// The hidden-target check outside the gate (withinSeenTarget) is the one check
						// of this row: it hands a request for a row its caller does not see on marked
						// (markedByID, markPathKeyHidden), to be answered as a missing one, and the gate
						// reads no second check of it. So the handler runs only marked, where no layer
						// before it refuses the probe as it refuses a missing row's, and the gate's own
						// refusal is no answer here.
						if runs != 0 && !marked || refusedByTheGate(route, response) {
							t.Errorf("%s (%s) at %s as %s: ran %d times (marked hidden %t), answered %d %s; want the hidden-target check's answer of a missing row",
								name, route.Sight, path, login, runs, marked, response.Code, response.Body.String())
						}
					case refused:
						if runs != 0 || !refusedByTheGate(route, response) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want the gate's own answer",
								name, route.Sight, path, login, runs, response.Code, response.Body.String())
						}
					case refusedByTheGate(route, response):
						t.Errorf("%s (%s) at %s as %s: the gate refused it (%d %s); want it passed on",
							name, route.Sight, path, login, response.Code, response.Body.String())
					case hiddenPrivate && login == sightOutsider && route.Sight == sightUntilPrivate &&
						documentPathOf(route) == projectPathArtifact && !strings.Contains(route.Pattern, "{kind}"):
						// The gate admits the full member, and the document check behind it on a
						// route the gate does not hold (withinSeenDocument) answers a document it
						// does not see as a missing one: a route whose handler reads the document by
						// its id is handed the request marked with that id (markedByID), so
						// its read by id finds none, and any other is given the route's own 404.
						byID := readsDocumentByID(route, documentRowOf(route))
						if byID && (runs != 1 || !marked) || !byID && (runs != 0 || response.Code != http.StatusNotFound) {
							t.Errorf("%s (%s) at %s as %s: ran %d times (marked hidden %t), answered %d %s; want the document check's answer of a missing document",
								name, route.Sight, path, login, runs, marked, response.Code, response.Body.String())
						}
					case route.Method == http.MethodGet && (runs != 1 || !short && addressed && handed != hiddenValue):
						t.Errorf("%s (%s) at %s as %s: ran %d times handed %q, answered %d %s; want once, handed %q",
							name, route.Sight, path, login, runs, handed, response.Code, response.Body.String(), hiddenValue)
					}
					ran += runs
				}
			}
			walked++
		}
		if walked == 0 || walked != mounted {
			t.Fatalf("walked %d rows, want every one of the %d the server mounts", walked, mounted)
		}
		if ran == 0 {
			t.Fatal("no handler ran: a walk that every gate refused proves nothing of what it passes")
		}
		t.Logf("walked %d rows; %d handler runs", walked, ran)
	}
	t.Run("HIDDEN private", func(t *testing.T) { walk(t, true) })
	fixture.hiddenNoLonger(t)
	t.Run("no project private", func(t *testing.T) { walk(t, false) })
}

// TestAWriteToAHiddenRowAnswersAsMissing: sightOutsider's cookie and personal token, comment on
// HIDDEN's issue and reply to its message, and its cookie writes every row that admits a bearer
// alone at HIDDEN's values, and each gets the status and code the same write gets at a row nobody
// holds; sightControl's comment is taken.
func TestAWriteToAHiddenRowAnswersAsMissing(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	token := mintPersonalToken(t, handler, sightOutsider, "a writer", []string{model.ScopePerson}).Token
	writes := []struct{ hidden, missing string }{
		{"/api/v2/issues/" + fixture.hidden.issue + "/comments", "/api/v2/issues/" + sightHidden + "-404/comments"},
		{"/api/v2/messages/" + fixture.hidden.message + "/replies", "/api/v2/messages/" + uuid.NewString() + "/replies"},
	}
	body := map[string]any{"body": "A write that reaches nothing."}
	bearerOnly := 0
	for _, route := range fixture.rig.served.routes() {
		if route.Caller.Kind != callerBearer || route.Sight != sightPath {
			continue
		}
		bearerOnly++
		hidden := fixture.path(route, fixture.hidden, false)
		missing := strings.Replace(hidden, fixture.hidden.issue, sightHidden+"-404", 1)
		if strings.Contains(route.Pattern, "{id}") {
			missing = strings.Replace(missing, fixture.value(route, "id", fixture.hidden), uuid.NewString(), 1)
		}
		hiddenAnswer := dispatchRequest(t, handler, route.Method, hidden, body, sightOutsider)
		missingAnswer := dispatchRequest(t, handler, route.Method, missing, body, sightOutsider)
		if hiddenAnswer.Code != missingAnswer.Code || gateRefusalOf(hiddenAnswer).Code != gateRefusalOf(missingAnswer).Code {
			t.Errorf("%s %s by %s's cookie: %d %s, and at a row nobody holds %d %s; want one refusal", route.Method, hidden,
				sightOutsider, hiddenAnswer.Code, hiddenAnswer.Body.String(), missingAnswer.Code, missingAnswer.Body.String())
		}
	}
	if bearerOnly == 0 {
		t.Fatal("no row admits a bearer alone, so no browser's write of one was compared")
	}
	for _, write := range writes {
		for name, send := range map[string]func(path string) *httptest.ResponseRecorder{
			"cookie": func(path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, path, body, sightOutsider)
			},
			"personal token": func(path string) *httptest.ResponseRecorder {
				return tokenRequest(t, handler, http.MethodPost, path, body, token, "")
			},
		} {
			hidden, missing := send(write.hidden), send(write.missing)
			if hidden.Code != missing.Code || gateRefusalOf(hidden).Code != gateRefusalOf(missing).Code || hidden.Code < http.StatusBadRequest {
				t.Errorf("%s by %s's %s: %d %s, and at a row nobody holds %d %s; want one refusal",
					write.hidden, sightOutsider, name, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	if taken := dispatchRequest(t, handler, http.MethodPost, writes[0].hidden, body, sightControl); taken.Code != http.StatusCreated {
		t.Fatalf("%s by %s, who sees HIDDEN: %d %s, want 201", writes[0].hidden, sightControl, taken.Code, taken.Body.String())
	}
	// A file sent into the conversation of HIDDEN's session answers sightOutsider as one sent into
	// a session nobody has used, and writes nothing; once no project is private, the same upload
	// is written, so the 404 was the session's sight. (While HIDDEN is private the session's files
	// are held to the content rule, access.PartyClause, which the fixture's session, tied to no
	// person, meets for no viewer but its own.)
	files := func() string {
		return fixture.lookup(`select count(*)::text from artifacts where session_id = $1`, sightHiddenSession)
	}
	before := files()
	upload := func(session, login string) *httptest.ResponseRecorder {
		return multipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "shot.png"},
			"shot.png", "image/png", pngBytes("a shot"), login)
	}
	hidden, missing := upload(sightHiddenSession, sightOutsider), upload("session-nobody-has-used-0001", sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Errorf("an upload into HIDDEN's session's conversation by %s: %d %s, and into a session nobody has used %d %s; want one 404",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if after := files(); after != before {
		t.Errorf("%s's refused upload wrote into HIDDEN's session's conversation: %s files, %s before", sightOutsider, after, before)
	}
	// A session that acted in SEEN alone but is tied to sightControl, a person on HIDDEN's list,
	// may hold what its person read, so the rule that reads its files refuses sightOutsider: the
	// upload answers as into a session nobody has used. The same shape tied to sightOutsider itself
	// is taken, so the refusal is the tie's and not the session's.
	for session, owner := range map[string]string{"session-of-SEEN-tied-hidden": sightControl, "session-of-SEEN-tied-outsider": sightOutsider} {
		seedExec(t, fixture.rig.database, "place "+session+" in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, sightSeen)
		seedExec(t, fixture.rig.database, "tie "+session+" to "+owner, `insert into session_owners (session_id, login) values ($1, $2)`, session, owner)
	}
	if tied, missing := upload("session-of-SEEN-tied-hidden", sightOutsider), upload("session-nobody-has-used-0002", sightOutsider); tied.Code != http.StatusNotFound || tied.Body.String() != missing.Body.String() {
		t.Errorf("an upload by %s into a SEEN session tied to a person on HIDDEN's list: %d %s, and into a session nobody has used %d %s; want one 404",
			sightOutsider, tied.Code, tied.Body.String(), missing.Code, missing.Body.String())
	}
	if own := upload("session-of-SEEN-tied-outsider", sightOutsider); own.Code != http.StatusCreated {
		t.Errorf("an upload by %s into a SEEN session tied to itself: %d %s, want 201", sightOutsider, own.Code, own.Body.String())
	}
	fixture.hiddenNoLonger(t)
	if taken := upload(sightHiddenSession, sightOutsider); taken.Code != http.StatusCreated {
		t.Errorf("an upload into HIDDEN's session's conversation by %s once no project is private: %d %s, want 201",
			sightOutsider, taken.Code, taken.Body.String())
	}
}

// keyedWrite is method at path as login at a browser, with body sent as it stands and key as its
// idempotency key.
func (f *sightFixture) keyedWrite(method, path, body, key, login string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	return response
}

// TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey: on a write the gate judges, sightOutsider's
// rename of HIDDEN's issue with a body the route's decoder refuses (a number where the title goes)
// is answered the gate's 404, as the same rename of an issue nobody holds is, and not the
// decoder's 400. A comment's create is judged by the hidden-target check alone (withinSeenTarget),
// which hands the same kind of undecodable comment on HIDDEN's issue on marked, so the decoder's
// 400 answers it as it answers the comment on an issue nobody holds: one answer for both. Neither
// refusal claims its idempotency key: the key, sent again with a body the route takes on SEEN's
// issue, is a key nobody claimed, and the write is taken. The same undecodable body on SEEN's
// issue reaches the decoder, the control that it is undecodable.
func TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	for _, write := range []struct {
		name, method, suffix, undecodable, taken string
		gate                                     bool
		takenStatus                              int
	}{
		{"a rename", http.MethodPatch, "", `{"title": 7}`, `{"title": "Seen work, renamed under a key nobody claimed"}`, true, http.StatusOK},
		{"a comment", http.MethodPost, "/comments", `{"body": 7}`, `{"body": "A comment under a key nobody claimed."}`, false, http.StatusCreated},
	} {
		at := func(issue string) string { return "/api/v2/issues/" + issue + write.suffix }
		key := uuid.NewString()
		hidden := f.keyedWrite(write.method, at(f.hidden.issue), write.undecodable, key, sightOutsider)
		missing := f.keyedWrite(write.method, at(sightHidden+"-1999999999"), write.undecodable, uuid.NewString(), sightOutsider)
		gateCode, _, _ := codePair(apiV2, apicode.IssueNotFound)
		answered, want := hidden.Code == http.StatusNotFound && gateRefusalOf(hidden).Code == gateCode, "the gate's 404"
		if !write.gate {
			answered, want = hidden.Code == http.StatusBadRequest, "the decoder's 400"
		}
		if !answered || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s undecodable on HIDDEN's issue as %s: %d %s, and on an issue nobody holds %d %s; want one answer for both, %s",
				write.name, sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String(), want)
		}
		// Control: the same body on SEEN's issue, which sightOutsider sees, reaches the decoder.
		if decoded := f.keyedWrite(write.method, at(f.seen.issue), write.undecodable, uuid.NewString(), sightOutsider); decoded.Code != http.StatusBadRequest {
			t.Errorf("%s undecodable on SEEN's issue as %s: %d %s, want the decoder's 400", write.name, sightOutsider, decoded.Code, decoded.Body.String())
		}
		if taken := f.keyedWrite(write.method, at(f.seen.issue), write.taken, key, sightOutsider); taken.Code != write.takenStatus {
			t.Errorf("%s on SEEN's issue under the key HIDDEN's refusal was sent with: %d %s, want %d", write.name, taken.Code, taken.Body.String(), write.takenStatus)
		}
	}
}

// TestAViewerWhoSeesARowWritesIt: sightControl, on HIDDEN's list, comments on HIDDEN's issue and
// renames it, and sightRestricted, who sees SEEN alone, comments on SEEN's issue, each while HIDDEN
// is private, and each write is stored.
func TestAViewerWhoSeesARowWritesIt(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	count := func(issue string) string {
		return f.lookup(`select count(*)::text from comments where issue_key = $1`, issue)
	}
	for _, write := range []struct{ login, issue string }{{sightControl, f.hidden.issue}, {sightRestricted, f.seen.issue}} {
		before := count(write.issue)
		path := "/api/v2/issues/" + write.issue + "/comments"
		if taken := f.keyedWrite(http.MethodPost, path, `{"body": "A comment by a viewer who sees the issue."}`, uuid.NewString(), write.login); taken.Code != http.StatusCreated {
			t.Errorf("POST %s as %s: %d %s, want 201", path, write.login, taken.Code, taken.Body.String())
		}
		if after := count(write.issue); after == before {
			t.Errorf("POST %s as %s stored no comment: %s before and after", path, write.login, after)
		}
	}
	path := "/api/v1/issues/" + f.hidden.issue
	if renamed := f.keyedWrite(http.MethodPatch, path, `{"title": "Hidden work, renamed"}`, uuid.NewString(), sightControl); renamed.Code != http.StatusOK {
		t.Errorf("PATCH %s as %s: %d %s, want 200", path, sightControl, renamed.Code, renamed.Body.String())
	}
	if title := f.lookup(`select title from issues where key = $1`, f.hidden.issue); title != "Hidden work, renamed" {
		t.Errorf("HIDDEN's issue is titled %q after %s renamed it", title, sightControl)
	}
}

// TestAPrefixOfAHiddenRowMatchesNothing: eight characters of HIDDEN's comment's id answer
// sightOutsider exactly as eight characters no comment's id starts with, and sightControl reads the
// comment through them.
func TestAPrefixOfAHiddenRowMatchesNothing(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	nobody := "ffffffff"
	if strings.HasPrefix(fixture.hidden.comment, nobody) {
		nobody = "00000000"
	}
	hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+fixture.hidden.comment[:8], nil, sightOutsider)
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+nobody, nil, sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || gateRefusalOf(hidden).Code != gateRefusalOf(missing).Code ||
		strings.Contains(hidden.Body.String(), fixture.hidden.comment) {
		t.Errorf("a prefix of HIDDEN's comment as %s: %d %s; a prefix nobody's id starts with: %d %s; want one 404",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if seen := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+fixture.hidden.comment[:8], nil, sightControl); seen.Code != http.StatusOK ||
		!strings.Contains(seen.Body.String(), fixture.hidden.comment) {
		t.Fatalf("a prefix of HIDDEN's comment as %s: %d %s, want the comment", sightControl, seen.Code, seen.Body.String())
	}
}

// TestRegisterRefusesARouteWithNoSightClass: register refuses the table with one route's class
// taken away, naming that route, and mounts the table as it stands.
func TestRegisterRefusesARouteWithNoSightClass(t *testing.T) {
	// Not parallel: it writes the package variable routeRegistry, the declarations every server of
	// the package reads at Register (plantedRefusal, withRouteRegistry).
	if refusal := registerRefusal(t); refusal != "" {
		t.Fatalf("register refused the table as it stands: %s", refusal)
	}
	refusal := plantedRefusal(t, routeChange{route: "GET /api/v1/whoami", change: func(route *routeDecl) { route.Sight = sightUnset }})
	if !strings.Contains(refusal, "GET /api/v1/whoami: no sight class") {
		t.Fatalf("register with GET /api/v1/whoami unclassed refused %q, want the route named", refusal)
	}
}

// TestEachSightRuleRefusesTheRowThatBreaksIt holds each rule of sightClassRefusals to the made-up
// row that breaks it, and to a row of the same shape that keeps it.
func TestEachSightRuleRefusesTheRowThatBreaksIt(t *testing.T) {
	t.Parallel()
	row := func(method, pattern string, caller callerKind, scope writeScope, sight sightClass) apiRoute {
		return mountRow(routeRow{Method: method, Pattern: pattern, Caller: callerRule{Kind: caller}, Scope: scope, Sight: sight, Versions: onlyV2})[0]
	}
	reach := func(pattern string, admins bool) apiRoute {
		return mountRow(routeRow{Method: http.MethodGet, Pattern: pattern, Caller: callerRule{Kind: callerSignedIn}, Sight: sightPath,
			AdminsReach: admins, AccessAccountsReach: !admins, Versions: onlyV2})[0]
	}
	for _, rule := range []struct {
		name          string
		breaks, keeps apiRoute
		says          string
	}{
		{"a row states a class", row(http.MethodGet, "/widgets", callerSignedIn, "", sightUnset),
			row(http.MethodGet, "/widgets", callerSignedIn, "", sightUntilPrivate), "no sight class"},
		{"a path row's path names a row", row(http.MethodGet, "/widgets/{id}", callerSignedIn, "", sightPath),
			row(http.MethodGet, "/issues/{key}/widgets", callerSignedIn, "", sightPath), "names no row"},
		{"a public row reads no project's row", row(http.MethodGet, "/widgets", callerNone, "", sightOwn),
			row(http.MethodGet, "/widgets", callerNone, "", sightDeployment), "a public route"},
		{"a project's write holds its row", row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightFiltered),
			row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightPath), "a project's write"},
		{"a project's write is held by no until-private class", row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightUntilPrivate),
			row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightPath), "a project's write states sightUntilPrivate"},
		{"an own row reads no project's row", row(http.MethodGet, "/comments/{id}/widgets", callerSignedIn, "", sightOwn),
			row(http.MethodGet, "/me/widgets", callerSignedIn, "", sightOwn), "its path names a project's row"},
		{"an open-only row names no row", row(http.MethodPost, "/agents/{session_id}/artifacts", callerSignedIn, scopeSession, sightOpenOnly),
			row(http.MethodPost, "/agents/{session_id}/artifacts", callerSignedIn, scopeSession, sightPath), "which sightOpenOnly serves"},
		{"a filtered row names no row", row(http.MethodGet, "/comments/{id}/widgets", callerSignedIn, "", sightFiltered),
			row(http.MethodGet, "/comments/{id}/widgets", callerSignedIn, "", sightPath), "which sightFiltered serves"},
		{"an administrator reaches a project's access record alone", reach("/projects/{key}/issues", true),
			reach("/projects/{key}/access", true), "this route is not a project's access record"},
		{"an access account reaches a project's membership answer alone", reach("/projects/{key}/issues", false),
			reach("/projects/{key}/membership", false), "this route is not a project's membership answer"},
	} {
		if refused := sightClassRefusals([]apiRoute{rule.breaks}); len(refused) != 1 || !strings.Contains(refused[0], rule.says) {
			t.Errorf("%s: the row that breaks it was refused %q, want one refusal saying %q", rule.name, refused, rule.says)
		}
		if refused := sightClassRefusals([]apiRoute{rule.keeps}); len(refused) != 0 {
			t.Errorf("%s: the row that keeps it was refused %q", rule.name, refused)
		}
	}
}

// TestAHiddenRowAnswersTheCodeOfAMissingOne holds the code the gate answers for a row a sightPath
// route's path names and the caller does not see or nobody holds (sightNotFound) to the code the
// route tour records the route answering for one nobody holds, wherever the tour names that row's
// value missing, so a viewer that sees every row and one that does not meet one code for it. A
// route whose callers are all project-scoped (routeRow.ProjectScopedCallers) is left out: the
// project check answers such a caller 403 PROJECT_SCOPE before the gate (holdToSight's scoped
// branch) for a hidden key as for a missing one, which is the code the tour records for it. A
// caller of such a route that is not project-scoped meets the gate's 404 for a hidden key and a
// missing one alike, as TestTheMountedServerHoldsAHiddenViewerOnEveryRow holds; one that sees every
// row meets the route's own refusal for any key (POST /api/v2/projects/{key}/legion-outages's 403
// ROLE_HOLDER_FORBIDDEN).
func TestAHiddenRowAnswersTheCodeOfAMissingOne(t *testing.T) {
	t.Parallel()
	mounted := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	compared := 0
	for _, step := range tourSteps() {
		route, held := mounted[step.route()]
		if !held || route.Sight != sightPath || route.ProjectScopedCallers {
			continue
		}
		for _, missing := range step.Missing {
			if missing.Param != sightStatements[route.ProjectOf].value {
				continue
			}
			compared++
			if code, _ := sightNotFound(route); code != missing.Code {
				t.Errorf("%s: the gate answers a hidden {%s} %s, and the route a missing one %s", step.route(), missing.Param, code, missing.Code)
			}
		}
	}
	if compared == 0 {
		t.Fatal("no tour step names a path's row missing, so nothing was compared")
	}
	t.Logf("compared %d missing rows", compared)
}

// TestTheListAnswerKeyNamesTheViewersSight: a kept list answer's key names no sight for a viewer
// that sees every row, one hash for two viewers that see the same projects, and another for a
// viewer that sees others, and keys a request that carries no viewer apart from all of them.
func TestTheListAnswerKeyNamesTheViewersSight(t *testing.T) {
	t.Parallel()
	with := func(viewer model.Viewer) context.Context {
		return withHeldViewer(context.Background(), viewer)
	}
	open := listAnswerSight(with(model.Viewer{Open: true, Sees: []string{"A"}}))
	one := listAnswerSight(with(model.Viewer{Restricted: true, Sees: []string{"A", "B"}}))
	same := listAnswerSight(with(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"A", "B"}}))
	other := listAnswerSight(with(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"A"}}))
	none := listAnswerSight(context.Background())
	if open != "" || one == "" || one != same || one == other || none == "" || none == one || none == other {
		t.Fatalf("sights: open %q, restricted A,B %q, open A,B %q, open A %q, no viewer %q", open, one, same, other, none)
	}
}

// TestADocumentRouteResolvesItsCallerOnce: the document routes the document check covers read the
// viewer the sight gate carried (viewerAt), not one they resolve again. With a project
// private, a full member not on its list reads the public project's document and the owner reads
// the private one: by its id at each version, through its issue's list, and as a mark, the route
// where the document check itself stays (withinSeenDocument). Each request runs the viewer's
// statement exactly once (withoutViewerResolve).
func TestADocumentRouteResolvesItsCallerOnce(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, _ := tracedIssueReadOptions(t, counter)
	rig := newPrivateDocumentRig(t, options)
	for _, read := range []struct {
		login string
		place documentPlace
	}{{unlistedPerson, rig.public}, {brokerTestPerson, rig.private}} {
		// A mark to read back, written outside the count.
		marked := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{{"kind": "document", "id": read.place.document, "read_version": 1}}}, read.login)
		requireTaken(t, read.login+" marks "+read.place.document, marked, http.StatusOK)
		for _, target := range []string{
			"/api/v1/artifacts/" + read.place.document + "/text",
			"/api/v2/artifacts/" + read.place.document,
			"/api/v2/issues/" + read.place.issue + "/artifacts",
			"/api/v2/me/marks/document/" + read.place.document,
		} {
			t.Run(read.login+" "+target, func(t *testing.T) {
				counter.take()
				request := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
				request.Header.Set("X-Dispatch-User", read.login)
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s, want 200", target, read.login, response.Code, response.Body.String())
				}
				withoutViewerResolve(t, counter.take())
			})
		}
	}
}

// TestTheGateRefusesACallerWhoseLookupFails: every row of the table whose class reads the caller's
// viewer (all but sightOwn and sightDeployment; a bearer-only row refuses a browser first), its
// handler replaced by a counter, is sent its probe at a browser while every read of the sign-in
// fails (flakyIdentity): no handler runs, and the gate answers the lookup's own 503
// SIGNIN_UNAVAILABLE (requestViewerOf) on at least one row of each such class. Before the document
// check's own tests found it, the gate took a failed lookup for a caller that did not authenticate
// and passed the request on for a layer behind to refuse, so a handler that reads no caller of its
// own served it.
func TestTheGateRefusesACallerWhoseLookupFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	createArtifactIssue(t, handler)
	flaky := &flakyIdentity{inner: served.deps.Identity}
	served.deps.Identity = flaky
	refusedBy := map[sightClass]int{}
	for _, route := range readOnlyTable() {
		if route.Sight == sightOwn || route.Sight == sightDeployment || route.Caller.Kind == callerBearer {
			continue
		}
		name := route.Method + " " + route.Pattern
		var ran atomic.Int32
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
		// On a mux of its own, through the chain register mounts it behind, as the read-only walk
		// builds it.
		alone := http.NewServeMux()
		alone.HandleFunc(name, served.routeHandler(route))
		path := routeProbePath(route.Pattern)
		if _, member, arm, union := unionProbe(route, nil); union && member == "kind" {
			path = strings.ReplaceAll(path, "{kind}", arm)
		}
		var body io.Reader
		if route.Method != http.MethodGet {
			body = strings.NewReader(routeProbeBody(route))
		}
		request := httptest.NewRequest(route.Method, path, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		flaky.failures.Store(1 << 30)
		alone.ServeHTTP(response, request)
		flaky.failures.Store(0)
		if ran.Load() != 0 {
			t.Errorf("%s (%s) at %s: the handler ran while the caller's lookup failed (answered %d %s), want the gate to refuse",
				name, route.Sight, path, response.Code, response.Body.String())
		}
		if response.Code == http.StatusServiceUnavailable && strings.Contains(response.Body.String(), apicode.SigninUnavailable.Name()) {
			refusedBy[route.Sight]++
		}
	}
	for _, class := range []sightClass{sightPath, sightFiltered, sightOpenOnly, sightUntilPrivate} {
		if refusedBy[class] == 0 {
			t.Errorf("no %s row answered the lookup's 503 SIGNIN_UNAVAILABLE, so the walk shows nothing of that arm: %v", class, refusedBy)
		}
	}
	t.Logf("rows the gate refused with the lookup's 503, by class: %v", refusedBy)
}

// TestTheGateRefusesACallerThatCarriesNoCredential: a request whose caller is already decided
// (resolvedCallerKey), and whose actor carries no credential, is what access.Resolve refuses
// before it reads a row (access.ErrUnresolvedActor). No credential of the server resolves to such
// an actor today, so the case is reached here through that decided caller, as a layer that
// resolves its own would hand it on. No row whose class reads the viewer runs its handler for it,
// and the gate answers 401 NO_IDENTITY on rows of each such class: the gate passes no request on
// with a viewer nobody read. A row whose caller rule refuses such a credential (the scopes it
// implies, or a rule's code of its own) answers that refusal at the caller gate in front of the
// sight gate, and runs no handler either.
func TestTheGateRefusesACallerThatCarriesNoCredential(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	createArtifactIssue(t, handler)
	nobody := resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}}
	classes := map[sightClass]int{}
	for _, route := range readOnlyTable() {
		if route.Sight == sightOwn || route.Sight == sightDeployment || route.Caller.Kind == callerBearer {
			continue
		}
		name := route.Method + " " + route.Pattern
		var ran atomic.Int32
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
		alone := http.NewServeMux()
		alone.HandleFunc(name, served.routeHandler(route))
		path := routeProbePath(route.Pattern)
		if _, member, arm, union := unionProbe(route, nil); union && member == "kind" {
			path = strings.ReplaceAll(path, "{kind}", arm)
		}
		var body io.Reader
		if route.Method != http.MethodGet {
			body = strings.NewReader(routeProbeBody(route))
		}
		request := httptest.NewRequestWithContext(context.WithValue(context.Background(), resolvedCallerKey{}, nobody), route.Method, path, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		alone.ServeHTTP(response, request)
		switch {
		case ran.Load() != 0:
			t.Errorf("%s (%s) at %s with a caller that carries no credential: the handler ran %d times (answered %d %s), want no run",
				name, route.Sight, path, ran.Load(), response.Code, response.Body.String())
		case response.Code == http.StatusUnauthorized && strings.Contains(response.Body.String(), apicode.NoIdentity.Name()):
			classes[route.Sight]++
		case response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), apicode.OAuthScopeRequired.Name()),
			response.Code == http.StatusForbidden && !route.Caller.refusalCode().IsZero() && strings.Contains(response.Body.String(), route.Caller.refusalCode().Name()):
			// The route's caller rule is read before the sight gate: the scopes it implies, which
			// a credential holding none cannot meet, and a rule that refuses with a code of its
			// own a credential it does not admit, stand in front of this refusal, and run no
			// handler either (gateCallerScopes, gateCallerRule).
		default:
			t.Errorf("%s (%s) at %s with a caller that carries no credential: answered %d %s, want 401 %s or the caller gate's 403 %s or its rule's own code",
				name, route.Sight, path, response.Code, response.Body.String(), apicode.NoIdentity.Name(), apicode.OAuthScopeRequired.Name())
		}
	}
	for _, class := range []sightClass{sightPath, sightFiltered, sightOpenOnly, sightUntilPrivate} {
		if classes[class] == 0 {
			t.Errorf("no %s row answered the gate's 401 NO_IDENTITY, so the walk shows nothing of that arm: %v", class, classes)
		}
	}
	t.Logf("rows the gate refused 401 NO_IDENTITY for a caller that carries no credential, by class: %v", classes)
}

// TestAProjectScopedCredentialsWriteIsTheProjectChecksAndEveryOtherRequestTheGates: a
// project-scoped credential's write of a project's row (scopeProject) is the project check's
// (F0's R-35), not the sight gate's class, though the gate reads its viewer in front of that check
// for the handler's holds (holdToSight); every read by that credential, and every write by a
// credential that names no project, stays under the gate. Each request runs the route's own chain,
// its handler replaced by a counter (throughChain), and reads what its caller reads of the
// projects exactly once (projectReads):
//   - the unlisted person's token naming the private project renames the private issue through
//     to its handler, by its list, and is held at the project check on a comment on the private
//     project's document by id, which its person does not read;
//   - the owner's token naming the private project comments on that document through to its
//     handler, the project check and the rest of the chain sharing the gate's one read;
//   - the same unlisted token's read of the private issue is the gate's 404 of a row nobody holds,
//     with one read, and the owner's token reads it;
//   - the unlisted person's person-scoped token, which names no project, and the unlisted
//     person's sign-in are each answered the gate's 404 on the rename, with one read.
func TestAProjectScopedCredentialsWriteIsTheProjectChecksAndEveryOtherRequestTheGates(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: reads})
	unlisted := rig.namingTokenOf(unlistedPerson)
	const personScoped = "the unlisted person's token naming no project"
	answer := personScopedTokenAnswer(rig.caller.jkt)
	answer.Person = unlistedPerson
	rig.broker.Says(personScoped, answer)
	issue := "/api/v1/issues/" + rig.private.issue
	comments := "/api/v1/artifacts/" + rig.private.document + "/comments"
	rename := map[string]any{"title": "Renamed by whoever may"}
	note := map[string]any{"body": "A note on the handbook."}
	// Each request carries an Idempotency-Key of its own, so a keyed write that reaches its keyed
	// layer claims it rather than refuse it for want of one.
	keyed := func(request *http.Request) *http.Request {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
	sign := func(method, path, token string, body any) *http.Request {
		return keyed(rig.caller.presenting(t, method, path, token, body))
	}
	for _, c := range []struct {
		name, route string
		request     *http.Request
		ran, status int
		read        int64
	}{
		{"the unlisted person's token naming the private project renames its issue", "PATCH /api/v1/issues/{key}",
			sign(http.MethodPatch, issue, unlisted, rename), 1, http.StatusNoContent, 1},
		{"the unlisted person's token naming the private project comments on its document by id", "POST /api/v1/artifacts/{id}/comments",
			sign(http.MethodPost, comments, unlisted, note), 0, http.StatusForbidden, 1},
		{"the owner's token naming the private project comments on its document by id", "POST /api/v1/artifacts/{id}/comments",
			sign(http.MethodPost, comments, namingToken, note), 1, http.StatusNoContent, 1},
		{"the unlisted person's token naming the private project reads its issue", "GET /api/v1/issues/{key}",
			sign(http.MethodGet, issue, unlisted, nil), 0, http.StatusNotFound, 1},
		{"the owner's token naming the private project reads its issue", "GET /api/v1/issues/{key}",
			sign(http.MethodGet, issue, namingToken, nil), 1, http.StatusNoContent, 1},
		{"the unlisted person's token naming no project renames the private issue", "PATCH /api/v1/issues/{key}",
			sign(http.MethodPatch, issue, personScoped, rename), 0, http.StatusNotFound, 1},
		{"the unlisted person's sign-in renames the private issue", "PATCH /api/v1/issues/{key}",
			keyed(newDispatchRequest(t, http.MethodPatch, issue, rename, unlistedPerson)), 0, http.StatusNotFound, 1},
	} {
		got, ran, read := throughChain(t, rig.served, reads, c.route, c.request)
		if ran != c.ran || got.Code != c.status || read != c.read {
			t.Errorf("%s: ran the handler %d times, answered %d %s, and read the caller's projects %d times; want %d runs, %d and %d reads",
				c.name, ran, got.Code, strings.TrimSpace(got.Body.String()), read, c.ran, c.status, c.read)
		}
		if c.status == http.StatusNotFound && !refusedByTheGate(tableRoute(t, c.route), got) {
			t.Errorf("%s: answered %d %s, want the gate's own 404 of a row nobody holds", c.name, got.Code, strings.TrimSpace(got.Body.String()))
		}
	}
}

// failingProjectReads is projectReads whose read of what a caller reads of the projects
// (access.Resolve's VisibleProjectsSQL) fails on a request marked failedProjectReadKey: the
// statement is sent on a context whose deadline has passed, as a store that cannot answer in time
// fails it.
type failingProjectReads struct{ projectReads }

// failedProjectReadKey marks a request whose read of the caller's projects fails
// (failingProjectReads).
type failedProjectReadKey struct{}

func (reads *failingProjectReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = reads.projectReads.TraceQueryStart(ctx, conn, data)
	if ctx.Value(failedProjectReadKey{}) == nil || !strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL") {
		return ctx
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	cancel()
	return expired
}

// TestAScopedListWriteWhoseViewerReadFailsIsRefused: a project-scoped credential's write of a
// project's row, which its list decides (R-35), still waits on the sight gate's read of what its
// person reads (holdToSight). When that read fails - here past its deadline - the gate refuses the
// write with that failure, a server fault (5xx), with the status and refusal code it answers the
// token's read of the row under the same fault, and no handler runs: it never falls back to the
// list. The same write without the fault reaches its handler by the list, so the fault is what
// refuses it.
func TestAScopedListWriteWhoseViewerReadFailsIsRefused(t *testing.T) {
	t.Parallel()
	reads := &failingProjectReads{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: reads})
	unlisted := rig.namingTokenOf(unlistedPerson)
	issue := "/api/v1/issues/" + rig.private.issue
	rename := map[string]any{"title": "Renamed by its list"}
	keyed := func(request *http.Request) *http.Request {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
	failing := func(request *http.Request) *http.Request {
		return request.WithContext(context.WithValue(request.Context(), failedProjectReadKey{}, true))
	}
	const patch, get = "PATCH /api/v1/issues/{key}", "GET /api/v1/issues/{key}"
	write, ran, _ := throughChain(t, rig.served, &reads.projectReads, patch,
		failing(keyed(rig.caller.presenting(t, http.MethodPatch, issue, unlisted, rename))))
	read, readRan, _ := throughChain(t, rig.served, &reads.projectReads, get,
		failing(rig.caller.presenting(t, http.MethodGet, issue, namingToken, nil)))
	if ran != 0 || write.Code < http.StatusInternalServerError {
		t.Errorf("the unlisted person's token renames the private issue by its list while its viewer read fails: ran the handler %d times and answered %d %s; want no run and the read's failure",
			ran, write.Code, strings.TrimSpace(write.Body.String()))
	}
	if readRan != 0 || read.Code != write.Code || gateRefusalOf(read).Code != gateRefusalOf(write).Code {
		t.Errorf("the owner's token reads the private issue while its viewer read fails: ran the handler %d times and answered %d %s; want no run and the answer the scoped write got, %d %s",
			readRan, read.Code, strings.TrimSpace(read.Body.String()), write.Code, strings.TrimSpace(write.Body.String()))
	}
	if taken, takenRan, _ := throughChain(t, rig.served, &reads.projectReads, patch,
		keyed(rig.caller.presenting(t, http.MethodPatch, issue, unlisted, rename))); takenRan != 1 {
		t.Errorf("the same rename with its viewer read answered: ran the handler %d times and answered %d %s; want the handler once, by its list",
			takenRan, taken.Code, strings.TrimSpace(taken.Body.String()))
	}
}
